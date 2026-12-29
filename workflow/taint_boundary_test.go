package workflow_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/internal/execscope"
	"github.com/kart-io/goagent/workflow"
)

func boundaryFork(t *testing.T, branches map[string]workflow.Node[int], order ...string) *workflow.Graph[int] {
	t.Helper()
	list := make([]workflow.Branch[int], 0, len(order))
	for _, n := range order {
		list = append(list, workflow.Branch[int]{Name: n, Run: branches[n]})
	}
	g := workflow.NewGraph[int]()
	require.NoError(t, g.AddParallel("查询", workflow.ParallelConfig[int]{Branches: list, Clone: func(n int) int { return n }, Merge: sumBranches}))
	require.NoError(t, g.AddEdge(constants.WorkflowStart, "查询"))
	require.NoError(t, g.AddEdge("查询", constants.WorkflowEnd))
	return g
}

// 没读过不可信内容的图，无论失败、暂停还是正常结束都不产生来源（不会多问审批）。
func TestCleanGraphReportsNoTaint(t *testing.T) {
	for name, node := range map[string]workflow.Node[int]{
		"成功": func(_ context.Context, n int) (int, error) { return n, nil },
		"失败": func(_ context.Context, n int) (int, error) { return n, errors.New("订单不存在") },
		"暂停": func(ctx context.Context, n int) (int, error) {
			_, err := durable.Await[string](ctx, durable.WaitToken[string]("确认"), "确认退款", nil)
			return n, err
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := boundaryFork(t, map[string]workflow.Node[int]{"甲": node, "乙": func(_ context.Context, n int) (int, error) { return n, nil }}, "甲", "乙")
			d, err := g.CompileDurable(context.Background(), workflow.DurableConfig{Store: newStore(t), Version: "v1"})
			require.NoError(t, err)
			ctx, rec := execscope.WithIsolatedTaintRecorder(context.Background())
			snap, _ := d.Run(ctx, "r", 1, "")
			require.NotNil(t, snap)
			require.Empty(t, snap.Taint)
			require.Empty(t, rec.Labels())

			r, err := g.Compile(context.Background())
			require.NoError(t, err)
			ctx, rec = execscope.WithIsolatedTaintRecorder(context.Background())
			_, _ = r.Invoke(ctx, 1)
			require.Empty(t, rec.Labels())
		})
	}
}

// 分支读过不可信内容后等待：兄弟分支在同一次运行里仍看不到它；恢复后能正常结束，来源保留。
func TestWaitingBranchTaintSurvivesResume(t *testing.T) {
	var sibling []string
	read := make(chan struct{}, 1)
	g := boundaryFork(t, map[string]workflow.Node[int]{
		"等待": func(ctx context.Context, n int) (int, error) {
			if execscope.CurrentTaint(ctx) == nil {
				execscope.RecordTaint(ctx, "source:网页")
				read <- struct{}{}
			}
			_, err := durable.Await[string](ctx, durable.WaitToken[string]("确认"), "确认退款", nil)
			return n, err
		},
		"兄弟": func(ctx context.Context, n int) (int, error) {
			<-read
			sibling = execscope.CurrentTaint(ctx)
			return n, nil
		},
	}, "等待", "兄弟")
	d, err := g.CompileDurable(context.Background(), workflow.DurableConfig{Store: newStore(t), Version: "v1"})
	require.NoError(t, err)
	snap, err := d.Run(context.Background(), "r", 1, "")
	require.ErrorIs(t, err, durable.ErrApprovalRequired)
	require.Empty(t, sibling)
	require.Equal(t, []string{"source:网页"}, snap.Taint)

	snap, err = d.Resume(context.Background(), "r", workflow.ResumeRequest{Key: snap.Interrupts[0].Key, Input: json.RawMessage(`"同意"`)})
	require.NoError(t, err)
	require.Equal(t, []string{"source:网页"}, snap.Taint)
}

// 内存图节点 panic 时，此前与当前节点读到的来源都交回外层。
func TestGraphPanicReportsTaint(t *testing.T) {
	g := workflow.NewGraph[int]()
	require.NoError(t, g.AddNode("读取", func(ctx context.Context, n int) (int, error) {
		execscope.RecordTaint(ctx, "source:网页")
		return n, nil
	}))
	require.NoError(t, g.AddNode("解析", func(ctx context.Context, n int) (int, error) {
		execscope.RecordTaint(ctx, "source:邮件")
		panic("格式异常")
	}))
	require.NoError(t, g.AddEdge(constants.WorkflowStart, "读取"))
	require.NoError(t, g.AddEdge("读取", "解析"))
	require.NoError(t, g.AddEdge("解析", constants.WorkflowEnd))
	r, err := g.Compile(context.Background())
	require.NoError(t, err)
	ctx, rec := execscope.WithIsolatedTaintRecorder(context.Background())
	func() {
		defer func() { _ = recover() }()
		_, _ = r.Invoke(ctx, 1)
	}()
	require.Equal(t, []string{"source:网页", "source:邮件"}, rec.Labels())
}
