# Root Budget, Resource Governance, and Run Diagnostics

[English](EXECUTION_GOVERNANCE.md) | [中文](EXECUTION_GOVERNANCE_CN.md)

## Root Budget

`core/budget.Config` adds the following optional fields on top of the original request count; a zero value disables each one:

| Field | Semantics |
|---|---|
| `MaxReservedTokens` | Cumulative admission limit on host estimates; not a hard cap on the actual bill |
| `TokenPolicyVersion` | Required when the token limit is enabled; identifies the host's estimation rules |
| `MaxToolCalls` | Total number of times the Dispatcher actually invokes a tool body; replays and admission rejections do not count, and a retry is a new execution |
| `DeadlineUnixMilli` | Absolute deadline of the root task (Unix milliseconds) |

```go
controller, err := budget.NewDurable(budget.Config{
    RootKey: requestID, Version: "task-v1", MaxModelRequests: 20,
    MaxReservedTokens: 100000, TokenPolicyVersion: "host-estimator-v1",
    MaxToolCalls: 30, DeadlineUnixMilli: time.Now().Add(5*time.Minute).UnixMilli(),
}, journal)
if err != nil { return err }
runCtx, cancel := budget.Bind(ctx, controller)
defer cancel()
agent, err := builder.Build(runCtx, builder.Spec{
    Loop:       builder.LoopConfig{MaxIterations: 10},
    Client:     client,
    Dispatcher: dispatcher,
    Model:      builder.ModelConfig{TokenEstimator: hostEstimate},
})
```

`hostEstimate` has type `builder.TokenEstimator`; its arguments are the read-only model request and the tool list. It must return a conservative estimate covering input, tool definitions, and maximum output. There is no default approximation: if the token limit is enabled but no estimator is set, or the estimator returns zero/negative or fails, the call is rejected before any network request. Each retry reserves independently; replays of completed operations are not re-estimated.

For direct admission, call `ReserveEstimated(ctx,key,tokens)`; the old `Reserve` keeps its original behavior when the token limit is off. Reservations are never refunded, whether actual usage is lower, the call is canceled, or the process crashes. `Snapshot.ReservedTokens` is the total estimate; `KnownTokenDelta` is the known actual tokens minus the corresponding estimates, counting only entries with usage evidence. Unknown usage continues to be counted in UnknownUsageEntries and must not be treated as zero. When actual usage exceeds the estimate, the real value is still recorded; evidence is not altered.

The root budget is shared across child calls. Independent per-subtask quotas and monetary pricing are allocated by the host based on business needs; this version introduces no price table and assumes no model rates. Tool counting is based on calls that actually cross the Dispatcher invocation boundary; nested tool boundaries each count separately, and functions that bypass the Dispatcher are not counted automatically.

A quota that spans runs, such as a tenant's, is a `budget.Pool`: create it with `NewPool` or `NewDurablePool` and pass `budget.WithParent(pool)` to every run's `New`/`NewDurable`. A reservation is admitted only when both the run and the pool have room; over a pool limit it fails with `budget.ErrPoolBudgetExceeded`. `Pool.Freeze(ctx, reason)` is the kill switch: every later reservation that consumes anything fails with `budget.ErrBudgetFrozen`, so runs already in progress stop at their next model request or tool call; `Unfreeze` resumes admission. Pool limits are cumulative and never refunded; rotate `PoolConfig.Key` per time window for a daily or monthly quota. Exceeding `MaxAgentCalls` fails with `budget.ErrAgentCallLimit`. `budget.IsBudgetStop` covers all five budget stops; management task records report `budget_exhausted` or `budget_frozen` in `ErrorKind`.

Lineage limits bound one branch of a multi-agent run inside the same root ledger. `Config.LineageLimits` is a list of `budget.LineageLimit`: `Prefix` is a path of AgentIDs from the root, matched against `usage.Lineage(ctx)`, and `MaxModelRequests`, `MaxReservedTokens` and `MaxAgentCalls` apply to everything under that prefix (0 means unlimited). `MaxAgentCalls` counts the agent nodes in the subtree, the prefix node included. Sibling branches are independent, but the root limits still bound all of them. Exceeding a lineage limit returns `budget.ErrLineageBudgetExceeded` and records nothing. `MaxReservedTokens` on a lineage requires the root `MaxReservedTokens`. Tool calls have no lineage limit, calls without a lineage are not bound by one, and `Controller.Remaining` does not include lineage limits. An agent without `IdentityConfig.AgentID` appears in the path as `anonymous`; a prefix that matches nothing limits nothing.

