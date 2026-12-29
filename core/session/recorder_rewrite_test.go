package session

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/constants"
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

// 日志含只覆盖前段的改写（宿主手写或导入）时，派生条目的序号不递增，再次改写仍须得到传入的对话。
func TestSyncAfterMidHistoryRewrite(t *testing.T) {
	texts := func(items ...string) []llm.Message {
		out := make([]llm.Message, len(items))
		for i, item := range items {
			out[i] = llm.UserMessage(item)
		}
		return out
	}
	for name, want := range map[string][]llm.Message{
		"改首条":  texts("改写", "三", "四", "五"),
		"改第二条": texts("摘要", "改写", "四", "五"),
		"改末条":  texts("摘要", "三", "四", "改写"),
		"删去中段": texts("摘要", "五"),
		"清空":   texts(),
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			r, _, err := OpenRecorder(ctx, NewMemoryStore(), "s")
			require.NoError(t, err)
			require.NoError(t, r.Sync(ctx, texts("一", "二", "三", "四"), nil, nil))
			ev, err := NewEvent(constants.SessionEventHistoryRewrite, RewriteData{Messages: []MessageData{{Message: llm.UserMessage("摘要")}}})
			require.NoError(t, err)
			ev.Surface = &Surface{Start: 1, End: 2}
			_, err = r.Append(ctx, ev)
			require.NoError(t, err)
			require.NoError(t, r.Sync(ctx, texts("摘要", "三", "四", "五"), nil, nil))

			require.NoError(t, r.Sync(ctx, want, nil, nil))
			require.NoError(t, Validate(r.Events()))
			got, err := DeriveMessages(r.Events())
			require.NoError(t, err)
			require.Equal(t, want, got)
		})
	}
}

// 日志里的提示词经过 JSON 编码；未改动的提示词不应因含非法 UTF-8 而每轮重复记录。
func TestSyncSystemInvalidUTF8IsRecordedOnce(t *testing.T) {
	ctx := context.Background()
	s := NewMemoryStore()
	for range 3 {
		r, _, err := OpenRecorder(ctx, s, "s")
		require.NoError(t, err)
		require.NoError(t, r.SyncSystem(ctx, "你是助手\xe4\xb8"))
		require.EqualValues(t, 1, r.Seq())
	}
}
