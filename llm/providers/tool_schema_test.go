package providers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	agentllm "github.com/kart-io/goagent/llm"
)

// toolSchemaAdapter 把三个 provider 的工具转换入口统一成 schema 序列化结果或错误。
type toolSchemaAdapter struct {
	name    string
	convert func(t *testing.T, tool interfaces.Tool) (any, error)
}

func toolSchemaAdapters(t *testing.T) []toolSchemaAdapter {
	t.Helper()
	anth := newTestAnthropic(t, "http://127.0.0.1:0")
	oai, err := NewOpenAIWithOptions(agentllm.WithAPIKey("test-key"))
	require.NoError(t, err)
	gem, err := NewGeminiWithOptions(agentllm.WithAPIKey("test-key"))
	require.NoError(t, err)
	return []toolSchemaAdapter{
		{"anthropic", func(t *testing.T, tool interfaces.Tool) (any, error) {
			params, err := anth.params(&agentllm.CompletionRequest{Messages: []agentllm.Message{{Role: "user", Content: "hi"}}}, []interfaces.Tool{tool})
			if err != nil {
				return nil, err
			}
			return params.Tools[0].OfTool.InputSchema.Properties, nil
		}},
		{"openai", func(t *testing.T, tool interfaces.Tool) (any, error) {
			functions, err := oai.convertToolsToFunctions([]interfaces.Tool{tool})
			if err != nil {
				return nil, err
			}
			return functions[0].Parameters.(map[string]any)["properties"], nil
		}},
		{"gemini", func(t *testing.T, tool interfaces.Tool) (any, error) {
			functions, err := gem.convertToolsToFunctions([]interfaces.Tool{tool})
			if err != nil {
				return nil, err
			}
			return functions[0].ParametersJsonSchema.(map[string]any)["properties"], nil
		}},
	}
}

func TestToolSchemaParsing_AllProvidersAgree(t *testing.T) {
	const valid = `{"type":"object","properties":{"q":{"type":"string"}},"required":["q"]}`
	tests := []struct {
		name      string
		schema    string
		wantErr   bool
		wantProps map[string]any
	}{
		{name: "合法 schema 保留 properties", schema: valid, wantProps: map[string]any{"q": map[string]any{"type": "string"}}},
		{name: "空串视为无参数", schema: "", wantProps: map[string]any{}},
		{name: "纯空白视为无参数", schema: " \n\t", wantProps: map[string]any{}},
		{name: "非法 JSON 返回错误", schema: `{"type":"object",`, wantErr: true},
		{name: "非 JSON 文本返回错误", schema: `not json`, wantErr: true},
		{name: "null 返回错误", schema: `null`, wantErr: true},
		{name: "数组返回错误", schema: `[1,2]`, wantErr: true},
		{name: "标量返回错误", schema: `"object"`, wantErr: true},
	}
	for _, ad := range toolSchemaAdapters(t) {
		for _, tt := range tests {
			t.Run(ad.name+"/"+tt.name, func(t *testing.T) {
				tool := schemaTool{mockTool: &mockTool{name: "lookup", description: "d"}, schema: tt.schema}
				got, err := ad.convert(t, tool)
				if tt.wantErr {
					require.Error(t, err)
					require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidInput), "错误类型应为 InvalidInput: %v", err)
					require.Contains(t, err.Error(), "lookup")
					return
				}
				require.NoError(t, err)
				require.Equal(t, tt.wantProps, got)
			})
		}
	}
}

// 无 properties 的合法对象与空对象 `{}` 在 openai/anthropic 保持原有透传行为，不属于统一错误范围。
func TestToolSchemaParsing_EmptyObjectKeepsPassThrough(t *testing.T) {
	for _, ad := range toolSchemaAdapters(t) {
		if ad.name == "gemini" {
			continue
		}
		t.Run(ad.name, func(t *testing.T) {
			tool := schemaTool{mockTool: &mockTool{name: "lookup"}, schema: `{}`}
			_, err := ad.convert(t, tool)
			require.NoError(t, err)
		})
	}
}

// 非法 schema 必须在发出任何上游请求之前返回错误，不能先打到服务端再失败。
func TestToolSchemaParsing_RejectsBeforeNetwork(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(server.Close)

	clients := []struct {
		name string
		new  func() (agentllm.ToolStreamClient, error)
	}{
		{"anthropic", func() (agentllm.ToolStreamClient, error) { return newTestAnthropic(t, server.URL), nil }},
		{"openai", func() (agentllm.ToolStreamClient, error) {
			return NewOpenAIWithOptions(agentllm.WithAPIKey("k"), agentllm.WithBaseURL(server.URL))
		}},
		{"deepseek", func() (agentllm.ToolStreamClient, error) {
			return NewDeepSeekWithOptions(agentllm.WithAPIKey("k"), agentllm.WithBaseURL(server.URL))
		}},
		{"gemini", func() (agentllm.ToolStreamClient, error) {
			return NewGeminiWithOptions(agentllm.WithAPIKey("k"), agentllm.WithBaseURL(server.URL))
		}},
	}
	req := &agentllm.CompletionRequest{Messages: []agentllm.Message{{Role: "user", Content: "hi"}}}
	tool := schemaTool{mockTool: &mockTool{name: "lookup", description: "d"}, schema: `not json`}
	for _, c := range clients {
		t.Run(c.name, func(t *testing.T) {
			client, err := c.new()
			require.NoError(t, err)
			stream, err := client.CompleteToolsStream(context.Background(), req, []interfaces.Tool{tool})
			require.Error(t, err)
			require.Nil(t, stream)
			require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidInput), "错误类型应为 InvalidInput: %v", err)
			require.Contains(t, err.Error(), "lookup", "错误应来自工具 schema 解析")
			require.Zero(t, hits.Load(), "不应发出上游请求")
		})
	}
}
