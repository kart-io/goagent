package management

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// 模拟 pgx：事务已提交，但提交时 ctx 已取消，调用方只拿到 context canceled。
type cancelOnCommitStore struct {
	reviewStore
	cancel context.CancelFunc
	txs    int
}

func (s *cancelOnCommitStore) WithinTx(ctx context.Context, fn func(Tx) error) error {
	if err := fn(s.reviewStore); err != nil {
		return err
	}
	if s.txs++; s.txs == 1 {
		s.cancel()
	}
	return ctx.Err()
}

func TestWorkerRunReleasesSlotWhenCanceledDuringClaim(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	st := &cancelOnCommitStore{reviewStore: reviewStore{}, cancel: cancel}
	w := NewWorker(&Service{cfg: Config{Store: st, Now: time.Now, Limits: DefaultLimits()}})

	_ = w.Run(parent)

	o, err := read[WorkerOwner](context.Background(), st, "workers", "__system", "default")
	require.NoError(t, err)
	require.Empty(t, o.OwnerID, "认领途中取消后槽位不得留给已退出的 Worker")
}

// claimErrorStore 的首个事务提交后仍返回错误，模拟提交结果未知。
type claimErrorStore struct {
	reviewStore
	txs int
}

var errCommitUnknown = errors.New("提交结果未知")

func (s *claimErrorStore) WithinTx(_ context.Context, fn func(Tx) error) error {
	if err := fn(s.reviewStore); err != nil {
		return err
	}
	if s.txs++; s.txs == 1 {
		return errCommitUnknown
	}
	return nil
}

func TestClaimErrorAfterCommitReleasesSlot(t *testing.T) {
	for name, run := range map[string]func(*Service) error{
		"default": func(s *Service) error { return NewWorker(s).Run(context.Background()) },
		"outbox":  func(s *Service) error { return NewOutboxDispatcher(s).Run(context.Background()) },
	} {
		t.Run(name, func(t *testing.T) {
			st := &claimErrorStore{reviewStore: reviewStore{}}
			sink := acceptFunc(func(context.Context, Delivery) error { return nil })
			err := run(&Service{cfg: Config{Store: st, Now: time.Now, Limits: DefaultLimits(), Delivery: sink}})
			require.ErrorIs(t, err, errCommitUnknown)

			o, err := read[WorkerOwner](context.Background(), st, "workers", "__system", name)
			require.NoError(t, err)
			require.Empty(t, o.OwnerID, "认领已提交但返回错误时，槽位不得留给已退出的实例")
		})
	}
}
