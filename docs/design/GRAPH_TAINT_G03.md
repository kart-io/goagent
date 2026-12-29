# 运行级污点跨图步骤与检查点传递（G-03）

状态：已确认并实现。

## 问题

当前污点只保存在单个 `builder.ConfigurableAgent` 实例的 `state.UnifiedState` 中。`multiagent` 的 `Sequential`、`Loop`、`RouterSupervisor`、`ParallelStep`、`IsolatedStep` 均构建在 `workflow.Graph`（非持久 `Compile` 与持久 `CompileDurable`）之上，每个图节点通过 `AgentFactory` 为该步新建独立的 Agent 实例，导致污点在图编排中存在五处断链：

1. **相邻步骤间丢污点**：步骤 A 的 Agent 读过不可信内容后，步骤 B 的新 Agent 状态为空，调用非只读工具不经审批直接执行（审计报告 G-03 已复现：`asks=0`）。
2. **并行汇聚丢污点**：并行节点中某个分支读过不可信内容，汇聚进入下游写节点后污点为空。
3. **持久图恢复丢污点**：步骤 A 提交检查点后，运行在步骤 B 的 `ApprovalNodes` 暂停或崩溃；换进程恢复时从检查点直接进入步骤 B，步骤 A 不重跑，污点无从恢复。
4. **嵌套子图（`AsChildRunnable`）与父 Agent 间断链**：父 Agent 已有污点进入子图时，子图节点内的新 Agent 看不到父级污点；子图内新产生的污点若只在子图局部状态里，完成或重放后也无法稳定回传父级。
5. **非 Agent 图节点直接调用 `Dispatcher` / `InvokeUngoverned`**：节点上下文未绑定 `UnifiedState`，上游或同节点先前的不可信工具调用无法拦住后续写工具。

## 目标

- 污点成为**运行级（run-level）契约**：在 `workflow.Graph` 与 `workflow.DurableGraph` 的全部节点、路由、循环与并行汇聚路径中单调递增传递，无需业务类型 `T` 携带污点字段。
- 持久图的检查点与并行分支检查点持久化污点集合，崩溃恢复、审批暂停、中断续跑、检查点迁移后污点不丢。
- 并行兄弟分支在运行期间彼此隔离（基于相同的入站污点基线执行），消除执行时序导致的竞态与非确定性审批，并在汇聚后统一生效于下游节点。
- 父 Agent ⇄ 嵌套图（含 `AsChildRunnable`）双向打通，且与阶段一已实现的 G-15（`execscope.TaintRecorder` + `journaledOutput.Taints`）和 G-22（`session.Taint`）自然衔接。
- 不破坏 `workflow`、`multiagent`、`builder`、`tools` 任何现有公开方法签名；旧版检查点无新字段时向前兼容。

不在范围内：
- 绕过 `Dispatcher` 与 `InvokeUngoverned` 的任意纯 Go 节点直接访问外部 I/O（框架无法观测，与单 Agent 边界一致）。
- 跨图运行或单次运行内清除污点（污点只增不减；可信来源由宿主在源头通过 `MetadataOverrides` / `TrustedSources` 声明）。

## 方案选择

| 方案 | 代价 | 结果 |
|---|---|---|
| A. 要求业务状态 `T` 实现污点接口或内嵌字段 | 破坏所有业务状态定义；宿主漏接即失效 | 不采用 |
| B. 多步骤共用同一个 `builder.Spec.State` | 机械状态与叙事状态被迫耦合，破坏并行分支隔离与 `AgentFactory` 独立会话前提 | 不采用 |
| C. `internal/execscope` 承载只读入站污点基线 + 隔离节点记录器，并在 `workflow` 检查点持久化 `taint` | 无需改动业务类型 `T` 与现有签名；覆盖 Agent 节点、直接工具节点与所有 `multiagent` 拓扑 | **采用** |

## 设计

