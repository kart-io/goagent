package observe

import (
	"bytes"
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/kart-io/goagent/internal/execscope"
)

// O-01 & O-02：事件、span 属性与日志均包含 SessionID、WorkflowID、CallID，并支持跨检查点 Span Link。
func TestEventAndSpanCorrelationFieldsAndLinks(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	tracer := tp.Tracer("test")

	// 第一次执行产生 SpanContext 并导出 traceparent。
	firstCtx, firstSpan := tracer.Start(context.Background(), "first-run")
	traceParent, traceState := TraceParentFromContext(firstCtx)
	require.NotEmpty(t, traceParent)
	firstTraceID := firstSpan.SpanContext().TraceID()
	firstSpan.End()

	// 恢复时构造新执行上下文并挂载 WithRemoteSpanLink + SessionID + WorkflowID + CallID。
	var got []Event
	var logBuf bytes.Buffer
	ctx := execscope.WithSessionID(context.Background(), "sess-42")
	ctx = WithWorkflowID(ctx, "wf-sub-9")
	ctx = WithRunID(ctx, "root-run-1")
	ctx = WithTracer(ctx, tracer)
	ctx = WithObserver(ctx, ObserverFunc(func(_ context.Context, e Event) { got = append(got, e) }))
	ctx = AddObserver(ctx, NewLogObserver(textLogger(&logBuf)))
	ctx = WithRemoteSpanLink(ctx, traceParent, traceState)

	callCtx, end := Start(ctx, Event{Type: "tool", Path: "charge", CallID: "call-7"})
	end(nil, false)
	_ = callCtx

	require.Len(t, got, 2)
	for _, ev := range got {
		require.Equal(t, "root-run-1", ev.RunID)
		require.Equal(t, "sess-42", ev.SessionID)
		require.Equal(t, "wf-sub-9", ev.WorkflowID)
		require.Equal(t, "call-7", ev.CallID)
	}
	require.Contains(t, logBuf.String(), "session_id=sess-42")
	require.Contains(t, logBuf.String(), "workflow_id=wf-sub-9")
	require.Contains(t, logBuf.String(), "call_id=call-7")

	spans := exporter.GetSpans()
	require.Len(t, spans, 2)
	resumed := spans[1]
	attrMap := map[attribute.Key]string{}
	for _, a := range resumed.Attributes {
		attrMap[a.Key] = a.Value.AsString()
	}
	require.Equal(t, "root-run-1", attrMap["goagent.run_id"])
	require.Equal(t, "sess-42", attrMap["goagent.session_id"])
	require.Equal(t, "wf-sub-9", attrMap["goagent.workflow_id"])
	require.Equal(t, "call-7", attrMap["goagent.call_id"])
	require.Len(t, resumed.Links, 1, "恢复后的 span 必须链接到检查点保存的 SpanContext")
	require.Equal(t, firstTraceID, resumed.Links[0].SpanContext.TraceID())
}
