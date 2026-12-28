# testing Bug 审核（第二轮）

## 结论

- 盲审：P0 0 条、P1 0 条、P2 7 条、P3 9 条，共 16 条，全部已复现或已确认；存疑 0 条。
- 对比后：共 17 条，P2 9 条、P3 8 条；存疑 0 条。两轮一致 14、第一轮独有成立 1、否定 0、新增 2，详见文末。
- 最重要的三条：
  1. `testing-r2-04`：模型契约套件放行 Agent 必然拒绝的工具调用流（非 Done 块带调用、参数是数组、ID 重复）。适配器测试通过，接入后不可用。
  2. `testing-r2-01`：重放时，记录为失败、允许重试的内层操作会被实跑，报告却写 `replayed`；它再次以同样方式失败也判为分歧，之后的模型回合全部实跑。
  3. `testing-r2-06`：`MockStore` 返回内部引用，被测代码忘记 `Put` 时测试照样通过。

盲审期间没有打开第一轮的任何结果。会话钩子自动注入过 claude-mem 历史标题，README 的进度表里也有其他目录的数量；两者都没有 testing 的具体发现，均未采用。

基线核对：`git diff --stat 093f5ff1 HEAD -- . ':!docs' ':!doc'` 无输出，代码与基线一致。

### 复现方法

测试放在草稿目录，通过 overlay 映射，不写入仓库：

```bash
cd /Users/costalong/code/go/src/github.com/kart-io/goagent
GOWORK=off go test -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/testing/overlay.json -run 'TestR2' -v ./testing/...
```

除名称含 `Real`、`Control` 的对照测试和“已排除”中注明的测试外，FAIL 表示问题存在。完整输出在 `/private/tmp/claude-501/s/907756126884/scratchpad/r2/testing/out_final.txt`。下文每条的单独命令是把 `TestR2` 换成所列测试名。

## 逐文件记录

| 文件 | 行数 | 通读 | 结果 |
|---|---|---|---|
| `testing/replay/replay.go` | 381 | 是 | r2-01、02、03 |
| `testing/llmtest/contract.go` | 136 | 是 | r2-04、05 |
| `testing/mocks/mock_store.go` | 242 | 是 | r2-06、07、09、10 |
| `testing/mocks/mock_llm.go` | 218 | 是 | r2-08、11、14 |
| `testing/mocks/scripted_client.go` | 195 | 是 | r2-11、12 |
| `testing/mocks/mock_tools.go` | 269 | 是 | r2-13 |
| `testing/panictest/panictest.go` | 80 | 是 | r2-15 |
| `testing/agenttest/harness.go` | 361 | 是 | 未发现问题 |
| `testing/agenttest/clock.go` | 83 | 是 | 未发现问题 |
| `testing/README.md` | 481 | 是 | r2-16 |

现有测试文件（mock_llm、scripted_client、panictest、harness、deterministic、contract、overlay、replay）也已读。

## 发现

### testing-r2-01 重放会实跑记录为失败的内层操作，并误判分歧

- 严重度：P2；证据：已复现（`TestR2NestedFailedOperation`）
- 位置：`testing/replay/replay.go:239-249`、`:303`；重试入口 `core/durable/operation.go:452`
- 触发条件：工具内部用 `durable.Do` 且 `RetryFailed: true`，该操作失败后工具降级返回成功；重放时 `Live: replay.Kind("tool")`。
- 预期：README:431 与 `HARNESS_CORE_DESIGN.md:664` 约定，未选中的边界返回记录的结果；结果没变时后续继续回放（README:456）。
- 实际：overlay 原样返回 `failed` 快照，`durable.Do` 按策略再次执行。保存时 `rec.Status != "completed"` 一律算分歧，即使记录本身也是同样的失败。报告的 `Mode` 仍是 `replayed`。

```text
边界 tool/turn/0/call/c1 mode=live diverged=false
边界 warehouse/query mode=replayed diverged=true recorded=null value=null
边界 model/turn/1 mode=live diverged=true
内部操作执行 1 次，模型调用 1 次，答案 模型被实跑
```

