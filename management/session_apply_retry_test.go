package management_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/session"
	mg "github.com/kart-io/goagent/management"
	mt "github.com/kart-io/goagent/management/internal/managementtest"
)

var errFlakyRead = errors.New("会话日志暂不可读")

// flakySessions 在 failures 归零前让指定日志的读取失败（默认 errFlakyRead），模拟存储抖动或日志损坏。
type flakySessions struct {
	*session.MemoryStore
	logID    atomic.Value
	failures atomic.Int32
	err      error
}

func (s *flakySessions) Read(ctx context.Context, id string, after int64) ([]session.Event, error) {
	if target, _ := s.logID.Load().(string); target == id && s.failures.Add(-1) >= 0 {
		if s.err != nil {
			return nil, s.err
		}
		return nil, errFlakyRead
	}
	return s.MemoryStore.Read(ctx, id, after)
}

type reports struct {
	mu    sync.Mutex
	kinds []string
}

func (r *reports) add(kind string, _ error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.kinds = append(r.kinds, kind)
}

func (r *reports) count(kind string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, k := range r.kinds {
		if k == kind {
			n++
		}
	}
	return n
}

func (r *reports) has(kind string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, k := range r.kinds {
		if k == kind {
			return true
		}
	}
	return false
}

func applyRetryFixture(t *testing.T, sessions session.Store, rep *reports) *mt.Fixture {
	t.Helper()
	f := mt.NewFixture(t)
	cfg := f.Config()
	if sessions != nil {
		cfg.Sessions = sessions
	}
	cfg.Limits = mg.DefaultLimits()
	cfg.Limits.BuildRetryDelay = 10 * time.Millisecond
	if rep != nil {
		cfg.Report = rep.add
	}
	var err error
	f.Service, err = mg.New(cfg)
	require.NoError(t, err)
	return f
}

// forkableSession 准备一个带完整一轮对话、可以分叉的就绪会话。
func forkableSession(t *testing.T, f *mt.Fixture, logs session.Store) mg.Session {
	t.Helper()
	ctx := context.Background()
	se := f.ReadySession(t)
	schema, err := session.NewSchemaEvent()
	require.NoError(t, err)
	start, err := session.NewEvent(constants.SessionEventTurnStart, session.TurnStart{Input: "一"})
	require.NoError(t, err)
	end, err := session.NewEvent(constants.SessionEventTurnEnd, session.TurnEnd{})
	require.NoError(t, err)
	_, err = logs.Append(ctx, se.LogID, 1, schema, start, end)
	require.NoError(t, err)
	se, err = f.Service.GetSession(ctx, f.Actor, se.ID)
	require.NoError(t, err)
	return se
}

func sessionCommand(t *testing.T, f *mt.Fixture, sessionID string) mg.Command {
	t.Helper()
	docs := offlineExecutionDocuments(t, f, "commands", mg.Query{SessionID: sessionID})
	require.Len(t, docs, 1)
	cmd, err := f.Service.GetCommand(context.Background(), f.Actor, docs[0].ID)
	require.NoError(t, err)
	return cmd
}

func setActiveTask(t *testing.T, f *mt.Fixture, id, task string) {
	t.Helper()
	se, err := f.Service.GetSession(context.Background(), f.Actor, id)
	require.NoError(t, err)
	se.ActiveTaskID = task
	se.Revision++
	require.NoError(t, f.Store.Put(context.Background(), "sessions", se))
}

func waitSessionStatus(t *testing.T, f *mt.Fixture, id, status string) {
	t.Helper()
	require.Eventually(t, func() bool {
		cur, err := f.Service.GetSession(context.Background(), f.Actor, id)
		return err == nil && cur.Status == status
	}, 5*time.Second, 5*time.Millisecond, "会话未进入 %s", status)
}

// 会话就绪与命令完成是先后两个事务，会话 ready 后命令可能仍短暂为 pending，须等待而非立即断言。
func waitSessionCommandApplied(t *testing.T, f *mt.Fixture, sessionID string) {
	t.Helper()
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		cmd := sessionCommand(t, f, sessionID)
		require.Equal(c, "applied", cmd.State)
		require.Empty(c, cmd.ErrorKind)
	}, 5*time.Second, 5*time.Millisecond, "会话命令未完成")
}

