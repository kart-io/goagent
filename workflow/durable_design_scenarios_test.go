package workflow_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/workflow"
)

// 调用方取消后已落定的分支保留结果；恢复时放宽 Completion 默认被拒绝，
// 宿主以 MigrationCompatible 规则明确放行后，未启动的分支不会再跑。
func TestDurableParallelRelaxedCompletionNeedsMigrationRule(t *testing.T) {
	store := newStore(t)
	calls := map[string]int{}
	callerCtx, cancel := context.WithCancel(context.Background())
	defer cancel()

	build := func(c workflow.Completion, opts ...workflow.DurableOption[int]) *workflow.DurableGraph[int] {
		g := workflow.NewGraph[int](workflow.Config{MaxConcurrency: 1})
		require.NoError(t, g.AddParallel("fork", workflow.ParallelConfig[int]{
			Branches: []workflow.Branch[int]{
				{Name: "a", Run: func(_ context.Context, n int) (int, error) { calls["a"]++; return n + 1, nil }},
				{Name: "b", Run: func(ctx context.Context, n int) (int, error) {
					calls["b"]++
					cancel()
					return 0, ctx.Err()
				}},
				{Name: "c", Run: func(_ context.Context, n int) (int, error) { calls["c"]++; return n + 3, nil }},
			},
			Clone: func(n int) int { return n }, Merge: sumBranches, Completion: c,
		}))
		require.NoError(t, g.AddEdge(constants.WorkflowStart, "fork"))
		require.NoError(t, g.AddEdge("fork", constants.WorkflowEnd))
		run, err := g.CompileDurable(context.Background(), workflow.DurableConfig{Store: store, Version: "v1"}, opts...)
		require.NoError(t, err)
		return run
	}

	_, err := build(workflow.Completion{}).Run(callerCtx, "relax", 10, "")
	require.Error(t, err, "分支 b 取消调用方后本次运行必须中断")
	require.Equal(t, map[string]int{"a": 1, "b": 1}, calls, "c 尚未启动")

	old, err := store.Load(context.Background(), "relax")
	require.NoError(t, err)

	_, err = build(workflow.Completion{Mode: workflow.CompleteAny}).Run(context.Background(), "relax", 999, "")
	require.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(err), "未声明迁移规则时拒绝旧检查点")
	require.Equal(t, map[string]int{"a": 1, "b": 1}, calls)

	allow := workflow.WithMigrationPolicy(workflow.MigrationPolicy[int]{Rules: []workflow.MigrationRule[int]{
		{FromVersion: "v1", FromPlan: old.Plan, Kind: workflow.MigrationCompatible},
	}})
	done, err := build(workflow.Completion{Mode: workflow.CompleteAny}, allow).Run(context.Background(), "relax", 999, "")
	require.NoError(t, err)
	require.True(t, done.Done)
	require.Equal(t, 11, done.State, "只有 a 的已保存结果参与合并")
	require.Equal(t, map[string]int{"a": 1, "b": 1}, calls, "放宽策略后 b、c 都不再执行")
}

// 记录每次写入的快照 Data 体积，用来观察并行节点的写放大。
type sizeRecordingStore struct {
	durable.Store
	mu    sync.Mutex
	sizes []int
}

func (s *sizeRecordingStore) Save(ctx context.Context, id string, snap *durable.Snapshot) error {
	s.record(snap)
	return s.Store.Save(ctx, id, snap)
}

func (s *sizeRecordingStore) SaveAll(ctx context.Context, writes ...durable.Write) error {
	for _, w := range writes {
		s.record(w.Snapshot)
	}
	return s.Store.SaveAll(ctx, writes...)
}

func (s *sizeRecordingStore) record(snap *durable.Snapshot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sizes = append(s.sizes, len(snap.Data))
}

