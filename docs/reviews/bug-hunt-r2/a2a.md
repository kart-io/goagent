# a2a Bug 审核（第二轮）

审核对象：`a2a/remote`（`a2a` 下没有其他 Go 文件）。基线：`git diff 093f5ff1 --stat -- a2a` 无输出，读时 HEAD 为 `3577a8ec`。依赖 `a2a-go` v2.9.0。

## 结论

盲审发现 3 条：P0 0、P1 0、P2 2、P3 1，均已复现。存疑 0 条。

对比后本目录共 4 条成立：P1 2、P2 1、P3 1。两轮一致 2 条，第一轮独有且成立 1 条（`a2a-02`，本轮盲审漏报），第二轮新增 1 条（`a2a-r2-03`）。`a2a-r2-01` 对比后按 P1 计。第一轮没有被否定的发现。

盲审发现按重要性排列：

1. `a2a-r2-01`（P2）：等待输入的接续发送在重新进入时会先请求一次远端，这次请求不进日志；远端恰好短暂不可用，整个工具调用就永久失败，人工输入送不出去。
2. `a2a-r2-02`（P2）：远端 Agent Card 的 `supportedInterfaces` 含 `null` 时，`Connect` 空指针崩溃。
3. `a2a-r2-03`（P3）：归属校验能区分“他人的任务”和“不存在的任务”，与代码注释和文档相反。

盲审合规说明：
- 写完本节以下的盲审内容之前，没有打开第一轮报告、项目纪要，也没有查询 claude-mem；提交记录只用 `git log -1` 取过 HEAD 的哈希与日期。
- 会话中途的钩子自动注入了一批历史标题，其中有第二轮其他目录的完成情况，没有 `a2a` 的发现内容；已忽略。
- `CHANGELOG.md` 作为契约文档读取。

复现命令（在仓库根目录运行，不修改仓库文件）：

```bash
GOWORK=off go test -count=1 -v \
  -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/a2a/overlay.json \
  -run '^TestR2' ./a2a/remote/
```

测试源码：`/private/tmp/claude-501/s/907756126884/scratchpad/r2/a2a/a2a_r2_test.go`。它使用包内已有的 `newFakePeer`、`invoke` 助手。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---:|---|---|
| `a2a/remote/client.go` | 496 | 是 | 3 条发现 |

另读了本目录全部测试（`audit_regression_test.go` 只读了部分）、`core/durable` 的 `operation.go`、`run.go`、`interrupt.go`、`tools/dispatcher_durable.go`，以及 SDK 的客户端、JSON-RPC 传输与 Agent Card 解析。

## 发现

### a2a-r2-01 持久的接续发送在重放前先访问远端，短暂不可用会让等待永久丢失

- 严重度：P2。证据级别：已复现。
- 位置：`a2a/remote/client.go:396-400`（`ownedTask()` 在 `sendDurable` 之前执行，不在任何 `durable.Do` 内）。
- 触发条件：
  1. 工具用 `WithDurableInput` 创建，模型以 `task_id` 调用 `send`，远端返回 input-required，运行暂停。
  2. 在输入到达前或到达时重新进入该调用。同一轮有多个等待时，先恢复其中一个就会重新进入其余的。
  3. 此时 `GetTask` 失败（503、超时，或远端已清理该任务）。
- 实际：`GetTask` 的普通错误使外层工具操作记为 `failed`/`execution`。该操作的策略只有 `Resumable`，没有 `RetryFailed`（`tools/dispatcher.go:305`），所以之后每次进入都返回“needs host attention”（`core/durable/operation.go:447-451`）。远端恢复后，等待和人工输入仍然丢失。
- 预期：`WithDurableInput` 的 godoc 写明“completed sends are replayed, not resent”，`sendDurable` 的注释写明“已完成的发送与已收到的输入从日志回放”（`client.go:450-451`）。首次发送的归属校验已经通过，重新进入时应从日志取结果并继续等待。
- 对照：不带 `task_id` 的发送在同样条件下保持等待，之后正常恢复。
- 定级理由：需要“接续发送 + 重新进入 + 远端短暂故障”同时出现；结果是停下交宿主处理，没有重复副作用，所以不定 P1。

输出：

```text
首次发送（对照）
  不可用期间重入: waits=1 err=operation waiting for host continuation at "tool/c1 > interrupt/a2a/input/0"
  恢复后重入:     waits=1 err=operation waiting for host continuation at "tool/c1 > interrupt/a2a/input/0"
  提交输入:       waits=1 err=operation waiting for host continuation at "tool/c1 > interrupt/a2a/input/1"
带 task_id 的接续发送
  不可用期间重入: waits=0 err=unexpected HTTP status: 503 Service Unavailable
  恢复后重入:     waits=0 err=operation "tool/c1" needs host attention (execution)
  已完成的发送没有回放，等待丢失
  提交输入:       waits=0 err=operation "tool/c1" needs host attention (execution)
  人工输入没有送达远端：发送数 2，期望 3
--- FAIL: TestR2DurableContinuationReentry/带_task_id_的接续发送
```

