# Nacos Java 与 Spring 互操作验收

从 Vela 项目根目录执行，需要 JDK 17、Maven 3.9、Go 和已安装依赖的 e2e 测试环境。下例使用 Windows PowerShell，Maven 只负责构建测试客户端。测试进程为每次运行生成独立的回环地址、数据库、命名空间和临时账号。只在隔离测试机上运行，避免把 SDK 本地快照或日志归档。生产服务不依赖这些工具。

```powershell
npm --prefix e2e ci
```

```powershell
New-Item -ItemType Directory -Force .qa
```

```powershell
go test -tags wasmqa -c -o .qa/interop.exe .
```

下例运行客户端 3.3.1。另两组将版本改为 1.4.8、2.5.5，分别重跑构建及测试。每次使用一个新的 JVM。

```powershell
mvn -f tools/interop/java/pom.xml "-Dnacos.version=3.3.1" compile org.apache.maven.plugins:maven-dependency-plugin:3.8.1:build-classpath
```

```powershell
& .\.qa\interop.exe -test.run '^TestNacosExternal$' -test.v -sdk-interop -- java -cp ".qa/nacos-java/build/3.3.1/classes;$(Get-Content -Raw .qa/nacos-java/build/3.3.1/classpath.txt)" interop.ConfigProbe all
```

每次生成唯一的 `.properties` Data ID。先发布并回读，再注册监听、更新、核对新值、删除并确认缺失。2.5.5 和 3.3.1 还分别检查摘要匹配和过期条件发布，1.4.8 无该方法。客户端未修改，探针在进程内屏蔽 SDK 原始输出，仅打印阶段结果。

## Spring Cloud Alibaba

```powershell
mvn -f tools/interop/java/pom.xml -Pspring compile org.apache.maven.plugins:maven-dependency-plugin:3.8.1:build-classpath
```

```powershell
& .\.qa\interop.exe -test.run '^TestNacosExternal$' -test.v -sdk-interop -- java -cp ".qa/nacos-java/build/spring/classes;$(Get-Content -Raw .qa/nacos-java/build/spring/classpath.txt)" interop.SpringProbe all
```

Spring Cloud Alibaba 2023.0.3.4、Spring Boot 3.2.9 和 starter 对应的 Nacos 2.4.3 通过 `spring.config.import` 加载配置。另一个 ConfigService 实例发布更新后，检查 `Environment` 和同一 `@RefreshScope` 代理的值都自动变化。等待刷新最多 45 秒。
