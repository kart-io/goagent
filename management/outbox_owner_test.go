package management

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type acceptFunc func(context.Context, Delivery) error

func (f acceptFunc) Accept(ctx context.Context, d Delivery) error { return f(ctx, d) }

// lockedStore 让投递器与测试并发读写同一个 reviewStore。
type lockedStore struct {
	mu sync.Mutex
	reviewStore
}

func (s *lockedStore) Get(ctx context.Context, k, t, id string) (Document, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reviewStore.Get(ctx, k, t, id)
}

func (s *lockedStore) List(ctx context.Context, k string, q Selection) ([]Document, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reviewStore.List(ctx, k, q)
}

func (s *lockedStore) WithinTx(_ context.Context, fn func(Tx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return fn(s.reviewStore)
}

func TestOutboxRunReleasesSlotWhenCanceledDuringClaim(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	st := &cancelOnCommitStore{reviewStore: reviewStore{}, cancel: cancel}
	sink := acceptFunc(func(context.Context, Delivery) error { return nil })
	d := NewOutboxDispatcher(&Service{cfg: Config{Store: st, Now: time.Now, Limits: DefaultLimits(), Delivery: sink}})

	_ = d.Run(parent)

	o, err := read[WorkerOwner](context.Background(), st, "workers", "__system", "outbox")
	require.NoError(t, err)
	require.Empty(t, o.OwnerID, "认领途中取消后槽位不得留给已退出的投递器")
}

func TestOutboxRunStopsDeliveringAfterLosingSlot(t *testing.T) {
	ctx := context.Background()
	st := &lockedStore{reviewStore: reviewStore{}}
	var calls atomic.Int32
	sink := acceptFunc(func(context.Context, Delivery) error { calls.Add(1); return nil })
	limits := DefaultLimits()
	limits.OutboxPollInterval = 5 * time.Millisecond
	d := NewOutboxDispatcher(&Service{cfg: Config{Store: st, Now: time.Now, Limits: limits, Delivery: sink}})
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	require.Eventually(t, func() bool {
		o, err := read[WorkerOwner](ctx, st, "workers", "__system", "outbox")
		return err == nil && o.OwnerID != ""
	}, 5*time.Second, time.Millisecond)

	// 槽位被恢复后由另一个投递器认领，之后出现的待投递记录只能由新属主投递。
	require.NoError(t, st.WithinTx(ctx, func(tx Tx) error {
		o, err := read[WorkerOwner](ctx, tx, "workers", "__system", "outbox")
		if err != nil {
			return err
		}
		old := o.Revision
		o.Revision++
		o.OwnerID, o.Generation = "other", o.Generation+1
		if err = update(ctx, tx, "workers", o, old); err != nil {
			return err
		}
		return insert(ctx, tx, "outbox", Delivery{Meta: Meta{ID: "d1", TenantID: "t1", Revision: 1, CreatedAt: time.Now().UTC()}, Kind: "task", State: "pending"})
	}))

	select {
	case err := <-done:
		require.True(t, errors.Is(err, ErrManagementOwner), "失去槽位后应以 ErrManagementOwner 退出，实际：%v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("失去槽位后投递器仍在运行")
	}
	require.Zero(t, calls.Load(), "失去槽位后不得再投递")
	o, err := read[WorkerOwner](ctx, st, "workers", "__system", "outbox")
	require.NoError(t, err)
	require.Equal(t, "other", o.OwnerID, "退出时不得释放新属主的槽位")
}
