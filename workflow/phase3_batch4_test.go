package workflow

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/observe"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/internal/execscope"
)

func singleNodeStringGraph(t *testing.T, name string, fn Node[string]) *Graph[string] {
	t.Helper()
	g := NewGraph[string]()
	require.NoError(t, g.AddNode(name, fn))
	require.NoError(t, g.AddEdge(constants.WorkflowStart, name))
	require.NoError(t, g.AddEdge(name, constants.WorkflowEnd))
	return g
}

// D-06：DurableGraph.MaxNodeAttempts 限制节点崩溃/失败重跑次数，中断等待恢复不消耗尝试次数。
func TestDurableGraphMaxNodeAttemptsBoundsCrashLoops(t *testing.T) {
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)

	g := singleNodeStringGraph(t, "step", func(_ context.Context, s string) (string, error) { return s, nil })
	_, err = g.CompileDurable(context.Background(), DurableConfig{Store: store, Version: "v1", MaxNodeAttempts: -1})
	require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidConfig))

	t.Run("毒节点超过上限后停在 ErrOperationAttention", func(t *testing.T) {
		runs := 0
		g2 := singleNodeStringGraph(t, "poison", func(context.Context, string) (string, error) {
			runs++
			return "", errors.New("boom")
		})
		dg, err := g2.CompileDurable(context.Background(), DurableConfig{Store: store, Version: "v1", MaxNodeAttempts: 2})
		require.NoError(t, err)

		_, err = dg.Run(context.Background(), "wf-poison", "in", "")
		require.ErrorContains(t, err, "boom")
		_, err = dg.Run(context.Background(), "wf-poison", "in", "")
		require.ErrorContains(t, err, "boom")
		require.Equal(t, 2, runs)

		_, err = dg.Run(context.Background(), "wf-poison", "in", "")
		require.ErrorIs(t, err, durable.ErrOperationAttention)
		require.Equal(t, 2, runs, "超过 MaxNodeAttempts 后不得再执行节点")
	})

	t.Run("正常中断等待恢复不消耗节点尝试上限", func(t *testing.T) {
		g3 := singleNodeStringGraph(t, "ask", func(ctx context.Context, s string) (string, error) {
			ans, err := durable.Await(ctx, durable.WaitToken[string]("confirm"), "need input", nil)
			if err != nil {
				return "", err
			}
			return s + ":" + ans, nil
		})
		dg, err := g3.CompileDurable(context.Background(), DurableConfig{Store: store, Version: "v1", MaxNodeAttempts: 1})
		require.NoError(t, err)

		snap, err := dg.Run(context.Background(), "wf-await", "hello", "")
		require.ErrorIs(t, err, durable.ErrApprovalRequired)
		require.Len(t, snap.Interrupts, 1)

		resumed, err := dg.Resume(context.Background(), "wf-await", ResumeRequest{
			Key:   snap.Interrupts[0].Key,
			Input: json.RawMessage(`"yes"`),
		})
		require.NoError(t, err)
		require.True(t, resumed.Done)
		require.Equal(t, "hello:yes", resumed.State)
	})
}

