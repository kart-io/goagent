# testing Bug 审核

- 范围：`testing/`（`agenttest`、`llmtest`、`mocks`、`panictest`、`replay`）全部 17 个 `.go` 文件（2649 行：非测试 1965 行，测试 684 行）与 `testing/README.md`（481 行）；`git diff 093f5ff1 -- testing` 为空
- 复现草稿：`/private/tmp/claude-501/s/187260844782/scratchpad/testing/`，可能被清理，关键代码摘录在下文
- 现有测试：`go test -race -count=1 ./testing/...` 五个包全部通过
- 仓库内使用情况：`NewMockStore`、`NewMockToolExecutor`、`NewMockStreamingLLMClient`、`SetFunctionResponse` 只在 `testing/mocks` 内出现，受影响的是外部使用方，定级已据此降低

## 结论

> 主会话复核（12-28-2026 22:46:07）：15 条均成立，定级不变，均已对照源码并重跑复现。`TestHuntAgentFailedSame`、`TestHuntRestart` 与契约测试的“重复调用ID”“终止块无结束原因”两个子用例也会失败，它们是“已排除”一节的证据，不计入发现。存疑 S1 未复核。04–07 同在 `MockStore`，改为包装 `memory.Store` 可一并解决。

P0×0、P1×0、P2×7、P3×8，存疑 1。

1. testing-01：带图片的持久轮次按 `Prepare` 的文档重放必然失败；从首个模型请求切开时不报错，但新模型收不到图片。
2. testing-02：`MockLLMClient` 把预设的 `FinishReason: "length"` 变成 `"stop"`，“输出被截断”的测试会误通过。
3. testing-03：provider 契约套件放过“工具调用不在终止块”的客户端，而 Agent 用它会失败。

store 审核移交的 4 条线索全部成立（testing-04 至 07），均以 `store/memory` 为对照复现。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `testing/agenttest/clock.go` | 83 | 是 | 无 |
| `testing/agenttest/harness.go` | 361 | 是 | 代码无；README 示例见 testing-15 |
| `testing/agenttest/harness_test.go` | 87 | 是 | 无 |
| `testing/agenttest/deterministic_test.go` | 80 | 是 | 无 |
| `testing/llmtest/contract.go` | 136 | 是 | testing-03 |
| `testing/llmtest/contract_test.go` | 22 | 是 | 无 |
| `testing/mocks/mock_llm.go` | 218 | 是 | testing-02、08、10、11 |
| `testing/mocks/mock_llm_test.go` | 48 | 是 | 无 |
| `testing/mocks/mock_store.go` | 242 | 是 | testing-04、05、06、07 |
| `testing/mocks/mock_tools.go` | 269 | 是 | testing-09、10 |
| `testing/mocks/scripted_client.go` | 195 | 是 | testing-08、09、12 |
| `testing/mocks/scripted_client_test.go` | 93 | 是 | 无（没有带图片的用例，未覆盖 testing-08） |
| `testing/panictest/panictest.go` | 80 | 是 | testing-13 |
| `testing/panictest/panictest_test.go` | 68 | 是 | 无 |
| `testing/replay/replay.go` | 381 | 是 | testing-01、14 |
| `testing/replay/overlay_test.go` | 78 | 是 | 无 |
| `testing/replay/replay_test.go` | 208 | 是 | 无（只有纯文本轮次，未覆盖 testing-01） |

## 发现

### testing-01 重放丢失轮次的图片

- 严重度：P2（只影响带图片的轮次；切开重跑时结果错误且没有提示）
- 证据级别：已复现
- 位置：`testing/replay/replay.go:91-96`（`Turn` 没有图片字段）、`:119-126`（只取 `d.Input`）
- 触发条件：记录一轮以 `builder.UserInput{Text, Images}` 调用的持久运行，再按文档重放。
- 预期：`replay.go:140` 与 README 第 449 行要求“以 `turn.Input` 调用”，应能重放该轮。`core/session/event.go:44-46` 写明 Images 与 Input 一起构成轮次身份。设计文档第 17 节的限制没有提到图片。
- 实际：不切开时，首个模型操作的输入与记录不同，重放被拒绝；用 `Cut: ModelTurn(0)` 时正常完成，但用户消息里没有图片。`Turn` 也没有字段能让调用方发现图片缺失。
- 复现（`TestHuntReplayImages`；对照：传入原 `UserInput` 时重放成功）：

