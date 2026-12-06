# state: Agent State

[English](README.md) | [中文](README_CN.md)

This package defines `UnifiedState`, the runtime state of an agent. It splits state into three planes plus a run-level taint set:

- **Narrative**: the immutable `GoalAnchor` (goal, non-goals, hard constraints, acceptance criteria) and a ledger cursor that only moves forward.
- **Mechanical**: `MechanicalState`, authoritative parameters such as order IDs or amounts, stored as `StateCell`s with provenance (producing tool, call ID, receipt), version and expiry. The model cannot overwrite these through free-form text, and compaction does not touch them.
- **Workspace**: `PlanWorkspace`, a typed plan DAG of `PlanStep`s with status transitions and review records.

The Builder keeps one `UnifiedState` per agent (`Spec.State`, default `NewUnifiedState(GoalAnchor{})`) and binds its mechanical plane to the context of every execution, where tools and the tool Dispatcher read it with `MechanicalStateFrom`. State lives in process; persistence across processes goes through the Builder's `Spec.Context.SessionState`, which records the state's JSON in the session log.

## Usage

```go
import (
    "time"

    "github.com/kart-io/goagent/core/state"
)

us := state.NewUnifiedState(state.GoalAnchor{
    GoalID:    "refund-42",
    Objective: "Refund order A-42",
})

order := state.CellRef{Scope: "tenant-1", Key: "order_id"}
err := us.Mechanical.SetCell(state.StateCell{
    Scope: order.Scope, Key: order.Key, Value: "A-42",
    Provenance: state.Provenance{ProducerTool: "lookup_order", CallID: "call-1", Version: 1},
})
if err != nil {
    return err
}

// Before a side effect, require the cell to exist, be at least version 1 and not expired.
cell, err := us.Mechanical.RequireFresh(order, 1, time.Now())
if err != nil {
    return err
}
_ = cell.Value
```

Inside a tool, read the plane the agent bound to the context:

```go
m, ok := state.MechanicalStateFrom(ctx)
if !ok {
    return nil, errors.New("no mechanical state bound")
}
cell, err := m.RequireFresh(order, 1, time.Now())
```

## Key API

| Identifier | Description |
|---|---|
| `NewUnifiedState(anchor)` | State with the given goal anchor and empty mechanical and workspace planes |
| `UnifiedState.Mechanical` / `Workspace` | The mechanical and workspace planes |
| `UnifiedState.Anchor`, `Narrative`, `AdvanceLedger` | Read the narrative plane; move the ledger cursor forward (`UnmarshalJSON` replaces the whole state, so restoring an earlier session turn can move it back) |
| `UnifiedState.AddTaint`, `TaintedBy` | Run-level set of untrusted source labels; it only grows. The tool Dispatcher adds to it and asks for approval before non-read-only tools while it is non-empty |
| `UnifiedState.Clone`, `MarshalJSON`, `UnmarshalJSON` | Deep copy and JSON round trip of all planes |
| `GoalAnchor.Validate` | Requires a non-empty `GoalID` and `Objective` |
| `GoalAnchor.RequiredWrites` | Cells the goal must write through the tool Dispatcher's writeback gate; `workflow.PlanExecutor` checks them when the plan completes |
| `WritebackScope` / `WritebackReceipt` | Scope and value of the immutable receipt cells the writeback gate records; the written cell's `Provenance.ReceiptRef` names its receipt |
| `MechanicalState.SetCell`, `GetCell`, `RequireFresh`, `Snapshot`, `Clone` | Write, read, check freshness and copy cells |
| `CellRef` / `StateCell` / `Provenance` | Cell coordinate (`Scope`, `Key`), value with provenance, and the producing call |
| `WithMechanicalState(ctx, m)` / `MechanicalStateFrom(ctx)` | Bind and read the mechanical plane in a context |
| `WithUnifiedState(ctx, u)` / `UnifiedStateFrom(ctx)` | Bind the whole state (its mechanical plane included) and read it back; the tool Dispatcher records and checks taint through it |
| `NewPlanWorkspace()` | Plan DAG; `SetSteps`, `ReadySteps`, `MarkStatus`, `Review`, `Replan`, `ReplanScope`, `SyncBlocked`, `Steps` |
| `PlanStep` / `StepStatus` / `ReviewRecord` | Plan step, the `Step*` status constants, and the record that leaves `StepNeedsReview` |

## Behavior Notes

- All planes are guarded by `sync.RWMutex` and safe for concurrent use. Getters return deep copies.
- `SetCell` requires `Scope`, `Key`, `ProducerTool` and `CallID`, fills a zero `CapturedAt`, refuses to overwrite an `Immutable` cell, and refuses a positive version lower than the stored one.
- `RequireFresh` fails when the cell is missing, its version is below `minVersion`, or `ValidUntil` has passed.
- `UnifiedState.UnmarshalJSON` validates the whole input first and leaves the state unchanged on error. It restores the mechanical and workspace planes in place, so pointers taken earlier (including one bound with `WithMechanicalState`) see the restored cells. Restored values are generic JSON types (numbers as `float64`, objects as maps).
- The Builder rejects an execution whose context already carries a mechanical or unified state bound by the host, rather than silently replacing it. A nested agent (run from inside another agent's tool) shadows the outer agent's state with its own; the outer state is visible again after the nested run returns. The nested agent starts with the outer taint and adds its own taint back to the outer state when it returns.
- `PlanWorkspace.SetSteps` rejects cycles, unknown dependencies and duplicate IDs. A step in `StepNeedsReview` leaves only through `Review`, which needs a reviewer, a conclusion and at least one evidence reference.
- `Replan(failedID, replacement)` replaces only the failed step and its descendants (`ReplanScope` lists them); steps outside that scope cannot change, and a scope that reaches below a `StepNeedsReview` step is refused with `KindConflict`. `SyncBlocked` marks pending and ready steps downstream of a `StepNeedsReview` step as `StepBlocked` and returns them to pending once the review is gone. `workflow.PlanExecutor` drives these calls.

## See Also

- [Builder API Reference](../../docs/guides/BUILDER_API_REFERENCE.md): `Spec.State`, `GetState`, `Spec.Context.SessionState`
- [middleware](../middleware/README.md): `MiddlewareRequest.State`
