package middleware

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
)

type fixedClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fixedClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fixedClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

type clockScopeView struct{ clk interfaces.Clock }

func (v clockScopeView) Clock() interfaces.Clock { return v.clk }

func TestRateLimiterMiddlewareSweepsExpiredWindows(t *testing.T) {
	clk := &fixedClock{now: time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)}
	ctx := execscope.With(context.Background(), clockScopeView{clk: clk})
	rl := NewRateLimiterMiddleware(5, time.Minute)

	for i := range minRateLimitSweepBuckets {
		_, err := rl.OnBefore(ctx, &MiddlewareRequest{Metadata: map[string]any{"user_id": fmt.Sprintf("u-%d", i)}})
		require.NoError(t, err)
	}
	require.Len(t, rl.requestCounts, minRateLimitSweepBuckets)

	clk.Advance(2 * time.Minute)
	_, err := rl.OnBefore(ctx, &MiddlewareRequest{Metadata: map[string]any{"user_id": "fresh-user"}})
	require.NoError(t, err)
	require.Len(t, rl.requestCounts, 1, "过期窗口应在达到清理阈值后被回收")
}

func TestCircuitBreakerHalfOpenAllowsSingleProbe(t *testing.T) {
	clk := &fixedClock{now: time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)}
	ctx := execscope.With(context.Background(), clockScopeView{clk: clk})
	cb := NewCircuitBreakerMiddleware(1, time.Second)

	_ = cb.OnError(ctx, errors.New("boom"))
	clk.Advance(2 * time.Second)

	const callers = 16
	var allowed atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if _, err := cb.OnBefore(ctx, &MiddlewareRequest{}); err == nil {
				allowed.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	require.EqualValues(t, 1, allowed.Load(), "open->half-open 转换时只应放行单个探针请求")
}
