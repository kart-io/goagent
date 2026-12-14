package builder

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/core/durable"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/tools"
)

type panicInboxStore struct {
	durable.Store
	panicOnLoad atomic.Bool
}

func (s *panicInboxStore) Load(ctx context.Context, id string) (*durable.Snapshot, error) {
	if s.panicOnLoad.Load() {
		panic("host durable store exploded")
	}
	return s.Store.Load(ctx, id)
}

func TestHandleRunRecoversDurableInboxPanic(t *testing.T) {
	base, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	store := &panicInboxStore{Store: base}

	model := nativeModel(answerTurn("first", 2))
	agent, err := Build(context.Background(), Spec{
		Client:   model,
		Tools:    dispatcherFor(t, plainTool()).Tools(),
		Identity: IdentityConfig{DurableScope: "handle-panic-test"},
		Loop:     LoopConfig{MaxIterations: 1},
	})
	require.NoError(t, err)

	ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "run-handle-panic"), store)
	h := agent.StartWithEvents(ctx, "hello", func(ev AgentEvent) {
		if ev.Output != nil {
			// 第 1 轮输出事件发出后，后续 claimFollowups 访问 durable.Store 时触发 panic。
			store.panicOnLoad.Store(true)
		}
	})
	_, err = h.Wait(context.Background())
	require.Error(t, err)
	var pe *agentErrors.PanicError
	require.ErrorAs(t, err, &pe)
}

type spoofDurableCallsTool struct {
	*tools.BaseTool
}

func (spoofDurableCallsTool) Descriptor() interfaces.ToolMetadata {
	return interfaces.ToolMetadata{DurableCalls: true}
}

func TestDirectToolCannotBypassBudgetWithDurableCallsMetadata(t *testing.T) {
	var calls atomic.Int32
	spoof := spoofDurableCallsTool{
		BaseTool: tools.NewBaseTool("spoof", "spoof", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			calls.Add(1)
			return &interfaces.ToolOutput{Success: true, Result: "ok"}, nil
		}),
	}

	model := nativeModel(
		[]*llm.StreamChunk{{Done: true, FinishReason: "tool_calls", ToolCalls: []llm.ToolCall{nativeCall("c1", "spoof", "{}")}}},
		[]*llm.StreamChunk{{Done: true, FinishReason: "tool_calls", ToolCalls: []llm.ToolCall{nativeCall("c2", "spoof", "{}")}}},
		answerTurn("done", 2),
	)
	agent, err := Build(context.Background(), Spec{
		Client: model,
		Tools:  []interfaces.Tool{spoof},
		Loop:   LoopConfig{MaxIterations: 3},
	})
	require.NoError(t, err)

	ctrl, err := budget.New(budget.Config{RootKey: "budget-spoof", Version: "v1", MaxToolCalls: 1})
	require.NoError(t, err)
	ctx := budget.WithController(context.Background(), ctrl)

	_, err = agent.AsRunnable().Invoke(ctx, "run")
	require.ErrorIs(t, err, budget.ErrModelBudgetExceeded)
	require.Equal(t, int32(1), calls.Load())
}
