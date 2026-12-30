package providers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/sashabaranov/go-openai"
	"google.golang.org/genai"

	agentErrors "github.com/kart-io/goagent/errors"
	agentllm "github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/llm/internal/common"
)

// wrapProviderError 保留 SDK 原因与恢复提示；外层错误先于 cause 被 errors.As 命中，可重试判断须取自 cause。
func wrapProviderError(provider, model string, cause *agentllm.ProviderError) *agentErrors.Error {
	retry := cause.Retryable()
	return &agentErrors.Error{
		Kind:    cause.ErrorKind(),
		Message: fmt.Sprintf("模型请求失败 (%s/%s)", provider, model),
		Err:     cause,
		Retry:   &retry,
	}
}

// clientTimeout 把 http.Client.Timeout 到期产生的裸 context.DeadlineExceeded 标成网络超时。
// 传输层不是 *http.Transport 时，标准库用两个计时器执行同一个超时，先到的若是 ctx，错误就与调用方截止时间到期无法区分；
// 调用方的 ctx 仍有效时，到期的只能是客户端超时。
func clientTimeout(ctx context.Context, err error) error {
	if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
		return clientTimeoutError{message: err.Error()}
	}
	return err
}

// clientTimeoutError 与标准库的客户端超时错误一致：匹配 context.DeadlineExceeded，但错误树中没有该值本身。
type clientTimeoutError struct{ message string }

func (e clientTimeoutError) Error() string      { return e.message }
func (clientTimeoutError) Timeout() bool        { return true }
func (clientTimeoutError) Temporary() bool      { return true }
func (clientTimeoutError) Is(target error) bool { return target == context.DeadlineExceeded }

type retryAfterKey struct{}

// withRetryAfterSlot 让 retryAfterDoer 把本次请求的 Retry-After 写回调用方；go-openai 的错误类型不带响应头。
func withRetryAfterSlot(ctx context.Context) (context.Context, *time.Duration) {
	slot := new(time.Duration)
	return context.WithValue(ctx, retryAfterKey{}, slot), slot
}

type retryAfterDoer struct{ next openai.HTTPDoer }

func (d retryAfterDoer) Do(req *http.Request) (*http.Response, error) {
	resp, err := d.next.Do(req)
	if err == nil && resp != nil {
		if header := resp.Header.Get("Retry-After"); header != "" {
			if slot, ok := req.Context().Value(retryAfterKey{}).(*time.Duration); ok {
				// wallclock: Retry-After 的 HTTP 日期以服务端真实时间为准。
				*slot = common.RetryAfterDuration(header, time.Now())
			}
		}
	}
	return resp, err
}

func openAIProviderError(err error, retryAfter time.Duration, quotaMarkers []string) *agentllm.ProviderError {
	e := &agentllm.ProviderError{RetryAfter: retryAfter, Err: err}
	var apiErr *openai.APIError
	var reqErr *openai.RequestError
	if errors.As(err, &apiErr) {
		e.StatusCode = apiErr.HTTPStatusCode
		if e.StatusCode == 0 {
			e.StatusCode = openAIStreamErrorStatus(apiErr)
		}
		e.QuotaExhausted = quotaExhausted(apiErr, quotaMarkers)
	} else if errors.As(err, &reqErr) {
		e.StatusCode = reqErr.HTTPStatusCode
	}
	return e
}

