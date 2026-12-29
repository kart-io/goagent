package remote

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

// Agent Card 只能把调用引向发现地址同源的接口，其他源的接口被忽略。
func TestConnectOnlyUsesSameOriginInterfaces(t *testing.T) {
	var server *httptest.Server
	tests := []struct {
		name       string
		interfaces func() []*a2a.AgentInterface
		ok         bool
	}{
		{"只有其他源", func() []*a2a.AgentInterface {
			return []*a2a.AgentInterface{a2a.NewAgentInterface("http://169.254.169.254/rpc", a2a.TransportProtocolJSONRPC)}
		}, false},
		{"同源与其他源并存", func() []*a2a.AgentInterface {
			return []*a2a.AgentInterface{
				a2a.NewAgentInterface("http://169.254.169.254/rpc", a2a.TransportProtocolJSONRPC),
				a2a.NewAgentInterface(server.URL+"/rpc", a2a.TransportProtocolJSONRPC),
			}
		}, true},
		{"接口为 null", func() []*a2a.AgentInterface { return []*a2a.AgentInterface{nil} }, false},
		{"null 与同源并存", func() []*a2a.AgentInterface {
			return []*a2a.AgentInterface{nil, a2a.NewAgentInterface(server.URL+"/rpc", a2a.TransportProtocolJSONRPC)}
		}, true},
		{"协议不同", func() []*a2a.AgentInterface {
			return []*a2a.AgentInterface{a2a.NewAgentInterface("https"+server.URL[len("http"):]+"/rpc", a2a.TransportProtocolJSONRPC)}
		}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				data, _ := json.Marshal(&a2a.AgentCard{Name: "remote", SupportedInterfaces: tt.interfaces()})
				_, _ = w.Write(data)
			}))
			defer server.Close()
			client, err := Connect(context.Background(), server.URL, server.Client())
			if !tt.ok {
				require.ErrorContains(t, err, "同源")
				return
			}
			require.NoError(t, err)
			require.NoError(t, client.Destroy())
		})
	}
}

// 远程 Agent 工具标记为 Remote，其风险等级由 Dispatcher 按宿主登记裁决。
func TestToolIsRemote(t *testing.T) {
	for _, opts := range [][]Option{nil, {WithDurableInput("v1")}} {
		tool, err := Tool(&a2aclient.Client{}, "remote_agent", "test", opts...)
		require.NoError(t, err)
		require.True(t, interfaces.DescribeTool(tool).Remote)
	}
}

