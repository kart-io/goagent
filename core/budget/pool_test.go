package budget

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/usage"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
)

func newTestStore(t *testing.T) durable.Store {
	t.Helper()
	s, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	return s
}

func TestPoolConstructionValidation(t *testing.T) {
	store := newTestStore(t)
	mem, err := NewPool(PoolConfig{Key: "tenant"})
	require.NoError(t, err)
	dur, err := NewDurablePool(PoolConfig{Key: "tenant"}, store)
	require.NoError(t, err)
	tokenPool, err := NewPool(PoolConfig{Key: "tenant", MaxReservedTokens: 10, TokenPolicyVersion: "t1"})
	require.NoError(t, err)
	run := Config{RootKey: "run", Version: "v1", MaxModelRequests: 2}
	tokenRun := Config{RootKey: "run", Version: "v1", MaxModelRequests: 2, MaxReservedTokens: 5, TokenPolicyVersion: "t1"}

	for _, tc := range []struct {
		name string
		make func() error
	}{
		{"池缺 Key", func() error { _, e := NewPool(PoolConfig{}); return e }},
		{"池限额为负", func() error { _, e := NewPool(PoolConfig{Key: "k", MaxToolCalls: -1}); return e }},
		{"池限 Token 缺策略版本", func() error { _, e := NewPool(PoolConfig{Key: "k", MaxReservedTokens: 1}); return e }},
		{"持久池缺 Store", func() error { _, e := NewDurablePool(PoolConfig{Key: "k"}, nil); return e }},
		{"WithParent(nil)", func() error { _, e := New(run, WithParent(nil)); return e }},
		{"内存运行挂持久池", func() error { _, e := New(run, WithParent(dur)); return e }},
		{"持久运行挂内存池", func() error { _, e := NewDurable(run, newTestStore(t), WithParent(mem)); return e }},
		{"池限 Token 而运行不限", func() error { _, e := New(run, WithParent(tokenPool)); return e }},
		{"同一内存池重复 RootKey", func() error {
			dup := Config{RootKey: "dup", Version: "v1"}
			if _, e := New(dup, WithParent(mem)); e != nil {
				return e
			}
			_, e := New(dup, WithParent(mem))
			return e
		}},
		{"Token 策略版本不同", func() error {
			c := tokenRun
			c.TokenPolicyVersion = "t2"
			_, e := New(c, WithParent(tokenPool))
			return e
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.True(t, agentErrors.IsKind(tc.make(), agentErrors.KindInvalidConfig))
		})
	}

	_, err = New(tokenRun, WithParent(tokenPool))
	require.NoError(t, err)
	require.Error(t, mem.Freeze(context.Background(), ""))
}

func TestPoolConcurrentRunsShareLimit(t *testing.T) {
	ctx := context.Background()
	for _, durableMode := range []bool{false, true} {
		t.Run(fmt.Sprint("durable=", durableMode), func(t *testing.T) {
			store := newTestStore(t)
			cfg := PoolConfig{Key: "tenant", MaxModelRequests: 5}
			var pool *Pool
			var err error
			if durableMode {
				pool, err = NewDurablePool(cfg, store)
			} else {
				pool, err = NewPool(cfg)
			}
			require.NoError(t, err)
			runs := make([]*Controller, 2)
			for i := range runs {
				rc := Config{RootKey: fmt.Sprint("run-", i), Version: "v1", MaxModelRequests: 4}
				if durableMode {
					runs[i], err = NewDurable(rc, store, WithParent(pool))
				} else {
					runs[i], err = New(rc, WithParent(pool))
				}
				require.NoError(t, err)
			}

			start := make(chan struct{})
			var wg sync.WaitGroup
			var mu sync.Mutex
			admitted, poolRefused := 0, 0
			for i := range 8 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					e := runs[i%2].Reserve(ctx, fmt.Sprint("k", i))
					mu.Lock()
					defer mu.Unlock()
					switch {
					case e == nil:
						admitted++
					case errors.Is(e, ErrPoolBudgetExceeded):
						poolRefused++
					default:
						t.Errorf("意外错误：%v", e)
					}
				}()
			}
			for i := range 4 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					if _, e := runs[i%2].Remaining(ctx); e != nil {
						t.Errorf("Remaining：%v", e)
					}
				}()
			}
			close(start)
			wg.Wait()
			require.Equal(t, 5, admitted)
			require.Equal(t, 3, poolRefused)

			sum := 0
			for _, c := range runs {
				s, e := c.Snapshot(ctx)
				require.NoError(t, e)
				sum += s.ReservedRequests
				n, e := c.Remaining(ctx)
				require.NoError(t, e)
				require.Zero(t, n)
			}
			ps, err := pool.Snapshot(ctx)
			require.NoError(t, err)
			require.Equal(t, sum, ps.ModelRequests)
			require.Equal(t, 2, ps.Runs)
		})
	}
}