// 每个分支落定都会整体重写父快照，其中包含此前所有分支的完整输出，总写入量随分支数二次增长。
func TestDurableParallelSaveBytesGrowQuadratically(t *testing.T) {
	const branches, payload = 8, 4096
	rec := &sizeRecordingStore{Store: newStore(t)}

	g := workflow.NewGraph[string](workflow.Config{MaxConcurrency: 1})
	bs := make([]workflow.Branch[string], branches)
	for i := range bs {
		name := string(rune('a' + i))
		bs[i] = workflow.Branch[string]{Name: name, Run: func(context.Context, string) (string, error) {
			return strings.Repeat(name, payload), nil
		}}
	}
	require.NoError(t, g.AddParallel("fork", workflow.ParallelConfig[string]{
		Branches: bs,
		Clone:    func(s string) string { return s },
		Merge:    func(context.Context, string, []workflow.BranchResult[string]) (string, error) { return "ok", nil },
	}))
	require.NoError(t, g.AddEdge(constants.WorkflowStart, "fork"))
	require.NoError(t, g.AddEdge("fork", constants.WorkflowEnd))
	run, err := g.CompileDurable(context.Background(), workflow.DurableConfig{Store: rec, Version: "v1"})
	require.NoError(t, err)

	_, err = run.Run(context.Background(), "amplify", "seed", "")
	require.NoError(t, err)

	total, largest := 0, 0
	for _, n := range rec.sizes {
		total += n
		largest = max(largest, n)
	}
	require.GreaterOrEqual(t, largest, branches*payload, "末个分支落定时快照应含全部分支输出")
	// 若只增量写入，总量约为 branches*payload；整体重写约为 branches*(branches+1)/2*payload。
	require.Greater(t, total, (branches*(branches+1)/2)*payload,
		"总写入量 %d 字节，分支数 %d、单分支输出 %d 字节", total, branches, payload)
}

// 迁移的 TransformState panic 要转成错误，且存储里的检查点保持旧版本。
func TestDurableGraphMigrationTransformPanicKeepsCheckpoint(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	g := oneNode(t, func(_ context.Context, n int) (int, error) { return n + 1, nil })

	dV1, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: store, Version: "v1", ApprovalNodes: []string{"effect"}})
	require.NoError(t, err)
	_, err = dV1.Run(ctx, "panic-run", 1, "")
	require.ErrorIs(t, err, durable.ErrApprovalRequired)

	dV2, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: store, Version: "v2", ApprovalNodes: []string{"effect"}},
		workflow.WithMigrationPolicy(workflow.MigrationPolicy[int]{Rules: []workflow.MigrationRule[int]{{
			FromVersion: "v1", Kind: workflow.MigrationCompatible,
			TransformState: func(context.Context, json.RawMessage) (int, error) { panic("状态升级函数崩溃") },
		}}}))
	require.NoError(t, err)

	require.NotPanics(t, func() {
		_, err = dV2.Run(ctx, "panic-run", 0, "")
	})
	require.Error(t, err)
	cp, err := store.Load(ctx, "panic-run")
	require.NoError(t, err)
	require.Equal(t, "v1", cp.Version, "迁移失败不得改写存储")
}

// 只读 Snapshot 每次都重新迁移且不写盘；Run 落盘后不再变换。TransformState 因此必须是纯函数。
func TestDurableGraphMigrationSnapshotRepeatsTransformUntilRunPersists(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	g := oneNode(t, func(_ context.Context, n int) (int, error) { return n + 1, nil })

	dV1, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: store, Version: "v1", ApprovalNodes: []string{"effect"}})
	require.NoError(t, err)
	_, err = dV1.Run(ctx, "pure-run", 1, "")
	require.ErrorIs(t, err, durable.ErrApprovalRequired)

	transforms := 0
	dV2, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: store, Version: "v2", ApprovalNodes: []string{"effect"}},
		workflow.WithMigrationPolicy(workflow.MigrationPolicy[int]{Rules: []workflow.MigrationRule[int]{{
			FromVersion: "v1", Kind: workflow.MigrationCompatible,
			TransformState: func(_ context.Context, raw json.RawMessage) (int, error) {
				transforms++
				var n int
				return n, json.Unmarshal(raw, &n)
			},
		}}}))
	require.NoError(t, err)

	for range 2 {
		_, err = dV2.Snapshot(ctx, "pure-run")
		require.NoError(t, err)
	}
	require.Equal(t, 2, transforms, "只读路径每次都重新迁移")
	cp, err := store.Load(ctx, "pure-run")
	require.NoError(t, err)
	require.Equal(t, "v1", cp.Version, "只读路径不写盘")

	_, err = dV2.Run(ctx, "pure-run", 0, "")
	require.ErrorIs(t, err, durable.ErrApprovalRequired)
	require.Equal(t, 3, transforms)
	cp, err = store.Load(ctx, "pure-run")
	require.NoError(t, err)
	require.Equal(t, "v2", cp.Version, "Run 落盘迁移结果")

	_, err = dV2.Snapshot(ctx, "pure-run")
	require.NoError(t, err)
	require.Equal(t, 3, transforms, "已迁移后不再变换")
}

