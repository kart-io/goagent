package builder

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
)

type nativeEventModel struct {
	*eventModel
	turns    [][]*llm.StreamChunk
	requests []*llm.CompletionRequest
	toolSets [][]interfaces.Tool
}

func (m *nativeEventModel) CompleteToolsStream(ctx context.Context, req *llm.CompletionRequest, tools []interfaces.Tool) (<-chan *llm.StreamChunk, error) {
	copy := *req
	copy.Messages = append([]llm.Message(nil), req.Messages...)
	m.requests = append(m.requests, &copy)
	m.toolSets = append(m.toolSets, append([]interfaces.Tool(nil), tools...))
	index := len(m.requests) - 1
	if index >= len(m.turns) {
		return nil, errors.New("发生了多余模型请求")
	}
	stream := make(chan *llm.StreamChunk)
	go func() {
		defer close(stream)
		for _, chunk := range m.turns[index] {
			select {
			case stream <- chunk:
			case <-ctx.Done():
				return
			}
		}
	}()
	return stream, nil
}

func nativeCall(id, name, args string) llm.ToolCall {
	call := llm.ToolCall{ID: id, Type: "function"}
	call.Function.Name = name
	call.Function.Arguments = args
	return call
}

func nativeModel(turns ...[]*llm.StreamChunk) *nativeEventModel {
	return &nativeEventModel{eventModel: &eventModel{MockLLMClient: NewMockLLMClient()}, turns: turns}
}

type countingEventTool struct {
	*MockTool
	calls int
}

func (t *countingEventTool) Invoke(ctx context.Context, in *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
	t.calls++
	return t.MockTool.Invoke(ctx, in)
}

func TestNativeToolLoopUsesTwoRequests(t *testing.T) {
	model := nativeModel([]*llm.StreamChunk{{Delta: "先查询资料"}, {Done: true, FinishReason: "tool_calls", ToolCalls: []llm.ToolCall{nativeCall("id-1", "lookup", "{}")}, Usage: &llm.Usage{TotalTokens: 2}}}, []*llm.StreamChunk{{Delta: "30"}, {Done: true, FinishReason: "stop", Usage: &llm.Usage{TotalTokens: 3}}})
	lookup := &countingEventTool{MockTool: NewMockTool("lookup", "三十天")}
	r := documentRetrieverFunc(func(context.Context, string) ([]*interfaces.Document, error) {
		return []*interfaces.Document{{ID: "policy", PageContent: "参考原文"}}, nil
	})
	agent, err := Build(context.Background(), allowBare(Spec{Client: model, SystemPrompt: "唯一指令", Retriever: r, Tools: []interfaces.Tool{lookup}, Loop: LoopConfig{MaxIterations: 2}, Context: ContextConfig{TrustedSources: []ContextSource{ContextSourceRetrieval}}}))
	require.NoError(t, err)
	output, err := agent.AsRunnable().Invoke(context.Background(), "期限？")
	require.NoError(t, err)
	require.Equal(t, "30", output.Result)
	require.Equal(t, 1, lookup.calls)
	require.Len(t, model.requests, 2)
	require.Len(t, model.toolSets[0], 1)
	require.Empty(t, model.toolSets[1])
	require.Equal(t, true, output.Metadata["final_answer_only"])
	require.Nil(t, model.request, "不得调用单独的答案接口")
	require.Equal(t, 5, output.TokenUsage.TotalTokens)
	require.Equal(t, 2, output.Metadata["model_calls"])
	require.Equal(t, true, output.Metadata["usage_complete"])
	require.Equal(t, 1, output.Metadata["retrieval_document_count"])
	first := model.requests[0]
	second := model.requests[1]
	wantEvidence := []evidenceItem{{Ref: 1, ID: "policy", Content: "参考原文"}}
	require.Len(t, first.Messages, 3)
	require.Equal(t, "system", first.Messages[0].Role)
	require.Equal(t, 1, strings.Count(first.Messages[0].Content, "唯一指令"))
	require.Equal(t, 1, strings.Count(first.Messages[0].Content, retrievalInstruction))
	require.Equal(t, llm.UserMessage("期限？"), first.Messages[1])
	require.Equal(t, wantEvidence, requestEvidence(t, first.Messages[2:]))
	// 每一步请求都在末尾带同一份证据，证据不进入工具循环累积的消息。
	require.Len(t, second.Messages, 5)
	require.Equal(t, wantEvidence, requestEvidence(t, second.Messages[4:]))
	require.Equal(t, "assistant", second.Messages[2].Role)
	require.Equal(t, "先查询资料", second.Messages[2].Content)
	require.Equal(t, "id-1", second.Messages[2].ToolCalls[0].ID)
	require.Equal(t, "tool", second.Messages[3].Role)
	require.Equal(t, "id-1", second.Messages[3].ToolCallID)
	require.Equal(t, "三十天", second.Messages[3].Content)
}

