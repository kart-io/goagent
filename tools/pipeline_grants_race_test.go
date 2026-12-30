package tools

import (
	"context"
	"strings"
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

// 记录损坏时读不到旧代际，撤销写回的代际仍须大于此前任何代际，否则撤销前发起的审批会在撤销后把授权落盘。
func TestRevokingCorruptGrantsInvalidatesPendingApproval(t *testing.T) {
	for name, data := range map[string]string{"记录完好": "", "记录损坏": `{"revoke_gen":"坏"}`} {
		t.Run(name, func(t *testing.T) {
			store := session.DurableStore(session.NewMemoryStore(), "grants")
			ctx := principalCtx("张三", "t1")
			rule := PreRule{Spec: HookSpec{Name: "命令确认"}, Hook: askGrant(prefixGrant("go "))}
			other, fixture, asked := grantProcess(t, store, 0, rule)
			require.NoError(t, other.RevokeGrants(ctx, "s1"))
			id := grantStorageID("t1", "s1")
			p := &Pipeline{Pre: []PreRule{rule}, GrantStore: store, Approver: ApproverFunc(func(context.Context, ApprovalRequest) (ApprovalResult, error) {
				if data != "" {
					require.NoError(t, store.Save(ctx, id, &durable.Snapshot{Version: grantStoreVersion, RunID: id, Data: []byte(data)}))
				}
				require.NoError(t, other.RevokeGrants(ctx, "s1"))
				return ApprovalResult{Outcome: ApprovalAllowedSession}, nil
			})}
			_, err := newPipelineFixture(t, p, DispatchConfig{}).call(ctx, "go test")
			require.NoError(t, err)
			grants, err := other.Grants(ctx, "s1")
			require.NoError(t, err)
			require.Empty(t, grants)
			_, err = fixture.call(ctx, "go build")
			require.NoError(t, err)
			require.EqualValues(t, 1, asked.asked.Load(), "撤销后另一实例须重新询问")
		})
	}
}

// opaqueGrant 含未导出字段，序列化为 {}，只留在内存。
type opaqueGrant struct{ prefix string }

func (g opaqueGrant) Matches(c *Call) bool {
	s, _ := c.Args["cmd"].(string)
	return strings.HasPrefix(s, g.prefix)
}
func (g opaqueGrant) Describe() string { return g.prefix }

// 只留在内存的授权同样受其他实例的撤销约束：撤销后重新询问，再次允许后恢复放行。
func TestMemoryOnlyGrantRevokedByAnotherInstance(t *testing.T) {
	for name, c := range map[string]struct {
		grant SessionGrant
		ctx   context.Context
	}{
		"Grant 无法编码": {opaqueGrant{"go "}, principalCtx("alice", "t1")},
		"没有主体":       {prefixGrant("go "), WithSessionID(context.Background(), "s1")},
	} {
		t.Run(name, func(t *testing.T) {
			store := session.DurableStore(session.NewMemoryStore(), "grants")
			rule := PreRule{Spec: HookSpec{Name: "a"}, Hook: askGrant(c.grant)}
			pipeA, procA, asked := grantProcess(t, store, 0, rule)
			pipeB, _, _ := grantProcess(t, store, 0, rule)
			call := func(cmd string, want int) {
				t.Helper()
				_, err := procA.call(c.ctx, cmd)
				require.NoError(t, err)
				require.EqualValues(t, want, asked.asked.Load())
			}
			call("go test", 1)
			call("go vet", 1)
			require.NoError(t, pipeB.RevokeGrants(c.ctx, "s1"))
			grants, err := pipeA.Grants(c.ctx, "s1")
			require.NoError(t, err)
			require.Empty(t, grants, "已失效的授权不再列出")
			call("go build", 2)
			call("go run", 2)
			grants, err = pipeA.Grants(c.ctx, "s1")
			require.NoError(t, err)
			require.Len(t, grants, 1)
		})
	}
}
