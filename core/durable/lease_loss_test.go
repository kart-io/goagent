package durable

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
)

// revocableStore 让测试在任意时刻以 ErrLeaseLost 取消锁返回的 ctx。
type revocableStore struct {
	Store
	revoke context.CancelCauseFunc
}

func (s *revocableStore) Lock(ctx context.Context, id string) (context.Context, func() error, error) {
	_, unlock, err := s.Store.Lock(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	lockCtx, cancel := context.WithCancelCause(ctx)
	s.revoke = cancel
	return lockCtx, unlock, nil
}

func newRevocableStore(t *testing.T) *revocableStore {
	t.Helper()
	files, err := NewFileStore(t.TempDir())
	require.NoError(t, err)
	return &revocableStore{Store: files}
}

// revokeOnSave 在首次写入成功后撤销租约。
type revokeOnSave struct{ *revocableStore }

func (s *revokeOnSave) Save(ctx context.Context, id string, snap *Snapshot) error {
	err := s.revocableStore.Save(ctx, id, snap)
	s.revoke(ErrLeaseLost)
	return err
}

func TestLeaseLossSurfacesFromRunnerAndDo(t *testing.T) {
	cases := []struct {
		name string
		// obey 决定撤销租约后步骤是否理会取消。
		obey bool
	}{
		{"执行体响应取消", true},
		{"执行体无视取消", false},
	}
	for _, c := range cases {
		t.Run("Runner/"+c.name, func(t *testing.T) {
			store := newRevocableStore(t)
			second := 0
			r := &Runner{Version: "v1", Store: store, Steps: []Step{
				{Name: "first", Run: func(ctx context.Context, in StepInput) (json.RawMessage, error) {
					store.revoke(ErrLeaseLost)
					if c.obey {
						return nil, ctx.Err()
					}
					return in.Data, nil
				}},
				{Name: "second", Run: func(_ context.Context, in StepInput) (json.RawMessage, error) {
					second++
					return in.Data, nil
				}},
			}}
			_, err := r.Run(context.Background(), "run", json.RawMessage(`{}`), "")
			require.ErrorIs(t, err, ErrLeaseLost)
			require.Zero(t, second, "丢失租约后不能再执行下一步")
		})
	}

	t.Run("Do/执行体响应取消", func(t *testing.T) {
		store := newRevocableStore(t)
		ctx := WithJournal(WithExecutionKey(context.Background(), "node-key"), store)
		_, err := Do(ctx, "charge", json.RawMessage(`{}`), OperationPolicy{}, func(runCtx context.Context) (json.RawMessage, error) {
			store.revoke(ErrLeaseLost)
			<-runCtx.Done()
			return nil, runCtx.Err()
		})
		require.ErrorIs(t, err, ErrLeaseLost)
	})

	t.Run("Do/保存 pending 后丢失则不调用执行体", func(t *testing.T) {
		revocable := newRevocableStore(t)
		ctx := WithJournal(WithExecutionKey(context.Background(), "node-key"), &revokeOnSave{revocable})
		calls := 0
		_, err := Do(ctx, "charge", json.RawMessage(`{}`), OperationPolicy{}, func(context.Context) (json.RawMessage, error) {
			calls++
			return json.RawMessage(`{}`), nil
		})
		require.ErrorIs(t, err, ErrLeaseLost)
		require.Zero(t, calls)
	})

	t.Run("Runner/保存执行意图后丢失则不执行步骤", func(t *testing.T) {
		revocable := newRevocableStore(t)
		steps := 0
		r := &Runner{Version: "v1", Store: revocable, Steps: []Step{{Name: "扣款", Run: func(context.Context, StepInput) (json.RawMessage, error) {
			steps++
			return nil, errors.New("网络断开")
		}}}}
		_, err := r.Run(context.Background(), "run", nil, "")
		require.ErrorContains(t, err, "网络断开")
		r.Store = &revokeOnSave{revocable}
		_, err = r.Run(context.Background(), "run", nil, "")
		require.ErrorIs(t, err, ErrLeaseLost)
		require.Equal(t, 1, steps, "保存意图期间丢了租约就不能再执行步骤")
	})

	t.Run("Runner/调用方取消不算丢失租约", func(t *testing.T) {
		store := newRevocableStore(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r := &Runner{Version: "v1", Store: store, Steps: []Step{{Name: "first", Run: func(ctx context.Context, _ StepInput) (json.RawMessage, error) {
			cancel()
			return nil, ctx.Err()
		}}}}
		_, err := r.Run(ctx, "run", json.RawMessage(`{}`), "")
		require.ErrorIs(t, err, context.Canceled)
		require.NotErrorIs(t, err, ErrLeaseLost)
	})
}
