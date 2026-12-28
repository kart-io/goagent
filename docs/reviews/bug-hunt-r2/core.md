# core 根包及 flow、logging、middleware、observe、state、usage Bug 审核（第二轮）

## 结论

- 盲审：成立 8 条，P0×0、P1×0、P2×3、P3×5，全部已复现；存疑 3 条。
- 对比后：成立 8 条，P2×2、P3×6。两轮一致 3 条；第一轮独有且成立 2 条；第一轮被否定 0 条；第二轮新增 3 条（`core-r2-05`、`06`、`08`）。
- 盲审的 `core-r2-02`、`core-r2-04` 在阶段二改列已排除：`docs/api/MIDDLEWARE_API.md:61-63` 已写明这两种行为，盲审时漏查该文档。原文保留。
- 盲审认为最重要的 3 条（第 2 条已在阶段二排除）：
  1. `core-r2-01`：`MechanicalState` 的单元值拷贝对 `[]map[string]any`、含 `any` 的结构体等类型走 JSON 往返，大整数丢精度、未导出字段清零，且不报错。
  2. `core-r2-02`：某中间件的 `OnAfter` 出错时，外层中间件既收不到 `OnAfter` 也收不到 `OnError`，`OnBefore` 占用的资源不释放。
  3. `core-r2-03`：日志中间件只脱敏错误链中的第一个 URL，`errors.Join` 的第二个 URL 连同凭据写入日志。

审核时工作区 HEAD 为 `83d5a128`。范围内既有测试在 `GOWORK=off go test -race -count=1` 下全部通过。

盲审独立性说明：

- 读到规程前，首条命令执行过 `git log --oneline | head -3`，看到三条第二轮报告的提交标题（memory/management、builder/internal/tools、core-durable），没有本目录内容。
- SessionStart 钩子注入了 claude-mem 历史标题，均为概括性标题，没有本目录的具体结论；已忽略，未查询详情。
- 规程所在的 `README.md` 进度表含其他目录的数量。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `core/doc.go` | 3 | 是 | 无发现 |
| `core/failure.go` | 81 | 是 | 无发现 |
| `core/generator.go` | 264 | 是 | core-r2-07 |
| `core/panic_handler.go` | 73 | 是 | 无发现 |
| `core/runnable.go` | 81 | 是 | 无发现 |
| `core/stream_runnable.go` | 189 | 是 | 无发现（见已排除 1、2） |
| `core/flow/adapter.go` | 104 | 是 | 无发现 |
| `core/flow/source.go` | 38 | 是 | 无发现 |
| `core/logging/logging.go` | 86 | 是 | 无发现 |
| `core/middleware/doc.go` | 3 | 是 | 无发现 |
| `core/middleware/middleware.go` | 496 | 是 | core-r2-02、03、04、05、06 |
| `core/observe/async.go` | 148 | 是 | 无发现 |
| `core/observe/context.go` | 15 | 是 | 无发现 |
| `core/observe/event.go` | 439 | 是 | core-r2-08；存疑 2、3 |
| `core/observe/log.go` | 178 | 是 | 存疑 1 |
| `core/observe/trace.go` | 111 | 是 | 无发现 |
| `core/state/copy.go` | 61 | 是 | core-r2-01 |
| `core/state/planes.go` | 400 | 是 | core-r2-01 的入口 |
| `core/usage/evidence.go` | 107 | 是 | 无发现 |
| `core/usage/identity.go` | 43 | 是 | 无发现 |
| `core/usage/reasoning.go` | 56 | 是 | 无发现 |

## 发现

复现测试都在草稿目录 `/private/tmp/claude-501/s/907756126884/scratchpad/r2/core/`，经 `overlay.json` 注入，不改仓库。全部运行（在仓库根目录）：

```bash
GOWORK=off go test -count=1 -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/core/overlay.json -run '^TestR2' -v ./core/ ./core/state/ ./core/middleware/ ./core/observe/
```

该命令中 `TestR2CellCopyControl` 是对照，应通过；`TestR2ValidatorPanicOutput`、`TestR2UnknownUsageLogged` 分别对应已排除 2 和存疑 1，它们失败不算发现。以下各条的单独命令省略公共前缀，记 `OV=/private/tmp/claude-501/s/907756126884/scratchpad/r2/core/overlay.json`。