```mermaid
flowchart LR
    subgraph 入站
        P[调用方 / 上游节点 / 检查点 taint] -->|WithInheritedTaint| NCTX[节点 ctx]
        NCTX -->|WithIsolatedTaintRecorder| REC[本节点独立 TaintRecorder]
    end
    subgraph 节点执行
        NCTX --> AG[ConfigurableAgent<br/>并入 a.state]
        NCTX --> DP[Dispatcher / InvokeUngoverned<br/>runTaint 读取基线并集]
        AG -->|工具/检索/记忆/会话/子Agent| REC
        DP -->|absorbTaints| REC
    end
    subgraph 提交与持久化
        REC -->|节点完成 / 中断暂停 / 分支落定| MERGE[taint = 入站 ∪ rec.Labels]
        MERGE --> CP[graphState.Taint / parallelCheckpoint.BranchTaints]
        MERGE --> NEXT[下游节点 / 外层 RecordTaint]
    end
```

### 1. 运行级上下文原语（`internal/execscope`，L1 层）

复用阶段一在 [internal/execscope/scope.go](file:///Users/costalong/code/go/src/github.com/kart-io/goagent/internal/execscope/scope.go) 中引入的 `TaintRecorder`，补充 4 个内部函数（无公共 API 变更，不破坏 8 层导入边界）：

```go
// WithInheritedTaint 在 ctx 上叠加只读的入站污点基线（与已有基线取排序去重并集）。
func WithInheritedTaint(ctx context.Context, labels []string) context.Context

// InheritedTaint 返回 ctx 上的只读入站污点基线副本。
func InheritedTaint(ctx context.Context) []string

// WithIsolatedTaintRecorder 在 ctx 上挂载一个不自动链向父级的独立 TaintRecorder，
// 供图节点与并行分支使用，避免未提交、失败或并发兄弟分支在运行中途互相传染。
func WithIsolatedTaintRecorder(ctx context.Context) (context.Context, *TaintRecorder)

// CurrentTaint 返回 ctx 上当前可见的全部运行级污点（InheritedTaint ∪ 当前活跃 TaintRecorder 及其外层记录器，到隔离边界为止）。
func CurrentTaint(ctx context.Context) []string
```

关键隔离语义：
- **单节点内连续工具调用**：非 Agent 图节点内先调 `fetch` 再调 `write` 时，`fetch` 的 `absorbTaints` 写入本节点的 `TaintRecorder`；紧接着 `write` 经 `runTaint(ctx)` 读取 `CurrentTaint(ctx)`，立刻看到 `fetch` 的污点并进入审批。
- **并行兄弟分支**：分支 A 与分支 B 各自从同一份只读的 `InheritedTaint` 出发，各自持有独立的 `WithIsolatedTaintRecorder`，运行期间互不可见，结果与审批完全不依赖 goroutine 调度顺序。
- **子 Agent 工具调用（G-15）**：节点内 Agent 调用子工具时，`Dispatcher` 使用链式 `WithTaintRecorder(callCtx)`，向上链到本节点的隔离 recorder，但不会越过隔离边界泄露到兄弟分支。

### 2. 检查点格式与向后兼容（`workflow`）

不修改 `GraphFormatVersion`，不改变 `plan` 摘要，旧检查点反序列化时新字段为零值（空切片/空 map），恢复不受阻断。

1. `graphState[T]`（[workflow/durable.go](file:///Users/costalong/code/go/src/github.com/kart-io/goagent/workflow/durable.go)）：
   ```go
   type graphState[T any] struct {
       Parallel   *parallelCheckpoint `json:"parallel,omitzero"`
       Node       string              `json:"node"`
       Routing    bool                `json:"routing"`
       State      T                   `json:"state"`
       Interrupts []InterruptPoint    `json:"interrupts,omitempty"`
       KeyPlan    string              `json:"key_plan,omitempty"`
       Taint      []string            `json:"taint,omitempty"`
   }
   ```
2. `parallelCheckpoint`（[workflow/durable_parallel.go](file:///Users/costalong/code/go/src/github.com/kart-io/goagent/workflow/durable_parallel.go)）：
   ```go
   type parallelCheckpoint struct {
       Inputs       map[string]json.RawMessage      `json:"inputs"`
       Outputs      map[string]json.RawMessage      `json:"outputs"`
       Failures     map[string]core.FailureArtifact `json:"failures,omitempty"`
       BranchTaints map[string][]string             `json:"branch_taints,omitempty"`
       Attempt      int                             `json:"attempt"`
       Failed       bool                            `json:"failed,omitempty"`
   }
   ```
   - `parallelCheckpoint.clone()` 深拷贝 `BranchTaints`（每个分支切片独立克隆）。
   - `validateParallelStructure` 校验 `BranchTaints` 的键均属于声明的 `cfg.Branches`。
3. 检查点迁移（[workflow/migration.go](file:///Users/costalong/code/go/src/github.com/kart-io/goagent/workflow/migration.go)）：
   - `checkpointMeta` 补充 `Taint []string `json:"taint,omitempty"``；
   - `buildMigratedCheckpoint` 构造 `nextState` 时原样继承 `slices.Clone(meta.Taint)`，并在并行检查点转换时保留 `BranchTaints`，防止迁移意外洗掉污点。
4. `GraphSnapshot[T]`（**已确认**）：
   - 在 `GraphSnapshot[T]` 增加只读字段 `Taint []string`（由 `publicGraphSnapshot` 填充副本），便于宿主在 `WithBeforeApprove`、审批 UI 和诊断中直接感知当前运行是否已带污点。Go 结构体新增导出字段对兼容检查非破坏性。

### 3. 执行与持久化生命周期

#### 3.1 非持久图（[workflow/execute.go](file:///Users/costalong/code/go/src/github.com/kart-io/goagent/workflow/execute.go) 与 [workflow/parallel.go](file:///Users/costalong/code/go/src/github.com/kart-io/goagent/workflow/parallel.go)）

- 入口：`taint := execscope.CurrentTaint(ctx)`。
- 每个节点 `name`：
  - `nodeCtx, rec := execscope.WithIsolatedTaintRecorder(execscope.WithInheritedTaint(ctx, taint))`
  - 执行 `g.nodes[name](nodeCtx, state, forward)`；
  - 节点成功时：`taint = mergeTaint(taint, rec.Labels())`，供下一节点与路由后继使用。
- 任何出口（到达 `WorkflowEnd`、节点或路由失败、超过 `MaxSteps`、事件发送出错、panic）都由同一个 `defer` 上报累计污点：此前各节点的 `taint` 并上当前节点的 `rec.Labels()`。父图可能容忍子图失败并继续，只上报失败节点自己的来源会漏掉前面节点读过的内容。
- 并行节点未到汇合就返回时，把已落定与等待中分支的污点上报给节点；被取消的 `branchAborted` 分支仍忽略。

#### 3.2 持久图（[workflow/durable.go](file:///Users/costalong/code/go/src/github.com/kart-io/goagent/workflow/durable.go) 与 [workflow/durable_parallel.go](file:///Users/costalong/code/go/src/github.com/kart-io/goagent/workflow/durable_parallel.go)）

| 阶段 | 行为 |
|---|---|
| 首次创建初始检查点 | 把 `execscope.CurrentTaint(ctx)` 写入初始 `graphState.Taint`，避免首节点前因 `ApprovalNodes` 暂停后恢复丢掉父级污点 |
| 节点执行前 | `nodeTaint := mergeTaint(state.Taint, execscope.CurrentTaint(ctx))`，构造 `WithIsolatedTaintRecorder(WithInheritedTaint(baseNodeCtx, nodeTaint))` |
| 节点成功提交 | `saveWith` 写入 `graphState{Node: state.Node, Routing: true, State: output, Taint: mergeTaint(nodeTaint, rec.Labels())}`，与业务状态原子落盘 |
| 节点因中断暂停（`interrupt_required`） | `paused.Taint = mergeTaint(nodeTaint, rec.Labels())` 随等待检查点落盘；恢复重入时即使前置操作走日志回放或跨进程，污点也已就位 |
| 失败或暂停返回 | 由 `defer` 把 `state.Taint ∪ rec.Labels()` 上报外层（失败时当前检查点本身不前进） |
| 路由函数 | 在 `WithInheritedTaint(ctx, state.Taint)` 下运行，与非持久图一样能看到已有污点 |
| 并行分支等待人工 | 等待分支的污点并入节点的等待检查点（`paused.Taint`），不改检查点格式；恢复后各分支以它为基线。同一次运行内兄弟分支仍互不可见，等待分支也不计入 `Merge` |
| 路由提交 / `applyResume` | 保留 `state.Taint` 不变 |
| 并行分支落定（`finished`） | 每个分支以 `WithIsolatedTaintRecorder` 运行；分支成功（`branchSucceeded`）或落定失败（`branchFailed`）时，将 `branchTaints` 写入 `next.BranchTaints[name]` 并与 `Outputs`/`Failures` 同一次 `save` 原子落盘 |
| 并行节点重试（`cp.Failed == true`） | 保留成功分支的 `Outputs` 与对应 `BranchTaints`；清除失败分支的 `Failures` 与对应 `BranchTaints`（新 `Attempt` 重跑时重新采集） |
| 并行汇聚（`Merge`） | 汇总所有在 `Outputs` 和 `Failures` 中有记录的分支污点 `mergedTaint`，在 `WithIsolatedTaintRecorder(WithInheritedTaint(ctx, mergedTaint))` 下运行 `Merge`，并将 `mergedTaint ∪ mergeRec.Labels()` 写回并行节点外层 recorder |
| 图完成（含已完成图再次 `Run` 重放） | 同样由出口的 `defer` 上报 `state.Taint`，确保父级 `AsChildRunnable` 重放也能拿到子图污点 |

> **已确认（并行失败分支的污点策略）**：在 `CompleteFirst` / `CompleteCount` 模式下，部分分支失败时节点仍可进入 `Merge`，且 `Merge` 会收到失败分支的 `BranchResult{Err, Failure}`。采用保守策略（fail-closed）：将落定失败分支（`branchFailed`）的污点一并汇入 `Merge`，仅忽略被取消且未产生结果的 `branchAborted` 分支。

### 4. 与 `builder`、`tools`、`multiagent` 的对接

1. **`tools/dispatcher_admission.go` 与 `tools/ungoverned.go`**：
   - `runTaint(ctx)` 返回 `UnifiedState.TaintedBy()` 与 `execscope.CurrentTaint(ctx)` 的排序去重并集。
   - 如此 `Dispatcher.authorize`、`AuthorizeExposure`、`InvokeUngoverned` 自动同时感知 Agent 污点与图运行级污点。
2. **`builder/configurable_agent.go` 与 `builder/session_log.go`**：
   - `ConfigurableAgent.execute` 启动时：`inherited` 为 `outer.TaintedBy()` 与 `execscope.CurrentTaint(ctx)` 的并集（同一节点内先前读到的来源也要继承），一并写入 `a.state.AddTaint(inherited...)`；退出 `defer` 仅把新增污点（或预置污点）写入 `execscope.RecordTaint`，避免干净节点重复写脏基线。
   - `restoreSessionState` 还原旧会话快照后，除补回 `outer.TaintedBy()` 外，同样补回 `execscope.CurrentTaint(ctx)`，防止快照覆盖图上游或同节点先前传入的污点。
   - 注意：图节点传给 Agent 的 `nodeCtx` **不绑定** `UnifiedState`，不会触发 `builder/configurable_agent.go` 对宿主预绑定状态的拒绝校验。
3. **`multiagent`**：
   - `Sequential`、`ParallelStep`、`Loop`、`RouterSupervisor`、`IsolatedStep`、`AgentStep` 全部运行在 `workflow.Graph` / `DurableGraph` 之上，无需额外旁路即可统一获得步骤间污点传递与持久恢复。

## 行为变化

- **行为收紧（非 API 破坏）**：在 `Sequential`、`Parallel`、`Loop`、`RouterSupervisor`、`IsolatedStep` 及任意 `workflow.Graph` / `DurableGraph` 编排中，上游节点读过不可信内容（工具、检索、记忆或嵌套子 Agent）后，下游节点调用非只读工具将发起污点审批；未配置 `Approver` 时调用会被拒绝并退回模型。
- 已有业务代码若确实信任上游节点输出且不希望下游审批，应通过 `DispatchConfig.MetadataOverrides` 或 `Spec.Context.TrustedSources` 在不可信源头显式确认可信。
- 旧版持久检查点无 `taint` / `branch_taints` 字段，升级后可正常加载和继续运行，不会补记升级前已完成节点的污点。

## 测试计划（先失败后通过）

按审计报告 5.3 矩阵与路线图要求，构建表驱动「拓扑 × 污点能力」矩阵测试：

| 场景 | 期望 |
|---|---|
| `multiagent.Sequential`：reader 读不可信工具 → writer 调写工具 | writer 触发污点审批，未批准时写工具执行 0 次 |
| `multiagent.Loop`：第 1 轮读不可信内容 → 第 2 轮调写工具 | 第 2 轮触发污点审批 |
| `multiagent.RouterSupervisor`：分诊/读节点带污点 → 路由到写成员 | 写成员触发污点审批 |
| `multiagent.IsolatedStep`：隔离读节点 → 隔离写节点 | 污点跨隔离边界传递，写节点触发审批 |
| `multiagent.ParallelStep` / `workflow.AddParallel`（非持久）：分支 A 读不可信工具、分支 B 调写工具（同批并发）→ 下游节点 C 调写工具 | 兄弟分支 B 不受 A 竞态传染；汇聚后下游节点 C 必触发审批 |
| 持久图（`CompileDurable`）：节点 A 读不可信工具 → 节点 B 配 `ApprovalNodes` 暂停 → 换新进程/新 Agent 恢复进入节点 B | 节点 A 不重跑，节点 B 仍带节点 A 污点并触发写审批 |
| 持久并行图：分支 A（不可信）先成功落盘，分支 B 首次失败 → 重试时 A 不重跑、B 成功 → 下游节点 C 调写工具 | A 的 `BranchTaints` 从检查点保留，下游节点 C 触发审批 |
| 持久图 `interrupt_required`：节点内先调不可信工具再 `durable.Await` 暂停 → 换进程恢复 | 等待检查点保留污点，恢复后后续写工具触发审批 |
| 持久图检查点迁移（`MigrationCompatible` / `MigrationBreaking`） | 迁移后 `Taint` 与 `BranchTaints` 完整保留 |
| 嵌套持久子图（`AsChildRunnable`）：父带污点入子图；子图读不可信内容返回父级；父级暂停后重放已完成子图 | 双向传递成立，重放后父级污点不丢 |
| 纯 `workflow.Node` 直接调用 `Dispatcher.Invoke`（无 Agent）：节点 1 调 `fetch` → 节点 2 调 `write`；以及单节点内先 `fetch` 后 `write` | 两种情况均触发污点审批 |
| 无 `taint` 字段的旧版检查点加载恢复 | 正常恢复，不报错 |

## 同步修改

- `docs/guides/EXECUTION_GOVERNANCE.md` 与 `_CN`：补充图编排与持久检查点的污点传递和并行隔离规则。
- `workflow/README.md` 与 `README_CN.md`：补充运行级污点随步骤与检查点传递的说明。
- `CHANGELOG.md`：记录行为收紧（下游写工具可能新增审批）与旧检查点兼容说明。
- `docs/reviews/GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md`：合入后更新 G-03 修复状态。
