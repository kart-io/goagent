# builder Bug 审核（第二轮）

范围：`builder/*.go`（不含 `builder/contextpolicy`）。

## 结论

- 盲审：P0 0、P1 3、P2 1、P3 7，共 11 条（10 条已复现，1 条已确认）；存疑 4 条，不计数。
- 对比后（两轮合并）：P0 0、P1 3、P2 3、P3 9，共 15 条。其中两轮一致 3 条，第二轮新增 8 条，第一轮独有且成立 4 条；第一轮没有被否定或未定的发现。
- 最重要：
  1. builder-r2-01：工具里用 `child.Start` 运行的子 Agent 会收到父会话的历史对话，父会话内容泄漏给子 Agent 的模型。
  2. builder-r2-02：配置了 `SessionLog` 的持久 Handle 一旦进入 Followup 轮，中断后用同一执行键永远无法恢复。
  3. builder-r2-03：父子 Agent 都配置 Offload 时，子 Agent 的证据不释放；复用同一 Offload 的多次子执行还会互相冲突而失败。

盲审独立性说明：开工时执行过 `git log --oneline` 前 3 条，看到三条提交标题（启动第二轮、修正 README 路径、新增合并报告）；会话压缩后的启动钩子多次自动注入 claude-mem 标题列表（如 “P0 and P2 Bug Hunt Details for Workflow, Durable Operations, and Internal Scopes”）。两者都没有 builder 的具体发现，也没有据此查询。写下本节“发现”之前没有打开过第一轮报告、合并报告和项目纪要。

复现测试：`/private/tmp/claude-501/s/907756126884/scratchpad/r2/builder/r2_bug_test.go`，在仓库目录运行：

```
go test -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/builder/overlay.json -run '^TestR2' ./builder/ -timeout 90s -v
```

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| agent_usage.go | 151 | 是 | 参与 08 |
| builder.go | 273 | 是 | 09 |
| capabilities.go | 18 | 是 | 无 |
| config_options.go | 298 | 是 | 11 |
| config_snapshot.go | 22 | 是 | 10 |
| configurable_agent.go | 285 | 是 | 存疑 1 |
| doc.go | 3 | 是 | 无 |
| durable_turn.go | 333 | 是 | 无 |
| errors.go | 14 | 是 | 无 |
| events.go | 252 | 是 | 参与 01、07 |
| execution_gate.go | 82 | 是 | 参与 11 |
| handle.go | 567 | 是 | 01、参与 02 |
| hooks.go | 276 | 是 | 参与 05 |
| image_resolver.go | 257 | 是 | 无 |
| logging.go | 12 | 是 | 无 |
| long_term_memory.go | 79 | 是 | 无 |
| loop_exhausted.go | 111 | 是 | 无 |
| loop_hooks.go | 670 | 是 | 04、05、08 |
| memory_recall.go | 160 | 是 | 无 |
| model_budget.go | 49 | 是 | 无 |
| model_cache_key.go | 187 | 是 | 无 |
| model_cache.go | 393 | 是 | 参与 10 |
| model_call.go | 453 | 是 | 参与 08、存疑 3 |
| offload.go | 66 | 是 | 03、09 |
| output_validation.go | 39 | 是 | 无 |
| panic.go | 15 | 是 | 无 |
| request_manifest.go | 74 | 是 | 无 |
| retrieval.go | 194 | 是 | 无 |
| runnable.go | 75 | 是 | 11 |
| session_log.go | 427 | 是 | 02、存疑 2 |
| spec.go | 180 | 是 | 无 |
| tool_events.go | 747 | 是 | 06、参与 01 |
| user_input.go | 31 | 是 | 无 |
| waiting.go | 84 | 是 | 07 |

## 发现

### builder-r2-01 用 Start 运行的子 Agent 收到父会话历史（P1，已复现）

