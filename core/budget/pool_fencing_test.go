package budget_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/interfaces"
)

// rejectRunLedgerStore 拦截运行账本写入并模拟租约丢失，验证同 Store 场景下共享池与运行账本走 SaveAll 原子提交：
// 一旦运行账本租约丢失，共享池也不得落盘。
type rejectRunLedgerStore struct {
	durable.Store
	rejectRun atomic.Bool
}

func (s *rejectRunLedgerStore) Save(ctx context.Context, id string, snap *durable.Snapshot) error {
	if s.rejectRun.Load() && strings.HasPrefix(id, "goagent/budget/") {
		return durable.ErrLeaseLost
	}
	return s.Store.Save(ctx, id, snap)
}

func (s *rejectRunLedgerStore) SaveAll(ctx context.Context, writes ...durable.Write) error {
	if s.rejectRun.Load() {
		for _, w := range writes {
			if strings.HasPrefix(w.ID, "goagent/budget/") {
				return durable.ErrLeaseLost
			}
		}
	}
	return s.Store.SaveAll(ctx, writes...)
}

// D-09 同 Store 场景：运行账本与预算池共享同一 durable.Store 时，走 SaveAll 原子提交；
// 运行账本租约丢失时，共享池不得产生孤立写入。
func TestPoolSameStoreAtomicSaveAllOnLeaseLoss(t *testing.T) {
	base, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	store := &rejectRunLedgerStore{Store: base}
	pool, err := budget.NewDurablePool(budget.PoolConfig{Key: "tenant-atomic", MaxModelRequests: 10}, store)
	require.NoError(t, err)
	ctrl, err := budget.NewDurable(budget.Config{RootKey: "run-atomic", Version: "v1", MaxModelRequests: 10}, store, budget.WithParent(pool))
	require.NoError(t, err)

	require.NoError(t, ctrl.Reserve(context.Background(), "k1"))
	snap, err := pool.Snapshot(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, snap.ModelRequests)

	// 模拟运行账本租约丢失：下一次预留必须整批回滚，共享池仍停留在 1。
	store.rejectRun.Store(true)
	err = ctrl.Reserve(context.Background(), "k2")
	require.ErrorIs(t, err, durable.ErrLeaseLost)

	store.rejectRun.Store(false)
	snapAfter, err := pool.Snapshot(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, snapAfter.ModelRequests, "同 Store 下运行账本写失败时共享池不得被更新")
}

// failLedgerOnceStore 在首次写账本时失败，验证跨 Store “池已写、账本未存”崩溃后同版本重试不会卡死。
type failLedgerOnceStore struct {
	durable.Store
	failed atomic.Bool
}

func (s *failLedgerOnceStore) Save(ctx context.Context, id string, snap *durable.Snapshot) error {
	if strings.HasPrefix(id, "goagent/budget/") && s.failed.CompareAndSwap(false, true) {
		return errors.New("crash before ledger save")
	}
	return s.Store.Save(ctx, id, snap)
}

// D-09 跨 Store 场景：旧执行者在租约被新执行者接管并推进后迟到写入预算池，绝不能把共享池用量从 3 覆盖回 1。
func TestPoolStaleWriteNeverUndercountsAcrossSeparateStores(t *testing.T) {
	runBase, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	poolBase, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)

	staleRunDir, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	cfg := budget.Config{RootKey: "run-d09-sep", Version: "v1", MaxModelRequests: 10, MaxReservedTokens: 1000, TokenPolicyVersion: "t1"}

	poolA, err := budget.NewDurablePool(budget.PoolConfig{Key: "tenant-sep", MaxModelRequests: 10, MaxReservedTokens: 1000, TokenPolicyVersion: "t1"}, poolBase)
	require.NoError(t, err)
	poolB, err := budget.NewDurablePool(budget.PoolConfig{Key: "tenant-sep", MaxModelRequests: 10, MaxReservedTokens: 1000, TokenPolicyVersion: "t1"}, poolBase)
	require.NoError(t, err)

	ctrlB, err := budget.NewDurable(cfg, runBase, budget.WithParent(poolB))
	require.NoError(t, err)
	// 新执行者推进 3 次预留（revision 1 -> 2 -> 3）。
	for _, k := range []string{"k1", "k2", "k3"} {
		require.NoError(t, ctrlB.ReserveEstimated(context.Background(), k, 100))
	}
	snap, err := poolB.Snapshot(context.Background())
	require.NoError(t, err)
	require.Equal(t, 3, snap.ModelRequests)
	require.Equal(t, 300, snap.ReservedTokens)

	// 旧执行者持有旧账本快照（revision 0 -> 1，requests=1, tokens=50），迟到写入共享池。
	ctrlA, err := budget.NewDurable(cfg, staleRunDir, budget.WithParent(poolA))
	require.NoError(t, err)
	err = ctrlA.ReserveEstimated(context.Background(), "k-stale", 50)
	require.ErrorIs(t, err, durable.ErrLeaseLost, "旧代次写入共享池必须被拒绝")

	// 共享池必须保持 3 请求 / 300 Token，绝不能被覆盖为 1 / 50。
	snapAfter, err := poolB.Snapshot(context.Background())
	require.NoError(t, err)
	require.Equal(t, 3, snapAfter.ModelRequests, "共享池不得少算")
	require.Equal(t, 300, snapAfter.ReservedTokens, "共享池 Token 不得少算")

	// 合法的后续 RecordUsage（revision 4 > 3）在池允许范围内正常推进，不会触发版本冲突。
	require.NoError(t, ctrlB.RecordUsage(context.Background(), "k1", &interfaces.TokenUsage{TotalTokens: 20}))
	snapAfterRecord, err := poolB.Snapshot(context.Background())
	require.NoError(t, err)
	require.Equal(t, 3, snapAfterRecord.ModelRequests)
	require.Equal(t, 300, snapAfterRecord.ReservedTokens)
}

func TestPoolCrashBetweenPoolAndLedgerStillRecovers(t *testing.T) {
	runBase, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	poolBase, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)

	cfg := budget.Config{RootKey: "run-crash", Version: "v1", MaxModelRequests: 10, MaxReservedTokens: 1000, TokenPolicyVersion: "t1"}
	pool, err := budget.NewDurablePool(budget.PoolConfig{Key: "tenant-crash", MaxModelRequests: 10, MaxReservedTokens: 1000, TokenPolicyVersion: "t1"}, poolBase)
	require.NoError(t, err)

	flaky := &failLedgerOnceStore{Store: runBase}
	ctrl, err := budget.NewDurable(cfg, flaky, budget.WithParent(pool))
	require.NoError(t, err)

	// 第一次写池成功但写账本崩溃。
	err = ctrl.ReserveEstimated(context.Background(), "k1", 100)
	require.ErrorContains(t, err, "crash before ledger save")

	// 重启后同版本重试必须成功，不能被版本围栏卡死。
	ctrl2, err := budget.NewDurable(cfg, runBase, budget.WithParent(pool))
	require.NoError(t, err)
	require.NoError(t, ctrl2.ReserveEstimated(context.Background(), "k1", 100))

	snap, err := pool.Snapshot(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, snap.ModelRequests)
	require.Equal(t, 100, snap.ReservedTokens)
}
