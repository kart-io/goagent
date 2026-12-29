package observability

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// newCollectedMetrics 安装可读取的全局 MeterProvider；返回的函数按名字取已记录的指标。
func newCollectedMetrics(t *testing.T) (*AgentMetrics, func(name string) metricdata.Aggregation) {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	t.Cleanup(func() { otel.SetMeterProvider(metricnoop.NewMeterProvider()) })
	provider, err := NewTelemetryProvider(&TelemetryConfig{ServiceName: "订单服务"})
	require.NoError(t, err)
	metrics, err := NewAgentMetrics(provider, "客服")
	require.NoError(t, err)
	return metrics, func(name string) metricdata.Aggregation {
		var rm metricdata.ResourceMetrics
		require.NoError(t, reader.Collect(context.Background(), &rm))
		for _, scope := range rm.ScopeMetrics {
			for _, m := range scope.Metrics {
				if m.Name == name {
					return m.Data
				}
			}
		}
		t.Fatalf("没有指标 %s", name)
		return nil
	}
}

func TestAgentMetrics_DurationBucketsDistinguishSeconds(t *testing.T) {
	metrics, collect := newCollectedMetrics(t)
	for _, seconds := range []float64{0.01, 0.1, 0.5, 1, 2, 4.9} {
		metrics.RecordRequest(context.Background(), seconds, true)
		metrics.RecordToolCall(context.Background(), "查询订单", seconds, true)
	}
	for _, name := range []string{"agent.request.duration", "agent.tool.duration"} {
		points := collect(name).(metricdata.Histogram[float64]).DataPoints
		require.Len(t, points, 1)
		used := 0
		for _, n := range points[0].BucketCounts {
			if n > 0 {
				used++
			}
		}
		require.Equal(t, 6, used, "%s 的 6 个时长应落入不同的桶", name)
	}
}

func TestNewAgentMetrics(t *testing.T) {
	provider, err := NewTelemetryProvider(&TelemetryConfig{
		ServiceName:    "test-service",
		ServiceVersion: "1.0.0",
		Environment:    "test",
		TraceEnabled:   false,
	})
	require.NoError(t, err)
	defer provider.Shutdown(context.Background())

	metrics, err := NewAgentMetrics(provider, "test-metrics")
	require.NoError(t, err)
	assert.NotNil(t, metrics)
	assert.NotNil(t, metrics.meter)
	assert.NotNil(t, metrics.requestsTotal)
	assert.NotNil(t, metrics.errorsTotal)
	assert.NotNil(t, metrics.toolCallsTotal)
	assert.NotNil(t, metrics.requestDuration)
	assert.NotNil(t, metrics.toolDuration)
	assert.NotNil(t, metrics.activeAgents)
}

func TestAgentMetrics_RecordRequest(t *testing.T) {
	provider, err := NewTelemetryProvider(&TelemetryConfig{
		ServiceName:    "test-service",
		ServiceVersion: "1.0.0",
		Environment:    "test",
		TraceEnabled:   false,
	})
	require.NoError(t, err)
	defer provider.Shutdown(context.Background())

	metrics, err := NewAgentMetrics(provider, "test-metrics")
	require.NoError(t, err)

	ctx := context.Background()

	// 记录成功请求
	metrics.RecordRequest(
		ctx, 1.5, true,
		attribute.String("agent.name", "test-agent"),
	)

	// 记录失败请求
	metrics.RecordRequest(
		ctx, 0.5, false,
		attribute.String("agent.name", "test-agent"),
	)
}

func TestAgentMetrics_RecordError(t *testing.T) {
	provider, err := NewTelemetryProvider(&TelemetryConfig{
		ServiceName:    "test-service",
		ServiceVersion: "1.0.0",
		Environment:    "test",
		TraceEnabled:   false,
	})
	require.NoError(t, err)
	defer provider.Shutdown(context.Background())

	metrics, err := NewAgentMetrics(provider, "test-metrics")
	require.NoError(t, err)

	ctx := context.Background()

	// 记录错误
	metrics.RecordError(
		ctx, "RuntimeError",
		attribute.String("agent.name", "test-agent"),
	)
}

