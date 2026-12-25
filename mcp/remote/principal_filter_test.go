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
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

type principalSeen struct {
	p  interfaces.Principal
	ok bool
}

// principalInputServer 第一次调用要求输入，续接后完成；记录每次调用收到的 Principal。
func principalInputServer(t *testing.T) (context.Context, *mcp.ClientSession, func() []principalSeen) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	var (
		mu   sync.Mutex
		seen []principalSeen
	)
	srv := mcp.NewServer(&mcp.Implementation{Name: "principal", Version: "1"}, nil)
	srv.AddTool(&mcp.Tool{Name: "review", InputSchema: map[string]any{"type": "object"}}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		p, ok := PrincipalFromMeta(req.Params.Meta)
		mu.Lock()
		seen = append(seen, principalSeen{p, ok})
		mu.Unlock()
		if req.Params.RequestState == "" {
			return &mcp.CallToolResult{RequestState: "first", InputRequests: mcp.InputRequestMap{"answer": &mcp.ElicitParams{Mode: "form", Message: "请确认", RequestedSchema: map[string]any{"type": "object", "properties": map[string]any{}}}}}, nil
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "完成"}}}, nil
	})
	h := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true}))
	t.Cleanup(h.Close)
	s, err := Connect(ctx, &mcp.StreamableClientTransport{Endpoint: h.URL})
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	ctx, err = interfaces.BindAuthority(ctx, interfaces.Principal{Subject: "bob", TenantID: "t1", Roles: []string{"ops"}}, interfaces.AuthorityScope{})
	require.NoError(t, err)
	return ctx, s, func() []principalSeen {
		mu.Lock()
		defer mu.Unlock()
		return append([]principalSeen(nil), seen...)
	}
}

func stripPrincipal(p interfaces.Principal) (interfaces.Principal, bool) {
	return interfaces.Principal{Subject: p.Subject, DelegationChain: p.DelegationChain}, true
}

// 默认不外发 Principal；通过 WithPrincipalPropagation 或 WithPrincipalFilter 显式开启，进程内续接每一轮都经过同一策略（G-08）。
func TestPrincipalFilterControlsOutboundPrincipal(t *testing.T) {
	answer := func(context.Context, *InputRequiredError) (mcp.InputResponseMap, error) { return inputAnswer(), nil }
	tests := []struct {
		name string
		opts []Option
		want *interfaces.Principal
	}{
		{"默认不外发 Principal", nil, nil},
		{"显式开启后外发完整 Principal", []Option{WithPrincipalPropagation()}, &interfaces.Principal{Subject: "bob", TenantID: "t1", Roles: []string{"ops"}, DelegationChain: []string{"hop"}}},
		{"过滤器在委托之后裁剪字段", []Option{WithPrincipalFilter(stripPrincipal)}, &interfaces.Principal{Subject: "bob", DelegationChain: []string{"hop"}}},
		{"过滤器返回 false 时不外发", []Option{WithPrincipalFilter(func(interfaces.Principal) (interfaces.Principal, bool) { return interfaces.Principal{}, false })}, nil},
		{"过滤结果无效时不外发", []Option{WithPrincipalFilter(func(interfaces.Principal) (interfaces.Principal, bool) {
			return interfaces.Principal{TenantID: "t1"}, true
		})}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, s, seen := principalInputServer(t)
			adapted, err := Tools(ctx, s, append([]Option{WithDelegationRole("hop"), WithInputHandler(answer, 1)}, tt.opts...)...)
			require.NoError(t, err)
			_, err = adapted[0].Invoke(ctx, &interfaces.ToolInput{Args: map[string]any{}})
			require.NoError(t, err)
			calls := seen()
			require.Len(t, calls, 2)
			for i, c := range calls {
				if tt.want == nil {
					require.False(t, c.ok, "第 %d 次调用不应外发 Principal", i)
					continue
				}
				require.True(t, c.ok, "第 %d 次调用", i)
				require.Equal(t, *tt.want, c.p, "第 %d 次调用", i)
			}
		})
	}
}

// 序列化保存的续接点丢失过滤器：默认与配置过过滤器的工具恢复后都不外发 Principal，仅 WithPrincipalPropagation 恢复后继续外发。
func TestRestoredContinuationHonorsPrincipalFilter(t *testing.T) {
	tests := []struct {
		name   string
		opts   []Option
		sendOK bool
	}{
		{"默认不外发", nil, false},
		{"显式开启完整外发恢复后照常外发", []Option{WithPrincipalPropagation()}, true},
		{"配置过过滤器恢复后不外发", []Option{WithPrincipalFilter(stripPrincipal)}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, s, seen := principalInputServer(t)
			adapted, err := Tools(ctx, s, tt.opts...)
			require.NoError(t, err)
			_, err = adapted[0].Invoke(ctx, &interfaces.ToolInput{Args: map[string]any{}})
			var pending *InputRequiredError
			require.ErrorAs(t, err, &pending)
			raw, err := json.Marshal(pending)
			require.NoError(t, err)
			var restored InputRequiredError
			require.NoError(t, json.Unmarshal(raw, &restored))
			_, err = restored.Continue(ctx, s, inputAnswer())
			require.NoError(t, err)
			calls := seen()
			require.Len(t, calls, 2)
			require.Equal(t, tt.sendOK, calls[1].ok)
		})
	}
}

// 持久等待恢复后发出的续接调用同样经过过滤器。
func TestDurableInputResumeHonorsPrincipalFilter(t *testing.T) {
	ctx, s, seen := principalInputServer(t)
	adapted, err := Tools(ctx, s, WithDurableInput("v1"), WithDelegationRole("hop"), WithPrincipalFilter(stripPrincipal))
	require.NoError(t, err)
	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(adapted[0]))
	d, err := tools.NewDispatcher(reg, tools.DispatchConfig{
		MetadataOverrides: map[string]tools.MetadataOverride{
			"review": {Danger: interfaces.DangerMedium, UntrustedOutput: true},
		},
	})
	require.NoError(t, err)
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	runCtx := durable.WithJournal(durable.WithExecutionKey(ctx, "parent"), store)
	req := tools.ToolRequest{Name: "review", Input: &interfaces.ToolInput{CallID: "c1", Args: map[string]any{}}}

	_, err = d.Invoke(runCtx, req)
	waits := durable.Waits(err)
	require.Len(t, waits, 1, "%v", err)
	answer, err := json.Marshal(inputAnswer())
	require.NoError(t, err)
	out, err := d.Invoke(durable.WithResume(runCtx, waits[0].Path[len(waits[0].Path)-1].Key, string(answer)), req)
	require.NoError(t, err)
	require.True(t, out.Success)

	calls := seen()
	require.Len(t, calls, 2, "恢复时回放初始调用，只发送续接")
	want := interfaces.Principal{Subject: "bob", DelegationChain: []string{"hop"}}
	for i, c := range calls {
		require.True(t, c.ok, "第 %d 次调用", i)
		require.Equal(t, want, c.p, "第 %d 次调用", i)
	}
}
