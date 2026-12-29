package observability

import (
	"context"
	"net/http"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// DistributedTracer 分布式追踪器
type DistributedTracer struct {
	tp         trace.TracerProvider
	propagator propagation.TextMapPropagator
}

// NewDistributedTracer 创建分布式追踪器（未显式注入时回落到全局 TracerProvider；
// 全局 TextMapPropagator 未配置时回落到 W3C TraceContext，避免注入出空头）（O-03）。
func NewDistributedTracer() *DistributedTracer {
	return &DistributedTracer{}
}

// NewDistributedTracerWith creates a DistributedTracer wired directly to tp and
// propagator (for example TelemetryProvider.TracerProvider() and
// propagation.TraceContext{}) without requiring global otel registration (O-03).
func NewDistributedTracerWith(tp trace.TracerProvider, propagator propagation.TextMapPropagator) *DistributedTracer {
	return &DistributedTracer{tp: tp, propagator: propagator}
}

// otel 全局对象一旦被显式设置就不再委托，构造时取到的旧值会屏蔽之后安装的实现，所以每次调用时再取。
func (t *DistributedTracer) tracer() trace.Tracer {
	if t != nil && t.tp != nil {
		return t.tp.Tracer("distributed-agent")
	}
	return otel.Tracer("distributed-agent")
}

func (t *DistributedTracer) textMapPropagator() propagation.TextMapPropagator {
	if t != nil && t.propagator != nil {
		return t.propagator
	}
	if p := otel.GetTextMapPropagator(); p != nil && len(p.Fields()) > 0 {
		return p
	}
	return propagation.TraceContext{}
}

// InjectContext 注入上下文到 carrier
func (t *DistributedTracer) InjectContext(ctx context.Context, carrier propagation.TextMapCarrier) error {
	t.textMapPropagator().Inject(ctx, carrier)
	return nil
}

// ExtractContext 从 carrier 提取上下文
func (t *DistributedTracer) ExtractContext(ctx context.Context, carrier propagation.TextMapCarrier) context.Context {
	return t.textMapPropagator().Extract(ctx, carrier)
}

// StartRemoteSpan 开始远程 Span
func (t *DistributedTracer) StartRemoteSpan(ctx context.Context, name string, carrier propagation.TextMapCarrier) (context.Context, trace.Span) {
	// 从 carrier 提取上下文
	ctx = t.ExtractContext(ctx, carrier)
	// 启动新 span
	return t.tracer().Start(ctx, name)
}

// HTTPCarrier HTTP 载体
type HTTPCarrier struct {
	headers http.Header
}

// NewHTTPCarrier 创建 HTTP 载体
func NewHTTPCarrier(headers http.Header) *HTTPCarrier {
	return &HTTPCarrier{headers: headers}
}

// Get 获取值
func (c *HTTPCarrier) Get(key string) string {
	return c.headers.Get(key)
}

// Values returns every value of key, so propagators that accept repeated
// headers, such as baggage, read all of them (propagation.ValuesGetter).
func (c *HTTPCarrier) Values(key string) []string {
	return c.headers.Values(key)
}

// Set 设置值
func (c *HTTPCarrier) Set(key string, value string) {
	c.headers.Set(key, value)
}

// Keys 获取所有键
func (c *HTTPCarrier) Keys() []string {
	keys := make([]string, 0, len(c.headers))
	for k := range c.headers {
		keys = append(keys, k)
	}
	return keys
}

// MessageCarrier 消息载体（用于消息队列）
type MessageCarrier struct {
	metadata map[string]string
}

// NewMessageCarrier 创建消息载体
func NewMessageCarrier(metadata map[string]string) *MessageCarrier {
	if metadata == nil {
		metadata = make(map[string]string)
	}
	return &MessageCarrier{metadata: metadata}
}

// Get 获取值
func (c *MessageCarrier) Get(key string) string {
	return c.metadata[key]
}

// Set 设置值
func (c *MessageCarrier) Set(key string, value string) {
	c.metadata[key] = value
}

// Keys 获取所有键
func (c *MessageCarrier) Keys() []string {
	keys := make([]string, 0, len(c.metadata))
	for k := range c.metadata {
		keys = append(keys, k)
	}
	return keys
}

// GetMetadata 获取完整元数据
func (c *MessageCarrier) GetMetadata() map[string]string {
	return c.metadata
}

// CrossServiceTracer 跨服务追踪器
type CrossServiceTracer struct {
	tracer      *DistributedTracer
	serviceName string
}

// NewCrossServiceTracer 创建跨服务追踪器
func NewCrossServiceTracer(serviceName string) *CrossServiceTracer {
	return &CrossServiceTracer{
		tracer:      NewDistributedTracer(),
		serviceName: serviceName,
	}
}

// TraceHTTPRequest starts a client span for req and injects the trace context
// into its headers. The caller must end the returned span.
func (t *CrossServiceTracer) TraceHTTPRequest(ctx context.Context, req *http.Request) (context.Context, trace.Span) {
	// 先建 span 再注入，下游的父 span 才是本次请求而不是调用方。
	ctx, span := t.tracer.tracer().Start(ctx, "http.request",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(attribute.String("service.name", t.serviceName)))
	if req.Header == nil { // http.Client 接受 Header 为 nil 的请求
		req.Header = make(http.Header)
	}
	_ = t.tracer.InjectContext(ctx, NewHTTPCarrier(req.Header))
	return ctx, span
}

// TraceHTTPResponse records the status code of resp on the span in ctx. It does
// not end the span.
func (t *CrossServiceTracer) TraceHTTPResponse(ctx context.Context, resp *http.Response) error {
	span := trace.SpanFromContext(ctx)
	span.SetAttributes(attribute.Int("http.status_code", resp.StatusCode))
	return nil
}

// TraceMessage starts a producer span for a message sent to topic and returns a
// carrier whose metadata must travel with it. The caller must end the span.
func (t *CrossServiceTracer) TraceMessage(ctx context.Context, topic string, message []byte) (context.Context, trace.Span, *MessageCarrier) {
	ctx, span := t.tracer.tracer().Start(ctx, "message.send",
		trace.WithSpanKind(trace.SpanKindProducer),
		trace.WithAttributes(
			attribute.String("service.name", t.serviceName),
			attribute.String("messaging.destination.name", topic),
		))
	carrier := NewMessageCarrier(nil)
	_ = t.tracer.InjectContext(ctx, carrier)
	return ctx, span, carrier
}
