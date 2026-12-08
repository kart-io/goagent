package management_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	mg "github.com/kart-io/goagent/management"
	mt "github.com/kart-io/goagent/management/internal/managementtest"
)

func countKind(t *testing.T, f *mt.Fixture, kind string, match func(map[string]any) bool) int {
	t.Helper()
	docs, err := f.Store.List(context.Background(), kind, mg.Selection{TenantID: f.Actor.TenantID, Visibility: mg.Visibility{All: true}})
	require.NoError(t, err)
	n := 0
	for _, d := range docs {
		var m map[string]any
		require.NoError(t, json.Unmarshal(d.Data, &m))
		if match(m) {
			n++
		}
	}
	return n
}

// 并发以同一 contextId 取会话：所有调用拿到同一个会话，只有一条创建命令与一条创建审计。
func TestContextSessionConcurrentCreate(t *testing.T) {
	f := mt.NewFixture(t)
	ag, _ := f.Register(t)
	ctx := context.Background()
	const n = 32
	ids := make([]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			se, err := f.Service.ContextSession(ctx, f.Actor, ag.ID, "conv")
			ids[i], errs[i] = se.ID, err
		}()
	}
	close(start)
	wg.Wait()
	for i := range n {
		require.NoError(t, errs[i])
		require.Equal(t, ids[0], ids[i])
	}
	se, err := f.Service.GetSession(ctx, f.Actor, ids[0])
	require.NoError(t, err)
	require.Equal(t, "conv", se.ContextID)
	require.Equal(t, f.Actor.Subject, se.Owner)
	require.Equal(t, "management/session/"+se.ID, se.LogID)
	require.Equal(t, 1, countKind(t, f, "sessions", func(map[string]any) bool { return true }))
	require.Equal(t, 1, countKind(t, f, "commands", func(m map[string]any) bool { return m["kind"] == "create_session" }))
	require.Equal(t, 1, countKind(t, f, "audit", func(m map[string]any) bool {
		return m["resource_type"] == "sessions" && m["operation"] == "create"
	}))
}

// 会话 ID 按 Subject、agent 与 contextId 各自独立推导，任一不同都得到不同会话；租户只作分区。
func TestContextSessionKeying(t *testing.T) {
	f := mt.NewFixture(t)
	ag, _ := f.Register(t)
	ctx := context.Background()
	get := func(a mg.Actor, contextID string) string {
		t.Helper()
		se, err := f.Service.ContextSession(ctx, a, ag.ID, contextID)
		require.NoError(t, err)
		return se.ID
	}
	base := get(f.Actor, "ab")
	require.Equal(t, base, get(f.Actor, "ab"))
	require.NotEqual(t, base, get(f.Actor, "abc"))
	require.NotEqual(t, base, get(mg.Actor{TenantID: f.Actor.TenantID, Subject: "other"}, "ab"))
	// 简单拼接会让 ("tester","ab") 与 ("testera","b") 撞到同一个键。
	require.NotEqual(t, base, get(mg.Actor{TenantID: f.Actor.TenantID, Subject: f.Actor.Subject + "a"}, "b"))
	// 相邻字段 agent 与 contextId 之间同样不能挪动边界：("tester", ag, ag+"x") 与 ("tester"+ag, ag, "x") 直接拼接相同。
	shifted := get(f.Actor, ag.ID+"x")
	require.NotEqual(t, shifted, get(mg.Actor{TenantID: f.Actor.TenantID, Subject: f.Actor.Subject + ag.ID}, "x"))
	require.True(t, strings.HasPrefix(base, "a2a."))
}

