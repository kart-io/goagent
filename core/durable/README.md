# durable: Persisted Steps and Operations

[English](README.md) | [中文](README_CN.md)

`durable` executes explicit, versioned steps with a persisted continuation, so a run can stop for approval or crash and then resume from the last saved position, in the same or a new process. It does not serialize Go closures or resume arbitrary Agent stack frames: you register named steps, and the package stores the next step index, the JSON data passed between steps, the approval state and a per-step idempotency key in a `Store`. Inside a step, `Do` journals named child operations so completed results replay instead of rerunning. Use it for multi-step tasks that must survive a process restart; for graphs use `workflow.Graph[T].CompileDurable`, which persists through the same `Store`.

## Usage

```go
import (
    "context"
    "errors"

    "github.com/kart-io/goagent/codec/json"
    "github.com/kart-io/goagent/core/durable"
)

store, err := durable.NewFileStore("/var/lib/myapp/durable")
if err != nil {
    return err
}
runner := &durable.Runner{
    Store:   store,
    Version: "refund-v1",
    Steps: []durable.Step{
        {Name: "prepare", Run: func(ctx context.Context, in durable.StepInput) (json.RawMessage, error) {
            return json.RawMessage(`{"amount":100}`), nil
        }},
        {Name: "pay", RequireApproval: true, Run: func(ctx context.Context, in durable.StepInput) (json.RawMessage, error) {
            // in.Key is stable across restarts: pass it to the payment API as the idempotency key.
            return json.RawMessage(`"paid"`), nil
        }},
    },
}

snap, err := runner.Run(ctx, "refund-42", json.RawMessage(`{"order":"o-1"}`), "")
if errors.Is(err, durable.ErrApprovalRequired) {
    // Store snap.Key; after the host has authorized the approval, resume with it.
    snap, err = runner.Run(ctx, "refund-42", nil, snap.Key)
}
```

