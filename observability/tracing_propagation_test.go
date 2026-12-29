package observability

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

// installGlobals 安装可观察的全局 TracerProvider 与 propagator，测试结束后换回 noop。
// 不还原成原先取到的全局对象：默认的委托型 provider 被设置一次后会一直指向本测试的 recorder。
func installGlobals(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	t.Cleanup(func() {
		otel.SetTracerProvider(tracenoop.NewTracerProvider())
		otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator())
	})
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	otel.SetTextMapPropagator(propagation.TraceContext{})
	return rec
}

func TestCrossServiceTracerInjectsOwnSpan(t *testing.T) {
	cases := []struct {
		name string
		run  func(t *testing.T, tr *CrossServiceTracer, ctx context.Context) (context.Context, trace.Span, propagation.TextMapCarrier)
	}{
		{
			name: "HTTP 请求",
			run: func(t *testing.T, tr *CrossServiceTracer, ctx context.Context) (context.Context, trace.Span, propagation.TextMapCarrier) {
				req, err := http.NewRequest(http.MethodGet, "http://example.com", nil)
				require.NoError(t, err)
				ctx, span := tr.TraceHTTPRequest(ctx, req)
				return ctx, span, NewHTTPCarrier(req.Header)
			},
		},
		{
			name: "消息",
			run: func(t *testing.T, tr *CrossServiceTracer, ctx context.Context) (context.Context, trace.Span, propagation.TextMapCarrier) {
				ctx, span, carrier := tr.TraceMessage(ctx, "orders", []byte("x"))
				return ctx, span, carrier
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			installGlobals(t)
			tr := NewCrossServiceTracer("svc")
			parentCtx, parent := otel.Tracer("test").Start(context.Background(), "caller")
			defer parent.End()

			_, span, carrier := tc.run(t, tr, parentCtx)
			defer span.End()

			remote := trace.SpanContextFromContext(propagation.TraceContext{}.Extract(context.Background(), carrier))
			require.True(t, remote.IsValid(), "载体中应有 traceparent")
			assert.Equal(t, span.SpanContext().SpanID(), remote.SpanID(), "下游的父 span 应是本次新建的 span")
			assert.Equal(t, parent.SpanContext().TraceID(), remote.TraceID())
		})
	}
}

func TestCrossServiceTracerRecordsServiceAndTopic(t *testing.T) {
	rec := installGlobals(t)
	tr := NewCrossServiceTracer("svc")

	req, err := http.NewRequest(http.MethodGet, "http://example.com", nil)
	require.NoError(t, err)
	_, httpSpan := tr.TraceHTTPRequest(context.Background(), req)
	httpSpan.End()
	_, msgSpan, _ := tr.TraceMessage(context.Background(), "orders", nil)
	msgSpan.End()

	ended := rec.Ended()
	require.Len(t, ended, 2)
	want := []struct {
		kind  trace.SpanKind
		attrs map[string]string
	}{
		{trace.SpanKindClient, map[string]string{"service.name": "svc"}},
		{trace.SpanKindProducer, map[string]string{"service.name": "svc", "messaging.destination.name": "orders"}},
	}
	for i, w := range want {
		assert.Equal(t, w.kind, ended[i].SpanKind())
		got := map[string]string{}
		for _, kv := range ended[i].Attributes() {
			got[string(kv.Key)] = kv.Value.Emit()
		}
		for k, v := range w.attrs {
			assert.Equal(t, v, got[k], k)
		}
	}
}

func TestDistributedTracerUsesPropagatorInstalledLater(t *testing.T) {
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator())

	tr := NewDistributedTracer()
	installGlobals(t)
	ctx, span := otel.Tracer("test").Start(context.Background(), "caller")
	defer span.End()

	carrier := NewMessageCarrier(nil)
	require.NoError(t, tr.InjectContext(ctx, carrier))
	assert.NotEmpty(t, carrier.Get("traceparent"), "构造之后安装的 propagator 也应生效")
}

// O-03：TelemetryProvider 暴露 TracerProvider()，且 DistributedTracer 支持无全局状态的显式注入与默认 TraceContext 回落。
func TestDistributedTracerWithInjectedProviderAndDefaultTraceContext(t *testing.T) {
	// 即使全局未安装 TextMapPropagator，默认 DistributedTracer 也应回退到 W3C TraceContext。
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator())
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

	provider := &TelemetryProvider{tracerProvider: tp}
	require.Equal(t, tp, provider.TracerProvider())

	dt := NewDistributedTracerWith(provider.TracerProvider(), nil)
	ctx, span := provider.GetTracer("caller").Start(context.Background(), "parent")
	carrier := NewMessageCarrier(nil)
	require.NoError(t, dt.InjectContext(ctx, carrier))
	require.NotEmpty(t, carrier.Get("traceparent"), "未安装全局 propagator 时也应注入 traceparent")

	_, child := dt.StartRemoteSpan(context.Background(), "child", carrier)
	child.End()
	span.End()

	ended := rec.Ended()
	require.Len(t, ended, 2)
	assert.Equal(t, span.SpanContext().TraceID(), ended[0].SpanContext().TraceID())
	assert.Equal(t, span.SpanContext().SpanID(), ended[0].Parent().SpanID())
}

func TestTelemetryProvider_FollowsUpstreamSamplingDecision(t *testing.T) {
	for _, tc := range []struct {
		name        string
		rate        float64
		traceparent string
		want        bool
	}{
		{"上游未采样时本地也不采样", 1, "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-00", false},
		{"上游已采样时本地不按比例丢弃", 0, "00-ffffffffffffffffffffffffffffffff-00f067aa0ba902b7-01", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := DefaultTelemetryConfig()
			cfg.TraceExporter = "noop"
			cfg.TraceSampleRate = tc.rate
			provider, err := NewTelemetryProvider(cfg)
			require.NoError(t, err)
			t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
			headers := http.Header{"Traceparent": {tc.traceparent}}
			_, span := NewDistributedTracerWith(provider.TracerProvider(), propagation.TraceContext{}).
				StartRemoteSpan(context.Background(), "订单服务.接收", NewHTTPCarrier(headers))
			defer span.End()
			require.Equal(t, tc.want, span.SpanContext().IsSampled())
		})
	}
}

func TestCrossServiceTracer_TraceHTTPRequestWithNilHeader(t *testing.T) {
	recorder := installGlobals(t)
	req := &http.Request{Method: http.MethodGet}
	_, span := NewCrossServiceTracer("网关").TraceHTTPRequest(context.Background(), req)
	span.End()
	require.Len(t, recorder.Ended(), 1)
	require.Contains(t, req.Header.Get("traceparent"), span.SpanContext().TraceID().String())
}

func TestHTTPCarrier_ReadsRepeatedBaggageHeaders(t *testing.T) {
	headers := http.Header{"Baggage": {"tenant=jia", "region=huadong"}}
	ctx := NewDistributedTracerWith(nil, propagation.Baggage{}).ExtractContext(context.Background(), NewHTTPCarrier(headers))
	got := baggage.FromContext(ctx)
	require.Equal(t, "jia", got.Member("tenant").Value())
	require.Equal(t, "huadong", got.Member("region").Value())
}
