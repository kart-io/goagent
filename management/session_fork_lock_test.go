package management_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	mg "github.com/kart-io/goagent/management"

	"github.com/kart-io/goagent/core/session"
)

// 源会话正在执行长任务时，分叉命令的重试不得等待执行锁：否则取消送不到运行中的任务，其他会话也无法准备。
func TestForkRetryDoesNotStallWorker(t *testing.T) {
	ctx := context.Background()
	logs := &flakySessions{MemoryStore: session.NewMemoryStore()}
	f := applyRetryFixture(t, logs, nil)
	f.Sessions = logs.MemoryStore
	se := forkableSession(t, f, logs)
	started := make(chan struct{})
	f.Factory.RunFunc = func(ctx context.Context, _ mg.RunSpec) (mg.RunResult, error) {
		close(started)
		<-ctx.Done()
		return mg.RunResult{}, ctx.Err()
	}
	fork, err := f.Service.ForkSession(ctx, f.Actor, mg.ForkSessionRequest{IdempotencyKey: "fork", SessionID: se.ID, ExpectedRevision: se.Revision})
	require.NoError(t, err)
	task := offlineExecutionSubmit(t, f, se, "长任务")
	logs.logID.Store(se.LogID)
	logs.failures.Store(1) // 首次分叉时读日志失败一次，重试时长任务已经持锁
	f.StartWorker(t)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("长任务未启动")
	}
	time.Sleep(100 * time.Millisecond) // 超过 BuildRetryDelay，分叉命令已重试
	cur, err := f.Service.GetTask(ctx, f.Actor, task.ID)
	require.NoError(t, err)
	other, err := f.Service.CreateSession(ctx, f.Actor, mg.CreateSessionRequest{IdempotencyKey: "other", AgentID: se.AgentID})
	require.NoError(t, err)
	ready := func(id string) func() bool {
		return func() bool {
			got, err := f.Service.GetSession(ctx, f.Actor, id)
			return err == nil && got.Status == "ready"
		}
	}
	require.Eventually(t, ready(other.ID), 3*time.Second, 10*time.Millisecond, "无关会话应完成准备")
	_, err = f.Service.CancelTask(ctx, f.Actor, mg.CancelTaskRequest{IdempotencyKey: "cancel", TaskID: task.ID, ExpectedRevision: cur.Revision})
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		got, err := f.Service.GetTask(ctx, f.Actor, task.ID)
		return err == nil && got.State == mg.Canceled
	}, 3*time.Second, 10*time.Millisecond, "取消应送达运行中的任务")
	require.Eventually(t, ready(fork.ID), 5*time.Second, 10*time.Millisecond, "源会话空闲后分叉应完成")
}

// 其他进程残留的租约占住源会话时，取锁限时返回，worker 继续处理其他命令；租约释放后分叉完成。
func TestForkLockWaitIsBounded(t *testing.T) {
	ctx := context.Background()
	logs := &flakySessions{MemoryStore: session.NewMemoryStore()}
	f := applyRetryFixture(t, logs, nil)
	f.Sessions = logs.MemoryStore
	se := forkableSession(t, f, logs)
	_, unlock, err := logs.Lock(ctx, se.LogID, "management/execution")
	require.NoError(t, err)
	defer func() { _ = unlock() }()
	fork, err := f.Service.ForkSession(ctx, f.Actor, mg.ForkSessionRequest{IdempotencyKey: "fork", SessionID: se.ID, ExpectedRevision: se.Revision})
	require.NoError(t, err)
	f.StartWorker(t)
	time.Sleep(100 * time.Millisecond)
	other, err := f.Service.CreateSession(ctx, f.Actor, mg.CreateSessionRequest{IdempotencyKey: "other", AgentID: se.AgentID})
	require.NoError(t, err)
	status := func(id string) string {
		got, err := f.Service.GetSession(ctx, f.Actor, id)
		require.NoError(t, err)
		return got.Status
	}
	require.Eventually(t, func() bool { return status(other.ID) == "ready" }, sessionLockWait, 10*time.Millisecond, "取锁超时后应处理其他会话")
	require.Equal(t, "preparing", status(fork.ID), "锁被占用不得让分叉失败")
	require.NoError(t, unlock())
	require.Eventually(t, func() bool { return status(fork.ID) == "ready" }, sessionLockWait, 10*time.Millisecond, "租约释放后分叉应完成")
}
