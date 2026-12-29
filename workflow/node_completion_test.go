package workflow_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/durable"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/workflow"
)

func stringNode(t *testing.T, name string, fn workflow.Node[string]) *workflow.Graph[string] {
	t.Helper()
	g := workflow.NewGraph[string]()
	require.NoError(t, g.AddNode(name, fn))
	require.NoError(t, g.AddEdge(constants.WorkflowStart, name))
	require.NoError(t, g.AddEdge(name, constants.WorkflowEnd))
	return g
}

func askRefund(ctx context.Context, _ string) (string, error) {
	return durable.Await[string](ctx, durable.WaitToken[string]("confirm"), "确认退款", nil)
}

func TestKeylessInterruptAnswerDoesNotConsumeNodeAttempt(t *testing.T) {
	ctx := context.Background()
	d, err := stringNode(t, "ask", askRefund).CompileDurable(ctx, workflow.DurableConfig{Store: newStore(t), Version: "v1", MaxNodeAttempts: 1})
	require.NoError(t, err)
	snap, err := d.Run(ctx, "退款单一", "订单", "")
	require.ErrorIs(t, err, durable.ErrApprovalRequired)
	snap, err = d.Run(durable.WithResume(ctx, snap.Interrupts[0].Key, `"同意"`), "退款单一", "", "")
	require.NoError(t, err)
	require.Equal(t, "同意", snap.State)
}

func TestParentResumeOfChildInterruptDoesNotConsumeNodeAttempt(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	child, err := stringNode(t, "ask", askRefund).CompileDurable(ctx, workflow.DurableConfig{Store: store, Version: "v1", MaxNodeAttempts: 1})
	require.NoError(t, err)
	parent, err := stringNode(t, "sub", func(ctx context.Context, s string) (string, error) {
		record, err := durable.Do(ctx, "sub", []byte(`{}`), durable.OperationPolicy{Resumable: true, MaxAttempts: 1}, func(ctx context.Context) (json.RawMessage, error) {
			out, err := child.AsChildRunnable().Invoke(ctx, s)
			if err != nil {
				return nil, err
			}
			return json.Marshal(out)
		})
		if err != nil {
			return "", err
		}
		var out string
		return out, json.Unmarshal(record.Value, &out)
	}).CompileDurable(ctx, workflow.DurableConfig{Store: store, Version: "v1"})
	require.NoError(t, err)
	snap, err := parent.Run(ctx, "父流程", "订单", "")
	require.ErrorIs(t, err, durable.ErrApprovalRequired)
	require.Len(t, snap.Interrupts, 1)
	snap, err = parent.Resume(ctx, "父流程", workflow.ResumeRequest{Key: snap.Interrupts[0].Key, Input: json.RawMessage(`"同意"`)})
	require.NoError(t, err)
	require.True(t, snap.Done)
}

func TestRerunAfterAnsweredInterruptStillConsumesNodeAttempt(t *testing.T) {
	ctx := context.Background()
	runs := 0
	d, err := stringNode(t, "ask", func(ctx context.Context, s string) (string, error) {
		if _, err := askRefund(ctx, s); err != nil {
			return "", err
		}
		runs++
		return "", errors.New("退款接口不可用")
	}).CompileDurable(ctx, workflow.DurableConfig{Store: newStore(t), Version: "v1", MaxNodeAttempts: 1})
	require.NoError(t, err)
	snap, err := d.Run(ctx, "退款单二", "订单", "")
	require.ErrorIs(t, err, durable.ErrApprovalRequired)
	answered := durable.WithResume(ctx, snap.Interrupts[0].Key, `"同意"`)
	_, err = d.Run(answered, "退款单二", "", "")
	require.ErrorContains(t, err, "退款接口不可用")
	_, err = d.Run(answered, "退款单二", "", "")
	require.ErrorIs(t, err, durable.ErrOperationAttention)
	require.Equal(t, 1, runs)
}

func TestDurableRunnableNodeKeepsResultWhenCanceledAfterCompletion(t *testing.T) {
	for range 50 {
		ctx, cancel := context.WithCancel(context.Background())
		effects := 0
		g := workflow.NewGraph[string]()
		require.NoError(t, g.AddRunnable("pay", core.NewRunnableFunc(func(_ context.Context, s string) (string, error) {
			effects++
			cancel()
			return s + "已付款", nil
		})))
		require.NoError(t, g.AddEdge(constants.WorkflowStart, "pay"))
		require.NoError(t, g.AddEdge("pay", constants.WorkflowEnd))
		d, err := g.CompileDurable(context.Background(), workflow.DurableConfig{Store: newStore(t), Version: "v1"})
		require.NoError(t, err)
		_, err = d.Run(ctx, "付款单", "订单", "")
		require.ErrorIs(t, err, context.Canceled)
		snap, err := d.Run(context.Background(), "付款单", "订单", "")
		require.NoError(t, err)
		require.Equal(t, "订单已付款", snap.State)
		require.Equal(t, 1, effects, "已完成的节点不应重跑")
	}
}

