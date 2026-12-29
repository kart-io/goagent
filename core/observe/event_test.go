package observe

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	oteltrace "go.opentelemetry.io/otel/trace"

	"github.com/kart-io/goagent/core/durable"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
)

type collector struct{ events []Event }

func (c *collector) Observe(_ context.Context, e Event) { c.events = append(c.events, e) }
func TestExecutionUsesExistingOTelParent(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	provider := trace.NewTracerProvider(trace.WithSyncer(exporter))
	defer provider.Shutdown(context.Background())
	sink := &collector{}
	ctx := WithObserver(WithTracer(context.Background(), provider.Tracer("test")), sink)
	ctx = WithRunID(ctx, "business-run")
	parent, end := Start(ctx, Event{Path: "node", Type: "node", OperationKey: "node-key"})
	child, childEnd := Start(parent, Event{Path: "model", Type: "model", OperationKey: "turn-key"})
	_ = child
	childEnd(nil, true)
	end(errors.New("secret-provider-error"), false)
	spans := exporter.GetSpans()
	require.Len(t, spans, 2)
	require.Equal(t, spans[1].SpanContext.SpanID(), spans[0].Parent.SpanID())
	require.Equal(t, spans[1].SpanContext.TraceID(), spans[0].SpanContext.TraceID())
	require.Len(t, sink.events, 4)
	require.Equal(t, "business-run", sink.events[0].RunID)
	require.True(t, sink.events[2].Replayed)
	require.Equal(t, "execution", sink.events[3].ErrorKind)
	require.NotContains(t, sink.events[3].ErrorKind, "secret")
}

func TestErrorKindCategories(t *testing.T) {
	panicErr := agentErrors.NewPanicError(`节点 "n"`, "sensitive panic body")
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"nil":           {nil, ""},
		"panic":         {panicErr, "panic"},
		"wrapped_panic": {fmt.Errorf("node %q: %w", "n", panicErr), "panic"},
		"canceled":      {fmt.Errorf("wrap: %w", context.Canceled), "canceled"},
		"deadline":      {context.DeadlineExceeded, "deadline"},
		"waiting":       {durable.ErrApprovalRequired, "waiting"},
		"attention":     {durable.ErrOperationAttention, "attention"},
		"execution":     {errors.New("secret-provider-error"), "execution"},
	} {
		t.Run(name, func(t *testing.T) { require.Equal(t, tc.want, ErrorKind(tc.err)) })
	}
}

// panic 结束的观测记为 panic 类别，span 为 Error 状态，二者都不含 panic 值。
func TestPanicObservationOmitsPanicValue(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	provider := trace.NewTracerProvider(trace.WithSyncer(exporter))
	defer provider.Shutdown(context.Background())
	sink := &collector{}
	_, end := Start(WithObserver(WithTracer(context.Background(), provider.Tracer("test")), sink), Event{Type: "node", Path: "n"})
	end(fmt.Errorf("node: %w", agentErrors.NewPanicError(`节点 "n"`, "sensitive panic body")), false)
	require.Len(t, sink.events, 2)
	require.Equal(t, "node_error", sink.events[1].Type)
	require.Equal(t, "panic", sink.events[1].ErrorKind)
	spans := exporter.GetSpans()
	require.Len(t, spans, 1)
	require.Equal(t, codes.Error, spans[0].Status.Code)
	require.Equal(t, "panic", spans[0].Status.Description)
	require.Empty(t, spans[0].Events)
	for _, kv := range spans[0].Attributes {
		require.NotContains(t, kv.Value.Emit(), "sensitive")
	}
}

type panicObserver struct{}

func (panicObserver) Observe(context.Context, Event) { panic("observer failure") }
func TestObserverFailureDoesNotChangeRun(t *testing.T) {
	ctx, end := Start(WithObserver(context.Background(), panicObserver{}), Event{Type: "node"})
	require.NotNil(t, ctx)
	require.NotPanics(t, func() { end(nil, false) })
}

func TestDisabledObservationDoesNotAllocate(t *testing.T) {
	allocations := testing.AllocsPerRun(100, func() { _, end := Start(context.Background(), Event{Type: "node", Path: "public"}); end(nil, false) })
	if allocations != 0 {
		t.Fatalf("disabled observation allocated %v times", allocations)
	}
}

func TestMarkCached(t *testing.T) {
	for _, tc := range []struct {
		name string
		mark bool
		want bool
	}{
		{"marked", true, true},
		{"unmarked", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sink := &collector{}
			ctx, end := Start(WithObserver(context.Background(), sink), Event{Path: "model", Type: "model"})
			if tc.mark {
				MarkCached(ctx)
			}
			end(nil, false)
			require.Len(t, sink.events, 2)
			require.False(t, sink.events[0].Cached)
			require.Equal(t, tc.want, sink.events[1].Cached)
		})
	}
	t.Run("disabled", func(t *testing.T) { MarkCached(context.Background()) })
}

