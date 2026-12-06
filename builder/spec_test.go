package builder

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/state"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
)

func TestBuildSpecCollectsAllValidationProblems(t *testing.T) {
	t.Parallel()

	_, err := Build(context.Background(), Spec{
		Client: nil,
		State:  &state.UnifiedState{}, // 缺少 Mechanical/Workspace
		Retrieval: RetrievalConfig{
			MaxDocuments: -1,
		}, Loop: LoopConfig{MaxIterations: -2},
	})
	require.Error(t, err)
	msg := err.Error()
	require.True(t, strings.Contains(msg, "LLM client is required"), "应包含客户端缺失错误: %s", msg)
	require.True(t, strings.Contains(msg, "retrieval limits must not be negative"), "应包含检索上限错误: %s", msg)
	require.True(t, strings.Contains(msg, "state must be created with state.NewUnifiedState"), "应包含状态初始化错误: %s", msg)
}

type fixedClockScope struct{ clock interfaces.Clock }

func (s fixedClockScope) Clock() interfaces.Clock { return s.clock }

func TestBuildGeneratesDistinctSessionIDsUnderFixedClock(t *testing.T) {
	t.Parallel()

	frozen := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ctx := execscope.With(context.Background(), fixedClockScope{clock: interfaces.ClockFunc(func() time.Time { return frozen })})
	seen := map[string]bool{}
	for range 3 {
		agent, err := Build(ctx, Spec{Client: NewMockLLMClient()})
		require.NoError(t, err)
		id, ok := strings.CutPrefix(agent.config.SessionID, "session-")
		require.True(t, ok, "默认 SessionID 应以 session- 开头: %s", agent.config.SessionID)
		_, err = uuid.Parse(id)
		require.NoError(t, err)
		require.False(t, seen[agent.config.SessionID], "固定时钟下生成了重复的 SessionID: %s", agent.config.SessionID)
		seen[agent.config.SessionID] = true
	}
}