- 影响：回归测试产生真实副作用和模型费用，并把没有变化的运行报告为分歧。
- 修复方向：重放模式下把失败记录当终态返回，不再重试；比较时把记录的状态与 `FailureKind` 一起比较，同为失败不算分歧。

### testing-r2-02 带图片的轮次按文档重放必然失败

- 严重度：P2；证据：已复现（`TestR2ImagesDropped`）
- 位置：`testing/replay/replay.go:91-96`、`:125`
- 触发条件：记录的输入是 `builder.UserInput{Text, Images}`，按 README 用 `turns[0].Input` 重放。
- 预期：`core/session/event.go` 说明 `Images` 与 `Input` 共同构成轮次标识，未改动的 Agent 应能回放。
- 实际：`Turn` 没有 `Images` 字段，调用方无从得知该轮有图片，重放报 `replay refused: operation intent or attempt policy changed`，看上去像提示词被改过。
- 修复方向：`Turn` 增加 `Images`，文档改为用 `builder.UserInput` 调用。

### testing-r2-03 重放丢失输入来源

- 严重度：P3；证据：已复现（`TestR2InputOriginDropped`）
- 位置：`testing/replay/replay.go:125`、`:168`
- 触发条件：原轮次通过 `session.WithInputOrigin(ctx, session.InputOriginUpstream)` 运行。
- 预期：README:457 说明重放日志可与原日志比较；`session.TurnStart.InputOrigin` 区分用户输入与上游输出。
- 实际：重放日志的 `input_origin` 由 `upstream` 变成空，即“最终用户”。依赖来源的记忆提取（`memory/worker.go:1019-1027`）会作出不同判断。
- 修复方向：`Prepare` 从 `turn/start` 恢复来源到返回的 ctx。

### testing-r2-04 工具调用契约放行 Agent 拒绝的流

- 严重度：P2；证据：已复现（`TestR2ToolCallsOutsideDone`、`TestR2ArgumentsArray`、`TestR2DuplicateIDs`；对照 `TestR2ControlGood` 通过）
- 位置：`testing/llmtest/contract.go:114`、`:126-133`
- 触发条件：外部适配器用该套件自测，并出现下列任一错误。
- 预期：`contract.go:24-26` 声明验证原生工具循环所需的不变量；`llm/stream_client.go:16`、`:28` 规定完整工具调用只出现在成功的 Done 块。
- 实际：套件都通过，同一客户端交给 Agent 时工具执行 0 次：

| 流的错误 | 契约 | Agent |
|---|---|---|
| 调用放在非 Done 块 | PASS | `模型未返回最终答案或完整工具调用` |
| 参数为 `["1"]` | PASS | `工具 lookup 的参数必须为 JSON 对象` |
| 两个调用 ID 相同 | PASS | `工具调用 ID 或名称无效` |

- 原因：`:114` 从任意块累加调用；`:130` 只检查 JSON 合法；没有检查 ID 唯一。
- 修复方向：只接受 Done 块中的调用，要求参数为 JSON 对象、ID 唯一。

### testing-r2-05 取消契约漏检 goroutine 泄漏

- 严重度：P2；证据：已复现（`TestR2CancelLeakPasses`）
- 位置：`testing/llmtest/contract.go:79-91`
- 触发条件：适配器向通道发送时不看 ctx。
- 预期：`llm/client.go:14-17` 约定调用方停止读取时取消 ctx，生产方应随之退出。
- 实际：套件取消后仍持续读空通道，忽略 ctx 的生产 goroutine 也能发完并关闭，用例通过；调用方取消并停止读取时，该 goroutine 3 秒后仍阻塞。
- 修复方向：取消后先停止读取一段时间，再确认通道已关闭，且取消后不再有正常完成的 Done 块。

### testing-r2-06 MockStore 返回并保存内部引用

