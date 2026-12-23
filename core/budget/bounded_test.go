package budget_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/budget"
)

func TestControllerBounded(t *testing.T) {
	for _, tc := range []struct {
		name   string
		config budget.Config
		pool   *budget.PoolConfig
		want   bool
	}{
		{name: "没有任何限额"},
		{name: "只限子 Agent 次数", config: budget.Config{MaxAgentCalls: 3}},
		{name: "只限分支", config: budget.Config{LineageLimits: []budget.LineageLimit{{Prefix: []string{"a"}, MaxModelRequests: 1}}}},
		{name: "限模型请求", config: budget.Config{MaxModelRequests: 1}, want: true},
		{name: "限 Token", config: budget.Config{MaxReservedTokens: 1, TokenPolicyVersion: "t1"}, want: true},
		// 被拒或无效的工具调用不扣额度，只限工具调用停不下模型循环。
		{name: "只限工具调用", config: budget.Config{MaxToolCalls: 1}},
		{name: "带截止时间", config: budget.Config{DeadlineUnixMilli: time.Now().Add(time.Hour).UnixMilli()}, want: true},
		{name: "池限模型请求", pool: &budget.PoolConfig{MaxModelRequests: 1}, want: true},
		{name: "池限 Token", config: budget.Config{MaxReservedTokens: 1, TokenPolicyVersion: "t1"}, pool: &budget.PoolConfig{MaxReservedTokens: 1, TokenPolicyVersion: "t1"}, want: true},
		{name: "池只限工具调用", pool: &budget.PoolConfig{MaxToolCalls: 1}},
		{name: "池只限子 Agent 次数", pool: &budget.PoolConfig{MaxAgentCalls: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.config.RootKey, tc.config.Version = "run", "v1"
			var opts []budget.Option
			if tc.pool != nil {
				tc.pool.Key = "tenant"
				pool, err := budget.NewPool(*tc.pool)
				require.NoError(t, err)
				opts = append(opts, budget.WithParent(pool))
			}
			c, err := budget.New(tc.config, opts...)
			require.NoError(t, err)
			require.Equal(t, tc.want, c.Bounded())
		})
	}
}
