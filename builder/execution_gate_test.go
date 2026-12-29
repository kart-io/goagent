package builder

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/middleware"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
)

func TestAllExecutionEntriesShareSessionGate(t *testing.T) {
	for _, entry := range []string{"events", "runnable"} {
		t.Run(entry, func(t *testing.T) {
			model := &eventModel{MockLLMClient: NewMockLLMClient("sync"), chunks: []*llm.StreamChunk{{Delta: "stream"}, {Done: true}}}
			agent, err := Build(context.Background(), Spec{Client: model, Loop: LoopConfig{Timeout: 20 * time.Millisecond}})
			require.NoError(t, err)
			invoke := func() error {
				switch entry {
				case "events":
					events, err := agent.ExecuteStream(context.Background(), "question")
					if err != nil {
						return err
					}
					for e := range events {
						if e.Error != nil {
							return e.Error
						}
					}
					return nil
				default:
					_, err := agent.AsRunnable().Invoke(context.Background(), "question")
					return err
				}
			}
			agent.executionGate <- struct{}{}
			err = invoke()
			require.Error(t, err)
			require.Equal(t, agentErrors.KindConflict, agentErrors.KindOf(err), "忙时必须立即报冲突，不排队等待超时：%v", err)
			require.Nil(t, model.request, "忙时拒绝不能调用模型")
			<-agent.executionGate
			agent.config.Timeout = time.Second
			require.NoError(t, invoke(), "忙时拒绝不能消耗下一轮的执行许可")
		})
	}
}

// stallOnceModel 首次请求一直阻塞到取消，之后的请求直接回答。
type stallOnceModel struct {
	*eventModel
	calls atomic.Int32
}

func (m *stallOnceModel) CompleteStream(ctx context.Context, r *llm.CompletionRequest) (<-chan *llm.StreamChunk, error) {
	if m.calls.Add(1) == 1 {
		return m.eventModel.CompleteStream(ctx, r)
	}
	return m.MockLLMClient.CompleteStream(ctx, r)
}

func TestDirectEventStreamBlocksOtherSessionEntriesUntilCanceled(t *testing.T) {
	model := &stallOnceModel{eventModel: &eventModel{MockLLMClient: NewMockLLMClient("sync"), stall: true, started: make(chan struct{})}}
	agent, err := Build(context.Background(), Spec{Loop: LoopConfig{Unbounded: true}, Client: model})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events, err := agent.ExecuteStream(ctx, "first")
	require.NoError(t, err)
	select {
	case <-model.started:
	case <-time.After(time.Second):
		t.Fatal("stream did not start")
	}
	_, err = agent.AsRunnable().Invoke(context.Background(), "second")
	require.Error(t, err)
	require.Equal(t, agentErrors.KindConflict, agentErrors.KindOf(err), "%v", err)
	cancel()
	for range events {
	}
	_, err = agent.AsRunnable().Invoke(context.Background(), "after cancellation")
	require.NoError(t, err)
}

func TestAsRunnableUsesNativeDirectPipeline(t *testing.T) {
	model := nativeModel([]*llm.StreamChunk{{Done: true, FinishReason: "tool_calls", ToolCalls: []llm.ToolCall{nativeCall("id", "lookup", "{}")}, Usage: &llm.Usage{TotalTokens: 3}}})
	tool := &countingEventTool{MockTool: NewMockTool("lookup", "original")}
	agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: []interfaces.Tool{tool}, Loop: LoopConfig{MaxIterations: 1, ReturnDirectTools: []string{"lookup"}}}))
	require.NoError(t, err)
	agent.chain.Use(endingMiddleware{middleware.NewBaseMiddleware("test")})
	out, err := agent.AsRunnable().Invoke(context.Background(), "question")
	require.NoError(t, err)
	require.Equal(t, "original", out.Result)
	require.Equal(t, "tool", out.Metadata["answer_source"])
	require.Equal(t, true, out.Metadata["after"])
	require.Equal(t, 1, out.Metadata["model_calls"])
	require.Equal(t, 1, tool.calls)
}

// 收到终态事件时执行权已经释放，立即发起下一次执行不会报忙。
func TestExecutionGateReleasedBeforeTerminalEvent(t *testing.T) {
	for _, reply := range []step{answer("你好"), failing(errors.New("上游拒绝"))} {
		conflicts := 0
		for range 300 {
			a, err := Build(context.Background(), Spec{Client: newScriptModel(reply, answer("再见"))})
			require.NoError(t, err)
			events, err := a.ExecuteStream(context.Background(), "你好")
			require.NoError(t, err)
			for e := range events {
				if e.Type == "done" || e.Type == "error" {
					break
				}
			}
			next, err := a.ExecuteStream(context.Background(), "再见")
			if err != nil {
				conflicts++
				continue
			}
			for range next {
			}
		}
		require.Zero(t, conflicts)
	}
}