// 并行节点在一轮失败后挂起（节点内，cp.Key 非空）。
func parallelFailedAttempt(t *testing.T, store durable.Store, calls map[string]int) {
	t.Helper()
	g := workflow.NewGraph[int](workflow.Config{MaxConcurrency: 1})
	require.NoError(t, g.AddParallel("fork", workflow.ParallelConfig[int]{
		Branches: []workflow.Branch[int]{
			{Name: "a", Run: func(_ context.Context, n int) (int, error) { calls["a"]++; return n + 1, nil }},
			{Name: "b", Run: func(_ context.Context, n int) (int, error) { calls["b"]++; return n, errors.New("b unavailable") }},
		},
		Clone: func(n int) int { return n }, Merge: sumBranches,
		Completion: workflow.Completion{OnBranchError: workflow.BranchIsolate},
	}))
	require.NoError(t, g.AddEdge(constants.WorkflowStart, "fork"))
	require.NoError(t, g.AddEdge("fork", constants.WorkflowEnd))
	run, err := g.CompileDurable(context.Background(), workflow.DurableConfig{Store: store, Version: "v1"})
	require.NoError(t, err)
	_, err = run.Run(context.Background(), "par-mig", 10, "")
	require.ErrorContains(t, err, "b unavailable")
}

func parallelV2(t *testing.T, store durable.Store, calls map[string]int, kind workflow.MigrationKind) *workflow.DurableGraph[int] {
	t.Helper()
	g := workflow.NewGraph[int](workflow.Config{MaxConcurrency: 1})
	require.NoError(t, g.AddParallel("fork", workflow.ParallelConfig[int]{
		Branches: []workflow.Branch[int]{
			{Name: "a", Run: func(_ context.Context, n int) (int, error) { calls["a"]++; return n + 1, nil }},
			{Name: "b", Run: func(_ context.Context, n int) (int, error) { calls["b"]++; return n + 2, nil }},
		},
		Clone: func(n int) int { return n }, Merge: sumBranches,
		Completion: workflow.Completion{OnBranchError: workflow.BranchIsolate},
	}))
	require.NoError(t, g.AddEdge(constants.WorkflowStart, "fork"))
	require.NoError(t, g.AddEdge("fork", constants.WorkflowEnd))
	run, err := g.CompileDurable(context.Background(), workflow.DurableConfig{Store: store, Version: "v2"},
		workflow.WithMigrationPolicy(workflow.MigrationPolicy[int]{Rules: []workflow.MigrationRule[int]{{
			FromVersion: "v1", Kind: kind,
			TransformState: func(_ context.Context, raw json.RawMessage) (int, error) {
				var n int
				if err := json.Unmarshal(raw, &n); err != nil {
					return 0, err
				}
				return n * 10, nil
			},
		}}}))
	require.NoError(t, err)
	return run
}

