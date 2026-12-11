# Error Handling Migration

[English](ERROR_HANDLING_MIGRATION.md) | [中文](ERROR_HANDLING_MIGRATION_CN.md)

GoAgent uses a 4-file, stdlib-only **Error Kernel** in `github.com/kart-io/goagent/errors` (`kind.go`, `error.go`, `panic.go`, `redact.go`). Legacy `AgentError`, `Code*` constants, `SentinelError`, and centralized domain sentinel forwarding have been removed without compatibility shims. Domain-specific errors and sentinels live in their owning packages.

## Orthogonal Error Kinds and `*errors.Error`

The kernel defines 12 orthogonal `errors.Kind` values:

- `KindInternal`, `KindInvalidInput`, `KindInvalidConfig`
- `KindNotFound`, `KindAlreadyExists`, `KindConflict`
- `KindPermissionDenied`, `KindRejected`, `KindRateLimited`
- `KindTimeout`, `KindUnavailable`, `KindCanceled`

```go
import (
    "log/slog"

    agentErrors "github.com/kart-io/goagent/errors"
)

err := agentErrors.New(agentErrors.KindInvalidInput, "session ID is required")
err.Attrs = []slog.Attr{slog.String("component", "session"), slog.String("op", "validate_id")}
return err
```

When you need to preserve an underlying cause, use `agentErrors.Wrap(err, kind, msg)` or `agentErrors.Wrapf(err, kind, format, args...)` (or standard `fmt.Errorf("...: %w", err)`). Structured `Attrs` are emitted via `slog.LogValuer` and are never concatenated into `Error()`. Callers should inspect errors with `errors.Is`, `errors.As`, and kernel classifiers (`KindOf`, `IsKind`, `IsFault`, `IsRetryable`, `PublicMessage`, `ModelMessage`) instead of matching error strings.

## Domain Sentinels and Behavioral Interfaces

Domain-specific sentinels live in their owning packages (`core/budget`, `core/durable`, `core/session`, `cache`, `tools`, `workflow`, `memory`, `builder`, `management`, `parsers`, `multiagent`, `evaluation`). Any domain error can participate in unified classification by implementing the kernel's optional behavioral interfaces:

- `ErrorKind() errors.Kind` (`errors.Kinded`)
- `IsFault() bool` (`errors.Fault`)
- `Retryable() bool` (`errors.Retryable`)
- `PublicMessage() string` (`errors.Public`)
- `ModelArgumentMessage() (string, bool)` (`errors.ModelVisible`)

```go
import (
    "errors"

    "github.com/kart-io/goagent/core/durable"
    agentErrors "github.com/kart-io/goagent/errors"
)

if errors.Is(err, durable.ErrLeaseLost) {
    // The current holder has lost write access.
}
if agentErrors.IsKind(err, agentErrors.KindRateLimited) && agentErrors.IsRetryable(err) {
    // Safe to back off and retry.
}
if agentErrors.IsFault(err) {
    // System fault: report to operators and return agentErrors.PublicMessage(err) externally.
}
```

Each `*errors.Error` value has unique pointer identity under `errors.Is`, making it safe for both domain sentinels and one-off boundary errors. Standard `context.Canceled`, `context.DeadlineExceeded`, `fs`, and `io` errors retain their native identities and are classified automatically by `KindOf`.

## Migration Mapping

| Legacy pattern (removed) | Current Error Kernel |
|---|---|
| `errors.AgentError`, `errors.SentinelError` | `*errors.Error` or domain error implementing `ErrorKind() errors.Kind` |
| `errors.Code*` / `errors.GetCode(err)` | `errors.Kind*` (12 kinds) / `errors.KindOf(err)` / `errors.IsKind(err, kind)` |
| `errors.Err*` centralized domain sentinels | Owning package sentinels (`durable.Err*`, `session.Err*`, `budget.Err*`, `builder.Err*`, `tools.Err*`, `workflow.Err*`, `cache.Err*`, `memory.Err*`, `management.Err*`, `parsers.Err*`, `multiagent.Err*`, `evaluation.Err*`) |
| `WithComponent(...)` / `WithOperation(...)` | `slog.Attr` via `Error.Attrs` or structured logging at the boundary |
| `errors.IsRetryableError(err)` | `errors.IsRetryable(err)` |
| Ad-hoc model error strings | `err.MarkModelArgument()` + `errors.ModelMessage(err)` |
| Raw internal error text in public responses | `errors.IsFault(err)` + `errors.PublicMessage(err)` |

## Verification

```sh
go test ./errors
go run ./scripts/apicheck -mode imports -root .
go test -race -count=1 -timeout 5m ./...
```
