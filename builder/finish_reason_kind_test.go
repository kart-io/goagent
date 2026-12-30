package builder

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/constants"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
)

// 提供方以 content_filter 结束是内容策略拦截，调用方应看到业务拒绝；length 是输出被截断，仍属内部错误。
func TestUnfinishedModelOutputKind(t *testing.T) {
	tests := []struct {
		finish string
		kind   agentErrors.Kind
		public string
	}{
		{constants.FinishReasonContentFilter, agentErrors.KindRejected, "模型输出被内容策略拦截：content_filter"},
		{constants.FinishReasonLength, agentErrors.KindInternal, "internal error"},
		{constants.FinishReasonInsufficientResource, agentErrors.KindInternal, "internal error"},
		{constants.FinishReasonAborted, agentErrors.KindInternal, "internal error"},
	}
	for _, tt := range tests {
		t.Run(tt.finish, func(t *testing.T) {
			stop := step{run: func(_ context.Context, send func(*llm.StreamChunk) bool) {
				send(&llm.StreamChunk{Delta: "部分", Done: true, FinishReason: tt.finish})
			}}
			agent, err := Build(context.Background(), allowBare(Spec{Loop: LoopConfig{Unbounded: true}, Client: newScriptModel(stop), Tools: []interfaces.Tool{plainTool()}}))
			require.NoError(t, err)
			_, err = agent.AsRunnable().Invoke(context.Background(), "q")
			require.Equal(t, tt.kind, agentErrors.KindOf(err))
			require.False(t, agentErrors.IsRetryable(err))
			require.Equal(t, tt.kind.DefaultFault(), agentErrors.IsFault(err))
			require.Equal(t, tt.public, agentErrors.PublicMessage(err))
		})
	}
}