func TestNativeToolLoopAnswersWithoutToolInOneRequest(t *testing.T) {
	model := nativeModel([]*llm.StreamChunk{{Delta: "直接答案"}, {Done: true, FinishReason: "stop"}})
	tool := &countingEventTool{MockTool: NewMockTool("lookup", "资料")}
	agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: []interfaces.Tool{tool}, Loop: LoopConfig{MaxIterations: 1}}))
	require.NoError(t, err)
	output, err := agent.AsRunnable().Invoke(context.Background(), "不需要查询")
	require.NoError(t, err)
	require.Equal(t, "直接答案", output.Result)
	require.Len(t, model.requests, 1)
	require.Zero(t, tool.calls)
	require.Equal(t, false, output.Metadata["usage_complete"])
	require.Equal(t, false, output.Metadata["answer_usage_reported"])
}

func TestNativeToolLoopRejectsIncompleteCalls(t *testing.T) {
	for _, scenario := range []string{"预算", "截断", "参数", "重复ID", "空工具", "上游错误", "长度截断"} {
		t.Run(scenario, func(t *testing.T) {
			final := &llm.StreamChunk{Done: true, FinishReason: "tool_calls", ToolCalls: []llm.ToolCall{nativeCall("call", "lookup", "{}")}}
			chunks := []*llm.StreamChunk{final}
			maxCalls := 2
			switch scenario {
			case "预算":
				maxCalls = 1
			case "截断":
				chunks = []*llm.StreamChunk{{Delta: "未完成"}}
			case "参数":
				final.ToolCalls[0].Function.Arguments = `{"q":`
			case "重复ID":
				final.ToolCalls = append(final.ToolCalls, final.ToolCalls[0])
			case "空工具":
				final.ToolCalls = nil
			case "上游错误":
				final.Error = io.ErrUnexpectedEOF
			case "长度截断":
				final.FinishReason = "length"
			}
			model := nativeModel(chunks)
			tool := &countingEventTool{MockTool: NewMockTool("lookup", "资料")}
			agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: []interfaces.Tool{tool}, Loop: LoopConfig{MaxIterations: maxCalls}}))
			require.NoError(t, err)
			_, err = agent.AsRunnable().Invoke(context.Background(), "执行")
			require.Error(t, err)
			require.Zero(t, tool.calls)
			require.Len(t, model.requests, 1)
		})
	}
}

func TestPlainStreamDoesNotDuplicateSystemPrompt(t *testing.T) {
	model := &eventModel{MockLLMClient: NewMockLLMClient(), chunks: []*llm.StreamChunk{{Delta: "答案"}, {Done: true}}}
	agent, err := Build(context.Background(), Spec{Loop: LoopConfig{Unbounded: true}, Client: model, SystemPrompt: "唯一指令"})
	require.NoError(t, err)
	_, err = agent.AsRunnable().Invoke(context.Background(), "问题")
	require.NoError(t, err)
	require.Equal(t, []llm.Message{{Role: "system", Content: "唯一指令"}, {Role: constants.RoleUser, Content: "问题"}}, model.request.Messages)
}

