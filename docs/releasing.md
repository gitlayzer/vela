# 版本和发布

[CI 工作流](../.github/workflows/ci.yml) 通过 GitHub Actions 自带的 `GITHUB_TOKEN` 发布，不需要向仓库添加个人令牌。分支与 PR 只获得代码读取权限。仅发布镜像的作业具有 `packages: write`，仅创建 Release 的作业具有 `contents: write`。

| 事件 | 代码检查与测试 | 双架构镜像 | GitHub Release |
| --- | --- | --- | --- |
| 推送 `main` 或任意其他分支、提交 PR | 执行 | Buildx 构建，结果仅在临时 runner，未登录 GHCR | 不发布 |
| 新推送 `vX.Y.Z` 且等于 `VERSION` | 执行并在干净目录重建发行包 | 检查通过后推送同名 GHCR 版本标签，核验两个 Linux 平台 | 镜像核验后发布程序、压缩包和校验清单 |
| 标签删除、已有标签移动、无关标签 | 不触发发布 | 不推送 | 不发布 |

仅推送 `test/compose-deploy` 分支时，另在 GitHub 托管的 Linux amd64 和 arm64 上执行[单文件部署测试](../tools/compose_smoke.py)。测试从空目录匿名拉取 `compose.yaml` 指定的已发布镜像，验证首次改密、配置读写、重建容器后的持久化和缺库保护。此作业不构建或推送镜像，也不参与 `main`、PR 或版本标签的发布条件。

仅推送 `feature/v0.0.2` 时，额外执行双架构候选部署测试。两个托管 runner 分别用 Buildx `--load` 构建本机架构镜像；只拉取 PostgreSQL 和 BusyBox，Vela 必须使用本次构建的镜像，不登录、不推送。单文件启动、重建、缺库保护和敏感读取均在本次临时项目内验证。`checks` 中的[安全门禁](../tools/security_gate.py)要求每项用例实际通过，跳过、缺失或重复均视为失败，结果写入 Actions 摘要。

只有新建版本标签才会触发发布。版本仅接受形如 `v0.0.2` 的三段数字，不允许前导零、预发布或构建后缀。不匹配 `v*.*.*` 的标签不触发工作流；匹配过滤器但版本错误的标签会在版本检查失败。不会创建 `main`、`latest` 或 PR 镜像标签。建议在仓库规则中限制 `v*` 的创建、修改和删除权限，保留工作流和版本变更审查。

## 发布一个新版本

1. 更新根目录的 [VERSION](../VERSION)。Go 直接嵌入此文件，`/v1/status`、控制台及打包脚本使用相同版本。同步更新 `frontend/package.json` 和锁文件的根包版本（不带 `v`）、Kubernetes 的两个镜像、[Compose](../compose.yaml) 共用的星帆镜像、README、Go SDK 与运维文档示例。
2. 运行下方检查，合并版本变更到 `main`。确认目标提交的代码和无推送镜像构建都已通过，再从该提交创建并推送新的版本标签。**不要移动已发布的标签。**
3. 在 GitHub Actions 检查 `publish-image` 和 `release`。首次向 GHCR 发布的包可能默认私有，仓库公开不代表镜像公开。需要匿名拉取时由包管理员确认可见性；私有部署请使用具有包读取权限的凭据。

```powershell
python -I -X utf8 tools/release.py --check
```

在本地构建两个平台的镜像只需启用 Buildx。Node 和 Go 编译阶段在构建机原生运行，Go 按目标架构交叉编译，最终镜像为非 root 的 `scratch`，无需模拟执行 arm64 程序。以下命令不向仓库推送镜像。

```powershell
docker buildx build --platform linux/amd64,linux/arm64 --output type=oci,dest=vela-images.tar .
```

## 本地打包

按 [README](../README.md) 构建前端后，从项目根目录执行。需要 Python 3.10+、Go 和 npm。脚本只打包允许的文件，在临时目录解压并重建前端，逐字节核对后编译 Windows amd64、Linux amd64 和 Linux arm64，运行 Go 测试并检查 ZIP 完整性。`dist/` 中会生成独立程序、带控制台的源码包、完整包和外部 SHA-256 清单。GitHub 自动生成的源码快照不含预构建的 `public/`，不等于带控制台的源码包。

```powershell
python -I -X utf8 tools/release.py
```

镜像和二进制都不包含数据库、数据密钥或初始管理员密码。部署时请参考[运维指引](operations.md)。
