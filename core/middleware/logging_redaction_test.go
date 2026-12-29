package middleware

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoggingMiddlewareOmitsPayloads(t *testing.T) {
	const secret = "sk-secret-123"
	tests := []struct {
		name    string
		log     func(m *LoggingMiddleware) error
		want    []string
		without []string
	}{
		{
			name: "请求只记类型、长度与元数据键",
			log: func(m *LoggingMiddleware) error {
				_, err := m.OnBefore(context.Background(), &MiddlewareRequest{
					Input:    "password=" + secret,
					Metadata: map[string]interface{}{"token": secret, "a": 1},
				})
				return err
			},
			want:    []string{"[logging] Request: string(len=22)", "metadata_keys=[a token]"},
			without: []string{secret, "password"},
		},
		{
			name: "集合输入记录元素数",
			log: func(m *LoggingMiddleware) error {
				_, err := m.OnBefore(context.Background(), &MiddlewareRequest{Input: map[string]string{"k": secret}})
				return err
			},
			want:    []string{"Request: map[string]string(len=1)", "metadata_keys=[]"},
			without: []string{secret},
		},
		{
			name: "typed nil 指针与 nil map 不 panic",
			log: func(m *LoggingMiddleware) error {
				var nilMap map[string]string
				if _, err := m.OnBefore(context.Background(), &MiddlewareRequest{Input: (*MiddlewareRequest)(nil)}); err != nil {
					return err
				}
				_, err := m.OnAfter(context.Background(), &MiddlewareResponse{Output: nilMap})
				return err
			},
			want: []string{"Request: *middleware.MiddlewareRequest (metadata_keys=[])", "Response: map[string]string(len=0)"},
		},
		{
			name: "空输入",
			log: func(m *LoggingMiddleware) error {
				_, err := m.OnBefore(context.Background(), &MiddlewareRequest{})
				return err
			},
			want: []string{"Request: <nil>"},
		},
		{
			name: "响应只记类型、长度与耗时",
			log: func(m *LoggingMiddleware) error {
				_, err := m.OnAfter(context.Background(), &MiddlewareResponse{Output: []byte(secret), Duration: 100 * time.Millisecond})
				return err
			},
			want:    []string{"Response: []uint8(len=13)", "duration: 100ms"},
			without: []string{secret},
		},
		{
			name: "非集合输出只记类型",
			log: func(m *LoggingMiddleware) error {
				_, err := m.OnAfter(context.Background(), &MiddlewareResponse{Output: struct{ Key string }{secret}})
				return err
			},
			want:    []string{"Response: struct { Key string }"},
			without: []string{secret},
		},
		{
			name: "错误中的 URL 凭据与查询被脱敏",
			log: func(m *LoggingMiddleware) error {
				in := &url.Error{Op: "Get", URL: "https://user:" + secret + "@api.example.com/v1?key=" + secret, Err: errors.New("timeout")}
				if out := m.OnError(context.Background(), in); out != in {
					return errors.New("OnError 必须原样返回原错误")
				}
				return nil
			},
			want:    []string{"[logging] Error:", "https://api.example.com/v1", "timeout"},
			without: []string{secret, "user:"},
		},
		{
			name: "被包装的 URL 错误同样脱敏且保留身份",
			log: func(m *LoggingMiddleware) error {
				urlErr := &url.Error{Op: "Get", URL: "https://api.example.com/v1?key=" + secret, Err: context.DeadlineExceeded}
				in := fmt.Errorf("调用上游: %w", urlErr)
				if out := m.OnError(context.Background(), in); out != in || !errors.Is(out, context.DeadlineExceeded) {
					return errors.New("OnError 必须原样返回原错误")
				}
				return nil
			},
			want:    []string{"调用上游", "https://api.example.com/v1"},
			without: []string{secret},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var logs []string
			m := NewLoggingMiddleware(func(msg string) { logs = append(logs, msg) })
			require.NoError(t, tt.log(m))
			require.NotEmpty(t, logs)
			all := strings.Join(logs, "\n")
			for _, s := range tt.want {
				assert.Contains(t, all, s)
			}
			for _, s := range tt.without {
				assert.NotContains(t, all, s)
			}
		})
	}
}

// 错误链中每个 URL 的凭据与查询参数都不进日志，不只第一个。
func TestLoggingRedactsEveryURLInError(t *testing.T) {
	err := errors.Join(
		&url.Error{Op: "Get", URL: "https://a.example.com/v1?key=secret-a", Err: errors.New("超时")},
		&url.Error{Op: "Get", URL: "https://user:secret-b@b.example.com/v1", Err: errors.New("超时")},
		errors.New("回退地址 https://c.example.com/v1?key=secret-c 不可用"),
	)
	var plain strings.Builder
	var structured, text bytes.Buffer
	for _, m := range []*LoggingMiddleware{
		NewLoggingMiddleware(func(s string) { plain.WriteString(s) }),
		NewStructuredLoggingMiddleware(slog.New(slog.NewTextHandler(&structured, nil))),
		{BaseMiddleware: NewBaseMiddleware("logging"), slogLogger: slog.New(slog.NewTextHandler(&text, nil))},
	} {
		require.Equal(t, err, m.OnError(context.Background(), err))
	}
	for _, out := range []string{plain.String(), structured.String(), text.String()} {
		require.NotContains(t, out, "secret-")
		require.Contains(t, out, "https://b.example.com/v1")
		require.Contains(t, out, "超时")
	}
}
