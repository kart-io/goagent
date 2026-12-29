package workflow_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/workflow"
)

// 失败过多使目标不可达而取消时，已生效的分支结果须落盘，下次运行不得重跑。
func TestUnreachableQuorumKeepsLateSuccess(t *testing.T) {
	ctx := context.Background()
	started := make(chan struct{})
	var paid atomic.Int32
	var recovered atomic.Bool
	fail := func(_ context.Context, n int) (int, error) {
		if recovered.Load() {
			return n + 1, nil
		}
		<-started
		return n, errors.New("服务不可用")
	}
	g := workflow.NewGraph[int](workflow.Config{MaxConcurrency: 3})
	require.NoError(t, g.AddParallel("fork", workflow.ParallelConfig[int]{
		Branches: []workflow.Branch[int]{{Name: "库存", Run: fail}, {Name: "物流", Run: fail}, {Name: "付款", Run: func(ctx context.Context, n int) (int, error) {
			if paid.Add(1) == 1 {
				close(started)
				<-ctx.Done()
				if !errors.Is(context.Cause(ctx), workflow.ErrBranchCanceled) {
					return n, errors.New("取消原因须匹配 ErrBranchCanceled")
				}
			}
			return n + 10, nil
		}}},
		Clone: func(n int) int { return n }, Merge: sumBranches,
		Completion: workflow.Completion{Mode: workflow.CompleteQuorum, N: 2},
	}))
	require.NoError(t, g.AddEdge(constants.WorkflowStart, "fork"))
	require.NoError(t, g.AddEdge("fork", constants.WorkflowEnd))
	store := newStore(t)
	d, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: store, Version: "v1"})
	require.NoError(t, err)
	_, err = d.Run(ctx, "r", 1, "")
	require.ErrorContains(t, err, "服务不可用")
	require.NotErrorIs(t, err, workflow.ErrBranchCanceled)
	require.Contains(t, loadParallel(t, store, "r").Outputs, "付款")
	recovered.Store(true)
	_, err = d.Run(ctx, "r", 1, "")
	require.NoError(t, err)
	require.EqualValues(t, 1, paid.Load(), "已生效的分支不得重跑")
}
