# Vela 星帆 · Nacos 分析与技术选型

Vela 用 Go 实现配置中心。PostgreSQL 负责持久化和数据库故障转移，应用层处理并发写入、撤权、缓存同步与断线补偿。独立端口提供 Nacos 配置 SDK 适配，已通过 [Java、Spring、Go、Python、Node 和 .NET 联调](nacos.md)。应用需要按版本核对凭据和网络设置。

## 1. 从 Nacos 源码学什么

分析基线：[alibaba/nacos 3.3.1](https://github.com/alibaba/nacos/releases/tag/3.3.1)，提交 [a82b95a](https://github.com/alibaba/nacos/tree/a82b95acd29f0a69c6701b4c7d9e68d423c58458)。以下依据官方仓库特定版本的静态分析，未对 Nacos 进行对照压测。Vela 未移植其 Java 实现，也未复刻其 UI。

| 证据 | 对架构的影响 |
|---|---|
| [MySQL schema，20–158 行](https://github.com/alibaba/nacos/blob/3.3.1/plugin-default-impl/nacos-default-datasource-plugin/nacos-datasource-plugin-mysql/src/main/resources/META-INF/mysql-schema.sql#L20-L158) | `config_info` 的唯一键由 `data_id / group_id / tenant_id` 构成；另有 `config_info_gray`、`his_config_info`、`tenant_info`。Vela 对应 `namespace / group / dataId`，但不照搬默认空间和灰度语义。 |
| [ConfigOperationService，95–166 行](https://github.com/alibaba/nacos/blob/3.3.1/config/src/main/java/com/alibaba/nacos/config/server/service/ConfigOperationService.java#L95-L166) | 写路径区分普通写与 CAS，持久化后再产生变更事件。Vela 强制带预期版本，避免不同人基于同一旧内容互相覆盖。 |
| [AsyncNotifyService，101–171 行](https://github.com/alibaba/nacos/blob/3.3.1/config/src/main/java/com/alibaba/nacos/config/server/service/notify/AsyncNotifyService.java#L101-L171) 与 [ConfigChangeClusterSyncRequestHandler，63–72 行](https://github.com/alibaba/nacos/blob/3.3.1/config/src/main/java/com/alibaba/nacos/config/server/remote/ConfigChangeClusterSyncRequestHandler.java#L63-L72) | 成员间异步发送变更标识，接收端安排 dump。集群通知与业务订阅是两层工作。做配置中心不必照搬注册中心的一致性协议。 |
| [ConfigCacheService](https://github.com/alibaba/nacos/blob/3.3.1/config/src/main/java/com/alibaba/nacos/config/server/service/ConfigCacheService.java#L66)、[ConfigQueryRequestHandler](https://github.com/alibaba/nacos/blob/3.3.1/config/src/main/java/com/alibaba/nacos/config/server/remote/ConfigQueryRequestHandler.java#L123-L136) | 本地缓存和摘要校验能减少数据库负载及重复传输。Vela 用内存快照、版本号与 SHA-256 ETag。 |
| [ConfigChangeBatchListenRequestHandler，69–91 行](https://github.com/alibaba/nacos/blob/3.3.1/config/src/main/java/com/alibaba/nacos/config/server/remote/ConfigChangeBatchListenRequestHandler.java#L69-L91)、[RpcConfigChangeNotifier，89–118 行](https://github.com/alibaba/nacos/blob/3.3.1/config/src/main/java/com/alibaba/nacos/config/server/remote/RpcConfigChangeNotifier.java#L89-L118) | 记录连接与配置键的关系，用摘要检查是否一致，按订阅关系通知。Vela 只唤醒相同键的监听者，不广播给全部连接。 |
| [ClientWorker，907–923 行](https://github.com/alibaba/nacos/blob/3.3.1/client/src/main/java/com/alibaba/nacos/client/config/impl/ClientWorker.java#L907-L923)、[周期检查与重新拉取](https://github.com/alibaba/nacos/blob/3.3.1/client/src/main/java/com/alibaba/nacos/client/config/impl/ClientWorker.java#L1077-L1337) | 推送提示之后还要重新检查、拉取并校验。客户端必须能处理通知丢失、断线重连与服务器重启，而不仅是保持一条长连接。 |

## 2. 运行架构

```text
浏览器  ─── HTTPS ───┐
业务 SDK ── GET/SSE ─┴─ 服务入口 ─┬─ Go 实例 A：Web、管理、鉴权、只读快照、按键订阅
                                  └─ Go 实例 B：相同二进制，同一数据库和数据密钥
                                         │ pgx 连接池 + 会话级 LISTEN
                                 PostgreSQL 可写主库 / HA 入口
                                         │
                                  WAL、PITR、独立备份
```

Go 1.25+，`net/http`、`embed`、`crypto`、`slog`、`pgx/v5`、`pgxpool`、`go.yaml.in/yaml/v3`、`go-toml/v2`、`minio/sio`、`golang.org/x/crypto/argon2`。静态资源由 React 19、TypeScript、Tailwind CSS 4、Vite、shadcn/ui New York（Radix UI）、TanStack Table / Query、cmdk、Sonner、React DayPicker、date-fns、Lucide 和 diff 生成，生产环境无 Node 或 CDN 依赖。具体版本以 [Go 依赖](../go.mod) 和 [前端锁文件](../frontend/package-lock.json) 为准。旧库导出器是独立 Go 模块，主服务不加载 bbolt、Raft、外部 Redis 或消息队列。

### Nacos 配置接入

`-nacos-listen` 同时绑定 SDK HTTP 端口和偏移 1000 的 gRPC 端口。使用官方 Go SDK 的 Protobuf 定义，消息体是 Nacos 约定的 JSON。两条路径将键映射到同一个 `Store`，沿用控制行、授权事务、历史、审批和加密。原生 ETag 继续使用 SHA-256。仅 Nacos 协议按需为当前不可变快照计算并缓存 MD5。

HTTP 长轮询和 gRPC 订阅都先登记再比对摘要。一次提交对同一键唤醒原生 SSE 和两种 SDK 监听。同一连接的多个键共用一个待处理集合，推送只含键。连接身份来自 HTTP/2 传输上下文，反向代理应保持连接独立。推送前复核权限，确认超时或写入阻塞时结束流，客户端重建监听后再比较摘要。详见[兼容范围与代理要求](nacos.md)。

### 写入次序、失败与恢复

- [迁移 001](../migrations/001_core.sql) 创建固定 `vela` schema 的十张基础表；[账号](../migrations/002_accounts.sql)和[通知](../migrations/003_notifications.sql)在同一次 schema 2 升级事务中加入用户、会话、渠道与发件箱表。[安全迁移](../migrations/004_security.sql) 将 schema 1/2 升到 3。登录记录和锁定告警共用认证事务；按键保护独立于版本，人员读取时从主库核对，读取明文必须在写事务内复核会话并提交审计。配置正文以 AES-256-GCM 加密，附加认证数据绑定记录类别、配置键和版本；灰度及申请同样使用密文。摘要、名称、作者、说明、空间和时间等检索字段仍然可见。说明中不要写秘密。数据库需要磁盘加密、备份保护和权限隔离。
- `READ COMMITTED` 事务先锁唯一 `control` 行，再根据已提交游标追平本机快照，通过同一事务连接重查人员会话、账号版本与授权空间、配置/空间 CAS、审批和灰度限制。变更用 pgx Batch 写入，追加版本与审计、推进头指针和空间版本、写入变更键并发出事务性 `pg_notify`。只有成功提交后才向本机分发新快照。超时不等于数据库回滚，客户端应查历史而非盲目重试。
- 全局顺序由行锁保护的事务计数器生成，避免普通序列预分配造成提交顺序反转。写事务是全局串行的，优先确保并发冲突和跨键原子性，不能靠增加应用副本线性扩展写吞吐。业务读取不参与该锁。管理写入最多 32 个处理中，额外 96 个最多等 500 ms，超过返回 429。大空间归档/恢复可能受事务 25 秒、数据库语句超时、WAL 和内存限制，先用等量数据演练。
- 每个进程有独立快照、订阅和凭证缓存。专用连接监听 `vela_changes`（连接池设为 1 时只轮询），另有 500 ms 轮询。通知只含序号，收取者用可重复读事务加载持久 `changes` 和相应当前版本；相同键可合并。每 512 次提交清理到保留最近 8192 条，落后超过 4096 次或中间有缺口时全量重建。数据库身份改变或进度倒退会拒绝同步。不要从别处直接修改业务表。
- 管理 GET 先同步 PostgreSQL（状态接口除外）。业务端默认从本地快照取值，存在短暂传播延迟，支持 `X-Vela-Consistency: strong`。SSE 和后续条件 GET 可落到不同节点，SDK 用提交序号下限防止读回更早状态，包括正式版本号未变的灰度切换。订阅按键合并唤醒，15 秒心跳，最多 128 键共用一条流；SDK 每个源最多 64 个并行建连/取值。见 [SDK](sdk.md)。
- 探针 `healthz` 仅表示进程存活。最近一次数据库同步失败、或成功刷新/提交距今超过 3 秒会让 `readyz` 和依赖数据的请求返回 503；轮询成功后恢复。已打开的流在心跳复核。数据库身份、密钥或 schema 不匹配时应查清原因，不能人为回拨游标。数据库一致性、HA、同步复制、主库选举和防脑裂由数据库平台提供。

### 人员身份与通知

- 控制台账号和应用读取凭据分流。人员密码校验在配置写锁之外执行，仅持短时用户行锁完成登录；会话跨实例保存在 PostgreSQL。账号变更在全局写事务中使旧会话失效，管理请求直接验证会话摘要，管理写入排队后再次校验。SDK 使用原有内存令牌缓存，无须每次请求查用户表或计算密码哈希。
- 指派写入加密的提案和可索引的 `assignee` 列，保留 `reviewer` 的实际处理人语义。提案写入、绑定渠道筛选和发件箱插入使用一个事务。每个实例有两个后台投递协程，按到期时间用 `FOR UPDATE SKIP LOCKED` 领取 45 秒租约，提交后才发送 HTTPS。回执附带尝试序号，旧租约不能覆盖后续结果。每次投递先核对来源库、账号、授权、渠道和提案状态。
- 渠道密文的 AES-GCM 认证数据绑定账号、渠道 ID、类型与名称，独立的带密钥指纹用于同一账号内去重。恢复时更换数据库身份，不重放原库的待发消息。外部消息不是数据库提交的一部分；故障模型与重试上限见[通知说明](access.md)。

### 性能边界和开发难度

读多写少的配置分发适合内存快照。所有当前正式正文、灰度、已删除键元数据和授权信息均驻留每个进程。正文关键词搜索会遍历候选内容；历史和治理事件走 SQL 游标。备份读取整段历史，归档和大量并发导入也会增加内存与 I/O。按实际键数、正文总量、峰值并发、Go GC 和全量重建的双份快照安排容量。不要把本机热缓存吞吐当作数据库落盘能力。

CRUD、语法校验、表格筛选相对直接；中等难度是角色、审批、版本并发冲突、完整的浏览器交互；高难度是异步失效窗口、断线重同步、密钥与历史迁移、数据库故障切换及真实负载下的正确性。当前提供 Vela 原生 API 和部分 Nacos 配置协议。服务注册、发现和其他 Nacos 模块不在本版范围内。没有内建 SSO、永久清除、在线数据密钥轮换、审批人组织隔离或防 DBA 篡改审计。见[上线条件](operations.md)和[验收范围](validation.md)。


## 控制台交互

登录后按需加载工作区，命名空间选择器使用 Popover 和 Command，业务下拉使用 shadcn/ui Select。日期选择器用 Calendar 和 Popover，时和分分别由 Select 处理。字段使用 Input、InputGroup、Textarea、Checkbox、Field 与 FieldError，持久错误和上下文提示通过 Alert 展示。文件导入保留系统文件选择器和 Go 服务端校验。

Sonner 在每次登录后建立独立消息区。以操作、对象或版本和结果分类，首次立即显示，相同触发连续间隔不足 800 毫秒时合并。可见期间不重复创建，不重置已有提示的倒计时。通常成功提示保留 3.2 秒，错误提示保留 5.5 秒，最多同时保留 3 条，超过上限移除最早一条。重试成功会撤下该操作的失败提示。复制只提示操作结果，正文和令牌不进入通知键或内容。退出时清理当前消息并中止会话请求。

登录、表单提交、审批、下载和复制在请求开始时同步加锁，结束后允许重试。消息防抖仅影响提示，发布仍须提交基准版本，冲突时保留草稿。客户端取消不能撤回已到达服务端的写入，连接中断后先检查当前版本与发布记录。
