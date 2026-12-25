package builder

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder/contextpolicy"
	"github.com/kart-io/goagent/core/observe"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/testing/mocks"
)

// K-16：Builder 请求组装点通过 ContextConfig.RequestBudget 统一裁剪并记录 context_budget_trimmed 事件。
func TestBuilderRequestBudgetTrimsAndEmitsObserveEvent(t *testing.T) {
	rb, err := contextpolicy.NewRequestBudget(contextpolicy.RequestBudgetConfig{
		MaxTokens: 30,
		Estimate:  func(m llm.Message) int { return len([]rune(m.Content)) },
	})
	require.NoError(t, err)

	ltm := newMinimalLTM("t1", "u1")
	ltm.entries["topic"] = strings.Repeat("记", 40)

	model := mocks.NewScriptedClient(mocks.TextReply("答", "好的"))
	agent, err := Build(context.Background(), Spec{
		Client:       model,
		SystemPrompt: "简短系统提示",
		Identity:     IdentityConfig{SessionID: "s-budget"},
		Context: ContextConfig{
			SessionLog:     session.NewMemoryStore(),
			LongTermMemory: ltm,
			PromptContexts: []PromptContext{{
				Name: "extra",
				Text: func(PromptScope) string { return strings.Repeat("动", 40) },
			}},
			RequestBudget: rb,
		},
	})
	require.NoError(t, err)

	var events []observe.Event
	ctx := observe.WithObserver(context.Background(), observe.ObserverFunc(func(_ context.Context, e observe.Event) {
		events = append(events, e)
	}))

	out, err := agent.AsRunnable().Invoke(ctx, "topic")
	require.NoError(t, err)
	require.Equal(t, "好的", out.Result)

	reqs := model.Requests()
	require.Len(t, reqs, 1)
	total := 0
	for _, m := range reqs[0].Messages {
		total += len([]rune(m.Content))
		require.NotContains(t, m.Content, strings.Repeat("动", 10), "超限的 PromptContext 应被请求级预算裁掉")
		require.NotContains(t, m.Content, strings.Repeat("记", 10), "超限的长期记忆召回块应被请求级预算裁掉")
	}
	require.LessOrEqual(t, total, 30)

	var trimmedEvent bool
	for _, ev := range events {
		if ev.Type == "context_budget_trimmed" {
			trimmedEvent = true
		}
	}
	require.True(t, trimmedEvent, "触发请求级上下文裁剪时应发出 context_budget_trimmed 事件")
}
