# a2a Bug 审核

范围：`a2a/` 及子目录，只有 `a2a/remote` 一个包，是客户端。服务端在 `management/a2a`，由 `management-sub.md` 覆盖。

## 结论

> 主会话复核（12-28-2026 22:36:41）：3 条均重跑复现，源码一致，定级不变。02 中“管理端拒绝核对”仍为读码确认。移交给 mcp 的同类问题已复现，记为 mcp-06。存疑项未复核。

P1×2、P2×1，三条均已复现。

1. `a2a-01`：带 `task_id` 的持久发送在等待人工输入后恢复时，对端查询失败一次，整个操作就永久失败，人工输入送不到对端。
2. `a2a-02`：消息已送达但响应丢失时，记录成“结果已知的失败”。宿主只允许重试已知失败时也会重发，管理端则拒绝人工核对。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `a2a/remote/client.go` | 496 | 是 | a2a-01、a2a-02、a2a-03 |

包内 6 个测试文件也已读过，用于判断既有约定。

## 发现

复现测试在 `/private/tmp/claude-501/s/187260844782/scratchpad/a2a/`（临时目录），用包内的 `newFakePeer` 作对端，由自定义 `RoundTripper` 注入故障。命令：

```
go test -overlay=/private/tmp/claude-501/s/187260844782/scratchpad/a2a/overlay.json -count=1 -v -run '^TestZZ' ./a2a/remote/
```

### a2a-01 恢复带 task_id 的持久发送时，实时归属查询失败会让操作永久失败

- 严重度：P1
- 证据级别：已复现
- 位置：`a2a/remote/client.go:396-400`（对照 `419-420`、`469`）
- 触发条件：工具启用 `WithDurableInput`；模型用 `task_id` 接续任务；对端返回 input-required，运行暂停；宿主带人工输入恢复时，`GetTask` 失败一次（网络抖动、对端重启，或对端已清理该任务）。
- 实际：`ownedTask()` 在 `sendDurable` 之前执行，不进日志，每次重入都实时查询。查询失败的错误直接返回，外层记录由 `waiting` 变成 `failed/execution`（`core/durable/operation.go:505-506`）。该工具默认不重试失败，对端恢复后再次恢复只得到 `needs host attention (execution)`。人工输入没有发出，而首次发送其实早已完成。
- 预期：`WithDurableInput` 的 godoc 写明 “completed sends are replayed, not resent”（`client.go:270-271`）。首次发送已在日志中，恢复应直接回放并发出输入；即使查询失败，也应能再次恢复。
- 复现：`TestZZResumeGetTaskFails`。先建任务，再持久发送至等待；第一次恢复让 `GetTask` 返回 `connection refused`，第二次恢复时对端正常。对照组只少传 `task_id`。

```
对照_不带task_id  第一次恢复: waits=1 ... sent=3
对照_不带task_id  第二次恢复: waits=1 ... sent=3
带task_id        第一次恢复: waits=0 err=failed to send HTTP request: Post "http://127.0.0.1:64031/rpc": connection refused sent=2
带task_id        第二次恢复: waits=0 err=operation "tool/c2" needs host attention (execution) sent=2
--- FAIL: TestZZResumeGetTaskFails/带task_id
```

- 修复方向：把归属检查移进 `a2a/send/0` 的执行函数，只在真正首次发送前查询。已完成的发送回放时不再查询。移动后检查失败仍会记为首次发送失败，与现状一致。contextId 已在发送意图中，换会话恢复仍会被意图比对拒绝。

### a2a-02 响应丢失的发送被记为结果已知的失败

- 严重度：P1
- 证据级别：已复现（错误分类与重发）；管理端拒绝核对为读码确认
- 位置：`a2a/remote/client.go:417`、`423`、`469-475`
- 触发条件：持久运行中，对端已收到并处理 `SendMessage`，但响应前连接被重置。默认工具与 `WithDurableInput` 都受影响。ctx 自身超时或取消不受影响，`durable.Do` 会识别。
- 实际：传输错误原样返回，没有包装 `durable.ErrEffectUnknown`，记录为 `failed/execution`。后果有两个：
  1. 宿主设 `DurablePolicyOverride{MaxAttempts: 2, RetryFailed: true}`、不设 `RetryInterrupted` 时，重入会再发一次。两次消息 ID 相同，按消息 ID 去重的对端不会重复执行；不去重的对端会产生重复副作用。
  2. `OperationRecord.Interrupted()` 对它返回 false（`core/durable/operation.go:546-554`），`management/adapters/native_reconcile.go:125` 因此以冲突拒绝人工核对。
