package mocks_test

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/core/usage"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/testing/mocks"
	"github.com/kart-io/goagent/tools"
)

// 公开的 Mock 必须能直接交给 Builder，包括配置了工具的场景。
func TestMockLLMClientWorksWithBuilder(t *testing.T) {
	client := mocks.NewMockLLMClient()
	client.SetResponses(llm.CompletionResponse{Content: "预设回答", TokensUsed: 3})
	agent, err := builder.Build(context.Background(), builder.Spec{Loop: builder.LoopConfig{Unbounded: true}, Client: client, Tools: []interfaces.Tool{mocks.NewMockTool("lookup", "查询")}, ToolOverrides: map[string]tools.MetadataOverride{"lookup": {ReadOnly: true, Danger: interfaces.DangerLow}}})
	require.NoError(t, err)
	out, err := agent.AsRunnable().Invoke(context.Background(), "问题")
	require.NoError(t, err)
	require.Equal(t, "预设回答", out.Result)
	require.Len(t, client.GetRequestHistory(), 1)

	client.SetError(true, "API 调用失败")
	_, err = agent.AsRunnable().Invoke(context.Background(), "问题")
	require.ErrorContains(t, err, "API 调用失败")
}

func TestMockStreamingLLMClientEmitsChunksThenDone(t *testing.T) {
	client := mocks.NewMockStreamingLLMClient()
	client.SetStreamChunks("这是", "流式", "响应")
	stream, err := client.CompleteStream(context.Background(), &llm.CompletionRequest{Messages: []llm.Message{llm.UserMessage("q")}})
	require.NoError(t, err)
	var text strings.Builder
	var last *llm.StreamChunk
	for chunk := range stream {
		text.WriteString(chunk.Delta)
		last = chunk
	}
	require.Equal(t, "这是流式响应", text.String())
	require.True(t, last.Done)
	require.Equal(t, "这是流式响应", last.Content)
	require.Len(t, client.GetRequestHistory(), 1)
}

// 流式入口与 Complete 给出同一份预设回复：结束原因、模型与用量明细都不能丢。
func TestMockLLMClientStreamKeepsResponseMetadata(t *testing.T) {
	client := mocks.NewMockLLMClient()
	client.SetResponses(
		llm.CompletionResponse{
			Content: "被截断的回答", Model: "deepseek-chat", FinishReason: "length",
			Usage: &interfaces.TokenUsage{PromptTokens: 10, CompletionTokens: 20, TotalTokens: 30, ReasoningTokens: 5},
		},
		llm.CompletionResponse{Content: "只有总数", TokensUsed: 7},
	)
	got, err := llm.Complete(t.Context(), client, &llm.CompletionRequest{Model: "请求的模型"})
	require.NoError(t, err)
	require.Equal(t, "length", got.FinishReason)
	require.Equal(t, "deepseek-chat", got.ResponseModel)
	require.Equal(t, 30, got.TokensUsed)
	require.Equal(t, interfaces.TokenUsage{PromptTokens: 10, CompletionTokens: 20, TotalTokens: 30, ReasoningTokens: 5}, *got.Usage)

	stream, err := client.CompleteStream(t.Context(), &llm.CompletionRequest{})
	require.NoError(t, err)
	var last *llm.StreamChunk
	for chunk := range stream {
		last = chunk
	}
	require.Equal(t, "stop", last.FinishReason)
	require.Equal(t, 7, last.Usage.TotalTokens)
}

// 推理等附加用量须标记为已上报，否则预算账本会拒绝这份用量。
func TestMockLLMClientStreamReportsUsageFields(t *testing.T) {
	client := mocks.NewMockLLMClient()
	client.SetResponses(llm.CompletionResponse{Content: "好", Usage: &interfaces.TokenUsage{TotalTokens: 9, CachedTokens: 2, ToolUsePromptTokens: 1}})
	stream, err := client.CompleteStream(t.Context(), &llm.CompletionRequest{})
	require.NoError(t, err)
	var last *llm.StreamChunk
	for chunk := range stream {
		last = chunk
	}
	require.NoError(t, usage.Evidence{Tokens: last.Usage.Tokens(), KnownFields: last.Usage.Fields()}.Validate())
	require.Equal(t, 2, last.Usage.CachedTokens)
}

// 调用方复用并改写请求、或改写取回的历史，都不影响已记录的请求。
func TestMockLLMClientHistoryIsIndependent(t *testing.T) {
	for name, client := range map[string]interface {
		llm.Client
		GetRequestHistory() []llm.CompletionRequest
	}{"普通": mocks.NewMockLLMClient(), "流式": mocks.NewMockStreamingLLMClient()} {
		t.Run(name, func(t *testing.T) {
			message := llm.UserMessage("第一问")
			message.Images = []llm.ImagePart{{Ref: "发票照片"}}
			req := &llm.CompletionRequest{Messages: []llm.Message{message}}
			_, err := llm.Complete(t.Context(), client, req)
			require.NoError(t, err)
			req.Messages[0].Content = "第二问"
			req.Messages[0].Images[0].Ref = "已改"
			history := client.GetRequestHistory()
			require.Equal(t, "第一问", history[0].Messages[0].Content)
			require.Equal(t, "发票照片", history[0].Messages[0].Images[0].Ref)
			history[0].Messages[0].Content = "改写历史"
			require.Equal(t, "第一问", client.GetRequestHistory()[0].Messages[0].Content)
		})
	}
}

func TestMockLLMClientFunctionResponseAppearsInReply(t *testing.T) {
	client := mocks.NewMockLLMClient()
	client.SetFunctionCallMode(true)
	client.SetFunctionResponse("calculator", map[string]interface{}{"result": 42})
	client.SetFunctionResponse("search", "找到 3 件商品")
	got, err := client.Complete(t.Context(), &llm.CompletionRequest{Messages: []llm.Message{llm.UserMessage("calculate 6*7")}})
	require.NoError(t, err)
	require.Contains(t, got.Content, "Function call: calculator(")
	require.Contains(t, got.Content, `{"result":42}`)
	got, err = client.Complete(t.Context(), &llm.CompletionRequest{Messages: []llm.Message{llm.UserMessage("search 雨伞")}})
	require.NoError(t, err)
	require.Contains(t, got.Content, "找到 3 件商品")

	client.Reset()
	client.SetFunctionCallMode(true)
	got, err = client.Complete(t.Context(), &llm.CompletionRequest{Messages: []llm.Message{llm.UserMessage("calculate 2+2")}})
	require.NoError(t, err)
	require.Equal(t, "Function call: calculator(expression='2 + 2')", got.Content)
}

func TestMockStreamingLLMClientResetClearsChunks(t *testing.T) {
	client := mocks.NewMockStreamingLLMClient()
	client.SetStreamChunks("上个用例的回答")
	client.SetError(true, "上个用例的错误")
	client.Reset()
	got, err := llm.Complete(t.Context(), client, &llm.CompletionRequest{})
	require.NoError(t, err)
	require.Empty(t, got.Content)
	require.Len(t, client.GetRequestHistory(), 1)
}
