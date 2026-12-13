package management_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	mg "github.com/kart-io/goagent/management"
	mt "github.com/kart-io/goagent/management/internal/managementtest"
)

// staleIdempotencyStore 让第一次事务读不到幂等记录，模拟并发竞争方在读与写之间提交了同一个键。
type staleIdempotencyStore struct {
	mg.Store
	armed atomic.Bool
}

func (s *staleIdempotencyStore) WithinTx(ctx context.Context, fn func(mg.Tx) error) error {
	if !s.armed.Swap(false) {
		return s.Store.WithinTx(ctx, fn)
	}
	return s.Store.WithinTx(ctx, func(tx mg.Tx) error { return fn(staleTx{tx}) })
}

type staleTx struct{ mg.Tx }

func (t staleTx) Get(ctx context.Context, kind, tenant, id string) (mg.Document, error) {
	if kind == "idempotency" {
		return mg.Document{}, mg.ErrManagementNotFound
	}
	return t.Tx.Get(ctx, kind, tenant, id)
}

// 并发同键重试撞上 insert 冲突时：同请求体透明返回已提交的响应；请求体不同或记录已过期仍然冲突。
func TestMutateReplaysCommittedResponseOnInsertConflict(t *testing.T) {
	tests := []struct {
		name       string
		retryName  string
		clockAfter time.Duration
		wantReplay bool
	}{
		{"同键同请求体返回已提交响应", "订单助手", 0, true},
		{"同键不同请求体仍然冲突", "另一个助手", 0, false},
		{"已提交记录过期后不再重放", "订单助手", 2 * time.Hour, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			f := mt.NewFixture(t)
			var offset atomic.Int64
			base := time.Now()
			cfg := f.Config()
			cfg.Now = func() time.Time { return base.Add(time.Duration(offset.Load())).UTC() }
			cfg.Limits = mg.DefaultLimits()
			cfg.Limits.IdempotencyRetention = time.Hour
			winner, err := mg.New(cfg)
			require.NoError(t, err)
			original, err := winner.RegisterAgent(ctx, f.Actor, mg.RegisterAgentRequest{IdempotencyKey: "race-key", Name: "订单助手"})
			require.NoError(t, err)

			stale := &staleIdempotencyStore{Store: cfg.Store}
			stale.armed.Store(true)
			cfg.Store = stale
			loser, err := mg.New(cfg)
			require.NoError(t, err)
			offset.Store(int64(tt.clockAfter))

			got, err := loser.RegisterAgent(ctx, f.Actor, mg.RegisterAgentRequest{IdempotencyKey: "race-key", Name: tt.retryName})

			if !tt.wantReplay {
				require.ErrorIs(t, err, mg.ErrManagementConflict)
				return
			}
			require.NoError(t, err)
			require.Equal(t, original, got, "应返回竞争方已提交的响应而不是冲突")
		})
	}
}