// compatible 迁移会把并行检查点里每个分支的 Inputs 与 Outputs 都过一遍 TransformState：
// 已成功的 a 不重跑但其输出被升级，失败的 b 以升级后的输入重跑。
func TestDurableGraphMigrationCompatibleTransformsParallelCheckpoint(t *testing.T) {
	store := newStore(t)
	calls := map[string]int{}
	parallelFailedAttempt(t, store, calls)
	require.Equal(t, map[string]int{"a": 1, "b": 1}, calls)

	done, err := parallelV2(t, store, calls, workflow.MigrationCompatible).Run(context.Background(), "par-mig", 0, "")
	require.NoError(t, err)
	require.True(t, done.Done)
	// a 的输出 11 升级为 110；b 的输入 10 升级为 100，重跑得 102。
	require.Equal(t, 110+102, done.State)
	require.Equal(t, map[string]int{"a": 1, "b": 2}, calls, "a 不得重跑")
}

// breaking 迁移拒绝节点内挂起的并行检查点，存储保持旧版本。
func TestDurableGraphMigrationBreakingRefusesParallelCheckpoint(t *testing.T) {
	store := newStore(t)
	calls := map[string]int{}
	parallelFailedAttempt(t, store, calls)

	_, err := parallelV2(t, store, calls, workflow.MigrationBreaking).Run(context.Background(), "par-mig", 0, "")
	require.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(err))
	require.Equal(t, map[string]int{"a": 1, "b": 1}, calls, "拒绝时不得执行任何分支")
	cp, err := store.Load(context.Background(), "par-mig")
	require.NoError(t, err)
	require.Equal(t, "v1", cp.Version)
}

func planOf(t *testing.T, c workflow.Completion) string {
	t.Helper()
	ctx := context.Background()
	store := newStore(t)
	g := workflow.NewGraph[int](workflow.Config{MaxConcurrency: 1})
	require.NoError(t, g.AddParallel("fork", workflow.ParallelConfig[int]{
		Branches: []workflow.Branch[int]{
			{Name: "a", Run: func(_ context.Context, n int) (int, error) { return n, nil }},
			{Name: "b", Run: func(_ context.Context, n int) (int, error) { return n, nil }},
		},
		Clone: func(n int) int { return n }, Merge: sumBranches, Completion: c,
	}))
	require.NoError(t, g.AddEdge(constants.WorkflowStart, "fork"))
	require.NoError(t, g.AddEdge("fork", constants.WorkflowEnd))
	run, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: store, Version: "v1", ApprovalNodes: []string{"fork"}})
	require.NoError(t, err)
	_, err = run.Run(ctx, "plan", 1, "")
	require.ErrorIs(t, err, durable.ErrApprovalRequired)
	cp, err := store.Load(ctx, "plan")
	require.NoError(t, err)
	return cp.Plan
}

// 零值 Completion 不改变计划摘要，引入该字段前保存的检查点仍可恢复；任何非零策略都会改变摘要。
func TestDurablePlanCoversNonZeroCompletionOnly(t *testing.T) {
	// 取自改动前（HEAD）的实现对同一图的计算结果。
	const legacyDefaultPlan = "2531dca3777c0b13907fbd6efc6cd6aa22dd3e88fa63d00c57c4ec02e4b2c499"
	zero := planOf(t, workflow.Completion{})
	require.Equal(t, legacyDefaultPlan, zero, "默认策略的计划摘要必须与引入 Completion 前一致")

	seen := map[string]string{"zero": zero}
	for name, c := range map[string]workflow.Completion{
		"any":         {Mode: workflow.CompleteAny},
		"quorum":      {Mode: workflow.CompleteQuorum, N: 1},
		"isolate":     {OnBranchError: workflow.BranchIsolate},
		"any+isolate": {Mode: workflow.CompleteAny, OnBranchError: workflow.BranchIsolate},
		"quorum2+iso": {Mode: workflow.CompleteQuorum, N: 2, OnBranchError: workflow.BranchIsolate},
	} {
		plan := planOf(t, c)
		for other, p := range seen {
			require.NotEqual(t, p, plan, "%s 与 %s 的计划摘要不应相同", name, other)
		}
		require.Equal(t, plan, planOf(t, c), "同一策略的摘要必须稳定")
		seen[name] = plan
	}
}