func TestPoolLimitsEachDimension(t *testing.T) {
	ctx := context.Background()
	owner := func(run, id string) []usage.Owner {
		return []usage.Owner{{RunID: run, AgentID: "a", AgentCallKey: id}}
	}
	for _, tc := range []struct {
		name  string
		pool  PoolConfig
		run   Config
		spend func(c *Controller, run string, i int) error
	}{
		{
			"模型请求",
			PoolConfig{MaxModelRequests: 3},
			Config{MaxModelRequests: 3},
			func(c *Controller, _ string, i int) error { return c.Reserve(ctx, fmt.Sprint(i)) },
		},
		{
			"预留 Token",
			PoolConfig{MaxReservedTokens: 10, TokenPolicyVersion: "t1"},
			Config{MaxReservedTokens: 10, TokenPolicyVersion: "t1"},
			func(c *Controller, _ string, i int) error { return c.ReserveEstimated(ctx, fmt.Sprint(i), 4) },
		},
		{
			"工具调用",
			PoolConfig{MaxToolCalls: 3},
			Config{MaxToolCalls: 3},
			func(c *Controller, _ string, i int) error { return c.ReserveTool(ctx, fmt.Sprint(i)) },
		},
		{
			"智能体调用",
			PoolConfig{MaxAgentCalls: 3},
			Config{MaxAgentCalls: 3},
			func(c *Controller, run string, i int) error { return c.RegisterAgent(ctx, owner(run, fmt.Sprint(i))) },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.pool.Key = "tenant"
			pool, err := NewPool(tc.pool)
			require.NoError(t, err)
			var runs [2]*Controller
			for i := range runs {
				rc := tc.run
				rc.RootKey, rc.Version = fmt.Sprint("run-", i), "v1"
				runs[i], err = New(rc, WithParent(pool))
				require.NoError(t, err)
			}
			// 两次运行各自都在自身限额内，合计第 4 次（Token 为第 3 次，12>10）越过池限额。
			require.NoError(t, tc.spend(runs[0], "run-0", 0))
			require.NoError(t, tc.spend(runs[1], "run-1", 1))
			third := tc.spend(runs[0], "run-0", 2)
			if tc.name == "预留 Token" {
				require.ErrorIs(t, third, ErrPoolBudgetExceeded)
				return
			}
			require.NoError(t, third)
			require.ErrorIs(t, tc.spend(runs[1], "run-1", 3), ErrPoolBudgetExceeded)
			ps, err := pool.Snapshot(ctx)
			require.NoError(t, err)
			require.Equal(t, 3, ps.ModelRequests+ps.ToolCalls+ps.AgentCalls)
		})
	}
}