func TestForkWaitsForSourceTaskInsteadOfAttention(t *testing.T) {
	ctx := context.Background()
	rep := &reports{}
	f := applyRetryFixture(t, nil, rep)
	se := forkableSession(t, f, f.Sessions)
	child, err := f.Service.ForkSession(ctx, f.Actor, mg.ForkSessionRequest{IdempotencyKey: "fork", SessionID: se.ID, ExpectedRevision: se.Revision})
	require.NoError(t, err)
	// 分叉受理后、工作器落地前，源会话开始执行任务。
	setActiveTask(t, f, se.ID, "running")
	f.StartWorker(t)

	require.Never(t, func() bool {
		cur, e := f.Service.GetSession(ctx, f.Actor, child.ID)
		return e != nil || cur.Status != "preparing"
	}, 200*time.Millisecond, 10*time.Millisecond, "源会话忙只能等待，不能转入 attention")
	cmd := sessionCommand(t, f, child.ID)
	require.Equal(t, "pending", cmd.State)
	require.Equal(t, "session_busy", cmd.ErrorKind)
	require.False(t, rep.has("session_apply"), "源会话忙是正常等待，不上报")

	setActiveTask(t, f, se.ID, "")
	waitSessionStatus(t, f, child.ID, "ready")
	waitSessionCommandApplied(t, f, child.ID)
}

func TestSessionApplyRetriesTransientError(t *testing.T) {
	ctx := context.Background()
	logs := &flakySessions{MemoryStore: session.NewMemoryStore()}
	rep := &reports{}
	f := applyRetryFixture(t, logs, rep)
	f.Sessions = logs.MemoryStore
	se := forkableSession(t, f, logs)
	child, err := f.Service.ForkSession(ctx, f.Actor, mg.ForkSessionRequest{IdempotencyKey: "fork", SessionID: se.ID, ExpectedRevision: se.Revision})
	require.NoError(t, err)
	logs.logID.Store(se.LogID)
	logs.failures.Store(3)
	f.StartWorker(t)

	waitSessionStatus(t, f, child.ID, "ready")
	require.Less(t, logs.failures.Load(), int32(0), "应在多次失败后重试成功")
	require.True(t, rep.has("session_apply"), "瞬时故障应上报给宿主")
	require.Equal(t, 1, rep.count("session_apply"), "同一段持续故障只上报一次")
	waitSessionCommandApplied(t, f, child.ID)
}

func TestResetSessionRequeuesAttention(t *testing.T) {
	ctx := context.Background()
	f := applyRetryFixture(t, nil, nil)
	a, _ := f.Register(t)
	se, err := f.Service.CreateSession(ctx, f.Actor, mg.CreateSessionRequest{IdempotencyKey: "collision", AgentID: a.ID})
	require.NoError(t, err)
	foreign, err := session.NewEvent("management/session", "其他会话")
	require.NoError(t, err)
	_, err = f.Sessions.Append(ctx, se.LogID, 0, foreign)
	require.NoError(t, err)

	require.ErrorIs(t, f.Service.ResetSession(ctx, f.Actor, se.ID), mg.ErrManagementConflict, "未进入 attention 的会话不能重置")

	f.StartWorker(t)
	waitSessionStatus(t, f, se.ID, "attention")
	require.Equal(t, "attention", sessionCommand(t, f, se.ID).State)

	// 同租户他人的隔离见 TestSessionOwnerIsolation。
	require.ErrorIs(t, f.Service.ResetSession(ctx, mg.Actor{TenantID: "tenant-b", Subject: "tester"}, se.ID), mg.ErrManagementNotFound, "其他租户不能重置")

	// 原因未排除时重置，命令重跑后仍回到 attention。
	require.NoError(t, f.Service.ResetSession(ctx, f.Actor, se.ID))
	waitSessionStatus(t, f, se.ID, "attention")

	require.NoError(t, f.Sessions.Delete(ctx, se.LogID))
	require.NoError(t, f.Service.ResetSession(ctx, f.Actor, se.ID))
	waitSessionStatus(t, f, se.ID, "ready")
	waitSessionCommandApplied(t, f, se.ID)

	audits := offlineExecutionDocuments(t, f, "audit", mg.Query{})
	resets := 0
	for _, d := range audits {
		var au mg.Audit
		require.NoError(t, json.Unmarshal(d.Data, &au))
		if au.ResourceID == se.ID && au.Operation == "reset" {
			resets++
		}
	}
	require.Equal(t, 2, resets, "每次重置都要留下审计")
}

