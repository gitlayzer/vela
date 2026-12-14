# 使用 Nacos 配置 SDK 接入 Vela

已有应用可以保留下表中验证过的配置 SDK。先准备相同的命名空间 ID、分组、Data ID 和配置正文，再切换应用的**配置中心地址与凭据**。如果应用还用了服务注册和发现，请单独保留原有 Naming 地址、凭据和依赖。不要把同时控制配置和发现的全局地址一并改到 Vela。Vela 不会同步原 Nacos 数据。

[控制台示例](screenshots/guide.png) · [逐项测试记录](nacos-verification.txt) · [测试工程与复验](../tools/interop/README.md) · [版本验收](validation.md)

## 从一个只读应用开始

先完成[数据库安装或升级](operations.md)，给服务进程注入运行账号的 `VELA_DATABASE_URL` 和原 `VELA_DATA_KEY`。以下示例在 Windows 完整包根目录运行，绑定本机回环地址。Linux 使用 `vela-linux-amd64` 和相同的参数。

```powershell
.\vela.exe -listen 127.0.0.1:8790 -nacos-listen 127.0.0.1:8848
```

| 示例端口 | 用途 | 客户端设置 |
|---|---|---|
| 8790 | Vela 控制台、原生 API、SSE、管理指标 | 用浏览器访问，原生客户端保持现有配置 |
| 8848 | SDK 登录、HTTP 配置请求、长轮询 | 将 SDK 的配置服务地址设为 `127.0.0.1:8848`，默认上下文 `/nacos` |
| 9848 | gRPC 查询、批量监听和变更推送 | 通常由 SDK 自动计算，防火墙和代理需同时放行两个 SDK 端口 |

默认关闭兼容入口。`-nacos-listen` 的端口范围为 1–64535，gRPC 在同一地址使用该端口加 1000。任一端口绑定失败，整个服务启动失败。启用时还要求运行环境允许计算 MD5。使用非默认端口时，客户端看到的两个端口也应保持相同偏移。

1. 进入控制台，在目标空间创建或核对配置。例如在 `public` 的 `DEFAULT_GROUP` 中发布 `orders.properties`，正文为 `orders.timeout=1500`。
2. 总管理员在「管理与安全 → 权限管理」为这个应用签发一枚具名只读应用令牌，仅授权所需空间。通过密钥管理系统把**令牌名称**注入 `NACOS_USERNAME`，把**仅显示一次的令牌原值**注入 `NACOS_PASSWORD`。`NACOS_ADDR` 取 SDK 主端口的 `主机:端口`。这三个变量供下文的应用示例读取。
3. 在「配置详情 → 接入方式」复制已填入实际键的 Spring 示例，或在「接入指南」选中空间后替换两个占位符。启动应用后核对首次读取值，通过控制台发布新值并观察回调。检查时避免误用 SDK 的旧快照或本地容灾文件。
4. 分批切换前，验证应用重连、凭据轮换、下线和回退。切换写入方时先停写，对账并明确唯一写入源。若需回退，先核对期间的新增、修改和删除，再切回原配置服务。

## 官方客户端实测范围

每行代表一次独立的官方客户端或框架组合。基础流程包含发布、读取、变更回调或框架刷新、删除和删除后确认。服务端还核对目标空间、分组、作者、来源和最终删除版本。写入实验使用隔离的审批管理员账号并显式开启写入。表中“未测”不代表 SDK 一定不支持该能力。

| 客户端 | 版本 | 配置传输 | 基础流程 | 真实客户端 CAS |
|---|---|---|---|---|
| Java nacos-client | 1.4.8 | HTTP | 通过 | 测试接口无此方法 |
| Java nacos-client | 2.5.5 | gRPC | 通过 | 正确摘要成功、旧摘要拒绝 |
| Java nacos-client | 3.3.1 | gRPC | 通过 | 正确摘要成功、旧摘要拒绝 |
| Spring Cloud Alibaba | 2023.0.3.4，Boot 3.2.9，客户端 2.4.3 | gRPC | 加载、Environment 与 `@RefreshScope` 刷新通过 | 未测 |
| Go nacos-sdk-go | 1.1.6 | HTTP | 通过 | 测试接口不支持 |
| Go nacos-sdk-go/v2 | 2.3.6 | gRPC | 通过 | 正确摘要成功、旧摘要拒绝 |
| Python nacos-sdk-python | 1.0.0 | HTTP | 通过 | 未测 |
| Python nacos-sdk-python | 2.0.11 | gRPC | 通过 | 未测 |
| Node.js nacos / nacos-config | 2.6.3 DataClient | HTTP | 通过，需逐请求认证 | 未测 |
| .NET nacos-sdk-csharp | 1.3.10，ConfigUseRpc=true | gRPC | 通过 | 未测 |
| .NET nacos-sdk-csharp | 1.3.10，ConfigUseRpc=false | HTTP | 通过 | 未测 |