### core-r2-01 状态单元的深拷贝静默改值

- 严重度：P2；证据级别：已复现
- 位置：`core/state/copy.go:46-59`。入口：公开的 `SetCell`（`planes.go:177`）、`GetCell`（189）、`Snapshot`（214）与 `Clone`。
- 触发条件：宿主写入的值不是 `map[string]any`、`[]any` 等已列出的类型，例如 `[]map[string]any`、含 `any` 字段的结构体、含未导出或 `json:"-"` 字段的结构体。
- 实际：值经 JSON 往返。`any` 位置的整数变成 `float64`，超过 2^53 时改值；未导出和 `json:"-"` 字段清零。`SetCell` 返回 nil。
- 预期：godoc 写明 "Clone returns a deep copy"，README 写明读取方法返回深拷贝；`copy.go:47-48` 的注释也说明要避免"大整数变成 float64"。README 只对 `UnmarshalJSON` 恢复的值说明了 float64。
- 上游未拦截：仓库内 `tools/binding.go` 用 `json.Number`，不触发；宿主直接调用 `SetCell` 时没有类型校验。

```go
in := []map[string]any{{"order_id": int64(9007199254740993)}}
require.NoError(t, m.SetCell(r2Cell(in)))
c, _ := m.GetCell(CellRef{Scope: "租户一", Key: "订单"})
require.Equal(t, in, c.Value)
```

```text
$ GOWORK=off go test -count=1 -overlay=$OV -run '^TestR2CellCopy' -v ./core/state/
--- PASS: TestR2CellCopyControl（同样的数据放在 []any 中，值不变）
r2_state_test.go:36: 写入 int64(9007199254740993)，读出 float64(9007199254740992)
--- FAIL: TestR2CellCopyLosesInt64
expected: state.r2Order{ID:"A-42", Amount:100, note:"加急", Secret:"内部编号"}
actual  : state.r2Order{ID:"A-42", Amount:100, note:"", Secret:""}
--- FAIL: TestR2CellCopyDropsFields
```

- 修复方向：默认分支改用反射深拷贝 map、slice、指针与可导出字段；无法安全拷贝的类型由 `SetCell` 返回错误。只加 `UseNumber` 仍会改变类型。

### core-r2-02 OnAfter 出错时外层中间件不收尾

- 严重度：P2；证据级别：已复现
- 位置：`core/middleware/middleware.go:199-215`（`return nil, err` 在 204-206）。Builder 的 `Execute` 经 `WithHandler` 使用同一实现。
- 触发条件：链中有两个以上中间件，内层 `OnAfter` 返回错误且自身 `OnError` 不吞掉。
- 实际：只调用出错中间件自己的 `OnError`。更外层的中间件 `OnBefore` 已成功，却既无 `OnAfter` 也无 `OnError`。以 `OnBefore` 占用、`OnAfter`/`OnError` 归还的名额、锁或 span 会泄漏，错误日志也缺失。
- 预期：接口 godoc 为 "OnError is called when an error occurs during execution"。`OnBefore` 失败（162-164）和 handler 失败（183-188）都会通知外层。README 没有说明 `OnAfter` 出错时的行为。

```go
_, err := NewMiddlewareChain(h).Use(r2Slot(&active), NewMiddlewareFunc("输出校验", before, after, nil)).
	Execute(context.Background(), &MiddlewareRequest{Input: "查询订单"})
require.ErrorIs(t, err, boom)
require.Zero(t, active)
```

```text
$ GOWORK=off go test -count=1 -overlay=$OV -run '^TestR2OuterMiddlewarePairing$' -v ./core/middleware/
--- PASS: TestR2OuterMiddlewarePairing/before
--- PASS: TestR2OuterMiddlewarePairing/handler
--- FAIL: TestR2OuterMiddlewarePairing/after   Should be zero, but was 1
```

- 修复方向：`OnAfter` 错误未被吞掉时，继续通知下标 0..i-1 的中间件 `OnError`，并把规则写进 README。

### core-r2-03 日志中间件只脱敏第一个 URL

