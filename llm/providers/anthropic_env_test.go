package providers

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	agentllm "github.com/kart-io/goagent/llm"
)

// SDK 会从进程环境读取自定义头与凭据；请求只应带宿主显式配置的内容。
func TestAnthropicIgnoresSDKEnvironment(t *testing.T) {
	t.Setenv("ANTHROPIC_CUSTOM_HEADERS", "X-Env-Tenant: 环境租户")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "env-token")
	t.Setenv("ANTHROPIC_API_KEY", "env-key")
	got := make(chan http.Header, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- r.Header.Clone()
		http.Error(w, `{"error":{"message":"stop"}}`, http.StatusBadRequest)
	}))
	defer server.Close()
	client, err := NewAnthropicWithOptions(agentllm.WithAPIKey("host-key"), agentllm.WithBaseURL(server.URL), agentllm.WithModel("m"),
		agentllm.WithCustomHeaders(map[string]string{"X-Tenant": "t1"}))
	require.NoError(t, err)
	_, err = agentllm.Complete(t.Context(), client, &agentllm.CompletionRequest{Messages: []agentllm.Message{agentllm.UserMessage("你好")}})
	require.Error(t, err)
	header := <-got
	require.Equal(t, "t1", header.Get("X-Tenant"))
	require.Empty(t, header.Get("X-Env-Tenant"))
	require.Contains(t, header.Get("Authorization")+header.Get("X-Api-Key"), "host-key")
	require.NotContains(t, header.Get("Authorization")+header.Get("X-Api-Key"), "env-")
}