// contextId 为空或超过 256 字节时拒绝且不落库；agent 被停用时返回冲突而非不存在。
func TestContextSessionRejections(t *testing.T) {
	f := mt.NewFixture(t)
	ag, _ := f.Register(t)
	ctx := context.Background()
	for _, id := range []string{"", strings.Repeat("x", mg.MaxContextIDBytes+1)} {
		_, err := f.Service.ContextSession(ctx, f.Actor, ag.ID, id)
		require.ErrorIs(t, err, mg.ErrManagementInvalid, "len=%d", len(id))
	}
	_, err := f.Service.ContextSession(ctx, f.Actor, "missing", "conv")
	require.ErrorIs(t, err, mg.ErrManagementNotFound)
	require.Zero(t, countKind(t, f, "sessions", func(map[string]any) bool { return true }))

	_, err = f.Service.ContextSession(ctx, f.Actor, ag.ID, strings.Repeat("x", mg.MaxContextIDBytes))
	require.NoError(t, err)

	cur, err := f.Service.GetAgent(ctx, f.Actor, ag.ID)
	require.NoError(t, err)
	_, err = f.Service.SetAgentEnabled(ctx, f.Actor, mg.SetEnabledRequest{IdempotencyKey: "off", AgentID: ag.ID, Enabled: false, ExpectedRevision: cur.Revision})
	require.NoError(t, err)
	_, err = f.Service.ContextSession(ctx, f.Actor, ag.ID, "new")
	require.ErrorIs(t, err, mg.ErrManagementConflict)
}

// ContextTask 只返回调用方经 contextId 建立的会话下、由调用方提交且属于该 agent 的任务，其余一律按不存在处理。
func TestContextTaskOwnership(t *testing.T) {
	f := mt.NewFixture(t)
	// ReadySession 自带一次性工作器，须在常驻工作器启动前调用。
	plain := f.ReadySession(t)
	ag, _ := f.Register(t)
	f.StartWorker(t)
	ctx := context.Background()
	se, err := f.Service.ContextSession(ctx, f.Actor, ag.ID, "conv")
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		cur, err := f.Service.GetSession(ctx, f.Actor, se.ID)
		return err == nil && cur.Status == "ready"
	}, 5*time.Second, 5*time.Millisecond)
	owned, err := f.Service.SubmitTask(ctx, f.Actor, mg.SubmitTaskRequest{IdempotencyKey: "owned", SessionID: se.ID, Input: []byte(`"x"`)})
	require.NoError(t, err)

	unowned, err := f.Service.SubmitTask(ctx, f.Actor, mg.SubmitTaskRequest{IdempotencyKey: "plain", SessionID: plain.ID, Input: []byte(`"x"`)})
	require.NoError(t, err)
	// 同租户的其他主体经管理接口往本会话里提交任务：会话归属对得上，任务却不是调用方提交的。
	intruded, err := f.Service.SubmitTask(ctx, mg.Actor{TenantID: f.Actor.TenantID, Subject: "bob"}, mg.SubmitTaskRequest{IdempotencyKey: "intrude", SessionID: se.ID, Input: []byte(`"y"`)})
	require.NoError(t, err)

	task, got, err := f.Service.ContextTask(ctx, f.Actor, ag.ID, owned.ID)
	require.NoError(t, err)
	require.Equal(t, owned.ID, task.ID)
	require.Equal(t, "conv", got.ContextID)

	for _, tt := range []struct {
		name  string
		actor mg.Actor
		agent string
		id    string
	}{
		{"其他 Subject", mg.Actor{TenantID: f.Actor.TenantID, Subject: "bob"}, ag.ID, owned.ID},
		{"其他租户", mg.Actor{TenantID: "tenant-b", Subject: f.Actor.Subject}, ag.ID, owned.ID},
		{"其他 agent", f.Actor, "other-agent", owned.ID},
		{"同 agent 下没有创建者映射的会话", f.Actor, ag.ID, unowned.ID},
		{"不存在的任务", f.Actor, ag.ID, "missing"},
		{"他人提交到本会话的任务", f.Actor, ag.ID, intruded.ID},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := f.Service.ContextTask(ctx, tt.actor, tt.agent, tt.id)
			require.ErrorIs(t, err, mg.ErrManagementNotFound)
		})
	}
}

