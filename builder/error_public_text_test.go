package builder

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/tools"
)

func TestToolErrorFeedbackPublicText(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"非故障交出公开文本", agentErrors.Wrap(errors.New("token=abc"), agentErrors.KindNotFound, "订单不存在"), "工具执行失败（not_found）：订单不存在"},
		{"可重试故障只给 Kind 与重试提示", agentErrors.Wrap(errors.New("dial 10.0.0.1"), agentErrors.KindUnavailable, "连接 10.0.0.1 失败"), "工具执行失败（unavailable，可重试）：internal error"},
		{"公开文本等于 Kind 时不重复", agentErrors.New(agentErrors.KindNotFound, ""), "工具执行失败（not_found）"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			model := nativeModel(feedbackTurns(nativeCall("c1", "flaky", `{}`))...)
			agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: []interfaces.Tool{failingTool(tt.err, &calls)}, Loop: LoopConfig{ToolErrorFeedback: true, MaxIterations: 3}}))
			require.NoError(t, err)
			_, err = agent.AsRunnable().Invoke(context.Background(), "go")
			require.NoError(t, err)
			got := lastToolMessage(t, model)
			require.JSONEq(t, `{"error":"rejected","message":"`+tt.want+`"}`, got)
			require.NotContains(t, got, "10.0.0.1")
			require.NotContains(t, got, "token=")
		})
	}
}

func TestStreamErrorEventMessageIsPublic(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"故障只给通用文本", errors.New("dial 10.0.0.1 token=abc"), "internal error"},
		{"非故障给公开文本", agentErrors.Wrap(errors.New("token=abc"), agentErrors.KindNotFound, "订单不存在"), "订单不存在"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			failing := tools.NewBaseTool("lookup", "失败", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
				return nil, tt.err
			})
			model := nativeModel([]*llm.StreamChunk{{Done: true, FinishReason: "tool_calls", ToolCalls: []llm.ToolCall{nativeCall("c1", "lookup", `{}`)}}})
			a, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: []interfaces.Tool{failing}, Loop: LoopConfig{MaxIterations: 3}}))
			require.NoError(t, err)
			events, err := a.ExecuteStream(context.Background(), "q")
			require.NoError(t, err)
			e := collectErrorEvent(t, events)
			require.ErrorIs(t, e.Error, tt.err, "Error 字段保留原错误供宿主诊断")
			require.Equal(t, tt.want, e.Message)
		})
	}
}
