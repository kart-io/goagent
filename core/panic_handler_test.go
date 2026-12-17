package core

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
)

// hookRecorder 收集 hook 收到的报告，供并发场景安全读取。
type hookRecorder struct {
	mu      sync.Mutex
	reports []PanicReport
}

func (r *hookRecorder) hook(_ context.Context, report PanicReport) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reports = append(r.reports, report)
}

func (r *hookRecorder) snapshot() []PanicReport {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]PanicReport(nil), r.reports...)
}

// panicEntries 列出所有经 panicToError 恢复 panic 的入口；每个入口在 ctx 上执行一个会 panic 的调用并返回结果错误。
var panicEntries = []struct {
	name, component, operation string
	run                        func(ctx context.Context, boom func()) error
}{
	{"safeInvoke", "runnable", "invoke", func(ctx context.Context, boom func()) error {
		_, err := safeInvoke(func(context.Context, int) (int, error) { boom(); return 0, nil }, ctx, 1)
		return err
	}},
	{"RunnableFunc.Invoke", "runnable", "invoke", func(ctx context.Context, boom func()) error {
		_, err := NewRunnableFunc(func(context.Context, int) (int, error) { boom(); return 0, nil }).Invoke(ctx, 1)
		return err
	}},
	{"StreamRunnable.Invoke", "stream_runnable", "run", func(ctx context.Context, boom func()) error {
		_, err := NewStreamRunnable(StreamModeFinal, func(context.Context, int, func(StreamChunk[int]) error) error {
			boom()
			return nil
		}).Invoke(ctx, 1)
		return err
	}},
	{"CallSafely", "comp", "op", func(ctx context.Context, boom func()) error {
		panicked, err := CallSafely(ctx, "comp", "op", func() error { boom(); return nil })
		if !panicked {
			return fmt.Errorf("CallSafely 未报告 panic")
		}
		return err
	}},
	{"RecoverPanic", "comp", "op", func(ctx context.Context, boom func()) (err error) {
		defer RecoverPanic(ctx, "comp", "op", &err)
		boom()
		return nil
	}},
}

func TestPanicHookObservesEachRecoveryOnce(t *testing.T) {
	for _, e := range panicEntries {
		t.Run(e.name, func(t *testing.T) {
			rec := &hookRecorder{}
			err := e.run(WithPanicHook(context.Background(), rec.hook), sourcePanicSite)

			requirePanicError(t, err, "源 panic", "core.sourcePanicSite")
			var agentErr *agentErrors.Error
			require.ErrorAs(t, err, &agentErr)
			assert.Equal(t, agentErrors.KindInternal, agentErr.Kind)

			reports := rec.snapshot()
			require.Len(t, reports, 1, "hook 应恰好收到一次")
			assert.Equal(t, e.component, reports[0].Component)
			assert.Equal(t, e.operation, reports[0].Operation)
			assert.Equal(t, "源 panic", reports[0].Value)
			assert.Contains(t, string(reports[0].Stack), "core.sourcePanicSite")
		})
	}
}

func TestReportPanicOnlyNotifiesHook(t *testing.T) {
	rec := &hookRecorder{}
	ctx := WithPanicHook(context.Background(), rec.hook)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer ReportPanic(ctx, "comp", "op")
		sourcePanicSite()
	}()
	<-done
	reports := rec.snapshot()
	require.Len(t, reports, 1)
	assert.Equal(t, "源 panic", reports[0].Value)
}

func TestPanicRecoveryWithoutOrClearedHook(t *testing.T) {
	rec := &hookRecorder{}
	ctxs := map[string]context.Context{
		"无 hook":        context.Background(),
		"nil hook 清除继承": WithPanicHook(WithPanicHook(context.Background(), rec.hook), nil),
	}
	for name, ctx := range ctxs {
		for _, e := range panicEntries {
			t.Run(name+"/"+e.name, func(t *testing.T) {
				requirePanicError(t, e.run(ctx, sourcePanicSite), "源 panic", "core.sourcePanicSite")
			})
		}
	}
	assert.Empty(t, rec.snapshot())
}

func TestPanicHookInnermostOverridesParent(t *testing.T) {
	outer, inner := &hookRecorder{}, &hookRecorder{}
	ctx := WithPanicHook(WithPanicHook(context.Background(), outer.hook), inner.hook)
	require.Error(t, panicEntries[0].run(ctx, sourcePanicSite))
	assert.Empty(t, outer.snapshot())
	assert.Len(t, inner.snapshot(), 1)
}

// 并发使用不同 ctx 的调用只通知各自的 hook。
func TestPanicHooksDoNotCrossContexts(t *testing.T) {
	const workers = 16
	recs := make([]*hookRecorder, workers)
	var wg sync.WaitGroup
	for i := range workers {
		recs[i] = &hookRecorder{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx := WithPanicHook(context.Background(), recs[i].hook)
			for range 20 {
				_, _ = safeInvoke(func(context.Context, int) (int, error) { panic(i) }, ctx, 0)
			}
		}()
	}
	wg.Wait()
	for i, rec := range recs {
		reports := rec.snapshot()
		require.Len(t, reports, 20, "worker %d", i)
		for _, r := range reports {
			require.Equal(t, i, r.Value, "worker %d 收到了其他 ctx 的 panic", i)
		}
	}
}

func TestRepanickedPanicErrorKeepsOriginalSite(t *testing.T) {
	_, innerErr := safeInvoke(func(context.Context, int) (int, error) { sourcePanicSite(); return 0, nil }, context.Background(), 0)
	var inner *agentErrors.PanicError
	require.ErrorAs(t, innerErr, &inner)

	outer := func() (err error) {
		defer RecoverPanic(context.Background(), "outer", "op", &err)
		panic(inner)
	}()
	var got *agentErrors.PanicError
	require.ErrorAs(t, outer, &got)
	assert.Same(t, inner, got)
}

func TestPanicErrorTextRedactsValueAndStack(t *testing.T) {
	const secret = "secret-panic-value-42"
	for _, e := range panicEntries {
		t.Run(e.name, func(t *testing.T) {
			err := e.run(context.Background(), func() { panic(secret) })
			require.Error(t, err)
			text := err.Error()
			assert.NotContains(t, text, secret)
			assert.NotContains(t, text, "goroutine ")
			assert.NotContains(t, text, "panic_handler_test.go")
			assert.Contains(t, text, "发生 panic")
			var p *agentErrors.PanicError
			require.ErrorAs(t, err, &p)
			assert.Equal(t, secret, p.Value)
			assert.Contains(t, string(p.Stack), "goroutine ")
			var agentErr *agentErrors.Error
			require.ErrorAs(t, err, &agentErr)
			assert.NotContains(t, fmt.Sprint(agentErr.Attrs), secret)
		})
	}
}

// requireRedactedPanic 断言 err 是脱敏后的 panic 错误：文本含“发生 panic”而不含 panic 值，panic 值只能经 errors.As 读取。
func requireRedactedPanic(t *testing.T, err error, value string) *agentErrors.PanicError {
	t.Helper()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "发生 panic")
	assert.NotContains(t, err.Error(), value)
	var p *agentErrors.PanicError
	require.ErrorAs(t, err, &p)
	assert.Equal(t, value, fmt.Sprint(p.Value))
	assert.NotEmpty(t, p.Stack)
	return p
}
