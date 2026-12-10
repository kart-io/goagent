package observability

import (
	"context"
	"crypto/tls"
	stderrors "errors"
	"log"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.24.0"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"

	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/internal/execscope"
)

// TelemetryProvider OpenTelemetry 提供者
type TelemetryProvider struct {
	tracerProvider *sdktrace.TracerProvider
	meterProvider  *sdkmetric.MeterProvider
	logger         *log.Logger
	config         *TelemetryConfig
	resource       *resource.Resource
	// grpcConn 是 OTLP 导出器使用的连接。WithGRPCConn 传入的连接不归导出器所有，由 Shutdown 关闭。
	grpcConn *grpc.ClientConn
	connMu   sync.Mutex
}

// TelemetryConfig 配置
type TelemetryConfig struct {
	ServiceName    string `json:"service_name"`
	ServiceVersion string `json:"service_version"`
	Environment    string `json:"environment"`

	// Trace
	TraceEnabled    bool    `json:"trace_enabled"`
	TraceExporter   string  `json:"trace_exporter"`    // "otlp", "stdout", "noop"
	TraceEndpoint   string  `json:"trace_endpoint"`    // OTLP endpoint
	TraceSampleRate float64 `json:"trace_sample_rate"` // 0.0 to 1.0
	// TraceInsecure sends OTLP traces over plaintext gRPC. When false the
	// exporter uses TLS verified against the system certificate pool.
	TraceInsecure bool `json:"trace_insecure"`

	// Metrics
	MetricsEnabled  bool          `json:"metrics_enabled"`
	MetricsExporter string        `json:"metrics_exporter"` // "prometheus", "otlp", "noop"
	MetricsEndpoint string        `json:"metrics_endpoint"`
	MetricsInterval time.Duration `json:"metrics_interval"`

	// Logs (optional)
	LogsEnabled  bool   `json:"logs_enabled"`
	LogsExporter string `json:"logs_exporter"`
	LogsEndpoint string `json:"logs_endpoint"`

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
		MetricsEnabled:  true,
		MetricsExporter: "prometheus",
		MetricsInterval: 60 * time.Second,
		LogsEnabled:     false,
		ResourceAttributes: map[string]string{
			"deployment.environment": "development",
		},
	}
}

// NewTelemetryProvider 创建提供者
func NewTelemetryProvider(config *TelemetryConfig) (*TelemetryProvider, error) {
	if config == nil {
		config = DefaultTelemetryConfig()
	}

	provider := &TelemetryProvider{
		config: config,
		logger: log.Default(),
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
			return nil, agentErrors.Wrap(err, agentErrors.KindInternal, "failed to initialize tracer")
		}
		provider.tracerProvider = tracerProvider
	}

	// 初始化 Meter
	if config.MetricsEnabled {
		meterProvider := provider.initMeter(res)
		provider.meterProvider = meterProvider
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
	case "stdout":
		// stdout exporter 不再支持，使用 noop 替代
		exporter = &noopExporter{}
	case "noop":
		exporter = &noopExporter{}
	default:
		return nil, agentErrors.New(agentErrors.KindInvalidConfig, "unsupported trace exporter")
	}

	// 创建采样器
	sampler := sdktrace.AlwaysSample()
	if p.config.TraceSampleRate < 1.0 {
		sampler = sdktrace.TraceIDRatioBased(p.config.TraceSampleRate)
	}

	tracerProvider := sdktrace.NewTracerProvider(
		sdktrace.WithResource(res),
		sdktrace.WithBatcher(exporter),
		sdktrace.WithSampler(sampler),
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

// initMeter 初始化 Meter
func (p *TelemetryProvider) initMeter(res *resource.Resource) *sdkmetric.MeterProvider {
	// 创建 Manual Reader
	reader := sdkmetric.NewManualReader()

	// 创建 Meter Provider
	meterProvider := sdkmetric.NewMeterProvider(
		sdkmetric.WithResource(res),
		sdkmetric.WithReader(reader),
	)

	return meterProvider
}

// GetTracer 获取 Tracer
func (p *TelemetryProvider) GetTracer(name string) trace.Tracer {
	if p.tracerProvider == nil {
		return trace.NewNoopTracerProvider().Tracer(name)
	}
	return p.tracerProvider.Tracer(name)
}

// GetMeter 获取 Meter
func (p *TelemetryProvider) GetMeter(name string) metric.Meter {
	if p.meterProvider == nil {
		// Return a noop meter provider's meter
		return sdkmetric.NewMeterProvider().Meter(name)
	}
	return p.meterProvider.Meter(name)
}

// Shutdown 关闭
func (p *TelemetryProvider) Shutdown(ctx context.Context) error {
	var err error

	if p.tracerProvider != nil {
		if shutdownErr := p.tracerProvider.Shutdown(ctx); shutdownErr != nil {
			err = agentErrors.Wrap(shutdownErr, agentErrors.KindInternal, "failed to shutdown tracer provider")
		}
	}

	if p.meterProvider != nil {
		if shutdownErr := p.meterProvider.Shutdown(ctx); shutdownErr != nil {
			if err != nil {
				// Combine errors - append the meter provider shutdown error
				meterErr := agentErrors.Wrap(shutdownErr, agentErrors.KindInternal, "failed to shutdown meter provider")
				err = agentErrors.Wrap(err, agentErrors.KindInternal, meterErr.Error())
			} else {
				err = agentErrors.Wrap(shutdownErr, agentErrors.KindInternal, "failed to shutdown meter provider")
			}
		}
	}

	// 连接最后关闭：tracer provider 关闭时还要经它导出剩余的 span。
	p.connMu.Lock()
	conn := p.grpcConn
	p.grpcConn = nil
	p.connMu.Unlock()
	if conn != nil {
		if closeErr := conn.Close(); closeErr != nil {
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

	if p.meterProvider != nil {
		if flushErr := p.meterProvider.ForceFlush(ctx); flushErr != nil {
			if err != nil {
				// Combine errors - append the meter provider flush error
				meterErr := agentErrors.Wrap(flushErr, agentErrors.KindInternal, "failed to flush meter provider")
				err = agentErrors.Wrap(err, agentErrors.KindInternal, meterErr.Error())
			} else {
				err = agentErrors.Wrap(flushErr, agentErrors.KindInternal, "failed to flush meter provider")
			}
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
