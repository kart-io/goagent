# execution: Host Execution Scope

[English](README.md) | [中文](README_CN.md)

`execution` combines the session, journal, budget, deadline, and observation configuration supplied by the host into one execution scope. A host reaches for it when it already owns a run identity and resources (a durable store, a budget controller, an observer or tracer) and wants every agent call of that run to see the same wiring. It does not create a run engine, default stores, or quotas; it binds what the host passes in onto a context and configures a `builder.Spec` with matching identities. `NewGovernedSpec` additionally assembles a `builder.Spec` whose tool calls go through an explicitly authorized, bounded Dispatcher.

## Usage

### Scope, Bind, ConfigureSpec

```go
const runID = "order-123"
controller, err := budget.New(budget.Config{RootKey: runID, Version: "v1", MaxModelRequests: 4, MaxAgentCalls: constants.DefaultMaxAgentCalls})
if err != nil {
    return err
}
scope, err := execution.NewScope(execution.Config{
    RunID: runID, SessionID: "user-42", Budget: controller, Timeout: time.Minute,
    Principal: interfaces.Principal{Subject: "user-42", TenantID: "acme"},
    Authority: interfaces.AuthorityScope{AllowedTools: []string{"lookup"}},
})
if err != nil {
    return err
}
runCtx, cancel, err := scope.Bind(ctx)
if err != nil {
    return err
}
defer cancel()

spec, err := execution.ConfigureSpec(builder.Spec{Loop: builder.LoopConfig{MaxIterations: 10}, Client: client}, scope, "assistant")
if err != nil {
    return err
}
agent, err := builder.Build(runCtx, spec)
if err != nil {
    return err
}
out, err := agent.AsRunnable().Invoke(runCtx, "summarize the order")
```

A runnable offline version is in [examples/execution-scope](../examples/execution-scope/main.go).

### Governed tool flow

```go
spec, report, err := execution.NewGovernedSpec(client, scope, "assistant", registry, tools.DispatchConfig{
    MaxConcurrency:          4,
    Timeout:                 30 * time.Second,
    MaxAdmissionConcurrency: 2,
    MaxQueued:               8,
    Authorization: interfaces.AuthorizationFunc(func(_ context.Context, req interfaces.AuthRequest) (interfaces.AuthResult, error) {
        if req.Tool != "lookup" {
            return interfaces.AuthResult{Decision: interfaces.AuthDeny, Reason: "tool not authorized"}, nil
        }
        return interfaces.AuthResult{Decision: interfaces.AuthAllow}, nil
    }),
})
if err != nil {
    return err
}
// Run it under scope.Bind, as above; report is a static snapshot.
fmt.Println(report.MaxToolCalls, report.Dispatch.ToolNames)
```

The full example, including rebuild and replay, is in [examples/execution-governed](../examples/execution-governed/main.go).

## Key API

| Identifier | Description |
|---|---|
| `Config` | Host-supplied `RunID`, `SessionID`, `Journal` (`durable.Store`), `Budget` (`*budget.Controller`), `Timeout`, `Observer`, `Tracer`, plus the run's `Principal` and `Authority` |
| `NewScope(Config)` | Validates identities, budget, and optional components; does not access the store |
| `Scope.Bind(ctx)` | Returns a derived context carrying session, execution key, journal, run ID, observer, tracer, timeout, budget, and (when `Principal` is set) the authority binding, plus its cancel function |
| `Scope.RunID()` / `Scope.SessionID()` | Root run identity (for a graph `RunRequest`) and host session identity |
| `FromContext(ctx)` / `MustFromContext(ctx)` | Read back the `*Scope` bound to `ctx` |
| `Report(ctx, err)` | Hand an execution error to the bound Scope's `Config.Errors.Report`; without it nothing is reported, and the `Observer` receives no event |
| `ConfigureSpec(spec, scope, agentID)` | Sets `Identity.SessionID`, `Identity.DurableScope`, and `Identity.AgentID` on a `builder.Spec`; does not build |
| `RewindSession(ctx, store, mem, sessionID, to, expected)` / `Scope.RewindSession` | Rewinds `session.Store` and notifies an optional `interfaces.RewindableMemory` in one coordinated call; if only the notification fails, retry `mem.Rewound(ctx, sessionID, to, seq)` with the returned sequence until it succeeds; the session may append new turns meanwhile and their memories are unaffected, but memories of the rewound turns stay recallable until the retry succeeds |
| `NewGovernedSpec(client, scope, agentID, registry, cfg)` | Returns a `builder.Spec` wired with a `tools.Dispatcher`, plus a `GovernanceReport` |
| `GovernanceReport` | Snapshot of run/session/agent IDs, journal and budget mode, model/tool limits, root timeout and deadline, and dispatch governance at creation time |

