package memory

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/constants"
	agentErrors "github.com/kart-io/goagent/errors"
)

// 记忆模型的回复被内容策略拦截是业务拒绝，不提示调大 MaxTokens；长度截断仍是内部错误。
func TestChatJSONUnfinishedReplyKind(t *testing.T) {
	tests := []struct {
		finish   string
		kind     agentErrors.Kind
		maxToken bool
	}{
		{constants.FinishReasonContentFilter, agentErrors.KindRejected, false},
		{constants.FinishReasonLength, agentErrors.KindInternal, true},
	}
	for _, tt := range tests {
		t.Run(tt.finish, func(t *testing.T) {
			m := newMemory(t, Config{Model: &scriptedModel{finish: tt.finish, reply: func(string, string) (string, error) { return `{"memories":[`, nil }}})
			var out map[string]any
			err := m.chatJSON(context.Background(), "s", "u", &out)
			require.Equal(t, tt.kind, agentErrors.KindOf(err))
			require.False(t, agentErrors.IsRetryable(err))
			require.Equal(t, tt.maxToken, strings.Contains(err.Error(), "MaxTokens"))
		})
	}
}