func TestDurablePoolReplayDoesNotDoubleCount(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	pc := PoolConfig{Key: "tenant", MaxModelRequests: 3, MaxToolCalls: 3}
	rc := Config{RootKey: "run", Version: "v1", MaxModelRequests: 3, MaxToolCalls: 3}
	pool, err := NewDurablePool(pc, store)
	require.NoError(t, err)
	c, err := NewDurable(rc, store, WithParent(pool))
	require.NoError(t, err)
	require.NoError(t, c.Reserve(ctx, "m1"))
	require.NoError(t, c.ReserveTool(ctx, "t1"))

	// 换进程重放：重开池与运行，重复同一批预留。
	pool2, err := NewDurablePool(pc, store)
	require.NoError(t, err)
	c2, err := NewDurable(rc, store, WithParent(pool2))
	require.NoError(t, err)
	require.ErrorIs(t, c2.Reserve(ctx, "m1"), ErrReservationExists)
	require.ErrorIs(t, c2.ReserveTool(ctx, "t1"), ErrReservationExists)
	ps, err := pool2.Snapshot(ctx)
	require.NoError(t, err)
	require.Equal(t, PoolSnapshot{ModelRequests: 1, ToolCalls: 1, Runs: 1}, ps)
}

// runSaveFails 让运行账本写入失败而池记录照常写入，模拟两次写之间崩溃。
type runSaveFails struct{ durable.Store }

func (s runSaveFails) Save(ctx context.Context, id string, snap *durable.Snapshot) error {
	if strings.HasPrefix(id, "goagent/budget/") {
		return errors.New("run save failed")
	}
	return s.Store.Save(ctx, id, snap)
}

func TestDurablePoolCorrectsOverCountAfterCrash(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	pc := PoolConfig{Key: "tenant", MaxModelRequests: 1}
	rc := Config{RootKey: "run", Version: "v1", MaxModelRequests: 2}
	pool, err := NewDurablePool(pc, store)
	require.NoError(t, err)
	c, err := NewDurable(rc, store, WithParent(pool))
	require.NoError(t, err)

	broken, err := NewDurablePool(pc, runSaveFails{store})
	require.NoError(t, err)
	cb, err := NewDurable(rc, store, WithParent(broken))
	require.NoError(t, err)
	cb.store = runSaveFails{store}
	require.ErrorContains(t, cb.Reserve(ctx, "lost"), "run save failed")
	ps, err := pool.Snapshot(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, ps.ModelRequests, "崩溃留下的多算")

	// 运行的下一次写事务按账本覆盖池里的快照，额度回到可用。
	require.NoError(t, c.Reserve(ctx, "next"))
	ps, err = pool.Snapshot(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, ps.ModelRequests)
	s, err := c.Snapshot(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, s.ReservedRequests)
}

func TestPoolFreezeStopsRuns(t *testing.T) {
	ctx := context.Background()
	for _, durableMode := range []bool{false, true} {
		t.Run(fmt.Sprint("durable=", durableMode), func(t *testing.T) {
			store := newTestStore(t)
			pc := PoolConfig{Key: "tenant"}
			var pool *Pool
			var err error
			open := func(root string) (*Controller, error) {
				rc := Config{RootKey: root, Version: "v1", MaxModelRequests: 5}
				if durableMode {
					return NewDurable(rc, store, WithParent(pool))
				}
				return New(rc, WithParent(pool))
			}
			if durableMode {
				pool, err = NewDurablePool(pc, store)
			} else {
				pool, err = NewPool(pc)
			}
			require.NoError(t, err)
			running, err := open("running")
			require.NoError(t, err)
			require.NoError(t, running.Reserve(ctx, "a"))
			n, err := running.Remaining(ctx)
			require.NoError(t, err)
			require.Equal(t, 4, n)

			require.NoError(t, pool.Freeze(ctx, "租户欠费"))
			ps, err := pool.Snapshot(ctx)
			require.NoError(t, err)
			require.True(t, ps.Frozen)
			require.Equal(t, "租户欠费", ps.Reason)

			fresh, err := open("fresh")
			require.NoError(t, err, "冻结不拒绝创建，拒绝的是消耗")
			for _, tc := range []struct {
				name string
				do   func() error
			}{
				{"新运行预留", func() error { return fresh.Reserve(ctx, "x") }},
				{"在跑运行的下一次预留", func() error { return running.Reserve(ctx, "b") }},
				{"在跑运行的工具调用", func() error { return running.ReserveTool(ctx, "t") }},
				{"在跑运行登记新的 Agent 调用", func() error {
					return running.RegisterAgent(ctx, []usage.Owner{{RunID: "running", AgentID: "a", AgentCallKey: "c1"}})
				}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					e := tc.do()
					require.ErrorIs(t, e, ErrBudgetFrozen)
					require.True(t, IsBudgetStop(e))
				})
			}
			// 已有预留的用量回填不算新消耗，冻结后照常记账。
			require.NoError(t, running.RecordUsage(ctx, "a", &interfaces.TokenUsage{TotalTokens: 3}))
			n, err = running.Remaining(ctx)
			require.NoError(t, err)
			require.Zero(t, n)

			unfreezer := pool
			if durableMode {
				// 持久池的冻结状态在 Store 里，另一进程打开同一池键即可解冻。
				unfreezer, err = NewDurablePool(pc, store)
				require.NoError(t, err)
			}
			require.NoError(t, unfreezer.Unfreeze(ctx))
			require.NoError(t, running.Reserve(ctx, "b"))
			require.NoError(t, fresh.Reserve(ctx, "x"))
		})
	}
}

