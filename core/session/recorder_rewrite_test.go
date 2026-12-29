package session

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/llm"
)

// 后一轮改写历史时只带本轮的工具信息，前一轮保留下来的工具结果仍记名称与成败。
func TestSyncRewriteKeepsEarlierToolMeta(t *testing.T) {
	ctx := context.Background()
	s := NewMemoryStore()
	r, _, err := OpenRecorder(ctx, s, "s")
	require.NoError(t, err)
	call := llm.ToolCall{ID: "c1", Type: "function"}
	call.Function.Name, call.Function.Arguments = "lookup", `{}`
	history := []llm.Message{llm.UserMessage("旧问题"), llm.UserMessage("查订单"), {Role: "assistant", ToolCalls: []llm.ToolCall{call}}, {Role: "tool", ToolCallID: "c1", Content: "订单不存在"}}
	require.NoError(t, r.Sync(ctx, history, map[string]ToolMeta{"c1": {Name: "lookup"}}, nil))

	r, _, err = OpenRecorder(ctx, s, "s")
	require.NoError(t, err)
	compacted := append([]llm.Message{llm.UserMessage("摘要")}, history[1:]...)
	require.NoError(t, r.Sync(ctx, compacted, map[string]ToolMeta{}, nil))
	traj, err := BuildTrajectory(r.Events())
	require.NoError(t, err)
	require.Equal(t, compacted, traj.Messages)
	require.Equal(t, []ToolStat{{Name: "lookup", Calls: 1, Failures: 1}}, traj.Stats)
}
