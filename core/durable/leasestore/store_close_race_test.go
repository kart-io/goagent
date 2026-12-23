package leasestore

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCloseTimeoutRejectsInFlightAcquireAndConcurrentCloseWaits(t *testing.T) {
	var mu sync.Mutex
	held := false
	backend := &stubBackend{
		acquire: func(_ context.Context, _ Lease) (bool, error) {
			mu.Lock()
			defer mu.Unlock()
			if held {
				return false, nil
			}
			held = true
			return true, nil
		},
	}
	s, err := New(Config{Backend: backend, LeaseTTL: time.Minute, PollInterval: time.Millisecond})
	require.NoError(t, err)

	// 协程 A 持有租约，协程 B 进入 gate 等待。
	_, unlockA, err := s.Lock(context.Background(), "id1")
	require.NoError(t, err)

	bDone := make(chan error, 1)
	go func() {
		_, unlockB, err := s.Lock(context.Background(), "id1")
		if unlockB != nil {
			_ = unlockB()
		}
		bDone <- err
	}()

	// 等待 B 进入 gate。
	require.Eventually(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		g := s.gates[key("", "id1")]
		return g != nil && g.refs >= 2
	}, time.Second, time.Millisecond)

	// 首次 Close(shortTimeout) 进入等待后，再发起第二个并发 Close：第二个须等首次清理完成后才返回。
	closeCtx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	closeErr1 := make(chan error, 1)
	go func() { closeErr1 <- s.Close(closeCtx) }()

	require.Eventually(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.closed
	}, time.Second, time.Millisecond)

	closeErr2 := make(chan error, 1)
	go func() { closeErr2 <- s.Close(context.Background()) }()

	require.ErrorIs(t, <-closeErr1, context.DeadlineExceeded)
	require.NoError(t, <-closeErr2)

	// Close 完成后，在途的协程 B 必须收到 ErrClosed，不能获得无续约保护的新租约。
	select {
	case err := <-bDone:
		require.ErrorIs(t, err, ErrClosed)
	case <-time.After(time.Second):
		t.Fatal("in-flight Lock did not return ErrClosed after Close")
	}

	require.NoError(t, unlockA())
}

func TestCloseBackgroundUnblocksPollingAcquireWithoutDeadlock(t *testing.T) {
	// 后端租约持续被他进程占用（AcquireLease 恒返回 false），在途 Lock 轮询时调用无超时的 Close(Background)
	// 必须立即唤醒并让 Lock 返回 ErrClosed，不得与 holders.Wait() 互锁。
	backend := &stubBackend{
		acquire: func(_ context.Context, _ Lease) (bool, error) { return false, nil },
	}
	s, err := New(Config{Backend: backend, LeaseTTL: time.Minute, PollInterval: time.Millisecond})
	require.NoError(t, err)

	lockErr := make(chan error, 1)
	go func() {
		_, unlock, err := s.Lock(context.Background(), "remote-held")
		if unlock != nil {
			_ = unlock()
		}
		lockErr <- err
	}()

	require.Eventually(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.gates[key("", "remote-held")] != nil
	}, time.Second, time.Millisecond)

	closeDone := make(chan error, 1)
	go func() { closeDone <- s.Close(context.Background()) }()

	select {
	case err := <-closeDone:
		require.NoError(t, err)
	case <-time.After(time.Second):
		t.Fatal("Close(context.Background()) deadlocked with polling acquire")
	}
	require.ErrorIs(t, <-lockErr, ErrClosed)
}

func TestCloseTimeoutReportsOnceThroughOnError(t *testing.T) {
	tests := []struct {
		name       string
		holdLock   bool
		wantReport int
	}{
		{"仍有持有者时超时上报一次", true, 1},
		{"无持有者时不上报", false, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var mu sync.Mutex
			var ops []string
			b := &stubBackend{acquire: func(context.Context, Lease) (bool, error) { return true, nil }}
			s, err := New(Config{
				Backend: b, LeaseTTL: time.Minute, PollInterval: time.Millisecond,
				OnError: func(op string, err error) {
					mu.Lock()
					defer mu.Unlock()
					if op == "close" {
						require.ErrorIs(t, err, context.DeadlineExceeded)
					}
					ops = append(ops, op)
				},
			})
			require.NoError(t, err)

			var unlock func() error
			if tt.holdLock {
				_, unlock, err = s.Lock(context.Background(), "id1")
				require.NoError(t, err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			defer cancel()
			err = s.Close(ctx)
			if tt.holdLock {
				require.ErrorIs(t, err, context.DeadlineExceeded)
				require.NoError(t, unlock())
			} else {
				require.NoError(t, err)
			}
			// 后续 Close 不重复上报。
			require.NoError(t, s.Close(context.Background()))

			mu.Lock()
			defer mu.Unlock()
			n := 0
			for _, op := range ops {
				if op == "close" {
					n++
				}
			}
			require.Equal(t, tt.wantReport, n)
		})
	}
}