另一次验收用 Go 2.3.6 和只读 `app`，关闭人员登录与 SDK 写入。保持同一客户端进程在线，停止两个 SDK 端口，在离线期间从 Vela 原生 API 发布，再重开原地址。先后收到 `before`、`push1`、`push2`、`offline`、`after`，证明此场景下能补取离线期间的最新值并继续接收推送。多个连续变化允许合并，完整历史请查询 Vela。

## 应用示例

下列片段按回环环境编写。远程接入前先按后文配置传输安全和地址映射，勿将明文示例直接用于跨主机连接。

### Spring Cloud Alibaba

在应用的 `application.properties` 使用配置专属前缀。下例依赖 `spring-cloud-starter-alibaba-nacos-config` 2023.0.3.4。需要刷新注入值的 Bean 使用 `@RefreshScope`。配置文件名和格式须能由 Spring 解析。

```properties
spring.cloud.nacos.config.server-addr=${NACOS_ADDR}
spring.cloud.nacos.config.namespace=public
spring.cloud.nacos.config.username=${NACOS_USERNAME}
spring.cloud.nacos.config.password=${NACOS_PASSWORD}
spring.config.import=nacos:orders.properties?group=DEFAULT_GROUP&refreshEnabled=true
```

### Java

以 `com.alibaba.nacos:nacos-client:3.3.1` 为例。在已有方法中调用，下例需要处理 `NacosException`。长时间监听的服务应复用 `ConfigService`，应用退出时再调用 `shutDown()`。完整监听示例见 [ConfigProbe.java](../tools/interop/java/src/main/java/interop/ConfigProbe.java)。

```java
var props = new java.util.Properties();
props.setProperty("serverAddr", System.getenv("NACOS_ADDR"));
props.setProperty("namespace", "public");
props.setProperty("username", System.getenv("NACOS_USERNAME"));
props.setProperty("password", System.getenv("NACOS_PASSWORD"));
var config = com.alibaba.nacos.api.NacosFactory.createConfigService(props);
try {
    String value = config.getConfig("orders.properties", "DEFAULT_GROUP", 5000);
    if (value == null) throw new IllegalStateException("Missing orders.properties");
    // 在应用内解析 value，避免打印配置正文。
} finally {
    config.shutDown();
}
```

### Go

使用 `github.com/nacos-group/nacos-sdk-go/v2` v2.3.6 的 `clients`、`common/constant`、`vo` 和标准库 `os`。下例固定使用本机 SDK 端口，并关闭旧快照回退，适合核对切换结果。持续监听见 [reader.go](../tools/interop/gov2/reader.go)。

```go
func readOrders() (string, error) {
    c, err := clients.NewConfigClient(vo.NacosClientParam{
        ServerConfigs: []constant.ServerConfig{{
            IpAddr: "127.0.0.1", Port: 8848, GrpcPort: 9848,
            Scheme: "http", ContextPath: "/nacos",
        }},
        ClientConfig: &constant.ClientConfig{
            NamespaceId: "public", Username: os.Getenv("NACOS_USERNAME"),
            Password: os.Getenv("NACOS_PASSWORD"), TimeoutMs: 5000,
            NotLoadCacheAtStart: true, DisableUseSnapShot: true,
        },
    })
    if err != nil { return "", err }
    defer c.CloseClient()
    return c.GetConfig(vo.ConfigParam{DataId: "orders.properties", Group: "DEFAULT_GROUP"})
}
```

## 认证、撤权与写入

| 参数 | 生效条件和权限 |
|---|---|
| 仅 `-nacos-listen` | 只接受具名 `app`，按已知键读取和监听。环境中的全局只读令牌、浏览器会话和匿名请求不能用作 SDK 登录凭据 |
| `-nacos-users` | 还允许完成首次改密的有效人员账号登录，遵守角色和空间范围。每人最多 12 个会话，SDK 与控制台共享 |
| `-nacos-writes` | 必须同时开启人员登录。允许 `publisher` 和 `admin` 在有权且未受保护的空间发布和删除。`app`、`viewer`、`editor` 仍不能直接写 |
| `-nacos-direct-auth` | 为每次 HTTP 请求携带用户名密码的客户端单独开启，其他权限和写入门槛不变。仅在确有需要的入口启用 |

登录换取独立的加密 SDK 票据，最长 8 小时，应用票据不会晚于令牌到期。同一库、相同数据密钥且启用相同权限的副本可以验证票据。请求和推送前复核授权，人员写入在事务中再次核对会话。签发新凭据后先切换应用，再到「权限管理」撤销旧令牌。跨副本撤权受配置同步延迟影响。停用、重置密码、修改人员权限会使原会话失效。SDK 的本地快照和已读入内存的数据需要在应用侧另行清理。

SDK 发布和删除进入同一套事务与版本历史，记录发起人和来源 `Nacos SDK`。受保护空间请从 Vela 提交审批。正在灰度发布的配置禁止用 SDK 覆盖或删除，SDK 始终读取正式版本。CAS 使用原始 UTF-8 正文 MD5，并在事务中校验 Vela 版本号。冲突时重新读取并核对差异，避免盲目重试写入。原生摘要仍为 SHA-256。

