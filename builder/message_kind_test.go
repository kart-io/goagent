package builder

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
)

// PreStep 钩子产出的 Kind 经 journal 往返与重放后保持不变，有无 journal 结果一致。
func TestRunPreStepPreservesMessageKind(t *testing.T) {
	summary, anchor := llm.UserMessage("摘要"), llm.UserMessage("目标")
	summary.Kind, anchor.Kind = llm.KindSummary, llm.KindAnchor
	want := []llm.Kind{llm.KindAnchor, llm.KindSummary, llm.KindNone}

	tests := []struct {
		name    string
		journal bool
		replay  bool
	}{
		{"无 journal", false, false},
		{"journal 首跑", true, false},
		{"journal 重放", true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hookRuns := 0
			agent, err := Build(context.Background(), allowBare(Spec{Client: newScriptModel(), Tools: []interfaces.Tool{plainTool()}, Hooks: HooksConfig{PreStep: []HookRule[PreStepHook]{{Spec: testSpec("pre", ""), Hook: func(_ context.Context, s *Step) (PreStepResult, error) {
				hookRuns++
				s.Messages = []llm.Message{anchor, summary, llm.UserMessage("问")}
				return PreStepResult{}, nil
			}}}}}))
			require.NoError(t, err)

			ctx := context.Background()
			if tt.journal {
				store, err := durable.NewFileStore(t.TempDir())
				require.NoError(t, err)
				ctx = durable.WithJournal(durable.WithExecutionKey(ctx, "kind"), store)
			}
			out, err := agent.runPreStep(ctx, 0, 1, false, nil)
			require.NoError(t, err)
			if tt.replay {
				out, err = agent.runPreStep(ctx, 0, 1, false, nil)
				require.NoError(t, err)
			}
			got := make([]llm.Kind, len(out.Messages))
			for i, m := range out.Messages {
				got[i] = m.Kind
			}
			require.Equal(t, want, got)
			require.Equal(t, 1, hookRuns, "重放不重新执行钩子")
		})
	}
}