// 宿主 Authorizer 拒绝读取时，他人的任务、自己无权读的任务与不存在的任务都得到同一个“不存在”：
// 拒绝与否不能用来探测资源是否存在。
func TestContextTaskHidesOthersUnderDenyingAuthorizer(t *testing.T) {
	f := mt.NewFixture(t)
	ag, _ := f.Register(t)
	cfg := f.Config()
	denied := map[string]bool{"bob": true, "carol": true}
	cfg.Authorizer = &offlineQueryPolicy{authorize: func(a mg.Actor, action string, ref mg.ResourceRef) error {
		if ref.TenantID != a.TenantID {
			return mg.ErrManagementNotFound
		}
		if denied[a.Subject] && (action == "task.read" || action == "session.read") {
			return mg.ErrManagementForbidden
		}
		return nil
	}}
	svc, err := mg.New(cfg)
	require.NoError(t, err)
	ctx := context.Background()
	taskIn := func(owner mg.Actor, id string) {
		t.Helper()
		se, err := svc.ContextSession(ctx, owner, ag.ID, "conv")
		require.NoError(t, err)
		require.NoError(t, f.Store.Put(ctx, "tasks", mg.Task{Meta: offlineQueryMeta(id, owner.TenantID), AgentID: ag.ID, SessionID: se.ID, Actor: owner}))
	}
	carol := mg.Actor{TenantID: f.Actor.TenantID, Subject: "carol"}
	taskIn(f.Actor, "tester-task")
	taskIn(carol, "carol-task")

	bob := mg.Actor{TenantID: f.Actor.TenantID, Subject: "bob"}
	for _, id := range []string{"tester-task", "missing"} {
		_, _, err := svc.ContextTask(ctx, bob, ag.ID, id)
		require.ErrorIs(t, err, mg.ErrManagementNotFound, id)
	}
	_, _, err = svc.ContextTask(ctx, carol, ag.ID, "carol-task")
	require.ErrorIs(t, err, mg.ErrManagementNotFound, "归属确认后仍须经过授权")
	_, _, err = svc.ContextTask(ctx, f.Actor, ag.ID, "tester-task")
	require.NoError(t, err)

	// 任务记录的 agent 与会话不一致时同样不承认。
	se, err := svc.ContextSession(ctx, f.Actor, ag.ID, "conv")
	require.NoError(t, err)
	require.NoError(t, f.Store.Put(ctx, "tasks", mg.Task{Meta: offlineQueryMeta("forged-task", f.Actor.TenantID), AgentID: "other-agent", SessionID: se.ID, Actor: f.Actor}))
	_, _, err = svc.ContextTask(ctx, f.Actor, ag.ID, "forged-task")
	require.ErrorIs(t, err, mg.ErrManagementNotFound)
}

// 无 session.write 权限的调用方不能经 contextId 建会话，也不会留下记录。
func TestContextSessionRequiresSessionWrite(t *testing.T) {
	f := mt.NewFixture(t)
	ag, _ := f.Register(t)
	cfg := f.Config()
	cfg.Authorizer = &offlineQueryPolicy{authorize: func(a mg.Actor, action string, _ mg.ResourceRef) error {
		if a.Subject == "reader" && action == "session.write" {
			return mg.ErrManagementForbidden
		}
		return nil
	}}
	svc, err := mg.New(cfg)
	require.NoError(t, err)
	_, err = svc.ContextSession(context.Background(), mg.Actor{TenantID: f.Actor.TenantID, Subject: "reader"}, ag.ID, "conv")
	require.ErrorIs(t, err, mg.ErrManagementForbidden)
	require.Zero(t, countKind(t, f, "sessions", func(map[string]any) bool { return true }))
}

// 会话记录的归属字段被改写后不再被承认：键能对上也按不存在处理，且不会另建会话。
func TestContextSessionRejectsTamperedRecord(t *testing.T) {
	for _, tt := range []struct {
		name   string
		tamper func(*mg.Session)
	}{
		{"owner 被改写", func(se *mg.Session) { se.Owner = "mallory" }},
		{"agent 被改写", func(se *mg.Session) { se.AgentID = "other-agent" }},
		{"contextId 被改写", func(se *mg.Session) { se.ContextID = "other" }},
		{"contextId 被清空", func(se *mg.Session) { se.ContextID = "" }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := mt.NewFixture(t)
			ag, _ := f.Register(t)
			ctx := context.Background()
			se, err := f.Service.ContextSession(ctx, f.Actor, ag.ID, "conv")
			require.NoError(t, err)
			tt.tamper(&se)
			require.NoError(t, f.Store.Put(ctx, "sessions", se))
			_, err = f.Service.ContextSession(ctx, f.Actor, ag.ID, "conv")
			require.ErrorIs(t, err, mg.ErrManagementNotFound)
			require.Equal(t, 1, countKind(t, f, "sessions", func(map[string]any) bool { return true }))
		})
	}
}
