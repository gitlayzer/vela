# Vela 原生 HTTP 接口

本页描述原生 HTTP 入口。[Nacos 配置协议](nacos.md) 使用独立端口和票据。

普通 API 客户端除 `POST /v1/login`、静态页和健康检查外，所有调用都带 `Authorization: Bearer <token>`。有请求体时发送 UTF-8 `application/json` 对象。未知字段、多个对象和空请求不被接受。下文以 `K` 表示 `/v1/configs/{namespace}/{group}/{dataId}`。三个标识区分大小写，分别匹配 `^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}$`。路径不要转义有效字符。组随配置出现。所有时间为 RFC 3339。

## 控制台浏览器会话

内置控制台使用独立的同源模式，不与 `Authorization` 混用。`POST /v1/login` 额外带 `X-Vela-Console: 1` 时只返回 `{name,sessionId,mustChange,expiresAt}`，凭据由浏览器保存在仅当前主机的 `HttpOnly; SameSite=Strict; Path=/v1/` Cookie 中。`GET /v1/session` 同样带 `X-Vela-Console: 1`，只读取当前会话元数据；无有效会话返回 204，服务暂不可用时返回 503。此接口不延长会话，不创建新会话。

其余控制台请求带 `X-Vela-Console: <sessionId>` 和匹配的 Cookie。`sessionId` 是公开绑定标识，不能单独认证。旧标签页绑定不匹配返回 401。首次改密限制、权限变更、注销和到期规则与普通用户会话一致。不要在应用或 SDK 中使用控制台 Cookie。

## 用户与审批通知

登录和改密示例中的字段名代表 JSON 对象属性。请勿把密码、临时密码、会话或渠道地址置于 URL、前端持久存储或日志中。管理员初始化是服务首次成功创建账号时的唯一日志例外。

| 接口 | 请求与行为 |
|---|---|
| `POST /v1/login` | 无 Authorization，`{name,password}` → `{token,mustChange,expiresAt}`。其余接口将 `token` 放到 Bearer 请求头。`mustChange=true` 时只允许以下两个接口 |
| `POST /v1/password` | `{currentPassword,newPassword}`，成功 204，撤销本人所有会话，包括本次会话 |
| `POST /v1/logout` | `{}`，注销当前会话，成功 204 |
| `GET /v1/users` | 仅 admin。返回账号数组，每条包含 `name,role,spaces,disabled,mustChange,version,createdAt` |
| `POST /v1/users` | 仅 admin。`{"name":"release-qa","role":"publisher","spaces":["public"]}` → 201，`{user,temporaryPassword}`，密码只返回一次 |
| `PATCH /v1/users/{name}` | 仅 admin。`{role,spaces,disabled,version}` → 更新后的账号。传最近一次查询到的 `version`，版本过时需重新获取 |
| `POST /v1/users/{name}/reset` | 仅 admin。`{version}` → `{user,temporaryPassword}`，旧密码和会话失效，必须再次改密。不可重置或停用 admin |
| `GET /v1/users/{name}/channels` | 本人或 admin。返回数组 `id,name,kind,createdAt` 和最近的 `status,attempts`（有投递时）。不含地址、密钥、指纹 |
| `POST /v1/users/{name}/channels` | 本人或 admin。`{name,kind,url,secret}`，`kind` 为 `feishu` 或 `lark`，`secret` 为可选签名密钥。成功 201，返回元数据 |
| `DELETE /v1/users/{name}/channels/{id}` | 本人或 admin。解绑 204，取消未发任务并移除该渠道关联回执。已在网络中的请求无法撤回 |
| `GET /v1/approvers?namespace=public` | 编辑者及以上，返回有审批权、已启用且已完成改密的其他账号数组 `[{name,role}]`。提交时重新验证 |

管理详情、字段约束和通知语义见[账户与授权](access.md)。

## 账号安全与敏感保护

查询接口返回 `{items,more}`，按时间倒序，每页 25 条。`offset` 从 0 起；默认只看本人，`scope=all` 请求全局，`account` 精确匹配账号。所有操作都要求有效且已完成首次改密的人员会话。