### Suggested production limits

Zero keeps meaning unlimited; GoAgent applies none of these values for you. Start from them and tune with `Controller.Attribution` data.

| Field | Starting value |
|---|---|
| `Loop.MaxIterations` | 10 |
| `Loop.Timeout` | 5 minutes |
| `budget.Config.MaxModelRequests` | 50 |
| `budget.Config.MaxToolCalls` | 100 |
| `budget.Config.MaxAgentCalls` | `constants.DefaultMaxAgentCalls` |
| `budget.LineageLimit.MaxModelRequests` | 15 per child agent |

For an agent with tools, a turn with no limit at all (`MaxIterations` and `Timeout` are 0, and the context has neither a deadline nor a budget with a limit) fails with `errors.KindInvalidConfig` unless `Loop.Unbounded` is true. A turn timeout or a context deadline also counts as a limit. A budget counts when the run or its pool limits model requests or reserved tokens, or the run sets `DeadlineUnixMilli`; `MaxToolCalls` (rejected or invalid calls consume none), `MaxAgentCalls` and `LineageLimits` do not. An agent without tools has no tool loop, so it is not checked: its requests are limited by `MaxRequestRecoveries` and `InterruptedModelResends`. Each agent is checked on its own: a child agent inherits the context deadline and budget but not the parent's `MaxIterations`.

`Bind` propagates the root deadline to the entire graph, host callback functions, and subtasks. With only `WithController`, the Builder and Dispatcher still bind the deadline for their own execution, but for arbitrary host graph nodes and external callbacks to get the same deadline, use Bind. Third parties must still honor the context.

Durable runs must use a durable Controller, including tool-only tasks; an in-memory budget cannot retain its quota across restarts. Zero values of the new Config fields are omitted from JSON, so old ledgers and completed model intents remain recoverable. Enabling or changing a new limit or the estimator version rejects old runs; a new RootKey/version is required, and the original ledger cannot be silently modified.

## Principal and Authority Binding

Authorization reads the caller's `interfaces.Principal` and `interfaces.AuthorityScope` from ctx, and both are written only by `interfaces.BindAuthority(ctx, principal, scope)`. The first binding on a ctx is the root; every later binding on a derived ctx must be equal or narrower, otherwise it returns `*interfaces.AuthorityBindingError` naming the offending field. Narrower means:

- `Subject`, `TenantID`, `Environment` and `AgentVersion` stay the same; `Roles` is a subset; `DelegationChain` only appends.
- A non-empty parent `AllowedTools` requires a non-empty child list within it; `DeniedTools` keeps every parent entry.
- `MaxRiskLevel` and `ExpiresAtUnix` are no looser than the parent's once the parent sets them; an unknown parent risk level must be repeated exactly.
- `ResourceScopes` keys the parent sets to a non-empty value keep that value; the child may fill keys the parent leaves empty or absent.

A widening binding is rejected rather than intersected, so a configuration mistake surfaces instead of silently shrinking permissions. `AuthorityScope.Narrow` computes a narrower scope that always passes this check.

`execution.Config.Principal` and `Config.Authority` hand the run's identity to the Scope; `Scope.Bind` calls `BindAuthority` and fails with `errors.KindPermissionDenied` when they exceed what host middleware already bound. `execution.NewGovernedSpec` requires a valid `Principal`. Its model requests and tool authorization accept only a ctx from that Scope's `Bind`, so code holding the Dispatcher cannot bind a fresh root on `context.Background()` to change identity; no separate re-check at those entry points is needed, because the Scope marker is unexported and `Bind` writes it only after the binding succeeds. A plain `tools.Dispatcher` used without this assembly cannot detect a fresh root binding: the host must bind authority at its own request boundary and not hand callers an unbound ctx.

