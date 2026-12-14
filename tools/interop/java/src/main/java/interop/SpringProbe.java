package interop;

import com.alibaba.cloud.nacos.NacosConfigManager;
import com.alibaba.nacos.api.PropertyKeyConst;
import org.springframework.beans.factory.annotation.Value;
import org.springframework.boot.Banner;
import org.springframework.boot.SpringApplication;
import org.springframework.boot.SpringBootConfiguration;
import org.springframework.boot.WebApplicationType;
import org.springframework.boot.autoconfigure.EnableAutoConfiguration;
import org.springframework.cloud.context.config.annotation.RefreshScope;
import org.springframework.context.annotation.Bean;

import java.util.Map;
import java.util.concurrent.TimeUnit;

public class SpringProbe extends ConfigProbe {
    private static final String PREFIX = "spring.cloud.nacos.config.";

    @SpringBootConfiguration(proxyBeanMethods = false)
    @EnableAutoConfiguration
    static class Application {
        @Bean
        @RefreshScope
        Setting setting(@Value("${probe.value}") String value) {
            return new Setting(value);
        }
    }

    public static class Setting {
        private final String value;
        Setting(String value) { this.value = value; }
        public String value() { return value; }
    }

    public static void main(String[] args) {
        new SpringProbe().run(args);
    }

    private SpringApplication application() {
        SpringApplication app = new SpringApplication(Application.class);
        app.setWebApplicationType(WebApplicationType.NONE);
        app.setBannerMode(Banner.Mode.OFF);
        app.setLogStartupInfo(false);
        return app;
    }

    @Override
    void verifyClasses() throws Exception {
        super.verifyClasses();
        NacosConfigManager.class.getDeclaredMethods();
        Class.forName("com.alibaba.cloud.nacos.configdata.NacosConfigDataLocationResolver",
                false, getClass().getClassLoader()).getDeclaredMethods();
        step = "spring-offline";
        SpringApplication app = application();
        app.setDefaultProperties(Map.of(PREFIX + "enabled", false, "spring.nacos.config.enabled", false,
                KEY, first));
        try (var context = app.run()) {
            require(NacosConfigManager.getInstance() == null);
            require(first.equals(context.getBean(Setting.class).value()));
            passed(step);
        }
    }

    @Override
    void exercise(String mode) throws Exception {
        step = "spring-load";
        SpringApplication app = application();
        app.setDefaultProperties(Map.of(
                "spring.config.import", "nacos:" + id + "?group=" + GROUP + "&refreshEnabled=true",
                PREFIX + "server-addr", "${NACOS_ADDR}",
                PREFIX + "namespace", properties.getProperty(PropertyKeyConst.NAMESPACE),
                PREFIX + "username", "${NACOS_USERNAME}",
                PREFIX + "password", "${NACOS_PASSWORD}"));
        try (var context = app.run()) {
            Setting setting = context.getBean(Setting.class);
            require(first.equals(context.getEnvironment().getProperty(KEY)) && first.equals(setting.value()));
            passed("spring-load");
            publish(second);
            step = "spring-refresh";
            long deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(WAIT_SECONDS);
            while (!second.equals(context.getEnvironment().getProperty(KEY)) || !second.equals(setting.value())) {
                require(System.nanoTime() < deadline);
                Thread.sleep(100);
            }
            passed("spring-refresh");
        } finally {
            NacosConfigManager manager = NacosConfigManager.getInstance();
            if (manager != null) manager.getConfigService().shutDown();
        }
    }
}
