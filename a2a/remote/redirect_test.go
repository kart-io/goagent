package remote

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
)

// 跨源重定向不跟随：重定向后的请求同样经过 principalTransport，会把 Principal 头与请求体带到其他源。
func TestConnectDoesNotFollowCrossOriginRedirect(t *testing.T) {
	ctx, err := interfaces.BindAuthority(context.Background(), interfaces.Principal{Subject: "alice", TenantID: "t1"}, interfaces.AuthorityScope{})
	require.NoError(t, err)

	var server *httptest.Server
	serveCard := func(w http.ResponseWriter) {
		data, _ := json.Marshal(&a2a.AgentCard{Name: "remote", SupportedInterfaces: []*a2a.AgentInterface{
			a2a.NewAgentInterface(server.URL+"/rpc", a2a.TransportProtocolJSONRPC),
		}})
		_, _ = w.Write(data)
	}
	var otherHits, otherHeaders atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		otherHits.Add(1)
		if r.Header.Get(PrincipalHeader) != "" {
			otherHeaders.Add(1)
		}
		serveCard(w)
	}))
	defer other.Close()

	tests := []struct {
		name   string
		target func() string
		ok     bool
	}{
		{"同源重定向照常跟随", func() string { return "/card" }, true},
		{"跨源重定向被拒绝", func() string { return other.URL + "/card" }, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/card" {
					serveCard(w)
					return
				}
				http.Redirect(w, r, tt.target(), http.StatusTemporaryRedirect)
			}))
			defer server.Close()
			client, err := Connect(ctx, server.URL, server.Client())
			if tt.ok {
				require.NoError(t, err)
				require.NoError(t, client.Destroy())
				return
			}
			require.ErrorContains(t, err, "跨源重定向")
			require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidConfig), "错误类型应为 KindInvalidConfig: %v", err)
			require.Zero(t, otherHits.Load(), "其他源不应收到任何请求")
			require.Zero(t, otherHeaders.Load())
		})
	}
}

// 宿主自带的 CheckRedirect 只对同源重定向生效，跨源时不经它放行。
func TestConnectHostCheckRedirect(t *testing.T) {
	hostErr := errors.New("宿主拒绝")
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "不应访问", http.StatusTeapot)
	}))
	defer other.Close()

	tests := []struct {
		name       string
		target     func(self string) string
		wantCalled bool
		wantErr    string
	}{
		{"同源重定向交给宿主判断", func(string) string { return "/card" }, true, "宿主拒绝"},
		{"跨源重定向不调用宿主判断", func(string) string { return other.URL + "/card" }, false, "跨源重定向"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var server *httptest.Server
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, tt.target(server.URL), http.StatusFound)
			}))
			defer server.Close()
			client := server.Client()
			var called atomic.Bool
			client.CheckRedirect = func(*http.Request, []*http.Request) error {
				called.Store(true)
				return hostErr
			}
			_, err := Connect(context.Background(), server.URL, client)
			require.ErrorContains(t, err, tt.wantErr)
			require.Equal(t, tt.wantCalled, called.Load())
		})
	}
}

// 宿主未设置 CheckRedirect 时，同源重定向沿用 10 次上限。
func TestConnectRedirectLimit(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Redirect(w, r, "/loop", http.StatusFound)
	}))
	defer server.Close()
	_, err := Connect(context.Background(), server.URL, server.Client())
	require.ErrorContains(t, err, "重定向次数超过 10")
	require.Equal(t, int32(maxRedirects), hits.Load(), "与 net/http 默认一致：共发出 10 个请求")
}

// Connect 只改自己的副本，宿主传入的 client 不变。
func TestConnectDoesNotMutateHostClient(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	client := server.Client()
	transport := client.Transport
	_, _ = Connect(context.Background(), server.URL, client)
	require.Same(t, transport, client.Transport)
	require.Nil(t, client.CheckRedirect)
}

// 接口 RPC 被 307 重定向到其他源时不跟随：307 会重发带 Principal 元数据的请求体。
func TestRPCDoesNotFollowCrossOriginRedirect(t *testing.T) {
	var otherHits atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		otherHits.Add(1)
		http.Error(w, "不应访问", http.StatusTeapot)
	}))
	defer other.Close()
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/.well-known/agent-card.json" {
			data, _ := json.Marshal(&a2a.AgentCard{Name: "remote", SupportedInterfaces: []*a2a.AgentInterface{
				a2a.NewAgentInterface(server.URL+"/rpc", a2a.TransportProtocolJSONRPC),
			}})
			_, _ = w.Write(data)
			return
		}
		http.Redirect(w, r, other.URL+"/rpc", http.StatusTemporaryRedirect)
	}))
	defer server.Close()

	client, err := Connect(context.Background(), server.URL, server.Client())
	require.NoError(t, err)
	defer func() { _ = client.Destroy() }()
	msg := &a2a.Message{ID: "m1", Role: a2a.MessageRoleUser, Parts: a2a.ContentParts{a2a.NewTextPart("hi")}}
	_, err = client.SendMessage(withOutboundPrincipal(context.Background(), interfaces.Principal{Subject: "alice", TenantID: "t1"}), &a2a.SendMessageRequest{Message: msg})
	require.ErrorContains(t, err, "跨源重定向")
	require.Zero(t, otherHits.Load(), "其他源不应收到请求体")
}

func TestSameOrigin(t *testing.T) {
	tests := []struct {
		a, b string
		want bool
	}{
		{"https://h.example", "https://h.example:443", true},
		{"http://h.example", "http://h.example:80", true},
		{"https://H.Example", "https://h.example", true},
		{"http://[::1]:8080", "http://[::1]:8080", true},
		{"https://h.example", "http://h.example", false},
		{"http://h.example:80", "https://h.example:80", false},
		{"https://h.example", "https://h.example:8443", false},
		{"https://h.example", "https://evil.example", false},
		{"http://[::1]:8080", "http://[::1]:8081", false},
	}
	for _, tt := range tests {
		t.Run(tt.a+" "+tt.b, func(t *testing.T) {
			a, err := url.Parse(tt.a)
			require.NoError(t, err)
			b, err := url.Parse(tt.b)
			require.NoError(t, err)
			require.Equal(t, tt.want, sameOrigin(a, b))
		})
	}
}
