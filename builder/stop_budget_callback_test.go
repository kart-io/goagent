package builder_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/testing/mocks"
	"github.com/kart-io/goagent/tools"
)

func makeToolCall(id, name, args string) llm.ToolCall {
	tc := llm.ToolCall{ID: id, Type: "function"}
	tc.Function.Name = name
	tc.Function.Arguments = args
	return tc
}

func TestToolErrorFeedbackDoesNotSwallowPreStop(t *testing.T) {
	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(tools.NewFunctionTool("danger", "danger op", `{"type":"object"}`,
		func(context.Context, map[string]any) (any, error) {
			return "should-not-run", nil
		})))
	pipeline := &tools.Pipeline{
		Pre: []tools.PreRule{{
			Spec: tools.HookSpec{Name: "hard-stop"},
			Hook: func(context.Context, *tools.Call) (tools.PreDecision, error) {
				return tools.PreDecision{Kind: tools.PreStop, Feedback: "policy emergency stop"}, nil
			},
		}},
	}
	disp, err := tools.NewDispatcher(reg, tools.DispatchConfig{Pipeline: pipeline})
	require.NoError(t, err)

	client := mocks.NewScriptedClient(
		mocks.ToolCallReply("call-danger", makeToolCall("call-1", "danger", `{}`)),
		mocks.TextReply("should-not-continue", "continued after stop"),
	)
	agent, err := builder.Build(context.Background(), builder.Spec{
		Client:     client,
		Dispatcher: disp,
		Loop: builder.LoopConfig{
			MaxIterations:     3,
			ToolErrorFeedback: true,
		},
	})
	require.NoError(t, err)

	_, err = agent.AsRunnable().Invoke(context.Background(), "run danger")
	var stopErr *tools.StopError
	require.ErrorAs(t, err, &stopErr, "PreStop 不得被 ToolErrorFeedback 吞噬")
}

func TestRawToolsEnforceMaxToolCallsBudget(t *testing.T) {
	var invoked int
	raw := tools.NewFunctionTool("ping", "ping", `{"type":"object"}`,
		func(context.Context, map[string]any) (any, error) {
			invoked++
			return "pong", nil
		})
	client := mocks.NewScriptedClient(
		mocks.ToolCallReply("t1", makeToolCall("c1", "ping", `{}`)),
		mocks.ToolCallReply("t2", makeToolCall("c2", "ping", `{}`)),
		mocks.TextReply("done", "ok"),
	)
	agent, err := builder.Build(context.Background(), builder.Spec{
		Client:        client,
		Tools:         []interfaces.Tool{raw},
		ToolOverrides: map[string]tools.MetadataOverride{raw.Name(): {ReadOnly: true, Danger: interfaces.DangerLow}},
		Loop:          builder.LoopConfig{MaxIterations: 5},
	})
	require.NoError(t, err)

	ctrl, err := budget.New(budget.Config{RootKey: "raw-tool-budget", Version: "v1", MaxToolCalls: 1})
	require.NoError(t, err)
	ctx := budget.WithController(context.Background(), ctrl)

	_, err = agent.AsRunnable().Invoke(ctx, "call twice")
	require.Error(t, err)
	require.True(t, budget.IsBudgetStop(err), "直连工具超出 MaxToolCalls 时应触发预算停止，实际错误: %v", err)
	require.Equal(t, 1, invoked)
}

func TestStartWithEventsDeliversStreamAndRecoversCallbackPanic(t *testing.T) {
	raw := tools.NewFunctionTool("echo", "echo", `{"type":"object"}`,
		func(context.Context, map[string]any) (any, error) { return "ok", nil })

	t.Run("receives events", func(t *testing.T) {
		client := mocks.NewScriptedClient(mocks.TextReply("hi", "hello events"))
		agent, err := builder.Build(context.Background(), builder.Spec{
			Client:        client,
			Tools:         []interfaces.Tool{raw},
			ToolOverrides: map[string]tools.MetadataOverride{raw.Name(): {ReadOnly: true, Danger: interfaces.DangerLow}},
			Loop:          builder.LoopConfig{MaxIterations: 3},
		})
		require.NoError(t, err)

		var sawText string
		h := agent.StartWithEvents(context.Background(), "say hi", func(ev builder.AgentEvent) {
			if ev.Type == "text" {
				sawText += ev.Delta
			}
		})
		out, err := h.Wait(context.Background())
		require.NoError(t, err)
		require.Equal(t, "hello events", out.Result)
		require.Equal(t, "hello events", sawText)
	})

	t.Run("recovers callback panic", func(t *testing.T) {
		client := mocks.NewScriptedClient(mocks.TextReply("hi", "boom"))
		agent, err := builder.Build(context.Background(), builder.Spec{
			Client:        client,
			Tools:         []interfaces.Tool{raw},
			ToolOverrides: map[string]tools.MetadataOverride{raw.Name(): {ReadOnly: true, Danger: interfaces.DangerLow}},
			Loop:          builder.LoopConfig{MaxIterations: 3},
		})
		require.NoError(t, err)

		h := agent.StartWithEvents(context.Background(), "say hi", func(builder.AgentEvent) {
			panic("callback exploded")
		})
		_, err = h.Wait(context.Background())
		require.Error(t, err)
		require.Contains(t, err.Error(), "panic")
	})
}
