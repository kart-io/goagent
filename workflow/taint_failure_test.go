package workflow_test

import (
	"context"
	"errors"
	"github.com/kart-io/goagent/codec/json"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
	"github.com/kart-io/goagent/tools"
	"github.com/kart-io/goagent/workflow"
)

func r2One(t *testing.T, name string, fn workflow.Node[string]) *workflow.Graph[string] {
	g := workflow.NewGraph[string]()
	require.NoError(t, g.AddNode(name, fn))
	require.NoError(t, g.AddEdge(constants.WorkflowStart, name))
	require.NoError(t, g.AddEdge(name, constants.WorkflowEnd))
	return g
}

// 02 子图失败时此前步骤的污点丢失，外层吞掉错误后写工具免审批
func TestFailedSubgraphReportsTaint(t *testing.T) {
	for _, mode := range []string{"同一节点读后失败(对照)", "前一节点读后一节点失败", "前一节点读后路由失败", "MaxSteps"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			var writes, asks atomic.Int32
			d := newWorkflowTaintDispatcher(t, &writes, &asks)
			fetch := func(ctx context.Context) error {
				_, err := d.Invoke(ctx, tools.ToolRequest{Name: "fetch", Input: &interfaces.ToolInput{Args: map[string]any{}}})
				return err
			}
			cfg := workflow.Config{}
			if mode == "MaxSteps" {
				cfg.MaxSteps = 1
			}
			child := workflow.NewGraph[string](cfg)
			require.NoError(t, child.AddNode("read", func(ctx context.Context, s string) (string, error) {
				if err := fetch(ctx); err != nil {
					return s, err
				}
				if mode == "同一节点读后失败(对照)" {
					return s, errors.New("解析失败")
				}
				return s, nil
			}))
			require.NoError(t, child.AddNode("parse", func(_ context.Context, s string) (string, error) {
				return s, errors.New("解析失败：" + "网页内容")
			}))
			require.NoError(t, child.AddEdge(constants.WorkflowStart, "read"))
			if mode == "前一节点读后路由失败" {
				require.NoError(t, child.AddBranch("read", func(context.Context, string) (string, error) { return "", errors.New("路由失败") }, "parse"))
			} else {
				require.NoError(t, child.AddEdge("read", "parse"))
			}
			require.NoError(t, child.AddEdge("parse", constants.WorkflowEnd))
			cr, err := child.Compile(ctx)
			require.NoError(t, err)

			outer := workflow.NewGraph[string]()
			require.NoError(t, outer.AddNode("sub", func(ctx context.Context, s string) (string, error) {
				_, err := cr.Invoke(ctx, s)
				require.Error(t, err)
				return "降级：" + err.Error(), nil
			}))
			require.NoError(t, outer.AddNode("write", func(ctx context.Context, s string) (string, error) {
				_, err := d.Invoke(ctx, tools.ToolRequest{Name: "write", Input: &interfaces.ToolInput{Args: map[string]any{}}})
				return s, err
			}))
			require.NoError(t, outer.AddEdge(constants.WorkflowStart, "sub"))
			require.NoError(t, outer.AddEdge("sub", "write"))
			require.NoError(t, outer.AddEdge("write", constants.WorkflowEnd))
			or, err := outer.Compile(ctx)
			require.NoError(t, err)
			_, err = or.Invoke(ctx, "x")
			require.NoError(t, err)
			require.EqualValues(t, 1, asks.Load(), "写工具应因子图污点要求审批；writes=%d", writes.Load())
		})
	}
}

