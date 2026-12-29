package observability

import (
	"context"
	"errors"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

func TestTelemetryProvider_InvalidUTF8DoesNotDropBatch(t *testing.T) {
	server, provider := startTraceCollector(t)
	close(server.release)
	tracer := NewAgentTracer(provider, "客服")
	_, span := tracer.StartToolSpan(context.Background(), "查询订单")
	span.End()
	truncated := errors.New("供应方返回: " + "余额不足"[:4])
	require.ErrorIs(t, tracer.WithSpanContext(context.Background(), "退款", func(context.Context) error { return truncated }), truncated)

	require.NoError(t, provider.Shutdown(context.Background()))
	require.ElementsMatch(t, []string{"tool.call", "退款"}, server.spanNames())
}

func TestUTF8ExporterCleansEveryTextField(t *testing.T) {
	const bad = "查询\xff"
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(utf8Exporter{exporter}))
	attrs := []attribute.KeyValue{
		attribute.String(bad, bad),
		attribute.StringSlice("列表", []string{"正常", bad}),
		attribute.KeyValue{Key: "混合", Value: attribute.SliceValue(attribute.StringValue(bad), attribute.IntValue(7))},
		attribute.KeyValue{Key: "映射", Value: attribute.MapValue(attribute.String(bad, bad))},
		attribute.Int("数量", 3),
	}
	_, span := tp.Tracer("t").Start(context.Background(), bad,
		trace.WithAttributes(attrs...), trace.WithLinks(trace.Link{
			SpanContext: trace.NewSpanContext(trace.SpanContextConfig{TraceID: trace.TraceID{1}, SpanID: trace.SpanID{1}}),
			Attributes:  attrs,
		}))
	span.AddEvent(bad, trace.WithAttributes(attrs...))
	span.RecordError(errors.New(bad))
	span.End()

	got := exporter.GetSpans()
	require.Len(t, got, 1)
	require.Equal(t, "查询?", got[0].Name)
	require.Len(t, got[0].Links, 1)
	require.Len(t, got[0].Events, 2)
	require.True(t, validAttrs(got[0].Links[0].Attributes))
	for _, event := range got[0].Events {
		require.True(t, utf8.ValidString(event.Name))
		require.True(t, validAttrs(event.Attributes))
	}
	require.Equal(t, []attribute.KeyValue{
		attribute.String("查询?", "查询?"),
		attribute.StringSlice("列表", []string{"正常", "查询?"}),
		{Key: "混合", Value: attribute.SliceValue(attribute.StringValue("查询?"), attribute.IntValue(7))},
		{Key: "映射", Value: attribute.MapValue(attribute.String("查询?", "查询?"))},
		attribute.Int("数量", 3),
	}, got[0].Attributes)
	require.False(t, utf8.ValidString(attrs[0].Value.AsString()), "不得改写调用方的属性")
}
