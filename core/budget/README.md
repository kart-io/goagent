# budget: Root Budget

[English](README.md) | [中文](README_CN.md)

`budget` bounds model request admission across one host-owned execution. A `Controller` is the root ledger for a logical run (`Config.RootKey`): it admits model requests and tool executions against optional limits and a deadline, records token usage evidence per attempt, and attributes usage to the agents that made the calls. Reservations are conservative: a crash never refunds an uncertain request. Reach for it when a run, including its child agents and tools, must stay within a request, token, tool-call, or time budget, or when you need per-agent token accounting.

## Usage

Bind a budget to a run; Builders and the tool Dispatcher that run under the context share it:

```go
controller, err := budget.NewDurable(budget.Config{
    RootKey: requestID, Version: "task-v1",
    MaxModelRequests:  20,
    MaxToolCalls:      30,
    DeadlineUnixMilli: time.Now().Add(5 * time.Minute).UnixMilli(),
}, journal) // budget.New(config) for an in-memory budget
if err != nil {
    return err
}
runCtx, cancel := budget.Bind(ctx, controller)
defer cancel()
```

Direct admission and accounting, plus a usage hook:

```go
c, err := budget.New(budget.Config{RootKey: "run", Version: "v1", MaxModelRequests: 2})
if err != nil {
    return err
}
if err := c.Reserve(ctx, "call-1"); errors.Is(err, budget.ErrModelBudgetExceeded) {
    return err // over the limit: do not send the request
} else if err != nil {
    return err
}
// ... send the model request ...
u := &interfaces.TokenUsage{PromptTokens: 2, CompletionTokens: 3, TotalTokens: 5}
if err := c.RecordUsage(ctx, "call-1", u); err != nil { // nil records unknown usage
    return err
}
snap, err := c.Snapshot(ctx)

ctx = budget.WithUsageHook(ctx, func(ctx context.Context, e budget.UsageEvent) {
    _ = e.Model.Tokens // this attempt only
    if e.HasStatistics {
        _ = e.Statistics.Root.KnownTokens.TotalTokens // point-in-time total; never sum across events
    }
})
```

## Key API

| Identifier | Description |
|---|---|
| `Config` | Host-supplied policy: `RootKey`, `Version`, `MaxModelRequests`, `MaxReservedTokens`, `TokenPolicyVersion`, `MaxToolCalls`, `MaxAgentCalls`, `LineageLimits`, `DeadlineUnixMilli` |
| `New(Config, ...Option)` / `NewDurable(Config, durable.Store, ...Option)` | In-memory controller / controller persisted to a stable root record |
| `WithParent(*Pool)` | Attaches the controller to a shared pool |
| `PoolConfig` / `NewPool` / `NewDurablePool` | Budget shared by several runs (for example one tenant): `Key` plus cumulative request, token, tool-call and agent-call limits |
| `Pool.Freeze(ctx, reason)` / `Unfreeze` / `Snapshot` | Kill switch / resume / usage summed over attached runs |
| `IsBudgetStop(err)` | Reports run, lineage or pool exhaustion, or a frozen pool |
| `Bind(ctx, c)` | Binds the root budget and its absolute deadline, propagating the deadline to graph nodes and subtasks |
| `WithController(ctx, c)` / `FromContext(ctx)` | Shares a controller with child model and tool invocations / reads it back |
| `Controller.Reserve`, `ReserveEstimated`, `ReserveAttributed` | Admit one model request before the network call; the estimated forms also reserve a host token estimate |
| `Controller.ReserveTool(ctx, key)` | Admits one actual tool execution |
| `Controller.RecordUsage` / `RecordEvidence` | Record basic token usage / usage evidence with a field mask for a reserved key |
| `Controller.Remaining(ctx)` | Model requests that can still be reserved (point-in-time); with a pool, the smaller of run and pool, 0 while frozen |
| `Controller.Frozen(ctx)` | Whether the parent pool is frozen (point-in-time); false without a pool |
| `Controller.Snapshot(ctx)` / `Attribution(ctx)` | Root aggregation / per-call and per-agent `Self` and `Inclusive` usage |
| `WithUsageHook(ctx, hook)` / `UsageHook` / `UsageEvent` | Read-only per-attempt usage notification with an optional cumulative snapshot |
| `WithUsageHookTimeout(ctx, d)` | Bounds one statistics query plus hook call |

## Behavior Notes

