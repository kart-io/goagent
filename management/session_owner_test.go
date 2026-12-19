package management_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/session"
	mg "github.com/kart-io/goagent/management"
	mt "github.com/kart-io/goagent/management/internal/managementtest"
)

func sessionIDs(p mg.Page[mg.Session]) []string {
	ids := make([]string, 0, len(p.Items))
	for _, se := range p.Items {
		ids = append(ids, se.ID)
	}
	return ids
}

// 同租户的其他主体不能经管理接口读取、分叉、删除他人的会话或往其中提交任务；
// 列表不返回这些会话与任务；不属于任何主体的会话不受影响。
func TestSessionOwnerIsolation(t *testing.T) {
	ctx := context.Background()
	f := mt.NewFixture(t)
	plain := f.ReadySession(t)
	ag, _ := f.Register(t)
	f.StartWorker(t)
	owner := f.Actor
	bob := mg.Actor{TenantID: owner.TenantID, Subject: "bob"}

	se, err := f.Service.ContextSession(ctx, owner, ag.ID, "conv")
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		se, err = f.Service.GetSession(ctx, owner, se.ID)
		return err == nil && se.Status == "ready"
	}, 5*time.Second, 5*time.Millisecond)
	schema, err := session.NewSchemaEvent()
	require.NoError(t, err)
	start, err := session.NewEvent(constants.SessionEventTurnStart, session.TurnStart{Input: "一"})
	require.NoError(t, err)
	end, err := session.NewEvent(constants.SessionEventTurnEnd, session.TurnEnd{})
	require.NoError(t, err)
	_, err = f.Sessions.Append(ctx, se.LogID, 1, schema, start, end)
	require.NoError(t, err)

	sessionOps := []struct {
		name string
		call func(a mg.Actor) error
	}{
		{"读取会话", func(a mg.Actor) error { _, e := f.Service.GetSession(ctx, a, se.ID); return e }},
		{"读取历史", func(a mg.Actor) error {
			_, e := f.Service.History(ctx, a, mg.HistoryRequest{SessionID: se.ID})
			return e
		}},
		{"分叉", func(a mg.Actor) error {
			_, e := f.Service.ForkSession(ctx, a, mg.ForkSessionRequest{IdempotencyKey: "bob-fork", SessionID: se.ID, ExpectedRevision: se.Revision})
			return e
		}},
		{"删除", func(a mg.Actor) error { return f.Service.DeleteSession(ctx, a, se.ID) }},
		{"重置", func(a mg.Actor) error { return f.Service.ResetSession(ctx, a, se.ID) }},
		{"提交任务", func(a mg.Actor) error {
			_, e := f.Service.SubmitTask(ctx, a, mg.SubmitTaskRequest{IdempotencyKey: "bob-submit", SessionID: se.ID, Input: []byte(`"y"`)})
			return e
		}},
	}
	for _, op := range sessionOps {
		t.Run(op.name, func(t *testing.T) {
			require.ErrorIs(t, op.call(bob), mg.ErrManagementNotFound)
		})
	}

	_, err = f.Service.GetSession(ctx, bob, plain.ID)
	require.NoError(t, err, "无主会话仍对同租户可见")
	page, err := f.Service.ListSessions(ctx, bob, mg.Query{})
	require.NoError(t, err)
	require.Contains(t, sessionIDs(page), plain.ID)
	require.NotContains(t, sessionIDs(page), se.ID)
	page, err = f.Service.ListSessions(ctx, owner, mg.Query{})
	require.NoError(t, err)
	require.Contains(t, sessionIDs(page), se.ID)

	child, err := f.Service.ForkSession(ctx, owner, mg.ForkSessionRequest{IdempotencyKey: "owner-fork", SessionID: se.ID, ExpectedRevision: se.Revision})
	require.NoError(t, err)
	require.Equal(t, owner.Subject, child.Owner, "分叉出的会话复制了源会话历史，归属不变")
	require.Empty(t, child.ContextID)
	_, err = f.Service.GetSession(ctx, bob, child.ID)
	require.ErrorIs(t, err, mg.ErrManagementNotFound)

	task, err := f.Service.SubmitTask(ctx, owner, mg.SubmitTaskRequest{IdempotencyKey: "owned", SessionID: se.ID, Input: []byte(`"x"`)})
	require.NoError(t, err)
	_, err = f.Service.GetTask(ctx, bob, task.ID)
	require.ErrorIs(t, err, mg.ErrManagementNotFound)
	_, err = f.Service.CancelTask(ctx, bob, mg.CancelTaskRequest{IdempotencyKey: "bob-cancel", TaskID: task.ID, ExpectedRevision: task.Revision})
	require.ErrorIs(t, err, mg.ErrManagementNotFound)
	tasks, err := f.Service.ListTasks(ctx, bob, mg.Query{})
	require.NoError(t, err)
	require.False(t, slices.ContainsFunc(tasks.Items, func(x mg.Task) bool { return x.ID == task.ID }))
	_, err = f.Service.GetTask(ctx, owner, task.ID)
	require.NoError(t, err)
}

