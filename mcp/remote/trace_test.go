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
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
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

// 持久 MCP 输入等待在不同 Trace/Span 下恢复时，traceparent 不得进入 durable.Do 意图哈希导致 ErrOperationIntentChanged，
// 且恢复后的续接调用必须携带新 Span 的 traceparent。
func TestMCPDurableInputResumeAcrossDifferentTraces(t *testing.T) {
	var mu sync.Mutex
	var traceParents []string
	srv := mcp.NewServer(&mcp.Implementation{Name: "durable-trace-test", Version: "1"}, nil)
	srv.AddTool(&mcp.Tool{Name: "review", InputSchema: map[string]any{"type": "object"}}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		mu.Lock()
		tp, _ := req.Params.Meta[TraceParentMetaKey].(string)
		traceParents = append(traceParents, tp)
		callNum := len(traceParents)
		mu.Unlock()
		if callNum == 1 {
			return &mcp.CallToolResult{
				RequestState: "step-1",
				InputRequests: mcp.InputRequestMap{
					"answer": &mcp.ElicitParams{Message: "confirm", RequestedSchema: map[string]any{"type": "object"}},
				},
			}, nil
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "done"}}}, nil
	})
	h := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true}))
	t.Cleanup(h.Close)

	baseCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	s, err := Connect(baseCtx, &mcp.StreamableClientTransport{Endpoint: h.URL})
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })

	adapted, err := Tools(baseCtx, s, WithDurableInput("v1"))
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

	tp := sdktrace.NewTracerProvider()
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

	// 首次调用在 Trace 1 下发起并暂停等待输入。
	spanCtx1, span1 := tp.Tracer("test").Start(baseCtx, "mcp-pause")
	traceID1 := trace.SpanContextFromContext(spanCtx1).TraceID().String()
	runCtx1 := durable.WithJournal(durable.WithExecutionKey(spanCtx1, "parent-trace"), store)
	req := tools.ToolRequest{Name: "review", Input: &interfaces.ToolInput{CallID: "c1", Args: map[string]any{}}}
	_, err = d.Invoke(runCtx1, req)
	span1.End()

	waits := durable.Waits(err)
	require.Len(t, waits, 1, "首次调用应暂停等待输入: %v", err)
	waitKey := waits[0].Path[len(waits[0].Path)-1].Key

	// 恢复调用在完全不同的 Trace 2 下执行：mcp/call/0 必须命中日志回放（不报 ErrOperationIntentChanged），
	// 且 mcp/call/1 出站 _meta 携带 Trace 2 的 traceparent。
	spanCtx2, span2 := tp.Tracer("test").Start(baseCtx, "mcp-resume")
	traceID2 := trace.SpanContextFromContext(spanCtx2).TraceID().String()
	require.NotEqual(t, traceID1, traceID2)
	answer, err := json.Marshal(mcp.InputResponseMap{"answer": &mcp.ElicitResult{Action: "accept"}})
	require.NoError(t, err)
	runCtx2 := durable.WithResume(durable.WithJournal(durable.WithExecutionKey(spanCtx2, "parent-trace"), store), waitKey, string(answer))
	out, err := d.Invoke(runCtx2, req)
	span2.End()
	require.NoError(t, err, "跨 Trace 恢复持久 MCP 调用不得触发 ErrOperationIntentChanged")
	require.True(t, out.Success)

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, traceParents, 2, "mcp/call/0 应从日志回放，总共只发送 2 次远端请求")
	require.Contains(t, traceParents[0], traceID1)
	require.Contains(t, traceParents[1], traceID2)
}