func TestAgentMetrics_RecordToolCall(t *testing.T) {
	provider, err := NewTelemetryProvider(&TelemetryConfig{
		ServiceName:    "test-service",
		ServiceVersion: "1.0.0",
		Environment:    "test",
		TraceEnabled:   false,
	})
	require.NoError(t, err)
	defer provider.Shutdown(context.Background())

	metrics, err := NewAgentMetrics(provider, "test-metrics")
	require.NoError(t, err)

	ctx := context.Background()

	// 记录工具调用
	metrics.RecordToolCall(ctx, "calculator", 0.1, true)
	metrics.RecordToolCall(ctx, "search", 2.5, true)
	metrics.RecordToolCall(ctx, "invalid-tool", 0.01, false)
}

func TestAgentMetrics_IncrementActiveAgents(t *testing.T) {
	provider, err := NewTelemetryProvider(&TelemetryConfig{
		ServiceName:    "test-service",
		ServiceVersion: "1.0.0",
		Environment:    "test",
		TraceEnabled:   false,
	})
	require.NoError(t, err)
	defer provider.Shutdown(context.Background())

	metrics, err := NewAgentMetrics(provider, "test-metrics")
	require.NoError(t, err)

	ctx := context.Background()

	// 增加
	metrics.IncrementActiveAgents(ctx, 1)
	metrics.IncrementActiveAgents(ctx, 2)

	// 减少
	metrics.IncrementActiveAgents(ctx, -1)
}

func TestAgentMetrics_RecordAgentExecution(t *testing.T) {
	provider, err := NewTelemetryProvider(&TelemetryConfig{
		ServiceName:    "test-service",
		ServiceVersion: "1.0.0",
		Environment:    "test",
		TraceEnabled:   false,
	})
	require.NoError(t, err)
	defer provider.Shutdown(context.Background())

	metrics, err := NewAgentMetrics(provider, "test-metrics")
	require.NoError(t, err)

	ctx := context.Background()

	// 记录 Agent 执行
	metrics.RecordAgentExecution(ctx, "research-agent", "react", 3.5, true)
	metrics.RecordAgentExecution(ctx, "chat-agent", "conversational", 1.2, true)
	metrics.RecordAgentExecution(ctx, "analysis-agent", "react", 5.0, false)
}

func TestAgentMetrics_RecordLLMCall(t *testing.T) {
	provider, err := NewTelemetryProvider(&TelemetryConfig{
		ServiceName:    "test-service",
		ServiceVersion: "1.0.0",
		Environment:    "test",
		TraceEnabled:   false,
	})
	require.NoError(t, err)
	defer provider.Shutdown(context.Background())

	metrics, err := NewAgentMetrics(provider, "test-metrics")
	require.NoError(t, err)

	ctx := context.Background()

	// 记录 LLM 调用
	metrics.RecordLLMCall(ctx, "gpt-4", "openai", 1000, 2.5, true)
	metrics.RecordLLMCall(ctx, "claude-3", "anthropic", 800, 1.8, true)
	metrics.RecordLLMCall(ctx, "gemini-pro", "google", 1200, 3.2, false)
}

func TestAgentMetrics_RecordMemoryOperation(t *testing.T) {
	provider, err := NewTelemetryProvider(&TelemetryConfig{
		ServiceName:    "test-service",
		ServiceVersion: "1.0.0",
		Environment:    "test",
		TraceEnabled:   false,
	})
	require.NoError(t, err)
	defer provider.Shutdown(context.Background())

	metrics, err := NewAgentMetrics(provider, "test-metrics")
	require.NoError(t, err)

	ctx := context.Background()

	// 记录内存操作
	metrics.RecordMemoryOperation(ctx, "save", "conversation", 5, 0.1, true)
	metrics.RecordMemoryOperation(ctx, "load", "conversation", 10, 0.2, true)
	metrics.RecordMemoryOperation(ctx, "delete", "conversation", 3, 0.05, true)
}