```go
in := builder.UserInput{Text: "图里是什么", Images: []llm.ImagePart{{Ref: "image1", MIME: "image/png"}}}
// 以 in 记录一轮，之后：
rctx, log, _, _ := rp.Prepare(ctx, turns[0])
_, err = huntAgent(t, &model{}, log).AsRunnable().Invoke(rctx, turns[0].Input)
```

```
按 godoc 重放：replay refused: operation intent or attempt policy changed
切开重跑时图片丢失：Should NOT be empty, but was []
```

- 修复方向：`Turn` 增加 `Images`，并提供可直接传给 `Invoke` 的输入值；同步 godoc 与 README。

### testing-02 `MockLLMClient` 的流式入口改写结束原因并丢掉模型名与用量明细

- 严重度：P2（使用方测试误通过）
- 证据级别：已复现
- 位置：`testing/mocks/mock_llm.go:121-127`（只传 `Content` 与 `TokensUsed`）、`:214`（`FinishReason` 固定为 `"stop"`）
- 触发条件：`SetResponses` 预设 `FinishReason`、`Model` 或 `Usage`，再经 Builder 或 `llm.Complete` 使用。
- 预期：README 第 75 行称 `CompleteStream` 把 `Complete` 的结果作为增量块返回，并建议用 `llm.Complete` 取完整响应，预设字段应保留。
- 实际：`length` 变为 `stop`，模型名为空，`Usage` 只剩总数。Agent 对真正的 `length` 会报错，用替身时却正常完成。
- 复现（`TestHuntFinishReason`；对照 `TestHuntFinishReasonControl` 直接发出 `length` 终止块）：

```go
c.SetResponses(want, want) // Content:"被截断的回" Model:"模型甲" FinishReason:"length" Usage:{10,20,30}
got, err := llm.Complete(ctx, c, &llm.CompletionRequest{})
out, err := a.AsRunnable().Invoke(ctx, "介绍一下北京")
```

```
FinishReason  expected: "length"   actual: "stop"
Model         expected: "模型甲"    actual: ""
Usage         expected: {PromptTokens:10, CompletionTokens:20, TotalTokens:30}
              actual  : {PromptTokens:0, CompletionTokens:0, TotalTokens:30}
预设 length 截断，Agent 却正常完成：被截断的回
对照错误：模型输出未完整结束：length
```

- 查重：`docs/audit/CODE_QUALITY_AUDIT.md` 的 TEST-003 讲的是忽略 ctx、无法模拟流中断与工具调用，没有涉及预设字段被改写。
- 修复方向：终止块沿用响应的 `FinishReason`（空值取 `"stop"`）、`ResponseModel`/`Model` 与 `Usage`。

### testing-03 provider 契约套件不检查工具调用所在的块

- 严重度：P2（契约测试漏判，不合规的 provider 能通过）
- 证据级别：已复现
- 位置：`testing/llmtest/contract.go:107-125`（跨所有块累加 `ToolCalls`）
- 触发条件：客户端在非终止块给出 `ToolCalls`，终止块不带。
- 预期：判失败。`llm/stream_client.go:28-30` 规定 `ToolCalls` “only in a successful terminal chunk”。
- 实际：套件通过，而 Agent 用同一客户端报错，工具没有执行。
- 复现（`TestHuntContract/工具调用不在终止块`）：

```go
chunks := []llm.StreamChunk{{ToolCalls: call}, {Done: true, FinishReason: "tool_calls"}}
```

```
--- PASS: .../契约/ToolCallStreamSingleTerminalChunk
Agent：err=模型未返回最终答案或完整工具调用 工具执行 0 次
```