- 预期：`docs/guides/EXECUTION_CONTRACT.md:188` 要求可能已生效的调用返回包装了 `ErrEffectUnknown` 的错误；`RetryFailed` 的 godoc 限定“结果已知的普通失败”（`core/durable/operation.go:76-82`）；`sendDurable` 自己的注释也写明结果未知时交由宿主处理（`client.go:451`）。
- 复现：`TestZZLostReply` 与 `TestZZLostReplyRetryFailed`。

```
默认工具           重入: err=operation "tool/c1" needs host attention (execution) kind=execution 对端收到=1
WithDurableInput  重入: err=operation "tool/c1" needs host attention (execution) kind=execution 对端收到=1

--- FAIL: TestZZLostReplyRetryFailed
第 1 次 messageId=goagent-msg-49dbf42c...
第 2 次 messageId=goagent-msg-49dbf42c...
should have 1 item(s), but has 2；结果不明的发送不应按已知失败重发，err=<nil>
```

- 修复方向：`SendMessage` 的错误默认包装 `ErrEffectUnknown`，只有能确定未生效的才保留普通失败，例如对端明确返回的协议拒绝、连接未建立。`CancelTask` 走同样的错误路径，一并处理。

### a2a-03 Agent Card 的接口列表含 null 时 Connect 崩溃

- 严重度：P2
- 证据级别：已复现
- 位置：`a2a/remote/client.go:172-173`
- 触发条件：远端返回的 Agent Card 含 `"supportedInterfaces":[null]`，或在正常接口之外混入 `null`。
- 实际：过滤函数对 nil 的 `*a2a.AgentInterface` 取 `i.URL`，发生空指针 panic。`Connect` 不做 recover，调用方未处理时宿主进程退出。名片来自远端，属于不可信输入。
- 预期：忽略无效接口；没有可用接口时返回 `KindInvalidConfig`，与 `176-178` 行一致。
- 复现：`TestZZNullInterface`。

```
zz_review_test.go:27: Connect panic: runtime error: invalid memory address or nil pointer dereference
--- FAIL: TestZZNullInterface (0.00s)
```

- 修复方向：过滤条件加上 `i == nil`。

## 存疑

- 响应体没有大小上限。SDK 的 JSON-RPC 正常响应用 `utils.DecodeJSON` 直接解码，`Connect` 也没有加限制，恶意对端可能耗尽内存。没有找到承诺上限的契约，宿主也可以在自己的传输层限制，所以不列为发现。最短验证步骤：让对端持续输出一个超长字符串，观察内存；再由维护者确认上限该由谁负责。

## 已排除

- 远端错误文本不带污点进入模型：`builder/tool_events.go:599-611` 只给模型错误类别与公开文本，不含错误原文。
- 远端结果未标污点：未登记的 `Remote` 工具按高危且不可信处理；宿主可用 `MetadataOverrides` 关闭，godoc 已说明。
- 跨源重定向或名片地址带出凭据：两处都只允许同源，`redirect_test.go` 有覆盖。
- 主体默认外发：现在需显式开启，过滤器拿到的是副本。
- 跨会话、跨租户串用任务：contextId 由租户、主体、工具名与会话派生并带长度前缀，操作前比对。
- 名片中的接口租户：同源的对端声明自己的路由，不影响本地归属判断。
- `input: null` 能通过第 382 行：实测发出 `data:null`，SDK 把显式 null 视为合法内容，schema 也不限制类型。
- 取消操作崩溃后重复执行：默认策略与 `WithDurableInput` 的外层都不会在尝试次数用尽后重跑。
- 需要授权（AUTH_REQUIRED）时不暂停：godoc 只承诺处理 input-required，任务会原样返回。
- 工具成功但任务业务失败：指南写明成功只代表协议请求成功。
- 恢复时会话或外发设置变化返回冲突：godoc 与 CHANGELOG 已声明。
- 轮询、流式与续接：本包的工具不使用流式，只返回官方客户端，相关行为属于 SDK。

## 移交

- `mcp/remote/client.go:385-388`、`403-409`：远端调用错误同样没有包装 `ErrEffectUnknown`，注释却写“结果未知时交由宿主处理”，与 a2a-02 同类。只读过代码，未复现，请 `mcp` 审核确认。