func TestDurableRunMustReopenWithSamePool(t *testing.T) {
	store := newTestStore(t)
	rc := Config{RootKey: "run", Version: "v1", MaxModelRequests: 2}
	poolA, err := NewDurablePool(PoolConfig{Key: "a"}, store)
	require.NoError(t, err)
	poolB, err := NewDurablePool(PoolConfig{Key: "b"}, store)
	require.NoError(t, err)
	cA, err := NewDurable(rc, store, WithParent(poolA))
	require.NoError(t, err)
	require.NoError(t, cA.Reserve(context.Background(), "init"))
	bare := rc
	bare.RootKey = "bare"
	cBare, err := NewDurable(bare, store)
	require.NoError(t, err)
	require.NoError(t, cBare.Reserve(context.Background(), "init"))
	for _, tc := range []struct {
		name string
		rc   Config
		opts []Option
	}{
		{"换池（含池键轮换）", rc, []Option{WithParent(poolB)}},
		{"去掉池", rc, nil},
		{"无池账本挂池", bare, []Option{WithParent(poolA)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := NewDurable(tc.rc, store, tc.opts...)
			require.NoError(t, err)
			_, err = c.Snapshot(context.Background())
			require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidInput), "%v", err)
		})
	}
	_, err = NewDurable(rc, store, WithParent(poolA))
	require.NoError(t, err)
}

func TestLoweredPoolLimitOnlyBlocksGrowth(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	rc := Config{RootKey: "run", Version: "v1", MaxModelRequests: 5}
	pool, err := NewDurablePool(PoolConfig{Key: "tenant", MaxModelRequests: 3}, store)
	require.NoError(t, err)
	c, err := NewDurable(rc, store, WithParent(pool))
	require.NoError(t, err)
	require.NoError(t, c.Reserve(ctx, "a"))
	require.NoError(t, c.Reserve(ctx, "b"))

	// 宿主把池限额调低到已用量以下：回填照常，新预留被拒，余量为 0。
	lowered, err := NewDurablePool(PoolConfig{Key: "tenant", MaxModelRequests: 1}, store)
	require.NoError(t, err)
	c2, err := NewDurable(rc, store, WithParent(lowered))
	require.NoError(t, err)
	require.NoError(t, c2.RecordUsage(ctx, "a", &interfaces.TokenUsage{TotalTokens: 2}))
	require.ErrorIs(t, c2.Reserve(ctx, "c"), ErrPoolBudgetExceeded)
	n, err := c2.Remaining(ctx)
	require.NoError(t, err)
	require.Zero(t, n)

	unlimited, err := NewDurablePool(PoolConfig{Key: "tenant"}, store)
	require.NoError(t, err)
	c3, err := NewDurable(rc, store, WithParent(unlimited))
	require.NoError(t, err)
	n, err = c3.Remaining(ctx)
	require.NoError(t, err)
	require.Equal(t, 3, n, "池不限请求时余量取运行自身")
}