- 修复方向：非终止块出现 `ToolCalls` 即失败，只校验终止块中的调用。

### testing-04 `MockStore` 用 `/` 拼接命名空间，不同命名空间互相覆盖

- 严重度：P2（分量含 `/` 时读错数据、清错空间，隔离测试误失败或误通过）
- 证据级别：已复现
- 位置：`testing/mocks/mock_store.go:233-242`；全部读写方法都用它
- 触发条件：命名空间分量含 `/`，如 `["租户/甲"]` 与 `["租户","甲"]`。
- 预期：两者独立。`store/memory` 用带长度前缀的 `store.NamespaceKey`。
- 实际与复现（`TestHuntStoreNamespace`，真实实现通过）：先后写入“张三”“李四”，再清空第二个空间。

```
MockStore: Get(["租户/甲"]) expected: "张三"  actual: "李四"
MockStore: Clear(["租户","甲"]) 后 Get(["租户/甲"]) -> key not found: 姓名
```

- 修复方向：内部键改用 `store.NamespaceKey`；`Namespaces()` 的返回格式可另行保留。

### testing-05 `MockStore` 保存并返回内部引用

- 严重度：P2（漏写 `Put` 的代码在替身上也能通过测试）
- 证据级别：已复现
- 位置：`testing/mocks/mock_store.go:51-52`（直接保存调用方的值与命名空间）、`:80`、`:158`、`:161`（返回内部指针）、`:214`（返回内部切片）
- 触发条件：`Put` 后修改输入，或修改 `Get`/`Search`/`Namespaces` 的返回值。
- 预期：`store/store.go` 的约定是 `memory.Store` 在输入与 `Get`/`Search` 输出处取独立快照，修改返回值不会写回。
- 实际与复现（`TestHuntStoreAlias`、`TestHuntNamespacesAlias`，`store/memory` 通过前者）：

```
Put 后改输入:        expected: {"城市":"北京"}  actual: {"城市":"上海"}
改 Get 返回值:       再次 Get 得到 "已改写"，Metadata 为 map[标记:true]
改 Namespaces 返回值: expected: ["订单"]  actual: ["被改写"]
```

- 说明：并发读写同一返回对象时还会形成数据竞争，此点为推断，没有单独复现。
- 修复方向：直接包装 `memory.Store`，只保留错误注入与计数；或在各边界复制。

### testing-06 `MockStore.Search` 忽略元数据过滤条件

- 严重度：P2（漏掉过滤或条件写错的测试误判）
- 证据级别：已复现
- 位置：`testing/mocks/mock_store.go:139-172`（只读取 `prefix` 与 `limit`）
- 触发条件：过滤条件含其他键。
- 预期：`store/store.go:33` 规定返回 “values matching the filter”；真实实现按元数据等值匹配。README 只写“支持 prefix”，没有说明其他条件会被忽略。
- 实际与复现（`TestHuntStoreFilter`）：写入两条无元数据的订单，以 `{"租户":"甲公司"}` 搜索，`store/memory` 返回空，`MockStore` 返回全部两条。

```
MockStore: Should be empty, but was [0x44d848b9b5e0 0x44d848b9b650]
```

- 另外：`:154-169` 遍历 map 后直接截断，带 `limit` 时返回哪几条不固定；真实实现按键排序（读码得出，没有单独复现）。
- 修复方向：同 testing-05；若保留独立实现，对不支持的条件返回错误，并按键排序。

### testing-07 `MockStore.Get` 找不到时错误类别不是 `KindNotFound`

- 严重度：P2（“不存在则新建”一类分支在替身上走进错误分支，测试误失败）
- 证据级别：已复现
- 位置：`testing/mocks/mock_store.go:84`
- 触发条件：读取不存在的键。
- 预期：`store/memory` 返回 `KindNotFound`。
- 实际与复现（`TestHuntStoreNotFound`，真实实现通过）：

