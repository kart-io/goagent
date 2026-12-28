package remote

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

type seenOutbound struct {
	method                            string
	header, reqMeta, msgMeta          interfaces.Principal
	hasHeader, hasReqMeta, hasMsgMeta bool
	tenant                            string
}

// 过滤器决定发给对端的 Principal：send、get、cancel 的 HTTP 头、请求与消息 metadata、租户路由一致取过滤结果。
func TestPrincipalFilterControlsOutboundPrincipal(t *testing.T) {
	root := interfaces.Principal{Subject: "alice", TenantID: "tenant-1", Roles: []string{"analyst"}, Environment: "prod", DelegationChain: []string{"hop-1"}}
	strip := func(p interfaces.Principal) (interfaces.Principal, bool) {
		return interfaces.Principal{Subject: p.Subject, TenantID: "tenant-x"}, true
	}
	drop := func(interfaces.Principal) (interfaces.Principal, bool) { return interfaces.Principal{}, false }
	invalid := func(interfaces.Principal) (interfaces.Principal, bool) {
		return interfaces.Principal{TenantID: "t"}, true
	}
	tests := []struct {
		name   string
		opts   []Option
		want   *interfaces.Principal
		tenant string
	}{
		{"默认不外发，仅设委托角色也不外发", nil, nil, ""},
		{"显式开启后外发完整 Principal", []Option{WithPrincipalPropagation()}, &interfaces.Principal{Subject: "alice", TenantID: "tenant-1", Roles: []string{"analyst"}, Environment: "prod", DelegationChain: []string{"hop-1", "hop-2"}}, "tenant-1"},
		{"过滤器在委托之后裁剪并改写字段", []Option{WithPrincipalFilter(strip)}, &interfaces.Principal{Subject: "alice", TenantID: "tenant-x"}, "tenant-x"},
		{"过滤器返回 false 时完全不外发", []Option{WithPrincipalFilter(drop)}, nil, ""},
		{"过滤结果无效时不外发", []Option{WithPrincipalFilter(invalid)}, nil, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, seen := principalServer(t)
			tool, err := Tool(client, "remote_agent", "remote", append([]Option{WithDelegationRole("hop-2")}, tt.opts...)...)
			require.NoError(t, err)
			ctx, err := interfaces.BindAuthority(context.Background(), root, interfaces.AuthorityScope{})
			require.NoError(t, err)
			ctx = tools.WithSessionID(ctx, "s1")
			for _, args := range []map[string]any{
				{"action": "send", "input": "hi"},
				{"action": "get", "task_id": "task-1"},
				{"action": "cancel", "task_id": "task-1"},
			} {
				_, err = tool.Invoke(ctx, &interfaces.ToolInput{Args: args})
				require.NoError(t, err, args["action"])
			}
			calls := seen()
			// get 与 cancel 先做一次 GetTask 归属校验。
			require.Equal(t, []string{"SendMessage", "GetTask", "GetTask", "CancelTask"}, methodsOf(calls))
			for _, c := range calls {
				require.Equal(t, tt.tenant, c.tenant, c.method)
				require.Equal(t, tt.want != nil, c.hasHeader, "%s 的 HTTP 头", c.method)
				if tt.want != nil {
					require.Equal(t, *tt.want, c.header, c.method)
				}
			}
			metaCalls := []struct {
				c       seenOutbound
				msgMeta bool
			}{{calls[0], true}, {calls[3], false}}
			for _, m := range metaCalls {
				require.Equal(t, tt.want != nil, m.c.hasReqMeta, "%s 的请求 metadata", m.c.method)
				require.Equal(t, tt.want != nil && m.msgMeta, m.c.hasMsgMeta, "%s 的消息 metadata", m.c.method)
				if tt.want == nil {
					continue
				}
				require.Equal(t, *tt.want, m.c.reqMeta, m.c.method)
				if m.msgMeta {
					require.Equal(t, *tt.want, m.c.msgMeta, m.c.method)
				}
			}
		})
	}
}

// 过滤器拿到的是副本，修改它不影响调用方上下文里的 Principal。
func TestPrincipalFilterReceivesCopy(t *testing.T) {
	client, _ := principalServer(t)
	tool, err := Tool(client, "remote_agent", "remote", WithPrincipalFilter(func(p interfaces.Principal) (interfaces.Principal, bool) {
		p.Roles[0] = "changed"
		return p, true
	}))
	require.NoError(t, err)
	ctx, err := interfaces.BindAuthority(context.Background(), interfaces.Principal{Subject: "alice", Roles: []string{"analyst"}}, interfaces.AuthorityScope{})
	require.NoError(t, err)
	_, err = tool.Invoke(tools.WithSessionID(ctx, "s1"), &interfaces.ToolInput{Args: map[string]any{"action": "send", "input": "hi"}})
	require.NoError(t, err)
	p, _ := interfaces.PrincipalFrom(ctx)
	require.Equal(t, []string{"analyst"}, p.Roles)
}

