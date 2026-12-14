package providers

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	agentllm "github.com/kart-io/goagent/llm"
)

func TestNormalizeFinishReason(t *testing.T) {
	tests := []struct{ in, want string }{
		{"", ""},
		{"stop", "stop"},
		{"STOP", "stop"},
		{"end_turn", "stop"},
		{"stop_sequence", "stop"},
		{"eos", "stop"},
		{"max_tokens", "length"},
		{"length", "length"},
		{"tool_use", "tool_calls"},
		{"function_call", "function_call"},
		{"Tool_Calls", "tool_calls"},
		{"content_filter", "content_filter"},
		{"weird_vendor_reason", "weird_vendor_reason"},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			if got := normalizeFinishReason(tt.in); got != tt.want {
				t.Fatalf("normalizeFinishReason(%q) = %q, 期望 %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestOpenAIStreamNormalizesFinishReason(t *testing.T) {
	call := `{"id":"call-1","type":"function","function":{"name":"lookup","arguments":"{\"a\":1}"}}`
	tests := []struct {
		name, delta, finish, want string
		wantCalls                 int
	}{
		{"end_turn", `{"content":"ok"}`, "end_turn", "stop", 0},
		{"max_tokens", `{"content":"ok"}`, "max_tokens", "length", 0},
		{"大写", `{"content":"ok"}`, "STOP", "stop", 0},
		{"未知值透传", `{"content":"ok"}`, "vendor_x", "vendor_x", 0},
		{"tool_use 走无索引完整工具批", `{"tool_calls":[` + call + `]}`, "tool_use", "tool_calls", 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":%s,\"finish_reason\":%q}]}\n\ndata: [DONE]\n\n", tt.delta, tt.finish)
			}))
			defer server.Close()
			client, err := NewOpenAIWithOptions(agentllm.WithAPIKey("test"), agentllm.WithBaseURL(server.URL))
			require.NoError(t, err)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			chunks, err := client.CompleteStream(ctx, &agentllm.CompletionRequest{Messages: []agentllm.Message{agentllm.UserMessage("q")}})
			require.NoError(t, err)
			var last *agentllm.StreamChunk
			for chunk := range chunks {
				last = chunk
			}
			require.NotNil(t, last)
			require.NoError(t, last.Error)
			require.Equal(t, tt.want, last.FinishReason)
			require.Len(t, last.ToolCalls, tt.wantCalls)
		})
	}
}
