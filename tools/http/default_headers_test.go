package http

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
)

// countingServer 记录收到的请求数与最后一次请求头。
func countingServer(t *testing.T) (*httptest.Server, *atomic.Int32, *atomic.Pointer[http.Header]) {
	t.Helper()
	var hits atomic.Int32
	var last atomic.Pointer[http.Header]
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		h := r.Header.Clone()
		last.Store(&h)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(server.Close)
	return server, &hits, &last
}

func invokeURL(tool *APITool, url string) (*interfaces.ToolOutput, error) {
	return tool.Invoke(context.Background(), &interfaces.ToolInput{Args: map[string]any{"url": url}})
}

// 未配置 baseURL 时模型可以把请求发往任意主机，默认请求头里只允许不含凭据的 User-Agent、Accept、
// Accept-Language 与 Accept-Encoding；配置其他默认头时每次调用都以配置错误拒绝，请求不发出。
func TestAPITool_NoBaseURLRejectsOtherDefaultHeaders(t *testing.T) {
	tests := []struct {
		name  string
		build func(*APIToolBuilder) *APIToolBuilder
	}{
		{"Authorization", func(b *APIToolBuilder) *APIToolBuilder { return b.WithHeader("Authorization", "Bearer s") }},
		{"小写 authorization", func(b *APIToolBuilder) *APIToolBuilder { return b.WithHeader("authorization", "Bearer s") }},
		{"WithAuth", func(b *APIToolBuilder) *APIToolBuilder { return b.WithAuth("s") }},
		{"自定义 API key 头", func(b *APIToolBuilder) *APIToolBuilder { return b.WithHeader("X-Api-Key", "s") }},
		{"Cookie", func(b *APIToolBuilder) *APIToolBuilder { return b.WithHeader("Cookie", "sid=s") }},
		{"头名带尾随空格", func(b *APIToolBuilder) *APIToolBuilder { return b.WithHeader("Authorization ", "Bearer s") }},
		{"头名带下划线", func(b *APIToolBuilder) *APIToolBuilder { return b.WithHeader("x_api_key", "s") }},
		{"允许的头混着一个其他头", func(b *APIToolBuilder) *APIToolBuilder {
			return b.WithHeaders(map[string]string{"Accept": "application/json", "X-Token": "s"})
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server, hits, _ := countingServer(t)
			// 开放内网只为让测试服务器可达；凭据限制不因此放宽。
			tool := tt.build(NewAPIToolBuilder().WithPrivateNetwork()).Build()
			out, err := invokeURL(tool, server.URL)
			require.Error(t, err)
			require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidConfig), "%v", err)
			require.True(t, out == nil || !out.Success)
			require.Zero(t, hits.Load(), "配置非法时请求不应发出")
		})
	}

	t.Run("NewAPITool 同样拒绝", func(t *testing.T) {
		_, err := invokeURL(NewAPITool("", time.Second, map[string]string{"X-Api-Key": "s"}), "http://127.0.0.1:1/")
		require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidConfig), "%v", err)
	})
}

// 白名单内的默认头（不区分大小写）照常发出。
func TestAPITool_NoBaseURLAllowsPlainDefaultHeaders(t *testing.T) {
	server, hits, last := countingServer(t)
	tool := NewAPIToolBuilder().WithPrivateNetwork().WithHeaders(map[string]string{
		"user-agent":      "ua/1",
		"Accept":          "application/json",
		"ACCEPT-LANGUAGE": "zh-CN",
		"Accept-Encoding": "identity",
	}).Build()
	out, err := invokeURL(tool, server.URL)
	require.NoError(t, err)
	require.True(t, out.Success)
	require.EqualValues(t, 1, hits.Load())
	h := *last.Load()
	require.Equal(t, "ua/1", h.Get("User-Agent"))
	require.Equal(t, "application/json", h.Get("Accept"))
	require.Equal(t, "zh-CN", h.Get("Accept-Language"))
	require.Equal(t, "identity", h.Get("Accept-Encoding"))
}

// 配置了 baseURL 时请求只发往该主机，任意默认头照常可用。
func TestAPITool_BaseURLAllowsCredentialHeaders(t *testing.T) {
	server, _, last := countingServer(t)
	tool := NewAPIToolBuilder().WithBaseURL(server.URL).WithAuth("s").WithHeader("X-Api-Key", "k").Build()
	out, err := invokeURL(tool, "/x")
	require.NoError(t, err)
	require.True(t, out.Success)
	require.Equal(t, "Bearer s", (*last.Load()).Get("Authorization"))
	require.Equal(t, "k", (*last.Load()).Get("X-Api-Key"))
}

