# multiagent Bug 审核（第二轮）

> 盲审声明：阶段一只读源码、测试与契约文档，未看第一轮结果、纪要、提交记录与 claude-mem。会话钩子自动注入过若干历史标题（“系统性审核已完成”“其他包第二轮进度”一类），其中没有 multiagent 的具体发现，未采用、未展开。
> 审核基线：HEAD `fdbe5950`，与 `093f5ff1` 之间没有 `.go` 改动。未改产品代码；复现测试在草稿目录，用 `-overlay` 注入。

## 结论

盲审：P0 0 项、P1 2 项、P2 2 项、P3 2 项，全部已复现；存疑 2 项（不计数）。

对比后：成立 11 条，P1 2 项、P2 6 项、P3 3 项。两轮一致 0；第一轮独有且成立 5（`multiagent-01` 至 `05`）；不成立 0；未定 0；第二轮新增 6（`r2-01` 至 `r2-05`，以及由第一轮存疑 S1 转成立的 `r2-07`）。盲审的 `r2-06` 与既有审计已声明的行为重合，转为存疑，不计入。定级以“与第一轮对比”一节的建议为准：`r2-02` 由 P1 调为 P2，`multiagent-01` 建议由 P1 调为 P2。

最重要的几条（按盲审定级）：

1. `multiagent-r2-01`（P1）：`HandoffTools` 不隔离会话。父 Agent 的会话 ID 会覆盖成员自己的会话 ID：成员显式设了 `SessionID` 时委派必定失败；用 `execution.Scope` 绑定会话日志时，成员能看到父对话全文，还会中止父 Agent 的当前轮次，使父运行报错。
2. `multiagent-r2-02`（P1）：持久并行图里，分支一经 `IsolatedStep` 包装，兄弟分支失败后它已生效的结果就会丢失，恢复时副作用重复执行；同一分支不包装则只执行一次。

复现命令（在仓库根目录执行；`FAIL` 即缺陷存在）：

```bash
D=/private/tmp/claude-501/s/907756126884/scratchpad/r2/multiagent
GOWORK=off go test -overlay=$D/overlay.json -run '^TestR2' -count=1 -v ./multiagent/
```

`overlay.json` 把 `multiagent/zz_r2_test.go`、`multiagent/zz_r2_session_test.go` 映射到草稿目录的 `r2_test.go`、`r2_session_test.go`，仓库内不产生文件。包内原有测试 `GOWORK=off go test ./multiagent/` 全部通过。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| doc.go | 7 | 是 | 无发现 |
| errors.go | 10 | 是 | 无发现 |
| step.go | 160 | 是 | r2-03 |
| isolation.go | 98 | 是 | r2-01（根因）、r2-05 |
| isolated_step.go | 81 | 是 | r2-02 |
| handoff.go | 143 | 是 | 存疑 S-1 |
| handoff_tools.go | 248 | 是 | r2-01、r2-04、r2-06 |
| route.go | 60 | 是 | 无发现 |
| router.go | 72 | 是 | 无发现 |
| loop.go | 83 | 是 | 无发现 |
| sequential.go | 51 | 是 | 无发现（受移交 T-1 影响） |
| parallel.go | 70 | 是 | 无发现 |

目录没有子目录。测试文件按需阅读（`fixtures_test.go`、`audit_regression_test.go`、`handoff_test.go`、`taint_matrix_test.go`、`agent_step_isolation_test.go` 的相关部分），没有逐个通读。

## 发现

### multiagent-r2-01 HandoffTools 不隔离会话：成员沿用父会话 ID，或委派必定失败，或读到父对话并破坏父轮次

