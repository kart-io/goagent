# Panic 处理开发指南

## 概述

GoAgent 在调用宿主代码的边界恢复 panic，把它变成错误返回，而不是让进程崩溃。有两条路径：

| 路径 | 使用位置 | 结果 |
|------|----------|------|
| `core` 恢复入口 | `core` 中的 Runnable（`RunnableFunc` 组件名 `runnable`，`StreamRunnable` 组件名 `stream_runnable`）、`core.CallSafely` / `RecoverPanic` / `ReportPanic` 的调用点（生成器、`tools/search`、`devtools` 等） | 错误包装 `*agentErrors.PanicError`；若 ctx 上挂了 `PanicHook`，同时把 `PanicReport` 交给它 |
| 直接构造 `*agentErrors.PanicError` | Builder 执行入口与宿主回调（`builder/panic.go` 的 `recoverPanic`）、`tools.Dispatcher` | 不经 `PanicHook` |

两条路径的错误链中都能用 `errors.As` 取到 `*agentErrors.PanicError`（字段 `Op`、`Value`、`Stack`）。`PanicError.Error()` 只含位置，不含 panic 值与调用栈：错误文本可能进入日志、事件甚至交给模型。

## 接口

定义见 `core/panic_handler.go`：

```go
type PanicReport struct {
	Component, Operation string
	Value                any    // panic() 的参数
	Stack                []byte // 恢复处捕获的调用栈
}

type PanicHook func(ctx context.Context, r PanicReport)

func WithPanicHook(ctx context.Context, h PanicHook) context.Context
```

约定：

- 钩子只观察，不能替换返回的错误；错误始终是 Kind 为 `KindInternal`、Message 为 `panic 已恢复`、cause 为 `*PanicError` 的 `*errors.Error`。
- 钩子随 ctx 传递，没有进程级可变状态：不同 ctx 上的钩子互不影响，子 ctx 上再次调用 `WithPanicHook` 会覆盖父钩子，传 nil 则清除。
- ctx 上没有钩子时只返回错误，不会崩溃。
- 每次恢复恰好调用钩子一次。
- 钩子自身不应 panic，它的 panic 不会被恢复。

## 使用

### 读取 panic 详情

```go
r := core.NewRunnableFunc(func(ctx context.Context, input string) (string, error) {
	var ptr *string
	return *ptr, nil // nil 指针解引用，panic
})

_, err := r.Invoke(context.Background(), "test")
if err != nil {
	fmt.Printf("Error: %v\n", err) // 只含位置，不含 panic 值与调用栈

	var p *agentErrors.PanicError
	if errors.As(err, &p) {
		log.Printf("panic 位置=%s 值=%v\n%s", p.Op, p.Value, p.Stack)
	}
}
```

### 指标与日志

指标和结构化日志都在钩子里完成，钩子随请求 ctx 注入，由宿主在入口处装配一次：

```go
func withPanicObservation(ctx context.Context, counter *prometheus.CounterVec, logger *slog.Logger) context.Context {
	return core.WithPanicHook(ctx, func(ctx context.Context, r core.PanicReport) {
		counter.WithLabelValues(r.Component, r.Operation).Inc()
		logger.LogAttrs(ctx, slog.LevelError, "panic recovered",
			slog.String("component", r.Component),
			slog.String("operation", r.Operation),
			slog.Any("panic_value", r.Value),
			slog.String("stack_trace", string(r.Stack)),
		)
	})
}
```

### 在新代码中恢复 panic

- 有错误出口的 goroutine：`defer core.RecoverPanic(ctx, "my_component", "run", &err)`。
- 没有调用方接收错误的 goroutine：`defer core.ReportPanic(ctx, "my_component", "loop")`，panic 只交给 ctx 上的 `PanicHook`。
- 单次调用宿主代码：`panicked, err := core.CallSafely(ctx, "my_component", "callback", fn)`。

`RecoverPanic` 与 `ReportPanic` 必须直接 `defer`，`recover` 才生效、调用栈才指向 panic 发生处。

## 实现要求

- 钩子必须并发安全：panic 可能在多个 goroutine 同时发生。
- 钩子应尽快返回，需要远程发送时自行缓冲并在满时丢弃。
- `devtools` 记录器的写出 goroutine 使用 `context.Background()` 恢复，不会触发钩子；它的 panic 只通过 `Close` 返回的错误体现。

## 测试

钩子挂在测试自己的 ctx 上，不影响其他测试，无需恢复全局状态：

```go
func TestRunnablePanicNotifiesHook(t *testing.T) {
	var got []core.PanicReport
	ctx := core.WithPanicHook(context.Background(), func(_ context.Context, r core.PanicReport) {
		got = append(got, r)
	})

	r := core.NewRunnableFunc(func(context.Context, string) (string, error) { panic("boom") })
	_, err := r.Invoke(ctx, "x")

	var p *agentErrors.PanicError
	require.ErrorAs(t, err, &p)
	require.Len(t, got, 1)
	require.Equal(t, "runnable", got[0].Component)
}
```

可能让进程直接退出的场景（如未恢复的 goroutine panic）用 `testing/panictest` 在子进程中运行。参考测试：`core/panic_handler_test.go`、`core/runnable_panic_test.go`、`core/stream_runnable_panic_test.go`、`core/goroutine_panic_test.go`。

## 相关文档

- [开发指南](DEVELOPMENT_GUIDE.md)
- [测试最佳实践](TESTING_BEST_PRACTICES.md)
