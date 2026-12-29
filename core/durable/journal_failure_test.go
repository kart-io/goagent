package durable_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/durable"
)

type brokenStore struct {
	durable.Store
	load, save bool
}

var errDisk = errors.New("磁盘故障")

func (s *brokenStore) Load(ctx context.Context, id string) (*durable.Snapshot, error) {
	if s.load {
		return nil, errDisk
	}
	return s.Store.Load(ctx, id)
}

func (s *brokenStore) Save(ctx context.Context, id string, snap *durable.Snapshot) error {
	if s.save {
		return errDisk
	}
	return s.Store.Save(ctx, id, snap)
}

// 内层日志读写失败时，外层不能记成已知失败：保持待处理，恢复后重新进入内层记录。
func TestJournalFailureKeepsOuterPending(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail func(*brokenStore)
	}{{"写入", func(s *brokenStore) { s.save = true }}, {"读取", func(s *brokenStore) { s.load = true }}} {
		t.Run(tc.name, func(t *testing.T) {
			file, err := durable.NewFileStore(t.TempDir())
			require.NoError(t, err)
			outer := durable.WithJournal(durable.WithExecutionKey(t.Context(), "run"), file)
			broken := &brokenStore{Store: file}
			tc.fail(broken)
			runs := 0
			do := func() error {
				_, err := durable.Do(outer, "outer", json.RawMessage(`{}`), durable.OperationPolicy{}, func(ctx context.Context) (json.RawMessage, error) {
					_, err := durable.Do(durable.WithJournal(ctx, broken), "inner", json.RawMessage(`{}`), durable.OperationPolicy{}, func(context.Context) (json.RawMessage, error) {
						runs++
						return json.RawMessage(`"已付款"`), nil
					})
					return json.RawMessage(`null`), err
				})
				return err
			}
			err = do()
			require.ErrorIs(t, err, errDisk)
			require.ErrorIs(t, err, durable.ErrJournalUnavailable)
			record, err := durable.InspectOperation(outer, "outer")
			require.NoError(t, err)
			require.Equal(t, "pending", record.Status)
			require.Equal(t, "nested_attention", record.FailureKind)
			broken.load, broken.save = false, false
			require.NoError(t, do())
			require.Equal(t, 1, runs)
		})
	}
}