- 严重度：P1；证据：已复现
- 位置：`multiagent/isolation.go:48-98`（`isolateMember` 只处理权限与环境，不处理会话 ID）；`multiagent/handoff_tools.go:179-201`（把带父会话 ID 的 ctx 交给 Factory 与成员）。
- 触发链：`builder/tool_events.go:368-369` 在工具循环开始时把父 Agent 的 `SessionID` 放进 ctx。`Build` 总会给父 Agent 生成 `SessionID`（`builder/spec.go:89-97`），所以凡是 Builder 父 Agent 调用成员，ctx 必有父会话 ID。成员侧 `sessionLogID`（`builder/session_log.go:143-148`）以 ctx 为准，`builder/execution_gate.go:58-65` 再与实例绑定的会话比较。
- 预期：`HandoffTools` godoc 写明 “Each invocation opens a fresh isolated member session (C5): parent conversation history is never inherited”；`MULTI_AGENT_PATTERNS_CN.md` 治理差异表写明“每次委派开启隔离会话，不继承父对话历史”；`COMPOSABLE_ORCHESTRATION_CN.md:44` 要求宿主为每个 child 分配独立 SessionID。
- 实际，三种配置都不成立：

| 成员配置 | 实际结果 | 测试 |
|---|---|---|
| 设了 `Identity.SessionID`（按文档分配独立 ID），不需要任何会话日志 | 委派每次都失败，成员模型从未被调用，父模型收到 `conflict` failure | `TestR2SessionExplicitID` |
| 有自己的 `SessionLog`，没设 `SessionID` | 同一父会话内的多次委派共用一个会话，第二次看到第一次的全文 | `TestR2SessionTwoDelegationsShareHistory` |
| 不做会话配置，宿主用 `execution.Scope` 绑定 `SessionLog`（`Build` 自动取用） | 成员请求里有父对话全文；成员向父会话追加 `turn/end {"aborted":true}`；父运行随后报错 | `TestR2SessionScopeMemberSeesParent` |

```text
父模型看到的工具结果：{"failure":{"attempt":1,"branch":"refund","code":"conflict","message":"Agent 实例已绑定会话 \"member\"，不能切换到会话 \"session-20067f99-…\"（跨会话请创建独立实例）"},"output":null}

第二次委派的请求：user "{…\"objective\":\"核对甲客户订单\"…}"
第二次委派的请求：assistant "已核对"
第二次委派的请求：user "{…\"objective\":\"核对乙客户订单\"…}"

父 Agent 第二轮 err=会话日志: 会话日志已被并发写入：序号 9 处出现了其他写入者的 turn/end
  7 turn/start {"input":"帮我退款"}
  8 user/message {"message":{"role":"user","content":"帮我退款"}}
  9 turn/end {"aborted":true}
  10 turn/start {"input":"{…核对订单 42…}","input_origin":"upstream"}
成员请求：user "我的银行卡尾号 6222，仅限你知道"
成员请求：assistant "好的"
```

- 证伪尝试：`builder/README_CN.md:99` 说工具内的子 Agent 需要独立日志且共享同一 Store 时，宿主应自行用 `tools.WithSessionID` 绑定；`IdentityConfig.SessionID` 的注释也说明 ctx 优先。这些是 builder 层的规则，不能免除 `HandoffTools` 自己承诺的“每次调用开启隔离会话”；前两种情形也不涉及共享 Store。对照测试 `TestR2SessionControlIsolateEnv` 在 `IsolateEnv` 里改写会话 ID 后委派正常，说明缺口只在隔离层不处理会话。现有测试 `TestHandoffToolsMarksMemberInputAsUpstream` 直接调用工具、没有父 Agent，所以没有发现。
- 修复方向：`HandoffTools` 进入成员前，为每次调用在 ctx 上绑定成员专用的会话 ID（持久调用从执行键派生以保持恢复稳定，非持久用新 ID），并让成员显式声明的 `SessionID` 生效；补“真实父 Agent + Scope”的回归测试。

### multiagent-r2-02 IsolatedStep / AgentStep 使持久并行丢掉已生效分支的结果，恢复时重复执行副作用