- 严重度：P2；证据级别：已复现
- 位置：`core/middleware/middleware.go:379-391`，原因在 `errors/redact.go:109-135`。
- 触发条件：错误中有两个以上带凭据的 `*url.Error`，例如主备端点都失败后 `errors.Join`。
- 实际：第二个 URL 的查询串原样写入日志。
- 预期：`OnError` 的 godoc 为 "logs the error with URL credentials, query and fragment removed"，README 写明错误文本脱敏其中的 URL。`RedactURLError` 自己的 godoc 只承诺第一个，因此是中间件的承诺没有兑现；`tools/middleware/logging.go:122` 已另加 `redactURLsInText`。

```go
err := errors.Join(
	&url.Error{Op: "Get", URL: "https://a.example.com/v1?key=secret-a", Err: errors.New("超时")},
	&url.Error{Op: "Get", URL: "https://b.example.com/v1?key=secret-b", Err: errors.New("超时")})
_ = m.OnError(context.Background(), err)
```

```text
$ GOWORK=off go test -count=1 -overlay=$OV -run '^TestR2JoinedURLErrorRedaction$' -v ./core/middleware/
[logging] Error: Get "https://a.example.com/v1": 超时
    Get "https://b.example.com/v1?key=secret-b": 超时
--- FAIL: TestR2JoinedURLErrorRedaction
```

- 修复方向：与 `tools/middleware` 共用文本级 URL 脱敏，或让 `RedactURLError` 处理整棵错误树。

### core-r2-04 吞掉 OnBefore 错误后使用了半成品请求

- 严重度：P3；证据级别：已复现
- 位置：`core/middleware/middleware.go:161-174`
- 触发条件：`OnBefore` 同时返回非 nil 的新请求和错误，`OnError` 返回 nil。
- 实际：链以返回的新请求继续；只有返回 nil 时才用收到的请求。
- 预期：`core/middleware/README_CN.md:69`："`OnError` 返回 nil 时链以它收到的请求继续"。

```text
$ GOWORK=off go test -count=1 -overlay=$OV -run '^TestR2SuppressedBeforeUsesReceivedRequest$' -v ./core/middleware/
expected: "原始请求"
actual  : "半成品"
--- FAIL: TestR2SuppressedBeforeUsesReceivedRequest
```

- 修复方向：错误被吞掉后固定 `next = entered`。`OnAfter` 的对应分支（207-209）行为相同但没有文档，一并定义。

### core-r2-05 nil 请求在内置中间件中崩溃

- 严重度：P3；证据级别：已复现
- 位置：`core/middleware/middleware.go:155-178`；解引用在 `LoggingMiddleware.OnBefore`（349）与 `TimingMiddleware.OnBefore`（431）。
- 触发条件：`Execute(ctx, nil)`，且链中有日志或计时中间件。
- 实际：nil 指针 panic，因为 nil 检查（176）在全部 `OnBefore` 之后。
- 预期：返回 `KindInvalidInput`；没有中间件时正是如此，既有测试 `TestRuntimeErrorGateMiddlewareClassification` 固定了该分类。

```text
$ GOWORK=off go test -count=1 -overlay=$OV -run '^TestR2NilRequestWithBuiltin$' -v ./core/middleware/
panic: runtime error: invalid memory address or nil pointer dereference
--- FAIL: TestR2NilRequestWithBuiltin/日志
--- FAIL: TestR2NilRequestWithBuiltin/计时
```

- 修复方向：进入循环前先检查 nil 请求。

### core-r2-06 计时中间件的回退读错了元数据

- 严重度：P3；证据级别：已复现
- 位置：`core/middleware/middleware.go:436`（写请求元数据）与 451（读响应元数据）
- 触发条件：到达 `OnAfter` 的响应 `Duration` 为 0，例如内层中间件返回了新的响应对象。
- 实际：`timing_start` 只存在于请求，回退分支取不到，本次执行不计入 `GetTimings` 和平均值。
- 预期：代码注释说明存储开始时间是为了让 `OnAfter` 可以访问。

```text
$ GOWORK=off go test -count=1 -overlay=$OV -run '^TestR2TimingZeroDuration$' -v ./core/middleware/
"map[]" should have 1 item(s), but has 0
--- FAIL: TestR2TimingZeroDuration
```