- Every limit is caller-owned: 0 means unlimited. `New` rejects an empty `RootKey` or `Version`, negative limits, and `MaxReservedTokens > 0` without `TokenPolicyVersion`.
- Lineage limits bound one branch of a multi-agent run inside the same root ledger. `Config.LineageLimits` is a list of `budget.LineageLimit`: `Prefix` is a path of AgentIDs from the root, matched against `usage.Lineage(ctx)`, and `MaxModelRequests`, `MaxReservedTokens` and `MaxAgentCalls` apply to everything under that prefix (0 means unlimited). `MaxAgentCalls` counts the agent nodes in the subtree, the prefix node included. Sibling branches are independent, but the root limits still bound all of them. Exceeding a lineage limit returns `budget.ErrLineageBudgetExceeded` and records nothing. `MaxReservedTokens` on a lineage requires the root `MaxReservedTokens`. Tool calls have no lineage limit, calls without a lineage are not bound by one, and `Controller.Remaining` does not include lineage limits. An agent without `IdentityConfig.AgentID` appears in the path as `anonymous`; a prefix that matches nothing limits nothing, so call `Controller.UnmatchedLineage` when a run ends to list configured prefixes that no recorded agent call matched (usually a misspelled agent ID).
- The configuration is persisted with a durable ledger and must not change for the lifetime of `RootKey`.
- Over a request or tool-call limit, admission returns `budget.ErrModelBudgetExceeded`; reusing a key returns `budget.ErrReservationExists`. Past `DeadlineUnixMilli`, admission returns an error wrapping `context.DeadlineExceeded`.
- With `MaxReservedTokens` set, `Reserve` returns `budget.ErrTokenEstimateRequired`; use `ReserveEstimated`. Reservations are never refunded, whether actual usage is lower, the call is canceled, or the process crashes.
- `RecordUsage` requires a prior reservation for the key; `nil` records unknown usage. Recording the same evidence again is idempotent; changing an already known field is an error.
- A durable budget requires valid UTF-8 in `RootKey`, the pool key, reservation and tool keys, and agent owners; otherwise the constructor returns `KindInvalidConfig` and admission returns `KindInvalidInput`. In-memory budgets have no such requirement.
- `ReserveTool` should not be called on journal replay; a retry is a new execution with a new key. Under a durable journal it requires a durable controller.
- With `WithParent`, a reservation is admitted only when both the run and the pool have room. Over a pool limit it returns `budget.ErrPoolBudgetExceeded`; after `Pool.Freeze` every reservation that consumes anything returns `budget.ErrBudgetFrozen`, including the next reservation of runs already in progress, while `RecordUsage` for existing reservations still succeeds.
- Pool limits are cumulative and never refunded; for a quota per time window, rotate `PoolConfig.Key` (for example tenant plus date). Limits are not persisted: each process checks the limits it opened the pool with, so a host may raise or lower them; a lowered limit only blocks dimensions that grow.
- An in-memory controller needs a pool from `NewPool`, a durable one a pool from `NewDurablePool`. In-memory runs on one pool need distinct `RootKey`s; durable runs with the same `RootKey` share one ledger. A durable run must be reopened with the same pool key, so a run cannot be resumed after its pool key rotates. A pool that limits tokens requires the run to set `MaxReservedTokens` and the same `TokenPolicyVersion`; like the limits, the pool's `TokenPolicyVersion` is not persisted, so every process must open a durable pool with the same version.
- The pool stores each run's usage snapshot and monotonic ledger revision. When a durable controller and its parent pool share the same `durable.Store`, both records are committed atomically via `SaveAll` (verifying both leases in one transaction). When they use separate stores, monotonic per-run revisions reject stale overwrites with `durable.ErrLeaseLost` and merge equal-revision writes conservatively (`max`), so a crash or stale writer never under-counts the pool; a crash after the pool write only over-counts. The run's first successful write afterwards carries the same revision and still keeps the maximum; the second one corrects it. Until then, or until the pool key rotates if the run never writes again, the excess occupies pool quota. Replaying a reservation key returns `budget.ErrReservationExists` and charges the pool nothing. Every write of an attached run takes the pool lock and, for a durable pool, loads and rewrites one record holding every run's snapshot, so admission across a pool is serialized and its cost grows with the number of runs; rotate the pool key to keep that record small.
- `Controller` is safe for concurrent use; durable controllers coordinate through Store locks. `Remaining` is only a snapshot: admission is decided by `Reserve`.
- Usage hooks run synchronously after accounting, outside ledger locks, on a context detached from execution cancellation and bounded by `WithUsageHookTimeout` (0 selects `constants.DefaultUsageHookTimeout`, negative is rejected). Hooks must support concurrent calls and return promptly; their failures and panics do not change the business outcome. Hooks are not durable delivery: reconcile from `Attribution`.

## See Also

- [Root Budget, Resource Governance, and Run Diagnostics](../../docs/guides/EXECUTION_GOVERNANCE.md#root-budget)
- [Composable Orchestration: Root Budget and Usage](../../docs/guides/COMPOSABLE_ORCHESTRATION.md#root-budget-and-usage)
- [Multi-Agent Hooks and Token Usage](../../docs/guides/MULTI_AGENT_USAGE.md) (Chinese only)
