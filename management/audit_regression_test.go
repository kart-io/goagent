package management_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	mg "github.com/kart-io/goagent/management"
	mt "github.com/kart-io/goagent/management/internal/managementtest"
)

// cancelAfterClaimStore 在任务认领事务（任务转为 running）提交后取消 Worker 上下文，
// 模拟事务已落盘而调用方随即被取消。
type cancelAfterClaimStore struct {
	*mt.Store
	mu     sync.Mutex
	taskID string
	actor  mg.Actor
	svc    func() *mg.Service
	cancel context.CancelFunc
	fired  bool
}

func (s *cancelAfterClaimStore) WithinTx(ctx context.Context, fn func(mg.Tx) error) error {
	err := s.Store.WithinTx(ctx, fn)
	s.mu.Lock()
	armed := s.taskID != "" && s.cancel != nil && !s.fired
	id, cancel := s.taskID, s.cancel
	s.mu.Unlock()
	if err != nil || !armed {
		return err
	}
	task, e := s.svc().GetTask(context.Background(), s.actor, id)
	if e == nil && task.State == mg.Running {
		s.mu.Lock()
		s.fired = true
		s.mu.Unlock()
		cancel()
	}
	return err
}

func TestWorkerStartAfterClaimCommitDoesNotLeaveOrphanRunningTask(t *testing.T) {
	f := mt.NewFixture(t)
	store := &cancelAfterClaimStore{Store: f.Store, actor: f.Actor, svc: func() *mg.Service { return f.Service }}
	cfg := f.Config()
	cfg.Store = store
	var err error
	f.Service, err = mg.New(cfg)
	require.NoError(t, err)

	se := f.ReadySession(t)
	task, err := f.Service.SubmitTask(context.Background(), f.Actor, mg.SubmitTaskRequest{IdempotencyKey: "task-1", SessionID: se.ID, Input: []byte(`{}`)})
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store.mu.Lock()
	store.taskID, store.cancel = task.ID, cancel
	store.mu.Unlock()

	done := make(chan error, 1)
	go func() { done <- mg.NewWorker(f.Service).Run(ctx) }()
	select {
	case runErr := <-done:
		require.NoError(t, runErr)
	case <-time.After(10 * time.Second):
		t.Fatal("Worker 未退出")
	}

	store.mu.Lock()
	fired := store.fired
	store.mu.Unlock()
	require.True(t, fired, "认领事务提交后应已触发取消")
	got, err := f.Service.GetTask(context.Background(), f.Actor, task.ID)
	require.NoError(t, err)
	require.Equal(t, mg.Queued, got.State, "认领已提交后取消，任务应退回队列而不是遗留为无人执行的 running")
}
