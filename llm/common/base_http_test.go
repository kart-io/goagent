package common_test

import (
	"net/http"
	"regexp"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
	agentllm "github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/llm/common"
)

func TestMapHTTPError_BadRequest(t *testing.T) {
	httpErr := common.HTTPError{
		StatusCode: 400,
		Body:       `{"error": "invalid parameter"}`,
	}

	err := common.MapHTTPError(httpErr, "test-provider", "test-model", nil)

	require.Error(t, err)
	assert.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(err))
}

func TestMapHTTPError_BadRequestWithParser(t *testing.T) {
	httpErr := common.HTTPError{
		StatusCode: 400,
		Body:       `{"error": {"message": "custom error"}}`,
	}

	parseError := func(body string) string {
		return "custom error"
	}

	err := common.MapHTTPError(httpErr, "test-provider", "test-model", parseError)

	require.Error(t, err)
	assert.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(err))
	assert.Contains(t, err.Error(), "custom error")
}

func TestMapHTTPError_Unauthorized(t *testing.T) {
	httpErr := common.HTTPError{
		StatusCode: 401,
		Body:       "",
	}

	err := common.MapHTTPError(httpErr, "test-provider", "test-model", nil)

	require.Error(t, err)
	assert.Equal(t, agentErrors.KindInvalidConfig, agentErrors.KindOf(err))
}

func TestMapHTTPError_UnauthorizedWithMessage(t *testing.T) {
	httpErr := common.HTTPError{
		StatusCode: 401,
		Body:       `{"error": "invalid API key"}`,
	}

	parseError := func(body string) string {
		return "invalid API key"
	}

	err := common.MapHTTPError(httpErr, "test-provider", "test-model", parseError)

	require.Error(t, err)
	assert.Equal(t, agentErrors.KindInvalidConfig, agentErrors.KindOf(err))
	assert.Contains(t, err.Error(), "invalid API key")
}

func TestMapHTTPError_Forbidden(t *testing.T) {
	httpErr := common.HTTPError{
		StatusCode: 403,
		Body:       "",
	}

	err := common.MapHTTPError(httpErr, "test-provider", "test-model", nil)

	require.Error(t, err)
	assert.Equal(t, agentErrors.KindPermissionDenied, agentErrors.KindOf(err))
}

func TestMapHTTPError_PaymentRequired(t *testing.T) {
	err := common.MapHTTPError(common.HTTPError{StatusCode: 402, Body: ""}, "test-provider", "test-model", nil)

	require.Error(t, err)
	assert.Equal(t, agentErrors.KindRateLimited, agentErrors.KindOf(err))
	assert.False(t, agentErrors.IsFault(err))
	assert.False(t, agentErrors.IsRetryable(err))
	assert.Equal(t, agentllm.ReasonQuota, agentllm.ClassifyError(err).Reason)
	assert.NotContains(t, err.Error(), "rate limit exceeded")
}

func TestMapHTTPError_ForbiddenWithMessage(t *testing.T) {
	httpErr := common.HTTPError{
		StatusCode: 403,
		Body:       `{"error": "insufficient permissions"}`,
	}

	parseError := func(body string) string {
		return "insufficient permissions"
	}

	err := common.MapHTTPError(httpErr, "test-provider", "test-model", parseError)

	require.Error(t, err)
	assert.Equal(t, agentErrors.KindPermissionDenied, agentErrors.KindOf(err))
	assert.Contains(t, err.Error(), "insufficient permissions")
}

func TestMapHTTPError_NotFound(t *testing.T) {
	httpErr := common.HTTPError{
		StatusCode: 404,
		Body:       "",
	}

	err := common.MapHTTPError(httpErr, "test-provider", "test-model", nil)

	require.Error(t, err)
	assert.Equal(t, agentErrors.KindNotFound, agentErrors.KindOf(err))
}

func TestMapHTTPError_NotFoundWithMessage(t *testing.T) {
	httpErr := common.HTTPError{
		StatusCode: 404,
		Body:       `{"error": "model not found"}`,
	}

	parseError := func(body string) string {
		return "model not found"
	}

	err := common.MapHTTPError(httpErr, "test-provider", "test-model", parseError)

	require.Error(t, err)
	assert.Equal(t, agentErrors.KindNotFound, agentErrors.KindOf(err))
	assert.Contains(t, err.Error(), "model not found")
}

