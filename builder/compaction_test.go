package builder

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder/contextpolicy"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/core/state"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
)

func callToolWith(id, name, args string) step {
	return step{run: func(_ context.Context, send func(*llm.StreamChunk) bool) {
		send(&llm.StreamChunk{Done: true, FinishReason: "tool_calls", ToolCalls: []llm.ToolCall{nativeCall(id, name, args)}})
	}}
}

// 跨轮次压缩：日志保留原文，下一轮的请求只含摘要；recall_history 能取回本会话被压缩的原文，取不到其他会话的。
func TestCompactionAcrossSessionTurnsAndRecall(t *testing.T) {
	ctx := context.Background()
	log := session.NewMemoryStore()
	c, err := contextpolicy.NewCompaction(contextpolicy.CompactionConfig{MaxTokens: 60, KeepTokens: 20, Estimate: func(m llm.Message) int { return len([]rune(m.Content)) }})
	require.NoError(t, err)
	recall, err := contextpolicy.NewRecallTool(log)
	require.NoError(t, err)
	model := newScriptModel(
		answer(strings.Repeat("答", 30)),
		answer("第二轮回答"),
		callToolWith("r1", "recall_history", `{"query":"秘密编号"}`), answer("编号是 42"),
		callToolWith("r2", "recall_history", `{"query":"秘密编号"}`), answer("没有记录"),
	)
	agent, err := Build(context.Background(), allowBare(Spec{Client: model, Compaction: c, Tools: []interfaces.Tool{recall}, Identity: IdentityConfig{SessionID: "s"}, Loop: LoopConfig{MaxIterations: 3}, Context: ContextConfig{SessionLog: log}}))
	require.NoError(t, err)

	_, err = agent.AsRunnable().Invoke(ctx, "秘密编号是 42，"+strings.Repeat("补", 30))
	require.NoError(t, err)
	_, err = agent.AsRunnable().Invoke(ctx, "第二个问题")
	require.NoError(t, err)
	second := model.request(1).Messages
	require.True(t, slicesContainSummary(second), "第二轮请求应含摘要")
	for _, m := range second {
		require.NotContains(t, m.Content, "秘密编号", "被压缩的原文不应再发给模型")
	}

	out, err := agent.AsRunnable().Invoke(ctx, "编号是多少")
	require.NoError(t, err)
	require.Equal(t, "编号是 42", out.Result)
	result := lastMessages(model.request(3), 1)[0]
	require.Equal(t, "tool", result.Role)
	require.Contains(t, result.Content, "秘密编号是 42")

	otherAgent, err := Build(context.Background(), allowBare(Spec{Client: model, Compaction: c, Tools: []interfaces.Tool{recall}, Identity: IdentityConfig{SessionID: "other"}, Loop: LoopConfig{MaxIterations: 3}, Context: ContextConfig{SessionLog: log}}))
	require.NoError(t, err)
	_, err = otherAgent.AsRunnable().Invoke(ctx, "编号是多少")
	require.NoError(t, err)
	other := lastMessages(model.request(5), 1)[0]
	require.NotContains(t, other.Content, "秘密编号", "不能读到其他会话的原文")

	events, err := log.Read(ctx, "s", 0)
	require.NoError(t, err)
	archived, err := session.Archived(events)
	require.NoError(t, err)
	require.NotEmpty(t, archived, "原文仍在日志中")
}