- 位置：`handle.go:364-372`、`events.go:57-61`、`events.go:200`、`tool_events.go:47`。
- 触发条件：父 Agent 配置 `SessionLog` 且已有历史，或正处于 Followup 轮；工具里用收到的 ctx 调用 `child.Start(ctx, …)`。
- 原因：父执行把历史放进 `historyKey`。`ExecuteStream` 入口会清空它（`events.go:45`），但 Handle 直接走 `executeStream`，那里只清 `sessionLogKey`；`Handle.run` 首轮 `history==nil` 时也不覆盖，子 Agent 于是读到父历史。
- 预期：子 Agent 不继承父对话。`handle_nested_test.go:48` `TestNestedAgentDoesNotInheritParentFollowupHistory` 已要求这一点，但只覆盖 `AsRunnable`；README_CN 支持在工具里用 Handle 启动子 Agent。
- 复现：`TestR2NestedStartInheritsParentHistory`（两种触发方式都失败）。

```
子请求:
    第一问
    第一轮机密
    子任务
Error: "第一问\n第一轮机密\n子任务\n" should not contain "第一轮机密"
```

- 修复方向：`Handle.run` 每轮都写入 `historyKey`，首轮写空值。

### builder-r2-02 SessionLog 下持久 Followup 无法用原执行键恢复（P1，已复现）

- 位置：`session_log.go:288-305`（`laterTurn`）、`handle.go:364-372`。
- 触发条件：持久运行、配置 `SessionLog`、已进入 Followup 轮；该轮中断后用同一执行键再次 `Start`。
- 原因：`Start` 总是从第 0 轮重放。会话日志里第 0 轮之后已有键为 `followup/N` 的 `turn/start`，`completedSessionTurn` 把它当作别的后续轮次，返回 KindConflict。Handle 自己派生的后续轮次没有被识别。
- 预期：README_CN:91“用同一执行键再次 Start 会恢复未领取的输入，并按记录的批次继续 Followup 轮次”；文档没有声明 SessionLog 下不支持。
- 影响：已领取的 Followup 输入停在日志里，只能换执行键从头开始。
- 复现：`TestR2DurableFollowupResumeWithSessionLog`；无会话日志的对照组通过。

```
会话日志: 执行键已绑定其他输入或历史轮次，须使用新的执行键
--- PASS: .../会话日志=false
--- FAIL: .../会话日志=true
```

- 修复方向：判断后续轮次时，把由本执行键派生的 `followup/N` 视为同一次运行，并让重放的第 0 轮使用当时的历史。

### builder-r2-03 嵌套执行复用父 Agent 的临时结果作用域（P1，已复现）

- 位置：`offload.go:41-44`，调用点 `tool_events.go:371`；键的构成见 `contextpolicy/offload.go:250`。
- 触发条件：非持久运行，父 Agent 配置了 Offload，其工具用同一 ctx 运行也配置 Offload 的子 Agent。
- 原因：`offloadScope` 只看 ctx 里有没有 ResultScope，分不清是宿主提供的还是父 Agent 由 Builder 临时生成的；是后者时子执行也不返回 release，而父执行只释放自己的 Offload。
- 实际：
  1. 子 Agent 的 Offload 写入的证据永不释放，`MemoryStore` 等随执行次数持续增长。
  2. 同一父执行内多次子执行共用一个 Offload 时，作用域、nonce、轮次都相同；工具调用 ID 也相同（部分兼容提供方返回 `call_0` 这类 ID）而内容不同，子执行以内容冲突失败。
- 预期：COMPOSABLE_ORCHESTRATION_CN:54“非持久执行未提供作用域时，Builder 生成临时作用域并在执行结束后自动释放”。
- 复现：`TestR2NestedOffloadNotReleased`、`TestR2NestedOffloadConflict`；后者的对照组（父 Agent 不配 Offload）通过。

```
写入=2 释放=0
Error: result identity or content conflict   （父 Agent 配 Offload）
```

- 修复方向：标记 Builder 生成的作用域，嵌套执行遇到这种作用域时生成并释放自己的作用域。

