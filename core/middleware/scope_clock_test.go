package middleware

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
)

type manualClockScope struct{ now *time.Time }

func (s manualClockScope) Clock() interfaces.Clock {
	return interfaces.ClockFunc(func() time.Time { return *s.now })
}

// 时钟固定在一小时前，墙钟与 Scope 时钟相差远超 resetTimeout。
func newManualClockCtx() (context.Context, *time.Time) {
	now := time.Now().Add(-time.Hour)
	return execscope.With(context.Background(), manualClockScope{now: &now}), &now
}

func TestTimingFallbackUsesScopeClock(t *testing.T) {
	ctx, now := newManualClockCtx()
	mw := NewTimingMiddleware()
	req, err := mw.OnBefore(ctx, &MiddlewareRequest{Input: "x"})
	require.NoError(t, err)

	*now = now.Add(250 * time.Millisecond)
	resp, err := mw.OnAfter(ctx, &MiddlewareResponse{Metadata: req.Metadata})
	require.NoError(t, err)
	assert.Equal(t, 250*time.Millisecond, resp.Metadata["timing_duration"], "回退路径的耗时须与开始时间同一时钟")
}
