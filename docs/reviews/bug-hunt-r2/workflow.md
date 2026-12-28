# workflow Bug 审核（第二轮）

- 基线：`093f5ff1`（当前检出相对基线没有 `.go` 改动）
- 环境：go1.27.5 darwin/arm64
- 复现测试：`/private/tmp/claude-501/s/907756126884/scratchpad/r2/workflow/r2_repro_test.go`，用同目录 `overlay.json` 注入。命令：`go test -count=1 -overlay=<草稿目录>/overlay.json -run '^TestR2' ./workflow/`
- 盲审披露：
  - 盲审开始时一条命令带了 `git log --oneline | head -3`，看到 3 条提交标题（启动第二轮、合并报告、修正 README 路径），不含任何发现。
  - 会话中途系统自动注入了 claude-mem 的历史标题列表，其中一条是「P0 and P2 Bug Hunt Details for Workflow, Durable Operations, and Internal Scopes」。只有标题，没有问题内容；当时全部候选问题已经列出。未打开这些记忆。

## 结论

**盲审**：P0 0 条，P1 1 条，P2 4 条，P3 3 条，共 8 条，全部已复现；存疑 0 条。

**对比后**（两轮合并去重）：P0 2 条，P1 1 条，P2 2 条，P3 3 条，共 8 条。第一轮 7 条全部成立，且本轮都独立发现；本轮新增 1 条（`workflow-r2-07`）。对比后有 3 处严重度上调，见文末对比表；下面的盲审内容保持原样。

盲审最重要的 3 条：

1. `workflow-r2-01`（P1）：子图读过不可信内容后在后续步骤失败，父级吞掉错误继续执行时污点已经丢失，中危写工具不经审批直接执行。
2. `workflow-r2-02`（P2）：按文档用无键 `Run` 回应中断会消耗 `MaxNodeAttempts`，上限为 1 时回应后永久停住。
3. `workflow-r2-03`（P2）：`AddRunnable` 注册的节点完成后遇到取消，结果被丢弃，恢复时重复执行；`AddNode` 同场景会保留结果。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `workflow/adapter.go` | 101 | 是 | 无发现 |
| `workflow/branch.go` | 267 | 是 | 无发现 |
| `workflow/describe.go` | 58 | 是 | 无发现 |
| `workflow/diagnostics.go` | 112 | 是 | 无发现 |
| `workflow/durable.go` | 711 | 是 | r2-01、02、03、06、07、08 |
| `workflow/durable_parallel.go` | 285 | 是 | r2-04、05 |
| `workflow/durable_runnable.go` | 207 | 是 | r2-05（子图暂停） |
| `workflow/errors.go` | 14 | 是 | 无发现 |
| `workflow/execute.go` | 151 | 是 | r2-01、03 |
| `workflow/graph.go` | 261 | 是 | 无发现 |
| `workflow/interrupt.go` | 121 | 是 | r2-02 |
| `workflow/migration.go` | 282 | 是 | r2-07 |
| `workflow/parallel.go` | 165 | 是 | 无独立发现 |
| `workflow/recovery_manifest.go` | 68 | 是 | 无发现 |
| `workflow/resume.go` | 106 | 是 | 无发现 |

测试文件按需读，用来排除有意行为，未全部通读。

## 发现

### workflow-r2-01 子图失败时，之前步骤累积的污点没有上报父级

