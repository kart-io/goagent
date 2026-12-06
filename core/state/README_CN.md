# state Agent 状态

[English](README.md) | [中文](README_CN.md)

本包定义 Agent 的运行时状态 `UnifiedState`。它把状态拆成三个平面，外加一个运行级污染集合：

- **叙事平面**：不可变的 `GoalAnchor`（目标、非目标、硬约束、验收标准）与只能前进的 ledger 游标。
- **机械平面**：`MechanicalState`，保存订单号、金额这类权威参数。每个值是一个 `StateCell`，带来源（产出工具、调用 ID、回执）、版本与有效期。模型无法通过自由文本改写它们，上下文压缩也不会动它们。
- **工作区平面**：`PlanWorkspace`，由 `PlanStep` 组成的类型化计划 DAG，含状态流转与复核记录。

Builder 为每个 Agent 持有一个 `UnifiedState`（`Spec.State`，默认 `NewUnifiedState(GoalAnchor{})`），每次执行都把其中的机械平面绑定到 context，工具与工具派发器通过 `MechanicalStateFrom` 读取。状态保存在进程内；跨进程持久化走 Builder 的 `Spec.Context.SessionState`，它把状态的 JSON 记入会话日志。

## 用法

```go
import (
    "time"

    "github.com/kart-io/goagent/core/state"
)

us := state.NewUnifiedState(state.GoalAnchor{
    GoalID:    "refund-42",
    Objective: "为订单 A-42 退款",
})

order := state.CellRef{Scope: "tenant-1", Key: "order_id"}
err := us.Mechanical.SetCell(state.StateCell{
    Scope: order.Scope, Key: order.Key, Value: "A-42",
    Provenance: state.Provenance{ProducerTool: "lookup_order", CallID: "call-1", Version: 1},
})
if err != nil {
    return err
}

// 执行副作用前，要求该单元存在、版本不低于 1 且未过期。
cell, err := us.Mechanical.RequireFresh(order, 1, time.Now())
if err != nil {
    return err
}
_ = cell.Value
```

在工具内读取 Agent 绑定到 context 的机械平面：

```go
m, ok := state.MechanicalStateFrom(ctx)
if !ok {
    return nil, errors.New("未绑定机械状态")
}
cell, err := m.RequireFresh(order, 1, time.Now())
```

## 主要 API

| 标识符 | 说明 |
|---|---|
| `NewUnifiedState(anchor)` | 以给定目标锚点创建状态，机械平面与工作区为空 |
| `UnifiedState.Mechanical` / `Workspace` | 机械平面与工作区平面 |
| `UnifiedState.Anchor`、`Narrative`、`AdvanceLedger` | 读取叙事平面；向前移动 ledger 游标（`UnmarshalJSON` 整体替换状态，恢复较早的会话轮次时游标可能后退） |
| `UnifiedState.AddTaint`、`TaintedBy` | 运行级不可信来源标签集合，只增不减；工具 Dispatcher 向它写入，非空时调用非只读工具前先要求审批 |
| `UnifiedState.Clone`、`MarshalJSON`、`UnmarshalJSON` | 全部平面的深拷贝与 JSON 往返 |
| `GoalAnchor.Validate` | 要求 `GoalID` 与 `Objective` 非空 |
| `GoalAnchor.RequiredWrites` | 目标必须经工具 Dispatcher 写回门禁写入的单元；`workflow.PlanExecutor` 在计划完成时检查 |
| `WritebackScope` / `WritebackReceipt` | 写回门禁记录的不可变回执单元的作用域与值；被写入单元的 `Provenance.ReceiptRef` 指向其回执 |
| `MechanicalState.SetCell`、`GetCell`、`RequireFresh`、`Snapshot`、`Clone` | 写入、读取、校验新鲜度与复制单元 |
| `CellRef` / `StateCell` / `Provenance` | 单元坐标（`Scope`、`Key`）、带来源的值、产出它的调用 |
| `WithMechanicalState(ctx, m)` / `MechanicalStateFrom(ctx)` | 在 context 中绑定与读取机械平面 |
| `WithUnifiedState(ctx, u)` / `UnifiedStateFrom(ctx)` | 绑定整份状态（同时绑定其机械平面）与读取；工具 Dispatcher 经它记录和检查污点 |
| `NewPlanWorkspace()` | 计划 DAG；`SetSteps`、`ReadySteps`、`MarkStatus`、`Review`、`Replan`、`ReplanScope`、`SyncBlocked`、`Steps` |
| `PlanStep` / `StepStatus` / `ReviewRecord` | 计划步骤、`Step*` 状态常量、离开 `StepNeedsReview` 所需的复核记录 |

## 行为说明

- 各平面由 `sync.RWMutex` 保护，可并发使用；读取方法返回深拷贝。
- `SetCell` 要求 `Scope`、`Key`、`ProducerTool`、`CallID` 非空，`CapturedAt` 为零时自动填充；拒绝覆盖 `Immutable` 单元，也拒绝低于已存版本的正版本号。
- `RequireFresh` 在单元缺失、版本低于 `minVersion` 或已过 `ValidUntil` 时返回错误。
- `UnifiedState.UnmarshalJSON` 先校验全部输入，出错时状态保持不变。机械平面与工作区原地恢复，此前取得的指针（包括通过 `WithMechanicalState` 绑定的）都能看到恢复后的单元。恢复出的值是通用 JSON 类型（数字为 `float64`，对象为 map）。
- 宿主已在 context 中绑定机械状态或整份状态时，Builder 拒绝执行，不会静默替换。嵌套 Agent（在另一个 Agent 的工具里运行）用自己的状态遮蔽外层 Agent 的状态，返回外层后外层状态照常可见；它开始时继承外层污点，返回时把自己的污点交回外层。
- `PlanWorkspace.SetSteps` 拒绝环、不存在的依赖与重复 ID。处于 `StepNeedsReview` 的步骤只能经 `Review` 离开，复核需要复核人、结论与至少一条证据引用。
- `Replan(failedID, replacement)` 只替换失败步骤及其后代（`ReplanScope` 列出它们），范围外的步骤不能改动；范围伸到 `StepNeedsReview` 步骤下游时报 `CodeConflict`。`SyncBlocked` 把 `StepNeedsReview` 步骤下游的待执行与就绪步骤标为 `StepBlocked`，复核离开后恢复为待执行。`workflow.PlanExecutor` 负责调用它们。

## 另见

- [Builder API 参考](../../docs/guides/BUILDER_API_REFERENCE_CN.md)：`Spec.State`、`GetState`、`Spec.Context.SessionState`
- [middleware](../middleware/README_CN.md)：`MiddlewareRequest.State`
