package builder

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/durable"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/tools"
)

func TestJournaledTurnRetainsFailedUsageAndDoesNotRetry(t *testing.T) {
	for _, mode := range []string{"length", "invalid_plan", "eof"} {
		t.Run(mode, func(t *testing.T) {
			store, err := durable.NewFileStore(t.TempDir())
			require.NoError(t, err)
			ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "node"), store)
			chunk := &llm.StreamChunk{Done: true, FinishReason: mode, Usage: &llm.Usage{TotalTokens: 19}}
			if mode == "invalid_plan" {
				chunk.FinishReason = "tool_calls"
				chunk.ToolCalls = []llm.ToolCall{nativeCall("x", "unknown", "{}")}
			}
			if mode == "eof" {
				chunk.Done = false
			}
			model := nativeModel([]*llm.StreamChunk{chunk})
			emit := func(AgentEvent) error { return nil }
			_, err = readJournaledTurn(ctx, 0, model, &llm.CompletionRequest{}, nil, false, false, recallSlot{}, nil, emit)
			require.Error(t, err)
			_, err = readJournaledTurn(ctx, 0, model, &llm.CompletionRequest{}, nil, false, false, recallSlot{}, nil, emit)
			require.ErrorIs(t, err, durable.ErrOperationAttention)
			require.Len(t, model.requests, 1)
			record, err := durable.InspectOperation(ctx, "model/turn/0")
			require.NoError(t, err)
			var saved llm.StreamChunk
			require.NoError(t, json.Unmarshal(record.Value, &saved))
			require.Equal(t, 19, saved.Usage.TotalTokens)
			require.Equal(t, "failed", record.Status)
		})
	}
}

func TestInvalidSecondToolPlanBlocksWholeRound(t *testing.T) {
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "node"), store)
	calls := 0
	registry := tools.NewRegistry()
	require.NoError(t, registry.Register(tools.NewBaseTool("write", "write", `{"type":"object","properties":{"stage":{"type":"string"}},"required":["stage"],"additionalProperties":false}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		calls++
		return &interfaces.ToolOutput{Success: true, Result: "receipt"}, nil
	})))
	dispatcher, err := tools.NewDispatcher(registry, tools.DispatchConfig{})
	require.NoError(t, err)
	model := nativeModel([]*llm.StreamChunk{{Done: true, FinishReason: "tool_calls", ToolCalls: []llm.ToolCall{nativeCall("a", "write", `{"stage":"A"}`), nativeCall("b", "write", `{"key":"unexpected"}`)}, Usage: &llm.Usage{TotalTokens: 23}}})
	agent, err := Build(context.Background(), Spec{Client: model, Tools: dispatcher.Tools(), Identity: IdentityConfig{DurableScope: "agent"}, Loop: LoopConfig{MaxIterations: 2}})
	require.NoError(t, err)
	_, err = agent.AsRunnable().Invoke(ctx, "run")
	require.ErrorContains(t, err, "invalid arguments")
	require.Zero(t, calls, "first tool must not run when second plan arguments are invalid")
	_, err = agent.AsRunnable().Invoke(ctx, "run")
	require.ErrorIs(t, err, durable.ErrOperationAttention)
	require.Len(t, model.requests, 1)
}

func TestDurableLoopRejectsUnjournaledToolsBeforeModelRequest(t *testing.T) {
	model := nativeModel()
	agent, err := Build(context.Background(), allowBare(Spec{Loop: LoopConfig{Unbounded: true}, Client: model, Tools: []interfaces.Tool{NewMockTool("write", "receipt")}}))
	require.NoError(t, err)
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "node"), store)
	_, err = agent.AsRunnable().Invoke(ctx, "run")
	require.ErrorContains(t, err, "journaled adapter")
	require.Empty(t, model.requests)
}

// 无效工具计划按原因分别报错并带工具名；日志只保存失败类别，不保存错误文本。
func TestInvalidToolPlanReportsReason(t *testing.T) {
	for _, tc := range []struct {
		name  string
		calls []llm.ToolCall
		want  string
	}{
		{"缺少ID", []llm.ToolCall{nativeCall("", "lookup", "{}")}, `模型返回的工具 "lookup" 调用缺少 ID`},
		{"ID重复", []llm.ToolCall{nativeCall("a", "lookup", "{}"), nativeCall("a", "lookup", "{}")}, `模型返回的工具 "lookup" 调用 ID 重复`},
		{"未知工具", []llm.ToolCall{nativeCall("a", "missing", "{}")}, `模型请求了未提供的工具 "missing"`},
		{"参数非JSON", []llm.ToolCall{nativeCall("a", "lookup", `{"id":`)}, `模型返回的工具 "lookup" 参数不是 JSON 对象`},
		{"参数为null", []llm.ToolCall{nativeCall("a", "lookup", "null")}, `模型返回的工具 "lookup" 参数不是 JSON 对象`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, err := durable.NewFileStore(t.TempDir())
			require.NoError(t, err)
			ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "node"), store)
			model := nativeModel([]*llm.StreamChunk{{Done: true, FinishReason: "tool_calls", ToolCalls: tc.calls}})
			_, err = readJournaledTurn(ctx, 0, model, &llm.CompletionRequest{}, []interfaces.Tool{NewMockTool("lookup", "结果")}, false, false, recallSlot{}, nil, func(AgentEvent) error { return nil })
			require.Equal(t, agentErrors.KindInternal, agentErrors.KindOf(err))
			require.ErrorContains(t, err, tc.want)
			record, err := durable.InspectOperation(ctx, "model/turn/0")
			require.NoError(t, err)
			require.Equal(t, "failed", record.Status)
			require.Equal(t, "execution", record.FailureKind)
			data, err := json.Marshal(record)
			require.NoError(t, err)
			require.NotContains(t, string(data), "模型")
		})
	}
}
