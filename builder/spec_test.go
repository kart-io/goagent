package builder

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/state"
)

func TestBuildSpecCollectsAllValidationProblems(t *testing.T) {
	t.Parallel()

	_, err := Build(context.Background(), Spec{
		Client: nil,
		State:  &state.UnifiedState{}, // 缺少 Mechanical/Workspace
		Retrieval: RetrievalConfig{
			MaxDocuments: -1,
		},
		Config: AgentConfig{
			MaxIterations: -2,
		},
	})
	require.Error(t, err)
	msg := err.Error()
	require.True(t, strings.Contains(msg, "LLM client is required"), "应包含客户端缺失错误: %s", msg)
	require.True(t, strings.Contains(msg, "retrieval limits must not be negative"), "应包含检索上限错误: %s", msg)
	require.True(t, strings.Contains(msg, "state must be created with state.NewUnifiedState"), "应包含状态初始化错误: %s", msg)
}
