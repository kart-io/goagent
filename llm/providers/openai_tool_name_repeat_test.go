package providers

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
)

// 有的兼容网关在每个工具分片里重复完整函数名；名称按已声明工具识别，不拼成 "lookuplookup"。
func TestToolStreamRepeatedNameNotConcatenated(t *testing.T) {
	cases := []struct {
		name   string
		frames []string
		want   string
	}{
		{"name repeated every chunk", []string{
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"a","type":"function","function":{"name":"lookup","arguments":"{\"q\":"}}]}}]}`,
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"name":"lookup","arguments":"1}"}}]},"finish_reason":"tool_calls"}]}`,
		}, "lookup"},
		{"name repeated in three chunks", []string{
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"a","type":"function","function":{"name":"lookup","arguments":"{\"q\""}}]}}]}`,
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"name":"lookup","arguments":":"}}]}}]}`,
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"name":"lookup","arguments":"1}"}}]},"finish_reason":"tool_calls"}]}`,
		}, "lookup"},
		{"name split across chunks", []string{
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"a","type":"function","function":{"name":"look","arguments":"{\"q\":"}}]}}]}`,
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"name":"up","arguments":"1}"}}]},"finish_reason":"tool_calls"}]}`,
		}, "lookup"},
		{"repeated name whose doubling is declared", []string{
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"a","type":"function","function":{"name":"go","arguments":"{\"q\":"}}]}}]}`,
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"name":"go","arguments":"1}"}}]},"finish_reason":"tool_calls"}]}`,
		}, "gogo"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				for _, frame := range c.frames {
					_, _ = fmt.Fprintf(w, "data: %s\n\n", frame)
				}
				_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			}))
			defer server.Close()
			provider, err := NewOpenAIWithOptions(llm.WithAPIKey("test"), llm.WithBaseURL(server.URL))
			require.NoError(t, err)
			tools := []interfaces.Tool{
				&mockTool{name: "lookup", schema: map[string]any{"type": "object"}},
				&mockTool{name: "go", schema: map[string]any{"type": "object"}},
				&mockTool{name: "gogo", schema: map[string]any{"type": "object"}},
			}
			stream, err := provider.CompleteToolsStream(context.Background(),
				&llm.CompletionRequest{Messages: []llm.Message{llm.UserMessage("q")}}, tools)
			require.NoError(t, err)
			var final *llm.StreamChunk
			for chunk := range stream {
				if chunk.Done {
					final = chunk
				}
			}
			require.NotNil(t, final)
			require.NoError(t, final.Error)
			require.Len(t, final.ToolCalls, 1)
			require.Equal(t, c.want, final.ToolCalls[0].Function.Name)
			require.Equal(t, `{"q":1}`, final.ToolCalls[0].Function.Arguments)
		})
	}
}