- 修复方向：回退时用 `RequestFromContext(ctx)` 取请求元数据。

### core-r2-07 FromChannel 把事件块当成数据

- 严重度：P3；证据级别：已复现
- 位置：`core/generator.go:128-139`
- 触发条件：把发出中间事件的 `StreamRunnable` 的通道传给 `FromChannel`。
- 实际：只带 `Event` 的块也产出 `Data` 零值，`Collect` 得到多余元素。
- 预期：`core/runnable.go:25` 说明 `Data` 只在 `Done` 且 `Error` 为 nil 时是最终结果。仓库内没有生产调用方，因此定 P3。

```text
$ GOWORK=off go test -count=1 -overlay=$OV -run '^TestR2FromChannelEventChunks$' -v ./core/
expected: []string{"退款已受理"}
actual  : []string{"", "", "退款已受理"}
--- FAIL: TestR2FromChannelEventChunks
```

- 修复方向：跳过 `Event != nil && !Done` 的块，或在 godoc 中限定输入。

### core-r2-08 Start 在空 Path 下产生尾部斜杠

- 严重度：P3；证据级别：已复现
- 位置：`core/observe/event.go:363`；对照 `Emit` 的 241-247
- 触发条件：已有路径前缀时调用 `Start`，且 `Event.Path` 为空。
- 实际：路径为 `agent/`，其后代为 `agent//子路径`；`Emit` 同样输入得到 `agent`。
- 预期：与 `Emit` 一致，否则按 `Path` 聚合会分成两组。仓库内未见空 Path 的调用方。

```text
$ GOWORK=off go test -count=1 -overlay=$OV -run '^TestR2EmptyPathUnderPrefix$' -v ./core/observe/
expected: "agent"
actual  : "agent/"
--- FAIL: TestR2EmptyPathUnderPrefix
```

- 修复方向：两处共用同一个路径拼接函数。

## 存疑

1. `core/observe/log.go:166-176`：用量日志不看 `KnownFields`，未知的 Token 字段写成 0，也不写缓存与推理 Token。行为已由 `TestR2UnknownUsageLogged` 观察到（只报告 total 时输出 `usage.prompt_tokens=0`）。usage README 规定未置位表示未知而非零，但没有文档规定日志格式。缺：日志格式的契约。最短验证：由维护者确认该日志是否应区分未知与零。
2. `core/observe/event.go:428-433`：等待审批时 span 状态为 Error，而日志按 Info 记录。CHANGELOG 只写明 panic 时为 Error。缺：等待时 span 状态的约定。最短验证：确认 `event_test.go:79` 的断言是否有意覆盖等待场景。
3. `core/observe/event.go:110-129`：`WithObserver(ctx, nil)` 不会关闭 `execscope` 上的观察者。缺：nil 语义的契约。最短验证：由维护者确认 nil 是"未设置"还是"关闭"。

## 已排除

1. 取消时流的终止错误块可能丢失：`EXECUTION_CONTRACT_CN.md:57` 写明尽力发送，以 `ctx.Err()` 为准。
2. 最终验收器 panic 时 `Invoke` 同时返回非零输出和错误：错误已返回，契约只要求没有成功终态。
3. 生成器忽略 `yield` 返回的 false：违反 `iter` 约定的是调用方代码。
4. 源函数返回后继续 emit、并发 emit：契约要求在源函数内串行调用。
5. 版本 0 或相同版本可覆盖状态单元：README 写明只拒绝更低的正版本。
6. `UnmarshalJSON` 替换污点并回退账本游标：文档写明整体替换；`builder/session_log.go:59-63` 会补回外层污点。
7. 持久化恢复后数字为 float64：state README 已写明。
8. 无法编码的值退化为浅拷贝：有注释和 `TestStateCellCloneKeepsValueThatCannotBeEncoded` 固定。
9. 同一 ctx 多次 `Start` 会重复远端 span link：ctx 不可变语义；`workflow/durable.go:485-489` 只使用一次。
10. `AsyncObserver.Close` 在 ctx 已取消时返回 `ctx.Err()`，即使队列已清空：godoc 写明取消即停止等待。
11. handler 错误的传递次序、吞掉后停止传递、吞掉后的空响应、异步观察者的丢弃上报限制：README 均已写明。