- 严重度：P2；证据：已复现（`TestR2StoreSnapshotMock`；同一用例对 `memory.Store` 通过）
- 位置：`testing/mocks/mock_store.go:51-52`、`:80`、`:158`、`:161`
- 触发条件：被测代码 `Get` 后就地修改值，却忘记 `Put`。
- 预期：`store/store.go:44` 说明 Get/Search 返回的快照修改不会写回；`store/README.md:3` 对真实实现作同样承诺。
- 实际：修改直接进入 mock（`"[苹果 梨]" should have 1 item(s), but has 2`），测试假通过，换成真实存储后数据丢失。并发读写同一值还会形成数据竞争，锁不起保护作用。
- 修复方向：直接包装 `memory.Store`，或在 Put/Get/Search 时复制。

### testing-r2-07 MockStore.Search 忽略 prefix、limit 以外的过滤条件

- 严重度：P2；证据：已复现（`TestR2StoreFilterMock`；`memory.Store` 对照通过）
- 位置：`testing/mocks/mock_store.go:152-169`
- 触发条件：`Search(ctx, ns, {"tenant": "甲公司"})`。
- 预期：`store/store.go:33` “finds values matching the filter”，没有该元数据的记录不匹配。
- 实际：返回命名空间内全部记录，不报错。过滤条件写错或漏写元数据的代码也能通过测试。README 只写了“支持 prefix”，没有说明其余条件会被静默忽略。
- 修复方向：按元数据匹配，或对不支持的条件返回错误。

### testing-r2-08 MockLLMClient 流式结果丢失 FinishReason、用量明细与模型名

- 严重度：P2；证据：已复现（`TestR2MockLLMDropsFinishReason`、`TestR2MockLLMDropsUsage`）
- 位置：`testing/mocks/mock_llm.go:126`、`:214`
- 触发条件：`SetResponses` 设置 `FinishReason: "length"` 或 `Usage`，再经 Builder 或 `llm.Complete` 使用。
- 预期：README:75 说明流式方法把 `Complete` 的结果返回。
- 实际：`length` 变成 `stop`；只设 `Usage` 不设 `TokensUsed` 时总量为 0，提示与补全用量始终为 0；`Model` 为空。用它测截断处理时，测到的是正常结束；测用量预算时，记到的是 0。
- 修复方向：终止块从 `CompletionResponse` 带上这些字段，空 `FinishReason` 才默认 `stop`。

### testing-r2-09 MockStore 命名空间编码会碰撞

- 严重度：P3；证据：已复现（`TestR2StoreNamespaceMock`；`memory.Store` 对照通过）
- 位置：`testing/mocks/mock_store.go:233-242`
- 触发条件：命名空间元素含 `/`，如 `["a/b"]` 与 `["a","b"]`。
- 实际与预期：两者共用数据；真实实现用长度前缀区分（`store/README.md:15`）。
- 修复方向：复用 store 的命名空间编码。

### testing-r2-10 MockStore 的错误与取消行为不同于真实存储

- 严重度：P3；证据：已复现（`TestR2StoreNotFoundMock`、`TestR2StoreCancelMock`；`memory.Store` 对照通过）
- 位置：`testing/mocks/mock_store.go:32`、`:84`
- 触发条件：读取不存在的键；用已取消的 ctx 写入。
- 实际与预期：不存在时 Kind 为 `internal`，真实实现为 `not_found`（`store/memory/memory.go:125,130`）；已取消的 `Put` 仍写入并返回 nil，真实实现返回 `context.Canceled`。按 Kind 区分“没有数据”的代码无法用它测试。接口没有写明这两点，故定 P3。
- 修复方向：返回 `KindNotFound`，各方法先检查 `ctx.Err()`。

### testing-r2-11 请求历史声称是副本，内容仍被共享

- 严重度：P3；证据：已复现（`TestR2MockLLMHistoryAliased`、`TestR2ScriptedImagesAliased`）
- 位置：`testing/mocks/mock_llm.go:77`、`:183`、`:143`；`testing/mocks/scripted_client.go:149-157`
- 触发条件：调用方在请求后复用 `Messages` 切片，或修改 `Images` 元素。
- 预期：`mock_llm.go:139` 写“returns a copy”；`scripted_client.go:33`、`:186` 写“深拷贝”。
- 实际：第一次请求的历史由“第一问”变成“第二问”；`ScriptedClient` 复制了消息，但漏了 `Images`。
- 修复方向：`MockLLMClient` 复用 `copyRequest`，并在其中复制 `Images`。