A journaled child operation inside a step (the Runner binds the store and execution key to the step's ctx):

```go
func charge(ctx context.Context, in durable.StepInput) (json.RawMessage, error) {
    rec, err := durable.Do(ctx, "charge", in.Data,
        durable.OperationPolicy{MaxAttempts: 3, RetryFailed: true},
        func(ctx context.Context) (json.RawMessage, error) {
            // durable.ExecutionKey(ctx) is the derived key for deduplicating the external call.
            return json.RawMessage(`{"charged":true}`), nil
        })
    if err != nil {
        return nil, err
    }
    return rec.Value, nil
}
```

## Key API

| Identifier | Description |
|---|---|
| `Runner` / `Runner.Run(ctx, id, initial, approvalKey)` | Starts or resumes run `id` over `Steps` under `Version`; `BeforeApprove` re-checks data before an approval takes effect |
| `Step` / `StepInput` | Named step with optional `RequireApproval`; input carries `Data` and the idempotency `Key` |
| `Snapshot` | Persisted continuation: `Next`, `Data`, `Waiting`, `Approved`, `Key` |
| `Store` | `Lock`, `Load`, `Save`, `SaveAll`; the contract is documented on the interface |
| `Scoped` | Optional Store partitioning: `Scope`, `RemoveScope`, `PruneRemoved` |
| `NewFileStore(dir)` | Local filesystem `Store` (also implements `Scoped`) |
| `Do(ctx, id, input, policy, run)` | Journals a named child operation; `OperationPolicy` sets `MaxAttempts`, `RetryFailed`, `RetryInterrupted`, `Resumable`, `Reconcile` |
| `NewRun(ctx)` / `Run.Do` / `Call[T]` | Code-first typed durable step wrapper over `Do` |
| `InspectOperation` / `DiagnoseOperations` | Read a child record; read-only diagnosis of explicit `OperationRef`s |
| `OperationRecord.Interrupted` | Whether a record stopped without a known outcome (pending, or failed as canceled, deadline or effect_unknown), the same test `Do` applies before rerunning |
| `Await[T]` / `WaitToken[T]` / `WithResumeValue[T]` / `WaitError` / `WithResume` / `InterruptAnswer` | Pause an operation for typed host input and resume it |
| `OpenInbox` / `Inbox` | Persisted inputs received during a run, kept until `Ack` |
| `WithJournal`, `WithExecutionKey`, `ExecutionKey`, `ChildKey` | Bind a store and execution key to a ctx; derive child keys |
| `WithReplayOnly` | `Do` only replays completed records, never calls `run` or `Reconcile` |

## Behavior Notes

- Steps run at least once. The step position and key are saved before `Run` is called, and a crash after an external effect but before the next checkpoint repeats the step with the same `Key`; external writes must deduplicate by it. Set `Runner.MaxStepAttempts` (> 0) to cap how many times a crashing step can start before stopping with `ErrOperationAttention`. Checkpoints persist W3C `TraceParent`/`TraceState` and link resumed spans back to the prior trace.
- `Run` requires a non-empty `id`, `Version` and `Store`, and unique, non-empty step names. A checkpoint whose plan (version plus step names and approval flags) differs is rejected, so changing steps requires a new `Version`.
- `initial` is used only for a new run and must be valid JSON (empty means `null`); step outputs must be valid JSON. Steps and `Do` already receive the stored form on first execution (whitespace compacted, `<>&` escaped, key order and number text unchanged), byte-identical to what a resume sees.
- A step with `RequireApproval` saves `Waiting` and returns `ErrApprovalRequired`. Resuming requires the exact `Snapshot.Key`; it binds the approval to that run, plan and step and is an idempotency key, not an authentication secret. Authorization is the host's job.
- `Do` with no journal store or execution key in ctx just calls `run`. With a journal, completed records replay and restore the untrusted sources read while they ran (`OperationRecord.Taints`); each new source is written to the pending record as it arrives (one extra store write per new source), so a result recovered by `Reconcile` after a crash before the final save still carries them; `MaxAttempts` defaults to 1, and `Do` never retries within one call: `RetryFailed` only permits another attempt on a later invocation. When `Reconcile` is set, it is consulted before retrying both interrupted records and resumable failed records (`FailureKind != "not_resumable"`). Interrupted records rerun only after `Reconcile` confirms the effect did not happen or `RetryInterrupted` is set. A failure is recorded as canceled or timed out (interrupted) when `run`'s error wraps the context error, or when ctx has already ended as `run` returns, whatever `run` returned. When `run` succeeds but its output cannot be stored as JSON, the effect has already happened: the record fails as `effect_unknown` (interrupted), so `RetryFailed` alone does not rerun it. An operation that stops because an inner operation needs host attention stays pending without consuming an attempt and is always re-entered; if that re-entry is interrupted as well, only a `Resumable` operation can be re-entered again, and any other becomes an interrupted record.
- Stored operation errors contain categories only, not third-party error text. Error text returned by an `Await[T]` validator is persisted, so it must not contain secrets.
- `FileStore` uses OS file locks, fsync and same-directory atomic rename. It targets a single host's local filesystem and is not a distributed lease service; for runs shared by several instances, the Execution Contract points to goagent-contrib's `durable/pgstore`. When a write took effect but a later step such as syncing the directory failed, the error from `Save` and `SaveAll` matches `ErrCommitIncomplete`: read the current state again instead of treating the write as not made. A power loss may still undo it.
- `Store.Lock` waits until acquired or ctx ends, is not reentrant, and has no deadlock detection.

## Subpackages

- [migrate](migrate/README.md): explicit one-off conversion of old operation ledgers to `goagent-operation-v2`
- `storetest`: conformance tests for `Store` implementations (`storetest.Run`)
- `leasestore`: a `Store`, `Scoped` and `session.Store` shared by several instances, built on leases with an expiry and free of SQL and driver dependencies. The in-process gates, tokens, renewal and compensation live in this package; reads and writes go through a `leasestore.Backend` and `leasestore.SessionBackend` that the caller implements with any database, driver or ORM and its own tables. Verify an implementation with `leasestore/backendtest.Run`. The ready-made PostgreSQL backend is goagent-contrib's `durable/pgstore`

```go
store, err := leasestore.New(leasestore.Config{Backend: myBackend})
sessions, err := leasestore.NewSessionStore(store, myBackend)
```

## See Also

- [Execution Contract](../../docs/guides/EXECUTION_CONTRACT.md): what `core/durable` does and does not recover, Store choice
- [Native Orchestration](../../docs/guides/NATIVE_ORCHESTRATION.md): execution keys shared with `workflow` and tools
- [Extension Contract](../../docs/guides/EXTENSION_CONTRACT.md): obligations of `durable.Store` implementations