## 网络与日志

- 兼容入口与原生服务共用 `-tls-cert` 和 `-tls-key`。非回环监听需要 TLS，或在受信 TLS 代理后的隔离网络内显式启用 `-behind-tls-proxy`。该参数本身不提供加密。需同时保护登录 HTTP 和配置 gRPC，两者的 TLS 设置可能由 SDK 分别管理。
- 对 gRPC 优先使用四层 TCP 透传，确保同一客户端的单次请求和双向流复用同一条后端 HTTP/2 连接。不要让七层代理拆分、合并不同客户端的流。HTTP 长轮询最长约 30 秒，代理读超时要留足余量。限制网络来源、登录速率、并发连接和重连峰值。
- 部分 SDK 会把 `accessToken` 放进 URL。Node.js 2.6.3 `DataClient` 还可能把 `username` 和 `password` 放进查询串，其 HTTP 实现设置了 `rejectUnauthorized: false`。不要依赖它自动严格验证 HTTPS 证书。优先使用受信回环代理，由代理校验远端证书。验证代理、网关、APM、追踪和客户端日志都不保存完整请求目标、查询串、敏感头或请求正文。限制快照与本地日志目录的访问权限。
- [Kubernetes 模板](../deploy/kubernetes.yaml) 默认只在 ClusterIP 提供 HTTPS。开启时同时取消 Deployment 参数、两个容器端口和两个 Service 端口的对应注释，保留现有 TLS 参数。先验证镜像、Secret、网络策略、证书域名和客户端配置。模板只做过静态解析。

## 协议与限制

- `tenant` 或命名空间 ID 为空及显式 `public` 都指向 Vela 的 `public`。空分组映射 `DEFAULT_GROUP`。以空间 ID 为准，三个标识区分大小写，均需符合 `^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}$`。归档或不存在的空间不可用。
- 正文为 UTF-8，单条上限 1 MiB。支持 text/txt、yaml/yml、json、properties、toml。XML 和 HTML 按文本保存，原类型信息会丢失。更新不指定类型时沿用现有类型。格式和大小校验仍然生效。
- HTTP 支持 `/nacos/v1/cs/configs`、`/nacos/v1/cs/configs/listener` 和 SDK 使用的登录路径。`/nacos/v2/cs/config` 与 `/nacos/v3/client/cs/config` 只覆盖部分操作，后者仅查询。gRPC 使用 `Request`、`BiRequestStream` 实现连接检查、查询、发布、删除和批量监听。服务器只推送变化的键，客户端须重新鉴权取值。
- 单批最多 3,000 个键，同一批不能包含映射后重复的键。每条 gRPC 连接最多 6,000 个键，单实例 SDK 订阅总计 250,000 个键。`-max-streams` 默认 10,000，SDK 长轮询与双向流共用一份额度，原生 SSE 使用另一份。SDK 写入最多同时处理 32 个请求。配额为保护上限，部署容量需另测。
- 常见返回码包括参数不支持 400、身份或审批限制 403、缺失 404（gRPC 查询为 300）、摘要或灰度冲突 409、繁忙 429、未就绪 503。健康检查可访问 `/nacos/v1/console/health/readiness`。在原生管理员指标中观察 `vela_nacos_*`，推送计数不代表客户端已消费。
- 本版不提供服务注册发现、Naming、Nacos 控制台全量 OpenAPI、集群管理、分布式锁、模糊监听、任意插件、标签检索或定向灰度。不能把 `tag`、`betaIps`、`grayName`、`grayRule`、`encryptedDataKey` 等特殊语义当作普通发布。依赖这些功能的应用需先评估迁移路径。

## 并发验证边界

Windows x64 单机回环、隔离 PGlite 上，每轮 500 个 HTTP 长轮询与 500 条 gRPC 连接，全部登记后发布一次。六轮都收到 1,000 个变化通知，结束后连接数、订阅数和观察者计数归零。分批拨号三轮无重试，从发起发布到最后一个客户端关闭用时 22.65、21.87、30.51 毫秒。首次无重试同时拨号时部分 TCP 连接被拒。集中拨号改为每条连接最多重试 3 次，仅重试 TCP 建连，三轮分别重试 739、667、671 次，登记后相同阶段用时 24.13、44.96、29.51 毫秒。该指标不含建连时间，也不表示单请求 P99。生产应按批滚动启动，采用带随机抖动的重连退避，在目标网络重测。

官方 SDK 矩阵使用隔离回环明文。HTTPS 与 gRPC TLS 由独立 Go 传输测试验证，未逐个验收每种官方 SDK 的 TLS 配置。未覆盖目标 PostgreSQL 多后端通知、WAL 持久性、实际高可用切换、真实 Kubernetes、生产网络或持续多日负载。上线前参照[运维清单](operations.md)完成对应验收。
