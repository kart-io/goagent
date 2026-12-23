package leasestore

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
)

const (
	lossTTL       = 600 * time.Millisecond
	lossInterval  = 50 * time.Millisecond
	lossOpTimeout = 200 * time.Millisecond
	// lossValidity 是一次成功续约在本地保持有效的时长。
	lossValidity = lossTTL - lossOpTimeout
)

// renewBackend 的续约与写入结果由用例决定。
type renewBackend struct {
	Backend
	renew        func(ctx context.Context, leases []Lease) ([]Lease, error)
	save         error
	acquireDelay time.Duration
	released     atomic.Int32
}

func (b *renewBackend) AcquireLease(context.Context, Lease, string, time.Duration) (bool, error) {
	time.Sleep(b.acquireDelay)
	return true, nil
}

func (b *renewBackend) ReleaseLease(context.Context, Lease) error {
	b.released.Add(1)
	return nil
}

func (b *renewBackend) RenewLeases(ctx context.Context, leases []Lease, _ time.Duration) ([]Lease, error) {
	return b.renew(ctx, leases)
}

func (b *renewBackend) SaveSnapshots(context.Context, string, []SnapshotWrite, time.Duration) error {
	return b.save
}

func (b *renewBackend) DeleteExpiredLeases(context.Context, time.Duration) error { return nil }

func renewOK(context.Context, []Lease) ([]Lease, error) { return nil, nil }

func renewFails(context.Context, []Lease) ([]Lease, error) { return nil, errors.New("后端不可用") }

func newLossStore(t *testing.T, b Backend) *Store {
	t.Helper()
	s, err := New(Config{Backend: b, LeaseTTL: lossTTL, RenewInterval: lossInterval, OpTimeout: lossOpTimeout, PollInterval: time.Millisecond})
	require.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		defer cancel()
		_ = s.Close(ctx)
	})
	return s
}

func requireLost(t *testing.T, ctx context.Context, within time.Duration) {
	t.Helper()
	select {
	case <-ctx.Done():
		require.ErrorIs(t, context.Cause(ctx), durable.ErrLeaseLost)
	case <-time.After(within):
		t.Fatalf("%v 内锁 ctx 未取消", within)
	}
}

func requireHeld(t *testing.T, ctx context.Context, during time.Duration) {
	t.Helper()
	select {
	case <-ctx.Done():
		t.Fatalf("锁 ctx 被误取消：%v", context.Cause(ctx))
	case <-time.After(during):
	}
}

func TestLockContextFollowsRenewal(t *testing.T) {
	var failed atomic.Bool
	cases := []struct {
		name  string
		renew func(context.Context, []Lease) ([]Lease, error)
		// lostWithin 为 0 表示 ctx 须在两个 TTL 内保持有效。
		lostWithin time.Duration
		// releases 是解锁时应发起的后端释放次数。
		releases int32
	}{
		{name: "续约成功持续有效", renew: renewOK, releases: 1},
		{name: "单次续约报错不取消", renew: func(context.Context, []Lease) ([]Lease, error) {
			if failed.CompareAndSwap(false, true) {
				return renewFails(context.Background(), nil)
			}
			return nil, nil
		}, releases: 1},
		{name: "确认丢失立即取消", renew: func(_ context.Context, l []Lease) ([]Lease, error) { return l, nil }, lostWithin: lossValidity / 2},
		{name: "持续报错到本地有效期届满", renew: renewFails, lostWithin: lossTTL},
		{name: "续约挂起到本地有效期届满", renew: func(ctx context.Context, _ []Lease) ([]Lease, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}, lostWithin: lossTTL},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := &renewBackend{renew: c.renew}
			s := newLossStore(t, b)
			ctx, unlock, err := s.Lock(context.Background(), "run")
			require.NoError(t, err)
			if c.lostWithin == 0 {
				requireHeld(t, ctx, 2*lossTTL)
				require.NoError(t, s.Save(context.Background(), "run", snapshotForTest()))
			} else {
				requireLost(t, ctx, c.lostWithin)
				require.ErrorIs(t, s.Save(context.Background(), "run", snapshotForTest()), durable.ErrLeaseLost)
			}
			require.NoError(t, unlock())
			require.Equal(t, c.releases, b.released.Load())
			requireIdle(t, s)
		})
	}
}

