package remote

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/kart-io/goagent/interfaces"
)

// O-01：MCP 客户端出站调用必须将活动 SpanContext 以 W3C traceparent 写入 _meta。
func TestMCPOutboundPropagatesTraceParent(t *testing.T) {
	var seenTraceParent string
	srv := mcp.NewServer(&mcp.Implementation{Name: "trace-test", Version: "1"}, nil)
	srv.AddTool(&mcp.Tool{Name: "ping", InputSchema: map[string]any{"type": "object"}}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if req.Params != nil && req.Params.Meta != nil {
			seenTraceParent, _ = req.Params.Meta["traceparent"].(string)
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "pong"}}}, nil
	})
	h := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true}))
	t.Cleanup(h.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	s, err := Connect(ctx, &mcp.StreamableClientTransport{Endpoint: h.URL})
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })

	adapted, err := Tools(ctx, s)
	require.NoError(t, err)
	require.Len(t, adapted, 1)

	tp := sdktrace.NewTracerProvider()
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	spanCtx, span := tp.Tracer("test").Start(ctx, "mcp-call")
	defer span.End()

	_, err = adapted[0].Invoke(spanCtx, &interfaces.ToolInput{Args: map[string]any{}})
	require.NoError(t, err)
	require.NotEmpty(t, seenTraceParent, "MCP 出站 _meta 必须携带 traceparent")
	require.Contains(t, seenTraceParent, trace.SpanContextFromContext(spanCtx).TraceID().String())
}