- 修复方向：持久发送时把归属校验移进第 0 步 `durable.Do` 的回调，放在 `SendMessage` 之前；或单独记为一个可重试的只读子操作。已有日志时不再访问远端。

### a2a-r2-02 Agent Card 接口列表含 null 时 Connect 崩溃

- 严重度：P2。证据级别：已复现。
- 位置：`a2a/remote/client.go:172-175`，回调直接读 `i.URL`，`i` 可能为 nil。
- 触发条件：远端返回 `{"name":"对账代理","supportedInterfaces":[null]}`。SDK 默认解析器只做 `json.Unmarshal`，不检查空元素。
- 实际：`Connect` 触发空指针 panic。`Connect` 内没有 recover，宿主没有自行保护时进程退出。
- 预期：远端数据不合规时返回错误。`Connect` 的 godoc 已把 Agent Card 视为不可信输入（“不能被远端声明的地址引向其他主机”）；没有可用接口时已有的行为是返回 `KindInvalidConfig`。
- 定级理由：发现地址由宿主配置，且要求对端返回畸形数据，不是常规路径，所以定 P2。

输出：

```text
Panic value: runtime error: invalid memory address or nil pointer dereference
github.com/kart-io/goagent/a2a/remote.Connect.func2
    a2a/remote/client.go:173
--- FAIL: TestR2ConnectNullInterface
```

- 修复方向：删除条件改为 `i == nil` 时直接剔除。

### a2a-r2-03 归属校验暴露任务是否存在

- 严重度：P3。证据级别：已复现。
- 位置：`a2a/remote/client.go:353-359`。`GetTask` 的错误原样返回，只有 contextId 不符时才返回统一的 `KindNotFound`。
- 触发条件：远端按 A2A 规范对不存在的任务返回 `TaskNotFound`（-32001），对存在的他人任务返回任务本身。
- 实际：两种情况的错误类别和文字都不同，模型可据此判断某个 `task_id` 是否存在。不存在的任务还会得到 `internal` 类别，宿主不能按 `KindNotFound` 处理。
- 预期：`client.go:347` 注释写明“其他任务与不存在同样拒绝，不暴露是否存在”。
- 定级理由：只泄露存在与否，不返回任务内容，也不会执行取消或发送。

输出：

```text
get 他人任务:    kind=not_found err=A2A 任务不存在或不属于当前会话
get 不存在:      kind=internal  err=task not found
cancel 他人任务: kind=not_found err=A2A 任务不存在或不属于当前会话
cancel 不存在:   kind=internal  err=task not found
--- FAIL: TestR2OwnershipDoesNotRevealExistence
```

- 修复方向：`errors.Is(err, a2a.ErrTaskNotFound)` 时返回与 contextId 不符相同的 `KindNotFound` 错误。其他错误（网络、认证）仍原样返回。

## 存疑

无。

## 已排除

| 候选 | 排除依据 |
|---|---|
| 持久模式下 `cancel` 未进日志，崩溃后会重复取消 | Dispatcher 对可中断工具固定 `MaxAttempts: 1`（`tools/dispatcher.go:304-306`），崩溃留下的 pending 交宿主处理；`cancel` 也不会进入等待。只有宿主主动覆盖重试策略才会重跑 |
| 任务状态为 FAILED、REJECTED 时仍返回 `Success: true` | `docs/guides/PROTOCOL_ADAPTERS.md` 写明工具成功只表示协议请求成功，业务状态由调用方检查 |
| 返回结果中的大整数丢精度 | 同一文档的 “Numeric boundary” 写明继承 SDK 的 float64 解码；发送方向用 `UseNumber`，不丢精度 |
| 没有日志、执行键或 CallID 时，重试会重复发送 | `Tool` 的 godoc 写明此时每次使用新的随机消息 ID |
| ctx 取消或断线后远端任务继续运行 | 文档写明不会取消远端任务，超时由宿主管理 |
| 远端自行分配 contextId 时，get、cancel、接续 send 被拒绝 | CHANGELOG 的升级影响中写明 |
| 发送结果未知时重复提交 | 每次发送的策略是 `MaxAttempts: 1`，结果未知交宿主处理；恢复沿用同一消息 ID |
| AUTH_REQUIRED、WORKING 状态不进入持久等待 | `WithDurableInput` 只承诺处理 input-required |
| contextId 或消息 ID 拼接碰撞 | `derivedID` 对每段加长度前缀；已有测试覆盖 |
| map 键顺序使持久意图不稳定 | `codec/json` 默认规则按键排序 |
| 跨源重定向带出 Principal 或凭证 | `CheckRedirect` 拒绝跨源；接口地址也按同源过滤 |
| 远端内容没有不可信标记 | 工具声明 `Remote: true`，未登记时 Dispatcher 强制 `UntrustedOutput` |
| 畸形的 `result`（`null`、`{}`、`{"task":null}`、`{"message":null}`、列表含 null）导致崩溃 | 探测测试 `a2a_r2_probe_test.go`：均返回错误或原样返回，没有 panic |
| 响应体或流未关闭 | 本包不直接读响应体，由 SDK 关闭；本包也不使用流式接口 |