- 严重度：P1；证据：已复现
- 位置：`multiagent/isolated_step.go:39-53`（用 `StreamRunnable` 再包一层），经 `multiagent/parallel.go:67` 的 `run.Invoke` 注册为分支。
- 触发条件：`CompileDurable` 的图含 `ParallelStep`，某分支经 `IsolatedStep`（`AgentStep` 内部同样经过它）。分支的副作用已提交并返回成功，但返回前 ctx 被取消：可以是兄弟分支失败（默认 `CompleteAll`），也可以是调用方取消。随后用同一运行 ID 恢复。
- 机理：`workflow/durable_parallel.go:158-189` 专门保留“已成功返回但 ctx 已结束”的分支结果，条件是 `b.Run` 返回成功。隔离包装的 `StreamRunnable.Invoke` 在 ctx 已取消时丢弃结果并返回取消错误，因此 `returned` 未被设置，分支按取消处理，恢复时重跑。
- 预期：`durable_parallel.go` 注释“已落定的分支副作用已经生效：兄弟分支失败或调用方取消后也要记下结果，否则恢复时会重跑”。隔离包装不应改变这一语义。
- 复现：`TestR2DurableSiblingFailureRerun`（兄弟失败）与 `TestR2DurableLateCancelRerun/*/parallel`（调用方取消）。唯一变量是是否包装：

```text
--- PASS: TestR2DurableSiblingFailureRerun/plain
--- FAIL: TestR2DurableSiblingFailureRerun/isolated
    首次 err=node "p": parallel branch "check": 库存服务暂不可用
    expected: int(1)  actual: int32(2)   扣款分支重复执行
--- PASS: TestR2DurableLateCancelRerun/plain/parallel
--- FAIL: TestR2DurableLateCancelRerun/isolated/parallel
```

- 影响边界：副作用已用 `durable.Do` 记录、或 Agent 设了 `DurableScope` 时，重跑会回放而不重复；直接在 `Run` 内产生副作用的自定义步骤会重复。
- 修复方向：隔离包装在内层已给出 Done 结果时，即使 ctx 随后结束也把该结果作为成功返回（注意保留清理错误）；或由 `workflow` 统一提供能保留晚到结果的调用方式，连同移交 T-1 一起修。

### multiagent-r2-03 绑定 execution.Scope 会话日志时，各 AgentStep 共用一个会话

- 严重度：P2；证据：已复现（与 r2-01 同一根因，入口不同）
- 位置：`multiagent/step.go:104-122`、`multiagent/isolation.go:48-98`
- 触发条件：在绑定了 `SessionLog` 的 `execution.Scope` 下运行含 `AgentStep` 的图。
- 预期：`AgentFactory` godoc“为每次节点执行新建一个 Agent 会话，避免循环与重复调用共享可变记忆”，且“并行分支与并发运行会同时调用它”是受支持的用法。
- 实际（`TestR2SessionScopeGraph`）：
  - 顺序图：第二个节点的模型请求带有第一个节点的输入与答复（3 条消息，应为 1 条）；
  - 并行图：两个分支重叠执行时互相中止，整个图失败；
  - 节点显式设 `SessionID`：第一个节点就报“已绑定会话 …，不能切换到会话 …”。

```text
请求 1：3 条消息 [{user 甲的任务} {assistant 甲的结论} {user 乙的任务}]
err=node "p": parallel branch "甲": 会话日志: 会话日志已被并发写入：序号 4 处出现了其他写入者的 turn/end
err=node "甲": Agent 实例已绑定会话 "会话-甲"，不能切换到会话 "图会话"（跨会话请创建独立实例）
```

- 定为 P2 的理由：`AgentStep` 的文档没有像 `HandoffTools` 那样明写“不继承历史”，宿主可在 `IsolateEnv` 中改写会话 ID 规避。
- 修复方向：随 r2-01 在隔离层统一处理，按节点执行键派生会话 ID。

