package observability

import (
	"bytes"
	"context"
	"io"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

// firstBytes 返回 OTLP 导出器连上来后发出的前几个字节，用来区分 TLS 握手与明文 HTTP/2。
func firstBytes(t *testing.T, cfg *TelemetryConfig) []byte {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer ln.Close()
	got := make(chan []byte, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			got <- nil
			return
		}
		defer c.Close()
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		buf := make([]byte, 3)
		_, _ = io.ReadFull(c, buf)
		got <- buf
	}()

	cfg.TraceEndpoint = ln.Addr().String()
	p, err := NewTelemetryProvider(cfg)
	require.NoError(t, err)
	_, span := p.GetTracer("t").Start(context.Background(), "s")
	span.End()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_ = p.ForceFlush(ctx)
	// TLS 用例中监听端不回应握手，ForceFlush 会耗尽 ctx；Shutdown 另用新的 ctx，避免导出协程残留。
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer shutdownCancel()
	_ = p.Shutdown(shutdownCtx)

	select {
	case b := <-got:
		return b
	case <-time.After(5 * time.Second):
		t.Fatal("导出器没有连上监听端口")
		return nil
	}
}

func TestOTLPTransportSecurity(t *testing.T) {
	cases := []struct {
		name     string
		insecure bool
		prefix   []byte
	}{
		{"默认走 TLS", false, []byte{0x16, 0x03}},
		{"显式明文", true, []byte("PRI")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := firstBytes(t, &TelemetryConfig{
				ServiceName:     "svc",
				TraceEnabled:    true,
				TraceExporter:   "otlp",
				TraceInsecure:   tc.insecure,
				TraceSampleRate: 1,
			})
			assert.True(t, bytes.HasPrefix(b, tc.prefix), "首字节 %q 不符合预期 %q", b, tc.prefix)
		})
	}
}

func TestDefaultTelemetryConfigTargetsLocalPlaintextCollector(t *testing.T) {
	cfg := DefaultTelemetryConfig()
	assert.True(t, cfg.TraceInsecure, "默认端点是本机 collector，保持明文")
}

func TestNewTelemetryProviderLeavesGlobalsToHost(t *testing.T) {
	t.Cleanup(func() {
		otel.SetTracerProvider(tracenoop.NewTracerProvider())
		otel.SetMeterProvider(noop.NewMeterProvider())
	})
	hostTP, hostMP := tracenoop.NewTracerProvider(), noop.NewMeterProvider()
	otel.SetTracerProvider(hostTP)
	otel.SetMeterProvider(hostMP)

	p, err := NewTelemetryProvider(&TelemetryConfig{
		ServiceName:   "svc",
		TraceEnabled:  true,
		TraceExporter: "noop",
	})
	require.NoError(t, err)
	defer func() { _ = p.Shutdown(context.Background()) }()

	assert.Equal(t, hostTP, otel.GetTracerProvider(), "全局 TracerProvider 由宿主决定")
	assert.Equal(t, hostMP, otel.GetMeterProvider(), "全局 MeterProvider 由宿主决定")
}

func TestAgentMetricsUsesHostMeterProvider(t *testing.T) {
	t.Cleanup(func() { otel.SetMeterProvider(noop.NewMeterProvider()) })
	reader := sdkmetric.NewManualReader()
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))

	p, err := NewTelemetryProvider(&TelemetryConfig{ServiceName: "svc"})
	require.NoError(t, err)
	defer func() { _ = p.Shutdown(context.Background()) }()
	m, err := NewAgentMetrics(p, "agent")
	require.NoError(t, err)
	m.RecordRequest(context.Background(), 0.1, true)

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	var names []string
	for _, sm := range rm.ScopeMetrics {
		for _, md := range sm.Metrics {
			names = append(names, md.Name)
		}
	}
	assert.Contains(t, names, "agent.requests.total", "宿主安装的 MeterProvider 应收到 AgentMetrics 的数据")
}
