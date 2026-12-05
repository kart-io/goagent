package durable_test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
)

type approvalDecision struct {
	Approved bool   `json:"approved"`
	Reviewer string `json:"reviewer"`
}

func TestRunStepAndTypedWaitTokenReplay(t *testing.T) {
	t.Parallel()

	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)

	baseCtx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "order-42"), store)
	baseCtx = durable.AllowInterrupt(baseCtx)
	token := durable.WaitToken[approvalDecision]("order.42.approval")

	var step1Calls, step2Calls atomic.Int32
	flow := func(ctx context.Context) (string, error) {
		run := durable.NewRun(ctx)
		total, err := durable.Call(run, "calc-total", map[string]int{"cents": 9900}, func(context.Context) (int, error) {
			step1Calls.Add(1)
			return 9900, nil
		})
		if err != nil {
			return "", err
		}
		decision, err := durable.Await(ctx, token, map[string]int{"total": total}, func(d approvalDecision) error {
			return nil
		})
		if err != nil {
			return "", err
		}
		if err := run.Do("audit", decision.Reviewer, func(context.Context) error {
			step2Calls.Add(1)
			return nil
		}); err != nil {
			return "", err
		}
		if decision.Approved {
			return "approved-by-" + decision.Reviewer, nil
		}
		return "rejected", nil
	}

	// 首次运行：step1 执行并在 Await 处暂停。
	_, err = flow(baseCtx)
	require.Error(t, err)
	require.NotEmpty(t, durable.Waits(err))
	require.EqualValues(t, 1, step1Calls.Load())
	require.EqualValues(t, 0, step2Calls.Load())

	// 注入类型安全的恢复值后重入：step1 回放不再执行，Await 解码为 approvalDecision，step2 执行一次。
	resumeCtx, err := durable.WithResumeValue(baseCtx, "order-42", token, approvalDecision{Approved: true, Reviewer: "alice"})
	require.NoError(t, err)
	res, err := flow(resumeCtx)
	require.NoError(t, err)
	require.Equal(t, "approved-by-alice", res)
	require.EqualValues(t, 1, step1Calls.Load(), "已完成步骤必须回放而不重跑")
	require.EqualValues(t, 1, step2Calls.Load())

	// 再次重入：全流程纯回放，零副作用重跑。
	res, err = flow(resumeCtx)
	require.NoError(t, err)
	require.Equal(t, "approved-by-alice", res)
	require.EqualValues(t, 1, step1Calls.Load())
	require.EqualValues(t, 1, step2Calls.Load())
}