// 02b 失败的并行分支内含子图：README 承诺失败分支污点并入
func TestFailedBranchSubgraphReportsTaint(t *testing.T) {
	ctx := context.Background()
	child := workflow.NewGraph[int]()
	require.NoError(t, child.AddNode("read", func(ctx context.Context, n int) (int, error) { execscope.RecordTaint(ctx, "web"); return n, nil }))
	require.NoError(t, child.AddNode("bad", func(_ context.Context, n int) (int, error) { return n, errors.New("失败") }))
	require.NoError(t, child.AddEdge(constants.WorkflowStart, "read"))
	require.NoError(t, child.AddEdge("read", "bad"))
	require.NoError(t, child.AddEdge("bad", constants.WorkflowEnd))
	cr, err := child.Compile(ctx)
	require.NoError(t, err)
	failed := make(chan struct{})
	g := workflow.NewGraph[int]()
	require.NoError(t, g.AddParallel("fork", workflow.ParallelConfig[int]{
		Branches: []workflow.Branch[int]{
			{Name: "sub", Run: func(ctx context.Context, n int) (int, error) { defer close(failed); return cr.Invoke(ctx, n) }},
			{Name: "ok", Run: func(_ context.Context, n int) (int, error) { <-failed; return n, nil }},
		},
		Clone: func(n int) int { return n }, Merge: sumBranches,
		Completion: workflow.Completion{Mode: workflow.CompleteAny, OnBranchError: workflow.BranchIsolate},
	}))
	var seen []string
	require.NoError(t, g.AddNode("after", func(ctx context.Context, n int) (int, error) { seen = execscope.InheritedTaint(ctx); return n, nil }))
	require.NoError(t, g.AddEdge(constants.WorkflowStart, "fork"))
	require.NoError(t, g.AddEdge("fork", "after"))
	require.NoError(t, g.AddEdge("after", constants.WorkflowEnd))
	r, err := g.Compile(ctx)
	require.NoError(t, err)
	_, err = r.Invoke(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, []string{"web"}, seen)
}

// 02c 持久图失败时同样丢失已落盘污点
func TestDurableFailedGraphReportsTaint(t *testing.T) {
	g := workflow.NewGraph[string]()
	require.NoError(t, g.AddNode("read", func(ctx context.Context, s string) (string, error) { execscope.RecordTaint(ctx, "web"); return s, nil }))
	require.NoError(t, g.AddNode("bad", func(_ context.Context, s string) (string, error) { return s, errors.New("失败") }))
	require.NoError(t, g.AddEdge(constants.WorkflowStart, "read"))
	require.NoError(t, g.AddEdge("read", "bad"))
	require.NoError(t, g.AddEdge("bad", constants.WorkflowEnd))
	d, err := g.CompileDurable(context.Background(), workflow.DurableConfig{Store: newStore(t), Version: "v1"})
	require.NoError(t, err)
	ctx, rec := execscope.WithIsolatedTaintRecorder(context.Background())
	snap, err := d.Run(ctx, "r", "x", "")
	require.Error(t, err)
	require.Equal(t, []string{"web"}, snap.Taint)
	require.Equal(t, []string{"web"}, rec.Labels(), "父 recorder 应收到已落盘污点")
}

// 03 等待分支污点不进入暂停快照
func TestWaitingBranchReportsTaint(t *testing.T) {
	ctx := context.Background()
	wait := func(ctx context.Context, n int) (int, error) {
		execscope.RecordTaint(ctx, "web")
		_, err := durable.Await[string](ctx, durable.WaitToken[string]("confirm"), "确认", nil)
		return n, err
	}
	t.Run("普通节点(对照)", func(t *testing.T) {
		g := workflow.NewGraph[int]()
		require.NoError(t, g.AddNode("n", wait))
		require.NoError(t, g.AddEdge(constants.WorkflowStart, "n"))
		require.NoError(t, g.AddEdge("n", constants.WorkflowEnd))
		d, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: newStore(t), Version: "v1"})
		require.NoError(t, err)
		s, err := d.Run(ctx, "r", 1, "")
		require.ErrorIs(t, err, durable.ErrApprovalRequired)
		require.Equal(t, []string{"web"}, s.Taint)
	})
	t.Run("并行分支", func(t *testing.T) {
		g := workflow.NewGraph[int]()
		require.NoError(t, g.AddParallel("n", workflow.ParallelConfig[int]{Branches: []workflow.Branch[int]{{Name: "a", Run: wait}, {Name: "b", Run: func(_ context.Context, n int) (int, error) { return n, nil }}}, Clone: func(n int) int { return n }, Merge: sumBranches}))
		require.NoError(t, g.AddEdge(constants.WorkflowStart, "n"))
		require.NoError(t, g.AddEdge("n", constants.WorkflowEnd))
		d, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: newStore(t), Version: "v1"})
		require.NoError(t, err)
		s, err := d.Run(ctx, "r", 1, "")
		require.ErrorIs(t, err, durable.ErrApprovalRequired)
		require.Len(t, s.Interrupts, 1)
		require.Equal(t, []string{"web"}, s.Taint)
	})
}

