package llm

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	agentErrors "github.com/kart-io/goagent/errors"
)

func TestProviderErrorRetryable(t *testing.T) {
	for _, tc := range []struct {
		err  *ProviderError
		want bool
	}{
		{&ProviderError{StatusCode: 429, Err: errors.New("x")}, true},
		{&ProviderError{StatusCode: 503, Err: errors.New("x")}, true},
		{&ProviderError{StatusCode: 429, QuotaExhausted: true, Err: errors.New("x")}, false},
		{&ProviderError{StatusCode: 400, Err: errors.New("x")}, false},
		{&ProviderError{StatusCode: 401, Err: errors.New("x")}, false},
		{&ProviderError{StatusCode: 404, Err: errors.New("x")}, false},
		{&ProviderError{Err: urlErr(&net.OpError{Op: "dial", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)})}, true},
		{&ProviderError{Err: urlErr(&net.OpError{Op: "read", Err: os.NewSyscallError("read", syscall.ECONNRESET)})}, true},
		{&ProviderError{Err: urlErr(timeoutError{})}, true},
		{&ProviderError{Err: urlErr(&net.DNSError{Err: "server misbehaving", Name: "api.example.com", IsTemporary: true})}, true},
		{&ProviderError{Err: urlErr(io.EOF)}, true},
		{&ProviderError{Err: fmt.Errorf("read: %w", io.ErrUnexpectedEOF)}, true},
		// *url.Error 总是实现 net.Error，但证书、协议与域名不存在的错误重试也不会消失。
		{&ProviderError{Err: urlErr(&net.DNSError{Err: "no such host", Name: "api.example.com", IsNotFound: true})}, false},
		{&ProviderError{Err: urlErr(x509.UnknownAuthorityError{})}, false},
		{&ProviderError{Err: urlErr(&tls.CertificateVerificationError{Err: x509.HostnameError{Host: "x"}})}, false},
		{&ProviderError{Err: urlErr(tls.RecordHeaderError{Msg: "first record does not look like a TLS handshake"})}, false},
		{&ProviderError{Err: urlErr(errors.New(`unsupported protocol scheme "ftp"`))}, false},
		{&ProviderError{Err: context.Canceled}, false},
		{&ProviderError{Err: fmt.Errorf("wrapped: %w", context.DeadlineExceeded)}, false},
		{&ProviderError{Err: errors.New("decode failure")}, false},
	} {
		require.Equal(t, tc.want, tc.err.Retryable(), tc.err.Err.Error())
	}
	e := &ProviderError{StatusCode: 500, Err: errors.New("server")}
	require.Equal(t, "server", e.Error())
	var target *ProviderError
	require.True(t, errors.As(fmt.Errorf("outer: %w", e), &target))
}

func urlErr(err error) error {
	return &url.Error{Op: "Post", URL: "https://api.example.com/v1", Err: err}
}

type timeoutError struct{}