- 严重度：P1　证据级别：已复现
- 位置：`workflow/execute.go:73-75`（只上报失败节点自己的 `rec.Labels()`）、`:84-90`（路由出错或选中未声明目标）、`:98`（MaxSteps）；持久图 `workflow/durable.go:518`、`:379-382`、`:391-393`。只有成功出口 `execute.go:93`、`durable.go:538` 上报累积污点。
- 触发条件：子图节点 1 读取不可信内容并成功，节点 2 失败（或路由失败、超过 MaxSteps）；父节点处理该错误并继续，或子图处在 `CompleteAny` 的失败分支中。
- 预期：`workflow/README_CN.md:47` 写明污点「在图步骤之间单调传递」，且汇合时并入失败分支的污点；`docs/design/GRAPH_TAINT_G03.md:123` 的目的就是「普通子图在父 Agent 内运行后报错且父级继续处理」。
- 实际：父级 recorder 收不到标签，后续写工具不触发污点审批，直接执行。
- 证伪尝试：
  - 设计文档 `:123`、`:135` 字面上只要求上报 `rec.Labels()`，实现与这句话一致。但每个节点使用独立 recorder，这句话漏掉了更早节点的标签，与同一文档的目标冲突，因此按 bug 计，文档也要改。
  - 错误文本或部分输出可以把不可信内容带到父级，所以「失败就没有数据流出」不成立。
  - 对照组（同一节点先读后失败）能正确触发审批，说明 Dispatcher 链路没有别的拦截。
- 复现：`TestR2FailedSubgraphDropsTaint`（真实 `tools.Dispatcher`）、`TestR2FailedBranchSubgraphTaint`、`TestR2DurableFailedGraphTaint`

```text
--- FAIL: TestR2FailedSubgraphDropsTaint/前一节点读后一节点失败
    expected: int(1)   actual: int32(0)   写工具应因子图污点要求审批；writes=1
--- FAIL: TestR2FailedSubgraphDropsTaint/前一节点读后路由失败   （同上，writes=1）
--- FAIL: TestR2FailedSubgraphDropsTaint/MaxSteps              （同上，writes=1）
--- FAIL: TestR2FailedBranchSubgraphTaint   expected: []string{"web"}  actual: []string(nil)
--- FAIL: TestR2DurableFailedGraphTaint     expected: []string{"web"}  actual: []string(nil)
（对照「同一节点读后失败」通过）
```

- 修复方向：所有错误出口统一上报 `MergeTaint(taint, rec.Labels())`，可用 defer；同步改设计文档 `:123`、`:135`。

### workflow-r2-02 无键 `Run` 回应中断会消耗 MaxNodeAttempts

- 严重度：P2　证据级别：已复现
- 位置：`workflow/interrupt.go:57-66`（无键且可推进时返回的 `answered` 为空串）→ `workflow/durable.go:334-338` → `:417-425`（`answered == ""` 就检查并累加次数）
- 触发条件：配置 `MaxNodeAttempts`，节点用 `durable.Await` 等待，宿主用 `durable.WithResume(ctx, point.Key, input)` 加无键 `Run` 回应。`docs/guides/HUMAN_IN_THE_LOOP_CN.md:89` 把它列为正式用法。
- 预期：`workflow/durable.go:36-41` 写明「Resuming an active interrupt does not consume an attempt」。
- 实际：上限为 1 时直接返回 `ErrOperationAttention`，正确回应也无法推进，且同样方式重试仍失败；上限更大时，每次回应（包括被 validate 拒绝的）都少一次。改用带键的 `Resume` 可以绕过。
- 证伪尝试：带键 `Resume` 对照通过，现有 D-06 测试只覆盖带键路径，没有把无键路径记为例外。
- 复现：`TestR2KeylessInterruptResumeAttempts`

```text
--- FAIL: TestR2KeylessInterruptResumeAttempts/WithResume加无键Run
    node "ask" exceeded max attempts (1): durable operation needs host attention
（对照「带键Resume」通过）
```

- 修复方向：让 `prepareInterruptResume` 另外返回「本次是否在回应活动中断」，次数判断用它，不用 `answered` 是否为空。需要区分 ctx 带新输入和「已回应后崩溃重跑」，后者应继续计数。

### workflow-r2-03 `AddRunnable` 节点完成后遇到取消，结果被丢弃并重复执行

