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
	withBudget := func(t *testing.T) context.Context {
		c, err := budget.New(budget.Config{RootKey: "run", Version: "v1", MaxModelRequests: 10})
		require.NoError(t, err)
		return budget.WithController(context.Background(), c)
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
	}{
		{"没有任何上限时拒绝", LoopConfig{}, nil, true},
		{"显式声明不限", LoopConfig{Unbounded: true}, nil, false},
		{"设置迭代上限", LoopConfig{MaxIterations: 5}, nil, false},
		{"设置回合时限", LoopConfig{Timeout: time.Minute}, nil, false},
		{"ctx 带截止时间", LoopConfig{}, withDeadline, false},
		{"ctx 带预算", LoopConfig{}, withBudget, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := mocks.NewScriptedClient(mocks.TextReply("demo", "完成"))
			agent, err := Build(context.Background(), Spec{Client: model, Loop: tc.loop})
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
			inner, err := Build(context.Background(), Spec{Client: mocks.NewScriptedClient(mocks.TextReply("demo", "内层"))})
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
