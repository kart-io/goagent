package management

import (
	"context"
	"errors"
	"maps"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func countKind(st reviewStore, kind string) int {
	n := 0
	for k := range st {
		if strings.HasPrefix(k, kind+"/") {
			n++
		}
	}
	return n
}

// finish 是所有终态与等待态的唯一出口：按 outcome、停机、取消请求与运行错误的组合，
// 断言任务、命令、尝试记录与外发投递的最终状态。
func TestWorkerFinishTransitions(t *testing.T) {
	inputWait := WaitPoint{ID: "w1", Kind: "input", Key: "k", Info: []byte(`{}`)}
	approvalWait := WaitPoint{ID: "w2", Kind: "approval", Key: "k", Info: []byte(`{}`)}
	cancelRequested := func(task *Task) { task.CancelRequested = true }
	boom := errors.New("boom")

	cases := []struct {
		name      string
		prepare   func(*Task)
		cmdWait   string
		result    RunResult
		runErr    error
		stopping  bool
		wantState TaskState
		wantErr   string
		wantRecov bool
		wantCmd   string
		wantCmdEK string
		wantOut   int
		wantAppr  int
		wantEpoch int64
	}{
		{name: "完成", result: RunResult{Outcome: "completed", Output: []byte(`"ok"`)}, wantState: Succeeded, wantCmd: "applied", wantOut: 1},
		{name: "已取消", result: RunResult{Outcome: "canceled"}, wantState: Canceled, wantCmd: "applied", wantOut: 1},
		{name: "需人工关注", result: RunResult{Outcome: "attention", ErrorKind: "custom"}, wantState: Attention, wantErr: "custom", wantCmd: "applied"},
		{name: "输入等待", result: RunResult{Outcome: "waiting", Waits: []WaitPoint{inputWait}}, wantState: WaitingInput, wantCmd: "applied", wantEpoch: 1},
		{name: "审批等待创建审批记录", result: RunResult{Outcome: "waiting", Waits: []WaitPoint{approvalWait}}, wantState: WaitingApproval, wantCmd: "applied", wantAppr: 1, wantEpoch: 1},
		{name: "等待但无等待点", result: RunResult{Outcome: "waiting"}, wantState: Attention, wantErr: "unlocated_wait", wantCmd: "applied"},
		{name: "等待期间已请求取消", prepare: cancelRequested, result: RunResult{Outcome: "waiting", Waits: []WaitPoint{inputWait}}, wantState: Canceled, wantCmd: "applied", wantOut: 1},
		{name: "中断且正在停机", result: RunResult{Outcome: "interrupted"}, stopping: true, wantState: Queued, wantRecov: true, wantCmd: "pending"},
		{name: "中断且已请求取消", prepare: cancelRequested, result: RunResult{Outcome: "interrupted"}, wantState: Canceled, wantCmd: "applied", wantOut: 1},
		{name: "中断其他情形", result: RunResult{Outcome: "interrupted"}, wantState: Attention, wantErr: "interrupted", wantCmd: "applied"},
		{name: "停机时 context 取消", runErr: context.Canceled, stopping: true, wantState: Queued, wantRecov: true, wantCmd: "pending"},
		{name: "停机时空结果", stopping: true, runErr: boom, wantState: Queued, wantRecov: true, wantCmd: "pending"},
		{name: "取消请求下 context 取消", prepare: cancelRequested, runErr: context.Canceled, result: RunResult{Outcome: "failed"}, wantState: Canceled, wantCmd: "applied", wantOut: 1},
		{name: "取消请求但错误不是取消", prepare: cancelRequested, runErr: boom, result: RunResult{Outcome: "failed"}, wantState: Failed, wantErr: "execution", wantCmd: "applied", wantOut: 1},
		{name: "停机但已有失败结果", stopping: true, runErr: boom, result: RunResult{Outcome: "failed"}, wantState: Failed, wantErr: "execution", wantCmd: "applied", wantOut: 1},
		{name: "失败保留结果的错误类别", runErr: boom, result: RunResult{Outcome: "failed", ErrorKind: "timeout"}, wantState: Failed, wantErr: "timeout", wantCmd: "applied", wantOut: 1},
		{
			name:      "已终态任务幂等返回",
			prepare:   func(task *Task) { task.State = Succeeded },
			result:    RunResult{Outcome: "failed"},
			wantState: Succeeded, wantCmd: "applying",
		},
		{
			name: "答复被拒绝使命令冲突且纪元不变",
			prepare: func(task *Task) {
				task.State = WaitingInput
				task.WaitEpoch = 5
				task.Waits = []WaitPoint{{ID: "w1", Kind: "input", Epoch: 5}}
			},
			cmdWait:   "w1",
			result:    RunResult{Outcome: "waiting", Waits: []WaitPoint{{ID: "w1", Kind: "input", Key: "k", Rejected: true, Info: []byte(`{}`)}}},
			wantState: WaitingInput, wantCmd: "conflict", wantCmdEK: "validation_rejected", wantEpoch: 5,
		},
		{
			name: "答复被接受后同一等待点换新纪元",
			prepare: func(task *Task) {
				task.State = WaitingInput
				task.WaitEpoch = 5
				task.Waits = []WaitPoint{{ID: "w1", Kind: "input", Epoch: 5}}
			},
			cmdWait:   "w1",
			result:    RunResult{Outcome: "waiting", Waits: []WaitPoint{inputWait}},
			wantState: WaitingInput, wantCmd: "applied", wantEpoch: 6,
		},
		{
			name: "与命令无关的既有等待点保留纪元",
			prepare: func(task *Task) {
				task.State = WaitingInput
				task.WaitEpoch = 5
				task.Waits = []WaitPoint{{ID: "w1", Kind: "input", Epoch: 5}}
			},
			cmdWait:   "other",
			result:    RunResult{Outcome: "waiting", Waits: []WaitPoint{inputWait}},
			wantState: WaitingInput, wantCmd: "applied", wantEpoch: 5,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			w, task, _, cmd, at := setupR(t)
			st := w.s.cfg.Store.(reviewStore)
			stored := task
			if tc.prepare != nil {
				tc.prepare(&stored)
				stored.Revision = task.Revision + 1
				require.NoError(t, update(ctx, st, "tasks", stored, task.Revision))
			}
			cmd.WaitID = tc.cmdWait
			if tc.cmdWait != "" {
				require.NoError(t, update(ctx, st, "commands", cmd, cmd.Revision-0))
				cmd.Revision++
			}
			require.NoError(t, w.finish(ctx, cmd, stored, at, tc.result, tc.runErr, tc.stopping))

			got, err := read[Task](ctx, st, "tasks", "tenant", "task")
			require.NoError(t, err)
			require.Equal(t, tc.wantState, got.State)
			require.Equal(t, tc.wantRecov, got.RecoveryNeeded)
			require.Equal(t, tc.wantErr, got.ErrorKind)
			gotCmd, err := read[Command](ctx, st, "commands", "tenant", "command")
			require.NoError(t, err)
			require.Equal(t, tc.wantCmd, gotCmd.State)
			require.Equal(t, tc.wantCmdEK, gotCmd.ErrorKind)
			require.Equal(t, tc.wantOut, countKind(st, "outbox"), "终态只投递一次")
			require.Equal(t, tc.wantAppr, countKind(st, "approvals"))
			if tc.wantEpoch != 0 {
				require.Len(t, got.Waits, 1)
				require.Equal(t, tc.wantEpoch, got.Waits[0].Epoch)
			}
			gotAt, err := read[Attempt](ctx, st, "attempts", "tenant", "attempt")
			require.NoError(t, err)
			if tc.name == "已终态任务幂等返回" {
				require.Nil(t, gotAt.FinishedAt)
				require.Equal(t, 0, countKind(st, "audit"))
				return
			}
			require.NotNil(t, gotAt.FinishedAt)
			require.Equal(t, string(tc.wantState), gotAt.Outcome)
			require.Equal(t, 1, countKind(st, "audit"))
		})
	}
}

func TestWorkerFinishFencedByOwner(t *testing.T) {
	ctx := context.Background()
	w, task, _, cmd, at := setupR(t)
	st := w.s.cfg.Store.(reviewStore)
	owner, err := read[WorkerOwner](ctx, st, "workers", "__system", "default")
	require.NoError(t, err)
	owner.OwnerID = "other"
	owner.Revision++
	require.NoError(t, update(ctx, st, "workers", owner, owner.Revision-1))
	before := maps.Clone(st)

	err = w.finish(ctx, cmd, task, at, RunResult{Outcome: "completed"}, nil, false)

	require.ErrorIs(t, err, ErrManagementOwner)
	require.Equal(t, before, st, "失去属主后不得改动任何记录")
}
