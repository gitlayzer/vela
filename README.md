<p align="center">
  <img src="docs/brand/vela.svg" alt="Vela 星帆标志" width="120" height="120">
</p>
<h1 align="center">Vela · 星帆</h1>
<p align="center"><strong>用 Go 和 PostgreSQL 管理应用配置，发布前能审批，发布后能追溯、能回滚。</strong></p>
<p align="center">
  <a href="https://github.com/gitlayzer/vela/actions/workflows/ci.yml"><img src="https://github.com/gitlayzer/vela/actions/workflows/ci.yml/badge.svg?branch=main" alt="CI"></a>
  <a href="https://github.com/gitlayzer/vela/releases/tag/v0.0.1">v0.0.1</a> ·
  <a href="https://github.com/gitlayzer/vela/pkgs/container/vela">容器镜像</a> ·
  <a href="docs/operations.md">部署手册</a> ·
  <a href="docs/nacos.md">Nacos SDK</a> ·
  <a href="LICENSE">MIT</a>
</p>

Vela 把中文 Web 控制台和配置服务打包进同一个可执行文件。多个实例共享 PostgreSQL，读取走内存快照，配置提交后按键通知订阅者。无需额外部署 Redis、消息队列或前端服务器。

![Vela 配置列表：在同一命名空间查看已发布和灰度中的配置](docs/screenshots/console.png)

## 一条配置如何上线

1. **编辑与比较**：用命名空间、分组和 Data ID 定位配置。校验 JSON、YAML、TOML 等格式，比较改动。旧版本提交发生冲突时不会覆盖新内容。
2. **审批或灰度**：开发者可以指定审批人，通过飞书或 Lark 通知。受保护空间强制双人审批；未保护空间可按实例或比例灰度。
3. **分发与回滚**：客户端通过 SSE、HTTP 长轮询或 gRPC 收到变更。每次发布保留作者和历史版本，回滚会创建新版本，误删的配置可以从回收站恢复。

## 快速开始

从 [GitHub Releases](https://github.com/gitlayzer/vela/releases) 下载适合系统的程序或完整包。容器镜像支持 **Linux amd64 / arm64**，Docker 会按主机架构选择对应镜像。

```powershell
docker pull ghcr.io/gitlayzer/vela:v0.0.1
```

```powershell
docker run --rm ghcr.io/gitlayzer/vela:v0.0.1 -help
```

### 首次安装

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

[GitHub Actions](.github/workflows/ci.yml) 在分支推送和 Pull Request 上检查代码、运行测试并构建双架构镜像，**不会推送镜像**。只有推送与 [VERSION](VERSION) 一致的 `vX.Y.Z` 标签，并且全部检查通过，才会发布对应版本的 GHCR 镜像和 GitHub Release。详见[发布说明](docs/releasing.md)。

## 进一步阅读

- [架构与一致性](docs/architecture.md) · [账号、审批和通知](docs/access.md) · [测试方法与边界](docs/validation.md)
- [部署、升级与灾备](docs/operations.md) · [原生 Go 订阅示例](examples/watch/main.go) · [Nacos 联调记录](docs/nacos-verification.txt)

Vela 采用 [MIT 许可证](LICENSE)。第三方组件的许可证与声明见 [THIRD-PARTY-NOTICES.txt](THIRD-PARTY-NOTICES.txt)。
