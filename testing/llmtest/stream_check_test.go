package llmtest

import (
	"context"
	"testing"
	"time"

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

// 生产方须在取消后自行退出，不能靠调用方继续读取才结束；取消前已进入缓冲的块不算违约。
func TestCheckCanceledStreamDetectsBlockedProducer(t *testing.T) {
	produce := func(ctx context.Context, buffer int, honorCancel bool) <-chan *llm.StreamChunk {
		ch := make(chan *llm.StreamChunk, buffer)
		go func() {
			defer close(ch)
			for _, text := range []string{"你", "好", "！"} {
				if !honorCancel {
					ch <- &llm.StreamChunk{Delta: text}
					continue
				}
				select {
				case ch <- &llm.StreamChunk{Delta: text}:
				case <-ctx.Done():
					return
				}
			}
		}()
		return ch
	}
	for _, buffer := range []int{0, 1} {
		ctx, cancel := context.WithCancel(t.Context())
		honored, ignored := produce(ctx, buffer, true), produce(ctx, buffer, false)
		cancel()
		require.NoError(t, checkCanceledStream(honored, 200*time.Millisecond, 3*time.Second))
		require.ErrorContains(t, checkCanceledStream(ignored, 0, 3*time.Second), "leaks")
	}
	never := make(chan *llm.StreamChunk)
	require.ErrorContains(t, checkCanceledStream(never, 0, time.Millisecond), "did not close")
}