// openAIStreamErrorStatuses 是流已开始后 error 帧的 code 或 type 在非流式响应中对应的状态码；
// 这类帧不带 HTTP 状态码，不映射就一律不可重试。
var openAIStreamErrorStatuses = map[string]int{
	"invalid_request_error":   http.StatusBadRequest,
	"context_length_exceeded": http.StatusBadRequest,
	"invalid_api_key":         http.StatusUnauthorized,
	"model_not_found":         http.StatusNotFound,
	"rate_limit_exceeded":     http.StatusTooManyRequests,
	"insufficient_quota":      http.StatusTooManyRequests,
	"server_error":            http.StatusInternalServerError,
	// 以下为 Kimi 的错误类型：https://platform.kimi.com/docs/api/errors
	"content_filter":               http.StatusBadRequest,
	"invalid_authentication_error": http.StatusUnauthorized,
	"incorrect_api_key_error":      http.StatusUnauthorized,
	"permission_denied_error":      http.StatusForbidden,
	"resource_not_found_error":     http.StatusNotFound,
	"engine_overloaded_error":      http.StatusTooManyRequests,
	"rate_limit_reached_error":     http.StatusTooManyRequests,
	kimiQuotaError:                 http.StatusTooManyRequests,
	"unexpected_output":            http.StatusInternalServerError,
	"server_unavailable":           http.StatusServiceUnavailable,
}

// kimiQuotaError 是 Kimi 欠费、停用或额度不足时的错误类型，重试无用。
const kimiQuotaError = "exceeded_current_quota_error"

// openAIStreamErrorStatus 先查 code 再查 type；数字 code 在 400–599 时本身就是状态码（OpenRouter 如此）。
// code 更具体，如 type 为 invalid_request_error、code 为 invalid_api_key。
func openAIStreamErrorStatus(e *openai.APIError) int {
	if code, ok := e.Code.(int); ok && code >= 400 && code < 600 {
		return code
	}
	if code, _ := e.Code.(string); openAIStreamErrorStatuses[code] != 0 {
		return openAIStreamErrorStatuses[code]
	}
	return openAIStreamErrorStatuses[e.Type]
}

// quotaExhausted 识别 OpenAI 兼容服务的额度耗尽。OpenAI 以 insufficient_quota 标在 code 或 type 上；
// 消息里的 "exceeded your current quota" 不能作依据，Gemini 的按分钟限流也这样写。
// 特定提供方可通过 quotaMarkers 补充专有消息片段（如 MiniMax 的 2056）。
func quotaExhausted(e *openai.APIError, quotaMarkers []string) bool {
	if code, _ := e.Code.(string); code == "insufficient_quota" || e.Type == "insufficient_quota" || e.Type == kimiQuotaError {
		return true
	}
	for _, m := range quotaMarkers {
		if strings.Contains(e.Message, m) {
			return true
		}
	}
	return false
}

// geminiProviderError 保留状态码与 RetryInfo；无效 API key 的 400 改记为 401，与其他提供方的凭据错误一致。
func geminiProviderError(err error) *agentllm.ProviderError {
	e := &agentllm.ProviderError{Err: err}
	var apiErr genai.APIError
	var apiErrPtr *genai.APIError
	var details []map[string]any
	if errors.As(err, &apiErr) {
		e.StatusCode, details = apiErr.Code, apiErr.Details
	} else if errors.As(err, &apiErrPtr) && apiErrPtr != nil {
		e.StatusCode, details = apiErrPtr.Code, apiErrPtr.Details
	}
	e.RetryAfter = geminiRetryDelay(details)
	if e.StatusCode == http.StatusBadRequest && geminiErrorReason(details) == "API_KEY_INVALID" {
		e.StatusCode = http.StatusUnauthorized
	}
	return e
}

// geminiErrorReason 读取 google.rpc.ErrorInfo 的 reason。
func geminiErrorReason(details []map[string]any) string {
	for _, d := range details {
		if kind, _ := d["@type"].(string); strings.HasSuffix(kind, "google.rpc.ErrorInfo") {
			if reason, _ := d["reason"].(string); reason != "" {
				return reason
			}
		}
	}
	return ""
}

// geminiRetryDelay 读取 google.rpc.RetryInfo 的 retryDelay（如 "30s"）。
func geminiRetryDelay(details []map[string]any) time.Duration {
	for _, d := range details {
		if kind, _ := d["@type"].(string); !strings.HasSuffix(kind, "google.rpc.RetryInfo") {
			continue
		}
		if delay, _ := d["retryDelay"].(string); delay != "" {
			if v, err := time.ParseDuration(delay); err == nil && v > 0 {
				return v
			}
		}
	}
	return 0
}
