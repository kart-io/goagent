package leasestore

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// slowBackend 的释放与续约都阻塞到 ctx 结束，模拟后端无响应。
type slowBackend struct {
	Backend
	released atomic.Int32
	renewing atomic.Int32
}

func (b *slowBackend) AcquireLease(context.Context, Lease, string, time.Duration) (bool, error) {
	return true, nil
}

func (b *slowBackend) ReleaseLease(ctx context.Context, _ Lease) error {
	b.released.Add(1)
	<-ctx.Done()
	return ctx.Err()
}

func (b *slowBackend) RenewLeases(ctx context.Context, _ []Lease, _ time.Duration) ([]Lease, error) {
	b.renewing.Add(1)
	<-ctx.Done()
	return nil, ctx.Err()
}

func (b *slowBackend) DeleteExpiredLeases(context.Context, time.Duration) error { return nil }

func TestCloseSlowBackendStaysWithinBudget(t *testing.T) {
	const opTimeout = 100 * time.Millisecond
	tests := []struct {
		name   string
		leases int
		wait   time.Duration // Close 的 ctx 超时，即等待持有者的上限
		// maxTotal 留足调度余量，仍远低于逐个释放 8 个租约的 20ms+8×opTimeout。
		maxTotal time.Duration
		// 首个释放耗尽预算后，剩余租约应上报为预算用尽而不再尝试。
		wantExhausted string
	}{
		{name: "单个租约", leases: 1, wait: 20 * time.Millisecond, maxTotal: 20*time.Millisecond + 4*opTimeout},
		{name: "多个租约共享一份释放预算", leases: 8, wait: 20 * time.Millisecond, maxTotal: 20*time.Millisecond + 4*opTimeout, wantExhausted: "释放预算用尽，7 个租约未释放"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := &slowBackend{}
			var mu sync.Mutex
			var reports []string
			var messages []string
			s, err := New(Config{
				Backend: b, LeaseTTL: time.Minute, OpTimeout: opTimeout, PollInterval: time.Millisecond,
				OnError: func(op string, err error) {
					mu.Lock()
					reports = append(reports, op)
					messages = append(messages, err.Error())
					mu.Unlock()
				},
			})
			require.NoError(t, err)
			for i := range tt.leases {
				_, _, err := s.Lock(context.Background(), string(rune('a'+i)))
				require.NoError(t, err)
			}

			ctx, cancel := context.WithTimeout(context.Background(), tt.wait)
			defer cancel()
			start := time.Now()
			require.ErrorIs(t, s.Close(ctx), context.DeadlineExceeded)
			elapsed := time.Since(start)

			require.Less(t, elapsed, tt.maxTotal, "关停耗时不得随租约数线性放大")
			mu.Lock()
			defer mu.Unlock()
			require.Contains(t, reports, "close")
			require.EqualValues(t, 1, b.released.Load(), "预算耗尽后不得继续逐个释放")
			exhausted := false
			for _, m := range messages {
				if strings.Contains(m, "释放预算用尽") {
					exhausted = true
					require.Contains(t, m, tt.wantExhausted)
				}
			}
			require.Equal(t, tt.wantExhausted != "", exhausted)
		})
	}
}

func TestCloseCancelsInFlightRenew(t *testing.T) {
	const opTimeout = 2 * time.Second
	b := &slowBackend{}
	s, err := New(Config{Backend: b, LeaseTTL: time.Minute, RenewInterval: 10 * time.Millisecond, OpTimeout: opTimeout, PollInterval: time.Millisecond})
	require.NoError(t, err)
	_, _, err = s.Lock(context.Background(), "a")
	require.NoError(t, err)
	require.Eventually(t, func() bool { return b.renewing.Load() > 0 }, time.Second, time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	start := time.Now()
	require.ErrorIs(t, s.Close(ctx), context.DeadlineExceeded)
	// 续约调用卡在后端时，Close 不能再等满 OpTimeout；释放阶段自身最多再占一份 OpTimeout，故只验证续约这一段被取消。
	require.Less(t, time.Since(start), opTimeout+500*time.Millisecond)
	require.Equal(t, int32(1), b.released.Load(), "仍须尝试释放剩余租约")
}
