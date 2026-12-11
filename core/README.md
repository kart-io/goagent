# core: Core Execution Engine

[English](README.md) | [中文](README_CN.md)

Provides the unified executable interface `Runnable[I, O]`, Agent base types, Generator stream processing, panic isolation, and other infrastructure. Read-only lifecycle observation lives in [core/observe](observe/README.md).

General graph orchestration lives in [workflow](../workflow/README.md): conditional branches, parallel Clone/Merge, bounded loops, and Runnable/Agent adapters; compiled results reuse `core.StreamRunnable`. Graph orchestration and the sequential-step recovery of `core/durable` are independent capabilities; entry points, streaming, and persistence boundaries are defined by the [Execution Contract](../docs/guides/EXECUTION_CONTRACT.md).

## Core Components

### Runnable

All executable components implement `Runnable[I, O]`:

| Method | Description |
|------|------|
| `Invoke(ctx, input)` | Single execution |
| `Stream(ctx, input)` | Streaming execution, returns `<-chan StreamChunk[O]` |
| `Batch(ctx, inputs)` | Batch execution |
| `Pipe(next)` | Pipe connection, returns `Runnable[I, any]` |
| `WithConfig(config)` | Returns a new `Runnable[I, O]` with configuration |

Implementations: `RunnableFunc` (wraps a function), `RunnablePipe`, `RunnableSequence`, `StreamRunnable` (uses a `StreamSource` as its single execution source, and `Invoke` consumes the same data stream; the builder's `Agent.AsRunnable()` and workflow compiled results both return it). `BaseRunnable` provides configuration and `Batch` helpers for concrete types to embed.

### State

Agent state is `core/state.UnifiedState`: a goal anchor, mechanical parameters with provenance, and a plan workspace; see [core/state](state/README.md).

Session persistence and recovery use the session log of [core/session](session/README.md) and `core/durable` (the builder's `Spec.Context.SessionLog` and `Spec.Identity.DurableScope`).

## Usage

Cross-process pause and resume for human-in-the-loop uses the checkpoints and `Resume` of `workflow.CompileDurable`; see the [HITL guide](../docs/guides/HUMAN_IN_THE_LOOP.md).

### Function Runnables and Pipes

```go
upper := core.NewRunnableFunc(func(ctx context.Context, s string) (string, error) {
    return strings.ToUpper(s), nil
})
length := core.NewRunnableFunc(func(ctx context.Context, s string) (int, error) {
    return len(s), nil
})

pipe := core.NewRunnablePipe[string, string, int](upper, length)
n, err := pipe.Invoke(ctx, "hello") // 5
```

### Generator

`Generator[T]` is `iter.Seq2[T, error]`; you can `range` over it directly, and an early `break` stops it:

```go
gen := core.GeneratorFunc(func(yield func(int, error) bool) {
    for i := range 100 {
        if !yield(i, nil) {
            return
        }
    }
})

for n, err := range gen {
    if err != nil {
        return err
    }
    fmt.Println(n)
}

even := core.Filter(gen, func(n int) bool { return n%2 == 0 })
results, err := core.Collect(core.Take(even, 10))
```

There are also `Map`, `GeneratorFunc`, `FromChannel`, and `ToChannel`.

## Middleware and Auxiliary Execution Contract

- When `OnBefore` / `OnAfter` returns `(nil, err)` and its own `OnError` suppresses the error, the valid object that entered that stage is kept; when a handler error is suppressed, the partial response provided by the handler is kept, and if there is no response an empty response is constructed and the request state is kept. `OnError` can read the current request through `RequestFromContext`; once the error is cleared, error propagation stops.
- Per-step tool selection is done by `builder.Spec.Hooks.ToolFilters`; it only controls which tools the model can see, and host authorization is still enforced by the Dispatcher.
- Read-only lifecycle observation uses `core/observe.Observer` (or `observe.ObserverFunc`) via `execution.Scope` or `observe.WithObserver`; model usage notifications use `budget.UsageHook`.

## Code Layout

```text
core/
├── runnable.go / stream_runnable.go  # Runnable interface and implementations
├── generator.go                      # Generator[T]
├── panic_handler.go
├── budget/       # host-level model request budget
├── durable/      # durable runs and recovery for explicitly versioned steps
├── flow/         # experimental synchronous read-only incremental pipeline
├── middleware/   # request/response middleware (OnBefore/OnAfter/OnError)
├── observe/      # optional execution events
├── session/      # session event log, see session/README.md
└── state/        # state management
```

## Further Reading

- [builder](../builder/) - Agent builder
- [workflow](../workflow/README.md) - graph orchestration
- [core/session](session/README.md) - session event log