// Agent Card 只是能力发现，Connect 不在这次请求里带调用方 Principal；
// 直接用返回的客户端发请求时，同样不附带 ctx 中的 Principal。
func TestConnectClientOmitsPrincipal(t *testing.T) {
	var (
		server *httptest.Server
		mu     sync.Mutex
		seen   = map[string]*interfaces.Principal{}
	)
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		if p, ok := PrincipalFromHeader(r.Header); ok {
			seen[r.URL.Path] = &p
		} else {
			seen[r.URL.Path] = nil
		}
		mu.Unlock()
		if r.URL.Path == "/.well-known/agent-card.json" {
			data, _ := json.Marshal(&a2a.AgentCard{Name: "remote", SupportedInterfaces: []*a2a.AgentInterface{a2a.NewAgentInterface(server.URL+"/rpc", a2a.TransportProtocolJSONRPC)}})
			_, _ = w.Write(data)
			return
		}
		http.Error(w, "测试桩", http.StatusTeapot)
	}))
	t.Cleanup(server.Close)
	ctx, err := interfaces.BindAuthority(context.Background(), interfaces.Principal{Subject: "alice", TenantID: "tenant-1"}, interfaces.AuthorityScope{})
	require.NoError(t, err)
	client, err := Connect(ctx, server.URL, server.Client())
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Destroy() })
	msg := &a2a.Message{ID: "m1", Role: a2a.MessageRoleUser, Parts: a2a.ContentParts{a2a.NewTextPart("hi")}}
	_, _ = client.SendMessage(ctx, &a2a.SendMessageRequest{Message: msg})

	mu.Lock()
	defer mu.Unlock()
	card, ok := seen["/.well-known/agent-card.json"]
	require.True(t, ok, "应请求 Agent Card")
	require.Nil(t, card, "Agent Card 请求不应带 Principal")
	rpc, ok := seen["/rpc"]
	require.True(t, ok, "应发出 RPC 请求")
	require.Nil(t, rpc, "直接调用客户端时不应带 ctx 中的 Principal")
}

func methodsOf(calls []seenOutbound) []string {
	out := make([]string, len(calls))
	for i, c := range calls {
		out[i] = c.method
	}
	return out
}

// principalServer 是最小 JSON-RPC 对端，按调用顺序记录每个请求收到的 Principal；
// 任务固定为 task-1，contextId 沿用 send 时客户端给出的值，以通过归属校验。
func principalServer(t *testing.T) (*a2aclient.Client, func() []seenOutbound) {
	t.Helper()
	var (
		server    *httptest.Server
		mu        sync.Mutex
		seen      []seenOutbound
		contextID any
	)
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/.well-known/agent-card.json" {
			data, _ := json.Marshal(&a2a.AgentCard{Name: "remote", SupportedInterfaces: []*a2a.AgentInterface{a2a.NewAgentInterface(server.URL+"/rpc", a2a.TransportProtocolJSONRPC)}})
			_, _ = w.Write(data)
			return
		}
		body, _ := io.ReadAll(r.Body)
		var rpc struct {
			ID     any            `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		_ = json.Unmarshal(body, &rpc)
		mu.Lock()
		defer mu.Unlock()
		c := seenOutbound{method: rpc.Method}
		c.header, c.hasHeader = PrincipalFromHeader(r.Header)
		c.tenant, _ = rpc.Params["tenant"].(string)
		if meta, ok := rpc.Params["metadata"].(map[string]any); ok {
			c.reqMeta, c.hasReqMeta = PrincipalFromMetadata(meta)
		}
		msg, _ := rpc.Params["message"].(map[string]any)
		if meta, ok := msg["metadata"].(map[string]any); ok {
			c.msgMeta, c.hasMsgMeta = PrincipalFromMetadata(meta)
		}
		seen = append(seen, c)
		if msg != nil {
			contextID = msg["contextId"]
		}
		var result any = map[string]any{"id": "task-1", "contextId": contextID, "status": map[string]any{"state": "TASK_STATE_COMPLETED"}}
		if rpc.Method == "SendMessage" {
			result = map[string]any{"task": result}
		}
		resp, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": rpc.ID, "result": result})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(resp)
	}))
	t.Cleanup(server.Close)
	client, err := Connect(context.Background(), server.URL, server.Client())
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Destroy() })
	return client, func() []seenOutbound {
		mu.Lock()
		defer mu.Unlock()
		return append([]seenOutbound(nil), seen...)
	}
}
