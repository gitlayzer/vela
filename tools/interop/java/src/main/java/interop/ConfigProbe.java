package interop;

import com.alibaba.nacos.api.NacosFactory;
import com.alibaba.nacos.api.PropertyKeyConst;
import com.alibaba.nacos.api.config.ConfigService;
import com.alibaba.nacos.api.config.listener.Listener;
import com.alibaba.nacos.api.exception.NacosException;

import java.io.OutputStream;
import java.io.PrintStream;
import java.lang.reflect.Method;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.util.HexFormat;
import java.util.Properties;
import java.util.Set;
import java.util.UUID;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.Executor;
import java.util.concurrent.TimeUnit;

public class ConfigProbe {
    static final String GROUP = "DEFAULT_GROUP";
    static final String KEY = "probe.value";
    static final int WAIT_SECONDS = 45;
    private static final PrintStream REPORT = System.out;
    final String id = "sdk-" + UUID.randomUUID() + ".properties";
    final String first = UUID.randomUUID().toString();
    final String second = UUID.randomUUID().toString();
    final Properties properties = new Properties();
    ConfigService client;
    String step = "arguments";

    public static void main(String[] args) {
        new ConfigProbe().run(args);
    }

    final void run(String[] args) {
        // Keep SDK log lines, HTTP bodies and exception messages off the report channel.
        System.setOut(new PrintStream(OutputStream.nullOutputStream()));
        System.setErr(System.out);
        int status = 0;
        try {
            require(args.length == 1 && Set.of("check", "all", "crud", "listen", "cas").contains(args[0]));
            if (args[0].equals("check")) {
                step = "classpath";
                verifyClasses();
                passed("classpath");
            } else if (args[0].equals("cas") && casMethod() == null) {
                REPORT.println("SKIP cas unsupported");
            } else {
                configure();
                step = "connect";
                client = NacosFactory.createConfigService(properties);
                try {
                    publish(first);
                    read(first);
                    REPORT.println("PASS publish-read");
                    exercise(args[0]);
                    step = "delete";
                    require(client.removeConfig(id, GROUP));
                    step = "read-deleted";
                    require(client.getConfig(id, GROUP, 5000) == null);
                    REPORT.println("PASS delete");
                } catch (Throwable error) {
                    try {
                        if (!client.removeConfig(id, GROUP)) REPORT.println("WARN cleanup");
                    } catch (Throwable ignored) {
                        REPORT.println("WARN cleanup");
                    }
                    throw error;
                }
            }
        } catch (Throwable error) {
            status = 1;
            while (error.getCause() != null && error.getCause() != error) error = error.getCause();
            String code = error instanceof NacosException e ? " code=" + e.getErrCode() : "";
            if (args.length == 1 && args[0].equals("check") && error instanceof ClassNotFoundException
                    && error.getMessage().matches("[a-zA-Z0-9_.$]+")) code = " missing=" + error.getMessage();
            REPORT.println("FAIL " + step + " " + error.getClass().getSimpleName() + code);
        } finally {
            if (client != null) {
                try {
                    client.shutDown();
                } catch (Throwable ignored) {
                    REPORT.println("FAIL shutdown");
                    status = 1;
                }
            }
        }
        System.exit(status);
    }

    void verifyClasses() throws Exception {
        Class.forName("com.alibaba.nacos.client.config.NacosConfigService").getDeclaredMethods();
        if (getClass().getClassLoader().getResource("org/apache/http/client/HttpClient.class") != null) {
            Class.forName("org.apache.commons.logging.LogFactory");
        }
        REPORT.println(casMethod() == null ? "INFO cas unavailable" : "INFO cas available");
    }

    private void configure() {
        step = "environment";
        String address = System.getenv("NACOS_ADDR");
        require(address != null && address.matches("127\\.0\\.0\\.1:[1-9][0-9]{0,4}"));
        require(Integer.parseInt(address.substring(address.indexOf(':') + 1)) <= 64535);
        require("sdk-test".equals(System.getenv("NACOS_NAMESPACE")));
        properties.setProperty(PropertyKeyConst.SERVER_ADDR, address);
        properties.setProperty(PropertyKeyConst.NAMESPACE, "sdk-test");
        for (String key : new String[]{PropertyKeyConst.USERNAME, PropertyKeyConst.PASSWORD}) {
            String value = System.getenv("NACOS_" + key.toUpperCase(java.util.Locale.ROOT));
            require(value != null && !value.isBlank());
            properties.setProperty(key, value);
        }
    }

    void exercise(String mode) throws Exception {
        String current = first;
        if (mode.equals("all") || mode.equals("listen")) {
            listen();
            current = second;
        }
        if (mode.equals("all") || mode.equals("cas")) cas(current);
    }

    static void require(boolean condition) {
        if (!condition) throw new AssertionError();
    }

    static void passed(String phase) {
        REPORT.println("PASS " + phase);
    }

    private static String body(String value) {
        return KEY + "=" + value;
    }

    final void publish(String value) throws NacosException {
        step = "publish";
        require(client.publishConfig(id, GROUP, body(value)));
    }

    private void read(String expected) throws NacosException {
        step = "read";
        require(body(expected).equals(client.getConfig(id, GROUP, 5000)));
    }

    private void listen() throws Exception {
        CountDownLatch changed = new CountDownLatch(1);
        Listener listener = new Listener() {
            public Executor getExecutor() { return null; }
            public void receiveConfigInfo(String content) {
                if (body(second).equals(content)) changed.countDown();
            }
        };
        step = "listen-register";
        try {
            require(body(first).equals(client.getConfigAndSignListener(id, GROUP, 5000, listener)));
            publish(second);
            step = "listen-callback";
            require(changed.await(WAIT_SECONDS, TimeUnit.SECONDS));
            read(second);
            passed("listen");
        } finally {
            client.removeListener(id, GROUP, listener);
        }
    }

    // 1.4.8 has no CAS method. Invoke the public SDK overload where available.
    private static Method casMethod() {
        try {
            return ConfigService.class.getMethod("publishConfigCas", String.class, String.class,
                    String.class, String.class);
        } catch (NoSuchMethodException missing) {
            return null;
        }
    }

    private void cas(String current) throws Exception {
        Method method = casMethod();
        if (method == null) {
            REPORT.println("SKIP cas unsupported");
            return;
        }
        String next = UUID.randomUUID().toString();
        String md5 = HexFormat.of().formatHex(MessageDigest.getInstance("MD5")
                .digest(body(current).getBytes(StandardCharsets.UTF_8)));
        step = "cas-match";
        require(Boolean.TRUE.equals(method.invoke(client, id, GROUP, body(next), md5)));
        read(next);
        passed("cas-match");
        step = "cas-stale";
        require(Boolean.FALSE.equals(method.invoke(client, id, GROUP, body(current), md5)));
        read(next);
        passed("cas-stale");
    }
}
