package http

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
)

type wrappedTransport struct{ http.RoundTripper }

// loopbackTLSDialer 无视目标地址，直接拨号到本机测试服务器：模拟宿主自定义的 TLS 拨号。
func loopbackTLSDialer(server *httptest.Server) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, _, _ string) (net.Conn, error) {
		d := &tls.Dialer{Config: &tls.Config{InsecureSkipVerify: true}} //nolint:gosec // 测试服务器自签证书
		return d.DialContext(ctx, "tcp", server.Listener.Addr().String())
	}
}

// 拨号检查装不上的传输层（非 *http.Transport、nil、自带 TLS 拨号）必须报配置错误，不能原样返回让请求绕过非公网拦截。
func TestRestrictToPublicRejectsUncheckableTransports(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(server.Close)
	withTLSDial := &http.Transport{DialTLSContext: loopbackTLSDialer(server)}
	withLegacyTLSDial := &http.Transport{DialTLS: func(network, addr string) (net.Conn, error) {
		return loopbackTLSDialer(server)(context.Background(), network, addr)
	}}
	tests := []struct {
		name string
		rt   http.RoundTripper
	}{
		{"包装过的 RoundTripper", wrappedTransport{server.Client().Transport}},
		{"nil 传输层", nil},
		{"设置了 DialTLSContext", withTLSDial},
		{"设置了 DialTLS", withLegacyTLSDial},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rt, err := restrictToPublic(tt.rt)
			if err == nil && rt != nil {
				// 旧行为：拿到的传输层仍能连到回环地址。
				resp, reqErr := (&http.Client{Transport: rt, Timeout: 5 * time.Second}).Get(server.URL)
				if reqErr == nil {
					_ = resp.Body.Close()
					t.Errorf("返回的传输层连到了回环地址 %s", server.URL)
				}
			}
			require.Error(t, err)
			require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidConfig), "%v", err)
			require.Nil(t, rt)
		})
	}
}

// 普通 *http.Transport 得到一份副本：直连不经代理、拒绝回环地址，原传输层不受影响。
func TestRestrictToPublicClonesPlainTransport(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(server.Close)
	orig := &http.Transport{Proxy: http.ProxyFromEnvironment}
	rt, err := restrictToPublic(orig)
	require.NoError(t, err)
	restricted, ok := rt.(*http.Transport)
	require.True(t, ok)
	require.NotSame(t, orig, restricted)
	require.Nil(t, restricted.Proxy)
	require.NotNil(t, orig.Proxy, "原传输层不能被改")
	require.Nil(t, orig.DialContext, "原传输层不能被改")

	_, err = (&http.Client{Transport: restricted, Timeout: 5 * time.Second}).Get(server.URL)
	require.ErrorContains(t, err, "non-public address")
	resp, err := (&http.Client{Transport: orig, Timeout: 5 * time.Second}).Get(server.URL)
	require.NoError(t, err)
	_ = resp.Body.Close()
}

// 宿主给 http.DefaultTransport 设了 TLS 拨号时，httpclient 克隆出的传输层带着它，未配 baseURL 的工具每次调用都以配置错误拒绝；
// 配置了 baseURL 或开放内网的工具不做拨号检查，不受影响。
func TestAPITool_DefaultTransportWithTLSDialRejected(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(server.Close)
	prev := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = prev })
	custom := prev.(*http.Transport).Clone()
	custom.DialTLSContext = loopbackTLSDialer(server)
	http.DefaultTransport = custom

	// 目标是公网地址，经宿主的 TLS 拨号实际落到本机。
	_, err := invokeURL(NewAPITool("", 5*time.Second, nil), "https://203.0.113.10/")
	require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidConfig), "%v", err)

	out, err := invokeURL(NewAPIToolBuilder().WithPrivateNetwork().Build(), "https://203.0.113.10/")
	require.NoError(t, err)
	require.True(t, out.Success)
}