### multiagent-r2-04 交接回环的升级信号被上一层成员转成普通失败

- 严重度：P2；证据：已复现
- 位置：`multiagent/handoff_tools.go:139-161`（`propagatedSentinels` 没有 `ErrHandoffEscalated`），`:211-212`
- 触发条件：同一工具集内 a → b → a（或 a → a）。
- 预期：`multiagent/handoff.go:22-32` 写明回环“must be handed to a human or higher authority”，`ErrHandoffEscalated` 表示“triggers escalation instead of ordinary failure”。
- 实际：顶层调用没有调用链，回环只可能发生在某个成员内部；该成员因此失败后，外层把错误转成 `failure`（码 `rate_limited`，工具仍算成功）。宿主在顶层永远得不到 `ErrHandoffEscalated`，模型看到的是一个像限流的普通失败，可以继续重试同一条路径。
- 复现：`TestR2NestedEscalationReachesCaller`

```text
out=&{Result:map[output:{"failure":{"attempt":1,"branch":"b","code":"rate_limited","message":"handoff escalated"},"output":null}] Success:true …} err=<nil>
Expected error with "handoff escalated" in chain but got nil.
```

- 不确定处：指南列出的“不转换”清单没有提到升级，所以若维护者的本意是交给模型处理，应改 godoc 而不是代码。两者现在矛盾。
- 修复方向：把 `ErrHandoffEscalated` 加入 `propagatedSentinels`，或改写 godoc 与错误码。

### multiagent-r2-05 IsolateEnv 失败时不执行 RevokeGrants

- 严重度：P3；证据：已复现
- 位置：`multiagent/isolation.go:67-78`
- 触发条件：`IsolateEnv` 先为本次调用创建了临时授权，随后返回错误。
- 预期：`RevokeGrants` 的 godoc 为“revokes temporary session grants or handles created for one invocation; it runs on exit or failure”。
- 实际：该路径只执行 `envCleanup` 就返回，`cleanup` 为 nil，调用方也无法补做；临时授权残留。`TestIsolateMemberCleansEnvWhenIsolateEnvFails` 没有覆盖 `RevokeGrants`。
- 复现：`TestR2RevokeGrantsOnIsolateEnvFailure`：`expected: 1  actual: 0  RevokeGrants runs on exit or failure`
- 修复方向：先构造统一的清理函数，`IsolateEnv` 失败时执行同一个清理。

### multiagent-r2-06 根预算截止错误被转成成员 failure

- 严重度：P3；证据：已复现
- 位置：`multiagent/handoff_tools.go:149-161`（只判断 `budget.IsBudgetStop`，它不含 `budget.ErrDeadlineReached`）
- 触发条件：根预算 `DeadlineUnixMilli` 已过，且调用 ctx 自身没有该期限，即宿主直接调用工具，没有经过 Dispatcher 或 `budget.Bind`。经 Builder 父 Agent 或 Dispatcher 调用时期限已放到 ctx，由 `ctx.Err()` 上抛，不受影响。
- 预期：godoc “Infrastructure/wait/budget errors are propagated as Go errors”；指南“预算耗尽 … 不转换”。
- 实际：`TestR2BudgetDeadlinePropagates` 得到 `failure{code: timeout, message: internal error}`，`err=<nil>`。
- 修复方向：`propagates` 增加 `budget.ErrDeadlineReached`。

## 存疑

