package budget

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
)

func newFileStore(t *testing.T) durable.Store {
	t.Helper()
	s, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	return s
}

// heldStore 模拟锁被另一进程占住：Lock 登记后一直等到 ctx 结束或 release 关闭。
type heldStore struct {
	durable.Store
	waiting chan struct{}
	release chan struct{}
}

// 同进程内另一调用正在等持久锁时，后来的调用仍按自己的 ctx 超时返回。
func TestWaitingForAnotherCallerHonorsContext(t *testing.T) {
	expires := func(t *testing.T, f func(context.Context) error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- f(ctx) }()
		select {
		case err := <-done:
			require.ErrorIs(t, err, context.DeadlineExceeded)
		case <-time.After(5 * time.Second):
			t.Fatal("超时后仍在等待")
		}
	}
	held := func(t *testing.T) heldStore {
		return heldStore{Store: newFileStore(t), waiting: make(chan struct{}, 1), release: make(chan struct{})}
	}
	block := func(t *testing.T, s heldStore, c *Controller) {
		done := make(chan error, 1)
		go func() { done <- c.Reserve(context.Background(), "先到的请求") }()
		<-s.waiting
		t.Cleanup(func() {
			close(s.release)
			require.NoError(t, <-done)
		})
	}
	t.Run("共用控制器", func(t *testing.T) {
		s := held(t)
		c, err := NewDurable(Config{RootKey: "订单排查", Version: "v1"}, s)
		require.NoError(t, err)
		block(t, s, c)
		expires(t, func(ctx context.Context) error { return c.Reserve(ctx, "后到的请求") })
	})
	t.Run("共用预算池", func(t *testing.T) {
		s := held(t)
		pool, err := NewDurablePool(PoolConfig{Key: "租户甲"}, s)
		require.NoError(t, err)
		// 运行账本各用独立的 Store，只在池锁上等待。
		c, err := NewDurable(Config{RootKey: "订单排查", Version: "v1"}, newFileStore(t), WithParent(pool))
		require.NoError(t, err)
		other, err := NewDurable(Config{RootKey: "库存盘点", Version: "v1"}, newFileStore(t), WithParent(pool))
		require.NoError(t, err)
		block(t, s, c)
		expires(t, func(ctx context.Context) error { return pool.Freeze(ctx, "额度核查") })
		expires(t, func(ctx context.Context) error { return other.Reserve(ctx, "后到的请求") })
	})
	t.Run("账本与池同一存储", func(t *testing.T) {
		s := held(t)
		poolStore := &s
		pool, err := NewDurablePool(PoolConfig{Key: "租户甲"}, poolStore)
		require.NoError(t, err)
		require.NoError(t, pool.mu.lock(context.Background()))
		defer pool.mu.unlock()
		close(s.release)
		c, err := NewDurable(Config{RootKey: "订单排查", Version: "v1"}, poolStore, WithParent(pool))
		require.NoError(t, err)
		expires(t, func(ctx context.Context) error { return c.Reserve(ctx, "请求") })
	})
}

func (s heldStore) Lock(ctx context.Context, id string) (context.Context, func() error, error) {
	select {
	case s.waiting <- struct{}{}:
	default:
	}
	select {
	case <-s.release:
		return s.Store.Lock(ctx, id)
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
}

// labelledStore 的动态类型含 map：静态类型可比较，比较时却会 panic。
type labelledStore struct {
	durable.Store
	labels map[string]string
}

type tracedStore struct{ durable.Store }

func TestStoreHoldingUncomparableValue(t *testing.T) {
	s := tracedStore{labelledStore{newFileStore(t), map[string]string{"环境": "生产"}}}
	pool, err := NewDurablePool(PoolConfig{Key: "租户甲"}, s)
	require.NoError(t, err)
	c, err := NewDurable(Config{RootKey: "订单排查", Version: "v1"}, s, WithParent(pool))
	require.NoError(t, err)
	require.NoError(t, c.Reserve(context.Background(), "请求"))
	u, err := pool.Snapshot(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, u.ModelRequests)
}

// lostStore 的锁上下文在加锁后即因租约丢失而取消。
type lostStore struct{ durable.Store }

func (s lostStore) Lock(ctx context.Context, id string) (context.Context, func() error, error) {
	lockCtx, unlock, err := s.Store.Lock(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	lockCtx, cancel := context.WithCancelCause(lockCtx)
	cancel(durable.ErrLeaseLost)
	return lockCtx, unlock, nil
}

// 调用方没有取消时，租约丢失要能与取消区分开。
func TestLeaseLossIsReported(t *testing.T) {
	ctx := context.Background()
	lost := lostStore{newFileStore(t)}
	c, err := NewDurable(Config{RootKey: "订单排查", Version: "v1"}, lost)
	require.NoError(t, err)
	require.ErrorIs(t, c.Reserve(ctx, "请求"), durable.ErrLeaseLost)

	pool, err := NewDurablePool(PoolConfig{Key: "租户甲"}, lost)
	require.NoError(t, err)
	require.ErrorIs(t, pool.Freeze(ctx, "额度核查"), durable.ErrLeaseLost)

	// 运行租约在等池锁期间丢失。
	healthy, err := NewDurablePool(PoolConfig{Key: "租户甲"}, newFileStore(t))
	require.NoError(t, err)
	c, err = NewDurable(Config{RootKey: "订单排查", Version: "v1"}, lost, WithParent(healthy))
	require.NoError(t, err)
	_, err = c.Remaining(ctx)
	require.ErrorIs(t, err, durable.ErrLeaseLost)
}
