package builder

import (
	"context"
	"errors"
	"math"
	"testing"

	"github.com/stretchr/testify/require"

	budgetpkg "github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/tools"
)

func failingTool(err error, calls *int) interfaces.Tool {
	return tools.NewBaseTool("flaky", "可能失败", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		*calls++
		if *calls == 1 {
			return nil, err
		}
		return &interfaces.ToolOutput{Success: true, Result: "ok"}, nil
	})
}

func feedbackTurns(call llm.ToolCall) [][]*llm.StreamChunk {
	return [][]*llm.StreamChunk{
		{{Done: true, FinishReason: "tool_calls", ToolCalls: []llm.ToolCall{call}}},
		{{Delta: "已处理"}, {Done: true, FinishReason: "stop"}},
	}
}

func lastToolMessage(t *testing.T, model *nativeEventModel) string {
	t.Helper()
	require.Len(t, model.requests, 2)
	msgs := model.requests[1].Messages
	last := msgs[len(msgs)-1]
	require.Equal(t, "tool", last.Role)
	return last.Content
}

func TestToolErrorFeedbackDisabledByDefault(t *testing.T) {
	calls := 0
	model := nativeModel(feedbackTurns(nativeCall("c1", "flaky", `{}`))...)
	agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: []interfaces.Tool{failingTool(errors.New("磁盘已满"), &calls)}, Loop: LoopConfig{MaxIterations: 3}}))
	require.NoError(t, err)
	_, err = agent.AsRunnable().Invoke(context.Background(), "go")
	require.ErrorContains(t, err, "磁盘已满")
}

func TestToolErrorFeedbackReturnsExecutionError(t *testing.T) {
	calls := 0
	model := nativeModel(feedbackTurns(nativeCall("c1", "flaky", `{}`))...)
	agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: []interfaces.Tool{failingTool(errors.New("磁盘已满"), &calls)}, Loop: LoopConfig{ToolErrorFeedback: true, MaxIterations: 3}}))
	require.NoError(t, err)
	out, err := agent.AsRunnable().Invoke(context.Background(), "go")
	require.NoError(t, err)
	require.Equal(t, "已处理", out.Result)
	require.JSONEq(t, `{"error":"rejected","message":"工具执行失败（internal）：internal error"}`, lastToolMessage(t, model), "未分类故障不把原文交给模型")
}

func TestToolErrorFeedbackUnofferedTool(t *testing.T) {
	calls := 0
	model := nativeModel(feedbackTurns(nativeCall("c1", "nope", `{}`))...)
	agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: []interfaces.Tool{failingTool(nil, &calls)}, Loop: LoopConfig{ToolErrorFeedback: true, MaxIterations: 3}}))
	require.NoError(t, err)
	_, err = agent.AsRunnable().Invoke(context.Background(), "go")
	require.NoError(t, err)
	msg := lastToolMessage(t, model)
	require.Contains(t, msg, "nope")
	require.Contains(t, msg, "flaky", "列出可用工具")
	require.Zero(t, calls)
}

func TestToolErrorFeedbackInvalidArguments(t *testing.T) {
	calls := 0
	model := nativeModel(feedbackTurns(nativeCall("c1", "flaky", `{"a":`))...)
	agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: []interfaces.Tool{failingTool(nil, &calls)}, Loop: LoopConfig{ToolErrorFeedback: true, MaxIterations: 3}}))
	require.NoError(t, err)
	_, err = agent.AsRunnable().Invoke(context.Background(), "go")
	require.NoError(t, err)
	require.Contains(t, lastToolMessage(t, model), "JSON")
	require.Zero(t, calls)
}

func TestToolErrorFeedbackKeepsFatalErrors(t *testing.T) {
	for name, fatal := range map[string]error{
		"budget":  budgetpkg.ErrModelBudgetExceeded,
		"lineage": budgetpkg.ErrLineageBudgetExceeded,
		"pool":    budgetpkg.ErrPoolBudgetExceeded,
		"frozen":  budgetpkg.ErrBudgetFrozen,
	} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			model := nativeModel(feedbackTurns(nativeCall("c1", "flaky", `{}`))...)
			agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: []interfaces.Tool{failingTool(fatal, &calls)}, Loop: LoopConfig{ToolErrorFeedback: true, MaxIterations: 3}}))
			require.NoError(t, err)
			_, err = agent.AsRunnable().Invoke(context.Background(), "go")
			require.ErrorIs(t, err, fatal)
		})
	}
}

