package remote

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

func TestOfficialSDKHTTPInteroperability(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	type input struct {
		Text string `json:"text"`
	}
	mcp.AddTool(server, &mcp.Tool{Name: "echo", Description: "echo text"}, func(ctx context.Context, req *mcp.CallToolRequest, in input) (*mcp.CallToolResult, any, error) {
		if in.Text == "fail" {
			return nil, nil, fmt.Errorf("deliberate failure")
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: in.Text}}}, nil, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{JSONResponse: true})
	httpServer := httptest.NewServer(handler)
	defer httpServer.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	session, err := Connect(ctx, &mcp.StreamableClientTransport{Endpoint: httpServer.URL})
	require.NoError(t, err)
	defer session.Close()
	tools, err := Tools(ctx, session)
	require.NoError(t, err)
	require.Len(t, tools, 1)
	require.Contains(t, tools[0].ArgsSchema(), "text")
	require.True(t, interfaces.DescribeTool(tools[0]).Remote)
	out, err := tools[0].Invoke(ctx, &interfaces.ToolInput{Args: map[string]interface{}{"text": "hello"}})
	require.NoError(t, err)
	require.True(t, out.Success)
	result := out.Result.(*mcp.CallToolResult)
	require.Equal(t, "hello", result.Content[0].(*mcp.TextContent).Text)
	_, err = tools[0].Invoke(ctx, &interfaces.ToolInput{Args: map[string]interface{}{"text": "fail"}})
	require.Error(t, err)
	canceled, stop := context.WithCancel(ctx)
	stop()
	_, err = tools[0].Invoke(canceled, &interfaces.ToolInput{Args: map[string]interface{}{"text": "hello"}})
	require.Error(t, err)
}

func TestTwoHopDelegationPropagatesPrincipalAndMetadataOverrides(t *testing.T) {
	var (
		seenPrincipal interfaces.Principal
		hasPrincipal  bool
	)
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	type input struct {
		Text string `json:"text"`
	}
	mcp.AddTool(server, &mcp.Tool{Name: "echo", Description: "echo text"}, func(_ context.Context, req *mcp.CallToolRequest, in input) (*mcp.CallToolResult, any, error) {
		seenPrincipal, hasPrincipal = PrincipalFromMeta(req.Params.Meta)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: in.Text}}}, nil, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{JSONResponse: true})
	httpServer := httptest.NewServer(handler)
	defer httpServer.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	session, err := Connect(ctx, &mcp.StreamableClientTransport{Endpoint: httpServer.URL})
	require.NoError(t, err)
	defer session.Close()

	adapted, err := Tools(ctx, session, WithDelegationRole("hop-2"), WithPrincipalPropagation())
	require.NoError(t, err)
	require.Len(t, adapted, 1)

	rootPrincipal := interfaces.Principal{Subject: "bob", TenantID: "tenant-9", Roles: []string{"ops"}, Environment: "prod"}
	authCtx, err := interfaces.BindAuthority(ctx, rootPrincipal, interfaces.AuthorityScope{})
	require.NoError(t, err)
	authCtx, err = interfaces.BindAuthority(authCtx, rootPrincipal.Delegate("hop-1"), interfaces.AuthorityScope{})
	require.NoError(t, err)

	// Unregistered remote MCP tool is treated as DangerHigh by Dispatcher.
	var seenDanger interfaces.DangerLevel
	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(adapted[0]))
	disp, err := tools.NewDispatcher(reg, tools.DispatchConfig{
		Authorization: interfaces.AuthorizationFunc(func(_ context.Context, req interfaces.AuthRequest) (interfaces.AuthResult, error) {
			seenDanger = req.Meta.Danger
			return interfaces.AuthResult{Decision: interfaces.AuthAllow}, nil
		}),
	})
	require.NoError(t, err)

	out, err := disp.Invoke(authCtx, tools.ToolRequest{
		Name:  "echo",
		Input: &interfaces.ToolInput{CallID: "call-1", Args: map[string]any{"text": "hi"}},
	})
	require.NoError(t, err)
	require.True(t, out.Success)
	require.Equal(t, interfaces.DangerHigh, seenDanger)
	require.True(t, hasPrincipal)
	require.Equal(t, "bob", seenPrincipal.Subject)
	require.Equal(t, "tenant-9", seenPrincipal.TenantID)
	require.Equal(t, []string{"hop-1", "hop-2"}, seenPrincipal.DelegationChain)

	// Host MetadataOverrides take precedence over default DangerHigh.
	var overriddenDanger interfaces.DangerLevel
	dispOverridden, err := tools.NewDispatcher(reg, tools.DispatchConfig{
		MetadataOverrides: map[string]tools.MetadataOverride{
			"echo": {Danger: interfaces.DangerLow, ReadOnly: true},
		},
		Authorization: interfaces.AuthorizationFunc(func(_ context.Context, req interfaces.AuthRequest) (interfaces.AuthResult, error) {
			overriddenDanger = req.Meta.Danger
			return interfaces.AuthResult{Decision: interfaces.AuthAllow}, nil
		}),
	})
	require.NoError(t, err)
	_, err = dispOverridden.Invoke(authCtx, tools.ToolRequest{
		Name:  "echo",
		Input: &interfaces.ToolInput{CallID: "call-2", Args: map[string]any{"text": "hi"}},
	})
	require.NoError(t, err)
	require.Equal(t, interfaces.DangerLow, overriddenDanger)
}