## Untrusted Output and Taint

Content a tool fetches from outside the system (web pages, search results, HTTP responses, mail) can carry instructions aimed at the model. The Dispatcher tracks it per run and asks before acting on it:

- A tool's output is untrusted when its `ToolMetadata.UntrustedOutput` is set, when `DispatchConfig.MetadataOverrides` sets `UntrustedOutput` for it, when it is a `Remote` tool without an override, or when a result carries `Labels["trust"] == "untrusted"`. An override replaces the tool's self-reported metadata as a whole and is the only way to make an untrusted tool trusted again; a label can only add taint: once a tool marks its own result untrusted, an `Around` or `PostHook` that replaces the result does not clear it, and the Dispatcher puts `trust` and `source` back on a copy of the new result. The built-in search, HTTP API and `memory_search` tools declare `UntrustedOutput`; the search tool and `memory_search` are also `ReadOnly`, so repeated searches are not held up by their own taint, nor by the taint of memory recall. The memory write tools are not `ReadOnly`. `recall_history` is `ReadOnly` without `UntrustedOutput`: it reads back the current session, and the taint of its content is restored from the session log.
- The Dispatcher sets `trust=untrusted` and `tool=<name>` on such a result (on a copy; the tool's own output is not modified) and adds `tool:<name>`, plus `source:<value>` when the result has a `source` label, to the taint set of the `*state.UnifiedState` bound to ctx. The labels are written to the operation journal with the result, so replaying a completed call after a crash restores the taint without running the tool again. The same holds for calls you wrap in `durable.Do` yourself: taint raised while the operation runs is stored in its record (`OperationRecord.Taints`) and restored on replay, on retry and when a recorded failure is returned. Older records without the field restore nothing, and the framework does not backfill them; a host that needs this should finish pending runs before upgrading.
- While the taint set is non-empty, every call to a tool that is not `ReadOnly` raises its own approval request, whatever the `Authorization` provider decides: Allow does not cancel it, Deny still aborts. It carries no Grant, so an earlier "allow for this session" does not cover it, and calls made before and after the taint are never merged into one approval. Without an Approver the call is rejected back to the model. Substitution targets are checked the same way.
- The Builder taints the run the same way when untrusted context enters a request: non-empty retrieval evidence adds `source:retrieval`, non-empty long-term memory recall adds `source:memory`, and `AdditionalContext` appended to a tool result by a post-call hook adds `source:tool-context` (it is appended to that call's tool message; a `return_direct` answer excludes it). Retrieval and memory taint the run also when a completed turn is replayed from its record, even if the recalled memory items have since been deleted. An empty result adds nothing. `Context.TrustedSources` lists the sources a host vouches for; they add no taint.
- `AuthRequest.TaintedBy` carries the taint set to the provider in both Layer 1 and Layer 2, so a host that wants a stricter rule denies there.
- Taint lives as long as the `UnifiedState`: it is not cleared between runs, because the untrusted content stays in the session history. It persists with `Context.SessionState`, and with the session log on its own: `turn/start` and message events carry the taint set, which the Builder absorbs before it uses the history, so a new agent instance on the same log starts tainted. To clear it, start a new session with a new agent instance, or rewind to before the taint and continue with a new instance. Without `Context.SessionState`, an instance that is already running keeps its in-memory taint and writes it into later events; with it, the state follows the log back and the taint is gone from that instance too. Taint restored from the log is not filtered by the current `Context.TrustedSources`, and sessions written before taint was logged carry none. Each agent instance is bound to a single session for its lifetime (switching sessions fails with `errors.KindConflict`), so every session uses its own agent instance and does not share state or taint across sessions.
- The Builder binds its state with `state.WithUnifiedState` on every execution. A nested agent starts with the outer agent's taint and hands its own back when it returns, including on failure. Across `workflow.Graph` and `workflow.DurableGraph` (including all `multiagent` topologies), taint propagates as run-level context from node to node and is persisted in durable checkpoints (`GraphSnapshot.Taint`) and parallel branch checkpoints so resumes, approvals, interrupts, and migrations keep the taint; parallel sibling branches start from the same read-only baseline and merge taint only after finishing (settled failed branches are merged conservatively, canceled branches are ignored). A graph that fails or pauses also hands its accumulated taint back to the caller, including that of branches waiting for a person, so a parent that tolerates the failure and goes on to write still needs approval. Direct `Dispatcher` calls inside graph nodes also read and contribute to this run-level taint. Outside a graph or Builder, a standalone `Dispatcher` with no bound `UnifiedState` does not track taint, and bare `Spec.Tools` bypass the Dispatcher: use `Spec.Dispatcher` or `Dispatcher.Tools()` where taint matters.

## Structural Writeback Gate

A tool that writes a state object (a ticket, an invoice, a payroll record) relies on the host to keep the write inside the caller's tenant, well formed, pointing at objects that exist, and built from accepted results rather than model text. `DispatchConfig.Writeback` declares these rules per tool, and the Dispatcher enforces them before the tool runs; see [tools](../../tools/README.md#writeback-gate) for the declaration.

- Scope: `ScopePath` must equal `AuthorityScope.ResourceScopes[ScopeKey]` when the bound scope sets that key, so the writeback gate follows the authority binding above.
- Accepted content: `AcceptedPaths` must be filled by input bindings from cells carrying `Provenance.ReceiptRef`, which the host sets after acceptance or the gate sets on the cells it writes. Model-supplied values for those fields are rejected.
- A blocked call returns to the model as a `Rejected` result listing the violations, so the model can correct it; repeated rejections end through `LoopExhaustedError` or a `PreStep` stop. Hosts that want to abort on the first block do so in `OnResult`.
- The gate serializes calls with the same idempotency key or target within one Dispatcher. Several processes writing the same object need the tool to be idempotent itself, or the harness `effects` queue; the receipt's idempotency key is the hash those layers can share.
- The undo handle comes from the tool, since only the tool knows how to reverse its external effect. A tool that returns none still has its write recorded, with verdict `applied_with_warnings`, rather than being reported as failed and retried.

## Two-Phase Admission in the Dispatcher

- `MaxConcurrency` (default 4) only constrains actual execution and is no longer occupied by approval waits.
- `MaxAdmissionConcurrency` (default 0, unlimited) independently constrains validation and Pipeline admission; hosts that need to control large numbers of pending-approval requests should configure it explicitly.
- `MaxQueued` (default 0, unlimited) limits the number of blocked waiters shared by both phases; immediately acquiring a free slot does not take a queue position. Exceeding it returns `tools.ErrDispatcherBusy`, which can be matched with `errors.Is`.
- Both queues are bounded only by the host/root-budget ctx. Validation, authorization, journaling, and execution cumulatively consume the single-call Timeout; Pipeline admission and waiting for an execution slot pause the clock. Cancellation is checked again after a slot is acquired, to avoid late execution.
- Replays and admission rejections need no execution slot; cancellation or queuing failure does not create a new pending operation. A third party that does not honor the context cannot be forcibly stopped by a timeout.

Approvals no longer occupying execution slots is an intentional semantic fix. If a host relied on the old MaxConcurrency to also limit the number of pending approvals, it should add MaxAdmissionConcurrency; neither guarantees fair scheduling.

## Asynchronous Observation and Grant Reclamation

`observe.NewAsyncObserver(sink,capacity,workers)` returns an adapter that implements Observer. The queue is bounded, enqueueing does not wait on the sink, and the number of workers is fixed; with workers>1 the sink must support concurrency. `Dropped()` counts events dropped due to queue overflow, submission after close, and queued events discarded on a canceled close; sink panics are isolated.

The host must call `Close(ctx)`: a normal close first stops accepting events, then drains. If ctx is canceled, the sink context is canceled and Close returns; Close can be called again afterwards to wait. A sink that ignores the context still occupies its worker; the framework does not create a replacement goroutine and cannot kill it. Asynchronous events keep context values and are detached from the original call's cancellation; they are not durable audit or metering evidence.

`Pipeline.GrantTTL` sets how long a new session grant remains valid from approval; <=0 keeps it non-expiring. An expired grant no longer takes effect even before it is cleaned up; `Grants` filters out expired entries; the host periodically calls `PruneGrants(ctx)` to reclaim expired grants and empty sessions, which returns the number of grants removed. `RevokeGrants(ctx, sessionID)` revokes explicitly; cleanup does not modify in-flight approvals.

Grants are keyed by `HookSpec.Name`; renaming a hook invalidates its grants. When `Pipeline.GrantStore` is set, session grants are persisted per session in `goagent-grants-v2` records (reading legacy `v1` records seamlessly) together with a monotonic revocation generation (`revoke_gen`), the principal, a digest of the Grant, and its expiry; `GrantStore` is authoritative on lookup so revocations from another instance take effect immediately, and `addGrants` checks the revocation generation under the store lock so an approval racing with `RevokeGrants` cannot resurrect a revoked grant. `RevokeGrants` matches delegation chains by prefix (revoking a parent principal cascades to its delegated children while leaving parents and siblings untouched). Grants without a principal, or whose Grant cannot be encoded to non-empty JSON, stay in memory; with `GrantStore` set they still check `revoke_gen`, so any revocation of the same tenant and session, from any instance and of any scope, ends them and the next call asks again; `PruneGrants(ctx)` only reclaims memory. In a run with a durable journal, each call's approval answer is recorded as `approval/<CallID>/<intent hash prefix>` together with `PolicyID`/`PolicyVersion`: recovery replays the answer instead of asking again, and any change to arguments, bound cells, asking hooks or principal asks again. The Approver may call `durable.Await[T]` to pause the run; `ApprovalTimeout` does not bound such a wait. Unavailable approvers and approval timeouts are not journaled, so recovery asks again; a replayed "allow for this session" answer allows only that call and records no grant. Calls fail when `GrantStore` cannot be read or written or holds a record that cannot be decoded; `RevokeGrants` overwrites the record, including a corrupt one. Pre hooks and Guards rerun on recovery and must be idempotent.

## Read-Only Reports for Durable Runs

`Runner.Diagnose(ctx,runID,refs...)` and `DurableGraph.Diagnose` return a `durable.DiagnosticReport` that can be JSON-encoded directly. The report contains the position, status, obstacles, and suggested actions; it does not contain business state, tool results, approval keys, or raw store errors. Known operations can be added with explicit `OperationRef{ParentKey,ID}`; unknown subtasks are not traversed automatically.

| Report status | Conclusion you can draw |
|---|---|
| `not_found` | The run or reference was not found; check the identifier |
| `completed` | The saved resume position is complete |
| `approval_waiting` | The checkpoint is waiting for host review and approval |
| `outcome_unknown` | Not complete; it may be running, have crashed, or have failed, and cannot be safely re-run directly |
| `migratable` | Graph reports only: the version or plan differs, but a registered migration policy can migrate it on the next `Run`; the suggested action is `resume_to_migrate_checkpoint` |
| `blocked` | Version, topology, or checkpoint structure mismatch |

Actions for `blocked` follow the blockers, deduplicated in blocker order: `version_mismatch` and `plan_mismatch` map to `restore_matching_plan_or_migrate_checkpoint`, and `invalid_checkpoint` maps to `restore_valid_checkpoint`. An operation's `FailureKind` is one of `execution`, `canceled`, `deadline`, `not_resumable` and `effect_unknown`; anything else is reported as `unknown`.

Only explicit operation records provide pending/failed evidence: pending means the result is unknown, and failed also requires checking external effects and the retry policy. Suggested actions are not execution authorization; diagnosis does not modify state, approve, invoke nodes/routers/coordinators, or take execution locks. Multiple Loads are not a consistent transaction; coordinate in-flight executions before actual recovery. Graph reports do not call the host state deserialization function and do not verify business state type compatibility.

Version migration must be performed explicitly by the host; diagnosis itself does not migrate or repair stored data.

## Upgrade Compatibility Check

A durable graph can declare StateVersion/Components, export a Manifest, and call CheckCompatibility for specific runs. This check reuses the read-only Diagnose and does not execute, lock, write, or migrate tasks; Compatible does not prove that effects can be safely re-run. See [version manifest and drain procedure](EXECUTION_ACCEPTANCE.md#recovery-manifest-and-pre-upgrade-checks).