func TestToolErrorFeedbackKeepsPanic(t *testing.T) {
	model := nativeModel(feedbackTurns(nativeCall("c1", "boom", `{}`))...)
	boom := tools.NewBaseTool("boom", "panic", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		panic("bug")
	})
	agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: []interfaces.Tool{boom}, Loop: LoopConfig{ToolErrorFeedback: true, MaxIterations: 3}}))
	require.NoError(t, err)
	_, err = agent.AsRunnable().Invoke(context.Background(), "go")
	require.Error(t, err)
}

func TestToolErrorFeedbackDurableExecutionErrorStillFails(t *testing.T) {
	ctx := journalContextForTest(t)
	calls := 0
	model := nativeModel(feedbackTurns(nativeCall("c1", "flaky", `{}`))...)
	agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: dispatched(t, failingTool(errors.New("磁盘已满"), &calls)), Identity: IdentityConfig{DurableScope: "fb"}, Loop: LoopConfig{ToolErrorFeedback: true, MaxIterations: 3}}))
	require.NoError(t, err)
	_, err = agent.AsRunnable().Invoke(ctx, "go")
	require.ErrorContains(t, err, "磁盘已满", "持久运行无法记录失败结果，保持中止")
}

func TestToolErrorFeedbackDurableUnofferedToolReplays(t *testing.T) {
	ctx := journalContextForTest(t)
	calls := 0
	model := nativeModel(feedbackTurns(nativeCall("c1", "nope", `{}`))...)
	agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: dispatched(t, failingTool(nil, &calls)), Identity: IdentityConfig{DurableScope: "fb"}, Loop: LoopConfig{ToolErrorFeedback: true, MaxIterations: 3}}))
	require.NoError(t, err)
	out, err := agent.AsRunnable().Invoke(ctx, "go")
	require.NoError(t, err)

	model.requests, model.turns = nil, nil
	again, err := agent.AsRunnable().Invoke(ctx, "go")
	require.NoError(t, err)
	require.Equal(t, out.Result, again.Result)
	require.Empty(t, model.requests)
}

func TestToolErrorFeedbackParallel(t *testing.T) {
	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(concurrentBase{tools.NewBaseTool("bad", "失败", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		return nil, errors.New("连接被拒绝")
	})}))
	require.NoError(t, reg.Register(concurrentBase{tools.NewBaseTool("good", "成功", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		return &interfaces.ToolOutput{Success: true, Result: "fine"}, nil
	})}))
	d, err := tools.NewDispatcher(reg, tools.DispatchConfig{})
	require.NoError(t, err)
	model := nativeModel(
		[]*llm.StreamChunk{{Done: true, FinishReason: "tool_calls", ToolCalls: []llm.ToolCall{nativeCall("c1", "bad", `{}`), nativeCall("c2", "good", `{}`)}}},
		[]*llm.StreamChunk{{Delta: "完成"}, {Done: true, FinishReason: "stop"}},
	)
	agent, err := Build(context.Background(), Spec{Client: model, Tools: d.Tools(), Loop: LoopConfig{ParallelToolCalls: 2, ToolErrorFeedback: true, MaxIterations: 3}})
	require.NoError(t, err)
	_, err = agent.AsRunnable().Invoke(context.Background(), "go")
	require.NoError(t, err)
	msgs := model.requests[1].Messages
	require.JSONEq(t, `{"error":"rejected","message":"工具执行失败（internal）：internal error"}`, msgs[len(msgs)-2].Content)
	require.Contains(t, msgs[len(msgs)-1].Content, "fine")
}

// 结果无法编码时工具已经执行：开启反馈则告知模型，不中止运行，也不诱导重跑。
func TestToolErrorFeedbackUnencodableResult(t *testing.T) {
	for _, direct := range []bool{false, true} {
		ratio := tools.NewBaseTool("ratio", "计算转化率", `{"type":"object","properties":{}}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			return &interfaces.ToolOutput{Success: true, Result: math.NaN()}, nil
		})
		loop := LoopConfig{ToolErrorFeedback: true, MaxIterations: 3}
		if direct {
			loop.ReturnDirectTools = []string{"ratio"}
		}
		model := nativeModel(toolTurn("c1", "ratio", "{}"), textTurn("转化率暂时无法计算"))
		agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: []interfaces.Tool{ratio}, Loop: loop}))
		require.NoError(t, err)
		out, err := agent.AsRunnable().Invoke(context.Background(), "计算转化率")
		require.NoError(t, err)
		require.Equal(t, "转化率暂时无法计算", out.Result)

		loop.ToolErrorFeedback = false
		agent, err = Build(context.Background(), allowBare(Spec{Client: nativeModel(toolTurn("c1", "ratio", "{}"), textTurn("完成")), Tools: []interfaces.Tool{ratio}, Loop: loop}))
		require.NoError(t, err)
		_, err = agent.AsRunnable().Invoke(context.Background(), "计算转化率")
		require.Error(t, err)
	}
}
