package core

import (
	"context"
	"errors"
	"testing"

	agentErrors "github.com/kart-io/goagent/errors"
)

// 传入 nil 恢复默认实现，HandlePanic 不能因此再次 panic。
func TestPanicHandlerRegistryNilRestoresDefault(t *testing.T) {
	tests := []struct {
		name  string
		set   func(r *PanicHandlerRegistry)
		check func(r *PanicHandlerRegistry) bool
	}{
		{"SetHandler(nil)", func(r *PanicHandlerRegistry) { r.SetHandler(nil) }, func(r *PanicHandlerRegistry) bool { return r.GetHandler() != nil }},
		{"SetMetricsCollector(nil)", func(r *PanicHandlerRegistry) { r.SetMetricsCollector(nil) }, func(r *PanicHandlerRegistry) bool { return r.GetMetricsCollector() != nil }},
		{"SetLogger(nil)", func(r *PanicHandlerRegistry) { r.SetLogger(nil) }, func(r *PanicHandlerRegistry) bool { return r.GetLogger() != nil }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := NewPanicHandlerRegistry()
			tt.set(r)
			if !tt.check(r) {
				t.Fatal("getter 返回 nil，期望恢复默认实现")
			}
			var err error
			func() {
				defer func() {
					if p := recover(); p != nil {
						t.Fatalf("HandlePanic 再次 panic: %v", p)
					}
				}()
				err = r.HandlePanic(context.Background(), "comp", "op", "boom")
			}()
			var pe *agentErrors.PanicError
			if !errors.As(err, &pe) {
				t.Fatalf("返回错误链中没有 *PanicError: %v", err)
			}
		})
	}
}
