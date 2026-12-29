package protocol_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	mg "github.com/kart-io/goagent/management"
	"github.com/kart-io/goagent/management/internal/managementtest"
	"github.com/kart-io/goagent/management/mcpserver"
	mcpremote "github.com/kart-io/goagent/mcp/remote"
)

func TestMCPToolArgumentsFollowInputCap(t *testing.T) {
	big := strings.Repeat("x", 2<<20)
	for _, tc := range []struct {
		name     string
		limit    int64
		input    string
		rejected bool
	}{
		{"显式上限拒绝超长参数", 64, strings.Repeat("x", 128), true},
		{"0 仍按默认 1MiB 拒绝", 0, big, true},
		{"不限时接受超过 1MiB 的参数", mg.UnlimitedRequestBytes, big, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := testContext(t)
			f := managementtest.NewFixture(t)
			se := f.ReadySession(t)
			srv, err := mcpserver.New(f.Service, mcpserver.Config{Agents: []mcpserver.Agent{{ID: se.AgentID, Name: "assistant"}}, PollInterval: time.Millisecond, MaxInputBytes: tc.limit, ActorFromRequest: func(context.Context, *mcp.CallToolRequest) (mg.Actor, error) { return f.Actor, nil }})
			require.NoError(t, err)
			h := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{JSONResponse: true, MaxRequestBodyBytes: -1}))
			defer h.Close()
			client, err := mcpremote.ConnectWithOptions(ctx, &mcp.StreamableClientTransport{Endpoint: h.URL}, nil)
			require.NoError(t, err)
			defer client.Close()
			r, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "assistant", Arguments: map[string]any{"message_id": "m", "session_id": se.ID, "input": tc.input}})
			require.Equal(t, tc.rejected, err != nil || r.IsError, "err=%v", err)
		})
	}
}

func TestLegacyMCPReportsTooManyInputRounds(t *testing.T) {
	ctx := testContext(t)
	f := managementtest.NewFixture(t)
	se := f.ReadySession(t)
	var n atomic.Int32
	f.Factory.RunFunc = func(context.Context, mg.RunSpec) (mg.RunResult, error) {
		id := fmt.Sprintf("wait-%d", n.Add(1))
		return mg.RunResult{Outcome: "waiting", Waits: []mg.WaitPoint{{ID: id, Key: id, Kind: "input", Info: []byte(`{}`)}}}, nil
	}
	f.StartWorker(t)
	srv, err := mcpserver.New(f.Service, mcpserver.Config{Agents: []mcpserver.Agent{{ID: se.AgentID, Name: "assistant"}}, PollInterval: time.Millisecond, ActorFromRequest: func(context.Context, *mcp.CallToolRequest) (mg.Actor, error) { return f.Actor, nil }})
	require.NoError(t, err)
	h := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{JSONResponse: true}))
	t.Cleanup(h.Close)
	client, err := mcpremote.ConnectWithOptions(ctx, &mcp.StreamableClientTransport{Endpoint: h.URL}, &mcp.ClientOptions{ElicitationHandler: func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"input": `true`}}, nil
	}})
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	started := view(t, call(t, ctx, client, "assistant", map[string]any{"message_id": "提交", "input": true}).StructuredContent)
	res, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "task_wait", Arguments: map[string]any{"task_id": started.ID}})
	require.NoError(t, err)
	require.True(t, res.IsError)
	raw, err := json.Marshal(res.Content)
	require.NoError(t, err)
	require.Contains(t, string(raw), "人工输入轮数超限")
}
