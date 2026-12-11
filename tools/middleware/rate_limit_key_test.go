package middleware

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/interfaces"
)

func callerKey(ctx context.Context, _ *interfaces.ToolInput) string {
	p, _ := interfaces.PrincipalFrom(ctx)
	return p.Subject
}

func asCaller(t *testing.T, subject string) context.Context {
	t.Helper()
	ctx, err := interfaces.BindAuthority(context.Background(), interfaces.Principal{Subject: subject}, interfaces.AuthorityScope{})
	require.NoError(t, err)
	return ctx
}

func okInvoker(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
	return &interfaces.ToolOutput{Success: true}, nil
}

// 按调用方 key 限流：每个 key 各有一份配额，可与按工具限流组合。
func TestRateLimitByCallerKey(t *testing.T) {
	type call struct {
		caller, tool string
		ok           bool
	}
	tests := []struct {
		name    string
		perTool bool
		extra   []RateLimitOption
		calls   []call
	}{
		{"不同调用方互不影响", false, nil, []call{
			{"alice", "a", true},
			{"alice", "a", false},
			{"bob", "a", true},
		}},
		{"只按调用方时同一调用方跨工具共享配额", false, nil, []call{
			{"alice", "a", true},
			{"alice", "b", false},
		}},
		{"key 置为 nil 时退回全局限流", false, []RateLimitOption{WithRateLimitKey(nil)}, []call{
			{"alice", "a", true},
			{"bob", "b", false},
		}},
		{"与按工具组合时按调用方加工具分桶", true, nil, []call{
			{"alice", "a", true},
			{"alice", "b", true},
			{"alice", "a", false},
			{"bob", "a", true},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := []RateLimitOption{WithQPS(0.001), WithBurst(1), WithRateLimitKey(callerKey)}
			if tt.perTool {
				opts = append(opts, WithPerToolRateLimit())
			}
			opts = append(opts, tt.extra...)
			m := NewRateLimitMiddleware(opts...)
			for i, c := range tt.calls {
				_, err := m.Wrap(&mockTool{name: c.tool}, okInvoker)(asCaller(t, c.caller), &interfaces.ToolInput{})
				if c.ok {
					require.NoError(t, err, "第 %d 次调用", i)
				} else {
					require.ErrorContains(t, err, "rate limit exceeded", "第 %d 次调用", i)
				}
			}
		})
	}
}

// 大量不同 key 时回收已补满的桶，但不能回收仍在限流中的桶。
func TestRateLimitKeyedBucketsAreReclaimedWithoutResettingLimits(t *testing.T) {
	limited := NewRateLimitMiddleware(WithQPS(0.001), WithBurst(1), WithRateLimitKey(callerKey))
	wrapped := limited.Wrap(&mockTool{name: "a"}, okInvoker)
	_, err := wrapped(asCaller(t, "victim"), &interfaces.ToolInput{})
	require.NoError(t, err)
	for i := range 5000 {
		_, _ = wrapped(asCaller(t, fmt.Sprintf("other-%d", i)), &interfaces.ToolInput{})
	}
	_, err = wrapped(asCaller(t, "victim"), &interfaces.ToolInput{})
	require.ErrorContains(t, err, "rate limit exceeded", "回收不能重置仍在限流中的调用方")

	fast := NewRateLimitMiddleware(WithQPS(1e9), WithBurst(1), WithRateLimitKey(callerKey))
	wrapped = fast.Wrap(&mockTool{name: "a"}, okInvoker)
	for i := range 5000 {
		_, err = wrapped(asCaller(t, fmt.Sprintf("caller-%d", i)), &interfaces.ToolInput{})
		require.NoError(t, err)
	}
	fast.mu.RLock()
	n := len(fast.buckets)
	fast.mu.RUnlock()
	require.Less(t, n, 5000, "已补满的桶应被回收")
}