- 严重度：P2　证据级别：已复现
- 位置：`workflow/execute.go:120-134`（`consumeNode` 收到终态后，ctx 已取消仍返回 `ctx.Err()`）→ `workflow/durable.go:475-478`（返回错误，`returned` 未赋值）→ `:492-495`（没有结果可挽回）
- 触发条件：节点用 `AddRunnable` 注册，函数成功返回后、检查点保存前，调用方取消或超时。
- 预期：`workflow/durable.go:527` 的注释写明「节点已返回，副作用已经生效：调用方此时取消也要记下结果，否则恢复时会重跑节点」。
- 实际：该保护只对 `AddNode` 生效；`AddRunnable` 节点的结果没有保存，恢复时再次执行。
- 证伪尝试：godoc 的「at least once」限定在进程于副作用之后、Save 之前死亡；本例进程正常，而且 `AddNode` 同场景已专门处理。外部写入按 `DurableKey` 幂等时影响减轻，所以定 P2。
- 复现：`TestR2RunnableNodeCompletedThenCanceled`，节点内执行副作用后取消 ctx 并返回成功

```text
--- FAIL: TestR2RunnableNodeCompletedThenCanceled/AddRunnable
    Should be zero, but was 50    Messages: 50 次中重复执行的次数
（对照 AddNode 50 次全部只执行一次）
```

- 修复方向：`consumeNode` 已收到无错误终态时，取消发生后先排空流；没有迟到错误或重复终态就返回结果，由上层决定如何处理取消。

### workflow-r2-04 Quorum 因失败而不可达时，已成功返回的分支被丢弃并重跑

- 严重度：P2　证据级别：已复现
- 位置：`workflow/durable_parallel.go:186-190`，只有调用方取消或 `CompleteAll` 才保留 `returned`
- 触发条件：`CompleteQuorum` + `BranchFailFast`，失败数使法定数不可达而取消其余分支；某分支收到取消后仍完成副作用并成功返回。
- 预期：同文件 `finished` 前的注释写明「兄弟分支失败或调用方取消后也要记下结果，否则恢复时会重跑」。`:188-189` 的例外理由只涉及「已够数引起的取消」。
- 实际：不可达引起的取消也按「已够数」处理，成功结果不落盘，下次 `Run` 重跑该分支。
- 证伪尝试：`workflow/README_CN.md:130` 写「失败与被取消的分支重跑」，字面上可以覆盖本例。但 `CompleteAll` 的相同情形（兄弟失败引起取消）已专门保留结果，现有测试 `durable_parallel_cancel_test.go` 只断言「够数」例外，没有覆盖不可达。因契约有歧义，定 P2。
- 复现：`TestR2QuorumUnreachableRerunsReturnedBranch`

```text
第一次后 outputs=map[] effects=1
Not equal: expected: int(1)  actual: int32(2)   已返回成功的分支不应重跑
```

- 修复方向：把条件从「Mode 是否为 CompleteAll」改为「取消时是否已够数」。

### workflow-r2-05 暂停快照缺少并行等待分支和子图已读到的污点

- 严重度：P2　证据级别：已复现
- 位置：`workflow/durable_parallel.go:223-226`（`branchWaiting` 在记录 `out.taint` 之前返回）、`workflow/parallel.go:125-129`（内存路径相同）；子图暂停出口 `workflow/durable.go:404-414`、`:496-516` 不向父 recorder 上报 `state.Taint`，`workflow/durable_runnable.go` 也不补报
- 触发条件：分支读取不可信内容后 `durable.Await`；或持久子图已完成的节点带污点，随后子图等待。
- 预期：`workflow/durable.go:112-114` 写明 `GraphSnapshot.Taint` 是截至检查点累积的来源标签。普通节点在暂停时会并入（`:502`）。
- 实际：`Snapshot.Taint` 为空，宿主审批界面看不到不可信来源。
- 影响边界：没有证明会绕过写工具审批。恢复时分支从头重跑、子图完成时会上报完整污点，所以只计快照结果错误。
- 复现：`TestR2WaitingBranchTaint`、`TestR2PausedChildGraphTaint`

```text
--- FAIL: TestR2WaitingBranchTaint/并行分支   expected: []string{"web"}  actual: []string(nil)
--- FAIL: TestR2PausedChildGraphTaint         expected: []string{"web"}  actual: []string(nil)
（对照「普通节点」通过）
```

