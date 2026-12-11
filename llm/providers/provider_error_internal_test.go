package providers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
	agentllm "github.com/kart-io/goagent/llm"
)

func TestWrapProviderError外层与ProviderError判断一致(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cause *agentllm.ProviderError
		retry bool
	}{
		{"额度耗尽的 429", &agentllm.ProviderError{StatusCode: 429, QuotaExhausted: true, Err: errors.New("quota")}, false},
		{"503", &agentllm.ProviderError{StatusCode: 503, Err: errors.New("busy")}, true},
		{"连接被重置", &agentllm.ProviderError{Err: fmt.Errorf("read: %w", syscall.ECONNRESET)}, true},
		{"400", &agentllm.ProviderError{StatusCode: 400, Err: errors.New("bad")}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := wrapProviderError("openai", "gpt-x", tc.cause)
			require.Equal(t, tc.cause.ErrorKind(), agentErrors.KindOf(err))
			require.Equal(t, tc.retry, tc.cause.Retryable())
			require.Equal(t, tc.retry, agentErrors.IsRetryable(err))
			require.Contains(t, err.Error(), "openai/gpt-x")
		})
	}
}

type statusDoer struct {
	status int
	header string
}

func (d statusDoer) Do(*http.Request) (*http.Response, error) {
	resp := &http.Response{StatusCode: d.status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}
	if d.header != "" {
		resp.Header.Set("Retry-After", d.header)
	}
	return resp, nil
}

// 有些网关在 403、500 等状态码上也返回 Retry-After；只要响应带了这个头就记下。
func TestRetryAfterDoer只要有头就记录(t *testing.T) {
	for _, tc := range []struct {
		status int
		header string
		want   time.Duration
	}{
		{429, "3", 3 * time.Second},
		{503, "3", 3 * time.Second},
		{500, "3", 3 * time.Second},
		{403, "3", 3 * time.Second},
		{500, "", 0},
	} {
		t.Run(fmt.Sprintf("%d/%q", tc.status, tc.header), func(t *testing.T) {
			ctx, slot := withRetryAfterSlot(context.Background())
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://example.invalid", nil)
			require.NoError(t, err)
			resp, err := retryAfterDoer{next: statusDoer{status: tc.status, header: tc.header}}.Do(req)
			require.NoError(t, err)
			resp.Body.Close()
			require.Equal(t, tc.want, *slot)
		})
	}
}
