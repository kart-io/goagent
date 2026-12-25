package remote

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

// O-01：A2A 出站 HTTP 请求必须携带 W3C traceparent 请求头，且 ExtractTraceContext 可还原远端 SpanContext。
func TestA2AOutboundPropagatesTraceParent(t *testing.T) {
	_, inner := newFakePeer(t)
	var seenHeaders http.Header
	client, err := Connect(context.Background(), inner.URL, &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if tp := r.Header.Get("traceparent"); tp != "" {
				seenHeaders = r.Header.Clone()
			}
			return inner.Client().Transport.RoundTrip(r)
		}),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Destroy() })

	tool, err := Tool(client, "remote_agent", "remote peer")
	require.NoError(t, err)

	tp := sdktrace.NewTracerProvider()
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	spanCtx, span := tp.Tracer("test").Start(tools.WithSessionID(context.Background(), "s1"), "a2a-call")
	defer span.End()

	_, err = tool.Invoke(spanCtx, &interfaces.ToolInput{Args: map[string]any{"action": "send", "input": "hello"}})
	require.NoError(t, err)
	require.NotNil(t, seenHeaders, "A2A 出站 HTTP 请求必须携带 traceparent 头")
	wantTraceID := trace.SpanContextFromContext(spanCtx).TraceID()
	require.Contains(t, seenHeaders.Get("traceparent"), wantTraceID.String())

	extracted := ExtractTraceContext(context.Background(), seenHeaders)
	require.Equal(t, wantTraceID, trace.SpanContextFromContext(extracted).TraceID())
}