- 修复方向：等待分支的污点并入 `collected`；持久图在两个等待出口向 ctx 上报累积污点。

### workflow-r2-06 持久图的路由函数看不到继承污点

- 严重度：P3　证据级别：已复现
- 位置：`workflow/durable.go:379` 传入原始 ctx → `:691-702` 直接交给 `branch.choose`；内存路径 `workflow/execute.go:84` 用了 `WithInheritedTaint(ctx, taint)`
- 预期：`docs/design/GRAPH_TAINT_G03.md:17` 把污点列为 `Graph` 与 `DurableGraph`「全部节点、路由」的契约。
- 实际：同一张图，`Compile` 下路由能看到 `web`，`CompileDurable` 下为空。
- 降级理由：文档要求 Router 无副作用，正常不会在其中调用写工具，所以定 P3。
- 复现：`TestR2DurableRouterTaint`

```text
--- FAIL: TestR2DurableRouterTaint/CompileDurable   expected: []string{"web"}  actual: []string(nil)
（对照 Compile 通过）
```

- 修复方向：`route` 调用前注入 `MergeTaint(state.Taint, entryTaint(ctx))`。

### workflow-r2-07 `Snapshot` 预览迁移时，宿主 JSON 解码 panic 会穿透到调用方

- 严重度：P3　证据级别：已复现
- 位置：`workflow/durable.go:578-583`（`Snapshot`，无 recover）→ `:605` → `workflow/migration.go:194`（未受保护的 `json.Unmarshal` 到 T）。同函数内其他编解码也没有保护
- 触发条件：检查点命中没有 `TransformState` 的迁移规则，且 T 的 `UnmarshalJSON` 遇到旧数据 panic。
- 预期：版本相同时 `decodeCheckpoint` 会把 panic 转为错误；`Run` 和 `invokeTransformState` 同样会恢复。
- 实际：只读状态查询 panic，宿主未恢复时进程退出。运行锁由 defer 释放，不会泄漏。
- 复现：`TestR2SnapshotMigrationDecodePanic`

```text
Error: func (assert.PanicTestFunc) should not panic   Panic value: 解码崩溃
  workflow.(*DurableGraph[...]).buildMigratedCheckpoint  workflow/migration.go:194
  workflow.(*DurableGraph[...]).snapshot                 workflow/durable.go:605
（对照同版本 Snapshot 返回错误，不 panic）
```

- 修复方向：在 `buildMigratedCheckpoint` 加 recover，转为 KindInvalidInput 错误。

### workflow-r2-08 nil `*DurableGraph` 调用 `Run` 直接 panic，空值检查失效

- 严重度：P3　证据级别：已复现
- 位置：`workflow/durable.go:219-220` 先取 `d.store`，`:255` 的 `d == nil` 检查永远轮不到
- 实际与预期：`Snapshot`（`:579`）对 nil 返回 KindInvalidConfig，`Run` 则空指针 panic，与 `:255` 的检查意图不符。
- 触发条件：忽略 `CompileDurable` 的错误后继续调用，属于宿主误用，所以定 P3。
- 复现：`TestR2NilDurableGraphRun`

```text
Panic value: runtime error: invalid memory address or nil pointer dereference
  workflow.(*DurableGraph[...]).Run  workflow/durable.go:220
```

- 修复方向：在 `Run` 取字段前检查 nil。

## 存疑

无。

## 已排除

