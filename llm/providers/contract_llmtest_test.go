package providers_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/llm/providers"
	"github.com/kart-io/goagent/testing/llmtest"
)

func openAICompatSSEServer(t *testing.T, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestOpenAIProviderLLMTestContract(t *testing.T) {
	textSSE := "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"hello\"}}]}\n\n" +
		"data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: [DONE]\n\n"
	toolSSE := "data: {\"id\":\"c2\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"get_weather\",\"arguments\":\"{\\\"city\\\":\\\"Paris\\\"}\"}}]}}]}\n\n" +
		"data: {\"id\":\"c2\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n" +
		"data: [DONE]\n\n"

	llmtest.RunToolStreamClientContract(t, llmtest.ToolStreamFixtures{
		TextClient: func(t *testing.T) llm.ToolStreamClient {
			srv := openAICompatSSEServer(t, textSSE)
			c, err := providers.NewOpenAIWithOptions(llm.WithAPIKey("test-key"), llm.WithBaseURL(srv.URL+"/v1"), llm.WithModel("gpt-4o-mini"))
			require.NoError(t, err)
			return c
		},
		ToolCallClient: func(t *testing.T) llm.ToolStreamClient {
			srv := openAICompatSSEServer(t, toolSSE)
			c, err := providers.NewOpenAIWithOptions(llm.WithAPIKey("test-key"), llm.WithBaseURL(srv.URL+"/v1"), llm.WithModel("gpt-4o-mini"))
			require.NoError(t, err)
			return c
		},
	})
}

func TestDeepSeekProviderLLMTestContract(t *testing.T) {
	textSSE := "data: {\"id\":\"d1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"hi\"}}]}\n\n" +
		"data: {\"id\":\"d1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: [DONE]\n\n"
	toolSSE := "data: {\"id\":\"d2\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"index\":0,\"id\":\"call_ds\",\"type\":\"function\",\"function\":{\"name\":\"ping\",\"arguments\":\"{}\"}}]}}]}\n\n" +
		"data: {\"id\":\"d2\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n" +
		"data: [DONE]\n\n"

	llmtest.RunToolStreamClientContract(t, llmtest.ToolStreamFixtures{
		TextClient: func(t *testing.T) llm.ToolStreamClient {
			srv := openAICompatSSEServer(t, textSSE)
			c, err := providers.NewDeepSeekWithOptions(llm.WithAPIKey("test-key"), llm.WithBaseURL(srv.URL), llm.WithModel("deepseek-chat"))
			require.NoError(t, err)
			return c
		},
		ToolCallClient: func(t *testing.T) llm.ToolStreamClient {
			srv := openAICompatSSEServer(t, toolSSE)
			c, err := providers.NewDeepSeekWithOptions(llm.WithAPIKey("test-key"), llm.WithBaseURL(srv.URL), llm.WithModel("deepseek-chat"))
			require.NoError(t, err)
			return c
		},
	})
}

func TestGeminiProviderLLMTestContractAndStreamTimeoutSemantics(t *testing.T) {
	geminiTextSSE := "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"hello gemini\"}]},\"finishReason\":\"STOP\"}]}\n\n"
	geminiToolSSE := "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"functionCall\":{\"id\":\"gc_1\",\"name\":\"lookup\",\"args\":{\"id\":\"42\"}}}]},\"finishReason\":\"STOP\"}]}\n\n"

	llmtest.RunToolStreamClientContract(t, llmtest.ToolStreamFixtures{
		TextClient: func(t *testing.T) llm.ToolStreamClient {
			srv := openAICompatSSEServer(t, geminiTextSSE)
			c, err := providers.NewGeminiWithOptions(llm.WithAPIKey("test-key"), llm.WithBaseURL(srv.URL), llm.WithModel("gemini-2.5-flash"))
			require.NoError(t, err)
			return c
		},
		ToolCallClient: func(t *testing.T) llm.ToolStreamClient {
			srv := openAICompatSSEServer(t, geminiToolSSE)
			c, err := providers.NewGeminiWithOptions(llm.WithAPIKey("test-key"), llm.WithBaseURL(srv.URL), llm.WithModel("gemini-2.5-flash"))
			require.NoError(t, err)
			return c
		},
	})

	// 验证 Gemini 的 WithTimeout 只限制响应头等待，不再截断总时长超过 WithTimeout 的正常流式响应。
	t.Run("WithTimeoutDoesNotCutActiveStream", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			_, _ = fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"part1 \"}]}}]}\n\n")
			if flusher != nil {
				flusher.Flush()
			}
			time.Sleep(180 * time.Millisecond)
			_, _ = fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"part2\"}]},\"finishReason\":\"STOP\"}]}\n\n")
			if flusher != nil {
				flusher.Flush()
			}
		}))
		defer srv.Close()

		c, err := providers.NewGeminiWithOptions(
			llm.WithAPIKey("test-key"),
			llm.WithBaseURL(srv.URL),
			llm.WithModel("gemini-2.5-flash"),
			llm.WithTimeout(100*time.Millisecond),
			llm.WithStreamTimeout(2*time.Second),
		)
		require.NoError(t, err)

		ch, err := c.CompleteToolsStream(context.Background(), &llm.CompletionRequest{
			Messages: []llm.Message{{Role: constants.RoleUser, Content: "stream slowly"}},
		}, nil)
		require.NoError(t, err)
		var got string
		for chunk := range ch {
			require.NoError(t, chunk.Error)
			if chunk.Delta != "" {
				got += chunk.Delta
			}
		}
		require.Equal(t, "part1 part2", got)
	})
}