// baseURL 无法解析或不是带主机的 http(s) 绝对 URL 时，每次调用都以配置错误拒绝：
// 此前解析失败会静默当作未配置，凭据头随模型给的绝对 URL 发往任意主机。
func TestAPITool_InvalidBaseURL(t *testing.T) {
	for _, base := range []string{
		"api.example.com:8080", // 解析失败
		"api.example.com",      // 没有 scheme，被当作路径
		"/v1",
		"//api.example.com",
		"ftp://api.example.com",
		"http://",
		"https:opaque",
		"http://a b.com",
		"http://:80", // 只有端口没有主机名
	} {
		t.Run(base, func(t *testing.T) {
			server, hits, _ := countingServer(t)
			tool := NewAPIToolBuilder().WithBaseURL(base).WithPrivateNetwork().WithHeader("X-Api-Key", "secret").Build()
			for _, u := range []string{server.URL + "/x", "/x"} {
				_, err := invokeURL(tool, u)
				require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidConfig), "%s: %v", u, err)
			}
			require.Zero(t, hits.Load(), "配置非法时请求不应发出")
		})
	}
}

// 相对路径一律接在 baseURL 之后，"@host"、反斜杠、编码斜杠等写法都不能把请求带到其他主机。
func TestAPITool_RelativeURLStaysOnBaseHost(t *testing.T) {
	other, otherHits, _ := countingServer(t)
	base, _, _ := countingServer(t)
	otherHost := strings.TrimPrefix(other.URL, "http://")
	tool := NewAPITool(base.URL, 5*time.Second, map[string]string{"X-Api-Key": "secret"})
	for _, u := range []string{
		"@" + otherHost + "/x",
		"@" + otherHost,
		`\\` + otherHost + "/x",
		`/\` + otherHost + "/x",
		"%2F%2F" + otherHost + "/x",
		"./@" + otherHost,
		"..//" + otherHost + "/x",
		"?@" + otherHost,
		"#@" + otherHost,
	} {
		_, _ = invokeURL(tool, u)
	}
	require.Zero(t, otherHits.Load(), "相对路径不应把请求带到 baseURL 以外的主机")
}

// 上限配置非法与 baseURL、默认头的配置错误同时存在时都要报出，任何一项非法请求都不发出。
func TestAPITool_ConfigErrorsCombine(t *testing.T) {
	server, hits, _ := countingServer(t)
	_, err := invokeURL(NewAPIToolBuilder().WithBaseURL(server.URL).WithMaxResponseBytes(-5).Build(), "/x")
	require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidConfig), "%v", err)

	_, err = invokeURL(NewAPIToolBuilder().WithBaseURL("api.example.com").WithMaxRedirects(-2).Build(), "/x")
	require.ErrorContains(t, err, "redirect caps")
	require.ErrorContains(t, err, "base URL")

	_, err = invokeURL(NewAPIToolBuilder().WithPrivateNetwork().WithHeader("X-Api-Key", "s").WithMaxResponseBytes(-5).Build(), server.URL)
	require.ErrorContains(t, err, "redirect caps")
	require.ErrorContains(t, err, "default headers")
	require.Zero(t, hits.Load(), "配置非法时请求不应发出")
}

// 构建后再改传入的 map 或继续使用 builder，不影响已建好的工具：检查只在构建时做，发出的头也在构建时定下。
func TestAPITool_HeadersFixedAtBuild(t *testing.T) {
	server, hits, last := countingServer(t)
	headers := map[string]string{"Accept": "application/json"}
	b := NewAPIToolBuilder().WithPrivateNetwork().WithHeaders(headers)
	tool := b.Build()
	headers["Authorization"] = "Bearer s"
	b.WithAuth("s")
	out, err := invokeURL(tool, server.URL)
	require.NoError(t, err)
	require.True(t, out.Success)
	require.EqualValues(t, 1, hits.Load())
	require.Empty(t, (*last.Load()).Get("Authorization"))
}

// 大写 scheme、带 userinfo 与 IPv6 主机的 baseURL 都是合法配置。
func TestAPITool_ValidBaseURLForms(t *testing.T) {
	server, hits, _ := countingServer(t)
	hostPort := strings.TrimPrefix(server.URL, "http://")
	for _, base := range []string{"HTTP://" + hostPort, "http://u:p@" + hostPort} {
		_, err := invokeURL(NewAPIToolBuilder().WithBaseURL(base).WithAuth("s").Build(), "/x")
		require.NoError(t, err, base)
	}
	require.EqualValues(t, 2, hits.Load())
	_, err := invokeURL(NewAPIToolBuilder().WithBaseURL("http://[::1]:1").WithAuth("s").Build(), "/x")
	require.False(t, agentErrors.IsKind(err, agentErrors.KindInvalidConfig), "IPv6 主机不应判为配置错误：%v", err)
}