- **S-1 `HandoffPacketFromLoopExhausted` 在 `Reason` 非空时丢掉 `LastFailure`**（`multiagent/handoff.go:131-137`）。godoc 说“the stop reason / last failure are recorded in OpenQuestions”，测试 `TestR2LoopExhaustedPacketKeepsLastFailure` 证明“库存服务 503”不出现在交接包任何字段。但斜杠也可读作“二选一”，现有测试 `TestHandoffPacketFromLoopExhausted` 又断言只有 `Reason`。缺：维护者对该句的解释。
- **S-2 持久/基础设施错误 `ErrOperationIntentChanged`、`ErrReplayOnly`、`tools.ErrDispatcherReentry` 不在上抛清单中**，会成为模型可见的 failure 并可能被记为已完成。缺：不违反 `Version` 约定的可达路径。最短验证：在持久父 Agent 中让 `Resumable` 成员于恢复时触发 `ErrOperationIntentChanged`，看外层操作是否落为 completed。

## 已排除

- **成功的工具调用也列入 `RejectedPaths`**：godoc 明写“Tool attempts are mapped to RejectedPaths”，现有测试断言无 `Code` 的条目，属既定映射。
- **`RevokeGrants` panic 时跳过环境清理**：能构造（`TestR2RevokeGrantsPanicSkipsEnvCleanup`），但前提是宿主回调自身 panic，没有契约承诺这种情况下仍清理。
- **`HandoffTools` 接受 `Close == nil` 而 `AgentStep` 拒绝**：Close 可选，没有资源泄漏的契约冲突。
- **并行分支结果次序不定、取消后协程泄漏**：结果按注册次序；`forwardStream` 与 `sessionRunnable` 都读到流关闭后才清理。
- **权限放大**：`ParentScope.Narrow` 逐层求交，`DelegatedScope` 只能收窄；调用方角色与访问链只取自 ctx，模型参数无法伪造。
- **污点丢失**：父到成员经继承基线，成员到父在成功、失败与持久回放时都会并回。
- **轮数上限可绕过**：`Loop`、`RouterSupervisor` 的上限由图的 `MaxSteps` 强制，交接深度受成员数限制。
- **`ErrEffectUnknown` 被转换**：有日志时 `durable.Do` 已把它转成 `ErrOperationAttention` 并上抛。
- **兄弟成员的委托链或共享状态竞态**：`visited` 每次克隆，`RoleScope`、`CanHandoffTo` 在构造时复制。

## 移交

- **T-1（workflow）**：串行持久节点同样丢失晚到的成功结果。`workflow/execute.go:123-129` 的 `consumeNode` 在 ctx 取消后丢弃已完成的结果，使 `workflow/durable.go:446-490` 的 `returned`/`late` 保留逻辑对所有经 `AddRunnable` 注册的节点（包括 `multiagent.Sequential` 的全部步骤）失效。`TestR2DurableLateCancelRerun/plain/sequential` 显示未包装的普通节点也执行了 2 次。触发条件是节点成功后调用方才取消。
- **T-2（core/budget）**：`budget.IsBudgetStop` 不含 `ErrDeadlineReached`，请确认是否有意（关联 r2-06）。

## 与第一轮对比

第一轮报告：`docs/reviews/bug-hunt/multiagent.md`。第一轮的复现测试已在当前代码重跑，观察值与其报告一致：

```bash
GOWORK=off go test -overlay=/private/tmp/claude-501/s/187260844782/scratchpad/multiagent/overlay.json -run '^TestBugHunt' -count=1 -v ./multiagent/
```