func TestAnthropicProviderLLMTestContract(t *testing.T) {
	textSSE := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-3-5-sonnet-20241022\",\"content\":[],\"usage\":{\"input_tokens\":5,\"output_tokens\":0}}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hello claude\"}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":3}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	toolSSE := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m2\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-3-5-sonnet-20241022\",\"content\":[],\"usage\":{\"input_tokens\":5,\"output_tokens\":0}}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_1\",\"name\":\"lookup\",\"input\":{}}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"id\\\":\\\"1\\\"}\"}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":4}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"

	llmtest.RunToolStreamClientContract(t, llmtest.ToolStreamFixtures{
		TextClient: func(t *testing.T) llm.ToolStreamClient {
			srv := openAICompatSSEServer(t, textSSE)
			c, err := providers.NewAnthropicWithOptions(llm.WithAPIKey("test-key"), llm.WithBaseURL(srv.URL), llm.WithModel("claude-3-5-sonnet-20241022"))
			require.NoError(t, err)
			return c
		},
		ToolCallClient: func(t *testing.T) llm.ToolStreamClient {
			srv := openAICompatSSEServer(t, toolSSE)
			c, err := providers.NewAnthropicWithOptions(llm.WithAPIKey("test-key"), llm.WithBaseURL(srv.URL), llm.WithModel("claude-3-5-sonnet-20241022"))
			require.NoError(t, err)
			return c
		},
	})
}

func TestMiniMaxProviderLLMTestContract(t *testing.T) {
	textSSE := "data: {\"id\":\"o1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"hello minimax\"}}]}\n\n" +
		"data: {\"id\":\"o1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: [DONE]\n\n"
	toolSSE := "data: {\"id\":\"o2\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"index\":0,\"id\":\"call_c1\",\"type\":\"function\",\"function\":{\"name\":\"lookup\",\"arguments\":\"{\\\"k\\\":1}\"}}]}}]}\n\n" +
		"data: {\"id\":\"o2\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n" +
		"data: [DONE]\n\n"

	llmtest.RunToolStreamClientContract(t, llmtest.ToolStreamFixtures{
		TextClient: func(t *testing.T) llm.ToolStreamClient {
			srv := openAICompatSSEServer(t, textSSE)
			c, err := providers.NewMiniMaxWithOptions(llm.WithAPIKey("test-key"), llm.WithBaseURL(srv.URL+"/v1"), llm.WithModel("MiniMax-M2.7"))
			require.NoError(t, err)
			return c
		},
		ToolCallClient: func(t *testing.T) llm.ToolStreamClient {
			srv := openAICompatSSEServer(t, toolSSE)
			c, err := providers.NewMiniMaxWithOptions(llm.WithAPIKey("test-key"), llm.WithBaseURL(srv.URL+"/v1"), llm.WithModel("MiniMax-M2.7"))
			require.NoError(t, err)
			return c
		},
	})
}
