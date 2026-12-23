package tools

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/session"
)

// afterUnlockStore 在首次 Lock 的 unlock 完成之后同步执行 hook，用来在 addGrants
// 写完 GrantStore 与登记内存授权两步之间确定性地插入其它操作。
type afterUnlockStore struct {
	durable.Store
	fired atomic.Bool
	hook  func()
}

func (s *afterUnlockStore) Lock(ctx context.Context, id string) (context.Context, func() error, error) {
	ctx, unlock, err := s.Store.Lock(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	return ctx, func() error {
		err := unlock()
		if s.fired.CompareAndSwap(false, true) {
			s.hook()
		}
		return err
	}, nil
}

// CONC-103：addGrants 写完存储后、登记内存前发生的 RevokeGrants 不能被内存残留授权抵消。
func TestAddGrantsRacingRevokeLeavesNoMemoryGrant(t *testing.T) {
	ctx := principalCtx("alice", "t1")
	store := &afterUnlockStore{Store: session.DurableStore(session.NewMemoryStore(), "grants")}
	p := &Pipeline{GrantStore: store}
	var revokeErr error
	store.hook = func() { revokeErr = p.RevokeGrants(ctx, "s1") }

	asks := []hookAsk{{hook: "a", decision: PreDecision{Kind: PreAsk, Grant: prefixGrant("go ")}}}
	require.NoError(t, p.addGrants(ctx, "s1", asks))
	require.NoError(t, revokeErr)

	require.Empty(t, p.grantSnapshot("t1", "s1"), "撤销之后内存中不得残留授权")
	got, err := p.Grants(ctx, "s1")
	require.NoError(t, err)
	require.Empty(t, got)
}

// 无撤销介入时 addGrants 照常登记内存授权。
func TestAddGrantsWithoutRevokeKeepsMemoryGrant(t *testing.T) {
	ctx := principalCtx("alice", "t1")
	p := &Pipeline{GrantStore: session.DurableStore(session.NewMemoryStore(), "grants")}
	asks := []hookAsk{{hook: "a", decision: PreDecision{Kind: PreAsk, Grant: prefixGrant("go ")}}}
	require.NoError(t, p.addGrants(ctx, "s1", asks))
	require.Len(t, p.grantSnapshot("t1", "s1"), 1)
}
