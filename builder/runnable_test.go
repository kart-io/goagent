package builder

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/middleware"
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

// 执行已经完成后才取消时，AsRunnable 仍返回输出；取消早于完成时仍返回取消错误。
func TestBuilderRunnableKeepsOutputOnLateCancel(t *testing.T) {
	run := func(ctx context.Context, m middleware.Middleware, stream bool) (*AgentOutput, error) {
		model := &eventModel{MockLLMClient: NewMockLLMClient(), chunks: []*llm.StreamChunk{{Delta: "退款已受理"}, {Done: true, Usage: &llm.Usage{TotalTokens: 3}}}}
		a, err := Build(context.Background(), Spec{Loop: LoopConfig{Unbounded: true}, Middleware: []middleware.Middleware{m}, Client: model})
		require.NoError(t, err)
		if !stream {
			return a.AsRunnable().Invoke(ctx, "申请退款")
		}
		chunks, err := a.AsRunnable().Stream(ctx, "申请退款")
		require.NoError(t, err)
		var last core.StreamChunk[*AgentOutput]
		for chunk := range chunks {
			last = chunk
		}
		require.True(t, last.Done)
		return last.Data, last.Error
	}
	for name, stream := range map[string]bool{"Invoke": false, "Stream": true} {
		t.Run(name, func(t *testing.T) {
			for range 20 { // 事件通道与取消同时就绪时由 select 随机选择
				ctx, cancel := context.WithCancel(context.Background())
				out, err := run(ctx, middleware.NewMiddlewareFunc("收尾后取消", nil, func(_ context.Context, r *middleware.MiddlewareResponse) (*middleware.MiddlewareResponse, error) {
					cancel()
					return r, nil
				}, nil), stream)
				require.NoError(t, err)
				require.Equal(t, "退款已受理", out.Result)

				ctx, cancel = context.WithCancel(context.Background())
				_, err = run(ctx, middleware.NewMiddlewareFunc("执行前取消", func(_ context.Context, r *middleware.MiddlewareRequest) (*middleware.MiddlewareRequest, error) {
					cancel()
					return r, nil
				}, nil, nil), stream)
				require.ErrorIs(t, err, context.Canceled)
			}
		})
	}
}
