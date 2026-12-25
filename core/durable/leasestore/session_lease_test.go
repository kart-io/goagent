package leasestore_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/durable/leasestore"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/llm"
)

func newSessionPair(t *testing.T) (*memBackend, *leasestore.Store, *leasestore.SessionStore, *leasestore.Store, *leasestore.SessionStore) {
	t.Helper()
	b := newMemBackend()
	cfg := leasestore.Config{
		Backend:       b,
		LeaseTTL:      200 * time.Millisecond,
		RenewInterval: 30 * time.Millisecond,
		OpTimeout:     50 * time.Millisecond,
		PollInterval:  5 * time.Millisecond,
	}
	rootA, err := leasestore.New(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = rootA.Close(context.Background()) })
	sessA, err := leasestore.NewSessionStore(rootA, b)
	require.NoError(t, err)

	rootB, err := leasestore.New(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = rootB.Close(context.Background()) })
	sessB, err := leasestore.NewSessionStore(rootB, b)
	require.NoError(t, err)

	return b, rootA, sessA, rootB, sessB
}

// D-01 & D-05: 会话支撑的 durable.Store 与 session.Store.Lock 丢失租约后必须取消旧执行者 ctx，
// 双执行者场景下旧执行者感知取消并退出，不再继续提交副作用。
func TestSessionLockLossCancelsOldExecutor(t *testing.T) {
	b, rootA, sessA, _, sessB := newSessionPair(t)
	durA := session.DurableStore(sessA, "s1")
	durB := session.DurableStore(sessB, "s1")

	ctxA, unlockA, err := durA.Lock(context.Background(), "step-1")
	require.NoError(t, err)
	defer func() { require.NoError(t, unlockA()) }()

	var exited atomic.Bool
	doneA := make(chan error, 1)
	go func() {
		<-ctxA.Done()
		exited.Store(true)
		doneA <- context.Cause(ctxA)
	}()

	// 使 A 的租约停止续约并立即过期，B 接管锁。
	rootA.StopRenew(func(leasestore.Lease) bool { return true })
	b.expire(t, leasestore.SessionNS("s1"), session.DurableLockName("step-1"))

	ctxB, unlockB, err := durB.Lock(context.Background(), "step-1")
	require.NoError(t, err)
	defer func() { require.NoError(t, unlockB()) }()
	require.NoError(t, ctxB.Err())

	select {
	case cause := <-doneA:
		require.ErrorIs(t, cause, durable.ErrLeaseLost)
		require.True(t, exited.Load())
	case <-time.After(time.Second):
		t.Fatal("租约被接管后旧执行者的 lockCtx 未取消")
	}

	// 旧执行者即使尝试在脱离取消的上下文中写快照，也会被 fencing 拒绝。
	err = durA.Save(context.WithoutCancel(ctxA), "step-1", &durable.Snapshot{Version: "v1", RunID: "step-1"})
	require.ErrorIs(t, err, durable.ErrLeaseLost)
	// 新执行者正常写入。
	require.NoError(t, durB.Save(ctxB, "step-1", &durable.Snapshot{Version: "v1", RunID: "step-1"}))
}

// D-03: 接管后旧 Recorder 先写对话事件必须因 ErrLeaseLost 被拒，新持有者顺利写入。
func TestSessionRecorderFencingRejectsStaleHolderBeforeNewWrites(t *testing.T) {
	b, rootA, sessA, _, sessB := newSessionPair(t)

	ctxA, unlockA, err := sessA.Lock(context.Background(), "conv", "writer")
	require.NoError(t, err)
	defer func() { require.NoError(t, unlockA()) }()

	recA, _, err := session.OpenRecorder(ctxA, sessA, "conv")
	require.NoError(t, err)

	// A 租约过期，B 接管；此时 B 尚未追加任何事件，A 试图用旧上下文（甚至 WithoutCancel）抢先写入。
	rootA.StopRenew(func(leasestore.Lease) bool { return true })
	b.expire(t, leasestore.SessionNS("conv"), "writer")

	ctxB, unlockB, err := sessB.Lock(context.Background(), "conv", "writer")
	require.NoError(t, err)
	defer func() { require.NoError(t, unlockB()) }()

	recB, _, err := session.OpenRecorder(ctxB, sessB, "conv")
	require.NoError(t, err)

	staleEv, err := session.NewEvent(constants.SessionEventUserMessage, session.MessageData{Message: llm.UserMessage("stale")})
	require.NoError(t, err)
	_, err = recA.Append(context.WithoutCancel(ctxA), staleEv)
	require.ErrorIs(t, err, durable.ErrLeaseLost, "旧持有者抢先写对话事件必须被 fencing 拒绝")

	freshEv, err := session.NewEvent(constants.SessionEventUserMessage, session.MessageData{Message: llm.UserMessage("fresh")})
	require.NoError(t, err)
	_, err = recB.Append(ctxB, freshEv)
	require.NoError(t, err, "新持有者应正常写入而不受旧持有者干扰")

	events, err := sessB.Read(context.Background(), "conv", 0)
	require.NoError(t, err)
	require.Len(t, events, 1)
	require.Contains(t, string(events[0].Data), "fresh")
	require.NotContains(t, string(events[0].Data), "stale")
}
