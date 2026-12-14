package durable_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/durable"
)

type failSaveStore struct {
	durable.Store
	failNext atomic.Bool
	saveErr  error
}

func (s *failSaveStore) Save(ctx context.Context, id string, snap *durable.Snapshot) error {
	if s.failNext.Swap(false) {
		return s.saveErr
	}
	return s.Store.Save(ctx, id, snap)
}

func TestDoReconcileSaveFailureAndWithoutCancel(t *testing.T) {
	base, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	store := &failSaveStore{Store: base, saveErr: errors.New("disk write failed")}

	ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "run-reconcile"), store)

	// 首次执行因上下文取消中断，留下 pending 记录。
	firstCtx, cancelFirst := context.WithCancel(ctx)
	_, err = durable.Do(firstCtx, "op-1", json.RawMessage(`{}`), durable.OperationPolicy{MaxAttempts: 1}, func(context.Context) (json.RawMessage, error) {
		cancelFirst()
		return nil, context.Canceled
	})
	require.Error(t, err)

	// 1. Reconcile 命中但 Save 失败时，不得原地污染返回的 record 状态。
	store.failNext.Store(true)
	rec, err := durable.Do(ctx, "op-1", json.RawMessage(`{}`), durable.OperationPolicy{
		MaxAttempts: 1,
		Reconcile: func(context.Context) (json.RawMessage, bool, error) {
			return json.RawMessage(`"ok"`), true, nil
		},
	}, func(context.Context) (json.RawMessage, error) {
		t.Fatal("should not re-run")
		return nil, nil
	})
	require.ErrorIs(t, err, store.saveErr)
	require.NotEqual(t, "completed", rec.Status)
	require.False(t, rec.Reconciled)

	// 2. Reconcile 命中瞬间调用方 ctx 取消，落盘使用 WithoutCancel 仍应成功提交。
	cancelCtx, cancel := context.WithCancel(ctx)
	rec, err = durable.Do(cancelCtx, "op-1", json.RawMessage(`{}`), durable.OperationPolicy{
		MaxAttempts: 1,
		Reconcile: func(context.Context) (json.RawMessage, bool, error) {
			cancel()
			return json.RawMessage(`"ok"`), true, nil
		},
	}, func(context.Context) (json.RawMessage, error) {
		t.Fatal("should not re-run")
		return nil, nil
	})
	require.NoError(t, err)
	require.Equal(t, "completed", rec.Status)
	require.True(t, rec.Reconciled)
	require.JSONEq(t, `"ok"`, string(rec.Value))
}
