package observability

import (
	"context"
	"crypto/tls"
	stderrors "errors"
	"sync"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.24.0"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"

	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/internal/execscope"
)

// TelemetryProvider OpenTelemetry 提供者
type TelemetryProvider struct {
	tracerProvider *sdktrace.TracerProvider
	config         *TelemetryConfig
	resource       *resource.Resource
	// grpcConn 是 OTLP 导出器使用的连接。WithGRPCConn 传入的连接不归导出器所有，由 Shutdown 关闭。
	grpcConn *grpc.ClientConn

	shutdownMu   sync.Mutex
	shutdownDone chan struct{} // 首次 Shutdown 时创建，完成后关闭
	shutdownErr  error         // shutdownDone 关闭后只读
}

// TelemetryConfig 配置
type TelemetryConfig struct {
	ServiceName    string `json:"service_name"`
	ServiceVersion string `json:"service_version"`
	Environment    string `json:"environment"`

	// Trace
	TraceEnabled    bool    `json:"trace_enabled"`
	TraceExporter   string  `json:"trace_exporter"`    // "otlp", "noop"
	TraceEndpoint   string  `json:"trace_endpoint"`    // OTLP endpoint
	// TraceSampleRate is the fraction (0.0 to 1.0) of root spans to sample.
	// Spans with a parent, local or remote, follow the parent's decision.
	TraceSampleRate float64 `json:"trace_sample_rate"`
	// TraceInsecure sends OTLP traces over plaintext gRPC. When false the
	// exporter uses TLS verified against the system certificate pool.
	TraceInsecure bool `json:"trace_insecure"`

	// Resource attributes
	ResourceAttributes map[string]string `json:"resource_attributes"`
}

// DefaultTelemetryConfig 返回默认配置
func DefaultTelemetryConfig() *TelemetryConfig {
	return &TelemetryConfig{
		ServiceName:     "agent-service",
		ServiceVersion:  execscope.BuildVersion(),
		Environment:     "development",
		TraceEnabled:    true,
		TraceExporter:   "otlp",
		TraceEndpoint:   "localhost:4317",
		TraceSampleRate: 1.0,
		TraceInsecure:   true,
		// 不预置 deployment.environment：自定义属性后写，会盖掉宿主改过的 Environment。
		ResourceAttributes: map[string]string{},
	}
}

// NewTelemetryProvider 创建提供者
func NewTelemetryProvider(config *TelemetryConfig) (*TelemetryProvider, error) {
	if config == nil {
		config = DefaultTelemetryConfig()
	}

	provider := &TelemetryProvider{
		config: config,
	}

	// 创建资源
	res, err := provider.createResource()
	if err != nil {
		return nil, agentErrors.Wrap(err, agentErrors.KindInternal, "failed to create resource")
	}
	provider.resource = res

	// 初始化 Tracer
	if config.TraceEnabled {
		tracerProvider, err := provider.initTracer(res)
		if err != nil {
			return nil, agentErrors.Wrap(err, agentErrors.KindOf(err), "failed to initialize tracer")
		}
		provider.tracerProvider = tracerProvider
	}

	return provider, nil
}

// createResource 创建资源
func (p *TelemetryProvider) createResource() (*resource.Resource, error) {
	attrs := []resource.Option{
		resource.WithAttributes(
			semconv.ServiceName(p.config.ServiceName),
			semconv.ServiceVersion(p.config.ServiceVersion),
			semconv.DeploymentEnvironment(p.config.Environment),
		),
	}

	// 添加自定义属性
	if len(p.config.ResourceAttributes) > 0 {
		customAttrs := make([]attribute.KeyValue, 0, len(p.config.ResourceAttributes)*2)
		for k, v := range p.config.ResourceAttributes {
			customAttrs = append(customAttrs, attribute.String(k, v))
		}
		attrs = append(attrs, resource.WithAttributes(customAttrs...))
	}

	// NOTE: Using background context here is acceptable for resource initialization
	// as this is a one-time setup operation that doesn't depend on request context
	res, err := resource.New(
		context.Background(),
		attrs...,
	)
	if err != nil {
		return nil, agentErrors.Wrap(err, agentErrors.KindInternal, "failed to create resource")
	}

	return res, nil
}

// initTracer 初始化 Tracer
func (p *TelemetryProvider) initTracer(res *resource.Resource) (*sdktrace.TracerProvider, error) {
	var exporter sdktrace.SpanExporter
	var err error

	switch p.config.TraceExporter {
	case "otlp":
		exporter, err = p.createOTLPExporter()
		if err != nil {
			return nil, agentErrors.Wrap(err, agentErrors.KindInternal, "failed to create OTLP exporter")
		}
	case "noop":
		exporter = &noopExporter{}
	default:
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "unsupported trace exporter %q", p.config.TraceExporter)
	}

	// 创建采样器
	sampler := sdktrace.AlwaysSample()
	if p.config.TraceSampleRate < 1.0 {
		sampler = sdktrace.TraceIDRatioBased(p.config.TraceSampleRate)
	}

	tracerProvider := sdktrace.NewTracerProvider(
		sdktrace.WithResource(res),
		sdktrace.WithBatcher(utf8Exporter{exporter}),
		// 有上游时沿用其采样决定，否则跨服务链路会残缺；采样率只决定根 span。
		sdktrace.WithSampler(sdktrace.ParentBased(sampler)),
	)

	return tracerProvider, nil
}

