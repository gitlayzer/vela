# Go SDK 读取、订阅与离线启动

已使用 `nacos-sdk-go` 的服务可以保留原 SDK，按 [Nacos 接入说明](nacos.md) 配置单独的 SDK 地址。以下内容适用于 Vela 的[原生 Go 客户端](../client/)，它只依赖 Go 标准库。

```powershell
go get github.com/gitlayzer/vela/client@v0.0.1
```

在 Go 文件中导入 `github.com/gitlayzer/vela/client`。以下 ID 需要按已有实际配置替换。服务上线后，可用[完整示例](../examples/watch/main.go)订阅网关、日志和开关配置，按 Ctrl+C 退出。示例只打印标识、版本、删除标记和字节数，不打印正文或令牌。

```sh
go run ./examples/watch -instance gateway-01 -also prod/common/logging.properties -also prod/common/feature-flags.json
```

应使用 HTTPS 和按命名空间授权的应用令牌。将 `BaseURL` 指向最终服务地址，SDK 默认不跟随重定向，以防凭证或正文跨作用域传递。示例从环境变量 `VELA_READ_TOKEN` 读取令牌。不指定 `-also` 时仍走原单键 `Watch`。

## 读取和热更新

```go
c := client.Client{
    BaseURL:  baseURL,
    Token:    os.Getenv("VELA_READ_TOKEN"),
    Instance: "gateway-01", // 可选，稳定实例 ID；留空读取常规版本
}
keys := []client.Key{
    {Namespace: "prod", Group: "gateway", DataID: "api-gateway.yaml"},
    {Namespace: "prod", Group: "common", DataID: "feature-flags.json"},
}
err := c.WatchMany(ctx, keys, func(k client.Key, v client.Value) error {
    if v.Deleted {
        return removeOrUseDefaults(k) // 业务决定如何处理未创建和删除
    }
    return validateAndReplace(k, v.Content) // 校验成功后再原子替换应用内对象
})
```

- `c.Get(ctx, key, etag)` 返回 `(Value, changed, error)`。首次传 `""`，之后传**该键、该实例**上次的 `ETag`；`changed=false, err=nil` 表示无需更新。每次读取最多 10 秒，正文最多 1 MiB。带有效版本和 ETag 的 404 是正常状态：`Deleted=true`，未创建时 `Version=0`，删除后保留非零版本。
- `c.Watch(ctx, key, func(client.Value) error)` 订阅一个键；`WatchMany` 在一条 SSE 连接上订阅 1–128 个不同的完整键。重复键、空列表和非法名称在发请求前报错。所有命名空间都必须有权限，否则整条流被拒绝。若反向代理限制请求行长度，请分批订阅。
- `Instance` 通过 `X-Vela-Instance` 同时发送到 SSE 和正文 GET。灰度切换可能只改变 ETag、不改变 `Version`；**不要用版本号过滤回调**。实例标识用于选取配置，不是授权凭证。
- 每键首次返回当前状态，以后按 ETag 去重。所有键的回调串行执行，慢回调会延迟其他键；各键不是一次事务快照。回调错误原样返回，取消上下文结束整条订阅。回调必须自行及时返回，SDK 不会强制中断正在执行的回调。

## 断线与重同步

`GET /v1/watch?key=prod/gateway/api-gateway.yaml&key=prod/common/feature-flags.json` 每次建连先发每个键的当前状态，之后仅发送受影响键的提示，例如：

```text
data: {"key":"prod/common/feature-flags.json","version":3,"deleted":false}

```

提示不含正文。新版 SSE 还包含 `generation`，SDK 在条件 GET 和重连时带上已观察的最大提交序号，避免负载均衡将取值路由到一个还未同步该通知的实例。数据库回退到旧备份后，应核查业务版本、隔离旧缓存并重启订阅端。SDK 仅对订阅列表里的键执行条件 GET；每 15 秒收到 `: ping` 时再逐键校准。断线重连保留各键 ETag，可跳过中间版本，不是可回放的事件队列。每次多键订阅只占用一个服务端流名额，但仍需为 GET 预留连接；自定义 `Client.HTTP` 时不要给整条 SSE 设置短 `Timeout` 或将 `MaxConnsPerHost` 限为 1。

同一进程内，发往同一源的订阅建连和取值合计最多有 64 个请求同时进行。收到 SSE 响应头就释放建连名额，取值读完后释放名额。已连接的订阅和业务回调不占用名额。等待时可取消，最后一个订阅退出会回收该源的计数。直接调用 `Get` 不受此限制，跨进程也不共享名额。

网络中断、流静默 45 秒、HTTP 429 或 5xx 会重试。重连采用带抖动的指数退避；多键流中单个键暂时读取失败时，其他键继续处理，失败键在后续提示或心跳时重试。401、403 等不可重试状态返回 `client.StatusError`，可用 `errors.As` 判断。遇到协议错误或回调错误应先排查原因，不要无条件循环重试。

## 可选：加密的最后可用快照

**默认不读写磁盘。** 仅对允许离线启动的配置，在调用 `Watch` 或 `WatchMany` 前显式设置下列字段。`Get` 始终只读远端，未经过业务校验的结果不会自动落盘。

```go
c.Snapshots = &client.SnapshotCache{
    Dir:    privateDir,                 // 应用独占、受操作系统权限保护的目录
    Scope:  "gateway/prod/service-a",   // 每个应用、环境、实际用户分别设置
    Key:    keyFromSecretStore,         // 32 个随机字节，跨重启保留，独立于令牌和缓存目录
    MaxAge: 30 * time.Minute,
}
```

1. 每个键优先读远端。只有回调返回 `nil`，才会保存该远端值；成功处理的删除或未创建状态也会覆盖旧正文。使用 AES-GCM 认证加密，先写同目录临时文件、同步并关闭后再重命名。写入错误会结束订阅，此时应用的回调已成功，磁盘上可能仍是旧快照。每个作用域和键建议只使用一个写入者。
2. 本次订阅尚未收到某键的值且遇到暂时不可用时，才尝试该键的快照。`!v.CachedAt.IsZero()` 表示离线值，业务可检查时间并拒绝。缓存命中后仍会重连校准，同一 ETag 不会重复回调。401、403、回调拒绝、正常删除均不会触发回退。过期、时间在未来、损坏、缺失或解密失败的文件按未命中处理。
3. `MaxAge` 必须为正，从保存的远端值时间算起；重读缓存和 304 不延长有效期。它只限制**离线加载时**的年龄，不会定时撤销应用中已经生效的值。权限、吊销等必须实时生效的配置应禁用离线回退，或由业务另设失效机制。
4. 缓存绑定 `BaseURL`、`Token`、`Instance`、`Scope`、密钥及完整配置键，文件名不包含明文凭证。自定义 HTTP 认证、客户端证书或共享令牌背后的用户无法由 SDK 自动识别，必须用不同 `Scope` 隔离。切换身份时停止旧订阅并建立新客户端；撤销权限时同时清理旧缓存或轮换密钥，离线进程无法获知远端刚发生的撤销。
