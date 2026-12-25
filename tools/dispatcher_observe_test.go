package tools

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/kart-io/goagent/core/observe"
	"github.com/kart-io/goagent/interfaces"
)

type eventSink struct {
	mu     sync.Mutex
	events []observe.Event
}

func (s *eventSink) Observe(_ context.Context, e observe.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, e)
}

// 同一 durable 调用的每次执行（重试或回放）带相同的 IntentID、不同的 SpanID；只有从日志交付的那次 Replayed 为真。
// 审计据此把多次执行归为一次调用，并区分哪次真正执行了工具。
func TestDispatcherRetryCausality(t *testing.T) {
	for _, tc := range []struct {
		name     string
		failures int
		executed int
		replayed []bool
	}{
		{"完成后回放", 0, 1, []bool{false, true}},
		{"失败后重试", 1, 2, []bool{false, false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			executed := 0
			tool := NewBaseTool("lookup", "t", idSchema, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
				executed++
				if executed <= tc.failures {
					return nil, errors.New("upstream unavailable")
				}
				return &interfaces.ToolOutput{Success: true, Result: "ok"}, nil
			})
			d := argDispatcher(t, DispatchConfig{
				MaxAttempts:       2,
				MetadataOverrides: map[string]MetadataOverride{"lookup": {ReadOnly: true, Danger: interfaces.DangerLow}},
			}, tool)
			sink := &eventSink{}
			ctx := observe.WithTracer(observe.WithObserver(journalCtx(t), sink), sdktrace.NewTracerProvider().Tracer("test"))
			for range tc.replayed {
				_, _ = d.Invoke(ctx, ToolRequest{Name: "lookup", Input: callInput("a", "c1")})
			}
			require.Equal(t, tc.executed, executed)

			var ends []observe.Event
			for _, e := range sink.events {
				if e.Type != "tool_start" {
					ends = append(ends, e)
				}
			}
			require.Len(t, ends, len(tc.replayed))
			for i, e := range ends {
				require.Equal(t, tc.replayed[i], e.Replayed, "第 %d 次", i+1)
				require.NotEmpty(t, e.IntentID)
				require.Equal(t, ends[0].IntentID, e.IntentID, "同一调用的意图不变")
				require.Equal(t, ends[0].OperationKey, e.OperationKey)
				require.NotEmpty(t, e.SpanID)
				if i > 0 {
					require.NotEqual(t, ends[i-1].SpanID, e.SpanID, "每次执行是独立的 span")
				}
			}

			// 参数不同的调用是另一个意图。
			sink.events = nil
			_, err := d.Invoke(ctx, ToolRequest{Name: "lookup", Input: callInput("b", "c2")})
			require.NoError(t, err)
			require.NotEqual(t, ends[0].IntentID, sink.events[len(sink.events)-1].IntentID)
		})
	}
}

// 审计要能区分放宽治理的依据：宿主登记的覆盖项，还是只有工具自报。
func TestToolEventsRecordHostConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name      string
		overrides map[string]MetadataOverride
		// late 在构造之后才写进宿主的 map，不影响已生效的元数据。
		late bool
		want bool
	}{
		{"宿主登记覆盖项", map[string]MetadataOverride{"lookup": {Danger: interfaces.DangerLow, ReadOnly: true}}, false, true},
		{"只收紧的覆盖项", map[string]MetadataOverride{"lookup": {Danger: interfaces.DangerHigh}}, false, true},
		{"只有工具自报", nil, false, false},
		{"构造后才登记", map[string]MetadataOverride{}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tool := NewBaseTool("lookup", "t", idSchema, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
				return &interfaces.ToolOutput{Success: true, Result: "ok"}, nil
			})
			d := argDispatcher(t, DispatchConfig{MetadataOverrides: tc.overrides}, tool)
			if tc.late {
				tc.overrides["lookup"] = MetadataOverride{Danger: interfaces.DangerLow, ReadOnly: true}
			}
			sink := &eventSink{}
			ctx := observe.WithObserver(journalCtx(t), sink)
			// 第二次由日志回放交付，回放事件带同样的结论。
			for range 2 {
				_, err := d.Invoke(ctx, ToolRequest{Name: "lookup", Input: callInput("a", "c1")})
				require.NoError(t, err)
			}
			require.Len(t, sink.events, 4)
			require.Equal(t, "tool_replayed", sink.events[3].Type)
			for _, e := range sink.events {
				require.Equal(t, tc.want, e.HostConfirmed, e.Type)
			}
		})
	}
}
