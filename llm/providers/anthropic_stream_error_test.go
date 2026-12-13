package providers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/constants"
	agentErrors "github.com/kart-io/goagent/errors"
	agentllm "github.com/kart-io/goagent/llm"
)

// HTTP 200 之后经 SSE error 事件报告的失败按 error.type 分类，与同类型的 HTTP 错误响应一致。
func TestAnthropicStreamErrorEventClassifiedByType(t *testing.T) {
	cases := []struct {
		errType   string
		kind      agentErrors.Kind
		retryable bool
		reason    agentllm.ErrorReason
	}{
		{"overloaded_error", agentErrors.KindUnavailable, true, agentllm.ReasonServer},
		{"api_error", agentErrors.KindUnavailable, true, agentllm.ReasonServer},
		{"timeout_error", agentErrors.KindUnavailable, true, agentllm.ReasonServer},
		{"rate_limit_error", agentErrors.KindRateLimited, true, agentllm.ReasonRateLimit},
		{"billing_error", agentErrors.KindRateLimited, false, agentllm.ReasonQuota},
		{"invalid_request_error", agentErrors.KindInvalidInput, false, agentllm.ReasonBadRequest},
		{"authentication_error", agentErrors.KindInvalidConfig, false, agentllm.ReasonAuth},
		{"permission_error", agentErrors.KindPermissionDenied, false, agentllm.ReasonAuth},
		{"not_found_error", agentErrors.KindNotFound, false, agentllm.ReasonNotFound},
		{"request_too_large", agentErrors.KindInvalidInput, false, agentllm.ReasonContextLength},
		// 未登记的类型保持 SDK 给出的 200，归为内部错误。
		{"unlisted_error", agentErrors.KindInternal, false, agentllm.ReasonUnknown},
	}
	positions := []struct {
		name   string
		before []anthropicEvent
	}{
		{"first event", nil},
		{"after deltas", textEvents[:4]},
	}
	for _, pos := range positions {
		for _, c := range cases {
			t.Run(pos.name+"/"+c.errType, func(t *testing.T) {
				events := append(append([]anthropicEvent{}, pos.before...), anthropicEvent{
					"error",
					fmt.Sprintf(`{"type":"error","error":{"type":%q,"message":"stream failed"}}`, c.errType),
				})
				server := anthropicServer(t, events, nil)
				defer server.Close()
				stream, err := newTestAnthropic(t, server.URL).CompleteStream(context.Background(),
					&agentllm.CompletionRequest{Messages: []agentllm.Message{{Role: constants.RoleUser, Content: "q"}}})
				if err == nil {
					_, final := drain(t, stream)
					require.NotNil(t, final)
					err = final.Error
				}
				require.Error(t, err)
				assert.Equal(t, c.kind, agentErrors.KindOf(err), "Kind")
				assert.Equal(t, c.retryable, agentErrors.IsRetryable(err), "IsRetryable")
				class := agentllm.ClassifyError(err)
				assert.Equal(t, c.reason, class.Reason, "Reason")
				assert.Equal(t, c.retryable, class.Retryable, "Class.Retryable")
				assert.Equal(t, c.errType == "request_too_large", class.ShouldCompress, "ShouldCompress")
			})
		}
	}
}

// 真实的 HTTP 错误响应保留自身状态码，不按 error.type 改写。
func TestAnthropicHTTPErrorKeepsStatusRegardlessOfType(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprint(w, `{"type":"error","error":{"type":"api_error","message":"bad"}}`)
	}))
	defer server.Close()
	_, err := newTestAnthropic(t, server.URL).CompleteStream(context.Background(),
		&agentllm.CompletionRequest{Messages: []agentllm.Message{{Role: constants.RoleUser, Content: "q"}}})
	require.Error(t, err)
	var pe *agentllm.ProviderError
	require.True(t, errors.As(err, &pe))
	assert.Equal(t, http.StatusBadRequest, pe.StatusCode)
	assert.False(t, agentErrors.IsRetryable(err))
}