### testing-r2-12 ScriptedClient 的 Match 发生 panic 或 FailNow 后永久持锁

- 严重度：P3；证据：已复现（`TestR2ScriptedMatchPanicLocks`）
- 位置：`testing/mocks/scripted_client.go:96-111`
- 触发条件：`Match` 内越界，或调用 `require`（`runtime.Goexit`）；之后调用 `Calls()`、`Hits()` 或再次请求。
- 实际与预期：`Match` 在持锁时执行，解锁没有用 defer，之后所有方法永久阻塞；清理函数里读 `Calls()` 会让测试挂到超时，掩盖真正的断言失败。预期失败原样报告。
- 修复方向：持锁段抽成函数并用 defer 解锁。

### testing-r2-13 MockToolExecutor 持锁调用自定义函数

- 严重度：P3；证据：已复现（`TestR2ExecutorCallbackDeadlock`）
- 位置：`testing/mocks/mock_tools.go:202-215`
- 触发条件：`SetExecuteFunc` 的函数中调用 `GetExecuteCalls()`，例如“第一次失败、第二次成功”。
- 实际与预期：同一把锁重入，死锁。预期可以读取次数。
- 修复方向：取出函数后先解锁再调用。

### testing-r2-14 MockLLM 的 SetFunctionResponse 不生效，Reset 不清分块

- 严重度：P3；证据：已复现（`TestR2FunctionResponseIgnored`、`TestR2ResetKeepsStreamChunks`）
- 位置：`testing/mocks/mock_llm.go:65-69`、`:85-103`、`:147-157`
- 触发条件：按 README:197-211 设置函数响应；或 `MockStreamingLLMClient` 设置分块后调用 `Reset()`。
- 实际与预期：`functionResponses` 只写不读，返回固定文本 `calculator(expression='2 + 2')`，设置的 42 从不出现；`Reset` 是内嵌类型的方法，碰不到 `streamChunks`，上一用例的“旧”继续返回。预期分别为使用设置值、“重置状态”。
- 修复方向：使用或删除该设置；为流式类型实现自己的 `Reset`。

### testing-r2-15 panictest 把已恢复并打印的 panic 判为崩溃

- 严重度：P3；证据：已复现（`TestR2RecoveredPanicLogged`）
- 位置：`testing/panictest/panictest.go:35`
- 触发条件：`fn` 恢复 panic 后，日志中含 `panic:`。
- 预期：`:22` 断言的是“没有未恢复的 panic”。
- 实际：子进程退出码为 0，且打印了存活标记，父测试仍失败：`子进程未正常存活：<nil>`。
- 修复方向：退出码与存活标记已能判断，去掉字符串检查。

### testing-r2-16 README 的 agenttest 示例不能编译

- 严重度：P3；证据：已确认（`testing/README.md:413-417` 对照 `execution/scope.go:342`）
- 触发条件：照抄示例。
- 实际与预期：示例写 `spec := execution.ConfigureSpec(spec, h.Scope())`；真实签名是 `ConfigureSpec(spec, s, agentID string) (builder.Spec, error)`，少一个参数并漏接 error。
- 修复方向：改正示例。

## 存疑

无。

## 已排除

