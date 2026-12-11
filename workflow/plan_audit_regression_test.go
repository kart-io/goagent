package workflow

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/state"
	"github.com/kart-io/goagent/interfaces"
)

// 其他步骤的独立复核改变了无关步骤状态，不能让已中断的 replan 因意图变化而无法续跑。
func TestPlanExecutorReplanResumesAfterUnrelatedStepReview(t *testing.T) {
	store := newPlanStore(t)
	base := durable.WithJournal(durable.WithExecutionKey(context.Background(), "run-replan-intent"), store)
	steps := []state.PlanStep{{ID: "r"}, {ID: "a"}, {ID: "c", DependsOn: []string{"a"}}}
	s := newScripted()
	s.fail["a"] = errors.New("失败")

	cancelCtx, cancel := context.WithCancel(base)
	calls := 0
	replanner := func(c context.Context, f StepFailure, _ []state.PlanStep) ([]state.PlanStep, error) {
		calls++
		if calls == 1 {
			cancel()
			return nil, c.Err()
		}
		return []state.PlanStep{{ID: "a2"}, {ID: "c", DependsOn: []string{"a2"}}}, nil
	}
	e, err := NewPlanExecutor(PlanConfig{
		Executor:   s,
		Probe:      probeStatus(map[string]interfaces.AcceptanceStatus{"r": interfaces.AcceptanceFailed}),
		MaxReplans: 1,
		Replanner:  replanner,
		Policy:     durable.OperationPolicy{MaxAttempts: 2, RetryInterrupted: true},
	}, steps)
	require.NoError(t, err)
	_, err = e.Run(cancelCtx)
	require.ErrorIs(t, err, context.Canceled)

	require.NoError(t, e.Review(base, "r", state.ReviewRecord{Reviewer: "ops", Conclusion: "确认", EvidenceRefs: []string{"t://1"}, Next: state.StepCompleted}))

	res, err := e.Run(base)
	require.NoError(t, err, "无关步骤状态变化不应使重规划意图失配")
	require.Equal(t, 1, res.Replans)
	require.Equal(t, 2, calls)
	require.Equal(t, 1, s.count("a2"))
}
