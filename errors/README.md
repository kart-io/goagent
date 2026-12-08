# errors: Public Error Kernel

[English](README.md) | [中文](README_CN.md)

`github.com/kart-io/goagent/errors` is a zero-dependency, standard-library-only error kernel that defines the shared error taxonomy, behavioral interfaces, panic carrier, and URL redaction helpers used across GoAgent.

## Package Scope

This package contains only 4 production files and imports exclusively from the Go standard library:

| File | Responsibility | Key Exports |
| :--- | :--- | :--- |
| `kind.go` | 12 orthogonal error kinds and their default fault/retryable semantics | `Kind`, `KindInternal`, `KindInvalidInput`, `KindInvalidConfig`, `KindNotFound`, `KindAlreadyExists`, `KindConflict`, `KindPermissionDenied`, `KindRejected`, `KindRateLimited`, `KindTimeout`, `KindUnavailable`, `KindCanceled` |
| `error.go` | Behavioral interfaces, thin `*Error` type, constructors, and boundary queries | `Kinded`, `Fault`, `Public`, `Retryable`, `ModelVisible`, `Error`, `New`, `Newf`, `Wrap`, `Wrapf`, `MarkModelArgument`, `KindOf`, `IsKind`, `IsFault`, `IsRetryable`, `PublicMessage`, `ModelMessage`, `ErrorType`, `ErrorChain`, `RootCause` |
| `panic.go` | Panic carrier (the only error type that captures a full stack trace) | `PanicError`, `NewPanicError` |
| `redact.go` | URL / DSN credential redaction utilities | `RedactURL`, `RedactURLError` |

Domain-specific sentinel errors live in the packages that own those behaviors (for example `core/budget`, `core/durable`, `core/session`, `cache`, `tools`, `workflow`, `memory`, `builder`, `management`), not in `errors/`.

## Design Principles

1. **Behavior-Driven Interfaces**: Callers and boundaries inspect errors via `KindOf`, `IsKind`, `IsFault`, `IsRetryable`, `PublicMessage`, and `ModelMessage`, which work with any Go error implementing the small behavioral interfaces (`Kinded`, `Fault`, `Public`, `Retryable`, `ModelVisible`), as well as standard `context.Canceled` / `context.DeadlineExceeded`.
2. **Fault vs. Expected Outcome**: `IsFault(err)` distinguishes unexpected system failures (which should be reported to ops/telemetry via `execution.Report`) from expected control-flow or caller errors (`KindInvalidInput`, `KindNotFound`, `KindRejected`, `KindCanceled`, etc.).
3. **Structured Privacy**: `Error.Attrs` are exposed only via `slog.LogValuer` and never interpolated into `Error()`. `PublicMessage(err)` never returns the `Error()` text of `err` or of any error it wraps. If any branch of the error tree (`errors.Join`, multiple `%w`, custom `Unwrap() []error`) is a system fault, it returns `"internal error"`; otherwise it returns the `Public` or `ModelVisible` message, the `*Error` `Message`, or the Kind name (for example `not_found`, `canceled`).
4. **Pointer Identity for Sentinels**: `*Error` uses pointer identity under `errors.Is`, so distinct domain sentinels sharing the same `Kind` never collide. Use `errors.Is(err, domain.ErrX)` for exact sentinel matching and `agentErrors.IsKind(err, agentErrors.KindX)` for category checks.
5. **No Per-Error Full Stack Traces**: Normal errors do not allocate 32-frame stack traces. Only `PanicError` captures `debug.Stack()`; reporting boundaries capture a single caller location.

## Usage

```go
// Define a domain sentinel in its owning package:
var ErrCacheMiss = &agentErrors.Error{
    Kind:    agentErrors.KindNotFound,
    Message: "cache miss",
}

// Wrap a cause with a kind:
if err != nil {
    return agentErrors.Wrapf(err, agentErrors.KindUnavailable, "connect upstream %s", host)
}

// Inspect at boundaries:
if agentErrors.IsKind(err, agentErrors.KindRateLimited) || agentErrors.IsRetryable(err) {
    // retry with backoff
}
if agentErrors.IsFault(err) {
    // report unexpected fault
}
```
