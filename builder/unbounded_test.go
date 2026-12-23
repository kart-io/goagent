package builder

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/budget"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/testing/mocks"
	"github.com/kart-io/goagent/tools"
)

func TestTurnWithoutAnyLimitRequiresUnbounded(t *testing.T) {
	budgetCtx := func(config budget.Config, opts ...budget.Option) func(*testing.T) context.Context {
		return func(t *testing.T) context.Context {
			config.RootKey, config.Version = "run", "v1"
			c, err := budget.New(config, opts...)
			require.NoError(t, err)
			return budget.WithController(context.Background(), c)
		}
	}
	pooled := func(config budget.PoolConfig) budget.Option {
		config.Key = "tenant"
		pool, err := budget.NewPool(config)
		require.NoError(t, err)
		return budget.WithParent(pool)
	}
	withDeadline := func(t *testing.T) context.Context {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		t.Cleanup(cancel)
		return ctx
	}
	for _, tc := range []struct {
		name string
		loop LoopConfig
		ctx  func(*testing.T) context.Context
		fail bool
		// 无工具的回合只发一次模型请求，没有可以失控的循环。
		noTools bool
	}{
		{name: "没有任何上限时拒绝", fail: true},
		{name: "无工具时放行", noTools: true},
		{name: "显式声明不限", loop: LoopConfig{Unbounded: true}},
		{name: "设置迭代上限", loop: LoopConfig{MaxIterations: 5}},
		{name: "设置回合时限", loop: LoopConfig{Timeout: time.Minute}},
		{name: "ctx 带截止时间", ctx: withDeadline},
		{name: "预算限模型请求", ctx: budgetCtx(budget.Config{MaxModelRequests: 10})},
		{name: "预算只限工具调用", ctx: budgetCtx(budget.Config{MaxToolCalls: 10}), fail: true},
		{name: "预算带截止时间", ctx: budgetCtx(budget.Config{DeadlineUnixMilli: time.Now().Add(time.Hour).UnixMilli()})},
		{name: "只有预算池限额", ctx: budgetCtx(budget.Config{}, pooled(budget.PoolConfig{MaxModelRequests: 10}))},
		{name: "预算没有任何限额", ctx: budgetCtx(budget.Config{}), fail: true},
		{name: "预算只限子 Agent 次数", ctx: budgetCtx(budget.Config{MaxAgentCalls: 3}), fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := mocks.NewScriptedClient(mocks.TextReply("demo", "完成"))
			spec := Spec{Client: model, Loop: tc.loop}
			if !tc.noTools {
				spec.Tools = []interfaces.Tool{tools.NewBaseTool("lookup", "查询", `{"type":"object"}`, lookupBody(func() (*interfaces.ToolOutput, error) {
					return &interfaces.ToolOutput{Result: "ok", Success: true}, nil
				}))}
			}
			agent, err := Build(context.Background(), allowBare(spec))
			require.NoError(t, err)
			ctx := context.Background()
			if tc.ctx != nil {
				ctx = tc.ctx(t)
			}
			_, err = agent.AsRunnable().Invoke(ctx, "问")
			if !tc.fail {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			require.Equal(t, agentErrors.KindInvalidConfig, agentErrors.KindOf(err))
			require.ErrorContains(t, err, "Unbounded")
		})
	}
}

// 子 Agent 单独判定：ctx 的截止时间会传给它，父级的 MaxIterations 不会。
func TestNestedAgentIsBoundedOnItsOwn(t *testing.T) {
	for _, tc := range []struct {
		name  string
		outer LoopConfig
		fail  bool
	}{
		{"父级回合时限覆盖子 Agent", LoopConfig{Timeout: time.Minute}, false},
		{"父级迭代上限不覆盖子 Agent", LoopConfig{MaxIterations: 5}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			noop := tools.NewBaseTool("noop", "test", `{"type":"object"}`, lookupBody(func() (*interfaces.ToolOutput, error) {
				return &interfaces.ToolOutput{Success: true}, nil
			}))
			inner, err := Build(context.Background(), allowBare(Spec{Client: mocks.NewScriptedClient(mocks.TextReply("demo", "内层")), Tools: []interfaces.Tool{noop}}))
			require.NoError(t, err)
			delegate := tools.NewBaseTool("delegate", "test", `{"type":"object"}`, func(ctx context.Context, _ *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
				out, err := inner.AsRunnable().Invoke(ctx, "子问题")
				if err != nil {
					return nil, err
				}
				return &interfaces.ToolOutput{Success: true, Result: out.Result}, nil
			})
			outer, err := Build(context.Background(), allowBare(Spec{Client: newScriptModel(callTool("c1", "delegate"), answer("完成")), Tools: []interfaces.Tool{delegate}, Loop: tc.outer}))
			require.NoError(t, err)
			_, err = outer.AsRunnable().Invoke(context.Background(), "问")
			if !tc.fail {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, "Unbounded")
		})
	}
}