func TestNativeLoopReservesOnlyLastRoundForAnswer(t *testing.T) {
	model := nativeModel(
		[]*llm.StreamChunk{{Done: true, ToolCalls: []llm.ToolCall{nativeCall("a", "lookup", "{}")}}},
		[]*llm.StreamChunk{{Done: true, ToolCalls: []llm.ToolCall{nativeCall("b", "lookup", "{}")}}},
		[]*llm.StreamChunk{{Delta: "完整答案"}, {Done: true}},
	)
	tool := &countingEventTool{MockTool: NewMockTool("lookup", "资料")}
	agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: []interfaces.Tool{tool}, Loop: LoopConfig{MaxIterations: 3}}))
	require.NoError(t, err)
	out, err := agent.AsRunnable().Invoke(context.Background(), "需要两步查询")
	require.NoError(t, err)
	require.Equal(t, "完整答案", out.Result)
	require.Equal(t, 2, tool.calls)
	require.Len(t, model.requests, 3)
	require.Len(t, model.toolSets[0], 1)
	require.Len(t, model.toolSets[1], 1)
	require.Empty(t, model.toolSets[2])
	require.Equal(t, true, out.Metadata["final_answer_only"])
}

func TestNativeFinalRoundRejectsUnexpectedTools(t *testing.T) {
	model := nativeModel(
		[]*llm.StreamChunk{{Done: true, ToolCalls: []llm.ToolCall{nativeCall("a", "lookup", "{}")}}},
		[]*llm.StreamChunk{{Done: true, ToolCalls: []llm.ToolCall{nativeCall("b", "final", "{}")}}},
	)
	lookup := &countingEventTool{MockTool: NewMockTool("lookup", "资料")}
	final := &countingEventTool{MockTool: NewMockTool("final", "结果")}
	agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: []interfaces.Tool{lookup, final}, Loop: LoopConfig{MaxIterations: 2}}))
	require.NoError(t, err)
	out, err := agent.AsRunnable().Invoke(context.Background(), "查询")
	require.ErrorContains(t, err, "未提供工具")
	require.Nil(t, out)
	require.Equal(t, 1, lookup.calls)
	require.Zero(t, final.calls)
	require.Len(t, model.requests, 2)
}

func TestNativeLastRoundAllowsConfiguredTerminalTool(t *testing.T) {
	model := nativeModel(
		[]*llm.StreamChunk{{Done: true, ToolCalls: []llm.ToolCall{nativeCall("a", "lookup", "{}")}}},
		[]*llm.StreamChunk{{Done: true, ToolCalls: []llm.ToolCall{nativeCall("b", "final", "{}")}}},
	)
	lookup := &countingEventTool{MockTool: NewMockTool("lookup", "资料")}
	final := &countingEventTool{MockTool: NewMockTool("final", "已完成")}
	agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: []interfaces.Tool{lookup, final}, Loop: LoopConfig{MaxIterations: 2, ReturnDirectTools: []string{"final"}}}))
	require.NoError(t, err)
	out, err := agent.AsRunnable().Invoke(context.Background(), "先查询再输出终态结果")
	require.NoError(t, err)
	require.Equal(t, "已完成", out.Result)
	require.Equal(t, 1, lookup.calls)
	require.Equal(t, 1, final.calls)
	require.Len(t, model.toolSets[0], 2)
	require.Len(t, model.toolSets[1], 1)
	require.Equal(t, "final", model.toolSets[1][0].Name())
	require.Equal(t, "tool", out.Metadata["answer_source"])
}

func TestCompactStreamPreservesHistoryAndOriginalQuestion(t *testing.T) {
	ctx := context.Background()
	log := session.NewMemoryStore()
	old := &eventModel{MockLLMClient: NewMockLLMClient(), chunks: []*llm.StreamChunk{{Delta: "旧答案"}, {Done: true}}}
	first, err := Build(context.Background(), Spec{Loop: LoopConfig{Unbounded: true}, Client: old, Identity: IdentityConfig{SessionID: "history"}, Context: ContextConfig{SessionLog: log}})
	require.NoError(t, err)
	_, err = first.AsRunnable().Invoke(ctx, "旧问题")
	require.NoError(t, err)
	model := &eventModel{MockLLMClient: NewMockLLMClient(), chunks: []*llm.StreamChunk{{Delta: "新答案"}, {Done: true}}}
	r := documentRetrieverFunc(func(context.Context, string) ([]*interfaces.Document, error) {
		return []*interfaces.Document{{ID: "ref", PageContent: "检索证据"}}, nil
	})
	agent, err := Build(context.Background(), Spec{Loop: LoopConfig{Unbounded: true}, Client: model, SystemPrompt: "规则", Retriever: r, Identity: IdentityConfig{SessionID: "history"}, Context: ContextConfig{SessionLog: log}})
	require.NoError(t, err)
	_, err = agent.AsRunnable().Invoke(ctx, "新问题")
	require.NoError(t, err)
	messages := model.request.Messages
	require.Len(t, messages, 5)
	require.Equal(t, "旧问题", messages[1].Content)
	require.Equal(t, "旧答案", messages[2].Content)
	require.Equal(t, llm.UserMessage("新问题"), messages[3])
	require.Equal(t, []evidenceItem{{Ref: 1, ID: "ref", Content: "检索证据"}}, requestEvidence(t, messages[4:]))
	history := sessionMessages(t, log, "history")
	require.Len(t, history, 4)
	require.Equal(t, "新问题", history[2].Content, "会话日志只记录用户原话，不含证据")
	require.Equal(t, "新答案", history[3].Content)
}

