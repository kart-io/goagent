package durable

import (
	"context"

	"github.com/kart-io/goagent/internal/execscope"
)

type executionKeyContext struct{}

// WithExecutionKey supplies a host-owned idempotency key for the current effect.
// It is not authentication. Nested effects must derive distinct keys or use
// their own business IDs; do not reuse a parent key for unrelated writes.
func WithExecutionKey(ctx context.Context, key string) context.Context {
	return context.WithValue(ctx, executionKeyContext{}, key)
}

// ExecutionKey returns the stable node/branch/step key, or empty outside a run.
func ExecutionKey(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if key, _ := ctx.Value(executionKeyContext{}).(string); key != "" {
		return key
	}
	if s, ok := execscope.Find[interface{ ExecutionKey() string }](ctx); ok {
		return s.ExecutionKey()
	}
	return ""
}
