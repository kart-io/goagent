package builder

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/llm"
)

func TestBuilderRunnableUsesEventExecution(t *testing.T) {
	model := &eventModel{MockLLMClient: NewMockLLMClient(), chunks: []*llm.StreamChunk{{Delta: "答案"}, {Done: true, Usage: &llm.Usage{TotalTokens: 3}}}}
	a, err := Build(context.Background(), Spec{Loop: LoopConfig{Unbounded: true}, Client: model})
	require.NoError(t, err)
	r := a.AsRunnable()
	var _ core.Runnable[any, *AgentOutput] = r
	output, err := r.Invoke(context.Background(), "问题")
	require.NoError(t, err)
	require.Equal(t, "答案", output.Result)
	require.Equal(t, 3, output.TokenUsage.TotalTokens)
	stream, err := r.Stream(context.Background(), "问题")
	require.NoError(t, err)
	var final *AgentOutput
	var text string
	for c := range stream {
		require.NoError(t, c.Error)
		if c.Event != nil {
			text += c.Event.Delta
		}
		if c.Done {
			final = c.Data
		}
	}
	require.NotNil(t, final)
	require.Equal(t, output.Result, final.Result)
	require.Equal(t, "答案", text)
}

func TestBuilderRunnableErrorsAndSharedGate(t *testing.T) {
	model := &eventModel{MockLLMClient: NewMockLLMClient(), chunks: []*llm.StreamChunk{{Delta: "未完成"}}}
	a, err := Build(context.Background(), Spec{Loop: LoopConfig{Unbounded: true}, Client: model})
	require.NoError(t, err)
	_, err = a.AsRunnable().Invoke(context.Background(), "问题")
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	a.executionGate <- struct{}{}
	_, err = a.AsRunnable().Invoke(context.Background(), "忙时拒绝")
	require.Error(t, err)
	require.Equal(t, agentErrors.KindConflict, agentErrors.KindOf(err), "%v", err)
	<-a.executionGate
	model.chunks = []*llm.StreamChunk{{Delta: "正常", Done: true}}
	_, err = a.AsRunnable().Invoke(context.Background(), "重试")
	require.NoError(t, err)
	model.chunks = []*llm.StreamChunk{{Error: errors.New("上游失败")}}
	_, err = a.AsRunnable().Invoke(context.Background(), "问题")
	require.ErrorContains(t, err, "上游失败")
}
