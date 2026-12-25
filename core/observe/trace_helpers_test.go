package observe

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

const validTraceParent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"

func TestSetPolicyOverwritesVersionWhenPolicyIDSwitches(t *testing.T) {
	tests := []struct {
		name        string
		calls       [][2]string
		wantID      string
		wantVersion string
	}{
		{"只设策略 ID 与版本", [][2]string{{"p1", "v1"}}, "p1", "v1"},
		{"切换策略 ID 时清空旧版本", [][2]string{{"p1", "v1"}, {"p2", ""}}, "p2", ""},
		{"仅更新版本保留策略 ID", [][2]string{{"p1", "v1"}, {"", "v2"}}, "p1", "v2"},
		{"两者皆空不改写", [][2]string{{"p1", "v1"}, {"", ""}}, "p1", "v1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []Event
			ctx := WithObserver(context.Background(), ObserverFunc(func(_ context.Context, e Event) { got = append(got, e) }))
			ctx, end := Start(ctx, Event{Type: "tool", Path: "charge"})
			for _, c := range tt.calls {
				SetPolicy(ctx, c[0], c[1])
			}
			end(nil, false)
			require.Len(t, got, 2)
			require.Equal(t, tt.wantID, got[1].PolicyID)
			require.Equal(t, tt.wantVersion, got[1].PolicyVersion)
		})
	}
}

func TestSetPolicyAndStartAreNoOpsWhenObservationDisabled(t *testing.T) {
	ctx, end := Start(context.Background(), Event{Type: "tool", Path: "charge"})
	require.NotPanics(t, func() {
		SetPolicy(ctx, "p1", "v1")
		end(nil, false)
	})
}

func TestWorkflowIDContext(t *testing.T) {
	ctx := context.Background()
	require.Equal(t, ctx, WithWorkflowID(ctx, ""), "空 ID 不改写上下文")
	require.Equal(t, "wf-1", WorkflowIDFromContext(WithWorkflowID(ctx, "wf-1")))
	require.Empty(t, WorkflowIDFromContext(ctx))
	//nolint:staticcheck // 显式验证 nil 上下文不 panic
	require.Empty(t, WorkflowIDFromContext(nil))
}

func TestTraceParentRoundTripAndInvalidInputs(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

	tp1, ts1 := TraceParentFromContext(context.Background())
	require.Empty(t, tp1)
	require.Empty(t, ts1)
	//nolint:staticcheck // 显式验证 nil 上下文不 panic
	tp2, _ := TraceParentFromContext(nil)
	require.Empty(t, tp2)

	spanCtx, span := tp.Tracer("t").Start(context.Background(), "s")
	defer span.End()
	parent, _ := TraceParentFromContext(spanCtx)
	require.Contains(t, parent, span.SpanContext().TraceID().String(), "traceparent 保留 trace id")

	ctx := context.Background()
	require.Equal(t, ctx, ExtractTraceContext(ctx, "", ""), "空 traceparent 原样返回")
	withState := ExtractTraceContext(ctx, validTraceParent, "vendor=a")
	_, state := TraceParentFromContext(withState)
	require.Equal(t, "vendor=a", state)
	invalid := ExtractTraceContext(ctx, "not-a-traceparent", "")
	got, _ := TraceParentFromContext(invalid)
	require.Empty(t, got, "非法 traceparent 不产生有效 SpanContext")
}

func TestRemoteSpanLinkRejectsEmptyAndInvalid(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct{ name, parent string }{{"空", ""}, {"非法", "bogus"}} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, ctx, WithRemoteSpanLink(ctx, tc.parent, ""))
			_, _, ok := consumeSpanLink(WithRemoteSpanLink(ctx, tc.parent, ""))
			require.False(t, ok)
		})
	}
	//nolint:staticcheck // 显式验证 nil 上下文不 panic
	_, _, ok := consumeSpanLink(nil)
	require.False(t, ok)

	linked := WithRemoteSpanLink(ctx, validTraceParent, "")
	next, link, ok := consumeSpanLink(linked)
	require.True(t, ok)
	require.True(t, link.SpanContext.IsValid())
	_, _, again := consumeSpanLink(next)
	require.False(t, again, "link 只被消费一次")
}

func TestAddRemoteSpanLinkAttachesToActiveSpan(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

	//nolint:staticcheck // 显式验证 nil 上下文不 panic
	require.NotPanics(t, func() { AddRemoteSpanLink(nil, validTraceParent, "") })
	require.NotPanics(t, func() { AddRemoteSpanLink(context.Background(), validTraceParent, "") })

	ctx, span := tp.Tracer("t").Start(context.Background(), "resume")
	AddRemoteSpanLink(ctx, "", "")
	AddRemoteSpanLink(ctx, validTraceParent, "")
	span.End()

	spans := exporter.GetSpans()
	require.Len(t, spans, 1)
	require.Len(t, spans[0].Links, 1)
	require.Equal(t, "4bf92f3577b34da6a3ce929d0e0e4736", spans[0].Links[0].SpanContext.TraceID().String())
}
