package llm

import (
	"context"
	"errors"
	"io"
	"net"
	"slices"
	"strings"
	"syscall"
	"time"

	agentErrors "github.com/kart-io/goagent/errors"
)

// ProviderError carries the information from a model service failure that is
// used to decide on retries; it is constructed by the Provider. Callers rely on
// it rather than on any SDK error type. Its Error text is the same as Err's.
type ProviderError struct {
	// StatusCode is the HTTP status code; 0 means no response was received, or the
	// stream broke after the response started. A provider that reports a typed
	// error event after the response started sets the status the same error type
	// carries on a non-streaming response. Gemini's invalid API key error
	// (reason API_KEY_INVALID) arrives as 400 and is reported as 401.
	StatusCode int
	// RetryAfter is the wait duration suggested by the server; 0 means none was
	// given.
	RetryAfter time.Duration
	// QuotaExhausted reports that the account quota or plan usage is exhausted
	// (such as OpenAI's insufficient_quota). Servers often return it as 429, but it
	// requires a top-up or quota recovery, so short-term retries will not succeed.
	// A 402 status is treated as exhausted quota whether or not this is set.
	QuotaExhausted bool
	Err            error
}

// Error implements the error interface. Zero-value and nil ProviderErrors are
// safe to format without panicking (K-19).
func (e *ProviderError) Error() string {
	if e == nil || e.Err == nil {
		return "provider error"
	}
	return e.Err.Error()
}

