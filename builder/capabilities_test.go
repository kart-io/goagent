package builder

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
)

func TestBuildRejectsUnavailableLoopFeatures(t *testing.T) {
	cases := []struct {
		name      string
		configure func(*Spec)
	}{
		{"PreStep", func(s *Spec) {
			s.Hooks.PreStep = append(s.Hooks.PreStep, HookRule[PreStepHook]{
				Spec: testSpec("pre", ""),
				Hook: func(context.Context, *Step) (PreStepResult, error) { return PreStepResult{}, nil },
			})
		}},
		{"RequestHook", func(s *Spec) {
			s.Hooks.RequestHooks = append(s.Hooks.RequestHooks, HookRule[RequestHook]{
				Spec: testSpec("request", ""),
				Hook: func(context.Context, *ModelRequest) error { return nil },
			})
		}},
		{"TurnStopping", func(s *Spec) {
			s.Hooks.TurnStopping = append(s.Hooks.TurnStopping, HookRule[TurnStoppingHook]{
				Spec: testSpec("stopping", ""),
				Hook: func(context.Context, *Stopping) (string, error) { return "", nil },
			})
		}},
		{"PromptSections", func(s *Spec) {
			s.Context.PromptSections = append(s.Context.PromptSections, PromptSection{Text: func(PromptScope) string { return "说明" }})
		}},
		{"PromptContexts", func(s *Spec) {
			s.Context.PromptContexts = append(s.Context.PromptContexts, PromptContext{Text: func(PromptScope) string { return "说明" }})
		}},
	}
	for _, tc := range cases {
		for _, mode := range []string{"无工具", "无原生接口", "完整工具流"} {
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				var client llm.Client = nativeModel()
				if mode == "无原生接口" {
					client = NewMockLLMClient()
				}
				spec := Spec{
					Client: client,
				}
				if mode == "完整工具流" {
					spec.Tools = []interfaces.Tool{NewMockTool("lookup", "合成查询")}
				}
				tc.configure(&spec)
				_, err := Build(context.Background(), allowBare(spec))
				if tc.name == "RequestHook" && mode == "无原生接口" {
					require.ErrorContains(t, err, tc.name)
				} else {
					require.NoError(t, err)
				}
			})
		}
	}
}

func TestBuildAllowsPlainRetryAndFinalValidation(t *testing.T) {
	checked := false
	model := &eventModel{MockLLMClient: NewMockLLMClient(), chunks: []*llm.StreamChunk{{Done: true, Content: "完成"}}}
	a, err := Build(context.Background(), Spec{Client: model, Loop: LoopConfig{Unbounded: true, MaxRequestRecoveries: 1}, Hooks: HooksConfig{RequestErrorHooks: []HookRule[RequestErrorHook]{{Spec: testSpec("recover", ""), Hook: RetryTransient(1, nil)}}}, Output: OutputConfig{OutputValidators: []OutputValidator{func(context.Context, *AgentOutput) error { checked = true; return nil }}}})
	require.NoError(t, err)
	out, err := a.AsRunnable().Invoke(context.Background(), "请求")
	require.NoError(t, err)
	require.Equal(t, "完成", out.Result)
	require.True(t, checked)
}