## Behavior Notes

- `RunID` must be non-empty with no leading or trailing whitespace; `Timeout` must not be negative. An empty `SessionID` defaults to `RunID`.
- `Journal`, `Observer`, and `Tracer` may be nil but not a typed nil. When `Budget` is set, its `RootKey` must equal `RunID`; when a `Journal` is also set, the budget must be durable.
- Scope does not close the journal, observer, or tracer. The cancel returned by `Bind` only cancels the derived context.
- `Bind` rejects a nil or already-done context, a context already bound to a Scope or to a journal, and a context whose execution key, session ID, observation run ID, or budget controller conflicts with the Scope. Use a fresh host context for each `Bind`.
- `Principal` is optional for `NewScope`, but setting `Authority` or any `Principal` field without `Principal.Subject` fails. When `Principal` is valid, `Bind` calls `interfaces.BindAuthority`: on a host context with no binding it becomes the root; on a context already bound (for example by host middleware) the Scope's principal and authority must be equal or narrower, otherwise `Bind` fails with `errors.KindPermissionDenied` wrapping `*interfaces.AuthorityBindingError`. Narrower means the same subject, tenant, environment and agent version; a subset of roles; a delegation chain that only appends; an allow list that stays within the parent's; a deny list that keeps every parent entry; a risk ceiling, expiry and non-empty resource scopes no looser than the parent's.
- `Timeout > 0` adds a `context.WithTimeout`; the budget is bound with `budget.Bind`.
- `NewGovernedSpec` requires a Scope with a budget, `MaxToolCalls >= 1`, a root deadline (Scope `Timeout` or budget `DeadlineUnixMilli`), a valid `Config.Principal`, a non-nil `DispatchConfig.Authorization`, `MaxAdmissionConcurrency >= 1`, `MaxQueued >= 1`, a client that implements `llm.ToolStreamClient`, and at least one registered tool. Model requests and tool authorization fail unless the context comes from `Bind` of the same Scope, so a caller cannot swap in a principal by binding a fresh root on `context.Background()`. A plain `tools.Dispatcher` outside this assembly cannot detect such a fresh root binding; the host is responsible for binding authority at its own boundary. Because `NewGovernedSpec` sets `Spec.Dispatcher`, do not compose tool-bearing plugins via `plugin.Compose` on top of its returned `Spec` (`Spec.Tools` and `Spec.Dispatcher` cannot be mixed); instead, register plugin tools into the host's `tools.Registry` with explicit `MetadataOverrides` before calling `NewGovernedSpec`.
- All validation errors are `*errors.Error` with kind `errors.KindInvalidConfig` or `errors.KindInvalidInput`, except authority conflicts in `Bind`, which use `errors.KindPermissionDenied`.

## See also

- [Standard Host Integration](../docs/guides/HOST_INTEGRATION.md)
- [Execution Governance](../docs/guides/EXECUTION_GOVERNANCE.md)
- [Final Acceptance and Governed Assembly](../docs/guides/EXECUTION_ACCEPTANCE.md)
- [Execution Contract](../docs/guides/EXECUTION_CONTRACT.md)
