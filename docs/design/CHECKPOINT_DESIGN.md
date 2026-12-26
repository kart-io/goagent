# 检查点（Checkpoint）设计

本文说明 `core/durable` 与 `workflow.DurableGraph` 的检查点模型、并行分支检查点、版本迁移，以及已由测试固定的行为边界。契约面向宿主的部分见 [EXECUTION_CONTRACT](../guides/EXECUTION_CONTRACT.md)，设计取舍总览见 [DESIGN_OVERVIEW](DESIGN_OVERVIEW.md)。

## 1. 目标与约束

Go 无法序列化闭包、goroutine 栈与 channel，因此框架不恢复「执行到一半的现场」，而是让**重新执行等价于继续执行**：只持久化有名字的步骤的结果与输入摘要，恢复时以相同执行键重放已完成的部分，只真正执行未完成的部分。

| 约束 | 设计结果 |
|---|---|
| 不能序列化执行现场 | 检查点是 JSON 快照 + 操作日志，只在步骤/节点边界续跑 |
| 崩溃可能发生在副作用前后任一点 | 先写意图再执行，执行后写结果；至少一次语义，键确定且重试不变 |
| 代码会变而旧检查点还在 | 版本 + 计划摘要严格校验，不匹配即报错；升级走显式迁移 |
| 存储由宿主决定 | `durable.Store` 只定契约（锁、原子保存、批量原子保存），框架不建默认存储 |

## 2. 分层

```
workflow.DurableGraph[T]   节点级检查点（图位置 + 类型化状态）     workflow/durable.go
durable.Runner             线性步骤检查点                          core/durable/runner.go
durable.Do / Run.Call      步骤内子操作日志（OperationRecord）     core/durable/operation.go
durable.Store              Lock / Load / Save / SaveAll            core/durable/runner.go
```

`harness/env.Checkpointed` 与 `core/session` 中的 `checkpoint` 局部变量同名但无关：前者是文件改动的回滚点，后者是 rewind 视图的区间缓存。

## 3. 快照信封

`durable.Snapshot` 是唯一的持久化信封：`Version`、`Plan`、`RunID`、`Next`（续跑位置）、`Data`（JSON 业务状态）、`Waiting`/`Approved`/`Key`（审批与幂等键）、`StepAttempts`（毒药步骤上限）、`TraceParent/TraceState`（恢复后用 span link 接回原链路）。`DurableGraph` 把 `graphState[T]`（`Node`/`Routing`/`State`/`Parallel`/`Interrupts`/`Taint`/`NodeAttempts`/`KeyPlan`）序列化进 `Data`，与 `Runner` 共用同一信封与 Store。

`Plan` 是图（或步骤列表）结构的摘要：

- `Runner`：版本 + 各步骤名与审批标志。
- `DurableGraph`：格式版本、`Version`、`workflow.Config`、节点、边、分支、审批、并行分支名、**并行节点的非零值 `Completion`**、`StateVersion`、`Components`。

## 4. 执行时序

```
Save(意图: Next、Key、尝试计数)     ← 执行前落盘
   step.Run(ctx 带 ExecutionKey 与 Journal)
Save(结果: Data、Next++、Key 清空)   ← 执行后落盘，使用 WithoutCancel + 有界超时
```

- 崩在两次保存之间：重启用同一个 `Key` 重跑该步，外部效果必须按 `Key`（`workflow.DurableKey(ctx)`）或业务请求 ID 去重。
- 步骤已返回后调用方取消，结果也必须记下，否则恢复时重复执行已生效的副作用。
- `Store.Lock` 返回的 ctx 在租约丢失时以 `ErrLeaseLost` 取消，整个运行都在锁内；`JoinLeaseLost` 区分租约丢失与调用方取消。

## 5. 并行分支检查点

`parallelCheckpoint` 嵌在父节点的 `graphState.Parallel` 里，每个分支落定都是对**父快照**的一次保存，与父运行共用锁与原子写入。

```
Inputs        分支名 → 冻结的输入 JSON（派发前全部克隆、序列化并保存）
Outputs       分支名 → 成功输出
Failures      分支名 → FailureArtifact
BranchTaints  分支名 → 污点标签
Attempt       第几轮尝试
Failed        本轮是否未达成完成条件
```

要点：

1. **先冻结输入再派发**：恢复时用 `Inputs` 解码，不再从父状态重新 Clone。
2. **只有协调者写盘**：`finished` 回调由 `coordinate` 串行调用，克隆检查点后修改再赋回，无需额外锁。
3. **分支执行键**：`graphDigest(节点键, "branch", 分支名)`，分支内的 `durable.Do` 用它派生子键。
4. **四种落定**：成功写 `Outputs`；失败写 `Failures`；等待不落盘（由分支内操作日志重建，汇总后以 `errors.Join` 返回）；被兄弟取消只发事件、不落盘，可重跑。
5. **已生效的结果不丢**：保存用 `WithoutCancel`；分支已返回但随后因调用方取消（或 `CompleteAll` 下兄弟失败）被流式层丢弃的结果，用 `returned` 找回并记为成功。`CompleteAny`/`CompleteQuorum` 已够数引起的取消仍按中止处理。
6. **两级尝试**：一轮未达标只置 `Failed=true`，下次调用才 `Attempt++`；新一轮保留 `Outputs`，只重跑失败与被取消的分支。
7. **污点按分支隔离**再合并进 `Merge` 的上下文。
8. `Merge` 可能重复执行，必须是纯函数。

