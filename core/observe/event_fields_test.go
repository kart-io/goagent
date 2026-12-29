package observe

import (
	"bytes"
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/kart-io/goagent/codec/json"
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

// 异步投递时，日志时间是事件发生的时间，不是处理的时间。
func TestLogObserverRecordsEventTime(t *testing.T) {
	var buf bytes.Buffer
	at := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	log := NewLogObserver(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	log.Observe(context.Background(), Event{Type: "tool_start", At: at})
	var rec struct{ Time time.Time }
	require.NoError(t, json.Unmarshal(buf.Bytes(), &rec))
	require.True(t, at.Equal(rec.Time), rec.Time)

	buf.Reset()
	log.Observe(context.Background(), Event{Type: "tool_start"})
	require.NoError(t, json.Unmarshal(buf.Bytes(), &rec))
	require.WithinDuration(t, time.Now(), rec.Time, time.Minute)
}

func TestEmptyPathInheritsPrefix(t *testing.T) {
	var got []Event
	ctx := WithObserver(context.Background(), ObserverFunc(func(_ context.Context, e Event) { got = append(got, e) }))
	ctx, end := Start(ctx, Event{Type: "agent", Path: "客服"})
	Emit(ctx, Event{Type: "note"})
	_, endStep := Start(ctx, Event{Type: "step"})
	endStep(nil, false)
	end(nil, false)
	for _, e := range got {
		require.Equal(t, "客服", e.Path, e.Type)
	}
}
