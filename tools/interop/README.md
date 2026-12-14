# 复验 Nacos 配置 SDK

以下命令供 Windows x64 PowerShell 在源码根目录执行。使用隔离测试机或临时工作目录，先安装 Go 1.25+、Node.js 24、npm 和所选语言的工具链。正式服务不依赖测试客户端。仅执行检查过的测试程序，`--` 后的进程将获得一次性测试账号。不要提供真实数据库地址、应用令牌或管理员密码。SDK 可能生成本地快照与日志，测试后按敏感数据处理。

## 一次性测试服务

```powershell
npm --prefix e2e ci --ignore-scripts --no-audit --no-fund
```

```powershell
New-Item -ItemType Directory -Force .qa
```

```powershell
go test -tags wasmqa -c -o .qa/interop.exe .
```

每次执行 `TestNacosExternal` 都会新建独立 PGlite 库、回环端口对、`sdk-test` 空间和临时发布账号。由[夹具](../../nacos_interop_test.go)注入 `NACOS_ADDR`、`NACOS_NAMESPACE`、`NACOS_USERNAME`、`NACOS_PASSWORD`。测试入口显式允许人员登录、写入和逐请求认证，服务退出时销毁。客户端在 `DEFAULT_GROUP` 生成唯一键。成功要求客户端退出码为零，并核对服务端历史中的删除标记、作者、分组和来源。普通根模块测试不自动下载或运行这些客户端。

## Go 1.1.6 与 2.3.6

```powershell
go -C tools/interop/gov1 build -mod=readonly -o ../../../.qa/gov1.exe .
```

```powershell
go -C tools/interop/gov2 build -mod=readonly -o ../../../.qa/gov2.exe .
```

```powershell
& .\.qa\interop.exe -test.v -test.run '^TestNacosExternal$' -sdk-interop -- .\.qa\gov1.exe
```

```powershell
& .\.qa\interop.exe -test.v -test.run '^TestNacosExternal$' -sdk-interop -- .\.qa\gov2.exe
```

[重连测试](../../nacos_reconnect_test.go)只使用第二代客户端，自动切换至只读 `app`。原生 API 连续发布，测试过程中关闭并重开同一对 SDK 端口，要求不重启客户端也能补取离线数据。

```powershell
& .\.qa\interop.exe -test.v -test.run '^TestNacosReaderReconnect$' -sdk-interop -- .\.qa\gov2.exe
```

## Java 和 Spring

参考 [JDK 17 和 Maven 构建步骤](java/README.md)。分别编译运行 Java 1.4.8、2.5.5、3.3.1 三组客户端和 Spring Cloud Alibaba 2023.0.3.4。Spring 组使用接入指南中的三个环境占位符并核对动态刷新。

## Python

每种传输使用独立虚拟环境。使用 Python 3.14 时事先确认依赖有适合本机的二进制包。

```powershell
python -I -m venv .qa/py-http
```

```powershell
& .\.qa\py-http\Scripts\python.exe -I -m pip install -r tools/interop/py/requirements-http.txt
```

```powershell
& .\.qa\interop.exe -test.v -test.run '^TestNacosExternal$' -sdk-interop -- .\.qa\py-http\Scripts\python.exe -I -X utf8 tools/interop/py/interop.py http
```

```powershell
python -I -m venv .qa/py-grpc
```

```powershell
& .\.qa\py-grpc\Scripts\python.exe -I -m pip install -r tools/interop/py/requirements-grpc.txt
```

```powershell
& .\.qa\interop.exe -test.v -test.run '^TestNacosExternal$' -sdk-interop -- .\.qa\py-grpc\Scripts\python.exe -I -X utf8 tools/interop/py/interop.py grpc
```

## Node.js

使用官方 `DataClient`，不启动集群包装器的额外 IPC 监听。该版本会在 HTTP 请求上附带账号密码，注意[传输和日志要求](../../docs/nacos.md)。

```powershell
npm --prefix tools/interop/node install --ignore-scripts --no-audit --no-fund
```

```powershell
& .\.qa\interop.exe -test.v -test.run '^TestNacosExternal$' -sdk-interop -- node tools/interop/node/interop.cjs
```

## .NET 10

```powershell
dotnet build tools/interop/dotnet/Interop.csproj -c Release -o .qa/net-interop
```

```powershell
& .\.qa\interop.exe -test.v -test.run '^TestNacosExternal$' -sdk-interop -- dotnet .qa/net-interop/Interop.dll
```

```powershell
& .\.qa\interop.exe -test.v -test.run '^TestNacosExternal$' -sdk-interop -- dotnet .qa/net-interop/Interop.dll --http
```

## 协议负载与慢连接

以下测试直接使用 HTTP 和 gRPC 协议客户端，独立于上述 11 组 SDK。先用 `1` 分批建连，再将变量改为 `burst` 重跑同一命令。每轮 500 组连接对。前者不重试，后者仅 TCP 拨号失败时最多重试三次。注意 Windows 本机同时拨号的失败与重试数。

```powershell
$env:VELA_NACOS_LOAD = '1'
```

```powershell
go test -tags wasmqa -count=3 -run '^TestNacosFanout$' -v -timeout 180s .
```

```powershell
Remove-Item Env:VELA_NACOS_LOAD
```

以下额外用例采用真实 HTTP/2 流控窗口和服务端计时器，约需 40 秒。它直接触发内部变化通知，独立验证停止读取和不回 ACK 两种资源回收路径。

```powershell
go test -tags wasmqa,nacossoak -count=1 -run '^TestNacosSlowConsumers$' -v -timeout 90s .
```

参阅[版本记录](../../docs/nacos-verification.txt)和[服务端验收](../../docs/validation.md)。发行源码只含探针与依赖声明。实际联调还使用了本机隔离的依赖缓存、临时工作目录和运行环境，未将语言工具链、第三方缓存或本机账号材料随包分发。
