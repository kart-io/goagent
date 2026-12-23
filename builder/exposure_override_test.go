package builder

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

// ToolOverrides 须在展示阶段生效：宿主登记为高危的裸工具不提供给风险上限以下的回合。
func TestToolOverridesApplyAtExposure(t *testing.T) {
	ctx, err := interfaces.BindAuthority(context.Background(), interfaces.Principal{Subject: "u1"}, interfaces.AuthorityScope{MaxRiskLevel: interfaces.DangerMedium})
	require.NoError(t, err)
	f := &ungovernedFixture{runs: map[string]*atomic.Int32{}}
	var offered []string
	agent, err := Build(ctx, Spec{
		Client:        nativeModel(bareAnswerTurn()),
		Tools:         []interfaces.Tool{f.tool("run", interfaces.ToolMetadata{Danger: interfaces.DangerLow}, nil)},
		ToolOverrides: map[string]tools.MetadataOverride{"run": {ReadOnly: true, Danger: interfaces.DangerHigh}},
		Hooks: HooksConfig{ToolFilters: []HookRule[ToolFilterHook]{{Spec: tools.HookSpec{Name: "capture", Mode: tools.HookMonitor}, Hook: func(_ context.Context, s *ToolSelection) (ToolFilterResult, error) {
			offered = toolNames(s.Tools)
			return ToolFilterResult{}, nil
		}}}},
		Loop: LoopConfig{MaxIterations: 3},
	})
	require.NoError(t, err)
	_, err = agent.AsRunnable().Invoke(ctx, "go")
	require.NoError(t, err)
	require.Empty(t, offered)
}