## 移交

- 文档：`docs/guides/PROTOCOL_ADAPTERS.md` 仍写 SDK v2.7.0，实际依赖为 v2.9.0（只影响文档）。

## 与第一轮对比

第一轮报告：`docs/reviews/bug-hunt/a2a.md`。下表的严重度是对比后的结论，盲审部分保持原样。

| 第一轮编号 | 第二轮编号 | 归类 | 核实依据 |
|---|---|---|---|
| a2a-01（P1） | a2a-r2-01（P2） | 两轮一致，取 P1 | 同一位置、同一根因。盲审定 P2 时要求三个条件同时出现，偏严：每次恢复都必然重新查询，一次查询失败就足以永久失去人工输入，而恢复正是 `WithDurableInput` 的主要用途 |
| a2a-02（P1） | 无 | 第一轮独有·成立，P1 | 见下文“a2a-02 的核实” |
| a2a-03（P2） | a2a-r2-02（P2） | 两轮一致，P2 | 同一位置，均已复现 |
| 无 | a2a-r2-03（P3） | 第二轮新增 | 在 `BUG_HUNT_REPORT.md`、`GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md`、`doc/项目纪要-costa.md` 中没有同类记录，也没有列为取舍 |

### a2a-02 的核实

已独立复现。测试让请求真正到达对端，再丢弃 `SendMessage` 的响应：

```bash
GOWORK=off go test -count=1 -v \
  -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/a2a/overlay_phase2.json \
  -run '^TestR2P2' ./a2a/remote/
```

```text
RetryFailed=false 首次: ... connection reset by peer (ErrEffectUnknown=false)
RetryFailed=false 重入: operation "tool/c1" needs host attention (execution) 对端收到=1
RetryFailed=true  首次: ... connection reset by peer (ErrEffectUnknown=false)
RetryFailed=true  重入: ... connection reset by peer 对端收到=2
--- FAIL: TestR2P2LostReply
```

- 契约：`docs/guides/EXECUTION_CONTRACT.md` 的 “Unknown Effects and Fencing” 要求可能已生效的调用返回包装了 `durable.ErrEffectUnknown` 的错误；`RetryFailed` 的 godoc 限定为结果已知的普通失败。
- 重复发送需要宿主设置 `RetryFailed`；默认策略不重发。重发沿用同一消息 ID，按消息 ID 去重的对端不受影响。
- 默认策略下也有后果：记录为 `failed/execution`，`Interrupted()` 返回 false，`management/adapters/native_reconcile.go:125` 拒绝人工核对。这一步为读码确认，本轮未运行管理端测试。

### 对盲审内容的更正

- “已排除”中“发送结果未知时重复提交”的结论不完整。它只对 ctx 取消、超时和进程崩溃成立；连接被重置等传输错误会记为已知失败，见 a2a-02。
- `a2a-r2-01` 引用的 `core/durable/operation.go:447-451` 应为 `451-456`。

### 第一轮存疑项

| 存疑项 | 结论 |
|---|---|
| 响应体没有大小上限 | 现象属实，但不计为 bug。对端返回 256 MiB 文本时 `send` 正常成功，累计分配 1538 MiB（`TestR2P2UnboundedResponse`）；SDK 的 `a2aclient/jsonrpc.go:146` 直接解码，不限长度。本包 godoc 与协议适配指南都没有承诺上限，宿主可在传入的 `http.Client` 传输层限制。是否由 `Connect` 提供默认上限（`tools/http` 默认 10 MiB）属设计决定，交维护者 |

## 主会话复核

- 重跑盲审与阶段二的全部 `TestR2*`，结果与报告一致：缺陷用例失败，对照子用例“首次发送”通过；`TestR2P2UnboundedResponse` 只打印观察值，不计数。
- 已对读源码：`client.go` 的 `ownedTask()` 在 `sendDurable` 之前执行且不进日志（a2a-01）；`sendDurable` 与 `client.SendMessage` 的错误都不包装 `ErrEffectUnknown`，而 `EXECUTION_CONTRACT.md:188` 要求包装（a2a-02）；`DeleteFunc` 回调不判断 `i == nil`（a2a-03）；`GetTask` 的错误原样返回，与同处注释不符（a2a-r2-03）。
- `a2a-02` 的管理端后果也已对读：`OperationRecord.Interrupted()`（`core/durable/operation.go:546`）对普通 `execution` 失败返回 false，`native_reconcile.go:125` 因此拒绝核对。未运行管理端测试。
- 定级采纳会话对比后的结论：a2a-01 取 P1（盲审为 P2）；a2a-02 取 P1，其中重复发送以宿主开启 `RetryFailed` 为前提，且对端没有按消息 ID 去重时才会重复生效。
- 文档过时：`docs/guides/PROTOCOL_ADAPTERS.md:33` 写 SDK v2.7.0，`go.mod` 为 v2.9.0。本轮只记录未修改。
- 统一口径：成立 4 条（P1×2、P2×1、P3×1），两轮一致 2，第一轮独有成立 1，否定 0，新增 1。
