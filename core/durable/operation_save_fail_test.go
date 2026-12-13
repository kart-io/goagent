package durable_test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/durable"
)

type failSecondSaveStore struct {
	durable.Store
	saves atomic.Int32
}

func (s *failSecondSaveStore) Save(ctx context.Context, id string, snap *durable.Snapshot) error {
	if s.saves.Add(1) == 2 {
		return durable.ErrLeaseLost
	}
	return s.Store.Save(ctx, id, snap)
}

func TestDoSaveCompletionFailureKeepsPendingRecord(t *testing.T) {
	base, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	store := &failSecondSaveStore{Store: base}
	ctx := durable.WithExecutionKey(durable.WithJournal(context.Background(), store), "run-save-fail")

	rec, err := durable.Do(ctx, "op-1", json.RawMessage(`{"k":1}`), durable.OperationPolicy{MaxAttempts: 1},
		func(context.Context) (json.RawMessage, error) {
			return json.RawMessage(`{"ok":true}`), nil
		})
	require.ErrorIs(t, err, durable.ErrLeaseLost)
	require.NotNil(t, rec)
	require.Equal(t, "pending", rec.Status, "终态落盘失败时不得返回 completed 记录")
}