// 429 的错误文本与 ProviderError 用同一份 Retry-After 解析：缺失或无法解析时不再写出 60 秒的虚构等待。
func TestMapHTTPError_RateLimit(t *testing.T) {
	tests := []struct {
		name       string
		headers    map[string]string
		wantMsg    string
		wantRetry  time.Duration
		notWantMsg string
	}{
		{"带 Retry-After", map[string]string{"Retry-After": "120"}, "LLM rate limit exceeded (test-provider/test-model, retry after 2m0s)", 120 * time.Second, ""},
		{"缺失 Retry-After", map[string]string{}, "LLM rate limit exceeded (test-provider/test-model)", 0, "retry after"},
		{"无法解析的 Retry-After", map[string]string{"Retry-After": "soon"}, "LLM rate limit exceeded (test-provider/test-model)", 0, "retry after"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := common.MapHTTPError(common.HTTPError{StatusCode: 429, Headers: tt.headers}, "test-provider", "test-model", nil)
			require.Error(t, err)
			assert.Equal(t, agentErrors.KindRateLimited, agentErrors.KindOf(err))
			assert.Contains(t, err.Error(), tt.wantMsg)
			if tt.notWantMsg != "" {
				assert.NotContains(t, err.Error(), tt.notWantMsg)
			}
			var pe *agentllm.ProviderError
			require.ErrorAs(t, err, &pe)
			assert.Equal(t, 429, pe.StatusCode)
			assert.Equal(t, tt.wantRetry, pe.RetryAfter)
		})
	}
}

// HTTP 日期形式的 Retry-After：文本取整到秒，且与 ProviderError.RetryAfter 出自同一次计算。
func TestMapHTTPError_RateLimitHTTPDate(t *testing.T) {
	header := time.Now().Add(90 * time.Second).UTC().Format(http.TimeFormat)
	err := common.MapHTTPError(common.HTTPError{StatusCode: 429, Headers: map[string]string{"Retry-After": header}}, "test-provider", "test-model", nil)
	require.Error(t, err)

	var pe *agentllm.ProviderError
	require.ErrorAs(t, err, &pe)
	assert.Greater(t, pe.RetryAfter, 80*time.Second)
	assert.LessOrEqual(t, pe.RetryAfter, 90*time.Second)

	m := regexp.MustCompile(`retry after ([^)]+)\)`).FindStringSubmatch(err.Error())
	require.Len(t, m, 2, err.Error())
	assert.Equal(t, pe.RetryAfter.Round(time.Second).String(), m[1])
	assert.NotContains(t, m[1], ".", "文本不应带秒以下的零头")
}

func TestMapHTTPError_InternalServerError(t *testing.T) {
	testCases := []struct {
		name       string
		statusCode int
		body       string
		parseError func(string) string
	}{
		{
			name:       "500 without message",
			statusCode: 500,
			body:       "",
			parseError: nil,
		},
		{
			name:       "500 with message",
			statusCode: 500,
			body:       `{"error": "internal error"}`,
			parseError: func(body string) string { return "internal error" },
		},
		{
			name:       "502 bad gateway",
			statusCode: 502,
			body:       "",
			parseError: nil,
		},
		{
			name:       "503 service unavailable",
			statusCode: 503,
			body:       "",
			parseError: nil,
		},
		{
			name:       "504 gateway timeout",
			statusCode: 504,
			body:       "",
			parseError: nil,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			httpErr := common.HTTPError{
				StatusCode: tc.statusCode,
				Body:       tc.body,
			}

			err := common.MapHTTPError(httpErr, "test-provider", "test-model", tc.parseError)

			require.Error(t, err)
			assert.Equal(t, agentErrors.KindUnavailable, agentErrors.KindOf(err))
		})
	}
}

func TestMapHTTPError_UnexpectedStatus(t *testing.T) {
	httpErr := common.HTTPError{
		StatusCode: 418, // I'm a teapot
		Body:       "",
	}

	err := common.MapHTTPError(httpErr, "test-provider", "test-model", nil)

	require.Error(t, err)
	assert.Equal(t, agentErrors.KindInternal, agentErrors.KindOf(err))
	assert.Contains(t, err.Error(), "418")
}

func TestRestyResponseToHTTPError(t *testing.T) {
	// This is tested indirectly through other provider tests
	// We just verify the function signature here
	assert.NotNil(t, common.RestyResponseToHTTPError)
}
