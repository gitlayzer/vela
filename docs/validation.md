# 测试方法与验收边界

## v0.0.2 安全门禁

安装本机 Chrome、Go、Node、Python 和锁定依赖，按 README 构建前端，并执行 `npm --prefix e2e ci --ignore-scripts --no-audit`。从仓库根目录运行：

```powershell
python -I tools/security_gate.py
```

门禁对照 16 个必测用例名核验 `go test -json` 的通过事件，包括原有角色矩阵、身份与空间范围、授权持久化与撤销、指定审批、管理数据备份往返，以及账号隔离、会话下线、锁定与假发送器、正文保护、schema 1/2 升级和旧归档、授权脚本及浏览器。缺失、跳过、重复或失败均阻断，Actions 摘要逐项列出结果。`TestSecurityBrowser` 仅在门禁打开 `VELA_SECURITY_BROWSER=1` 时运行，使用临时 PGlite、随机回环端口和全新 Chrome 上下文，不使用现有验收账号。它不启动通知发送器，禁止访问其他网页。此处是复验方法，不是生产或外部服务验收结论。

## 首次公开发布前的隔离验证

2026-12-14，Windows 11 x64，Go 1.27.3，Chrome 158，PGlite 0.6.3 隔离测试库。正式构建仍只使用 PostgreSQL。本次核验范围是配置中心 SDK 接入、控制台和原有功能回归。未接入业务数据库、真实通知群或生产集群。

| 验证项 | 发布前测试记录（不等于生产验收） |
|---|---|
| Go 乱序回归 | 60 个顶层用例通过，其中服务端 54 个、自研客户端 6 个，语句覆盖率 80.3% 和 85.6%。包括角色权限、审批、灰度、历史、归档、备份、旧库迁移和 7 个常规 Nacos 用例 |
| 竞态检测 | 同一组 60 个顶层用例通过，含子测试共 88 条通过记录，无数据竞态报告。Windows 使用 Zig 0.14.1 固定一次性测试程序映像基址以兼容本机 TSan，发行程序使用常规 CGO_ENABLED=0 构建 |
| [官方客户端](nacos-verification.txt) | 11 组 SDK 与框架组合通过，包括 Java 1/2/3、Go 1/2、Python 1/2、Spring、Node 和 .NET 的两种模式。另测 Go 2.3.6 只读 app 跨入口重启的补同步。Spring 还用界面所示的三个环境变量占位符独立复验加载和 `@RefreshScope` 刷新 |
| 鉴权与数据 | 具名令牌撤销、用户停用、密码重置、临时密码限制、不同库票据隔离、跨实例复核、事务内撤权、受保护空间和灰度拒绝写入。16 个并发请求使用同一旧 MD5，只有 1 个更新成功。中文与 CRLF 原样保存，保留 SHA-256 |
| 网络与推送 | HTTPS 与 gRPC TLS 单独通过 Go 客户端证书验证。双向流隔离、两种通知确认帧、批量越权拒绝、取消释放和原生 SSE 共存通过。独立慢客户端实测见下文 |
| [并发和限制](nacos.md) | 500 个 HTTP 长轮询和 500 条 gRPC 连接，分批和集中拨号各三轮，全部登记后每轮 1,000 个通知均收到并释放资源。首次集中无重试有连接被拒，集中模式三轮分别发生 739、667、671 次 TCP 重试 |
| Chrome 回归 | 新库首次登录改密和六套脚本共 31 组通过。切换命名空间和详情页的 Spring 参数正确。另测 [接入指南](screenshots/guide.png) 1440、390、375、320 像素无横向溢出，剪贴板按 Windows 换行规则比对一致。axe-core 4.14.1 扫描 25 个页面和弹层，自动违规 0 项，仍需读屏及对比度人工复核 |
| 构建与模板 | TypeScript、Vite 构建、Go vet、模块校验和 tidy 差异检查通过。Kubernetes 默认和开启 SDK 的模板均解析出 4 个对象，校验镜像版本、容器参数与 Service 端口映射。未向 Kubernetes API 提交 |

**回归过程中的一次 503**。较早一轮在手机布局恢复配置后读取历史版本时收到 503，服务端同时记录 PostgreSQL 刷新超时。相同实例重跑该业务流程以及新库完整回归均通过。单后端测试桥、系统负载等因素未能独立归因。没有放宽生产就绪检查。目标环境仍需监测刷新耗时、连接池等待和 503。

