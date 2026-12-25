package remote

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/interfaces"
)

func TestInputContinuationKeepsDelegationRole(t *testing.T) {
	var mu sync.Mutex
	var chains [][]string
	srv := mcp.NewServer(&mcp.Implementation{Name: "委托角色回归", Version: "1"}, nil)
	srv.AddTool(&mcp.Tool{Name: "review", InputSchema: map[string]any{"type": "object"}}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		p, _ := PrincipalFromMeta(req.Params.Meta)
		mu.Lock()
		chains = append(chains, p.DelegationChain)
		mu.Unlock()
		switch req.Params.RequestState {
		case "second":
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "完成"}}}, nil
		case "first":
			return &mcp.CallToolResult{RequestState: "second", InputRequests: mcp.InputRequestMap{"answer": &mcp.ElicitParams{Mode: "form", Message: "再确认", RequestedSchema: map[string]any{"type": "object", "properties": map[string]any{}}}}}, nil
		}
		return &mcp.CallToolResult{RequestState: "first", InputRequests: mcp.InputRequestMap{"answer": &mcp.ElicitParams{Mode: "form", Message: "请确认", RequestedSchema: map[string]any{"type": "object", "properties": map[string]any{}}}}}, nil
	})
	h := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true}))
	t.Cleanup(h.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)

	root := interfaces.Principal{Subject: "bob", TenantID: "t1"}
	authCtx, err := interfaces.BindAuthority(ctx, root.Delegate("hop-1"), interfaces.AuthorityScope{})
	require.NoError(t, err)
	want := []string{"hop-1", "hop-2"}
	answer := func() mcp.InputResponseMap {
		return mcp.InputResponseMap{"answer": &mcp.ElicitResult{Action: "accept", Content: map[string]any{}}}
	}

	tests := []struct {
		name string
		run  func(t *testing.T, s *mcp.ClientSession)
	}{
		{
			name: "宿主输入处理器内部续接",
			run: func(t *testing.T, s *mcp.ClientSession) {
				adapted, err := Tools(ctx, s, WithDelegationRole("hop-2"), WithPrincipalPropagation(), WithInputHandler(func(context.Context, *InputRequiredError) (mcp.InputResponseMap, error) {
					return answer(), nil
				}, 3))
				require.NoError(t, err)
				out, err := adapted[0].Invoke(authCtx, &interfaces.ToolInput{Args: map[string]any{}})
				require.NoError(t, err)
				require.True(t, out.Success)
			},
		},
		{
			name: "检查点序列化后在新连接上续接",
			run: func(t *testing.T, s *mcp.ClientSession) {
				adapted, err := Tools(ctx, s, WithDelegationRole("hop-2"), WithPrincipalPropagation())
				require.NoError(t, err)
				_, err = adapted[0].Invoke(authCtx, &interfaces.ToolInput{Args: map[string]any{}})
				var pending *InputRequiredError
				require.ErrorAs(t, err, &pending)
				raw, err := json.Marshal(pending)
				require.NoError(t, err)
				var restored InputRequiredError
				require.NoError(t, json.Unmarshal(raw, &restored))
				_, err = restored.Continue(authCtx, s, answer())
				require.ErrorAs(t, err, &pending)
				_, err = pending.Continue(authCtx, s, answer())
				require.NoError(t, err)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mu.Lock()
			chains = nil
			mu.Unlock()
			s, err := Connect(ctx, &mcp.StreamableClientTransport{Endpoint: h.URL})
			require.NoError(t, err)
			defer s.Close()
			tt.run(t, s)
			mu.Lock()
			defer mu.Unlock()
			require.Len(t, chains, 3)
			for i, c := range chains {
				require.Equal(t, want, c, "第 %d 次调用的委托链", i+1)
			}
		})
	}
}