```
MockStore: KindOf(err)  expected: "not_found"  actual: "internal"
```

- 修复方向：改用 `agentErrors.Newf(agentErrors.KindNotFound, ...)`。

### testing-08 声明为深拷贝或副本的请求历史仍与外部共享数据

- 严重度：P3（需调用方在请求后修改消息）
- 证据级别：已复现
- 位置：`testing/mocks/scripted_client.go:145-163`（没有复制 `Message.Images`）；`testing/mocks/mock_llm.go:77`、`:183`、`:143`（请求与历史都只浅拷贝请求，`Messages` 共享）
- 触发条件：请求后改动原请求的图片或消息，或改动取回的历史。
- 预期：`scripted_client.go:33`、`:186` 写明“深拷贝”；`mock_llm.go:139` 写明返回副本。
- 实际与复现（`TestHuntScriptedImages`、`TestHuntHistoryCopy`）：

```
ScriptedClient 请求后改原请求:     expected: "图一"  actual: "图二"
ScriptedClient 改 Requests 返回值: 再次读取得到 "图三"
MockLLMClient 请求后改原请求:      expected: "第一问"  actual: "第二问"
```

- 修复方向：`copyRequest` 增加 `slices.Clone(m.Images)`；`MockLLMClient` 复用 `copyRequest`。

### testing-09 持锁调用使用方回调，回调读取替身状态时死锁

- 严重度：P3（直接挂起，容易发现）
- 证据级别：已复现
- 位置：`testing/mocks/mock_tools.go:201-215`（`ExecuteParallel` 持锁调 `executeFunc`）；`testing/mocks/scripted_client.go:98-105`（持锁调 `rule.Match`）
- 触发条件：`executeFunc` 内调 `GetExecuteCalls()`，或 `Match` 内调 `Calls()`/`Remaining()`。
- 预期：回调能读取计数。CHANGELOG 第 499 行已为 `MockTool.Invoke` 等修过同类问题，漏了这两处；`Respond` 是在锁外调用的。
- 实际与复现（`TestHuntExecutorDeadlock`、`TestHuntMatchDeadlock`）：两者都输出 `2 秒内未返回：死锁`。
- 修复方向：`ExecuteParallel` 复制回调后解锁再调用；`Match` 要保持按序消费，可在 godoc 写明不得回调客户端，或改为解锁后判断并复核序号。

### testing-10 三个 `Reset` 不清除自定义行为

- 严重度：P3
- 证据级别：已复现
- 位置：`testing/mocks/mock_tools.go:117-125`（不清 `invokeFunc`）、`:260-269`（不清 `executeFunc`，却清 `parallelResults`）；`testing/mocks/mock_llm.go:147`（`MockStreamingLLMClient` 沿用它，不清 `streamChunks`）
- 触发条件：同一替身在多个用例间复用，用例之间调 `Reset`。
- 预期：README “重置以复用 Mock”，之后恢复默认行为；`MockLLMClient.Reset` 会清掉预设响应。
- 实际与复现（`TestHuntReset`）：三者重置后仍返回 `上个用例`。

```
MockTool:               Should not be: "上个用例"
MockToolExecutor:       Should be empty, but was [上个用例]
MockStreamingLLMClient: Should be empty, but was 上个用例
```

- 修复方向：`Reset` 恢复构造时的回调并清空 `streamChunks`；若有意保留，在 godoc 与 README 写明。

### testing-11 `SetFunctionResponse` 不起作用

- 严重度：P3
- 证据级别：已复现
- 位置：`testing/mocks/mock_llm.go:65-69`（写入 `functionResponses` 后没有任何读取）
- 触发条件：按 README “Mock 函数调用”示例设置函数响应。
- 预期：README 方法表写明“设置函数响应”，应影响回复。
- 实际与复现（`TestHuntFunctionResponse`）：设置 `{"result":120}` 前后，回复都是 `Function call: calculator(expression='2 + 2')`。
- 修复方向：删除该方法与示例（工具调用测试用 `ScriptedClient`），或真正实现。

