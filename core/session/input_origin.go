package session

import (
	"context"

	"github.com/kart-io/goagent/internal/execscope"
)

// InputOriginUpstream marks a turn whose input is the output of an upstream
// agent, node or tool rather than the end user's own words. Long-term memory
// does not extract such turns as user statements once the session has read a
// shared namespace.
const InputOriginUpstream = execscope.InputOriginUpstream

// WithInputOrigin returns a context whose turns record origin in
// TurnStart.InputOrigin. Hosts feeding upstream output into an agent as its
// input should pass InputOriginUpstream; the multiagent handoff, workflow
// adapter and runnable tool paths do so automatically.
func WithInputOrigin(ctx context.Context, origin string) context.Context {
	return execscope.WithInputOrigin(ctx, origin)
}

// InputOriginFrom returns the input origin bound to ctx, or "" for the end user.
func InputOriginFrom(ctx context.Context) string { return execscope.InputOrigin(ctx) }