| 接口 | 行为与权限 |
|---|---|
| `GET /v1/security/logins` | `result=success/failure/locked` 三选一。返回 `id,account,at,source,device,result,alerts`。只有总管理员和安全审计员可看全局。 |
| `GET /v1/security/devices` | 返回 `id,account,source,device,current,createdAt,lastActive,expiresAt`。`id` 是独立随机设备标识，不能认证。只有总管理员可看全局。 |
| `POST /v1/security/revoke` | `{account,id,confirm:true}` 结束指定设备；改为 `{account,others:true,confirm:true}` 结束该账号除请求者当前设备外的有效会话。仅本人或总管理员，返回 `{ended}`，无可下线设备为 404。 |
| `GET /v1/security/audit` | 总管理员和安全审计员查看安全操作事件，`account` 按操作人筛选。 |
| `POST /v1/security/channel` | 总管理员用 `{id,enabled}` 设置本人渠道的锁定告警。成功 204，渠道列表以 `securityAlerts` 表示启用状态。 |
| `POST K/sensitivity` | 总管理员用 `{sensitive,confirm,expectedVersion}` 设置保护策略；`confirm` 是完整的 `namespace/group/dataId`，首次发布前用版本 0。成功 204，重复或过期操作返回 409。 |
| `POST K/reveal` | 总管理员或本空间审批管理员，提交 `currentPassword` 和 `version`、`grayRevision`、`proposalId` 之一。验证和审计成功返回仅本次有效的 `{content}`，不可缓存。 |

受保护键：人员原文 GET 为 403，列表、历史、版本、灰度和审批返回 `sensitive:true`，省略或清空正文、摘要和说明；正文查询不匹配敏感值，导出略过此键。应用按原有授权读取。权限与告警设置见[账号安全](access.md)。

## 空间

| 请求 | 参数及效果 |
|---|---|
| `GET /v1/spaces` | 返回 `spaces`、`archived`、`principal`、`storage`、`encrypted`。活动项含 `id,name,version,requireApproval,count,deleted,gray`。仅管理员看到已归档空间 |
| `POST /v1/spaces` | `{"id":"qa","name":"质量验证"}`，返回 201。名称最多 40 字，ID 固定，已归档 ID 不可复用 |
| `PATCH /v1/spaces/qa` | `{"expectedVersion":1,"name":"验收","requireApproval":true}`。名称、策略至少指定一项 |
| `DELETE /v1/spaces/qa` | `{"expectedVersion":7,"confirmId":"qa","includeConfigs":true}`。非空空间要求显式确认，写入一批 `archive` 版本 |
| `POST /v1/spaces/qa/restore` | `{"expectedVersion":8,"confirmId":"qa"}`。从归档前的内容创建 `restore` 版本 |
| `GET /v1/spaces/history` | 管理和治理事件，按 `id` 倒序。每页 100 条，下一页用 `before=末项id` |

`expectedVersion` 在空间接口上指**目录中的空间版本**，配置和治理变更也会使它增加。每次操作前重新读取。空间删除限制见[操作步骤](../README.md)。

## 配置与订阅

| 请求 | 参数及效果 |
|---|---|
| `GET /v1/configs?namespace=qa&limit=100&offset=0` | `items,total,groups,grayKeys`，按发布序号倒序。`limit` 为 1–500，省略时直接返回未分页数组。可加 `deleted=true` 只取回收站，`group` 精确筛选，`q` 查名称、组、说明，`content=true` 同时查正文 |
| `GET K` | 返回原文，`ETag`、`X-Vela-Version`、`X-Vela-Format` 响应头。可带 `If-None-Match`，精确匹配返回 304。未创建或已删除返回 404，前者版本 0，后者非零 |
| `PUT K` | `{"expectedVersion":0,"format":"json","content":"{\"limit\":100}","note":"初始化"}`。新建填 0，更新填当前版本。成功返回元数据 |
| `DELETE K` | `{"expectedVersion":1,"note":"暂停使用"}`。保留历史与删除标记 |
| `GET K/history` | 元数据倒序，每页最多 100 条，下一页用 `before=末项version`，游标不含自身 |
| `GET K/revisions/1` | 指定版本的元数据和 `content`。读取前核对键、长度与 SHA-256 |
| `POST K/rollback` | `{"expectedVersion":2,"targetVersion":1,"note":"恢复"}`。目标必须更早且未被标记为删除。若当前已删除则恢复，否则回滚。成功得到 v3 并记录 `from=1` |
| `GET /v1/audit?namespace=qa` | 配置版本日志。可按 `group` 与 `q` 搜索，含作者。每页 100 条，下一页用 `before=末项seq` |
| `GET K/watch` | SSE，立即发送当前版本和删除标记，每 15 秒心跳 |
| `GET /v1/watch?key=qa/g/a&key=qa/g/b` | 复用 SSE，1–128 个互异键。事件带 `key,version,deleted`。客户端收到提示后条件拉取，参见 [Go SDK](sdk.md) |

正文最大 1 MiB。`json`、单文档 `yaml`、`toml` 做语法检查。`text` 和 `properties` 按 UTF-8 保存。业务字段语义需由调用方校验。`note` 最长 200 字。`version` 按配置键递增，`seq` 是跨键审计序号。列表的 offset 不是冻结快照，同时发布时可刷新重取。应用对灰度必须使用同一实例 ID 和对应的 ETag。