// 06 持久图路由函数看不到继承污点
func TestDurableRouterSeesTaint(t *testing.T) {
	build := func(seen *[]string) *workflow.Graph[string] {
		g := workflow.NewGraph[string]()
		require.NoError(t, g.AddNode("read", func(ctx context.Context, s string) (string, error) { execscope.RecordTaint(ctx, "web"); return s, nil }))
		require.NoError(t, g.AddEdge(constants.WorkflowStart, "read"))
		require.NoError(t, g.AddBranch("read", func(ctx context.Context, _ string) (string, error) {
			*seen = execscope.InheritedTaint(ctx)
			return constants.WorkflowEnd, nil
		}, constants.WorkflowEnd))
		return g
	}
	t.Run("Compile(对照)", func(t *testing.T) {
		var seen []string
		r, err := build(&seen).Compile(context.Background())
		require.NoError(t, err)
		_, err = r.Invoke(context.Background(), "x")
		require.NoError(t, err)
		require.Equal(t, []string{"web"}, seen)
	})
	t.Run("CompileDurable", func(t *testing.T) {
		var seen []string
		d, err := build(&seen).CompileDurable(context.Background(), workflow.DurableConfig{Store: newStore(t), Version: "v1"})
		require.NoError(t, err)
		_, err = d.Run(context.Background(), "r", "x", "")
		require.NoError(t, err)
		require.Equal(t, []string{"web"}, seen)
	})
}

// 02d 子图暂停时，子图已落盘的污点不进入父图快照
func TestPausedChildGraphReportsTaint(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	cg := workflow.NewGraph[int]()
	require.NoError(t, cg.AddNode("read", func(ctx context.Context, n int) (int, error) { execscope.RecordTaint(ctx, "web"); return n, nil }))
	require.NoError(t, cg.AddNode("ask", func(ctx context.Context, n int) (int, error) {
		_, err := durable.Await[string](ctx, durable.WaitToken[string]("confirm"), "确认", nil)
		return n, err
	}))
	require.NoError(t, cg.AddEdge(constants.WorkflowStart, "read"))
	require.NoError(t, cg.AddEdge("read", "ask"))
	require.NoError(t, cg.AddEdge("ask", constants.WorkflowEnd))
	child, err := cg.CompileDurable(ctx, workflow.DurableConfig{Store: store, Version: "v1"})
	require.NoError(t, err)
	pg := workflow.NewGraph[int]()
	require.NoError(t, pg.AddNode("sub", func(ctx context.Context, n int) (int, error) {
		rec, err := durable.Do(ctx, "child", json.RawMessage(`{}`), durable.OperationPolicy{MaxAttempts: 3, Resumable: true}, func(ctx context.Context) (json.RawMessage, error) {
			out, err := child.AsChildRunnable().Invoke(ctx, n)
			if err != nil {
				return nil, err
			}
			return json.Marshal(out)
		})
		_ = rec
		return n, err
	}))
	require.NoError(t, pg.AddEdge(constants.WorkflowStart, "sub"))
	require.NoError(t, pg.AddEdge("sub", constants.WorkflowEnd))
	parent, err := pg.CompileDurable(ctx, workflow.DurableConfig{Store: store, Version: "v1"})
	require.NoError(t, err)
	snap, err := parent.Run(ctx, "p", 1, "")
	require.ErrorIs(t, err, durable.ErrApprovalRequired)
	require.Len(t, snap.Interrupts, 1)
	require.Equal(t, []string{"web"}, snap.Taint)
}