// Unwrap returns the underlying provider error.
func (e *ProviderError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// statusKinds is the only HTTP status to Kind mapping; 5xx is KindUnavailable
// and any other unlisted status is KindInternal. 402 (payment required) is
// KindRateLimited like exhausted quota: not a fault, and not retryable.
var statusKinds = map[int]agentErrors.Kind{
	400: agentErrors.KindInvalidInput,
	401: agentErrors.KindInvalidConfig,
	402: agentErrors.KindRateLimited,
	403: agentErrors.KindPermissionDenied,
	404: agentErrors.KindNotFound,
	413: agentErrors.KindInvalidInput,
	422: agentErrors.KindInvalidInput,
	429: agentErrors.KindRateLimited,
}

// ErrorKind maps failures known at the provider boundary to the framework's
// orthogonal error kinds without changing the original cause chain.
func (e *ProviderError) ErrorKind() agentErrors.Kind {
	if e == nil {
		return agentErrors.KindInternal
	}
	switch {
	case e.StatusCode >= 500 && e.StatusCode <= 599:
		return agentErrors.KindUnavailable
	case e.StatusCode != 0:
		if kind, ok := statusKinds[e.StatusCode]; ok {
			return kind
		}
		return agentErrors.KindInternal
	case errors.Is(e.Err, context.Canceled):
		return agentErrors.KindCanceled
	case errors.Is(e.Err, context.DeadlineExceeded):
		return agentErrors.KindTimeout
	}
	var coded agentErrors.Kinded
	if errors.As(e.Err, &coded) {
		return coded.ErrorKind()
	}
	var netErr net.Error
	if errors.As(e.Err, &netErr) && netErr.Timeout() {
		return agentErrors.KindTimeout
	}
	return agentErrors.KindInternal
}

// Retryable reports whether the failure may go away on retry: 429, 5xx, and
// transient connection errors (network timeouts, including dial and
// http.Client timeouts, connection refused or reset, unexpected connection
// close, temporary DNS failures). Exhausted quota, other 4xx, cancellation and
// context deadlines, certificate and TLS errors, nonexistent domains, and
// protocol or decoding errors are not retryable.
func (e *ProviderError) Retryable() bool {
	switch {
	case e.QuotaExhausted:
		return false
	case e.StatusCode == 429 || (e.StatusCode >= 500 && e.StatusCode <= 599):
		return true
	case e.StatusCode != 0 || contextEnded(e.Err):
		return false
	}
	// 只按白名单判断：*url.Error 总是实现 net.Error，不能据此认定为连接层的暂时性错误。
	var dnsErr *net.DNSError
	if errors.As(e.Err, &dnsErr) {
		return !dnsErr.IsNotFound && (dnsErr.IsTimeout || dnsErr.IsTemporary)
	}
	var netErr net.Error
	if errors.As(e.Err, &netErr) && netErr.Timeout() {
		return true
	}
	for _, transient := range []error{syscall.ECONNREFUSED, syscall.ECONNRESET, syscall.ECONNABORTED, syscall.EPIPE, io.ErrUnexpectedEOF, io.EOF} {
		if errors.Is(e.Err, transient) {
			return true
		}
	}
	return false
}

// contextEnded 判断 err 是否来自 ctx 取消或到期。标准库的拨号超时与 http.Client.Timeout 错误
// 也声明自己匹配 context.DeadlineExceeded，但错误树中没有该值本身，它们是网络超时。
func contextEnded(err error) bool {
	if errors.Is(err, context.Canceled) {
		return true
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var netErr net.Error
	return containsDeadline(err) || !errors.As(err, &netErr) || !netErr.Timeout()
}

func containsDeadline(err error) bool {
	if err == context.DeadlineExceeded {
		return true
	}
	switch e := err.(type) {
	case interface{ Unwrap() error }:
		return containsDeadline(e.Unwrap())
	case interface{ Unwrap() []error }:
		return slices.ContainsFunc(e.Unwrap(), containsDeadline)
	}
	return false
}

// ErrorReason classifies a model request failure.
type ErrorReason string

const (
	ReasonRateLimit     ErrorReason = "rate_limit"
	ReasonQuota         ErrorReason = "quota"
	ReasonServer        ErrorReason = "server"
	ReasonNetwork       ErrorReason = "network"
	ReasonContextLength ErrorReason = "context_length"
	ReasonAuth          ErrorReason = "auth"
	ReasonNotFound      ErrorReason = "not_found"
	ReasonBadRequest    ErrorReason = "bad_request"
	ReasonCanceled      ErrorReason = "canceled"
	ReasonUnknown       ErrorReason = "unknown"
)

// ClassifiedError is the classification and recovery hints for a model request
// failure. The hints are only advisory for recovery strategies; the caller
// decides whether to retry, compress, or fall back.
type ClassifiedError struct {
	Reason ErrorReason
	// Retryable reports that retrying as is may succeed (consistent with
	// ProviderError.Retryable).
	Retryable bool
	// ShouldCompress reports that the request exceeded the context window and
	// retrying with shorter messages may succeed.
	ShouldCompress bool
	// ShouldFallback reports that switching to another model or provider may
	// succeed (rate limiting, exhausted quota, server errors, authentication
	// failures, model not found).
	ShouldFallback bool
}

// contextLengthMarkers 是各提供方表示超出上下文窗口的错误片段（小写）。
var contextLengthMarkers = []string{
	"context_length_exceeded", "maximum context length", "context length", "context window",
	"prompt is too long", "too many tokens", "input is too long", "reduce the length",
}

// contextLengthStatuses 是允许按错误文本判为上下文超长的状态码；限流、服务端等状态码已说明原因，
// 其文本里的同类片段（如 Bedrock 限流的 "Too many tokens"）不改变分类。0 表示没有状态码。
var contextLengthStatuses = map[int]bool{0: true, 400: true, 413: true, 422: true}

// ErrorClassifier optionally overrides or extends ClassifyError for custom
// gateways or provider-specific error formats. Returning handled=true stops
// further classification.
type ErrorClassifier func(err error) (classified ClassifiedError, handled bool)

// ClassifyErrorWith runs custom classifiers first and falls back to the
// built-in ClassifyError rules.
func ClassifyErrorWith(err error, classifiers ...ErrorClassifier) ClassifiedError {
	for _, fn := range classifiers {
		if fn == nil {
			continue
		}
		if c, handled := fn(err); handled {
			return c
		}
	}
	return ClassifyError(err)
}

// ClassifyError classifies a model request error, reusing ProviderError's
// status code and transience checks. Context-length wording in the error text
// counts only without a status code or with 400, 413, or 422; a 429 or 5xx is
// classified by its status whatever the text says.
func ClassifyError(err error) ClassifiedError {
	switch {
	case err == nil:
		return ClassifiedError{Reason: ReasonUnknown}
	case contextEnded(err):
		return ClassifiedError{Reason: ReasonCanceled}
	}
	var pe *ProviderError
	isProvider := errors.As(err, &pe)
	if !isProvider || contextLengthStatuses[pe.StatusCode] {
		text := strings.ToLower(err.Error())
		for _, marker := range contextLengthMarkers {
			if strings.Contains(text, marker) {
				return ClassifiedError{Reason: ReasonContextLength, ShouldCompress: true}
			}
		}
	}
	if !isProvider {
		return ClassifiedError{Reason: ReasonUnknown}
	}
	c := ClassifiedError{Retryable: pe.Retryable()}
	switch {
	case pe.QuotaExhausted || pe.StatusCode == 402:
		c.Reason, c.ShouldFallback = ReasonQuota, true
	case pe.StatusCode == 429:
		c.Reason, c.ShouldFallback = ReasonRateLimit, true
	case pe.StatusCode >= 500 && pe.StatusCode <= 599:
		c.Reason, c.ShouldFallback = ReasonServer, true
	case pe.StatusCode == 401 || pe.StatusCode == 403:
		c.Reason, c.ShouldFallback = ReasonAuth, true
	case pe.StatusCode == 404:
		c.Reason, c.ShouldFallback = ReasonNotFound, true
	case pe.StatusCode == 413:
		c.Reason, c.ShouldCompress = ReasonContextLength, true
	case pe.StatusCode >= 400 && pe.StatusCode <= 499:
		c.Reason = ReasonBadRequest
	case c.Retryable:
		c.Reason = ReasonNetwork
	default:
		c.Reason = ReasonUnknown
	}
	return c
}