func TestControllerFrozen(t *testing.T) {
	ctx := context.Background()
	pool, err := NewPool(PoolConfig{Key: "tenant"})
	require.NoError(t, err)
	pooled, err := New(Config{RootKey: "pooled", Version: "v1"}, WithParent(pool))
	require.NoError(t, err)
	unpooled, err := New(Config{RootKey: "unpooled", Version: "v1"})
	require.NoError(t, err)
	check := func(c *Controller, want bool) {
		t.Helper()
		got, err := c.Frozen(ctx)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
	check(nil, false)
	check(unpooled, false)
	check(pooled, false)
	require.NoError(t, pool.Freeze(ctx, "租户欠费"))
	check(pooled, true)
	check(unpooled, false)
	require.NoError(t, pool.Unfreeze(ctx))
	check(pooled, false)

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = pooled.Frozen(canceled)
	require.ErrorIs(t, err, context.Canceled)
}

// toggleRunSaveFails 可开关地让运行账本写入失败，池记录照常写入。
type toggleRunSaveFails struct {
	durable.Store
	fail *atomic.Bool
}

func (s toggleRunSaveFails) Save(ctx context.Context, id string, snap *durable.Snapshot) error {
	if s.fail.Load() && strings.HasPrefix(id, "goagent/budget/") {
		return errors.New("run save failed")
	}
	return s.Store.Save(ctx, id, snap)
}

// 池结算成功而运行账本保存失败：池计数偏高并占用其他运行的额度，直到该运行下一次成功的写事务把它覆盖回真实值。
func TestPoolOverCountPersistsUntilNextSuccessfulWrite(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	pool, err := NewDurablePool(PoolConfig{Key: "tenant", MaxModelRequests: 2}, store)
	require.NoError(t, err)
	var fail atomic.Bool
	a, err := NewDurable(Config{RootKey: "run-a", Version: "v1", MaxModelRequests: 2}, toggleRunSaveFails{store, &fail}, WithParent(pool))
	require.NoError(t, err)
	c, err := NewDurable(Config{RootKey: "run-c", Version: "v1", MaxModelRequests: 2}, store, WithParent(pool))
	require.NoError(t, err)

	fail.Store(true)
	require.ErrorContains(t, a.Reserve(ctx, "a1"), "run save failed")
	ps, err := pool.Snapshot(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, ps.ModelRequests, "池结算已落盘，计数偏高")
	as, err := a.Snapshot(ctx)
	require.NoError(t, err)
	require.Zero(t, as.ReservedRequests, "运行账本没有这次预留")

	// 偏高会持续：只要 a 不再成功写入，c 就只剩 1 个额度。
	require.NoError(t, c.Reserve(ctx, "c1"))
	require.ErrorIs(t, c.Reserve(ctx, "c2"), ErrPoolBudgetExceeded)
	ps, err = pool.Snapshot(ctx)
	require.NoError(t, err)
	require.Equal(t, 2, ps.ModelRequests)

	// a 的下一次成功写事务按账本覆盖：池计数 = a 的 1 + c 的 1。
	fail.Store(false)
	require.NoError(t, a.Reserve(ctx, "a2"))
	ps, err = pool.Snapshot(ctx)
	require.NoError(t, err)
	as, err = a.Snapshot(ctx)
	require.NoError(t, err)
	cs, err := c.Snapshot(ctx)
	require.NoError(t, err)
	require.Equal(t, as.ReservedRequests+cs.ReservedRequests, ps.ModelRequests)
	require.Equal(t, 2, ps.ModelRequests)
}