### testing-12 `ScriptedClient` 的文本增量块没有累计内容

- 严重度：P3（只影响在流中途读 `Content` 的消费者）
- 证据级别：已复现
- 位置：`testing/mocks/scripted_client.go:129`
- 触发条件：回复文本，并读取首个块的 `Content`。
- 预期：`llm/stream_client.go:34-35` 规定 `Content` 是累计全文；OpenAI 实现每个增量块都填（`llm/providers/openai_stream.go`），`MockLLMClient` 也填。
- 实际与复现（`TestHuntChunkContent`，另两个替身通过）：

```
脚本 done=false  expected: "你好"  actual: ""
```

- 修复方向：首块同时填 `Content: reply.Text`。

### testing-13 `panictest.Run` 把已恢复的 panic 误判为崩溃

- 严重度：P3（误失败，不会漏判）
- 证据级别：已复现
- 位置：`testing/panictest/panictest.go:35`（在全部输出中查找 `"panic:"`）
- 触发条件：被测代码恢复 panic 后，输出或日志含 `panic:`。
- 预期：`:22` 的 godoc 只要求“子进程正常退出且没有未恢复的 panic”。
- 实际与复现（`TestHuntRecovered`）：

```go
defer func() { fmt.Printf("已恢复 panic: %v\n", recover()) }()
panic("库存不足")
```

```
子进程未正常存活：<nil>
    已恢复 panic: 库存不足
    PANICTEST_CHILD_SURVIVED
    --- PASS: TestHuntRecovered (0.00s)
```

- 修复方向：去掉该文本判断。未恢复的 panic 会让子进程以非零状态退出，`err` 与存活标记已足够。

### testing-14 重放对失败操作的分歧判断有误，报告与实际处理不一致

- 严重度：P3（内置工具失败会中止持久轮次，不会进入 `Turns`；需宿主代码自行调用 `durable.Do` 并处理其失败）
- 证据级别：已复现（在 `Prepare` + `durable.Do` 层；没有用完整 Agent 复现）
- 位置：`testing/replay/replay.go:303`（`rec.Status != "completed"` 一律算分歧）、`:310-313`（后一次成功把 `Diverged` 改回 false，但 `o.cut` 不复位）
- 触发条件：记录中某操作失败、调用方改走备用操作；重放时用 `Live` 选中该操作，它以相同错误再次失败。另一种情形：操作带 `RetryFailed`，实跑第一次失败、重试后得到与记录相同的结果。
- 预期：`:1-3` 与 `:48` 定义分歧为“实跑结果与记录不同”；README 称结果一致时继续回放。
- 实际与复现（`TestHuntFailedSame`）：报告分歧，之后的“库存/备用”由回放变为实跑。

```
同样失败却判为分歧：库存/查询 记录 null 实跑 null
库存/备用  expected: "replayed"  actual: "live"
```

- 重试情形（`TestHuntRetryReport`）：报告显示没有任何分歧，后续操作却已全部实跑，使用方无从得知原因。

```
库存/查询 mode=live diverged=false recorded="有货" value="有货"
库存/通知 mode=live diverged=false recorded="已发" value="已发"
```

- 修复方向：记录也为 `failed` 时比较失败类别与错误文本，相同则不算分歧；`Boundary` 带上记录的状态。重试情形应让 `Diverged` 与 `cut` 保持一致。

### testing-15 README 的 Harness 示例不能编译，且断言了不存在的事件

- 严重度：P3（文档错误）
- 证据级别：已复现
- 位置：`testing/README.md:413-424`；实际签名在 `execution/scope.go:342`
- 触发条件：照抄示例。
- 预期：示例能编译并通过。
- 实际与复现（`TestHuntReadme`、`TestHuntRunEnd`）：

```
assignment mismatch: 1 variable but execution.ConfigureSpec returns 2 values
not enough arguments in call to execution.ConfigureSpec
	have (builder.Spec, *execution.Scope)
	want (builder.Spec, *execution.Scope, string)

agenttest: 期望出现满足条件 "type=run_end" 的观测事件，但未找到（已记录 6 条事件）
实际事件：agent_start model_start model_attempt_start model_usage model_end agent_end
```

