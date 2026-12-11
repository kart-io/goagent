package middleware

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
)

// 中间件主动拒绝时按拒绝原因分类：未认证不可重试，限流与熔断可重试。
func TestMiddlewareRefusalsCarryKind(t *testing.T) {
	cases := []struct {
		name      string
		refuse    func() error
		kind      agentErrors.Kind
		retryable bool
		is        error
		public    string
	}{
		{"unauthenticated", func() error {
			mw := NewAuthenticationMiddleware(func(context.Context, *MiddlewareRequest) (bool, error) { return false, nil })
			_, err := mw.OnBefore(context.Background(), &MiddlewareRequest{Input: "x"})
			return err
		}, agentErrors.KindPermissionDenied, false, nil, "authentication failed: unauthorized"},
		{"rate limited", func() error {
			mw := NewRateLimiterMiddleware(1, time.Hour)
			req := &MiddlewareRequest{Input: "x", Metadata: map[string]interface{}{}}
			_, _ = mw.OnBefore(context.Background(), req)
			_, err := mw.OnBefore(context.Background(), req)
			return err
		}, agentErrors.KindRateLimited, true, nil, "rate limit exceeded: 1 requests in 1h0m0s"},
		{"circuit open", func() error {
			mw := NewCircuitBreakerMiddleware(1, time.Hour)
			_ = mw.OnError(context.Background(), errors.New("失败"))
			_, err := mw.OnBefore(context.Background(), &MiddlewareRequest{Input: "x"})
			return err
		}, agentErrors.KindUnavailable, true, ErrCircuitOpen, "internal error"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := c.refuse()
			require.Error(t, err)
			if c.is != nil {
				assert.ErrorIs(t, err, c.is)
			}
			assert.Equal(t, c.kind, agentErrors.KindOf(err), "Kind")
			assert.Equal(t, c.retryable, agentErrors.IsRetryable(err), "IsRetryable")
			assert.Equal(t, c.kind.DefaultFault(), agentErrors.IsFault(err), "IsFault")
			assert.Equal(t, c.public, agentErrors.PublicMessage(err), "PublicMessage")
		})
	}
}