- 完整回放时失败的工具会被重跑：不可达。持久运行中工具失败会中止该轮（`builder/tool_events.go:588`），`Turns` 不返回中止轮（`TestR2FailedToolTurnNotReplayable` 通过）。只剩 r2-01 的内层操作路径。
- 记录失败与实跑成功且值为 `null` 被判相同（`TestR2FailedVsNullCompleted` 能构造）：需要直接调用 `durable.Do`，且成功值恰为 null；未找到经 Agent 的可达场景，修 r2-01 时一并比较状态即可。
- 同一操作先失败、再次调用后成功，`Diverged` 恢复为 false（`TestR2RetryHidesDivergence` 能构造）：最终结果确与记录相同，字段含义没有被违反。
- 收件箱快照只剩最终状态，回放会漏掉 Steer 输入：领取由 `loop/inbox/N`、`followup-batch/N` 记为操作并回放（`builder/tool_events.go:108`、`builder/handle.go:160-203`）。
- `durable.Runner` 快照读到最终状态、改提示词未切开时报错：`HARNESS_CORE_DESIGN.md:674-675` 写明的限制。
- 契约放行缺 `FinishReason` 的 Done 块：Agent 能正常执行（`TestR2MissingFinishReason` 通过）。
- agenttest 预算使用真实计时器，`Travel` 不触发 ctx 超时：边界检查使用注入时钟，没有相反契约。
- agenttest 持久目录跨实例恢复：工具只执行一次，行为与生产一致（`TestR2JournalDirRestart` 通过）。
- `panictest.Run` 中 `t.Skip` 导致父测试失败（`TestR2SubtestRun`）：跳过后无法证明存活，报失败是保守选择。
- `MockToolExecutor.Reset`、`MockTool.Reset` 保留自定义函数（`TestR2ExecutorResetKeepsFunc`）：“重置状态”没有说明是否含行为配置，不能认定违约。
- 两个契约夹具都为 nil 时零检查通过：字段可选，属于调用方未提供夹具。

## 移交

无。

## 与第一轮对比

以下为阶段二内容，上文盲审发现未改动；更正只写在本节。

| 第一轮编号 | 第二轮编号 | 归类 | 核实依据 |
|---|---|---|---|
| testing-01（P2） | r2-02（P2） | 两轮一致 | `replay.go:91-96` 无图片字段。第一轮另指出从 `ModelTurn(0)` 切开时图片静默丢失，同一根因 |
| testing-02（P2） | r2-08（P2） | 两轮一致 | `mock_llm.go:126`、`:214` |
| testing-03（P2） | r2-04（P2） | 两轮一致，本轮范围更大 | 本轮多出“参数为数组”“ID 重复”两种。第一轮把重复 ID 列为已排除，不成立：`builder/tool_events.go:200-201` 明确拒绝；第一轮的复现先触发 `MaxIterations`，没有走到这项检查 |
| testing-04（P2） | r2-09（P3） | 两轮一致，取 P2 | 会读到并清除另一命名空间的数据，属边界条件下结果错误，本轮定低了 |
| testing-05（P2） | r2-06（P2） | 两轮一致 | `mock_store.go:51-52`、`:80`、`:158`；第一轮另复现了 `Namespaces()` 返回内部切片（`:214`） |
| testing-06（P2） | r2-07（P2） | 两轮一致 | `mock_store.go:152-169` |
| testing-07（P2） | r2-10（P3） | 两轮一致，取 P2 | “不存在则新建”是常见分支，用替身必然走错；本轮另复现了忽略已取消的 ctx |
| testing-08（P3） | r2-11（P3） | 两轮一致 | `mock_llm.go:77`、`:183`；`scripted_client.go:149-157` |
| testing-09（P3） | r2-13、r2-12（P3） | 两轮一致，拆为两条 | r2-13 即 `ExecuteParallel` 部分。`Match` 回读状态死锁已由 `TestR2P2MatchReadsCalls` 复现；r2-12 是同一处持锁的另一触发条件（panic、FailNow），只加 defer 修不好回读死锁，故保留两条 |
| testing-10（P3） | r2-14（P3，分块部分） | 两轮一致 | 本轮把 `MockTool`、`MockToolExecutor` 的 `Reset` 保留自定义函数列为已排除，现更正为成立：`testing/README.md:388-390` 写明“重置以复用 Mock”，`TestR2P2MockToolReset` 与 `TestR2ExecutorResetKeepsFunc` 均复现上个用例的结果 |
| testing-11（P3） | r2-14（P3，函数响应部分） | 两轮一致 | `functionResponses` 只写不读 |
| testing-12（P3） | 无 | 第一轮独有·成立 | `scripted_client.go:129` 首块只填 `Delta`；`llm/stream_client.go:34` 规定 `Content` 为累计全文。`TestR2P2ScriptedFirstChunkContent` 输出 `done=false delta="你好" content=""` |
| testing-13（P3） | r2-15（P3） | 两轮一致 | `panictest.go:35` |
| testing-14（P3） | r2-01（P2） | 两轮一致，取 P2 | 第一轮定 P3 是因为没有用完整 Agent 复现；本轮经 Agent 与工具内的 `durable.Do` 复现，并多出一个后果：未选中的失败操作被实跑。第一轮的第二种情形（重试后成功，报告无分歧但后续全部实跑）本轮列为已排除，现更正为成立：`replay.go:310-313` 不复位 `cut`，与 README:456 不符 |
| testing-15（P3） | r2-16（P3） | 两轮一致 | 编译错误已复现（`TestR2P2Readme`）。第一轮另指出断言的 `run_end` 不存在，成立：`TestR2P2RunEndEvent` 实际事件为 `agent_start … agent_end` |
| 无 | r2-03（P3） | 第二轮新增 | 重放丢失输入来源 |
| 无 | r2-05（P2） | 第二轮新增 | 取消契约漏检 goroutine 泄漏 |

