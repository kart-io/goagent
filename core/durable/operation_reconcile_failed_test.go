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

// D-04: 普通失败记录（failed/execution）若配置了 Reconcile，恢复时也必须先对账，
// 查到已生效则直接补记完成、不再重跑副作用；确认未生效才按 RetryFailed 重跑。
func TestReconcileConsultedForFailedRecord(t *testing.T) {
	t.Run("对账发现副作用已生效时不重跑", func(t *testing.T) {
		store, err := durable.NewFileStore(t.TempDir())
		require.NoError(t, err)
		ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "run-d04-found"), store)

		var runs, reconciles atomic.Int32
		policy := durable.OperationPolicy{
			MaxAttempts: 3,
			RetryFailed: true,
			Reconcile: func(context.Context) (json.RawMessage, bool, error) {
				reconciles.Add(1)
				return json.RawMessage(`"reconciled-ok"`), true, nil
			},
		}

		_, err = durable.Do(ctx, "charge", json.RawMessage(`{}`), policy, func(context.Context) (json.RawMessage, error) {
			runs.Add(1)
			return nil, errors.New("connection reset by peer")
		})
		require.ErrorContains(t, err, "connection reset")
		require.EqualValues(t, 1, runs.Load())
		require.Zero(t, reconciles.Load())

		rec, err := durable.Do(ctx, "charge", json.RawMessage(`{}`), policy, func(context.Context) (json.RawMessage, error) {
			runs.Add(1)
			return json.RawMessage(`"duplicate"`), nil
		})
		require.NoError(t, err)
		require.True(t, rec.Reconciled)
		require.Equal(t, json.RawMessage(`"reconciled-ok"`), rec.Value)
		require.EqualValues(t, 1, runs.Load(), "副作用已生效时绝不能重复执行")
		require.EqualValues(t, 1, reconciles.Load(), "普通失败恢复也必须先调用 Reconcile")
	})

	t.Run("对账确认未生效时允许重跑", func(t *testing.T) {
		store, err := durable.NewFileStore(t.TempDir())
		require.NoError(t, err)
		ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "run-d04-absent"), store)

		var runs, reconciles atomic.Int32
		policy := durable.OperationPolicy{
			MaxAttempts: 3,
			RetryFailed: true,
			Reconcile: func(context.Context) (json.RawMessage, bool, error) {
				reconciles.Add(1)
				return nil, false, nil
			},
		}

		_, err = durable.Do(ctx, "charge", json.RawMessage(`{}`), policy, func(context.Context) (json.RawMessage, error) {
			runs.Add(1)
			return nil, errors.New("connection reset by peer")
		})
		require.Error(t, err)

		rec, err := durable.Do(ctx, "charge", json.RawMessage(`{}`), policy, func(context.Context) (json.RawMessage, error) {
			runs.Add(1)
			return json.RawMessage(`"retried-ok"`), nil
		})
		require.NoError(t, err)
		require.Equal(t, json.RawMessage(`"retried-ok"`), rec.Value)
		require.EqualValues(t, 2, runs.Load())
		require.EqualValues(t, 1, reconciles.Load())
	})
}
