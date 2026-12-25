package budget

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/usage"
	"github.com/kart-io/goagent/interfaces"
)

func TestLedgerCloneIsolatesAllMutableEvidence(t *testing.T) {
	original := ledger{Config: Config{RootKey: "root"}, Revision: 7, Entries: map[string]entry{"known": {Estimate: 5, Evidence: usage.Evidence{KnownFields: usage.Total | usage.Cached, Tokens: interfaces.TokenUsage{TotalTokens: 3, CachedTokens: 1}}}, "unknown": {}}, AgentCalls: map[string]usage.Owner{"r": {AgentID: "root"}}, Tools: map[string]bool{"tool": true}}
	copied := clone(original)
	require.Equal(t, uint64(7), copied.Revision, "clone(ledger) 必须保留 Revision 字段")
	item := copied.Entries["known"]
	item.Evidence.Tokens.TotalTokens = 100
	item.Estimate = 1
	copied.Entries["known"] = item
	delete(copied.Entries, "unknown")
	delete(copied.Tools, "tool")
	delete(copied.AgentCalls, "r")
	require.Equal(t, 3, original.Entries["known"].Evidence.Tokens.TotalTokens)
	require.Equal(t, 5, original.Entries["known"].Estimate)
	require.Contains(t, original.Entries, "unknown")
	require.Contains(t, original.AgentCalls, "r")
	require.True(t, original.Tools["tool"])
	require.Nil(t, clone(ledger{}).Entries)
}

// 内存 Controller 挂载 Pool 时，clone(ledger) 保留 Revision，使账本代次跨事务单调递增。
func TestInMemoryControllerAdvancesRevisionMonotonically(t *testing.T) {
	pool, err := NewPool(PoolConfig{Key: "tenant-mem-rev", MaxModelRequests: 10, MaxReservedTokens: 1000, TokenPolicyVersion: "t1"})
	require.NoError(t, err)
	ctrl, err := New(Config{RootKey: "run-mem-rev", Version: "v1", MaxModelRequests: 10, MaxReservedTokens: 1000, TokenPolicyVersion: "t1"}, WithParent(pool))
	require.NoError(t, err)

	require.NoError(t, ctrl.ReserveEstimated(context.Background(), "k1", 100))
	require.Equal(t, uint64(1), ctrl.memory.Revision)
	require.NoError(t, ctrl.ReserveEstimated(context.Background(), "k2", 100))
	require.Equal(t, uint64(2), ctrl.memory.Revision)
	require.NoError(t, ctrl.RecordUsage(context.Background(), "k1", &interfaces.TokenUsage{TotalTokens: 40}))
	require.Equal(t, uint64(3), ctrl.memory.Revision)
}
