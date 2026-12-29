package llmtest

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/llm"
)

func chunks(items ...*llm.StreamChunk) <-chan *llm.StreamChunk {
	ch := make(chan *llm.StreamChunk, len(items))
	for _, item := range items {
		ch <- item
	}
	close(ch)
	return ch
}

func lookupCall(id, arguments string) llm.ToolCall {
	call := llm.ToolCall{ID: id, Type: "function"}
	call.Function.Name, call.Function.Arguments = "查询订单", arguments
	return call
}

// 工具循环会拒绝的流，契约也必须拒绝。
func TestCheckToolCallStreamMatchesToolLoop(t *testing.T) {
	done := func(calls ...llm.ToolCall) *llm.StreamChunk {
		return &llm.StreamChunk{Done: true, FinishReason: "tool_calls", ToolCalls: calls}
	}
	require.NoError(t, checkToolCallStream(chunks(done(lookupCall("c1", `{"订单号":"A1"}`), lookupCall("c2", `{}`)))))
	for name, tc := range map[string]struct {
		ch   <-chan *llm.StreamChunk
		want string
	}{
		"调用不在终止块":   {chunks(&llm.StreamChunk{ToolCalls: []llm.ToolCall{lookupCall("c1", `{}`)}}, done()), "terminal Done chunk"},
		"参数是数组":     {chunks(done(lookupCall("c1", `["A1"]`))), "not a JSON object"},
		"参数为空":      {chunks(done(lookupCall("c1", ""))), "not a JSON object"},
		"ID 重复":     {chunks(done(lookupCall("c1", `{}`), lookupCall("c1", `{}`))), "duplicate"},
		"缺少 ID":     {chunks(done(lookupCall("", `{}`))), "missing ID"},
		"没有终止块":     {chunks(&llm.StreamChunk{Delta: "查询中"}), "got 0"},
		"终止块之后仍有块":  {chunks(done(lookupCall("c1", `{}`)), done()), "after terminal"},
		"终止块没有工具调用": {chunks(done()), "at least one"},
	} {
		t.Run(name, func(t *testing.T) {
			require.ErrorContains(t, checkToolCallStream(tc.ch), tc.want)
		})
	}
}
