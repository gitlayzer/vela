<p align="center">
  <img src="docs/brand/vela.svg" alt="Vela 星帆标志" width="120" height="120">
</p>
<h1 align="center">星帆 · Vela</h1>
<p align="center"><strong>面向团队的开源配置中心</strong></p>
<p align="center">多环境 &nbsp;·&nbsp; 审批 &nbsp;·&nbsp; 灰度 &nbsp;·&nbsp; 订阅 &nbsp;·&nbsp; 回滚</p>
<p align="center">
  <a href="https://github.com/gitlayzer/vela/actions/workflows/ci.yml"><img src="https://github.com/gitlayzer/vela/actions/workflows/ci.yml/badge.svg?branch=main" height="20" alt="main 分支 CI 状态"></a>&nbsp;
  <a href="https://github.com/gitlayzer/vela/releases/tag/v0.0.2" title="同名版本发布后可查看发行说明"><img src="https://img.shields.io/badge/source-v0.0.2-3058ED?labelColor=343B43" height="20" alt="源码版本 v0.0.2"></a>&nbsp;
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-256688?labelColor=343B43" height="20" alt="MIT 许可证"></a>
</p>
<p align="center">
  <a href="docs/operations.md">部署手册</a> &emsp;
  <a href="https://github.com/gitlayzer/vela/pkgs/container/vela">容器镜像</a> &emsp;
  <a href="docs/nacos.md">Nacos SDK</a>
</p>

**星帆**把网关路由、缓存策略、功能开关等应用配置集中到一个中文控制台。开发者提交变更，审批人对比差异，应用订阅更新。发布后，团队可以查到谁改了什么，也可以回滚到之前的稳定版本。

![星帆控制台：网关配置 gateway.yaml 已发布，路由配置 routing.json 正在灰度验证](docs/screenshots/console.png)

上图中的 `routing.json` 正在灰度验证新的路由超时设置。你可以先让两台网关实例读取新值，其余实例继续使用正式版本。验证通过后，选择「转为全量」；如果出现异常，选择「撤销灰度」，无需手动改回原值。

## 核心功能

| 功能 | 在星帆里可以做什么 |
| --- | --- |
| **多环境管理** | 用命名空间隔离开发、测试和生产环境，按应用或业务分组。可搜索配置名、说明和正文，也可批量导入、导出。 |
| **编辑与对比** | 校验 JSON、YAML 和 TOML 语法，逐行对比修改前后的内容。多人同时编辑时，星帆会拦截基于旧版本的提交，避免覆盖他人的改动。 |
| **审批与通知** | 为生产空间开启双人审批，提交人不能自批。可指定审批人，通过绑定的飞书或 Lark 群机器人发送待办通知。 |
| **灰度发布** | 在未开启审批保护的空间，按实例名单或比例试用新版本。可随时调整范围、撤销灰度或转为全量。 |
| **配置订阅** | 应用可订阅单条或多条配置，变更后按需获取新值。已有 Nacos 配置客户端可按[兼容清单](docs/nacos.md)接入。 |
| **历史与回滚** | 查看谁在何时改了什么，对比历史版本并回滚。回滚会生成新版本，原有记录仍保留；误删的配置可从回收站恢复。 |
| **权限与审计** | 按角色和命名空间分配查看、提交和审批权限，在审计记录中追溯操作。每个应用的只读令牌可单独签发和撤销。 |
| **账号安全** | 在[账号安全](docs/access.md)查看登录记录、识别当前设备并下线其他会话。管理员可把账号锁定告警发送到指定飞书或 Lark 群，或委派只读安全审计。 |
| **敏感配置** | 预先保护配置键，正文默认隐藏，不参与正文搜索和明文导出。总管理员或授权空间的审批管理员须再次验证本人密码，查看操作可追溯。 |
| **加密与备份** | 配置正文、灰度内容和审批申请加密存储。管理员可下载加密备份，按[恢复手册](docs/operations.md)在独立数据库中恢复。 |

## 快速开始

**从旧版本升级？** v0.0.2 使用 schema 3。请安排维护窗口，先备份原库和数据密钥，按[升级说明](docs/operations.md)迁移并重新授权，再启动新版。

### 源码分支本机试用（无需已发布镜像）

本分支的 `v0.0.2` 是源码版本，不代表 GitHub Release 或 GHCR 镜像已发布。使用 Docker Engine 28+ 和 Compose v2.23.1+（Linux 容器，amd64 / arm64），在本分支仓库根目录构建本机镜像，再按原 [compose.yaml](compose.yaml) 启动。下列命令不推送镜像：

```powershell
docker build -t ghcr.io/gitlayzer/vela:v0.0.2 .
```

```powershell
docker compose pull postgres tools
```

```powershell
docker compose up -d --pull never
```