### builder-r2-04 Redirect 把重试前作废的片段写进历史（P2，已复现）

- 位置：`loop_hooks.go:607-613`、`626`。
- 触发条件：`ReplayablePartialOutput=true`，请求流出部分文本后失败并原样重试，重试流出文本时调用 `Redirect`。
- 实际：`partial` 在同一模型操作的多次尝试间累加，历史中助手消息是“作废片段有效片段”。
- 预期：`config_options.go:104-106` 说明失败请求的增量会被丢弃；Redirect 只应保留当前请求已流出的文本。
- 复现：`TestR2RedirectKeepsDiscardedAttemptText`。

```
expected: "有效片段"
actual  : "作废片段有效片段"
```

- 修复方向：每次重试开始时清空 `partial`。

### builder-r2-05 FailOpen 钩子出错后返回值仍被采用（P3，已复现）

- 位置：`loop_hooks.go:402-410`（TurnStopping）、`428-435`（RequestError）。
- 触发条件：FailOpen 规则同时返回非空结果与 error。
- 实际：两处都忽略 `runRule` 表示“是否有效”的返回值。TurnStopping 的文本迫使模型续跑；RequestError 的重试决定照样执行。PreStep 检查了该返回值，行为正确。
- 预期：`tools/hookspec.go:43-45` 规定 FailOpen 忽略失败的钩子。
- 复现：`TestR2FailOpenResultStillUsed`（两个子测试）。

```
TurnStopping: expected: 1  actual: 2   （模型请求数）
RequestError: An error is expected but got nil.
```

- 修复方向：`runRule` 返回 false 时丢弃结果并继续下一条规则。

### builder-r2-06 同回合重试后 usage_complete 误报 true（P3，已复现）

- 位置：`tool_events.go:474-486`。
- 触发条件：一次请求已流出文本后失败，没有用量报告，由 RequestError 原样重试成功。
- 实际：`usage_complete=true`，而同一次执行的预算账本记录了 1 条未知用量。
- 预期：EXECUTION_CONTRACT_CN:87“标识……用量是否完整；未知用量不伪造”。`model_calls` 不另计重试是文档声明，不在本条内。
- 复现：`TestR2UsageCompleteIgnoresFailedAttempt`。

```
root unknown=1 metadata=map[... model_calls:1 new_model_invocations:2 usage_complete:true usage_reports:1]
```

- 修复方向：把失败尝试的未知用量纳入 `usage_complete` 的判断。

### builder-r2-07 并发批次的 error 事件标错工具（P3，已复现）

- 位置：`events.go:160-162`、`tool_events.go:280`、`waiting.go:55-84`。
- 触发条件：`ParallelToolCalls>=2`，同批中第一个工具成功，后一个返回持久等待。
- 实际：`parallelFailure` 在发出任何 `tool_end` 之前返回，`running[0]` 是已成功的第一个工具，事件写成 `Tool="good"`。
- 预期：`events.go:23-25` 规定 error 事件的 Tool 是失败的那个工具。
- 复现：`TestR2ParallelErrorTool`。

```
Tool="good" err=agent is waiting for host continuation: 1 pending wait(s)
expected: "waits"  actual: "good"
```

- 修复方向：提前返回时把出错的工具名随错误带出。

### builder-r2-08 替换消息的重试丢弃用量登记错误（P3，已复现）

- 位置：`model_call.go:128`、`214`、`242`，`loop_hooks.go:634-637`。
- 触发条件：失败请求的用量登记返回错误（测试用无效用量触发；持久预算存储写入失败走同一条路径），且 RequestError 决定替换消息或客户端。
- 实际：错误与 `replanRequest` 合并后，外层 `errors.As` 只取出 replan 就继续请求，登记错误消失。原样重试时，同一错误会终止执行。
- 预期：用量登记失败不应静默丢失，两条重试路径一致。
- 复现：`TestR2ReplanSwallowsUsageError`；“改写=false”对照组通过。