// O-01 & O-02：持久图事件携带独立 WorkflowID 与 SessionID 且保留父级 RunID；
// 审批暂停检查点保存 TraceParent，恢复后新 span 链接到旧 trace。
func TestDurableGraphTraceLinksAndWorkflowIDCorrelation(t *testing.T) {
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	tracer := tp.Tracer("test")

	g := singleNodeStringGraph(t, "work", func(_ context.Context, s string) (string, error) { return s + "-ok", nil })
	dg, err := g.CompileDurable(context.Background(), DurableConfig{
		Store:         store,
		Version:       "v1",
		ApprovalNodes: []string{"work"},
	})
	require.NoError(t, err)

	var events []observe.Event
	obs := observe.ObserverFunc(func(_ context.Context, e observe.Event) { events = append(events, e) })
	baseCtx := execscope.WithSessionID(observe.WithRunID(observe.WithObserver(observe.WithTracer(context.Background(), tracer), obs), "root-run-99"), "sess-77")

	snap, err := dg.Run(baseCtx, "sub-wf-1", "in", "")
	require.ErrorIs(t, err, durable.ErrApprovalRequired)
	firstSpans := exporter.GetSpans()
	require.NotEmpty(t, firstSpans)
	firstTraceID := firstSpans[0].SpanContext.TraceID()

	// 校验 RunID 保留父根 RunID，而 WorkflowID 独立记录图运行 ID。
	for _, ev := range events {
		require.Equal(t, "root-run-99", ev.RunID)
		require.Equal(t, "sub-wf-1", ev.WorkflowID)
		require.Equal(t, "sess-77", ev.SessionID)
	}

	// 新 trace 恢复审批暂停的图，检查新 graph span 链接到暂停前的 SpanContext。
	resumed, err := dg.Run(baseCtx, "sub-wf-1", "in", snap.Key)
	require.NoError(t, err)
	require.True(t, resumed.Done)

	allSpans := exporter.GetSpans()
	var linked bool
	for _, sp := range allSpans[len(firstSpans):] {
		for _, link := range sp.Links {
			if link.SpanContext.TraceID() == firstTraceID {
				linked = true
			}
		}
	}
	require.True(t, linked, "恢复后的图/节点 span 必须包含指向暂停检查点 trace 的 Link")
}

// 损坏检查点中若 NodeAttempts 为负数，DurableGraph 必须以 KindInvalidInput 拒绝。
func TestDurableGraphRejectsNegativeNodeAttemptsCheckpoint(t *testing.T) {
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	g := singleNodeStringGraph(t, "step", func(_ context.Context, s string) (string, error) { return s, nil })
	dg, err := g.CompileDurable(context.Background(), DurableConfig{Store: store, Version: "v1", MaxNodeAttempts: 2})
	require.NoError(t, err)

	data, err := json.Marshal(graphState[string]{Node: "step", State: "in", NodeAttempts: -2})
	require.NoError(t, err)
	require.NoError(t, store.Save(context.Background(), "wf-neg", &durable.Snapshot{
		Version: "v1",
		Plan:    dg.plan,
		RunID:   "wf-neg",
		Data:    data,
	}))

	_, err = dg.Run(context.Background(), "wf-neg", "in", "")
	require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidInput), "负数 NodeAttempts 必须被当作损坏检查点拒绝: %v", err)

	report, err := dg.Diagnose(context.Background(), "wf-neg")
	require.NoError(t, err)
	require.Contains(t, report.Blockers, "invalid_checkpoint", "Diagnose 也必须将负数 NodeAttempts 识别为损坏检查点")
}

// D-06：兼容迁移（MigrationCompatible）必须保留已累计的 NodeAttempts，防止迁移静默归零崩溃尝试计数。
func TestDurableGraphCompatibleMigrationPreservesNodeAttempts(t *testing.T) {
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)

	var v1Runs int
	g1 := singleNodeStringGraph(t, "step", func(_ context.Context, s string) (string, error) {
		v1Runs++
		return "", errors.New("boom-v1")
	})
	dg1, err := g1.CompileDurable(context.Background(), DurableConfig{Store: store, Version: "v1", MaxNodeAttempts: 2})
	require.NoError(t, err)

	_, err = dg1.Run(context.Background(), "wf-mig-attempts", "in", "")
	require.ErrorContains(t, err, "boom-v1")
	require.Equal(t, 1, v1Runs)

	var v2Runs int
	g2 := singleNodeStringGraph(t, "step", func(_ context.Context, s string) (string, error) {
		v2Runs++
		return s + "-ok", nil
	})
	dg2, err := g2.CompileDurable(context.Background(), DurableConfig{Store: store, Version: "v2", MaxNodeAttempts: 1},
		WithMigrationPolicy(MigrationPolicy[string]{
			Rules: []MigrationRule[string]{{FromVersion: "v1", Kind: MigrationCompatible}},
		}),
	)
	require.NoError(t, err)

	_, err = dg2.Run(context.Background(), "wf-mig-attempts", "in", "")
	require.ErrorIs(t, err, durable.ErrOperationAttention, "兼容迁移保留 NodeAttempts=1 后，MaxNodeAttempts=1 的 v2 必须立即拦截")
	require.Equal(t, 0, v2Runs, "已达尝试上限时不得重新执行节点")
}
