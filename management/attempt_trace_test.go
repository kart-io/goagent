package management_test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	mg "github.com/kart-io/goagent/management"
	mt "github.com/kart-io/goagent/management/internal/managementtest"
)

// 等待输入后恢复会另起一条 trace，新 span 须以 link 指向上一次尝试，否则两段执行无法关联。
func TestResumedAttemptLinksPreviousSpan(t *testing.T) {
	f := mt.NewFixture(t)
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	cfg := f.Config()
	cfg.Tracer = provider.Tracer("test")
	service, err := mg.New(cfg)
	require.NoError(t, err)
	f.Service = service
	se := f.ReadySession(t)

	point := mg.WaitPoint{ID: "退款金额", Key: "amount", Kind: "input", IntentHash: "refund-amount", Info: []byte(`{"提示":"请确认退款金额"}`)}
	var calls atomic.Int32
	f.Factory.RunFunc = func(context.Context, mg.RunSpec) (mg.RunResult, error) {
		if calls.Add(1) == 1 {
			return mg.RunResult{Outcome: "waiting", Waits: []mg.WaitPoint{point}}, nil
		}
		return mg.RunResult{Outcome: "completed", Output: []byte(`"退款已受理"`)}, nil
	}
	f.StartWorker(t)
	task := offlineExecutionSubmit(t, f, se, "退款申请")
	waiting := offlineExecutionWaitTask(t, f, task.ID, mg.WaitingInput)
	_, err = f.Service.ResumeTask(t.Context(), f.Actor, mg.ResumeTaskRequest{IdempotencyKey: "确认金额", TaskID: task.ID, ExpectedRevision: waiting.Revision, WaitID: waiting.Waits[0].ID, Input: []byte(`"128元"`)})
	require.NoError(t, err)
	offlineExecutionWaitTask(t, f, task.ID, mg.Succeeded)

	run, err := f.Service.GetRun(t.Context(), f.Actor, task.ID)
	require.NoError(t, err)
	require.Len(t, run.Attempts, 2)
	first, second := run.Attempts[0], run.Attempts[1]
	require.NotEmpty(t, first.TraceParent)
	require.NotEqual(t, first.TraceID, second.TraceID)
	for _, span := range recorder.Started() {
		if span.Name() != "management.task" {
			continue
		}
		if span.SpanContext().TraceID().String() == first.TraceID {
			require.Empty(t, span.Links())
			continue
		}
		if span.SpanContext().TraceID().String() != second.TraceID {
			continue
		}
		require.Len(t, span.Links(), 1)
		link := span.Links()[0]
		require.Equal(t, first.TraceParent, "00-"+link.SpanContext.TraceID().String()+"-"+link.SpanContext.SpanID().String()+"-01")
		require.Contains(t, link.Attributes, attribute.String("goagent.link_kind", "resume"))
		return
	}
	t.Fatal("未找到恢复后的 management.task span")
}