// 所属会话已不存在的任务无从判断 owner：详情按不存在拒绝，列表只跳过这一项而不整页失败。
func TestOrphanTaskHiddenWithoutFailingList(t *testing.T) {
	ctx := context.Background()
	f := mt.NewFixture(t)
	meta := func(id string) mg.Meta {
		return mg.Meta{ID: id, TenantID: f.Actor.TenantID, Revision: 1, CreatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	}
	require.NoError(t, f.Store.Put(ctx, "sessions", mg.Session{Meta: meta("alive")}))
	require.NoError(t, f.Store.Put(ctx, "tasks", mg.Task{Meta: meta("orphan"), SessionID: "gone", State: mg.Succeeded}))
	require.NoError(t, f.Store.Put(ctx, "tasks", mg.Task{Meta: meta("visible"), SessionID: "alive", State: mg.Succeeded}))

	_, err := f.Service.GetTask(ctx, f.Actor, "orphan")
	require.ErrorIs(t, err, mg.ErrManagementNotFound)
	page, err := f.Service.ListTasks(ctx, f.Actor, mg.Query{})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.Equal(t, "visible", page.Items[0].ID)
}

// 有主会话下的审批、命令与运行记录同样只对 owner 可见，他人的审批决定与任务恢复按不存在拒绝。
func TestSessionOwnerIsolatesChildResources(t *testing.T) {
	ctx := context.Background()
	f := mt.NewFixture(t)
	owner, bob := f.Actor, mg.Actor{TenantID: f.Actor.TenantID, Subject: "bob"}
	meta := func(id string) mg.Meta {
		return mg.Meta{ID: id, TenantID: f.Actor.TenantID, Revision: 1, CreatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	}
	for kind, value := range map[string]any{
		"sessions":  mg.Session{Meta: meta("owned"), AgentID: "agent", LogID: "log", Owner: owner.Subject},
		"tasks":     mg.Task{Meta: meta("task"), AgentID: "agent", SessionID: "owned", State: mg.WaitingInput},
		"approvals": mg.Approval{Meta: meta("approval"), AgentID: "agent", SessionID: "owned", TaskID: "task", CommandID: "command"},
		"commands":  mg.Command{Meta: meta("command"), TaskID: "task", SessionID: "owned", State: "applied"},
	} {
		require.NoError(t, f.Store.Put(ctx, kind, value))
	}
	for _, tc := range []struct {
		name  string
		query func(mg.Actor) error
	}{
		{"审批详情", func(a mg.Actor) error { _, e := f.Service.GetApproval(ctx, a, "approval"); return e }},
		{"命令详情", func(a mg.Actor) error { _, e := f.Service.GetCommand(ctx, a, "command"); return e }},
		{"运行详情", func(a mg.Actor) error { _, e := f.Service.GetRun(ctx, a, "task"); return e }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, tc.query(owner))
			require.ErrorIs(t, tc.query(bob), mg.ErrManagementNotFound)
		})
	}
	approvals, err := f.Service.ListApprovals(ctx, bob, mg.Query{})
	require.NoError(t, err)
	require.Empty(t, approvals.Items)
	runs, err := f.Service.ListRuns(ctx, bob, mg.Query{})
	require.NoError(t, err)
	require.Empty(t, runs.Items)
	ownRuns, err := f.Service.ListRuns(ctx, owner, mg.Query{})
	require.NoError(t, err)
	require.Len(t, ownRuns.Items, 1)

	_, err = f.Service.DecideApproval(ctx, bob, mg.DecisionRequest{IdempotencyKey: "bob-decide", ApprovalID: "approval", ExpectedRevision: 1, Decision: "approve"})
	require.ErrorIs(t, err, mg.ErrManagementNotFound)
	_, err = f.Service.ResumeTask(ctx, bob, mg.ResumeTaskRequest{IdempotencyKey: "bob-resume", TaskID: "task", ExpectedRevision: 1, Input: []byte(`"x"`)})
	require.ErrorIs(t, err, mg.ErrManagementNotFound)
}

type hideAuthorizer struct {
	mg.TenantAuthorizer
	hidden string
}

func (h hideAuthorizer) Authorize(ctx context.Context, a mg.Actor, action string, r mg.ResourceRef) error {
	if r.ID == h.hidden {
		return mg.ErrManagementNotFound
	}
	return h.TenantAuthorizer.Authorize(ctx, a, action, r)
}

// 自定义 Authorizer 对某一项返回 NotFound 时列表只跳过这一项；空页仍带游标，翻页以游标为空为结束。
func TestListSkipsItemsAuthorizerHides(t *testing.T) {
	ctx := context.Background()
	f := mt.NewFixture(t)
	for _, id := range []string{"a", "b", "c"} {
		require.NoError(t, f.Store.Put(ctx, "sessions", mg.Session{Meta: mg.Meta{ID: id, TenantID: f.Actor.TenantID, Revision: 1, CreatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}}))
	}
	cfg := f.Config()
	cfg.Authorizer = hideAuthorizer{hidden: "a"}
	svc, err := mg.New(cfg)
	require.NoError(t, err)
	first, err := svc.ListSessions(ctx, f.Actor, mg.Query{Limit: 1})
	require.NoError(t, err)
	require.Empty(t, first.Items)
	require.NotEmpty(t, first.NextCursor)
	var seen []string
	for q := (mg.Query{Limit: 1}); ; {
		page, err := svc.ListSessions(ctx, f.Actor, q)
		require.NoError(t, err)
		seen = append(seen, sessionIDs(page)...)
		if page.NextCursor == "" {
			break
		}
		q.Cursor = page.NextCursor
	}
	require.Equal(t, []string{"b", "c"}, seen)
}