// 压缩只改写发给模型的对话，不触碰机械状态：被压缩轮次里工具写入的单元在下一轮原样可用。
func TestCompactionKeepsMechanicalState(t *testing.T) {
	ctx := context.Background()
	c, err := contextpolicy.NewCompaction(contextpolicy.CompactionConfig{MaxTokens: 60, KeepTokens: 20, Estimate: func(m llm.Message) int { return len([]rune(m.Content)) }})
	require.NoError(t, err)
	orderRef := state.CellRef{Scope: "tenant-1", Key: "order_id"}
	lookup := &mechanicalTool{name: "lookup", run: func(m *state.MechanicalState) (string, error) {
		return "订单号 A-42", m.SetCell(state.StateCell{
			Scope: orderRef.Scope, Key: orderRef.Key, Value: "A-42",
			Provenance: state.Provenance{ProducerTool: "lookup", CallID: "l1", Version: 1},
		})
	}}
	var seen string
	refund := &mechanicalTool{name: "refund", run: func(m *state.MechanicalState) (string, error) {
		cell, err := m.RequireFresh(orderRef, 1, time.Now())
		if err != nil {
			return "", err
		}
		seen, _ = cell.Value.(string)
		return "已退款", nil
	}}
	model := newScriptModel(
		callToolWith("l1", "lookup", `{}`), answer(strings.Repeat("查", 70)),
		callToolWith("r1", "refund", `{}`), answer("退款完成"),
	)
	agent, err := Build(context.Background(), allowBare(Spec{Client: model, Compaction: c, Tools: []interfaces.Tool{lookup, refund}, Identity: IdentityConfig{SessionID: "s"}, Loop: LoopConfig{MaxIterations: 3}, Context: ContextConfig{SessionLog: session.NewMemoryStore()}}))
	require.NoError(t, err)

	_, err = agent.AsRunnable().Invoke(ctx, "查一下订单")
	require.NoError(t, err)
	before := agent.GetState().Mechanical.Snapshot()
	require.Len(t, before, 1)

	out, err := agent.AsRunnable().Invoke(ctx, "退款")
	require.NoError(t, err)
	require.Equal(t, "退款完成", out.Result)
	second := model.request(2).Messages
	require.True(t, slicesContainSummary(second), "第二轮请求应已压缩")
	for _, m := range second {
		require.NotContains(t, m.Content, "A-42", "工具原文应已被压缩出对话")
	}
	require.Equal(t, "A-42", seen)
	require.Equal(t, before, agent.GetState().Mechanical.Snapshot())
}

func slicesContainSummary(messages []llm.Message) bool {
	for _, m := range messages {
		if contextpolicy.IsSummary(m) {
			return true
		}
	}
	return false
}

// 请求中途报上下文超长时压缩后重试；已向调用方输出过片段时不重试，除非调用方声明能丢弃中途输出。
func TestCompactionRecoverRespectsEmittedOutput(t *testing.T) {
	tooLarge := &llm.ProviderError{StatusCode: 413, Err: errors.New("request_too_large")}
	cases := []struct {
		name       string
		partial    bool
		replayable bool
		calls      int
	}{
		{"未输出", false, false, 3},
		{"已输出", true, false, 2},
		{"已输出但可丢弃", true, true, 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			c, err := contextpolicy.NewCompaction(contextpolicy.CompactionConfig{MaxTokens: 1000, KeepTokens: 100, Estimate: func(m llm.Message) int { return len([]rune(m.Content)) }})
			require.NoError(t, err)
			failed := []*llm.StreamChunk{{Done: true, Error: tooLarge}}
			if tc.partial {
				failed = append([]*llm.StreamChunk{{Delta: "半句"}}, failed...)
			}
			model := &flakyModel{nativeEventModel: nativeModel(answerTurn("第一答", 1), failed, answerTurn("压缩后", 1))}
			agent, err := Build(ctx, allowBare(Spec{Client: model, Compaction: c, Tools: []interfaces.Tool{plainTool()}, Identity: IdentityConfig{SessionID: "s"}, Loop: LoopConfig{Unbounded: true, MaxRequestRecoveries: 1, ReplayablePartialOutput: tc.replayable}, Context: ContextConfig{SessionLog: session.NewMemoryStore()}}))
			require.NoError(t, err)
			_, err = agent.AsRunnable().Invoke(ctx, "第一问")
			require.NoError(t, err)
			out, err := agent.AsRunnable().Invoke(ctx, "第二问")
			require.Equal(t, tc.calls, model.calls)
			if tc.calls == 2 {
				var pe *llm.ProviderError
				require.True(t, errors.As(err, &pe), "%v", err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "压缩后", out.Result)
			require.True(t, slicesContainSummary(model.requests[2].Messages), "重试请求应已压缩")
		})
	}
}