## 灰度和审批

| 请求 | 请求体或查询 |
|---|---|
| `GET K/gray` | 返回 `current` 元数据、`gray` 候选或 null、当前节点该键的 `listeners` |
| `PUT K/gray` | `{"expectedVersion":3,"expectedGray":0,"format":"json","content":"{}","note":"试运行","percent":5,"instances":["qa-01"]}` |
| `DELETE K/gray` 或 `POST K/promote` | `{"expectedVersion":3,"expectedGray":9}`，分别撤销、转为全量 |
| `POST K/proposals` | 发布申请带 `operation:"publish"` 和与 PUT 相同的字段。删除用 `delete`，回滚或恢复用 `rollback`，附相应字段。说明必填；顶层可选 `assignee` 为指定审批人用户名。成功返回 201 |
| `GET /v1/releases?namespace=qa` | `mine=true` 仅返回指定给当前账号的申请，`status` 可取 `pending,approved,rejected,withdrawn`。倒序 50 条，`before=末项id`。列表省略申请正文，按 `id` 查询单条返回含正文的数组 |
| `POST /v1/releases/{id}/approve` | `{"reason":"核对完成"}` 或 `{}`。已指定审批人时仅其可批准或驳回；否则由非申请人的审批管理员或总管理员处理。`reviewer` 记录实际处理人。发布和更新状态同事务，期间已变更则返回 409 |
| `POST /v1/releases/{id}/reject` | `{"reason":"请补充说明"}`。驳回其他人的申请，原因必填 |
| `POST /v1/releases/{id}/withdraw` | `{}`，仅申请人可撤回待审批申请 |

创建灰度时 `expectedGray=0`，调整、撤销、转全量均使用最新 `gray.revision`。名单最多 128 个有效标识。比例 0–100，0 时必须有名单。读取及订阅用 `X-Vela-Instance`，名单或稳定分桶任一命中即返回候选，附 `X-Vela-Gray: true`。不提供标识则返回正式内容。实例 ID 由调用方提供，只用于路由。开启审批保护后，发布、删除、回滚与恢复均需经提案。

## 迁移、授权和运维

- `GET /v1/export?namespace=qa` 返回非敏感配置的当前正式内容。`POST /v1/import?namespace=qa` 采用相同结构。`{"schema":1,"items":[{"group":"g","dataId":"a","format":"text","content":"ok"}]}`。最多 500 条，正文合计 4 MiB，外层 JSON 25 MiB。默认仅新建，API 单项可带 `expectedVersion` 受控更新。目标空间须存在，任一冲突或校验失败时整批撤销。
- `GET /v1/tokens`、`POST /v1/tokens`、`DELETE /v1/tokens/{id}` 见[权限矩阵、签发与撤销](access.md)。
- `GET /healthz` 检查进程，`GET /readyz` 检查服务可用性，`GET /leaderz` 检查写入口。后两者未就绪返回 503。`GET /v1/status`、`GET /v1/metrics`、`GET /v1/backup` 需要管理员。指标覆盖原文读取、常规配置写入、对应冲突、当前流数和过载拒绝。治理和批量写入请按事件日志统计。启用兼容入口后，额外提供 `vela_nacos_streams`、`vela_nacos_subscriptions`、`vela_nacos_stream_limit`、`vela_nacos_commits_total`、`vela_nacos_notifications_total`。通知数统计成功写出的 HTTP 变更键和 gRPC 推送帧，不保证客户端已处理。
- 管理 GET（状态除外）从 PostgreSQL 同步后读取。原文、订阅默认使用本地快照，要求强读可加 `X-Vela-Consistency: strong`；对订阅仅在建连时生效。SSE 的 `generation` 及原文响应的 `X-Vela-Generation` 是本次快照提交序号，携带 `X-Vela-Min-Generation` 可避免访问落后副本，无法追上返回 503。`/leaderz` 保留为 `/readyz` 别名，无主从应用节点。`/v1/backup` 返回认证加密的 PostgreSQL 逻辑归档。每个应用实例同时只接受一个备份请求，冲突返回 429 和 `Retry-After`。生成归档和传输各有 5 分钟时限，控制台下载总超时为 5 分钟。请预留临时空间和网络带宽。
- 异常通常为 `{"error":"说明"}`。400 参数无效，401 令牌无效，403 权限或审批要求，404 不存在，409 版本冲突、重复或灰度占用，413 过大，415 媒体类型错误，429 过载，503 节点未就绪或未追上最小序号。遇到 409 或写超时，先读最新版本和审计记录再决定是否重试。
