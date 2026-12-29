package providers_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/llm/providers"
)

// llm-01：工具返回空文本时，tool 消息仍须带 content 字段；其余消息原样发送。
func TestEmptyToolResultKeepsContentField(t *testing.T) {
	bodies := make(chan []byte, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies <- body
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"好\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(server.Close)
	openai, err := providers.NewOpenAIWithOptions(llm.WithAPIKey("k"), llm.WithBaseURL(server.URL))
	require.NoError(t, err)
	deepseek, err := providers.NewDeepSeekWithOptions(llm.WithAPIKey("k"), llm.WithBaseURL(server.URL))
	require.NoError(t, err)
	call := func(id string) llm.ToolCall {
		c := llm.ToolCall{ID: id, Type: "function"}
		c.Function.Name, c.Function.Arguments = "删除文件", `{"编号":9007199254740993}`
		return c
	}
	for name, client := range map[string]interface {
		CompleteStream(context.Context, *llm.CompletionRequest) (<-chan *llm.StreamChunk, error)
	}{"openai": openai, "deepseek": deepseek} {
		t.Run(name, func(t *testing.T) {
			stream, err := client.CompleteStream(context.Background(), &llm.CompletionRequest{Model: "m", Temperature: 0.5, Messages: []llm.Message{
				llm.UserMessage("删除两个文件"),
				{Role: "assistant", ToolCalls: []llm.ToolCall{call("c1"), call("c2")}},
				{Role: "tool", ToolCallID: "c1"},
				{Role: "tool", ToolCallID: "c2", Content: "已删除"},
			}})
			require.NoError(t, err)
			for chunk := range stream {
				require.NoError(t, chunk.Error)
			}
			var body struct {
				Temperature float64                      `json:"temperature"`
				Messages    []map[string]json.RawMessage `json:"messages"`
			}
			require.NoError(t, json.Unmarshal(<-bodies, &body))
			require.InDelta(t, 0.5, body.Temperature, 1e-6)
			n := len(body.Messages)
			require.JSONEq(t, `""`, string(body.Messages[n-2]["content"]))
			require.JSONEq(t, `"c1"`, string(body.Messages[n-2]["tool_call_id"]))
			require.JSONEq(t, `"已删除"`, string(body.Messages[n-1]["content"]))
			require.NotContains(t, body.Messages[n-3], "content", "只补 tool 消息")
			require.Contains(t, string(body.Messages[n-3]["tool_calls"]), "9007199254740993")
		})
	}
}
