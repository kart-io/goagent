package memory

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/interfaces"
)

// 时钟在持锁时读取：后提交的写入不会带更早的时间戳，Updated 不早于 Created。
func TestPutReadsClockInCommitOrder(t *testing.T) {
	ctx := context.Background()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int64
	s := New(WithClock(interfaces.ClockFunc(func() time.Time {
		n := calls.Add(1)
		if n == 1 {
			close(entered)
			<-release
		}
		return base.Add(time.Duration(n) * time.Second)
	})))
	first, second := make(chan error, 1), make(chan error, 1)
	go func() { first <- s.Put(ctx, nil, "城市", "上海") }()
	<-entered
	go func() { second <- s.Put(ctx, nil, "城市", "杭州") }()
	select {
	case err := <-second:
		second <- err
	case <-time.After(100 * time.Millisecond): // 第二次写入在等第一次写入的锁
	}
	close(release)
	require.NoError(t, <-first)
	require.NoError(t, <-second)
	got, err := s.Get(ctx, nil, "城市")
	require.NoError(t, err)
	require.Equal(t, "杭州", got.Value)
	require.False(t, got.Updated.Before(got.Created), "Created=%v Updated=%v", got.Created, got.Updated)
}
