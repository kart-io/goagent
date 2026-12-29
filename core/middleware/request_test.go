package middleware

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
)

func TestNilRequestIsRejectedBeforeMiddleware(t *testing.T) {
	h := func(context.Context, *MiddlewareRequest) (*MiddlewareResponse, error) { return nil, nil }
	for name, mw := range map[string]Middleware{"日志": NewLoggingMiddleware(func(string) {}), "计时": NewTimingMiddleware()} {
		t.Run(name, func(t *testing.T) {
			_, err := NewMiddlewareChain(h).Use(mw).Execute(context.Background(), nil)
			require.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(err))
		})
	}
}

// 内层中间件换掉响应、Duration 归零时，计时仍从请求元数据取得开始时间。
func TestTimingUsesRequestStartWhenDurationMissing(t *testing.T) {
	ctx, now := newManualClockCtx()
	m := NewTimingMiddleware()
	inner := NewMiddlewareFunc("改写响应", nil, func(_ context.Context, r *MiddlewareResponse) (*MiddlewareResponse, error) {
		return &MiddlewareResponse{Output: r.Output}, nil
	}, nil)
	_, err := NewMiddlewareChain(func(context.Context, *MiddlewareRequest) (*MiddlewareResponse, error) {
		*now = now.Add(time.Second)
		return &MiddlewareResponse{}, nil
	}).Use(m, inner).Execute(ctx, &MiddlewareRequest{})
	require.NoError(t, err)
	require.Equal(t, time.Second, m.GetAverageLatency())
}