func TestGraphStopsAfterRunnableNodeCompletedThenCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	next := false
	g := workflow.NewGraph[string]()
	require.NoError(t, g.AddRunnable("pay", core.NewRunnableFunc(func(_ context.Context, s string) (string, error) { cancel(); return s, nil })))
	require.NoError(t, g.AddNode("ship", func(_ context.Context, s string) (string, error) { next = true; return s, nil }))
	require.NoError(t, g.AddEdge(constants.WorkflowStart, "pay"))
	require.NoError(t, g.AddEdge("pay", "ship"))
	require.NoError(t, g.AddEdge("ship", constants.WorkflowEnd))
	r, err := g.Compile(context.Background())
	require.NoError(t, err)
	_, err = r.Invoke(ctx, "订单")
	require.ErrorIs(t, err, context.Canceled)
	require.False(t, next)
}

// lateErrorNode 在给出最终块后取消调用方，再报告迟到错误。
type lateErrorNode struct {
	core.Runnable[string, string]
	cancel context.CancelFunc
}

func (n lateErrorNode) Stream(context.Context, string) (<-chan core.StreamChunk[string], error) {
	out := make(chan core.StreamChunk[string])
	go func() {
		defer close(out)
		out <- core.StreamChunk[string]{Done: true, Data: "已付款"}
		n.cancel()
		out <- core.StreamChunk[string]{Error: errors.New("收尾失败")}
	}()
	return out, nil
}

func TestDurableRunnableNodeLateErrorAfterCancelIsNotSaved(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	g := workflow.NewGraph[string]()
	require.NoError(t, g.AddRunnable("pay", lateErrorNode{cancel: cancel}))
	require.NoError(t, g.AddEdge(constants.WorkflowStart, "pay"))
	require.NoError(t, g.AddEdge("pay", constants.WorkflowEnd))
	d, err := g.CompileDurable(context.Background(), workflow.DurableConfig{Store: newStore(t), Version: "v1"})
	require.NoError(t, err)
	_, err = d.Run(ctx, "付款单", "订单", "")
	require.Error(t, err)
	snap, err := d.Snapshot(context.Background(), "付款单")
	require.NoError(t, err)
	require.Zero(t, snap.Steps)
	require.Equal(t, "订单", snap.State)
}

type legacyOrder struct{ V string }

var legacyOrderPanics atomic.Bool

func (s *legacyOrder) UnmarshalJSON(b []byte) error {
	if legacyOrderPanics.Load() {
		panic("旧订单格式无法解码")
	}
	type plain legacyOrder
	return json.Unmarshal(b, (*plain)(s))
}

func TestSnapshotMigrationDecodePanicBecomesError(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	g := workflow.NewGraph[legacyOrder]()
	require.NoError(t, g.AddNode("n", func(context.Context, legacyOrder) (legacyOrder, error) {
		return legacyOrder{}, errors.New("库存不足")
	}))
	require.NoError(t, g.AddEdge(constants.WorkflowStart, "n"))
	require.NoError(t, g.AddEdge("n", constants.WorkflowEnd))
	v1, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: store, Version: "v1"})
	require.NoError(t, err)
	_, err = v1.Run(ctx, "订单一", legacyOrder{V: "茶叶"}, "")
	require.Error(t, err)
	v2, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: store, Version: "v2"}, workflow.WithMigrationPolicy(workflow.MigrationPolicy[legacyOrder]{
		Rules: []workflow.MigrationRule[legacyOrder]{{FromVersion: "v1", Kind: workflow.MigrationCompatible}},
	}))
	require.NoError(t, err)
	legacyOrderPanics.Store(true)
	defer legacyOrderPanics.Store(false)
	require.NotPanics(t, func() { _, err = v2.Snapshot(ctx, "订单一") })
	var panicErr *agentErrors.PanicError
	require.ErrorAs(t, err, &panicErr)
}

func TestNilDurableGraphReturnsInvalidConfig(t *testing.T) {
	ctx := context.Background()
	var d *workflow.DurableGraph[string]
	var err error
	require.NotPanics(t, func() { _, err = d.Run(ctx, "付款单", "订单", "") })
	require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidConfig))
	_, err = d.AsRunnable().Invoke(ctx, workflow.RunRequest[string]{RunID: "付款单"})
	require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidConfig), "%v", err)
}
