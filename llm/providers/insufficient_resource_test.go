package providers

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/interfaces"
	agentllm "github.com/kart-io/goagent/llm"
)

// DeepSeek 以 insufficient_system_resource 或 aborted 表示生成被中断：正文与工具参数都不完整，须报可重试错误，不能当作成功。
func TestInterruptedGenerationIsRetryableError(t *testing.T) {
	for name, delta := range map[string]map[string]any{
		"正文": {"content": "杭州今天"},
		"工具调用": {"tool_calls": []any{map[string]any{
			"index": 0, "id": "call-1", "type": "function",
			"function": map[string]any{"name": "mock", "arguments": `{"城市":"杭`},
		}}},
	} {
		for _, finish := range []string{constants.FinishReasonInsufficientResource, constants.FinishReasonAborted} {
			t.Run(name+"/"+finish, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					writeDeepSeekSSE(w, true,
						map[string]any{"choices": []any{map[string]any{"index": 0, "delta": delta}}},
						map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": finish}}},
					)
				}))
				defer server.Close()
				client, err := NewDeepSeekWithOptions(agentllm.WithAPIKey("测试密钥"), agentllm.WithBaseURL(server.URL))
				require.NoError(t, err)
				stream, err := client.CompleteToolsStream(context.Background(), &agentllm.CompletionRequest{Messages: []agentllm.Message{agentllm.UserMessage("杭州天气")}}, []interfaces.Tool{&MockTool{}})
				require.NoError(t, err)
				var last *agentllm.StreamChunk
				for chunk := range stream {
					last = chunk
				}
				require.NotNil(t, last)
				require.True(t, last.Done)
				require.ErrorIs(t, last.Error, io.ErrUnexpectedEOF)
				require.ErrorContains(t, last.Error, finish)
				require.Empty(t, last.ToolCalls)
				var provider *agentllm.ProviderError
				require.ErrorAs(t, last.Error, &provider)
				require.True(t, provider.Retryable())
			})
		}
	}
}