### 单文件部署（同版本镜像发布后）

确认版本标签和公开镜像均可用后，在空目录执行以下命令（Linux 将 `curl.exe` 换成 `curl`），自动启动 PostgreSQL 17 和内置 Web 控制台的星帆，无需源码、`.env` 或自备证书。

```powershell
curl.exe -fL https://raw.githubusercontent.com/gitlayzer/vela/v0.0.2/compose.yaml -o compose.yaml
```

```powershell
docker compose up -d
```

```powershell
docker compose logs setup vela
```

打开 [本机控制台](https://127.0.0.1:8790)。浏览器会提示自签名证书，先核对 `setup` 日志中的 SHA-256 指纹，再用 `vela` 日志中的 `initialPassword` 登录 `admin` 并立即改密。不要分享日志。仅映射本机 HTTPS，数据库不发布端口。

在同一目录 `docker compose down` 后再启动会保留数据和密码。**不要使用 `down -v`**；请同时备份数据库和 `data-key` 密钥卷，参见[卷、证书与备份](docs/operations.md#compose)。

### 手动部署（自备数据库）

可使用本地编译的程序，或在正式发布后从 [GitHub Releases](https://github.com/gitlayzer/vela/releases) 下载同版本程序或完整包。

准备独立的 UTF-8 PostgreSQL 数据库，建议 PostgreSQL 17 或 18。通过环境或 Secret 注入以下变量，不要将实际值写入仓库。

| 变量 | 用途 |
| --- | --- |
| `VELA_DATABASE_URL` | 包含账号、主机和**数据库名**的 PostgreSQL URI。远程数据库要求 `sslmode=verify-full` |
| `VELA_DATA_KEY` | 独立生成并安全保存的 32 字节随机密钥，用 64 位十六进制表示。所有副本必须一致 |
| `VELA_PUBLIC_URL` | 可选，审批通知使用的控制台 HTTPS 地址 |

以下示例在 Windows 完整包根目录执行。Linux 使用 `./vela-linux-amd64` 或 `./vela-linux-arm64`。已有数据库、备份恢复或旧库迁移，请先阅读[运维指引](docs/operations.md)。

**1. 初始化数据库。** 使用迁移账号执行一次：

```powershell
.\vela.exe -migrate
```

**2. 切换到运行账号。** 由 DBA 应用[最小权限授权脚本](deploy/runtime-grants.sql)，将 `VELA_DATABASE_URL` 换为 `vela_runtime` 连接串，保持数据密钥不变。

```powershell
.\vela.exe -check
```

**3. 启动并登录。**

```powershell
.\vela.exe -listen 127.0.0.1:8790
```

打开 [本机控制台](http://127.0.0.1:8790)。从首次创建 `admin` 的服务日志中读取 `initialPassword`。首次登录必须改密，重启不会重新生成密码。请限制日志访问权限，并妥善保管新密码。

> 容器默认监听 `0.0.0.0:8790`，需挂载 `/tls/tls.crt` 和 `/tls/tls.key`。生产部署请参考 [Kubernetes 模板](deploy/kubernetes.yaml) 与 [TLS、备份和故障恢复清单](docs/operations.md)。

## 应用接入

| 入口 | 默认行为 | 文档 |
| --- | --- | --- |
| 原生 HTTP / SSE | 控制台共用 `8790`，支持 ETag、单键和多键订阅 | [HTTP API](docs/api.md) · [Go 客户端](docs/sdk.md) |
| Nacos 配置 SDK | 默认关闭。示例使用 HTTP `8848` 和 gRPC `9848` | [接入指南与版本矩阵](docs/nacos.md) · [互操作测试](tools/interop/README.md) |

要保留已有 Nacos 配置客户端，请用以下参数**替换**上面的启动命令：

```powershell
.\vela.exe -listen 127.0.0.1:8790 -nacos-listen 127.0.0.1:8848
```

在「权限管理」为每个应用签发独立的只读令牌。以令牌名称作为用户名、令牌原值作为密码，连接 `127.0.0.1:8848`。在「配置详情 → 接入方式」可复制[已填入空间和配置键的 Spring 示例](docs/screenshots/guide.png)。

已验证 Java、Spring Cloud Alibaba、Go、Python、Node.js 和 .NET 的 11 组客户端组合。Node.js 2.6.3 需要额外启用逐请求认证，须先按文档处理 TLS 和日志脱敏。**Vela 只提供配置中心能力，不接管 Nacos 服务注册与发现。**

## 从源码构建

需要 Go 1.25+ 和 Node.js 24。Git 仓库不提交生成的前端文件，请先构建控制台，再编译 Go 服务。

```powershell
npm --prefix frontend ci
```

```powershell
npm --prefix frontend run build
```

```powershell
go build -mod=readonly -trimpath -o vela.exe .
```
