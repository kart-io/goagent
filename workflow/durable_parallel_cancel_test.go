package workflow_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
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

// 取消由兄弟分支引起、而分支自己已返回结果时：CompleteAll 下兄弟失败使本分支的结果保留，
// 恢复时不重跑；Any/Quorum 下“够数”引起的取消仍按中止处理，迟到的结果不入账。
func TestDurableParallelCancelCausedBySibling(t *testing.T) {
	tests := []struct {
		name       string
		completion workflow.Completion
		// 角色：fail 首次失败、之后成功；ok 直接成功；late 启动后阻塞到被取消，再返回结果。
		roles    []string
		wantErr  bool
		wantKept bool // late 的结果是否应被保留
	}{
		{name: "CompleteAll 兄弟失败触发取消", roles: []string{"fail", "late"}, wantErr: true, wantKept: true},
		{name: "CompleteAny 已够数触发取消", completion: workflow.Completion{Mode: workflow.CompleteAny}, roles: []string{"ok", "late"}},
		{name: "CompleteQuorum 已够数触发取消", completion: workflow.Completion{Mode: workflow.CompleteQuorum, N: 2}, roles: []string{"ok", "ok", "late"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			lateStarted := make(chan struct{})
			calls := map[string]int{}
			var mu sync.Mutex
			count := func(name string) int {
				mu.Lock()
				defer mu.Unlock()
				calls[name]++
				return calls[name]
			}
			branches := make([]workflow.Branch[int], len(tc.roles))
			for i, role := range tc.roles {
				name := fmt.Sprintf("%s%d", role, i)
				var run func(context.Context, int) (int, error)
				switch role {
				case "late":
					run = func(ctx context.Context, n int) (int, error) {
						count(name)
						close(lateStarted)
						<-ctx.Done()
						return n + 10, nil
					}
				case "fail":
					run = func(_ context.Context, n int) (int, error) {
						<-lateStarted
						if count(name) == 1 {
							return n, errors.New("sibling failed")
						}
						return n + 1, nil
					}
				default:
					run = func(_ context.Context, n int) (int, error) {
						<-lateStarted
						count(name)
						return n + 1, nil
					}
				}
				branches[i] = workflow.Branch[int]{Name: name, Run: run}
			}
			lateName := branches[len(branches)-1].Name

			var seen []workflow.BranchResult[int]
			g := workflow.NewGraph[int](workflow.Config{MaxConcurrency: len(branches)})
			require.NoError(t, g.AddParallel("fork", workflow.ParallelConfig[int]{
				Branches: branches, Clone: func(n int) int { return n }, Completion: tc.completion,
				Merge: func(ctx context.Context, in int, out []workflow.BranchResult[int]) (int, error) {
					seen = out
					return sumBranches(ctx, in, out)
				},
			}))
			require.NoError(t, g.AddEdge(constants.WorkflowStart, "fork"))
			require.NoError(t, g.AddEdge("fork", constants.WorkflowEnd))
			store := newStore(t)
			run, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: store, Version: "v1"})
			require.NoError(t, err)

			_, err = run.Run(ctx, "r", 10, "")
			if tc.wantErr {
				require.ErrorContains(t, err, "sibling failed")
				require.Contains(t, loadParallel(t, store, "r").Outputs, lateName, "已返回的结果须落盘")

				// 恢复：兄弟分支重跑成功，late 沿用已落盘的结果而不重跑，合并值含它的 20。
				done, err := run.Run(ctx, "r", 999, "")
				require.NoError(t, err)
				require.Equal(t, 31, done.State)
				require.Equal(t, 1, calls[lateName], "已落盘的分支不得重跑")
				return
			}
			require.NoError(t, err)
			require.Len(t, seen, len(branches))
			late := seen[len(seen)-1]
			require.ErrorIs(t, late.Err, workflow.ErrBranchCanceled, "够数后的取消按中止处理")
			require.Zero(t, late.Value, "迟到的结果不入账")
		})
	}
}