| 第一轮编号 | 第二轮编号 | 归类 | 核实依据 |
|---|---|---|---|
| multiagent-01（P1） | 无（盲审 S-2 只列为存疑） | 第一轮独有·成立，建议 P2 | 重跑 `TestBugHuntIntentChanged`：提示词改变后退款 2 次、运行成功；对照组 1 次。`propagatedSentinels` 确无 `ErrOperationIntentChanged`。建议降级的理由：`Member` 的 godoc 要求提示词或工具变化时必须提升 `Version`，复现中 `Version` 保持 `v1`，属宿主先违约；缺陷在于库检测到违约后把它吞掉。此项同时解答盲审 S-2 中该错误的可达性 |
| multiagent-02（P1） | 无 | 第一轮独有·成立，P1 | 重跑 `TestBugHuntSaveFailure`：一次存储失败后退款 2 次、`err=<nil>`。`core/durable/operation.go:527-530` 返回未分类的存储错误，`propagates` 无法识别；不需要宿主违约。盲审漏掉了这条 |
| multiagent-03（P2） | 无 | 第一轮独有·成立，P2 | 重跑 `TestBugHuntRevoke`：叠加时委托链为 `[]`，父级被再次询问。`isolated_step.go:33` 使外层不追加委托链，`tools/pipeline_grants.go:313-327` 按前缀匹配，父级与兄弟授权都会命中；违背 `isolation.go:81` 注释写明的意图 |
| multiagent-04（P3） | 无 | 第一轮独有·成立，P3 | 重跑 `TestBugHuntScopeTypo`：`allowedTools`、`tools` 得到零值范围且无错误。schema 的 `delegated_scope` 只有 `type: object`，`decodeHandoffPacket` 用宽松解码。成员权限仍受父级与 `RoleScope` 限制，P3 合适 |
| multiagent-05（P3） | 无 | 第一轮独有·成立，P3 | 重跑 `TestBugHuntCleanupPanic`：环境清理收到 `context deadline exceeded`。`isolation.go:82-91` 两步共用一个超时 ctx；godoc 承诺退出时拆除环境 |
| 无 | multiagent-r2-01（P1） | 第二轮新增 | 三份去重材料中没有。builder 第二轮报告把“子 Agent 的 SessionID 被 ctx 覆盖”列为已排除，依据是 builder README；那是 builder 层规则，不影响 `HandoffTools` 自己的隔离承诺 |
| 无 | multiagent-r2-02（盲审 P1，调为 P2） | 第二轮新增 | 与 `workflow-05` 同族但路径不同：`workflow-05` 是串行 `AddRunnable` 节点，普通并行分支不受影响；本条是隔离包装使并行分支也丢结果，且只需兄弟分支失败，不需调用方取消。`workflow-05` 因持久图是至少一次语义、`durable.Do` 可避免重复而定 P2，本条同理调整。`workflow-05` 若连 `core.StreamRunnable` 一起修可能一并解决，须用本条测试确认 |
| 无 | multiagent-r2-03（P2） | 第二轮新增 | 与 r2-01 同根因，可合并修复。既有审计 G-11 谈的是 `AgentStep` 的权限隔离，不是会话 |
| 无 | multiagent-r2-04（P2） | 第二轮新增 | 第一轮只核对了“重复成员会被拒绝”，没有核对升级错误能否到达宿主 |
| 已排除项“`IsolateEnv` 失败时不调用 `RevokeGrants`：没有可吊销的授权” | multiagent-r2-05（P3） | 第二轮新增，与第一轮判断相反 | 成员虽未执行，`IsolateEnv` 本身可以先创建授权或句柄再失败；godoc 的范围是“temporary session grants or handles created for one invocation; it runs on exit or failure”。只影响这种宿主实现，故为 P3 |
| 无 | multiagent-r2-06（盲审 P3） | 转存疑，不计数 | `GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md` §10.8 把“`ErrDeadlineReached` 不算预算停止”列为已声明行为。“预算错误上抛”是否包含截止时间由维护者决定；经 Dispatcher 的正常路径不受影响 |
| 存疑 S1 | multiagent-r2-07（P2） | 第一轮存疑转成立，计为第二轮新增 | 见下 |

### 第一轮存疑 S1 的结论：成立，编号 multiagent-r2-07