第一轮没有不成立或未定的发现。

查重：在 `BUG_HUNT_REPORT.md`、合并审计（含 §10）和 `doc/项目纪要-costa.md` 中检索，两条新增均未记录，也不是有意推迟的取舍。`docs/audit/CODE_QUALITY_AUDIT.md` 的 TEST-009 只说契约套件子用例少，没有指出 r2-05 的误判。

### 第一轮存疑项

| 编号 | 结论 | 依据 |
|---|---|---|
| S1 记忆变化后重放可能报输入改变 | 不成立 | 召回快照与采用的引用分别记为 `memory/recall`、`memory/use/<轮>` 操作（`builder/memory_recall.go:44`、`:64`），重放读记录。`TestR2P2MemoryChangedReplay` 用最小记忆后端，记录后改掉记忆再重放：三个边界都是 `replayed`，没有重新取快照，也没有报错。没有用 `*memory.Memory` 实测 |

### 对比后的数量

共 17 条成立：P0×0、P1×0、P2×9、P3×8；存疑 0。

- P2：r2-01、02、04、05、06、07、08、09、10
- P3：r2-03、11、12、13、14、15、16，testing-12
- 按第一轮编号：两轮一致 14（对应本轮 14 条），第一轮独有·成立 1，不成立 0，未定 0；第二轮新增 2。

### 阶段二复现命令

```bash
cd /Users/costalong/code/go/src/github.com/kart-io/goagent
D=/private/tmp/claude-501/s/907756126884/scratchpad/r2/testing
GOWORK=off go test -overlay=$D/overlay_phase2.json -run '^TestR2P2' -v ./testing/...
GOWORK=off go test -overlay=$D/overlay_readme.json -run '^TestR2P2Readme$' ./testing/agenttest/
```

`TestR2P2MemoryChangedReplay` 通过，用于排除 S1；其余失败，即问题存在。第二条命令的预期结果是编译失败。

## 主会话复核

- 结论：成立 17 条（P2×9、P3×8），存疑 0。两轮一致 14、第一轮独有成立 1、否定 0、新增 2。正文中 r2-09、r2-10 标 P3，以对比节的 P2 为准。
- 重跑：三个 overlay 都加 `-race` 重跑，通过与失败的用例和报告一致；README 示例按预期编译失败。
- 源码核对：`replay.go` 的 `prepareSave` 对 `failed` 状态一律算分歧，`Turn` 没有图片字段；`contract.go:79-91` 取消后仍持续读空通道，`:114` 从任意块累加调用，`:130` 只检查 JSON 合法；`mock_store.go` 直接返回并保存内部指针，`Search` 只认 `prefix` 与 `limit`，命名空间用 `/` 拼接。
- 影响限于测试工具：契约或替身放行的错误会让使用方的测试假通过，不直接影响生产运行。
- 第一轮存疑 S1 的排除用的是最小记忆后端，没有用 `*memory.Memory` 实测。
