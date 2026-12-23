package workflow_test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/workflow"
)

// 并行分支共享一个根额度；进程重建控制器后恢复，额度与已完成分支都不重复计算。
func TestDurableParallelSharesBudgetAcrossRecovery(t *testing.T) {
	ctx := context.Background()
	runs, ledger := newStore(t), newStore(t)
	cfg := budget.Config{RootKey: "root", Version: "v1", MaxModelRequests: 2}
	var controller *budget.Controller
	var effects atomic.Int32
	branch := func(name string) workflow.Branch[int] {
		return workflow.Branch[int]{Name: name, Run: func(ctx context.Context, n int) (int, error) {
			if err := controller.Reserve(ctx, workflow.DurableKey(ctx)); err != nil {
				return n, err
			}
			effects.Add(1)
			return 1, nil
		}}
	}
	g := parallelGraph(t, 3, []workflow.Branch[int]{branch("a"), branch("b"), branch("c")}, sumBranches)

	// 第二轮模拟重启：重新构造控制器与执行器，只沿用两个 Store。
	for _, attempt := range []string{"首次执行超限", "重建后恢复仍超限"} {
		t.Run(attempt, func(t *testing.T) {
			var err error
			controller, err = budget.NewDurable(cfg, ledger)
			require.NoError(t, err)
			run, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: runs, Version: "v1"})
			require.NoError(t, err)
			_, err = run.Run(ctx, "budget", 0, "")
			require.ErrorIs(t, err, budget.ErrModelBudgetExceeded)
			require.True(t, budget.IsBudgetStop(err))
			require.EqualValues(t, 2, effects.Load(), "超限分支不产生效果，已完成分支不重做")
			snapshot, err := controller.Snapshot(ctx)
			require.NoError(t, err)
			require.Equal(t, 2, snapshot.ReservedRequests)
		})
	}
}