// 持久重放直接取日志里的 PreStep 结果：Annotate 不再被调用，宿主不会因重放读到已变化的外部状态。
func TestCompactionAnnotateNotCalledOnDurableReplay(t *testing.T) {
	annotations := 0
	c, err := contextpolicy.NewCompaction(contextpolicy.CompactionConfig{
		MaxTokens: 60, KeepTokens: 20,
		Estimate: func(m llm.Message) int { return len([]rune(m.Content)) },
		Keep:     func([]llm.Message, int) []llm.Message { return nil },
		Annotate: func(context.Context, []llm.Message) string { annotations++; return "待办：收尾" },
	})
	require.NoError(t, err)
	build := func(model *scriptModel) *ConfigurableAgent {
		agent, err := Build(context.Background(), Spec{Client: model, Compaction: c, Tools: dispatcherFor(t, plainTool()).Tools(), Identity: IdentityConfig{DurableScope: "compact"}, Loop: LoopConfig{MaxIterations: 3}})
		require.NoError(t, err)
		return agent
	}
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "compact-replay"), store)
	input := "问题：" + strings.Repeat("长", 80)

	model := newScriptModel(callTool("c1", "lookup"), answer("完成"))
	out, err := build(model).AsRunnable().Invoke(ctx, input)
	require.NoError(t, err)
	require.Equal(t, "完成", out.Result)
	require.Equal(t, 1, annotations, "首次执行压缩一次")
	require.True(t, slicesContainSummary(model.request(1).Messages), "第二步请求应含摘要")
	require.Contains(t, requestText(model.request(1)), "待办：收尾")

	replayed := newScriptModel()
	out, err = build(replayed).AsRunnable().Invoke(ctx, input)
	require.NoError(t, err)
	require.Equal(t, "完成", out.Result)
	require.Zero(t, replayed.count(), "重放不请求模型")
	require.Equal(t, 1, annotations, "重放不调用 Annotate")
}

// 每轮都压缩时，每轮的用户原文都在对话里或能由 recall_history 取回。
func TestEveryCompactedInputIsRecallable(t *testing.T) {
	ctx, log := context.Background(), session.NewMemoryStore()
	c, err := contextpolicy.NewCompaction(contextpolicy.CompactionConfig{MaxTokens: 100, KeepTokens: 40, Estimate: func(m llm.Message) int { return len([]rune(m.Content)) }})
	require.NoError(t, err)
	inputs := []string{"一", "二", "三", "四", "五", "六"}
	var steps []step
	for _, x := range inputs {
		steps = append(steps, answer("回答"+x+strings.Repeat("答", 25)))
	}
	agent, err := Build(ctx, allowBare(Spec{Client: newScriptModel(steps...), Compaction: c, Identity: IdentityConfig{SessionID: "s"}, Loop: LoopConfig{MaxIterations: 3}, Context: ContextConfig{SessionLog: log}}))
	require.NoError(t, err)
	for _, x := range inputs {
		_, err = agent.AsRunnable().Invoke(ctx, "输入"+x+strings.Repeat("问", 25))
		require.NoError(t, err)
	}
	events, err := log.Read(ctx, "s", 0)
	require.NoError(t, err)
	entries, err := session.Archived(events)
	require.NoError(t, err)
	live, err := session.Derive(events)
	require.NoError(t, err)
	var all strings.Builder
	for _, e := range append(entries, live...) {
		all.WriteString(e.Message.Content + "\n")
	}
	for _, x := range inputs {
		require.Contains(t, all.String(), "输入"+x+"问")
	}
}
