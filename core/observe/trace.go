package observe

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

type (
	workflowIDKey struct{}
	spanLinkKey   struct{}
)

// WithWorkflowID attaches the logical workflow or graph ID to observation
// events and spans in ctx without overwriting the root RunID (O-02).
func WithWorkflowID(ctx context.Context, id string) context.Context {
	if id == "" {
		return ctx
	}
	return context.WithValue(ctx, workflowIDKey{}, id)
}

// WorkflowIDFromContext returns the workflow ID attached via WithWorkflowID.
func WorkflowIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(workflowIDKey{}).(string)
	return id
}

// TraceParentFromContext serializes the active SpanContext in ctx as W3C
// traceparent and tracestate strings. Returns empty strings if ctx has no
// valid SpanContext (O-01).
func TraceParentFromContext(ctx context.Context) (traceParent, traceState string) {
	if ctx == nil || !trace.SpanContextFromContext(ctx).IsValid() {
		return "", ""
	}
	carrier := propagation.MapCarrier{}
	propagation.TraceContext{}.Inject(ctx, carrier)
	return carrier["traceparent"], carrier["tracestate"]
}

// ExtractTraceContext extracts a remote W3C SpanContext from traceparent and
// tracestate into ctx. Returns ctx unchanged when traceParent is empty or
// invalid (O-01).
func ExtractTraceContext(ctx context.Context, traceParent, traceState string) context.Context {
	if traceParent == "" {
		return ctx
	}
	carrier := propagation.MapCarrier{"traceparent": traceParent}
	if traceState != "" {
		carrier["tracestate"] = traceState
	}
	return propagation.TraceContext{}.Extract(ctx, carrier)
}

func remoteSpanLink(traceParent, traceState string) (trace.Link, bool) {
	if traceParent == "" {
		return trace.Link{}, false
	}
	sc := trace.SpanContextFromContext(ExtractTraceContext(context.Background(), traceParent, traceState))
	if !sc.IsValid() {
		return trace.Link{}, false
	}
	return trace.Link{
		SpanContext: sc,
		Attributes:  []attribute.KeyValue{attribute.String("goagent.link_kind", "resume")},
	}, true
}

// WithRemoteSpanLink attaches a W3C Trace Context span link (for example, from
// a durable checkpoint) to ctx so the next observe.Start span records a link
// back to the prior execution span (O-01).
func WithRemoteSpanLink(ctx context.Context, traceParent, traceState string) context.Context {
	link, ok := remoteSpanLink(traceParent, traceState)
	if !ok {
		return ctx
	}
	return context.WithValue(ctx, spanLinkKey{}, link)
}

// AddRemoteSpanLink adds a link from the currently active span in ctx to the
// remote SpanContext encoded in traceParent/tracestate (O-01).
func AddRemoteSpanLink(ctx context.Context, traceParent, traceState string) {
	if ctx == nil {
		return
	}
	link, ok := remoteSpanLink(traceParent, traceState)
	if !ok {
		return
	}
	span := trace.SpanFromContext(ctx)
	if span.IsRecording() {
		span.AddLink(link)
	}
}

func consumeSpanLink(ctx context.Context) (context.Context, trace.Link, bool) {
	if ctx == nil {
		return ctx, trace.Link{}, false
	}
	link, ok := ctx.Value(spanLinkKey{}).(trace.Link)
	if !ok || !link.SpanContext.IsValid() {
		return ctx, trace.Link{}, false
	}
	// 清空子上下文上的待消费 link，仅由当前恢复的 span 挂载一次。
	return context.WithValue(ctx, spanLinkKey{}, trace.Link{}), link, true
}