// createOTLPExporter 创建 OTLP 导出器
func (p *TelemetryProvider) createOTLPExporter() (sdktrace.SpanExporter, error) {
	// NOTE: Using background context here is acceptable for creating the exporter connection
	// as this is a setup operation that doesn't depend on specific request context
	ctx := context.Background()

	creds := credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12})
	if p.config.TraceInsecure {
		creds = insecure.NewCredentials()
	}
	conn, err := grpc.NewClient(p.config.TraceEndpoint, grpc.WithTransportCredentials(creds))
	if err != nil {
		return nil, agentErrors.Wrap(err, agentErrors.KindUnavailable, "failed to create gRPC connection")
	}

	// 创建 OTLP trace 导出器
	exporter, err := otlptrace.New(
		ctx,
		otlptracegrpc.NewClient(
			otlptracegrpc.WithGRPCConn(conn),
		),
	)
	if err != nil {
		_ = conn.Close()
		return nil, agentErrors.Wrap(err, agentErrors.KindInternal, "failed to create OTLP trace exporter")
	}
	p.grpcConn = conn

	return exporter, nil
}

// TracerProvider returns the underlying OpenTelemetry TracerProvider so hosts
// can install it globally or inject it into DistributedTracer without relying
// on package globals (O-03). Returns a no-op provider when tracing is disabled.
func (p *TelemetryProvider) TracerProvider() trace.TracerProvider {
	if p == nil || p.tracerProvider == nil {
		return noop.NewTracerProvider()
	}
	return p.tracerProvider
}

// GetTracer 获取 Tracer
func (p *TelemetryProvider) GetTracer(name string) trace.Tracer {
	if p.tracerProvider == nil {
		return noop.NewTracerProvider().Tracer(name)
	}
	return p.tracerProvider.Tracer(name)
}

// GetMeter returns a meter from the global MeterProvider. TelemetryProvider
// does not export metrics itself; hosts that want them install a MeterProvider
// with otel.SetMeterProvider. Without one the meter is a no-op.
func (p *TelemetryProvider) GetMeter(name string) metric.Meter {
	return otel.GetMeterProvider().Meter(name)
}

// Shutdown exports the remaining spans and closes the exporter connection.
// Only the first call does the work, bounded by its ctx. Later calls, including
// concurrent ones, wait for it or for their own ctx and return its result.
func (p *TelemetryProvider) Shutdown(ctx context.Context) error {
	p.shutdownMu.Lock()
	if done := p.shutdownDone; done != nil {
		p.shutdownMu.Unlock()
		select {
		case <-done:
			return p.shutdownErr
		case <-ctx.Done():
			return agentErrors.Wrap(ctx.Err(), agentErrors.KindInternal, "failed to wait for telemetry shutdown")
		}
	}
	done := make(chan struct{})
	p.shutdownDone = done
	p.shutdownMu.Unlock()

	defer close(done)
	p.shutdownErr = p.shutdown(ctx)
	return p.shutdownErr
}

func (p *TelemetryProvider) shutdown(ctx context.Context) error {
	var err error

	if p.tracerProvider != nil {
		if shutdownErr := p.tracerProvider.Shutdown(ctx); shutdownErr != nil {
			err = agentErrors.Wrap(shutdownErr, agentErrors.KindInternal, "failed to shutdown tracer provider")
		}
	}

	// 连接最后关闭：tracer provider 关闭时还要经它导出剩余的 span。
	if p.grpcConn != nil {
		if closeErr := p.grpcConn.Close(); closeErr != nil {
			err = stderrors.Join(err, agentErrors.Wrap(closeErr, agentErrors.KindInternal, "failed to close OTLP gRPC connection"))
		}
	}

	return err
}

// ForceFlush 强制刷新
func (p *TelemetryProvider) ForceFlush(ctx context.Context) error {
	var err error

	if p.tracerProvider != nil {
		if flushErr := p.tracerProvider.ForceFlush(ctx); flushErr != nil {
			err = agentErrors.Wrap(flushErr, agentErrors.KindInternal, "failed to flush tracer provider")
		}
	}

	return err
}

// noopExporter 空操作导出器
type noopExporter struct{}

func (e *noopExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	return nil
}

func (e *noopExporter) Shutdown(ctx context.Context) error {
	return nil
}