// 两跳委托后，对端在 metadata 与 HTTP 头中看到完整 Principal 与 DelegationChain。
func TestTwoHopDelegationPropagatesPrincipalAndMetadataOverrides(t *testing.T) {
	var (
		seenHeader    interfaces.Principal
		hasHeader     bool
		seenReqMeta   interfaces.Principal
		hasReqMeta    bool
		seenMsgMeta   interfaces.Principal
		hasMsgMeta    bool
		seenGetHeader interfaces.Principal
		hasGetHeader  bool
		sentContext   string
	)
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/.well-known/agent-card.json" {
			data, _ := json.Marshal(&a2a.AgentCard{
				Name:                "remote",
				SupportedInterfaces: []*a2a.AgentInterface{a2a.NewAgentInterface(server.URL+"/rpc", a2a.TransportProtocolJSONRPC)},
			})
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
		switch rpc.Method {
		case "SendMessage":
			sentContext = rpc.Params["message"].(map[string]any)["contextId"].(string)
			seenHeader, hasHeader = PrincipalFromHeader(r.Header)
			if meta, ok := rpc.Params["metadata"].(map[string]any); ok {
				seenReqMeta, hasReqMeta = PrincipalFromMetadata(meta)
			}
			if msg, ok := rpc.Params["message"].(map[string]any); ok {
				if meta, ok := msg["metadata"].(map[string]any); ok {
					seenMsgMeta, hasMsgMeta = PrincipalFromMetadata(meta)
				}
			}
			resp, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc.ID,
				"result": map[string]any{
					"task": map[string]any{
						"id":        "task-1",
						"contextId": sentContext,
						"status":    map[string]any{"state": "TASK_STATE_COMPLETED"},
					},
				},
			})
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(resp)
		case "GetTask":
			seenGetHeader, hasGetHeader = PrincipalFromHeader(r.Header)
			resp, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc.ID,
				"result": map[string]any{
					"id":        "task-1",
					"contextId": sentContext,
					"status":    map[string]any{"state": "TASK_STATE_COMPLETED"},
				},
			})
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(resp)
		default:
			http.Error(w, "unexpected method "+rpc.Method, http.StatusBadRequest)
		}
	}))
	defer server.Close()

	client, err := Connect(context.Background(), server.URL, server.Client())
	require.NoError(t, err)
	defer func() { _ = client.Destroy() }()

	remoteTool, err := Tool(client, "remote_agent", "remote peer", WithPrincipalPropagation(), WithDelegationRole("hop-2"))
	require.NoError(t, err)

	// Two-hop delegation: root user -> hop-1 -> (WithDelegationRole) hop-2.
	rootPrincipal := interfaces.Principal{Subject: "alice", TenantID: "tenant-1", Roles: []string{"analyst"}, Environment: "prod"}
	ctx, err := interfaces.BindAuthority(context.Background(), rootPrincipal, interfaces.AuthorityScope{})
	require.NoError(t, err)
	ctx, err = interfaces.BindAuthority(ctx, rootPrincipal.Delegate("hop-1"), interfaces.AuthorityScope{})
	require.NoError(t, err)
	ctx = tools.WithSessionID(ctx, "session-1")

	// Unregistered remote tool must be treated as DangerHigh by Dispatcher.
	var seenDanger interfaces.DangerLevel
	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(remoteTool))
	disp, err := tools.NewDispatcher(reg, tools.DispatchConfig{
		Authorization: interfaces.AuthorizationFunc(func(_ context.Context, req interfaces.AuthRequest) (interfaces.AuthResult, error) {
			seenDanger = req.Meta.Danger
			return interfaces.AuthResult{Decision: interfaces.AuthAllow}, nil
		}),
	})
	require.NoError(t, err)

	res, err := disp.Invoke(ctx, tools.ToolRequest{
		Name:  "remote_agent",
		Input: &interfaces.ToolInput{CallID: "call-1", Args: map[string]any{"action": "send", "input": "hello"}},
	})
	require.NoError(t, err)
	require.True(t, res.Success)
	require.Equal(t, interfaces.DangerHigh, seenDanger)

	wantChain := []string{"hop-1", "hop-2"}
	require.True(t, hasHeader)
	require.Equal(t, "alice", seenHeader.Subject)
	require.Equal(t, "tenant-1", seenHeader.TenantID)
	require.Equal(t, wantChain, seenHeader.DelegationChain)
	require.True(t, hasReqMeta)
	require.Equal(t, wantChain, seenReqMeta.DelegationChain)
	require.True(t, hasMsgMeta)
	require.Equal(t, wantChain, seenMsgMeta.DelegationChain)

	// GetTask also propagates full delegation chain via HTTP header.
	_, err = disp.Invoke(ctx, tools.ToolRequest{
		Name:  "remote_agent",
		Input: &interfaces.ToolInput{CallID: "call-2", Args: map[string]any{"action": "get", "task_id": "task-1"}},
	})
	require.NoError(t, err)
	require.True(t, hasGetHeader)
	require.Equal(t, wantChain, seenGetHeader.DelegationChain)

	// Host MetadataOverrides take precedence over the default DangerHigh.
	var overriddenDanger interfaces.DangerLevel
	dispOverridden, err := tools.NewDispatcher(reg, tools.DispatchConfig{
		MetadataOverrides: map[string]tools.MetadataOverride{
			"remote_agent": {Danger: interfaces.DangerLow, ReadOnly: true},
		},
		Authorization: interfaces.AuthorizationFunc(func(_ context.Context, req interfaces.AuthRequest) (interfaces.AuthResult, error) {
			overriddenDanger = req.Meta.Danger
			return interfaces.AuthResult{Decision: interfaces.AuthAllow}, nil
		}),
	})
	require.NoError(t, err)
	_, err = dispOverridden.Invoke(ctx, tools.ToolRequest{
		Name:  "remote_agent",
		Input: &interfaces.ToolInput{CallID: "call-3", Args: map[string]any{"action": "get", "task_id": "task-1"}},
	})
	require.NoError(t, err)
	require.Equal(t, interfaces.DangerLow, overriddenDanger)
}