func TestAgentMetrics_RecordChainExecution(t *testing.T) {
	provider, err := NewTelemetryProvider(&TelemetryConfig{
		ServiceName:    "test-service",
		ServiceVersion: "1.0.0",
		Environment:    "test",
		TraceEnabled:   false,
	})
	require.NoError(t, err)
	defer provider.Shutdown(context.Background())

	metrics, err := NewAgentMetrics(provider, "test-metrics")
	require.NoError(t, err)

	ctx := context.Background()

	// 记录链执行
	metrics.RecordChainExecution(ctx, "research-chain", 5, 10.5, true)
	metrics.RecordChainExecution(ctx, "analysis-chain", 3, 6.2, true)
	metrics.RecordChainExecution(ctx, "workflow-chain", 8, 15.0, false)
}

func BenchmarkAgentMetrics_RecordRequest(b *testing.B) {
	provider, _ := NewTelemetryProvider(&TelemetryConfig{
		ServiceName:    "test-service",
		ServiceVersion: "1.0.0",
		Environment:    "test",
		TraceEnabled:   false,
	})
	defer provider.Shutdown(context.Background())

	metrics, _ := NewAgentMetrics(provider, "test-metrics")
	ctx := context.Background()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		metrics.RecordRequest(
			ctx, 1.5, true,
			attribute.String("agent.name", "test-agent"),
		)
	}
}

func BenchmarkAgentMetrics_RecordToolCall(b *testing.B) {
	provider, _ := NewTelemetryProvider(&TelemetryConfig{
		ServiceName:    "test-service",
		ServiceVersion: "1.0.0",
		Environment:    "test",
		TraceEnabled:   false,
	})
	defer provider.Shutdown(context.Background())

	metrics, _ := NewAgentMetrics(provider, "test-metrics")
	ctx := context.Background()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		metrics.RecordToolCall(ctx, "calculator", 0.1, true)
	}
}

func TestAgentMetrics_OperationTypeSeparatesSharedCounter(t *testing.T) {
	metrics, collect := newCollectedMetrics(t)
	ctx := context.Background()
	metrics.RecordAgentExecution(ctx, "客服", "react", 1, true)
	metrics.RecordLLMCall(ctx, "qwen-max", "qwen", 100, 0.5, true)
	metrics.RecordMemoryOperation(ctx, "store", "vector", 10, 0.1, true)
	metrics.RecordChainExecution(ctx, "检索链", 2, 0.6, true)

	got := map[string]int64{}
	for _, point := range collect("agent.requests.total").(metricdata.Sum[int64]).DataPoints {
		operation, _ := point.Attributes.Value("operation.type")
		got[operation.AsString()] += point.Value
	}
	require.Equal(t, map[string]int64{"agent": 1, "llm": 1, "memory": 1, "chain": 1}, got)
}

// 逐次变化的数值不能作标签，否则每次调用都新增一条时间序列；token 数由计数器累计。
func TestAgentMetricsKeepsMeasurementsOutOfLabels(t *testing.T) {
	metrics, collect := newCollectedMetrics(t)
	ctx := context.Background()
	for i := range 5 {
		metrics.RecordLLMCall(ctx, "qwen-max", "qwen", 100+i, 0.5, true)
		metrics.RecordMemoryOperation(ctx, "store", "vector", 10+i, 0.1, true)
		metrics.RecordChainExecution(ctx, "检索链", 2+i, 0.6, true)
	}
	metrics.RecordLLMCall(ctx, "qwen-max", "qwen", 0, 0.5, true)
	metrics.RecordLLMCall(ctx, "qwen-max", "qwen", -3, 0.5, true)

	require.Len(t, collect("agent.requests.total").(metricdata.Sum[int64]).DataPoints, 3)
	require.Len(t, collect("agent.request.duration").(metricdata.Histogram[float64]).DataPoints, 3)
	tokens := collect("agent.llm.tokens.total").(metricdata.Sum[int64]).DataPoints
	require.Len(t, tokens, 1)
	require.EqualValues(t, 510, tokens[0].Value)
	model, _ := tokens[0].Attributes.Value(AttrLLMModel)
	require.Equal(t, "qwen-max", model.AsString())
}
