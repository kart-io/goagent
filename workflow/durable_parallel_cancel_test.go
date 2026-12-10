package workflow_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/workflow"
)

// 分支已返回（成功，或在 Isolate 下失败）后调用方取消：分支结果仍要落盘，恢复时不再重跑该分支。
func TestDurableParallelSavesSettledBranchAfterCancel(t *testing.T) {
	for _, tc := range []struct {
		name    string
		failA   bool
		wantErr string
	}{
		{name: "成功分支"},
		{name: "Isolate 下的失败分支", failA: true, wantErr: `parallel branch "a"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls := map[string]int{}
			g := workflow.NewGraph[int](workflow.Config{MaxConcurrency: 1})
			require.NoError(t, g.AddParallel("fork", workflow.ParallelConfig[int]{
				Branches: []workflow.Branch[int]{
					{Name: "a", Run: func(_ context.Context, n int) (int, error) {
						calls["a"]++
						cancel()
						if tc.failA {
							return n, errors.New("a unavailable")
						}
						return n + 1, nil
					}},
					{Name: "b", Run: func(_ context.Context, n int) (int, error) { calls["b"]++; return n + 2, nil }},
				},
				Clone: func(n int) int { return n }, Merge: sumBranches,
				Completion: workflow.Completion{OnBranchError: workflow.BranchIsolate},
			}))
			require.NoError(t, g.AddEdge(constants.WorkflowStart, "fork"))
			require.NoError(t, g.AddEdge("fork", constants.WorkflowEnd))
			store := newStore(t)
			run, err := g.CompileDurable(context.Background(), workflow.DurableConfig{Store: store, Version: "v1"})
			require.NoError(t, err)

			_, err = run.Run(ctx, "r", 10, "")
			require.ErrorIs(t, err, context.Canceled)
			require.Equal(t, 1, calls["a"])
			if tc.failA {
				require.Contains(t, loadParallel(t, store, "r").Failures, "a")
			} else {
				require.Contains(t, loadParallel(t, store, "r").Outputs, "a")
			}

			_, err = run.Run(context.Background(), "r", 999, "")
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, 1, calls["a"], "已落定的分支不得重跑")
			require.Equal(t, 1, calls["b"])
		})
	}
}
