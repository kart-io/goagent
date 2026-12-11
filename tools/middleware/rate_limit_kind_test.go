package middleware

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
)

func background(*testing.T) context.Context { return context.Background() }

// 令牌在等待时限或调用方 deadline 前拿不到归为可重试的限流；调用方取消则返回取消，不算限流拒绝。
func TestRateLimitRefusalKind(t *testing.T) {
	cases := []struct {
		name     string
		opts     []RateLimitOption
		ctx      func(t *testing.T) context.Context
		kind     agentErrors.Kind
		rejected int64
	}{
		{"no wait", []RateLimitOption{WithQPS(0.001), WithBurst(1)}, background, agentErrors.KindRateLimited, 1},
		{"token later than wait timeout", []RateLimitOption{WithQPS(0.001), WithBurst(1), WithWaitTimeout(10 * time.Millisecond)}, background, agentErrors.KindRateLimited, 1},
		{"token later than caller deadline", []RateLimitOption{WithQPS(0.001), WithBurst(1), WithWaitTimeout(time.Hour)}, func(t *testing.T) context.Context {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			t.Cleanup(cancel)
			return ctx
		}, agentErrors.KindRateLimited, 1},
		{"caller canceled before waiting", []RateLimitOption{WithQPS(0.001), WithBurst(1), WithWaitTimeout(time.Second)}, func(*testing.T) context.Context {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return ctx
		}, agentErrors.KindCanceled, 0},
		{"caller canceled mid-wait", []RateLimitOption{WithQPS(2), WithBurst(1), WithWaitTimeout(time.Second)}, func(t *testing.T) context.Context {
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			time.AfterFunc(20*time.Millisecond, cancel)
			return ctx
		}, agentErrors.KindCanceled, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mw := NewRateLimitMiddleware(c.opts...)
			wrapped := mw.Wrap(newMockTool(), func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
				return &interfaces.ToolOutput{Success: true}, nil
			})
			_, err := wrapped(context.Background(), &interfaces.ToolInput{})
			require.NoError(t, err)

			_, err = wrapped(c.ctx(t), &interfaces.ToolInput{})
			require.Error(t, err)
			assert.Equal(t, c.kind, agentErrors.KindOf(err), "Kind")
			assert.Equal(t, c.kind.DefaultRetryable(), agentErrors.IsRetryable(err), "IsRetryable")
			assert.False(t, agentErrors.IsFault(err), "IsFault")
			_, rejected := mw.GetStats()
			assert.Equal(t, c.rejected, rejected, "rejected")
		})
	}
}