```
改写=false: requests=1 err=upstream unavailable / 模型用量证据无效: invalid usage evidence
改写=true : requests=2 err=<nil>
```

- 修复方向：`replanRequest` 与其他错误并存时，先返回其他错误。

### builder-r2-09 类型化 nil 工具使 Build panic（P3，已复现）

- 位置：`builder.go:193`、`offload.go:30`。
- 触发条件：`Spec.Tools` 含类型化 nil（如 `(*tools.BaseTool)(nil)`），并配置 `ReturnDirectTools` 或 `Offloads`。复现覆盖前者；后者是同样的判断，仅由代码确认。
- 实际：两处只判断 `tool != nil` 就调用 `Name()`，空指针 panic。`validateToolset` 能识别类型化 nil，但只收集错误，不提前返回。
- 预期：与不配这两项时一样返回“第 0 个工具不能为 nil”。
- 复现：`TestR2TypedNilTool`；不配 `ReturnDirectTools` 的对照组通过。

```
Panic value: runtime error: invalid memory address or nil pointer dereference
tools.(*BaseTool).Name  tools/tool.go:49
builder.(*specBuilder).build  builder/builder.go:193
```

- 修复方向：复用 `validateToolset` 的 nil 判断。

### builder-r2-10 Build 后修改 Spec.Model.ModelCache 会影响已有 Agent（P3，已复现）

- 位置：`config_snapshot.go:6-22`。
- 触发条件：构建后修改 `spec.Model.ModelCache` 指向的结构（如复用同一 Spec 构建下一个 Agent 前改 `Cache`、`TTL`、`Scope`）。
- 实际：快照只复制指针，旧 Agent 改用新缓存；并发执行时还构成数据竞争（此点为推断，未用 `-race` 跑）。`TurnMigration`、`RequestBudget` 同样只复制指针，未单独复现。
- 预期：README_CN:59“后续修改 Spec 的字段……不会追溯修改已有 Agent”。所列按引用共享的是业务对象，不含配置结构。
- 复现：`TestR2SnapshotSharesModelCache`。

```
构建时缓存写入=0 后改缓存写入=1
```

- 修复方向：快照时复制这些配置结构本身。

### builder-r2-11 文档仍称同实例调用会排队（P3，已确认，文档漂移）

- 位置：`docs/guides/EXECUTION_CONTRACT_CN.md:61`（英文版同段）、`config_options.go:85`、`runnable.go:14-16`；实现 `execution_gate.go:48-56`。
- 实际：执行门非阻塞，忙时立即返回 KindConflict；上述三处仍写“可取消的串行执行门，Timeout 包含排队时间”。README_CN 与实现一致。
- 影响：调用方按文档并发调用会收到冲突错误，而不是等待。
- 修复方向：改这三处说明。

## 存疑

1. `Spec.ErrorHandler` 返回 nil 时，失败以没有 Output 的 `done` 结束（`configurable_agent.go:121-123`，`TestR2ErrorHandlerNil` 输出 `终态 type=done output=<nil> err=<nil>`）。行为已观察到，但字段没有 godoc，不知是否允许吞掉错误。最短验证：由维护者确认该回调的约定。
2. 非持久运行中，会话日志先写 `turn/end` 再登记长期记忆任务，登记失败后不会补登（`session_log.go` finish）。错误会返回调用方，`memory/README.md:139` 没写失败时的承诺。最短验证：确认该承诺，再让 `EnqueueTurn` 首次失败后观察下一轮。
3. 非持久路径接受没有 FinishReason 的结束块，持久路径要求 `stop` 或 `tool_calls`。现有测试依赖前者。缺少契约证据；最短验证：用提供方适配器检查断流时是否会产生没有 FinishReason 的 `Done`。
4. 中间件 `OnError` 吞掉某轮失败后，`Handle.transcript` 可能仍是更早一轮的对话，随后的 Followup 看不到该轮输入。只读了代码；最短验证：两轮 Followup，第二轮模型失败并由中间件吞掉，检查第三轮请求。