- 标题：成员工具的等待没有放在 `Resumable` 操作里时，配置错误被当作成员失败，人工等待静默丢失
- 严重度：P2；证据：已复现（阶段二补做）
- 位置：`multiagent/handoff_tools.go:139-161`（缺 `durable.ErrWaitNotResumable`）；来源 `core/durable/operation.go:486-488`
- 触发条件：持久运行中，成员的某个工具调用 `durable.Await` 却没有声明 `Resumable`。
- 预期：指南写明等待与审批请求不转换，godoc 写明 wait 错误以 Go error 上抛。同一错误在 Agent 直接运行时会到达宿主（`builder/nested_resume_test.go:267`）。
- 实际：该错误穿过成员的工具循环到达 `HandoffTools`，被转成 `failure`。监督模型继续回答，运行以成功结束，宿主既没有收到等待，也不知道配置有误。
- 复现：`TestR2Stage2WaitNotResumable`

```bash
GOWORK=off go test -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/multiagent/overlay.json -run '^TestR2Stage2' -count=1 -v ./multiagent/
```

```text
顶层 err=<nil> 监督请求=2 成员请求=1
监督模型收到的末条消息: {"failure":{"attempt":1,"branch":"refunder","code":"invalid_config","message":"internal error"},"output":null}
Expected error with "等待只能由声明 Resumable 的持久操作承载" in chain but got nil.
```

- 修复方向：与 `multiagent-01` 一起补进 `propagatedSentinels`。

### 盲审存疑项的后续

- S-1（`LastFailure` 丢失）：第一轮依据现有测试的断言将其排除。该断言是现行行为的直接证据，倾向不是缺陷，仍不计数。
- S-2：`ErrOperationIntentChanged` 已由 `multiagent-01` 证实；`ErrReplayOnly` 与 `ErrDispatcherReentry` 没有找到可达路径，仍为存疑。

### 移交项去重

- T-1 与 `workflow-05`（第二轮 `workflow-r2-03`）相同，不是新增。
- T-2 见 r2-06，属已声明行为，撤回移交。

### 复现稳定性

第二轮全部复现测试（含 `TestR2Stage2`）普通模式连跑 3 次，抽看的首次结果与上文一致；`-race` 跑 1 次，未报告数据竞态。`TestR2SessionScopeGraph/parallel` 原先用无时限屏障，会话冲突先发生时测试自身会挂起，已改为最多等 1 秒，与产品代码无关。

## 主会话复核

- 重跑两轮的复现测试，结果与报告一致。对照用例（`plain/parallel`、`TestR2DurableSiblingFailureRerun/plain`、`TestR2SessionControlIsolateEnv`）通过。`TestR2BudgetDeadlinePropagates`、`TestR2LoopExhaustedPacketKeepsLastFailure` 失败对应存疑项，不计数；`TestR2DurableLateCancelRerun/plain/sequential` 对应 `workflow-05`，不重复计数。
- 第一轮的 `TestBugHunt*` 只打印观察值，显示 PASS 不代表没有问题；退款 2 次、父级被询问 2 次等观察值仍在。
- 已对读源码：`propagatedSentinels` 与 `propagates`（01、02、r2-04、r2-07）；`isolateMember` 不处理会话 ID，且 `IsolateEnv` 失败时不执行 `RevokeGrants`、两步清理共用一个时限（r2-01、r2-03、r2-05、05）；`IsolatedStep` 的 `appendChain` 与再包一层 `StreamRunnable`（03、r2-02）；`core/durable/operation.go:527-530`（02）。触发链中的 `builder` 源码只经测试与报告核对，未逐行对读。
- 定级裁定：
  - `multiagent-01` 取 P2：`Member` 的 godoc 要求提示词变化时提升 `Version`，复现以宿主没有提升为前提。
  - `r2-02` 取 P2：与 `workflow-05` 同族，持久图是至少一次语义。
  - `multiagent-02` 维持 P1：一次存储失败即可重复退款，不需要宿主违约。
- 统一口径：合计 11 条，两轮一致 0，第一轮独有成立 5，否定 0，新增 6（`r2-01` 至 `r2-05`、`r2-07`）。P1×2（`multiagent-02`、`r2-01`）、P2×6、P3×3。
