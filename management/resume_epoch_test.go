package management_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	mg "github.com/kart-io/goagent/management"
	"github.com/kart-io/goagent/management/internal/managementtest"
)

// 运行重入同一等待点（确定性中断 ID 与相同提示得到相同 WaitPoint.ID）后，
// 针对上一轮等待提交的输入命令不得被新一轮等待消费。
func TestStaleResumeCommandNotAppliedToReenteredWait(t *testing.T) {
	ctx := context.Background()
	f := managementtest.NewFixture(t)
	se := f.ReadySession(t)
	var calls atomic.Int32
	point := mg.WaitPoint{ID: "input-wait", Kind: "input", Key: "answer", IntentHash: "input-intent", Info: []byte(`{"提示":"请补充输入"}`)}
	f.Factory.RunFunc = func(_ context.Context, spec mg.RunSpec) (mg.RunResult, error) {
		if calls.Add(1) <= 2 {
			return mg.RunResult{Outcome: "waiting", Waits: []mg.WaitPoint{point}}, nil
		}
		return mg.RunResult{Outcome: "completed", Output: []byte(spec.ResumeInputs[point.Key])}, nil
	}
	task, waiting := twoPendingResumes(t, f, se, point)
	require.Equal(t, map[string]int{"applied": 1, "conflict": 1}, resumeCommandStates(t, f, task.ID), "过期的恢复命令必须判为冲突")
	again := offlineExecutionWaitTask(t, f, task.ID, mg.WaitingInput)
	require.Equal(t, int32(2), calls.Load(), "过期输入不得驱动新的运行")
	require.Len(t, again.Waits, 1)
	require.Equal(t, point.ID, again.Waits[0].ID)
	require.Greater(t, again.Waits[0].Epoch, waiting.Waits[0].Epoch, "重入的等待必须换新纪元")

	// 针对新一轮等待的恢复照常生效。
	_, err := f.Service.ResumeTask(ctx, f.Actor, mg.ResumeTaskRequest{IdempotencyKey: "新一轮回答", TaskID: task.ID, ExpectedRevision: again.Revision, WaitID: point.ID, Input: []byte(`"新一轮回答"`)})
	require.NoError(t, err)
	got := offlineExecutionWaitTask(t, f, task.ID, mg.Succeeded)
	require.JSONEq(t, `"新一轮回答"`, string(got.Result))
	require.Equal(t, int32(3), calls.Load())
}

// 回答被校验拒绝时等待仍是同一轮，另一条针对该轮的待处理回答照常应用。
func TestPendingResumeAppliesAfterRejectedAnswer(t *testing.T) {
	f := managementtest.NewFixture(t)
	se := f.ReadySession(t)
	var calls atomic.Int32
	point := mg.WaitPoint{ID: "input-wait", Kind: "input", Key: "answer", IntentHash: "input-intent", Info: []byte(`{"提示":"请补充输入"}`)}
	f.Factory.RunFunc = func(_ context.Context, spec mg.RunSpec) (mg.RunResult, error) {
		switch calls.Add(1) {
		case 1:
			return mg.RunResult{Outcome: "waiting", Waits: []mg.WaitPoint{point}}, nil
		case 2:
			rejected := point
			rejected.Rejected, rejected.Reason = true, "格式不对"
			return mg.RunResult{Outcome: "waiting", Waits: []mg.WaitPoint{rejected}}, nil
		}
		return mg.RunResult{Outcome: "completed", Output: []byte(spec.ResumeInputs[point.Key])}, nil
	}
	task, waiting := twoPendingResumes(t, f, se, point)
	got := offlineExecutionWaitTask(t, f, task.ID, mg.Succeeded)
	require.Equal(t, int32(3), calls.Load())
	require.Equal(t, map[string]int{"applied": 1, "conflict": 1}, resumeCommandStates(t, f, task.ID))
	require.NotEmpty(t, got.Result)
	require.Equal(t, int64(1), waiting.Waits[0].Epoch)
}

// twoPendingResumes 先让任务停在等待输入并停止工作器，再提交两条针对同一轮等待的恢复命令，
// 最后启动工作器并等两条命令都处理完。
func twoPendingResumes(t *testing.T, f *managementtest.Fixture, se mg.Session, point mg.WaitPoint) (mg.Task, mg.Task) {
	t.Helper()
	ctx := context.Background()
	task := offlineExecutionSubmit(t, f, se, "两条待处理恢复")
	w := mg.NewWorker(f.Service)
	wctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- w.Run(wctx) }()
	waiting := offlineExecutionWaitTask(t, f, task.ID, mg.WaitingInput)
	cancel()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("工作器未及时退出")
	}
	require.Equal(t, int64(1), waiting.Waits[0].Epoch)
	for _, key := range []string{"第一次回答", "第二次回答"} {
		_, err := f.Service.ResumeTask(ctx, f.Actor, mg.ResumeTaskRequest{IdempotencyKey: key, TaskID: task.ID, ExpectedRevision: waiting.Revision, WaitID: point.ID, Input: []byte(`"` + key + `"`)})
		require.NoError(t, err)
	}
	f.StartWorker(t)
	require.Eventually(t, func() bool { return resumeCommandStates(t, f, task.ID)["pending"] == 0 }, 5*time.Second, 5*time.Millisecond, "恢复命令应全部处理完")
	return task, waiting
}

func resumeCommandStates(t *testing.T, f *managementtest.Fixture, taskID string) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, doc := range offlineExecutionDocuments(t, f, "commands", mg.Query{TaskID: taskID}) {
		var cmd mg.Command
		require.NoError(t, json.Unmarshal(doc.Data, &cmd))
		if cmd.Kind == "resume" {
			out[cmd.State]++
		}
	}
	return out
}