func TestObserveEnrichesPrincipalVersionsAndCausalFields(t *testing.T) {
	sink := &collector{}
	ctx := WithObserver(context.Background(), sink)
	ctx, err := interfaces.BindAuthority(ctx, interfaces.Principal{Subject: "u-1", TenantID: "t-1", Roles: []string{"ops"}}, interfaces.AuthorityScope{})
	require.NoError(t, err)
	ctx = WithVersions(ctx, ComponentVersions{
		PromptVersion:     "p-v2",
		ModelVersion:      "m-v1",
		PolicyVersion:     "pol-v3",
		ToolSchemaVersion: "ts-v1",
		SkillVersions:     []string{"skill-a@1"},
	})
	ctx = WithOutcomeKey(ctx, "outcome-99")

	ctx, end := Start(ctx, Event{
		Type:             "tool",
		Path:             "refund",
		IntentID:         "intent-1",
		ApprovalID:       "appr-1",
		StateDeltaDigest: "sha256:abc",
	})
	end(nil, false)
	_ = ctx

	require.Len(t, sink.events, 2)
	for _, ev := range sink.events {
		require.NotNil(t, ev.Principal)
		require.Equal(t, "u-1", ev.Principal.Subject)
		require.NotNil(t, ev.Versions)
		require.Equal(t, "p-v2", ev.Versions.PromptVersion)
		require.Equal(t, "pol-v3", ev.Versions.PolicyVersion)
		require.Equal(t, []string{"skill-a@1"}, ev.Versions.SkillVersions)
		require.Equal(t, "intent-1", ev.IntentID)
		require.Equal(t, "appr-1", ev.ApprovalID)
		require.Equal(t, "outcome-99", ev.OutcomeKey)
		require.Equal(t, "sha256:abc", ev.StateDeltaDigest)
	}

	// 修改回调拿到的切片不应影响后续事件。
	sink.events[0].Versions.SkillVersions[0] = "tampered"
	require.Equal(t, "skill-a@1", sink.events[1].Versions.SkillVersions[0])
}

func TestObserverFuncNilIsNoop(t *testing.T) {
	var nilFunc ObserverFunc
	require.NotPanics(t, func() { nilFunc.Observe(context.Background(), Event{Type: "x"}) })

	var got []Event
	ObserverFunc(func(_ context.Context, e Event) { got = append(got, e) }).Observe(context.Background(), Event{Type: "x"})
	require.Len(t, got, 1)
	require.Equal(t, "x", got[0].Type)
}

func TestSetIntentID(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  *string
		want string
	}{
		{"结束前设置", ptr("intent-final"), "intent-final"},
		{"未设置时沿用开始事件的值", nil, "intent-start"},
		{"可覆盖为空串", ptr(""), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sink := &collector{}
			ctx, end := Start(WithObserver(context.Background(), sink), Event{Type: "tool", Path: "t", IntentID: "intent-start"})
			if tc.set != nil {
				SetIntentID(ctx, *tc.set)
			}
			end(nil, false)
			require.Len(t, sink.events, 2)
			require.Equal(t, "intent-start", sink.events[0].IntentID)
			require.Equal(t, tc.want, sink.events[1].IntentID)
		})
	}
	t.Run("观测关闭时不 panic", func(t *testing.T) {
		require.NotPanics(t, func() { SetIntentID(context.Background(), "x") })
	})
}

func ptr[T any](v T) *T { return &v }

type scopeView struct {
	obs Observer
	trc oteltrace.Tracer
}

func (v scopeView) Observer() Observer       { return v.obs }
func (v scopeView) Tracer() oteltrace.Tracer { return v.trc }

// 散装 ctx 键优先于 Scope 视图；nil ctx 与未绑定时视为未启用。
func TestObserverAndTracerResolution(t *testing.T) {
	viewSink, keySink := &collector{}, &collector{}
	viewTracer := trace.NewTracerProvider().Tracer("view")
	keyTracer := trace.NewTracerProvider().Tracer("key")
	view := execscope.With(context.Background(), scopeView{obs: viewSink, trc: viewTracer})

	var nilCtx context.Context
	require.False(t, Enabled(nilCtx))
	require.Equal(t, noTracer, TracerFromContext(nilCtx))
	require.False(t, Enabled(context.Background()))

	require.True(t, Enabled(view))
	Emit(view, Event{Type: "from_view"})
	require.Len(t, viewSink.events, 1)
	require.Equal(t, viewTracer, TracerFromContext(view))

	keyed := WithTracer(WithObserver(view, keySink), keyTracer)
	Emit(keyed, Event{Type: "from_key"})
	require.Len(t, keySink.events, 1)
	require.Len(t, viewSink.events, 1)
	require.Equal(t, keyTracer, TracerFromContext(keyed))

	empty := execscope.With(context.Background(), scopeView{})
	require.False(t, Enabled(empty))
	require.Equal(t, noTracer, TracerFromContext(empty))
}

// 等待审批或输入不是失败，不能让追踪后端把正常运行记成错误。
func TestWaitingSpanIsNotError(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	provider := trace.NewTracerProvider(trace.WithSyncer(exporter))
	defer provider.Shutdown(context.Background())
	sink := &collector{}
	_, end := Start(WithObserver(WithTracer(context.Background(), provider.Tracer("test")), sink), Event{Type: "node", Path: "审批"})
	end(durable.ErrApprovalRequired, false)
	require.Equal(t, "node_waiting", sink.events[1].Type)
	require.Equal(t, codes.Unset, exporter.GetSpans()[0].Status.Code)
}