func (timeoutError) Error() string   { return "i/o timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

func TestClassifyError(t *testing.T) {
	cases := []struct {
		err  error
		want ClassifiedError
	}{
		{&ProviderError{StatusCode: 429, Err: errors.New("slow down")}, ClassifiedError{Reason: ReasonRateLimit, Retryable: true, ShouldFallback: true}},
		{&ProviderError{StatusCode: 503, Err: errors.New("unavailable")}, ClassifiedError{Reason: ReasonServer, Retryable: true, ShouldFallback: true}},
		{&ProviderError{StatusCode: 429, QuotaExhausted: true, Err: errors.New("quota")}, ClassifiedError{Reason: ReasonQuota, ShouldFallback: true}},
		{&ProviderError{StatusCode: 402, Err: errors.New("insufficient balance")}, ClassifiedError{Reason: ReasonQuota, ShouldFallback: true}},
		{&ProviderError{StatusCode: 402, QuotaExhausted: true, Err: errors.New("billing")}, ClassifiedError{Reason: ReasonQuota, ShouldFallback: true}},
		{&ProviderError{StatusCode: 401, Err: errors.New("bad key")}, ClassifiedError{Reason: ReasonAuth, ShouldFallback: true}},
		{&ProviderError{StatusCode: 404, Err: errors.New("no such model")}, ClassifiedError{Reason: ReasonNotFound, ShouldFallback: true}},
		{&ProviderError{StatusCode: 400, Err: errors.New("This model's maximum context length is 128000 tokens")}, ClassifiedError{Reason: ReasonContextLength, ShouldCompress: true}},
		{&ProviderError{StatusCode: 413, Err: errors.New("payload too large")}, ClassifiedError{Reason: ReasonContextLength, ShouldCompress: true}},
		{&ProviderError{StatusCode: 400, Err: errors.New("invalid tool schema")}, ClassifiedError{Reason: ReasonBadRequest}},
		{&ProviderError{Err: io.ErrUnexpectedEOF}, ClassifiedError{Reason: ReasonNetwork, Retryable: true}},
		{fmt.Errorf("wrapped: %w", context.Canceled), ClassifiedError{Reason: ReasonCanceled}},
		{errors.New("prompt is too long: 250000 tokens"), ClassifiedError{Reason: ReasonContextLength, ShouldCompress: true}},
		{errors.New("something odd"), ClassifiedError{Reason: ReasonUnknown}},
	}
	for _, c := range cases {
		if got := ClassifyError(c.err); got != c.want {
			t.Errorf("ClassifyError(%v) = %+v, want %+v", c.err, got, c.want)
		}
	}
}

func TestProviderError显式外层错误码保持优先(t *testing.T) {
	cause := &ProviderError{StatusCode: 429, Err: errors.New("限流")}
	explicit := agentErrors.Wrapf(cause, agentErrors.KindInternal, "LLM request failed (%s/%s)", "test", "m")
	require.Equal(t, agentErrors.KindInternal, agentErrors.KindOf(explicit))
	require.True(t, ClassifyError(explicit).Retryable)
	require.Equal(t, agentErrors.KindRateLimited, agentErrors.KindOf(cause))
}

func TestProviderError空指针分类不崩溃(t *testing.T) {
	var providerError *ProviderError
	require.NotPanics(t, func() {
		require.Equal(t, agentErrors.KindInternal, agentErrors.KindOf(providerError))
	})
}

func TestProviderErrorCode(t *testing.T) {
	cases := []struct {
		name string
		err  *ProviderError
		want agentErrors.Kind
	}{
		{"429 限流", &ProviderError{StatusCode: 429, Err: errors.New("x")}, agentErrors.KindRateLimited},
		{"401 凭据", &ProviderError{StatusCode: 401, Err: errors.New("x")}, agentErrors.KindInvalidConfig},
		{"402 欠费", &ProviderError{StatusCode: 402, Err: errors.New("x")}, agentErrors.KindRateLimited},
		{"403 拒绝访问", &ProviderError{StatusCode: 403, Err: errors.New("x")}, agentErrors.KindPermissionDenied},
		{"400 请求无效", &ProviderError{StatusCode: 400, Err: errors.New("x")}, agentErrors.KindInvalidInput},
		{"413 请求过大", &ProviderError{StatusCode: 413, Err: errors.New("x")}, agentErrors.KindInvalidInput},
		{"422 无法处理", &ProviderError{StatusCode: 422, Err: errors.New("x")}, agentErrors.KindInvalidInput},
		{"404 不存在", &ProviderError{StatusCode: 404, Err: errors.New("x")}, agentErrors.KindNotFound},
		{"500 服务端错误", &ProviderError{StatusCode: 500, Err: errors.New("x")}, agentErrors.KindUnavailable},
		{"503 服务不可用", &ProviderError{StatusCode: 503, Err: errors.New("x")}, agentErrors.KindUnavailable},
		{"其他状态码", &ProviderError{StatusCode: 418, Err: errors.New("x")}, agentErrors.KindInternal},
		{"取消", &ProviderError{Err: fmt.Errorf("w: %w", context.Canceled)}, agentErrors.KindCanceled},
		{"截止时间", &ProviderError{Err: context.DeadlineExceeded}, agentErrors.KindTimeout},
		{"内层错误码", &ProviderError{Err: agentErrors.New(agentErrors.KindInvalidConfig, "bad")}, agentErrors.KindInvalidConfig},
		{"网络超时", &ProviderError{Err: &net.OpError{Op: "read", Err: timeoutError{}}}, agentErrors.KindTimeout},
		{"JSON 语法错误", &ProviderError{Err: &json.SyntaxError{}}, agentErrors.KindInternal},
		{"JSON 类型错误", &ProviderError{Err: &json.UnmarshalTypeError{}}, agentErrors.KindInternal},
		{"其他错误", &ProviderError{Err: errors.New("x")}, agentErrors.KindInternal},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			require.Equal(t, c.want, c.err.ErrorKind())
		})
	}
}

// 状态码已说明是限流或服务端故障时，错误文本里的上下文超长片段不能改变分类。
func TestClassifyErrorStatusBeforeContextLengthText(t *testing.T) {
	const text = "Too many tokens, please wait before trying again."
	cases := []struct {
		name     string
		err      error
		reason   ErrorReason
		compress bool
	}{
		{"429", &ProviderError{StatusCode: 429, Err: errors.New(text)}, ReasonRateLimit, false},
		{"503", &ProviderError{StatusCode: 503, Err: errors.New("context length: upstream busy")}, ReasonServer, false},
		{"401", &ProviderError{StatusCode: 401, Err: errors.New("reduce the length of your key")}, ReasonAuth, false},
		{"400", &ProviderError{StatusCode: 400, Err: errors.New("This model's maximum context length is 8192 tokens")}, ReasonContextLength, true},
		{"422", &ProviderError{StatusCode: 422, Err: errors.New("prompt is too long")}, ReasonContextLength, true},
		{"402", &ProviderError{StatusCode: 402, Err: errors.New(text)}, ReasonQuota, false},
		{"404", &ProviderError{StatusCode: 404, Err: errors.New("reduce the length of the model name")}, ReasonNotFound, false},
		// 网关把上下文超长报成 5xx 时按服务端错误处理，不压缩。
		{"500", &ProviderError{StatusCode: 500, Err: errors.New("This model's maximum context length is 8192 tokens")}, ReasonServer, false},
		{"413", &ProviderError{StatusCode: 413, Err: errors.New("request entity too large")}, ReasonContextLength, true},
		{"无状态码", &ProviderError{Err: errors.New(text)}, ReasonContextLength, true},
		{"非 ProviderError", errors.New(text), ReasonContextLength, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := ClassifyError(c.err)
			require.Equal(t, c.reason, got.Reason)
			require.Equal(t, c.compress, got.ShouldCompress)
		})
	}
}
