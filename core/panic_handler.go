package core

import (
	"context"

	agentErrors "github.com/kart-io/goagent/errors"
)

// PanicReport describes one recovered panic delivered to a PanicHook.
type PanicReport struct {
	Component string
	Operation string
	// Value is the value passed to panic().
	Value any
	// Stack is the call stack captured at the recovery site.
	Stack []byte
}

// PanicHook observes recovered panics for metrics and logging. It cannot
// replace the returned error, and it must not panic itself: a panic inside
// the hook is not recovered.
type PanicHook func(ctx context.Context, r PanicReport)

type panicHookKey struct{}

// WithPanicHook returns a context whose recovered panics are reported to h.
// It replaces any hook already on ctx; a nil h clears it.
func WithPanicHook(ctx context.Context, h PanicHook) context.Context {
	return context.WithValue(ctx, panicHookKey{}, h)
}

// panicToError 把恢复到的 panic 转为错误并通知 ctx 上的 hook；必须在 defer 的 recover 处调用，调用栈才指向 panic 发生处。
// 错误文本不含 panic 值与调用栈（它们会流入日志与模型），经 errors.As 取 *agentErrors.PanicError 读取。
func panicToError(ctx context.Context, component, operation string, recovered any) error {
	cause := agentErrors.NewPanicError(component+"."+operation, recovered)
	if hook, _ := ctx.Value(panicHookKey{}).(PanicHook); hook != nil {
		hook(ctx, PanicReport{Component: component, Operation: operation, Value: cause.Value, Stack: cause.Stack})
	}
	return agentErrors.Wrap(cause, agentErrors.KindInternal, "panic 已恢复")
}

// CallSafely invokes host code once (stream consumers, chain steps, and so on):
// if call panics, panicked is true and err wraps *agentErrors.PanicError,
// which errors.As can detect.
func CallSafely(ctx context.Context, component, operation string, call func() error) (panicked bool, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			panicked, err = true, panicToError(ctx, component, operation, recovered)
		}
	}()
	return false, call()
}

// RecoverPanic converts a panic into *agentErrors.PanicError and stores it in
// *err, for goroutines started by the framework that have an error outlet.
// It must be deferred directly as defer core.RecoverPanic(...) for recover to
// take effect.
func RecoverPanic(ctx context.Context, component, operation string, err *error) {
	if recovered := recover(); recovered != nil {
		*err = panicToError(ctx, component, operation, recovered)
	}
}

// ReportPanic is for goroutines with no caller to receive an error: the panic
// only goes to the PanicHook on ctx, and the goroutine then ends. It must be
// deferred directly as defer core.ReportPanic(...) for recover to take effect.
func ReportPanic(ctx context.Context, component, operation string) {
	if recovered := recover(); recovered != nil {
		_ = panicToError(ctx, component, operation, recovered)
	}
}
