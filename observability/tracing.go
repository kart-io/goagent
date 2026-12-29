package observability

import (
	"context"
	"slices"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

var tracer = otel.Tracer("agent")

// 以下各处追加属性前先 slices.Clip：变参直接共享调用方的底层数组，写进其空余容量会串改并发调用的属性。

// StartAgentSpan 启动 Agent span
func StartAgentSpan(ctx context.Context, agentName string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	attrs = append(slices.Clip(attrs), attribute.String("agent.name", agentName))
	return tracer.Start(ctx, "agent.execute", trace.WithAttributes(attrs...))
}

// StartToolSpan 启动工具 span
func StartToolSpan(ctx context.Context, toolName string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	attrs = append(slices.Clip(attrs), attribute.String("tool.name", toolName))
	return tracer.Start(ctx, "tool.call", trace.WithAttributes(attrs...))
}

// StartRemoteAgentSpan 启动远程 Agent span
func StartRemoteAgentSpan(ctx context.Context, service, agentName string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	attrs = append(
		slices.Clip(attrs),
		attribute.String("service.name", service),
		attribute.String("agent.name", agentName),
	)
	return tracer.Start(ctx, "remote_agent.call", trace.WithAttributes(attrs...))
}

// RecordError 记录错误到 span
func RecordError(span trace.Span, err error) {
	if err != nil {
		span.SetStatus(codes.Error, err.Error())
		span.RecordError(err)
	}
}

// AddAttributes 添加属性到 span
func AddAttributes(span trace.Span, attrs ...attribute.KeyValue) {
	span.SetAttributes(attrs...)
}

// AddEvent 添加事件到 span
func AddEvent(span trace.Span, name string, attrs ...attribute.KeyValue) {
	span.AddEvent(name, trace.WithAttributes(attrs...))
}
