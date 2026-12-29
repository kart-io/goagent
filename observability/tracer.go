package observability

import (
	"context"
	"slices"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// AgentTracer Agent 追踪器
type AgentTracer struct {
	tracer trace.Tracer
}

// NewAgentTracer 创建 Agent 追踪器
func NewAgentTracer(provider *TelemetryProvider, name string) *AgentTracer {
	return &AgentTracer{
		tracer: provider.GetTracer(name),
	}
}

// StartSpan 开始 Span
func (t *AgentTracer) StartSpan(ctx context.Context, name string, opts ...trace.SpanStartOption) (context.Context, trace.Span) {
	return t.tracer.Start(ctx, name, opts...)
}

// SpanFromContext 从上下文获取 Span
func (t *AgentTracer) SpanFromContext(ctx context.Context) trace.Span {
	return trace.SpanFromContext(ctx)
}

// AddEvent 添加事件
func (t *AgentTracer) AddEvent(ctx context.Context, name string, attrs ...attribute.KeyValue) {
	span := trace.SpanFromContext(ctx)
	span.AddEvent(name, trace.WithAttributes(attrs...))
}

// SetAttributes 设置属性
func (t *AgentTracer) SetAttributes(ctx context.Context, attrs ...attribute.KeyValue) {
	span := trace.SpanFromContext(ctx)
	span.SetAttributes(attrs...)
}

// RecordError records err on the span in ctx and marks the span failed. A nil err is ignored.
func (t *AgentTracer) RecordError(ctx context.Context, err error, opts ...trace.EventOption) {
	if err == nil {
		return
	}
	span := trace.SpanFromContext(ctx)
	span.RecordError(err, opts...)
	span.SetStatus(codes.Error, err.Error())
}

// SetStatus 设置状态
func (t *AgentTracer) SetStatus(ctx context.Context, code codes.Code, description string) {
	span := trace.SpanFromContext(ctx)
	span.SetStatus(code, description)
}

// StartAgentSpan 启动 Agent 执行 span
func (t *AgentTracer) StartAgentSpan(ctx context.Context, agentName string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	attrs = append(slices.Clip(attrs), attribute.String(AttrAgentName, agentName))
	return t.StartSpan(ctx, SpanAgentExecute, trace.WithAttributes(attrs...))
}

// StartToolSpan 启动工具调用 span
func (t *AgentTracer) StartToolSpan(ctx context.Context, toolName string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	attrs = append(slices.Clip(attrs), attribute.String(AttrToolName, toolName))
	return t.StartSpan(ctx, SpanToolCall, trace.WithAttributes(attrs...))
}

// StartLLMSpan 启动 LLM 调用 span
func (t *AgentTracer) StartLLMSpan(ctx context.Context, model string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	attrs = append(slices.Clip(attrs), attribute.String(AttrLLMModel, model))
	return t.StartSpan(ctx, SpanLLMCall, trace.WithAttributes(attrs...))
}

// StartMemorySpan 启动内存操作 span
func (t *AgentTracer) StartMemorySpan(ctx context.Context, operation string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	attrs = append(slices.Clip(attrs), attribute.String(AttrMemoryOperation, operation))
	return t.StartSpan(ctx, SpanMemoryAccess, trace.WithAttributes(attrs...))
}

// StartChainSpan 启动链执行 span
func (t *AgentTracer) StartChainSpan(ctx context.Context, chainName string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	attrs = append(slices.Clip(attrs), attribute.String(AttrChainName, chainName))
	return t.StartSpan(ctx, SpanChainExecute, trace.WithAttributes(attrs...))
}

// WithSpanContext 在新 span 中执行函数
func (t *AgentTracer) WithSpanContext(ctx context.Context, spanName string, fn func(context.Context) error, attrs ...attribute.KeyValue) error {
	ctx, span := t.StartSpan(ctx, spanName, trace.WithAttributes(attrs...))
	defer span.End()

	err := fn(ctx)
	if err != nil {
		t.RecordError(ctx, err)
	}

	return err
}

// GetTracer 获取底层 tracer
func (t *AgentTracer) GetTracer() trace.Tracer {
	return t.tracer
}

// Helper functions for common trace attributes

// AgentAttributes 创建 Agent 属性
func AgentAttributes(agentName, agentType string) []attribute.KeyValue {
	return []attribute.KeyValue{
		attribute.String(AttrAgentName, agentName),
		attribute.String(AttrAgentType, agentType),
	}
}

// ToolAttributes 创建工具属性
func ToolAttributes(toolName, toolType string) []attribute.KeyValue {
	return []attribute.KeyValue{
		attribute.String(AttrToolName, toolName),
		attribute.String(AttrToolType, toolType),
	}
}

// LLMAttributes 创建 LLM 属性
func LLMAttributes(model, provider string, tokens int) []attribute.KeyValue {
	return []attribute.KeyValue{
		attribute.String(AttrLLMModel, model),
		attribute.String(AttrLLMProvider, provider),
		attribute.Int(AttrLLMTokens, tokens),
	}
}

// MemoryAttributes 创建内存属性
func MemoryAttributes(operation, memoryType string, size int) []attribute.KeyValue {
	return []attribute.KeyValue{
		attribute.String(AttrMemoryOperation, operation),
		attribute.String(AttrMemoryType, memoryType),
		attribute.Int(AttrMemorySize, size),
	}
}

// ErrorAttributes 创建错误属性
func ErrorAttributes(errorType, errorMessage string) []attribute.KeyValue {
	return []attribute.KeyValue{
		attribute.String(AttrErrorType, errorType),
		attribute.String(AttrErrorMessage, errorMessage),
	}
}