### 已知代价：写放大

每个分支落定都整体重写父快照，其中含此前所有分支的完整输出，总写入量随分支数二次增长（8 个分支、单分支输出 4 KiB 时总量超过 `8×9/2` 个输出）。分支少、输出小时可忽略；大扇出或大输出需要先压测再决定是否改为增量写入。`TestDurableParallelSaveBytesGrowQuadratically` 固定了这一现状。

## 6. 版本迁移（MigrationPolicy）

计划摘要变化会让旧检查点被拒绝；`MigrationPolicy` 声明哪些旧快照可以升级。

| | `MigrationCompatible` | `MigrationBreaking` |
|---|---|---|
| 典型改动 | 提示词措辞、阈值、组件补丁、**并行 `Completion`** | 节点改名、状态结构变化 |
| 可迁移位置 | 节点边界与节点中途（审批/中断等待） | 仅节点边界 |
| `NodeMap` | 禁止 | 允许 |
| 原因 | 保留 `cp.Key`，待批键与子操作日志仍有效 | 键由 `(id, plan, node, next)` 派生，改名必然失效 |

流程（`buildMigratedCheckpoint`，纯计算）：匹配规则（`FromPlan` 精确匹配优先于通配）→ 元数据校验（RunID、位置、旧键重算比对、breaking 的位置限制、`NodeMap` 目标存在）→ 状态变换（`TransformState`，带 panic 恢复；并行节点的每个分支 `Inputs`/`Outputs` 同样变换）→ 组装新状态并回填 `Version`/`Plan` → `decodeCheckpoint` 自检。唯一写盘点是 `Run/Resume` 路径上的 `store.Save`；`Snapshot` 与诊断路径只计算、不写盘。

- 节点中途迁移时 `KeyPlan` 记下旧计划，使该节点的执行键仍按旧计划派生，直到节点边界才收敛到新计划。
- `Snapshot` 每次都会重新迁移，因此 **`TransformState` 必须是纯函数**。
- 迁移规则不会自动过期。`Store` 没有枚举接口，何时能删规则取决于宿主是否还有旧版本在途运行。

### 修改并行 `Completion`

非零值 `Completion` 进计划摘要；默认策略（`CompleteAll` + `BranchFailFast`）不进，其摘要与引入该字段前逐字节一致。修改 `Completion` 会拒绝旧检查点；宿主接受「按新策略判定已保存结果」时，声明 `MigrationCompatible` 规则并用 `FromPlan` 固定旧摘要。

此前（≤ v0.82.1）`Completion` 不进摘要，恢复时静默按新策略判定。该行为与「意图改变时以错误结束」的约定冲突：例如 `CompleteAll` 改为 `CompleteAny` 后，调用方取消时从未启动的分支会被直接跳过，且没有任何报错。

## 7. 边界与已知限制（均有测试固定）

| 边界 | 说明 | 测试 |
|---|---|---|
| `Runner` 计划不覆盖步骤函数体 | 改函数体而不升 `Version`，旧检查点照常恢复并沿用旧输出；改步骤名或审批标志才被拒绝。必须靠发布流程在改步骤逻辑时升版本 | `TestRunnerPlanDoesNotCoverStepBodies` |
| 并行写放大 | 见 §5 | `TestDurableParallelSaveBytesGrowQuadratically` |
| `TransformState` 可重复调用 | `Snapshot` 路径每次重新迁移且不写盘 | `TestDurableGraphMigrationSnapshotRepeatsTransformUntilRunPersists` |
| 迁移失败不改存储 | `TransformState` 返回错误或 panic，检查点保持旧版本 | `TestDurableGraphMigrationTransformPanicKeepsCheckpoint` |
| breaking 迁移拒绝节点内挂起的并行检查点 | 并行分支改名需等该节点到边界再迁 | `TestDurableGraphMigrationBreakingRefusesParallelCheckpoint` |
| compatible 迁移变换并行 `Inputs`/`Outputs` | 已成功分支不重跑，失败分支以升级后的输入重跑 | `TestDurableGraphMigrationCompatibleTransformsParallelCheckpoint` |
| 改 `Completion` 需迁移规则 | 默认策略摘要不变，非零策略摘要各不相同 | `TestDurableParallelCompletionChangeOnResume`、`TestDurableParallelRelaxedCompletionNeedsMigrationRule`、`TestDurablePlanCoversNonZeroCompletionOnly` |

## 8. 取舍摘要

| 取舍 | 收益 | 代价 |
|---|---|---|
| 只在边界续跑，不恢复栈帧 | 正确性可论证，状态机可穷举测试 | 节点内长计算崩溃需整节点重跑，靠内部 `Do` 日志缓解 |
| 至少一次 | 不丢副作用记录 | 去重责任在宿主 |
| 严格的版本与计划校验 | 不会把旧状态喂给新逻辑 | 改代码要升版本、写迁移规则 |
| 整个运行持锁 | 排他简单 | 长任务占锁，`FileStore` 仅限单机，多实例换 `pgstore` |
