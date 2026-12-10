package observability

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/connectivity"
)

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
