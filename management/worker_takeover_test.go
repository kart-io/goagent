package management_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/session"
	mg "github.com/kart-io/goagent/management"
	mt "github.com/kart-io/goagent/management/internal/managementtest"
)

// crashStore 在 dead 之后拒绝事务，模拟进程崩溃：槽位来不及释放。
type crashStore struct {
	mg.Store
	dead atomic.Bool
}

func (s *crashStore) WithinTx(ctx context.Context, fn func(mg.Tx) error) error {
	if s.dead.Load() {
		return errors.New("进程已退出")
	}
	return s.Store.WithinTx(ctx, fn)
}

// lockCounter 统计执行锁的请求次数，用于确认备机已尝试执行同一会话。
type lockCounter struct {
	*session.MemoryStore
	execution atomic.Int32
}

func (s *lockCounter) Lock(ctx context.Context, id, name string) (context.Context, func() error, error) {
	if strings.HasSuffix(name, "management/execution") {
		s.execution.Add(1)
	}
	return s.MemoryStore.Lock(ctx, id, name)
}

// recoverSlot 按 README“主备接管”的步骤读取属主并回收槽位。
func recoverSlot(t *testing.T, s *mg.Service, st mg.Store, actor mg.Actor) {
	t.Helper()
	doc, err := st.Get(t.Context(), "workers", "__system", "default")
	require.NoError(t, err)
	var owner mg.WorkerOwner
	require.NoError(t, json.Unmarshal(doc.Data, &owner))
	require.NoError(t, s.RecoverWorkerSlot(t.Context(), actor, owner.OwnerID, owner.Generation, "主机已确认停止"))
}

func runWorker(ctx context.Context, s *mg.Service) <-chan error {
	done := make(chan error, 1)
	go func() { done <- mg.NewWorker(s).Run(ctx) }()
	return done
}

// 主机存活时备机不能启动；主机崩溃并经宿主确认后，备机回收槽位并把中断的任务跑完。
func TestStandbyTakesOverCrashedWorker(t *testing.T) {
	f := mt.NewFixture(t)
	se := f.ReadySession(t)
	started := make(chan struct{})
	var runs atomic.Int32
	f.Factory.RunFunc = func(ctx context.Context, _ mg.RunSpec) (mg.RunResult, error) {
		if runs.Add(1) == 1 {
			close(started)
			<-ctx.Done()
			return mg.RunResult{}, ctx.Err()
		}
		return mg.RunResult{Outcome: "completed", Output: []byte(`{"答复":"退款已受理"}`)}, nil
	}
	st := &crashStore{Store: f.Store}
	cfg := f.Config()
	cfg.Store = st
	primary, err := mg.New(cfg)
	require.NoError(t, err)
	cfg = f.Config()
	cfg.ConfirmWorkerStopped = func(context.Context, string, int64) error { return nil }
	standby, err := mg.New(cfg)
	require.NoError(t, err)
	task, err := submit(t, f, se, "退款进度", nil)
	require.NoError(t, err)

	primaryCtx, crash := context.WithCancel(t.Context())
	defer crash()
	primaryDone := runWorker(primaryCtx, primary)
	<-started
	require.ErrorIs(t, mg.NewWorker(standby).Run(t.Context()), mg.ErrManagementOwner, "主机存活时备机不能认领")

	st.dead.Store(true)
	crash()
	<-primaryDone
	require.ErrorIs(t, mg.NewWorker(standby).Run(t.Context()), mg.ErrManagementOwner, "崩溃不会自动释放槽位")

	recoverSlot(t, standby, f.Store, f.Actor)
	standbyCtx, stop := context.WithCancel(t.Context())
	defer stop()
	standbyDone := runWorker(standbyCtx, standby)
	offlineExecutionWaitTask(t, f, task.ID, mg.Succeeded)
	require.EqualValues(t, 2, runs.Load())
	stop()
	require.NoError(t, <-standbyDone)
}

// 误判主机已停止而回收：会话执行锁仍由旧进程持有，任务不会被执行两次，旧进程随后退出。
func TestFalseTakeoverDoesNotRunTaskTwice(t *testing.T) {
	f := mt.NewFixture(t)
	se := f.ReadySession(t)
	started, release := make(chan struct{}), make(chan struct{})
	var runs atomic.Int32
	f.Factory.RunFunc = func(context.Context, mg.RunSpec) (mg.RunResult, error) {
		if runs.Add(1) == 1 {
			close(started)
			<-release // 忽略取消，仍在等待外部操作
		}
		return mg.RunResult{Outcome: "completed", Output: []byte(`{"答复":"退款已受理"}`)}, nil
	}
	cfg := f.Config()
	sessions := &lockCounter{MemoryStore: f.Sessions}
	cfg.Sessions = sessions
	cfg.ConfirmWorkerStopped = func(context.Context, string, int64) error { return nil }
	s, err := mg.New(cfg)
	require.NoError(t, err)
	task, err := submit(t, f, se, "退款进度", nil)
	require.NoError(t, err)

	oldDone := runWorker(t.Context(), s)
	<-started
	before := sessions.execution.Load()
	recoverSlot(t, s, f.Store, f.Actor)
	newCtx, stop := context.WithCancel(t.Context())
	defer stop()
	newDone := runWorker(newCtx, s)
	require.Eventually(t, func() bool { return sessions.execution.Load() > before }, 10*time.Second, time.Millisecond, "新进程应尝试执行同一任务")
	close(release)

	require.ErrorIs(t, <-oldDone, mg.ErrManagementOwner)
	offlineExecutionWaitTask(t, f, task.ID, mg.Succeeded)
	require.EqualValues(t, 1, runs.Load())
	stop()
	require.NoError(t, <-newDone)
}
