package observability

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
)

// 宿主常以同一份公共属性切片展开调用；附加的固定属性不能写进它的空余容量。
func TestRecordingFunctionsDoNotWriteCallerAttributes(t *testing.T) {
	provider, err := NewTelemetryProvider(&TelemetryConfig{ServiceName: "订单服务"})
	require.NoError(t, err)
	agentTracer := NewAgentTracer(provider, "客服")
	metrics, err := NewAgentMetrics(provider, "客服")
	require.NoError(t, err)
	ctx := context.Background()

	for name, call := range map[string]func(attrs ...attribute.KeyValue){
		"AgentTracer.StartAgentSpan":  func(a ...attribute.KeyValue) { agentTracer.StartAgentSpan(ctx, "客服", a...) },
		"AgentTracer.StartToolSpan":   func(a ...attribute.KeyValue) { agentTracer.StartToolSpan(ctx, "查询", a...) },
		"AgentTracer.StartLLMSpan":    func(a ...attribute.KeyValue) { agentTracer.StartLLMSpan(ctx, "qwen-max", a...) },
		"AgentTracer.StartMemorySpan": func(a ...attribute.KeyValue) { agentTracer.StartMemorySpan(ctx, "store", a...) },
		"AgentTracer.StartChainSpan":  func(a ...attribute.KeyValue) { agentTracer.StartChainSpan(ctx, "检索链", a...) },
		"StartAgentSpan":              func(a ...attribute.KeyValue) { StartAgentSpan(ctx, "客服", a...) },
		"StartToolSpan":               func(a ...attribute.KeyValue) { StartToolSpan(ctx, "查询", a...) },
		"StartRemoteAgentSpan":        func(a ...attribute.KeyValue) { StartRemoteAgentSpan(ctx, "库存服务", "仓管", a...) },
		"AgentMetrics.RecordRequest":  func(a ...attribute.KeyValue) { metrics.RecordRequest(ctx, 0.1, true, a...) },
		"AgentMetrics.RecordError":    func(a ...attribute.KeyValue) { metrics.RecordError(ctx, "timeout", a...) },
	} {
		t.Run(name, func(t *testing.T) {
			region, zone := attribute.String("region", "华东"), attribute.String("zone", "甲区")
			backing := []attribute.KeyValue{attribute.String("tenant", "甲"), region, zone}
			call(backing[:1]...)
			require.Equal(t, []attribute.KeyValue{region, zone}, backing[1:])
		})
	}
}