// 由日志内容决定的失败直接转入 attention，不重试。
func TestSessionApplyFinalFailuresGoToAttention(t *testing.T) {
	tests := []struct {
		name    string
		breakIt func(t *testing.T, f *mt.Fixture, logs *flakySessions, source, child mg.Session)
	}{
		{"源会话不存在", func(t *testing.T, f *mt.Fixture, _ *flakySessions, source, _ mg.Session) {
			doc, err := f.Store.Get(context.Background(), "sessions", f.Actor.TenantID, source.ID)
			require.NoError(t, err)
			require.NoError(t, f.Store.WithinTx(context.Background(), func(tx mg.Tx) error {
				return tx.Delete(context.Background(), "sessions", f.Actor.TenantID, source.ID, doc.Revision)
			}))
		}},
		{"目标日志结构无效", func(_ *testing.T, _ *mt.Fixture, logs *flakySessions, _, child mg.Session) {
			logs.err = session.ErrSessionInvalidLog
			logs.logID.Store(child.LogID)
			logs.failures.Store(1 << 20)
		}},
		{"目标日志与源前缀不一致", func(t *testing.T, _ *mt.Fixture, logs *flakySessions, _, child mg.Session) {
			ev, err := session.NewEvent("management/session", "其他会话")
			require.NoError(t, err)
			_, err = logs.Append(context.Background(), child.LogID, 0, ev)
			require.NoError(t, err)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			logs := &flakySessions{MemoryStore: session.NewMemoryStore()}
			rep := &reports{}
			f := applyRetryFixture(t, logs, rep)
			f.Sessions = logs.MemoryStore
			se := forkableSession(t, f, logs)
			child, err := f.Service.ForkSession(ctx, f.Actor, mg.ForkSessionRequest{IdempotencyKey: "fork", SessionID: se.ID, ExpectedRevision: se.Revision})
			require.NoError(t, err)
			tt.breakIt(t, f, logs, se, child)
			f.StartWorker(t)
			waitSessionStatus(t, f, child.ID, "attention")
			require.Equal(t, "attention", sessionCommand(t, f, child.ID).State)
			require.False(t, rep.has("session_apply"), "确定性失败不走重试上报")
		})
	}
}

func TestResetSessionWithoutCommandConflicts(t *testing.T) {
	ctx := context.Background()
	f := applyRetryFixture(t, nil, nil)
	se := f.ReadySession(t)
	se.Status = "attention"
	se.Revision++
	require.NoError(t, f.Store.Put(ctx, "sessions", se))
	require.ErrorIs(t, f.Service.ResetSession(ctx, f.Actor, se.ID), mg.ErrManagementConflict, "没有停在 attention 的会话命令时不能重置")
	cur, err := f.Service.GetSession(ctx, f.Actor, se.ID)
	require.NoError(t, err)
	require.Equal(t, "attention", cur.Status, "拒绝时会话状态不变")
}

// 会话记录已不存在的遗留命令不能让工作器停在它上面，后面的命令要照常执行。
func TestOrphanSessionCommandDoesNotBlockQueue(t *testing.T) {
	ctx := context.Background()
	create := func(t *testing.T, f *mt.Fixture, agentID, key string) mg.Session {
		t.Helper()
		se, err := f.Service.CreateSession(ctx, f.Actor, mg.CreateSessionRequest{IdempotencyKey: key, AgentID: agentID})
		require.NoError(t, err)
		return se
	}
	tests := []struct {
		name string
		// orphan 返回一个命令仍待处理的会话及其 Agent。
		orphan func(t *testing.T, f *mt.Fixture) (mg.Session, string)
	}{
		{"create_session", func(t *testing.T, f *mt.Fixture) (mg.Session, string) {
			a, _ := f.Register(t)
			return create(t, f, a.ID, "orphan"), a.ID
		}},
		{"fork", func(t *testing.T, f *mt.Fixture) (mg.Session, string) {
			se := forkableSession(t, f, f.Sessions)
			child, err := f.Service.ForkSession(ctx, f.Actor, mg.ForkSessionRequest{IdempotencyKey: "fork", SessionID: se.ID, ExpectedRevision: se.Revision})
			require.NoError(t, err)
			return child, se.AgentID
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rep := &reports{}
			f := applyRetryFixture(t, nil, rep)
			orphan, agentID := tt.orphan(t, f)
			orphanCmd := sessionCommand(t, f, orphan.ID)
			doc, err := f.Store.Get(ctx, "sessions", f.Actor.TenantID, orphan.ID)
			require.NoError(t, err)
			require.NoError(t, f.Store.WithinTx(ctx, func(tx mg.Tx) error {
				return tx.Delete(ctx, "sessions", f.Actor.TenantID, orphan.ID, doc.Revision)
			}))
			next := create(t, f, agentID, "next")

			f.StartWorker(t)
			waitSessionStatus(t, f, next.ID, "ready")
			// GetCommand 按所属会话鉴权，会话没了只能直接读 Store。
			require.EventuallyWithT(t, func(c *assert.CollectT) {
				doc, err := f.Store.Get(ctx, "commands", f.Actor.TenantID, orphanCmd.ID)
				require.NoError(c, err)
				var cur mg.Command
				require.NoError(c, json.Unmarshal(doc.Data, &cur))
				require.Equal(c, "attention", cur.State)
				require.Equal(c, 1, rep.count("session_apply"), "丢弃遗留命令要告知宿主")
			}, 5*time.Second, 5*time.Millisecond)
		})
	}
}
