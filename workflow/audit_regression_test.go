package workflow_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/durable"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/workflow"
)

// 兼容迁移必须把并行分支已记录的输入与输出一并转换，否则续跑的合并会混入旧版本的载荷。
func TestDurableGraphCompatibleMigrationConvertsParallelPayloads(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	failSecond := true
	branches := []workflow.Branch[int]{
		{Name: "first", Run: func(_ context.Context, n int) (int, error) { return n + 1, nil }},
		{Name: "second", Run: func(_ context.Context, n int) (int, error) {
			if failSecond {
				return n, errors.New("branch unavailable")
			}
			return n + 2, nil
		}},
	}
	g := parallelGraph(t, 1, branches, sumBranches)

	dV1, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: store, Version: "v1", ApprovalNodes: []string{"fork"}})
	require.NoError(t, err)
	wait, err := dV1.Run(ctx, "run-parallel", 10, "")
	require.ErrorIs(t, err, durable.ErrApprovalRequired)
	_, err = dV1.Run(ctx, "run-parallel", 0, wait.Key)
	require.ErrorContains(t, err, "branch unavailable")

	failSecond = false
	// v1 的数值单位为 1，v2 改为 100：已记录的分支输入输出必须同步换算。
	dV2, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: store, Version: "v2", ApprovalNodes: []string{"fork"}},
		workflow.WithMigrationPolicy(workflow.MigrationPolicy[int]{Rules: []workflow.MigrationRule[int]{{
			FromVersion: "v1",
			Kind:        workflow.MigrationCompatible,
			TransformState: func(_ context.Context, raw json.RawMessage) (int, error) {
				var n int
				if err := json.Unmarshal(raw, &n); err != nil {
					return 0, err
				}
				return n * 100, nil
			},
		}}}))
	require.NoError(t, err)

	done, err := dV2.Run(ctx, "run-parallel", 0, "")
	require.NoError(t, err)
	require.True(t, done.Done)
	// first 的输出 11 换算为 1100；second 以换算后的输入 1000 执行得 1002。
	require.Equal(t, 1100+1002, done.State)
}

// 存储返回 (nil, nil) 表示没有检查点时，不能让运行与快照因空指针崩溃。
type nilCheckpointStore struct{ durable.Store }

func (nilCheckpointStore) Load(context.Context, string) (*durable.Snapshot, error) { return nil, nil }

func TestDurableGraphNilCheckpointReturnsError(t *testing.T) {
	ctx := context.Background()
	g := oneNode(t, func(_ context.Context, n int) (int, error) { return n + 1, nil })
	migration := workflow.WithMigrationPolicy(workflow.MigrationPolicy[int]{Rules: []workflow.MigrationRule[int]{
		{FromVersion: "v1", Kind: workflow.MigrationCompatible},
	}})
	run, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: nilCheckpointStore{newStore(t)}, Version: "v2"}, migration)
	require.NoError(t, err)

	cases := []struct {
		name string
		call func() error
	}{
		{"Run", func() error { _, err := run.Run(ctx, "run-nil", 1, ""); return err }},
		{"Snapshot", func() error { _, err := run.Snapshot(ctx, "run-nil"); return err }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var err error
			require.NotPanics(t, func() { err = tc.call() })
			require.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(err))
		})
	}
}