## 已排除

- 温度 0 与未设置温度共用缓存键：`llm/temperature.go:38-44` 的 `MarshalJSON` 在显式设置时写出 0，键不同；`Kind` 明确不参与哈希。
- HookMonitor 在 TurnStopping、RequestError 阶段被当作强制执行：Build 会拒绝这两个阶段的 Monitor。
- 输出校验失败后会话日志仍保留该轮：EXECUTION_ACCEPTANCE_CN:21 写明校验器不回滚会话日志。
- 读到 `done` 后立刻再次调用得到冲突：文档要求读完事件流。
- `execute` 与 `beginExecution` 重复设置超时：两者相同，没有可见影响。
- 被 Redirect 中断的请求没有用量：`usage_complete` 为 false，保守正确。
- 最后一轮 Redirect 后返回额度耗尽：文档说明 Redirect 占用一次额度。
- 唤醒决定记为 false 后恢复时 Steer 留在 `PendingInputs`：有文档说明。
- ToolFilter 拒绝全部工具时，空列表经日志往返变成 nil 而放开全部工具：往返后仍非 nil。
- 子 Agent 自己的 SessionID 被 ctx 覆盖：README_CN:99 规定用 `WithSessionID` 指定。
- RequestBudget 改写历史消息、Request 钩子 FailOpen 后残留改动：前者重建切片，后者有回滚副本。

## 移交

无。builder-r2-03 的根因与修复点都在 builder。

## 与第一轮对比

第一轮附录代码已在当前工作区重跑，发现逐条回源码核对：

```
go test -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/builder/overlay_r1.json -run '^TestHunt' ./builder/ -timeout 90s -v
```

| 第一轮编号 | 第二轮编号 | 归类 | 核实依据 |
|---|---|---|---|
| builder-01（P2） | builder-r2-07（P3） | 两轮一致，取 P2 | 两轮测试都失败。并行工具加审批等待是正常装配，宿主按 `Tool` 展示会指错等待审批的工具，不只是显示瑕疵 |
| builder-02（P2） | 存疑 2 | 第一轮独有·成立（P2） | `TestHuntEnqueueLost` 重跑：两轮只登记 1 个任务。`session_log.go` 先写 `turn/end` 再调 `notifyEnded`；下一轮只补登没有 `turn/end` 的轮次。`memory/README.md` 抽取流程第 1 步写明轮次结束后登记。崩溃变体仅由代码确认 |
| builder-03（P3） | 已排除第 4 项 | 第一轮独有·成立（P3） | `TestHuntDoneThenExecute` 重跑：300 次中 1 次冲突。`AGENT_COMPOSITION.md:74` 写明 `done` 表示这次调用已完成；EXECUTION_CONTRACT_CN:61 只限制“尚未消费完事件”，读到 `done` 已没有后续事件。盲审的排除理由有误 |
| builder-04（P3） | 无 | 第一轮独有·成立（P3） | `TestHuntOffloadReleaseSession` 重跑：日志有成功的 `turn/end`，调用方得到 `out=<nil> err=清理失败`；`tool_events.go:372-378` 清理出错时把 response 置 nil |
| builder-05（P3） | builder-r2-09（P3） | 两轮一致 | 两轮测试在 `builder.go:193` 同处 panic |
| builder-06（P3） | builder-r2-10（P3） | 两轮一致 | 第一轮改 `Scope`、本轮改 `Cache`，都影响已有 Agent |
| builder-07（P3） | 无 | 第一轮独有·成立（P3） | `TestHuntTemperatureFingerprint` 重跑：两个 `ThresholdHash` 相同。`durable_turn.go:124-132` 不含 `TemperatureSet`；`model_call.go` 各哈希相同即接受重放，绕过 `AllowThresholdRelaxation`。端到端接受仅由代码确认 |
| — | builder-r2-01（P1） | 第二轮新增 | 第一轮分报告、合并报告、合并审计与项目纪要均无记录 |
| — | builder-r2-02（P1） | 第二轮新增 | 同上 |
| — | builder-r2-03（P1） | 第二轮新增 | 同上。builder-contextpolicy-05 也是重复调用 ID 的存储冲突，但根因是压缩后轮次编号回退，不是同一问题 |
| — | builder-r2-04（P2） | 第二轮新增 | 查重无记录 |
| — | builder-r2-05（P3） | 第二轮新增 | 查重无记录 |
| — | builder-r2-06（P3） | 第二轮新增 | 查重无记录 |
| — | builder-r2-08（P3） | 第二轮新增 | 查重无记录 |
| — | builder-r2-11（P3） | 第二轮新增 | 合并审计 K-15 已把行为改为忙时报错并标为已修复，只点名同步 QUICKSTART；这三处说明是遗漏 |