| 疑点 | 排除依据 |
|---|---|
| 租约丢失后仍用 `WithoutCancel` 保存节点结果 | Store 契约要求拒绝失去租约的写入，错误由 `JoinLeaseLost` 标明 |
| 非中断类等待被当作节点失败 | 指南写明只有中断与子图等待能暂停图 |
| 无键 `Run` 恢复没有拒绝信号 | `HUMAN_IN_THE_LOOP_CN.md:91` 写明 |
| 被取消分支的污点不并入 | `GRAPH_TAINT_G03.md:142` 已确认的策略 |
| 失败分支的污点在重试时删除 | `GRAPH_TAINT_G03.md:138` 写明，重跑时重新采集 |
| 修改 MaxSteps、MaxConcurrency 后旧检查点无法恢复 | 文档写明计划摘要包含图配置，需用迁移规则 |
| 内存并行图取消时丢弃分支结果 | 内存路径没有恢复语义，不存在重放 |
| 同一执行键内第二次调用子图返回第一次结果 | `AsChildRunnable` 的 godoc 写明运行 ID 就是当前执行键 |
| 未回应的中断再次 `Run` 时不重发 `interrupt_required` | 返回值和快照仍完整表示等待，没有找到要求重发的契约 |
| 迁移遗漏检查点字段 | 逐字段核对 Parallel、Node、Routing、State、Interrupts、KeyPlan、Taint、NodeAttempts，均有处理 |

## 移交

无。

## 与第一轮对比

核实方法：回到源码逐条核对，并把第一轮附录的测试原样放入草稿目录重跑（`r1_repro_test.go` + `overlay_r1.json`），失败项与通过的对照项都和第一轮记录一致。

| 第一轮编号 | 第二轮编号 | 归类 | 核实依据 |
|---|---|---|---|
| workflow-01（P1） | r2-04（P2） | 两轮一致 | 应取 **P1**。盲审定 P2 是因为 README 写「被取消的分支重跑」，契约有歧义；`docs/design/CHECKPOINT_DESIGN.md:67` 只把「已够数引起的取消」列为例外，不可达不在其内。属可达场景下的重复副作用 |
| workflow-02（P0） | r2-05 的并行等待分支部分（P2） | 两轮一致 | 应取 **P0**。盲审写「没有证明会绕过写工具审批」，漏了分支内用 `durable.Do` 包住不可信读取的情形：恢复时 `Do` 直接回放，不再产生污点。重跑结果为暂停污点和完成污点都为空、写执行=1、审批=0；串行对照写执行=0、审批=1 |
| workflow-03（P0） | r2-01（P1）；其中「暂停」路径对应 r2-05 的子图部分（P2） | 两轮一致 | 应取 **P0**。两轮都用真实 Dispatcher 证明写工具未经审批执行，规程规定安全绕过即 P0。单看暂停路径，只证明父快照缺污点，完成时会补齐 |
| workflow-04（P2） | r2-02（P2） | 两轮一致 | 严重度相同。第一轮多覆盖了父图 `Resume` 子图叶子键的路径，重跑确认：该路径带键也会失败，盲审所写「改用带键的 `Resume` 可以绕过」只适用于单图 |
| workflow-05（P2） | r2-03（P2） | 两轮一致 | 严重度相同。`CHECKPOINT_DESIGN.md:45` 直接写明了预期。同意第一轮的提醒：只改 `consumeNode` 不够，`core/stream_runnable.go` 的 `run` 在 ctx 取消后也会丢弃结果 |
| workflow-06（P3） | r2-06（P3） | 两轮一致 | 严重度相同。第一轮用真实 Dispatcher 证明持久图路由内写工具执行=1、审批=0；Router 按契约必须无副作用，维持 P3 |
| workflow-07（P3） | r2-08（P3） | 两轮一致 | 严重度相同，`workflow/durable.go:220` 先于 `:255` 取字段 |
| 无 | r2-07（P3） | **第二轮新增** | 已在 `BUG_HUNT_REPORT.md`、审计合并文档（含 §10）和 `doc/项目纪要-costa.md` 按迁移、解码、`Snapshot`、panic 等关键词查重，没有相同记录，也没有记为有意推迟 |

- 第一轮独有·成立：无
- 第一轮独有·不成立：无
- 第一轮独有·未定：无
- 第一轮存疑项：第一轮没有存疑项
- 第一轮移交项（`durable.Do` 回放不还原污点，记为 core-durable-04）：重跑 `TestBugHuntDoReplayTaint` 仍失败，现象成立。本轮盲审未发现；归属 `core/durable`，由该目录会话下结论。它与 workflow-02 有关联，但串行节点靠 `paused.Taint` 已能防住，所以 workflow-02 仍是本目录的独立缺陷
