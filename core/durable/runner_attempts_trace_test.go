package durable

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/kart-io/goagent/codec/json"
	agentErrors "github.com/kart-io/goagent/errors"
)

// D-06：Runner.MaxStepAttempts 限制单步崩溃/失败重跑次数，超限停在 ErrOperationAttention。
func TestRunnerMaxStepAttemptsBoundsCrashLoops(t *testing.T) {
	store, err := NewFileStore(t.TempDir())
	require.NoError(t, err)

	bad := &Runner{Store: store, Version: "v1", MaxStepAttempts: -1, Steps: []Step{{Name: "s1", Run: func(context.Context, StepInput) (json.RawMessage, error) {
		return json.RawMessage(`"ok"`), nil
	}}}}
	_, err = bad.Run(context.Background(), "bad", nil, "")
	require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidConfig))

	runs := 0
	runner := &Runner{
		Store:           store,
		Version:         "v1",
		MaxStepAttempts: 2,
		Steps: []Step{{
			Name: "poison",
			Run: func(context.Context, StepInput) (json.RawMessage, error) {
				runs++
				return nil, errors.New("simulated crash")
			},
		}},
	}

	_, err = runner.Run(context.Background(), "run-1", nil, "")
	require.ErrorContains(t, err, "simulated crash")
	_, err = runner.Run(context.Background(), "run-1", nil, "")
	require.ErrorContains(t, err, "simulated crash")
	require.Equal(t, 2, runs)

	// 第 3 次恢复超过上限，不再重跑步骤，直接返回 ErrOperationAttention。
	snap, err := runner.Run(context.Background(), "run-1", nil, "")
	require.ErrorIs(t, err, ErrOperationAttention)
	require.Equal(t, 2, runs, "超过 MaxStepAttempts 后不得再次执行步骤")
	require.Equal(t, 2, snap.StepAttempts)
}

// O-01：Runner 检查点持久化 traceparent，并在恢复时给当前 span 附加 Span Link。
func TestRunnerPersistsTraceParentAndLinksOnResume(t *testing.T) {
	store, err := NewFileStore(t.TempDir())
	require.NoError(t, err)
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	tracer := tp.Tracer("test")

	runner := &Runner{
		Store:   store,
		Version: "v1",
		Steps: []Step{{
			Name:            "approve_me",
			RequireApproval: true,
			Run: func(context.Context, StepInput) (json.RawMessage, error) {
				return json.RawMessage(`"done"`), nil
			},
		}},
	}

	ctx1, span1 := tracer.Start(context.Background(), "runner-start")
	snap, err := runner.Run(ctx1, "run-trace", nil, "")
	span1.End()
	require.ErrorIs(t, err, ErrApprovalRequired)
	require.NotEmpty(t, snap.TraceParent)
	require.Contains(t, snap.TraceParent, span1.SpanContext().TraceID().String())

	ctx2, span2 := tracer.Start(context.Background(), "runner-resume")
	_, err = runner.Run(ctx2, "run-trace", nil, snap.Key)
	span2.End()
	require.NoError(t, err)

	spans := exporter.GetSpans()
	require.Len(t, spans, 2)
	require.Len(t, spans[1].Links, 1)
	require.Equal(t, span1.SpanContext().TraceID(), spans[1].Links[0].SpanContext.TraceID())
}
