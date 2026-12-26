package durable

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
)

// 计划摘要只覆盖版本、步骤名与审批标志，不覆盖步骤函数体：
// 函数改了而不升 Version，旧检查点照常恢复，已完成的步骤不会重跑，沿用的是旧输出。
// 步骤名或审批标志改变则被拒绝。本测试固定这条边界，提醒发布流程必须在改步骤逻辑时升版本。
func TestRunnerPlanDoesNotCoverStepBodies(t *testing.T) {
	ctx := context.Background()
	store, err := NewFileStore(t.TempDir())
	require.NoError(t, err)

	prepareCalls := 0
	steps := func(prepareOut string, effectCalls *int) []Step {
		return []Step{
			{Name: "prepare", Run: func(context.Context, StepInput) (json.RawMessage, error) {
				prepareCalls++
				return json.RawMessage(prepareOut), nil
			}},
			{Name: "effect", RequireApproval: true, Run: func(_ context.Context, in StepInput) (json.RawMessage, error) {
				*effectCalls++
				return in.Data, nil
			}},
		}
	}

	effectCalls := 0
	first := &Runner{Store: store, Version: "v1", Steps: steps(`"旧逻辑输出"`, &effectCalls)}
	snap, err := first.Run(ctx, "plan-scope", nil, "")
	require.ErrorIs(t, err, ErrApprovalRequired)
	require.Equal(t, 1, prepareCalls)

	t.Run("函数体变化不被发现", func(t *testing.T) {
		second := &Runner{Store: store, Version: "v1", Steps: steps(`"新逻辑输出"`, &effectCalls)}
		done, err := second.Run(ctx, "plan-scope", nil, snap.Key)
		require.NoError(t, err)
		require.Equal(t, 1, prepareCalls, "prepare 已完成，新函数体不会执行")
		require.JSONEq(t, `"旧逻辑输出"`, string(done.Data), "沿用旧输出，而不是新函数体的结果")
		require.Equal(t, 1, effectCalls)
	})

	t.Run("步骤名变化被拒绝", func(t *testing.T) {
		store2, err := NewFileStore(t.TempDir())
		require.NoError(t, err)
		calls := 0
		a := &Runner{Store: store2, Version: "v1", Steps: steps(`"x"`, &calls)}
		snap2, err := a.Run(ctx, "plan-scope", nil, "")
		require.ErrorIs(t, err, ErrApprovalRequired)

		renamed := steps(`"x"`, &calls)
		renamed[1].Name = "effect2"
		_, err = (&Runner{Store: store2, Version: "v1", Steps: renamed}).Run(ctx, "plan-scope", nil, snap2.Key)
		require.ErrorContains(t, err, "does not match this versioned plan")
	})

	t.Run("审批标志变化被拒绝", func(t *testing.T) {
		store3, err := NewFileStore(t.TempDir())
		require.NoError(t, err)
		calls := 0
		a := &Runner{Store: store3, Version: "v1", Steps: steps(`"x"`, &calls)}
		snap3, err := a.Run(ctx, "plan-scope", nil, "")
		require.ErrorIs(t, err, ErrApprovalRequired)

		relaxed := steps(`"x"`, &calls)
		relaxed[1].RequireApproval = false
		_, err = (&Runner{Store: store3, Version: "v1", Steps: relaxed}).Run(ctx, "plan-scope", nil, snap3.Key)
		require.ErrorContains(t, err, "does not match this versioned plan")
	})
}
