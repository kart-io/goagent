package observability

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	collector "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/connectivity"
)

// traceCollector 是本地 OTLP 接收端：收到导出请求时通知 entered，等 release 关闭后才应答。
type traceCollector struct {
	collector.UnimplementedTraceServiceServer
	entered chan struct{}
	release chan struct{}
	mu      sync.Mutex
	names   []string
}

func (s *traceCollector) Export(ctx context.Context, r *collector.ExportTraceServiceRequest) (*collector.ExportTraceServiceResponse, error) {
	select {
	case s.entered <- struct{}{}:
	default:
	}
	select {
	case <-s.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, rs := range r.ResourceSpans {
		for _, ss := range rs.ScopeSpans {
			for _, span := range ss.Spans {
				s.names = append(s.names, span.Name)
			}
		}
	}
	return &collector.ExportTraceServiceResponse{}, nil
}

func (s *traceCollector) spanNames() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.names...)
}

func startTraceCollector(t *testing.T) (*traceCollector, *TelemetryProvider) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	s := &traceCollector{entered: make(chan struct{}, 1), release: make(chan struct{})}
	server := grpc.NewServer()
	collector.RegisterTraceServiceServer(server, s)
	go func() { _ = server.Serve(ln) }()
	t.Cleanup(server.Stop)
	cfg := DefaultTelemetryConfig()
	cfg.TraceEndpoint = ln.Addr().String()
	provider, err := NewTelemetryProvider(cfg)
	require.NoError(t, err)
	return s, provider
}

func TestTelemetryProvider_ConcurrentShutdownKeepsPendingSpans(t *testing.T) {
	server, provider := startTraceCollector(t)
	_, span := provider.GetTracer("订单服务").Start(context.Background(), "最后一个 span")
	span.End()

	first := make(chan error, 1)
	go func() { first <- provider.Shutdown(context.Background()) }()
	select {
	case <-server.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("导出请求没有到达")
	}

	// 首次仍在导出：后到者只等到自己的 ctx，不能提前返回成功，也不能关掉连接。
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorIs(t, provider.Shutdown(canceled), context.Canceled)
	second := make(chan error, 1)
	go func() { second <- provider.Shutdown(context.Background()) }()

	close(server.release)
	require.NoError(t, <-first)
	require.NoError(t, <-second)
	require.Equal(t, []string{"最后一个 span"}, server.spanNames())
}

func TestTelemetryProvider_ShutdownClosesGRPCConn(t *testing.T) {
	provider, err := NewTelemetryProvider(&TelemetryConfig{
		ServiceName:     "test-service",
		TraceEnabled:    true,
		TraceExporter:   "otlp",
		TraceEndpoint:   "127.0.0.1:1",
		TraceSampleRate: 1,
	})
	require.NoError(t, err)
	conn := provider.grpcConn
	require.NotNil(t, conn)

	require.NoError(t, provider.Shutdown(context.Background()))
	require.Equal(t, connectivity.Shutdown, conn.GetState())
	require.NoError(t, provider.Shutdown(context.Background()), "重复关闭不应因连接已关而报错")
}