// 结构化结果不做 HTML 转义、数字保持原样、不带尾随换行；直接答案与工具消息使用同一文本。
func TestToolResultTextKeepsHTMLCharacters(t *testing.T) {
	result := map[string]any{"expr": "a<b && c>d", "n": 12345678.0, "big": 1e20}
	want := `{"big":100000000000000000000,"expr":"a<b && c>d","n":12345678}`
	t.Run("工具消息", func(t *testing.T) {
		model := nativeModel(
			[]*llm.StreamChunk{{Done: true, FinishReason: "tool_calls", ToolCalls: []llm.ToolCall{nativeCall("id", "calc", "{}")}}},
			[]*llm.StreamChunk{{Delta: "完成"}, {Done: true, FinishReason: "stop"}},
		)
		tool := &directResultTool{MockTool: NewMockTool("calc", ""), output: &interfaces.ToolOutput{Success: true, Result: result}}
		agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: []interfaces.Tool{tool}, Loop: LoopConfig{MaxIterations: 2}}))
		require.NoError(t, err)
		_, err = agent.AsRunnable().Invoke(context.Background(), "计算")
		require.NoError(t, err)
		messages := model.requests[1].Messages
		require.Equal(t, want, messages[len(messages)-1].Content)
	})
	t.Run("直接答案", func(t *testing.T) {
		model := nativeModel([]*llm.StreamChunk{{Done: true, FinishReason: "tool_calls", ToolCalls: []llm.ToolCall{nativeCall("id", "calc", "{}")}}})
		tool := &directResultTool{MockTool: NewMockTool("calc", ""), output: &interfaces.ToolOutput{Success: true, Result: result}}
		agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: []interfaces.Tool{tool}, Loop: LoopConfig{MaxIterations: 1, ReturnDirectTools: []string{"calc"}}}))
		require.NoError(t, err)
		out, err := agent.AsRunnable().Invoke(context.Background(), "计算")
		require.NoError(t, err)
		require.Equal(t, want, out.Result)
	})
}

// 模型给出的大整数参数按原文传给工具，不经 float64 舍入。
func TestNativeToolLoopPassesRawArguments(t *testing.T) {
	raw := `{"id":1234567890123456789}`
	model := nativeModel([]*llm.StreamChunk{{Done: true, FinishReason: "tool_calls", ToolCalls: []llm.ToolCall{nativeCall("id-1", "lookup", raw)}}}, []*llm.StreamChunk{{Delta: "ok"}, {Done: true, FinishReason: "stop"}})
	var got map[string]any
	lookup := &argsEventTool{MockTool: NewMockTool("lookup", "done"), seen: &got}
	agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: []interfaces.Tool{lookup}, Loop: LoopConfig{MaxIterations: 2}}))
	require.NoError(t, err)
	_, err = agent.AsRunnable().Invoke(context.Background(), "q")
	require.NoError(t, err)
	require.Equal(t, map[string]any{"id": json.Number("1234567890123456789")}, got)
}

type argsEventTool struct {
	*MockTool
	seen *map[string]any
}

func (t *argsEventTool) Invoke(ctx context.Context, in *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
	*t.seen = in.Args
	return t.MockTool.Invoke(ctx, in)
}