## 移交

- `errors`：`RedactURLError`（`errors/redact.go:109-135`）只处理第一个 `*url.Error`。其 godoc 已说明，是否扩展由 `errors` 目录判断；`tools/http/api_tool.go:281`、`utils/httpclient/client.go:209` 也依赖它，未核实是否可触发。

## 与第一轮对比

| 第一轮编号 | 第二轮编号 | 归类 | 核实依据 |
|---|---|---|---|
| core-01（P2） | core-r2-01（P2） | 两轮一致 | `core/state/copy.go:46-59`，两轮各自复现；定级相同。第一轮另列"NaN 时共享底层"，本轮视为有意行为（注释与 `TestStateCellCloneKeepsValueThatCannotBeEncoded` 固定，见已排除 8），不影响本条成立 |
| core-02（P3） | core-r2-07（P3） | 两轮一致 | `core/generator.go:128-139`，两轮各自复现；定级相同。修复方向以第一轮为准：须保留带 `Error` 的块，且不能只取 `Done` 块 |
| core-03（P3） | 无 | 第一轮独有·成立 | 本轮漏报。`core/observe/event.go` 的 `startEnabled` 把 `parent.SpanID()` 直接写入 `ParentSpanID`，不检查 noop tracer 是否新建了 span。重跑 `TestHuntSelfParent` 失败：`host=24548bbe52b0883a span=24548bbe52b0883a parent=24548bbe52b0883a`。定级 P3 合适 |
| core-04（P3） | 无 | 第一轮独有·成立 | 本轮漏报。`core/observe/log.go:129` 用处理时刻的 `execscope.Now(ctx)`，`eventAttrs` 不输出 `e.At`。重跑 `TestHuntLogTime` 失败：`difference was -300.447ms`。定级 P3 合适 |
| core-05（P3） | core-r2-03（P2） | 两轮一致 | `core/middleware/middleware.go:376-391`。第一轮写入日志一步是读码确认，本轮已用中间件输出复现。应取 P2：后果是凭据写入日志，触发要求合并两个 URL 错误，符合"边界条件下出错"；同类的 errors-01 也定为 P2 |
| 无 | core-r2-02（P2） | 盲审发现，改列已排除 | `docs/api/MIDDLEWARE_API.md:63` 写明 `OnAfter` 出错时只调用该中间件的 `OnError`，非 nil 则中止。第一轮也列为已排除。复现输出属实，但属于已声明的取舍；外层资源不归还的后果仍在，是否调整由维护者决定 |
| 无 | core-r2-04（P3） | 盲审发现，改列已排除 | `docs/api/MIDDLEWARE_API.md:61` 写明只有 `OnBefore` 未返回请求时才沿用原请求，代码与之一致。与 `core/middleware/README_CN.md:69`、`README.md:69` 的表述不一致，属文档问题 |
| 无 | core-r2-05（P3） | 第二轮新增 | 在规程指定的三份文件中未查到同一问题 |
| 无 | core-r2-06（P3） | 第二轮新增 | 同上 |
| 无 | core-r2-08（P3） | 第二轮新增 | 同上 |

第一轮没有存疑项。

重跑第一轮两条独有发现（代码取自第一轮附录）：

```bash
GOWORK=off go test -count=1 -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/core/overlay-r1.json -run '^TestHunt' -v ./core/observe/
```

## 主会话复核

- 重跑 `overlay.json` 与 `overlay-r1.json` 的全部测试，结果与报告一致。`TestR2OuterMiddlewarePairing`、`TestR2SuppressedBeforeUsesReceivedRequest` 仍失败，对应改列已排除的 r2-02、r2-04，不计数。
- 两条排除的依据 `docs/api/MIDDLEWARE_API.md:61-63` 已核对。r2-04 另有一处文档矛盾：`core/middleware/README_CN.md:69` 写“以它收到的请求继续”，需要统一。
- `core-05` 取 P2 合理：凭据写入日志，且中间件的 godoc 承诺脱敏。对比后的定级不变，合计 8 条。