**额外慢客户端测试**。在真实回环 gRPC 上固定 64 KiB 流窗口，模拟两个客户端。第一个订阅 1,500 个键后停止读取，直接触发观察者通知，约 10.02 秒后回收全部订阅。第二个读取后不发送 ACK，约 39.99 秒后被服务端关闭。服务端对超过 30 秒未确认的推送每 10 秒检查一次。该测试使用独立标签，未计入上面的 60 项。

**未覆盖项**。常规回归跳过的浏览器、官方 SDK 和重连已单独执行。原生 `TestLoad` 本轮未重跑，`TestNativeNotification` 需要独立原生 PostgreSQL 会话，未执行。PGlite 使用单个物理会话，不能验证实际刷盘、多后端通知、生产网络或故障转移。官方 SDK 的 TLS 设置未逐项测试。更多边界和复验步骤见 [SDK 兼容矩阵](nacos.md) 与 [联调工程](../tools/interop/README.md)。

## 从当前源码复验原生功能

普通 Go 测试在没有 `VELA_TEST_DATABASE_URL` 时跳过需要数据库的用例。Git 检出后先按 [README](../README.md) 构建控制台。完整发行包和独立源码包已附前端构建。使用隔离 SQL 测试前先安装测试依赖。

```powershell
npm --prefix e2e ci --ignore-scripts --no-audit
```

```powershell
go test -tags wasmqa -shuffle=on -count=1 -v -timeout=260s -cover ./...
```

单独运行隔离负载时，在测试进程设置 `VELA_LOAD=1` 和 `VELA_LOAD_SECURE=1`，不设置 `VELA_FAN_ONLY` 或 `VELA_MIX_ONLY`，执行：

```powershell
go test -count=1 -tags wasmqa -run '^TestLoad$' -timeout 300s -v .
```

浏览器验收必须使用隔离测试服务。装好 Chrome 后，在第一个终端依次执行：

```powershell
$env:VELA_QA_BROWSER = '1'
```

```powershell
$env:VELA_QA_PORT = '8795'
```

```powershell
go test -count=1 -tags wasmqa -run '^TestConsoleAcceptance$' -timeout 45m -v .
```

从该进程首次启动日志查看 `initialPassword`，本机浏览器访问 `http://127.0.0.1:8795/` 用 admin 完成首次改密后注销。仅为该轮测试设置随机密码。**另开终端**在源码目录执行以下命令，输入刚设置的测试密码，勿使用正式凭据。驱动仅访问 8795，截图写入 `.qa/`。

```powershell
$env:VELA_QA_PASSWORD = [System.Net.NetworkCredential]::new('', (Read-Host '本轮验收密码' -AsSecureString)).Password
```

```powershell
node e2e/accounts.cjs
```

```powershell
node e2e/navigation.cjs
```

```powershell
node e2e/edge.cjs
```

```powershell
node e2e/postgres.cjs
```

```powershell
node e2e/controls.cjs
```

```powershell
node e2e/accessibility.cjs
```

完成后停止测试服务并清除环境变量：

```powershell
Remove-Item Env:VELA_QA_PASSWORD
```

## 仍须在隔离原生 PostgreSQL 环境验证

向测试进程注入专用的 `VELA_TEST_DATABASE_URL`，目标为允许建库的独立测试集群。每个用例创建随机 `vela_test_*` 数据库，结束时删除自己创建的库。严禁使用正式库或共享业务集群。原生测试不要传 `wasmqa` 标签，检查测试输出，确认 [TestNativeNotification](../deployment_test.go) 和 [TestPostgresReplicas](../postgres_test.go) 实际运行。

```powershell
go test -mod=readonly -count=1 -shuffle=on -v -timeout=15m ./...
```

上线前还需在目标拓扑验证原生认证、TLS 和证书校验，多会话锁竞争及 LISTEN/NOTIFY，磁盘持久化、断连、故障切换、恢复演练、长稳负载和容量。本地回归不代替镜像运行、Kubernetes 部署和目标网络策略验收。按[运维清单](operations.md)逐项验收后再切流。