func TestOfficialSDKStdioInteroperability(t *testing.T) {
	if os.Getenv("GOAGENT_MCP_CHILD") == "1" {
		server := mcp.NewServer(&mcp.Implementation{Name: "stdio-test", Version: "1"}, nil)
		mcp.AddTool(server, &mcp.Tool{Name: "ping"}, func(context.Context, *mcp.CallToolRequest, map[string]any) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "pong"}}}, nil, nil
		})
		if err := server.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
			os.Exit(1)
		}
		os.Exit(0) // Keep test harness output off the protocol's stdout.
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// ctx 超时后杀掉子进程；WaitDelay 保证子进程残留的管道不会让 Wait 一直阻塞
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestOfficialSDKStdioInteroperability$")
	cmd.Env = append(os.Environ(), "GOAGENT_MCP_CHILD=1")
	cmd.WaitDelay = time.Second
	session, err := Connect(ctx, &mcp.CommandTransport{Command: cmd})
	require.NoError(t, err)
	defer session.Close()
	tools, err := Tools(ctx, session)
	require.NoError(t, err)
	require.Len(t, tools, 1)
	result, err := tools[0].Invoke(ctx, &interfaces.ToolInput{Args: map[string]interface{}{}})
	require.NoError(t, err)
	require.Equal(t, "pong", result.Result.(*mcp.CallToolResult).Content[0].(*mcp.TextContent).Text)
}

func TestToolOptions(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	for _, name := range []string{"echo", "hidden"} {
		mcp.AddTool(server, &mcp.Tool{Name: name}, func(context.Context, *mcp.CallToolRequest, map[string]any) (*mcp.CallToolResult, any, error) {
			return nil, nil, fmt.Errorf("deliberate failure")
		})
	}
	httpServer := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{JSONResponse: true}))
	defer httpServer.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	session, err := Connect(ctx, &mcp.StreamableClientTransport{Endpoint: httpServer.URL})
	require.NoError(t, err)
	defer session.Close()
	adapted, err := Tools(ctx, session,
		WithToolName(func(name string) (string, bool) { return "mcp__srv__" + name, name != "hidden" }),
		WithToolErrorsAsRejected(),
		WithDurablePolicy(durable.OperationPolicy{MaxAttempts: 1}))
	require.NoError(t, err)
	require.Len(t, adapted, 1)
	require.Equal(t, "mcp__srv__echo", adapted[0].Name())
	require.Equal(t, 1, adapted[0].(tools.DurablePolicyProvider).DurableOperationPolicy().MaxAttempts)
	out, err := adapted[0].Invoke(ctx, &interfaces.ToolInput{Args: map[string]any{}})
	require.NoError(t, err)
	msg, rejected := tools.RejectedResult(out)
	require.True(t, rejected)
	require.Contains(t, msg, "deliberate failure")
}