- 第一轮独有·不成立：无。第一轮独有·未定：无。
- 第一轮存疑项：无。
- 盲审更正：存疑 2 经核实成立，即 builder-02；“读到 `done` 后立刻再次调用得到冲突”不应排除，即 builder-03。存疑 1、3、4 仍存疑，第一轮未涉及。

## 主会话复核

重跑两轮复现测试，结果与报告一致；关键源码已核对。补记 1 条，合计改为 16 条：P0 1、P1 3、P2 3、P3 9，其中第二轮新增 9 条。

### builder-r2-12 图节点内读到的不可信内容没有写进会话日志，后续运行绕过污点审批（P0，已复现）

- 来源：`internal` 会话移交，见 [internal.md](internal.md) 的“移交”。移交时建议 P2；契约明确、写工具未经审批即执行，且不需要宿主误用，按规程“安全绕过”与 `internal-01` 同样取 P0。
- 位置：`builder/configurable_agent.go:81`、`builder/session_log.go:67`，两处只读 `InheritedTaint`，不读节点记录器。
- 触发条件：同一图节点内先经 Dispatcher 读取不可信内容，再运行带 `SessionLog` 的 Agent；之后独立运行同一会话。
- 预期：`docs/guides/EXECUTION_GOVERNANCE_CN.md:84` 写明只配会话日志时污点也会持久化，新实例一开始就带污点。
- 实际：后续运行写工具执行 1 次、审批 0 次；读取放在上一节点时，写工具执行 0 次并发起审批。
- 复现：`TestR2InternalSessionTaintPersist`，文件 `/private/tmp/claude-501/s/907756126884/scratchpad/r2/internal/bd2_test.go`，用同目录 `ov2.json` 注入。
- 修复方向：两处改读 `CurrentTaint`。只修 `internal-01` 不够：用 `ovfix.json` 试改后，该用例仍失败。

### builder-r2-13 Spec 与 Scope 共用不可比较的 SessionLog 时 Build panic（P3，已复现）

- 来源：`execution` 会话移交，见 [execution.md](execution.md) 的“移交”。主会话补记后，builder 合计 17 条：P0 1、P1 3、P2 3、P3 10，其中第二轮新增 10 条。
- 位置：`builder/spec.go:77`，用 `cfg.SessionLog != scopeLog` 直接比较接口。
- 触发条件：会话存储是不可比较的值类型（例如含切片字段的结构体包装），且 Spec 与 Scope 设置同一个存储。指针形式的存储不受影响。
- 实际：`runtime error: comparing uncomparable type`。预期：正常构建，或返回配置错误。
- 复现：`TestR2UncomparableSessionLogBuild`，文件 `/private/tmp/claude-501/s/907756126884/scratchpad/r2/execution/r2_test.go`，用同目录 `overlay.json` 注入，在 `./execution/` 运行。
- 修复方向：比较前判断动态值能否比较；与 `core-budget-05` 一并处理。