// 有效期从获取调用发起时计算：返回路径上的延迟不能算作有效期。
func TestLocalValidityCountsFromRequestStart(t *testing.T) {
	const delay = 150 * time.Millisecond
	s := newLossStore(t, &renewBackend{renew: renewFails, acquireDelay: delay})
	start := time.Now()
	ctx, unlock, err := s.Lock(context.Background(), "run")
	require.NoError(t, err)
	defer func() { require.NoError(t, unlock()) }()
	requireLost(t, ctx, lossTTL)
	require.Less(t, time.Since(start), lossValidity+delay*2/3)
}

func TestRejectedSaveCancelsLockContext(t *testing.T) {
	b := &renewBackend{renew: renewOK, save: durable.ErrLeaseLost}
	s := newLossStore(t, b)
	ctx, unlock, err := s.Lock(context.Background(), "run")
	require.NoError(t, err)
	require.ErrorIs(t, s.Save(context.Background(), "run", snapshotForTest()), durable.ErrLeaseLost)
	requireLost(t, ctx, time.Millisecond)
	require.NoError(t, unlock())
	require.EqualValues(t, 1, b.released.Load(), "写入被拒时后端可达，仍按令牌释放")
}

// 解锁与返回丢失的在途续约反复并发，由 -race 检查数据竞争。
func TestUnlockRacingLostRenewal(t *testing.T) {
	b := &renewBackend{renew: func(_ context.Context, l []Lease) ([]Lease, error) { return l, nil }}
	s, err := New(Config{Backend: b, LeaseTTL: lossTTL, RenewInterval: 50 * time.Microsecond, OpTimeout: lossOpTimeout, PollInterval: time.Millisecond})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close(context.Background())) })
	for i := range 1000 {
		ctx, unlock, err := s.Lock(context.Background(), "run")
		require.NoError(t, err)
		time.Sleep(time.Duration(i%5) * 20 * time.Microsecond)
		require.NoError(t, unlock())
		require.Error(t, ctx.Err(), "解锁后 ctx 须结束")
	}
	requireIdle(t, s)
}

func TestUnlockCancelsLockContextWithoutLeaseLost(t *testing.T) {
	s := newLossStore(t, &renewBackend{renew: renewOK})
	ctx, unlock, err := s.Lock(context.Background(), "run")
	require.NoError(t, err)
	require.NoError(t, unlock())
	require.ErrorIs(t, context.Cause(ctx), context.Canceled)
}

func TestCloseTimeoutCancelsHolders(t *testing.T) {
	s := newLossStore(t, &renewBackend{renew: renewOK})
	ctx, _, err := s.Lock(context.Background(), "run")
	require.NoError(t, err)
	closeCtx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, s.Close(closeCtx), context.DeadlineExceeded)
	requireLost(t, ctx, time.Millisecond)
}

// 持锁期间的调用在租约丢失后失败时，调用方须能按 ErrLeaseLost 识别。
func TestCallsOnLostLockReportLeaseLost(t *testing.T) {
	lost, cancel := context.WithCancelCause(context.Background())
	cancel(durable.ErrLeaseLost)
	s := newLossStore(t, &ctxBackend{&renewBackend{renew: renewOK}})

	_, err := s.Load(lost, "a")
	require.ErrorIs(t, err, durable.ErrLeaseLost)
	_, _, err = s.Lock(lost, "b")
	require.ErrorIs(t, err, durable.ErrLeaseLost)
}

// ctxBackend 的读取只反映 ctx 状态。
type ctxBackend struct{ *renewBackend }

func (b *ctxBackend) LoadSnapshot(ctx context.Context, _, _ string) ([]byte, bool, error) {
	return nil, false, ctx.Err()
}
