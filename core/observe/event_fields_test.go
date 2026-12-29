package observe

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// 未启用追踪时 Start 不新建 span，事件沿用宿主 span，不把它记成自己的父级。
func TestStartWithoutNewSpanHasNoParent(t *testing.T) {
	ctx, host := sdktrace.NewTracerProvider().Tracer("宿主").Start(context.Background(), "请求")
	defer host.End()
	var got []Event
	ctx = WithObserver(ctx, ObserverFunc(func(_ context.Context, e Event) { got = append(got, e) }))
	_, end := Start(ctx, Event{Type: "tool", Path: "扣款"})
	end(nil, false)
	require.Len(t, got, 2)
	for _, e := range got {
		require.Equal(t, host.SpanContext().SpanID().String(), e.SpanID)
		require.Empty(t, e.ParentSpanID)
	}
}