- 修复方向：示例改用 `h.BuildAgent(spec, "客服")`，断言改为 `agent_end`。

## 存疑

| 编号 | 位置 | 怀疑 | 缺少的证据 | 最短验证步骤 |
|---|---|---|---|---|
| S1 | `testing/replay/replay.go:119-126` | `Turn` 不带记录的长期记忆绑定；重放按新轮次重新取绑定（`builder/session_log.go:253`），记忆内容变化后可能报输入改变 | 没有配置长期记忆做重放；也可能属于“输入变化应切开”的既定行为 | 配置记忆记录一轮，改动记忆后重放，看 `model/turn/0` 是否被拒绝 |

## 已排除

| 怀疑 | 证伪理由 |
|---|---|
| `MockLLMClient` 忽略 ctx、不能模拟流中断与工具调用 | 已由 TEST-003 记录为不作为缺陷（`docs/audit/CODE_QUALITY_AUDIT.md:177`），不重复上报 |
| `MockLLMClient` 响应用尽后返回默认文本 | 代码注释写明是默认响应；需要严格模式时用 `ScriptedClient` |
| `ScriptedClient` 耗尽后静默成功 | 返回“没有可用规则”错误，符合严格模式声明 |
| `ScriptedClient` 取消时直接关流、不发错误块 | `llm.Complete` 对未见终止块即关闭的流返回 `ctx.Err()` |
| 替身流不读完时 goroutine 泄漏 | ctx 取消即退出，与真实 provider 相同（`openai_stream.go` 的 `send`） |
| `Replayer.Prepare` 复制 `before` 事件后序号错乱 | `MemoryStore.Append` 按原顺序重新编号并深拷贝 |
| 同一边界多次快照时取错记录 | `DurableStore.Load` 同样取最近一次快照 |
| `WithJournalDir` 模拟重启时，会话存储是新的，导致恢复失败 | 单轮实测：工具完成后模型请求失败，用同目录新建 Harness 再跑，已完成的模型回合与工具都从日志恢复，工具累计只执行 1 次；最后因上次失败的模型操作报 `needs host attention`，这是 `durable.Do` 的既定行为 |
| 契约套件放过重复调用 ID、缺少结束原因的终止块 | Agent 对这两种输入走工具循环，没有报协议错误；接口 godoc 也没有明确禁止 |
| `ToolErrorFeedback` 使持久轮次带失败的工具记录正常结束 | 有持久日志时该功能关闭（`builder/tool_events.go:588`），实测轮次直接报错 |
| 重放写回原日志 | `overlay` 只写内存，现有测试已覆盖 |

## 移交

没有需要移交给其他目录的 bug。

## 复现文件

草稿目录 `/private/tmp/claude-501/s/187260844782/scratchpad/testing/`：`mocks.go.txt`、`replay.go.txt`、`replay2.go.txt`、`llmtest.go.txt`、`panictest.go.txt`、`readme.go.txt`、`restart.go.txt`，注入表 `o.json`；`TestHuntRetryReport` 在 `s2.go.txt` 与 `s2/o.json`；README 编译检查用 `readmecompile.go.txt` 与 `compile/o.json`；完整输出在 `final.txt`。

```bash
D=/private/tmp/claude-501/s/187260844782/scratchpad/testing
go test -count=1 -v -overlay=$D/o.json -run '^(TestHunt.*)$' ./testing/...
go test -count=1 -overlay=$D/compile/o.json -run '^(TestHuntReadme)$' ./testing/agenttest
go test -count=1 -v -overlay=$D/s2/o.json -run '^(TestHuntRetryReport)$' ./testing/replay
```

`TestHuntAgentFailedSame` 与 `TestHuntRestart` 的失败是“已排除”中两条的证据，不是发现；`TestHuntContract` 的后两个子用例同理。
