package remote

import (
	"context"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"

	"github.com/kart-io/goagent/interfaces"
)

const metaTraceParent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"

func TestExtractTraceContext(t *testing.T) {
	tests := []struct {
		name      string
		meta      mcp.Meta
		wantValid bool
		wantState string
	}{
		{"空 meta", nil, false, ""},
		{"缺少 traceparent", mcp.Meta{"other": "x"}, false, ""},
		{"traceparent 非字符串", mcp.Meta{TraceParentMetaKey: 42}, false, ""},
		{"traceparent 非法", mcp.Meta{TraceParentMetaKey: "bogus"}, false, ""},
		{"仅 traceparent", mcp.Meta{TraceParentMetaKey: metaTraceParent}, true, ""},
		{"traceparent 加 tracestate", mcp.Meta{TraceParentMetaKey: metaTraceParent, TraceStateMetaKey: "vendor=a"}, true, "vendor=a"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sc := trace.SpanContextFromContext(ExtractTraceContext(context.Background(), tt.meta))
			require.Equal(t, tt.wantValid, sc.IsValid())
			if tt.wantValid {
				require.Equal(t, "4bf92f3577b34da6a3ce929d0e0e4736", sc.TraceID().String())
				require.Equal(t, tt.wantState, sc.TraceState().String())
			}
		})
	}
}

func TestPrincipalFromMetaRejectsMalformedValues(t *testing.T) {
	tests := []struct {
		name string
		meta mcp.Meta
	}{
		{"空 meta", nil},
		{"键不存在", mcp.Meta{"other": 1}},
		{"值为 nil", mcp.Meta{PrincipalMetaKey: nil}},
		{"无法序列化", mcp.Meta{PrincipalMetaKey: make(chan int)}},
		{"JSON 类型不符", mcp.Meta{PrincipalMetaKey: "not-an-object"}},
		{"主体无效", mcp.Meta{PrincipalMetaKey: map[string]any{}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, ok := PrincipalFromMeta(tt.meta)
			require.False(t, ok)
		})
	}
}

func TestCloneCallParamsIsolatesMeta(t *testing.T) {
	require.Nil(t, cloneCallParams(nil))

	orig := &mcp.CallToolParams{Name: "ping", Meta: mcp.Meta{"k": "v"}}
	cp := cloneCallParams(orig)
	cp.Meta["k"] = "changed"
	cp.Meta["extra"] = 1
	require.Equal(t, "v", orig.Meta["k"], "副本改写不影响原 Meta")
	require.NotContains(t, orig.Meta, "extra")
}

// 2026-07-28 协议的服务端在每次结果的 _meta 里附带自身信息（可含内嵌图标）；结果会整体交给模型，不能让它占用上下文。
func TestToolResultOmitsServerInfo(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "订单服务", Version: "1", Icons: []mcp.Icon{{Source: "data:image/svg+xml;base64,PHN2Zy8+"}}}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "查询"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Meta: mcp.Meta{"trace": "业务自带"}, Content: []mcp.Content{&mcp.TextContent{Text: "已发货"}}}, nil, nil
	})
	clientSide, serverSide := mcp.NewInMemoryTransports()
	ss, err := server.Connect(t.Context(), serverSide, nil)
	require.NoError(t, err)
	defer func() { _ = ss.Close() }()
	session, err := Connect(t.Context(), clientSide)
	require.NoError(t, err)
	defer func() { _ = session.Close() }()
	remoteTools, err := Tools(t.Context(), session)
	require.NoError(t, err)
	out, err := remoteTools[0].Invoke(t.Context(), &interfaces.ToolInput{})
	require.NoError(t, err)
	require.Equal(t, mcp.Meta{"trace": "业务自带"}, out.Result.(*mcp.CallToolResult).Meta)
	require.Equal(t, "订单服务", session.InitializeResult().ServerInfo.Name)
}
