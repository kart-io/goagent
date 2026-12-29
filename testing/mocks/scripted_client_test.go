package mocks

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/llm"
)

func drain(t *testing.T, ch <-chan *llm.StreamChunk) *llm.StreamChunk {
	t.Helper()
	var last *llm.StreamChunk
	for chunk := range ch {
		last = chunk
	}
	require.NotNil(t, last)
	require.True(t, last.Done)
	return last
}

func ask(text string) *llm.CompletionRequest {
	return &llm.CompletionRequest{Messages: []llm.Message{{Role: "user", Content: text}}}
}

func TestScriptedClientRepliesInOrderAndIsStrict(t *testing.T) {
	ctx := context.Background()
	c := NewScriptedClient(
		ScriptedRule{Name: "分流", Match: RequestContains("工单"), Reply: ScriptedReply{Text: "refund"}},
		ToolCallReply("调用", ToolCall("c1", "lookup", `{"task":"x"}`)),
	)
	ch, err := c.CompleteToolsStream(ctx, ask("工单：退款"), nil)
	require.NoError(t, err)
	last := drain(t, ch)
	require.Equal(t, "stop", last.FinishReason)
	require.Equal(t, "refund", last.Content)

	ch, err = c.CompleteStream(ctx, ask("继续"))
	require.NoError(t, err)
	last = drain(t, ch)
	require.Equal(t, "tool_calls", last.FinishReason)
	require.Equal(t, "c1", last.ToolCalls[0].ID)
	require.Equal(t, "lookup", last.ToolCalls[0].Function.Name)

	_, err = c.CompleteStream(ctx, ask("多余"))
	require.ErrorContains(t, err, "没有可用规则")
	require.Equal(t, 3, c.Calls())
	require.Equal(t, 1, c.Hits(0))
	require.Equal(t, 1, c.Hits(1))
	require.Zero(t, c.Remaining())
}

func TestScriptedClientRejectsMismatchedRequest(t *testing.T) {
	c := NewScriptedClient(ScriptedRule{Name: "需要订单号", Match: RequestContains("A1")})
	_, err := c.CompleteStream(context.Background(), ask("没有订单号"))
	require.ErrorContains(t, err, "需要订单号")
	require.Equal(t, 0, c.Hits(0))
	require.Equal(t, 1, c.Remaining())
}

func TestScriptedClientRespondAndDeepCopiedHistory(t *testing.T) {
	c := NewScriptedClient(ScriptedRule{Name: "回声", Respond: func(_ context.Context, req *llm.CompletionRequest) (ScriptedReply, error) {
		return ScriptedReply{Text: "收到：" + req.Messages[0].Content}, nil
	}})
	req := ask("你好")
	req.Messages[0].Images = []llm.ImagePart{{Ref: "发票照片"}}
	ch, err := c.CompleteStream(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, "收到：你好", drain(t, ch).Content)
	req.Messages[0].Content = "被改写"
	req.Messages[0].Images[0].Ref = "被改写"
	history := c.Requests()
	require.Equal(t, "你好", history[0].Messages[0].Content)
	require.Equal(t, "发票照片", history[0].Messages[0].Images[0].Ref)
	history[0].Messages[0].Content = "再次改写"
	require.Equal(t, "你好", c.Requests()[0].Messages[0].Content)
}

func TestScriptedClientRespondCanBlockUntilCanceled(t *testing.T) {
	started := make(chan struct{})
	c := NewScriptedClient(ScriptedRule{Name: "挂起", Respond: func(ctx context.Context, _ *llm.CompletionRequest) (ScriptedReply, error) {
		close(started)
		<-ctx.Done()
		return ScriptedReply{}, ctx.Err()
	}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := c.CompleteStream(ctx, ask("q"))
		done <- err
	}()
	<-started
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
}

// finishes 在独立 goroutine 中运行 fn，死锁时让用例失败而不是挂到整个测试超时。
func finishes(t *testing.T, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); fn() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("调用未返回，疑似死锁")
	}
}

func TestScriptedClientMatchCanReadClientState(t *testing.T) {
	var c *ScriptedClient
	c = NewScriptedClient(ScriptedRule{Name: "首问", Match: func(*llm.CompletionRequest) bool {
		return c.Calls() == 1 && c.Remaining() == 1 && c.Hits(0) == 0 && len(c.Requests()) == 1
	}, Reply: ScriptedReply{Text: "好"}})
	finishes(t, func() {
		_, err := c.CompleteStream(t.Context(), ask("首问"))
		require.NoError(t, err)
	})
	require.Equal(t, 1, c.Hits(0))
}

// 断言内 panic 或 FailNow 后客户端仍可用，真正的失败原因不会被死锁掩盖。
func TestScriptedClientStaysUsableAfterMatchPanics(t *testing.T) {
	first := true
	c := NewScriptedClient(ScriptedRule{Name: "首次越界", Match: func(req *llm.CompletionRequest) bool {
		if first {
			first = false
			return req.Messages[9].Content == ""
		}
		return true
	}, Reply: ScriptedReply{Text: "好"}})
	require.Panics(t, func() { _, _ = c.CompleteStream(t.Context(), ask("问题")) })
	finishes(t, func() {
		_, err := c.CompleteStream(t.Context(), ask("问题"))
		require.NoError(t, err)
	})
	require.Equal(t, 2, c.Calls())
	require.Equal(t, 1, c.Hits(0))
}

// 并发请求仍逐条消费规则，每条规则只用一次。
func TestScriptedClientConcurrentRequestsConsumeEachRuleOnce(t *testing.T) {
	const n = 20
	rules := make([]ScriptedRule, n)
	for i := range rules {
		rules[i] = ScriptedRule{Name: "并发", Match: RequestContains("订单"), Reply: ScriptedReply{Text: "好"}}
	}
	c := NewScriptedClient(rules...)
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			_, err := c.CompleteStream(t.Context(), ask("订单"))
			assert.NoError(t, err)
		})
	}
	wg.Wait()
	require.Zero(t, c.Remaining())
	for i := range rules {
		require.Equal(t, 1, c.Hits(i))
	}
}

// 每个块的 Content 都是到该块为止的累计全文。
func TestScriptedClientChunksCarryCumulativeContent(t *testing.T) {
	ch, err := NewScriptedClient(TextReply("答复", "你好")).CompleteStream(t.Context(), ask("问候"))
	require.NoError(t, err)
	count := 0
	for chunk := range ch {
		count++
		require.Equal(t, "你好", chunk.Content)
	}
	require.Equal(t, 2, count)
}
