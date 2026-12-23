// Package execscope carries an immutable runtime view in context so lower
// layers can read host-supplied capabilities via minimal consumer interfaces
// without circular imports or context key proliferation.
package execscope

import (
	"context"
	"time"

	"github.com/kart-io/goagent/interfaces"
)

type key struct{}

// With binds an immutable runtime scope view into ctx.
func With(ctx context.Context, view any) context.Context {
	if ctx == nil || view == nil {
		return ctx
	}
	return context.WithValue(ctx, key{}, view)
}

// Find extracts the bound runtime view asserted to consumer interface T.
func Find[T any](ctx context.Context) (T, bool) {
	var zero T
	if ctx == nil {
		return zero, false
	}
	v, ok := ctx.Value(key{}).(T)
	return v, ok
}

// Clock returns the deterministic Clock bound in ctx, or interfaces.SystemClock
// when no scope or clock is present.
func Clock(ctx context.Context) interfaces.Clock {
	if c, ok := Find[interface{ Clock() interfaces.Clock }](ctx); ok {
		if clk := c.Clock(); clk != nil {
			return clk
		}
	}
	return interfaces.SystemClock()
}

// Now returns the current business/event time from ctx's deterministic clock.
// Do not use this for distributed lease expiration or monotonic wall deadlines.
func Now(ctx context.Context) time.Time {
	return Clock(ctx).Now()
}

// DispatchedToken is an internal-only token preventing external packages from
// forging DispatchedTool implementations.
type DispatchedToken struct{}

// DispatchedTool is implemented exclusively by tools.Dispatcher tool wrappers
// so builder can distinguish Dispatcher-managed tools (which reserve budget
// internally) from direct Spec.Tools without trusting public ToolMetadata.
type DispatchedTool interface {
	GoAgentDispatchedTool(DispatchedToken)
}

// TransparentWrapper marks wrappers whose Invoke always calls the wrapped tool,
// so governance of the inner tool still applies. A plain Unwrap does not prove
// that.
type TransparentWrapper interface {
	interfaces.Tool
	GoAgentTransparentUnwrap(DispatchedToken) interfaces.Tool
}

// IsDispatched reports whether tool is a DispatchedTool, looking only through
// TransparentWrapper layers.
func IsDispatched(tool interfaces.Tool) bool {
	for {
		w, ok := tool.(TransparentWrapper)
		if !ok {
			break
		}
		tool = w.GoAgentTransparentUnwrap(DispatchedToken{})
	}
	_, ok := tool.(DispatchedTool)
	return ok
}
