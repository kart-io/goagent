package providers_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/llm/internal/common"
	"github.com/kart-io/goagent/llm/providers"
)

const geminiInvalidKeyBody = `{"error":{"code":400,"message":"API key not valid. Please pass a valid API key.","status":"INVALID_ARGUMENT","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"API_KEY_INVALID","domain":"googleapis.com"}]}}`

// 欠费（402）按额度耗尽处理：不可重试、不算故障、建议切换提供方；Gemini 无效 key 虽以 400 返回，按 401 处理。
func Test欠费与无效密钥的错误分类(t *testing.T) {
	newClient := map[string]func(...llm.ClientOption) (llm.Client, error){
		"openai":    func(o ...llm.ClientOption) (llm.Client, error) { return providers.NewOpenAIWithOptions(o...) },
		"deepseek":  func(o ...llm.ClientOption) (llm.Client, error) { return providers.NewDeepSeekWithOptions(o...) },
		"anthropic": func(o ...llm.ClientOption) (llm.Client, error) { return providers.NewAnthropicWithOptions(o...) },
		"gemini":    func(o ...llm.ClientOption) (llm.Client, error) { return providers.NewGeminiWithOptions(o...) },
	}
	cases := []struct {
		name     string
		provider string
		status   int
		body     string
		kind     agentErrors.Kind
		reason   llm.ErrorReason
		fallback bool
		fault    bool
		embed    bool
	}{
		{"openai 402", "openai", 402, `{"error":{"message":"Payment required","type":"invalid_request_error"}}`, agentErrors.KindRateLimited, llm.ReasonQuota, true, false, false},
		{"deepseek 402 余额不足", "deepseek", 402, `{"error":{"message":"Insufficient Balance","type":"unknown_error","code":"invalid_request_error"}}`, agentErrors.KindRateLimited, llm.ReasonQuota, true, false, false},
		{"anthropic 402 billing_error", "anthropic", 402, `{"type":"error","error":{"type":"billing_error","message":"credit balance too low"}}`, agentErrors.KindRateLimited, llm.ReasonQuota, true, false, false},
		{"gemini 402", "gemini", 402, `{"error":{"code":402,"message":"billing","status":"FAILED_PRECONDITION"}}`, agentErrors.KindRateLimited, llm.ReasonQuota, true, false, false},
		{"gemini 无效 key", "gemini", 400, geminiInvalidKeyBody, agentErrors.KindInvalidConfig, llm.ReasonAuth, true, true, false},
		{"deepseek embed 402", "deepseek", 402, `{"error":{"message":"Insufficient Balance"}}`, agentErrors.KindRateLimited, llm.ReasonQuota, true, false, true},
		{"gemini embed 无效 key", "gemini", 400, geminiInvalidKeyBody, agentErrors.KindInvalidConfig, llm.ReasonAuth, true, true, true},
		{"gemini 其他 ErrorInfo 仍是 400", "gemini", 400, `{"error":{"code":400,"message":"bad","status":"INVALID_ARGUMENT","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"API_KEY_SERVICE_BLOCKED"}]}}`, agentErrors.KindInvalidInput, llm.ReasonBadRequest, false, false, false},
		{"gemini 无 details 仍是 400", "gemini", 400, `{"error":{"code":400,"message":"bad","status":"INVALID_ARGUMENT"}}`, agentErrors.KindInvalidInput, llm.ReasonBadRequest, false, false, false},
		{"openai 400 带同名 reason 不受影响", "openai", 400, `{"error":{"message":"API_KEY_INVALID","type":"invalid_request_error"}}`, agentErrors.KindInvalidInput, llm.ReasonBadRequest, false, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			client, err := newClient[tc.provider](llm.WithAPIKey("test"), llm.WithEmbeddingModel("自建向量模型"), llm.WithBaseURL(server.URL))
			require.NoError(t, err)
			if tc.embed {
				_, err = client.(interface {
					Embed(context.Context, string) ([]float32, error)
				}).Embed(context.Background(), "q")
			} else {
				_, err = llm.Complete(context.Background(), client, &llm.CompletionRequest{Messages: []llm.Message{llm.UserMessage("q")}})
			}
			require.Error(t, err)
			require.Equal(t, tc.kind, agentErrors.KindOf(err), "Kind")
			require.Equal(t, tc.fault, agentErrors.IsFault(err), "IsFault")
			require.False(t, agentErrors.IsRetryable(err), "IsRetryable")
			require.False(t, common.IsRetryable(err), "common.IsRetryable")
			class := llm.ClassifyError(err)
			require.Equal(t, tc.reason, class.Reason, "Reason")
			require.Equal(t, tc.fallback, class.ShouldFallback, "ShouldFallback")
			require.False(t, class.Retryable, "Class.Retryable")
			if tc.fault {
				require.Equal(t, "internal error", agentErrors.PublicMessage(err))
			} else if tc.provider == "gemini" {
				// Gemini 返回未外包 *Error 的 ProviderError，公开文案为 Kind 名。
				require.Equal(t, string(tc.kind), agentErrors.PublicMessage(err))
			} else {
				require.Contains(t, agentErrors.PublicMessage(err), "("+tc.provider+"/")
			}
		})
	}
}
