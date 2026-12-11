package protocol_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	api "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/stretchr/testify/require"

	a2aremote "github.com/kart-io/goagent/a2a/remote"
	"github.com/kart-io/goagent/codec/json"
	mg "github.com/kart-io/goagent/management"
	a2aserver "github.com/kart-io/goagent/management/a2a"
	"github.com/kart-io/goagent/management/internal/managementtest"
	"github.com/kart-io/goagent/management/protocol"
)

// a2aAs 以固定身份为 agent 启动一个 A2A 服务端，返回连到它的客户端。
func a2aAs(t *testing.T, ctx context.Context, s *mg.Service, agent string, a mg.Actor) *a2aclient.Client {
	t.Helper()
	return a2aServe(t, ctx, s, agent, func(*http.Request) mg.Actor { return a })
}

func a2aServe(t *testing.T, ctx context.Context, s *mg.Service, agent string, who func(*http.Request) mg.Actor) *a2aclient.Client {
	t.Helper()
	srv := httptest.NewUnstartedServer(nil)
	h, err := a2aserver.New(s, a2aserver.Config{AgentID: agent, URL: "http://" + srv.Listener.Addr().String(), ActorFromRequest: func(r *http.Request) (mg.Actor, error) { return who(r), nil }, PollInterval: time.Millisecond})
	require.NoError(t, err)
	srv.Config.Handler = h
	srv.Start()
	t.Cleanup(srv.Close)
	c, err := a2aremote.Connect(ctx, srv.URL, srv.Client())
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Destroy() })
	return c
}

func sendTask(ctx context.Context, c *a2aclient.Client, req *api.SendMessageRequest) (*api.Task, error) {
	out, err := c.SendMessage(ctx, req)
	if err != nil {
		return nil, err
	}
	return out.(*api.Task), nil
}

// sessionOf 绕过授权直接从存储读出任务所属的管理会话 ID：任务可能属于其他调用方。
func sessionOf(t *testing.T, ctx context.Context, f *managementtest.Fixture, id api.TaskID) string {
	t.Helper()
	d, err := f.Store.Get(ctx, "tasks", f.Actor.TenantID, string(id))
	require.NoError(t, err)
	var task mg.Task
	require.NoError(t, json.Unmarshal(d.Data, &task))
	return task.SessionID
}

// countDocs 统计租户下满足条件的记录数。
func countDocs[T any](t *testing.T, ctx context.Context, st mg.Reader, kind, tenant string, match func(T) bool) int {
	t.Helper()
	docs, err := st.List(ctx, kind, mg.Selection{TenantID: tenant, Visibility: mg.Visibility{All: true}})
	require.NoError(t, err)
	n := 0
	for _, d := range docs {
		var v T
		require.NoError(t, json.Unmarshal(d.Data, &v))
		if match(v) {
			n++
		}
	}
	return n
}

// creations 返回租户下会话、create_session 命令与会话创建审计的数量。
func creations(t *testing.T, ctx context.Context, st mg.Reader, tenant string) (sessions, commands, audits int) {
	t.Helper()
	sessions = countDocs(t, ctx, st, "sessions", tenant, func(mg.Session) bool { return true })
	commands = countDocs(t, ctx, st, "commands", tenant, func(c mg.Command) bool { return c.Kind == "create_session" })
	audits = countDocs(t, ctx, st, "audit", tenant, func(a mg.Audit) bool { return a.ResourceType == "sessions" && a.Operation == "create" })
	return
}

// waitingInput 让任务停在等待输入，收到输入后完成。
func waitingInput(_ context.Context, s mg.RunSpec) (mg.RunResult, error) {
	if v, ok := s.ResumeInputs["input"]; ok {
		return mg.RunResult{Outcome: "completed", Output: []byte(v)}, nil
	}
	return mg.RunResult{Outcome: "waiting", Waits: []mg.WaitPoint{{ID: "input", Kind: "input", Key: "input", Info: []byte(`{}`)}}}, nil
}

// 同一调用方用同一 contextId 连续发送落到同一个会话，响应原样带回 contextId；换一个 contextId 得到另一个会话。
// 第二次发送走已存在分支，不新增会话、创建命令或审计记录。
func TestA2AContextIDMapsToOwnedSession(t *testing.T) {
	ctx := testContext(t)
	f := managementtest.NewFixture(t)
	ag, _ := f.Register(t)
	f.StartWorker(t)
	c := a2aAs(t, ctx, f.Service, ag.ID, f.Actor)

	first, err := sendTask(ctx, c, message("m1", "conv-1", "一"))
	require.NoError(t, err)
	require.Equal(t, "conv-1", first.ContextID)
	sessions, commands, audits := creations(t, ctx, f.Store, f.Actor.TenantID)
	require.Equal(t, []int{1, 1, 1}, []int{sessions, commands, audits})

	second, err := sendTask(ctx, c, message("m2", "conv-1", "二"))
	require.NoError(t, err)
	require.Equal(t, "conv-1", second.ContextID)
	require.Equal(t, sessionOf(t, ctx, f, first.ID), sessionOf(t, ctx, f, second.ID))
	sessions, commands, audits = creations(t, ctx, f.Store, f.Actor.TenantID)
	require.Equal(t, []int{1, 1, 1}, []int{sessions, commands, audits}, "重复使用 contextId 不应再建会话")

	other, err := sendTask(ctx, c, message("m3", "conv-2", "三"))
	require.NoError(t, err)
	require.Equal(t, "conv-2", other.ContextID)
	require.NotEqual(t, sessionOf(t, ctx, f, first.ID), sessionOf(t, ctx, f, other.ID))

	got, err := c.GetTask(ctx, &api.GetTaskRequest{ID: first.ID})
	require.NoError(t, err)
	require.Equal(t, "conv-1", got.ContextID)
}

// 同租户另一调用方拿到 contextId 或 taskId 也进不了别人的会话与任务：同一 contextId 得到自己的会话，
// 对别人的任务做 get、cancel、重新订阅与接续 send 都按不存在拒绝，任务不受影响。
func TestA2AContextIDIsolatesPrincipals(t *testing.T) {
	ctx := testContext(t)
	f := managementtest.NewFixture(t)
	ag, _ := f.Register(t)
	f.Factory.RunFunc = waitingInput
	f.StartWorker(t)
	alice := a2aAs(t, ctx, f.Service, ag.ID, f.Actor)
	bob := a2aAs(t, ctx, f.Service, ag.ID, mg.Actor{TenantID: f.Actor.TenantID, Subject: "bob"})

	// 服务端分配的 contextId 被他人拿到后照样使用。
	aliceTask, err := sendTask(ctx, alice, message("a1", "", "工作"))
	require.NoError(t, err)
	require.NotEmpty(t, aliceTask.ContextID)
	bobTask, err := sendTask(ctx, bob, message("b1", aliceTask.ContextID, "工作"))
	require.NoError(t, err)
	require.Equal(t, aliceTask.ContextID, bobTask.ContextID)
	require.NotEqual(t, sessionOf(t, ctx, f, aliceTask.ID), sessionOf(t, ctx, f, bobTask.ID), "不同调用方不能共用会话")

	// 双方各自指定同一个 contextId。
	a2, err := sendTask(ctx, alice, message("a2", "shared", "工作"))
	require.NoError(t, err)
	b2, err := sendTask(ctx, bob, message("b2", "shared", "工作"))
	require.NoError(t, err)
	require.NotEqual(t, sessionOf(t, ctx, f, a2.ID), sessionOf(t, ctx, f, b2.ID))

	before, err := f.Service.GetTask(ctx, f.Actor, string(aliceTask.ID))
	require.NoError(t, err)
	require.Equal(t, mg.WaitingInput, before.State)
	v := view(t, aliceTask.Metadata["goagent"])

	_, err = bob.GetTask(ctx, &api.GetTaskRequest{ID: aliceTask.ID})
	require.ErrorIs(t, err, api.ErrTaskNotFound)
	_, err = bob.CancelTask(ctx, &api.CancelTaskRequest{ID: aliceTask.ID})
	require.ErrorIs(t, err, api.ErrTaskNotFound)
	for _, err := range bob.SubscribeToTask(ctx, &api.SubscribeToTaskRequest{ID: aliceTask.ID}) {
		require.ErrorIs(t, err, api.ErrTaskNotFound)
		break
	}
	for _, contextID := range []string{"", aliceTask.ContextID} {
		req := message("b-reply-"+contextID, contextID, map[string]any{"expected_revision": v.Revision, "wait_id": "input", "input": "篡改"})
		req.Message.TaskID = aliceTask.ID
		_, err = bob.SendMessage(ctx, req)
		require.ErrorIs(t, err, api.ErrTaskNotFound, "contextId=%q", contextID)
		for _, err := range bob.SendStreamingMessage(ctx, req) {
			require.ErrorIs(t, err, api.ErrTaskNotFound, "contextId=%q", contextID)
			break
		}
	}

	after, err := f.Service.GetTask(ctx, f.Actor, string(aliceTask.ID))
	require.NoError(t, err)
	require.Equal(t, before.Revision, after.Revision, "他人的请求不应改动任务")
	require.Equal(t, mg.WaitingInput, after.State)

	// 创建者本人照常读写。
	got, err := alice.GetTask(ctx, &api.GetTaskRequest{ID: aliceTask.ID})
	require.NoError(t, err)
	require.Equal(t, aliceTask.ContextID, got.ContextID)
	req := message("a-reply", aliceTask.ContextID, map[string]any{"expected_revision": v.Revision, "wait_id": "input", "input": "续跑"})
	req.Message.TaskID = aliceTask.ID
	done, err := sendTask(ctx, alice, req)
	require.NoError(t, err)
	require.Equal(t, api.TaskStateCompleted, done.Status.State)
	require.Equal(t, aliceTask.ContextID, done.ContextID)
}

// 不同租户即使 Subject、agent 与 contextId 都相同也互不可见。
func TestA2AContextIDTenantIsolation(t *testing.T) {
	ctx := testContext(t)
	f := managementtest.NewFixture(t)
	ag, _ := f.Register(t)
	f.Factory.RunFunc = waitingInput
	f.StartWorker(t)
	a := a2aAs(t, ctx, f.Service, ag.ID, f.Actor)
	// agent card 以 tenant-a 身份取得，之后的请求都以 tenant-b 身份发出。
	other := a2aServe(t, ctx, f.Service, ag.ID, func(r *http.Request) mg.Actor {
		if r.Method == http.MethodGet {
			return f.Actor
		}
		return mg.Actor{TenantID: "tenant-b", Subject: f.Actor.Subject}
	})

	task, err := sendTask(ctx, a, message("m1", "conv", "工作"))
	require.NoError(t, err)
	_, err = other.SendMessage(ctx, message("m1", "conv", "工作"))
	require.ErrorIs(t, err, api.ErrTaskNotFound, "另一租户里没有这个 agent")
	_, err = other.GetTask(ctx, &api.GetTaskRequest{ID: task.ID})
	require.ErrorIs(t, err, api.ErrTaskNotFound)
	_, err = other.CancelTask(ctx, &api.CancelTaskRequest{ID: task.ID})
	require.ErrorIs(t, err, api.ErrTaskNotFound)
	sessions, _, _ := creations(t, ctx, f.Store, "tenant-b")
	require.Zero(t, sessions)
}

// 多个请求并发以同一 contextId 首次发送：只建一个会话、一条创建命令、一条审计，成功的任务都落在这个会话里。
func TestA2AContextIDConcurrentCreate(t *testing.T) {
	ctx := testContext(t)
	f := managementtest.NewFixture(t)
	ag, _ := f.Register(t)
	f.StartWorker(t)
	c := a2aAs(t, ctx, f.Service, ag.ID, f.Actor)

	const n = 16
	var wg sync.WaitGroup
	tasks := make([]*api.Task, n)
	errs := make([]error, n)
	start := make(chan struct{})
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			req := message("race-"+string(rune('a'+i)), "race", "工作")
			req.Config = &api.SendMessageConfig{ReturnImmediately: true}
			tasks[i], errs[i] = sendTask(ctx, c, req)
		}()
	}
	close(start)
	wg.Wait()

	sessions, commands, audits := creations(t, ctx, f.Store, f.Actor.TenantID)
	require.Equal(t, []int{1, 1, 1}, []int{sessions, commands, audits})
	ok := 0
	var session string
	for i := range n {
		if errs[i] != nil {
			// 同一会话同时只能有一个活动任务，其余请求以冲突拒绝，但不能建出别的会话。
			require.ErrorIs(t, errs[i], api.ErrUnsupportedOperation, "%v", errs[i])
			continue
		}
		ok++
		require.Equal(t, "race", tasks[i].ContextID)
		id := sessionOf(t, ctx, f, tasks[i].ID)
		if session == "" {
			session = id
		}
		require.Equal(t, session, id)
	}
	require.Positive(t, ok)
}

// raceStore 模拟并发建会话时插入失败的一方：插入会话的事务照常提交（相当于对手已建成），
// 但向调用方返回冲突；mutate 为真时，提交前把会话的 owner 改掉，模拟对手建的会话不属于本调用方。
type raceStore struct {
	mg.Store
	armed  atomic.Bool
	mutate bool
}

type raceTx struct {
	mg.Tx
	s    *raceStore
	seen *bool
}

func (tx raceTx) Insert(ctx context.Context, d mg.Document) error {
	if d.Kind == "sessions" && tx.s.armed.Load() {
		*tx.seen = true
		if tx.s.mutate {
			var m map[string]any
			if err := json.Unmarshal(d.Data, &m); err != nil {
				return err
			}
			m["owner"] = "mallory"
			raw, err := json.Marshal(m)
			if err != nil {
				return err
			}
			d.Data = raw
		}
	}
	return tx.Tx.Insert(ctx, d)
}

func (s *raceStore) WithinTx(ctx context.Context, fn func(mg.Tx) error) error {
	seen := false
	err := s.Store.WithinTx(ctx, func(tx mg.Tx) error { return fn(raceTx{tx, s, &seen}) })
	if err == nil && seen && s.armed.CompareAndSwap(true, false) {
		return mg.ErrManagementConflict
	}
	return err
}

// 插入会话以冲突失败后重读：对手建成的会话属于本调用方就直接使用，不再补建命令或审计；不属于则按不存在拒绝。
func TestA2AContextIDConflictRereads(t *testing.T) {
	for _, tt := range []struct {
		name   string
		mutate bool
	}{{"对手建成同一会话", false}, {"对手建成的会话不属于本调用方", true}} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := testContext(t)
			f := managementtest.NewFixture(t)
			ag, _ := f.Register(t)
			st := &raceStore{Store: f.Store, mutate: tt.mutate}
			cfg := f.Config()
			cfg.Store = st
			svc, err := mg.New(cfg)
			require.NoError(t, err)
			f.Service = svc
			f.StartWorker(t)
			c := a2aAs(t, ctx, svc, ag.ID, f.Actor)

			st.armed.Store(true)
			task, err := sendTask(ctx, c, message("m1", "conv", "工作"))
			require.False(t, st.armed.Load(), "冲突路径未触发")
			sessions, commands, audits := creations(t, ctx, f.Store, f.Actor.TenantID)
			require.Equal(t, []int{1, 1, 1}, []int{sessions, commands, audits})
			if tt.mutate {
				require.ErrorIs(t, err, api.ErrTaskNotFound)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "conv", task.ContextID)
		})
	}
}

type deliverAll struct{}

func (deliverAll) Accept(context.Context, mg.Delivery) error { return nil }

// 会话删除后，同一 contextId 再次发送建出一个新的空会话，原会话的任务不再可见。
func TestA2AContextIDRecreatedAfterDelete(t *testing.T) {
	ctx := testContext(t)
	f := managementtest.NewFixture(t)
	ag, _ := f.Register(t)
	var now atomic.Int64
	now.Store(time.Now().UnixNano())
	cfg := f.Config()
	cfg.Now = func() time.Time { return time.Unix(0, now.Load()) }
	cfg.Limits.TaskRetention = time.Minute
	// 未投递的终态通知会让 Prune 保留任务，这里接一个总是成功的投递端。
	cfg.Delivery = deliverAll{}
	svc, err := mg.New(cfg)
	require.NoError(t, err)
	f.Service = svc
	f.StartWorker(t)
	dctx, stop := context.WithCancel(ctx)
	go func() { _ = mg.NewOutboxDispatcher(svc).Run(dctx) }()
	t.Cleanup(stop)
	c := a2aAs(t, ctx, svc, ag.ID, f.Actor)

	old, err := sendTask(ctx, c, message("m1", "conv", "工作"))
	require.NoError(t, err)
	require.Equal(t, api.TaskStateCompleted, old.Status.State)
	sessionID := sessionOf(t, ctx, f, old.ID)
	require.Eventually(t, func() bool {
		return countDocs(t, ctx, f.Store, "outbox", f.Actor.TenantID, func(d mg.Delivery) bool { return d.State != "done" }) == 0
	}, 5*time.Second, time.Millisecond)
	now.Add(int64(2 * time.Minute))
	_, err = svc.Prune(ctx, f.Actor)
	require.NoError(t, err)
	require.NoError(t, svc.DeleteSession(ctx, f.Actor, sessionID))
	sessions, _, _ := creations(t, ctx, f.Store, f.Actor.TenantID)
	require.Zero(t, sessions)

	fresh, err := sendTask(ctx, c, message("m2", "conv", "再来"))
	require.NoError(t, err)
	require.Equal(t, "conv", fresh.ContextID)
	require.NotEqual(t, old.ID, fresh.ID)
	sessions, commands, audits := creations(t, ctx, f.Store, f.Actor.TenantID)
	require.Equal(t, 1, sessions)
	require.Equal(t, 1, commands, "旧会话的命令已随删除清理")
	require.Equal(t, 2, audits)
	_, err = c.GetTask(ctx, &api.GetTaskRequest{ID: old.ID})
	require.ErrorIs(t, err, api.ErrTaskNotFound)
}

// 原始会话 ID 不再有特殊含义：当作 contextId 发来时建出独立的会话；经管理接口建立、没有创建者映射的任务，
// 经 A2A 一律按不存在处理。
func TestA2ARawSessionIDIsOnlyAContextID(t *testing.T) {
	ctx := testContext(t)
	f := managementtest.NewFixture(t)
	se := f.ReadySession(t)
	f.Factory.RunFunc = waitingInput
	f.StartWorker(t)
	c := a2aAs(t, ctx, f.Service, se.AgentID, f.Actor)

	task, err := sendTask(ctx, c, message("m1", se.ID, "工作"))
	require.NoError(t, err)
	require.Equal(t, se.ID, task.ContextID)
	require.NotEqual(t, se.ID, sessionOf(t, ctx, f, task.ID), "不能直接进入管理接口建立的会话")

	direct, err := f.Service.SubmitTask(ctx, f.Actor, mg.SubmitTaskRequest{IdempotencyKey: "direct", SessionID: se.ID, Input: []byte(`"工作"`)})
	require.NoError(t, err)
	_, err = c.GetTask(ctx, &api.GetTaskRequest{ID: api.TaskID(direct.ID)})
	require.ErrorIs(t, err, api.ErrTaskNotFound)
	_, err = c.CancelTask(ctx, &api.CancelTaskRequest{ID: api.TaskID(direct.ID)})
	require.ErrorIs(t, err, api.ErrTaskNotFound)

	// 接续 send 带的 contextId 与任务所属会话不一致。
	v := view(t, task.Metadata["goagent"])
	req := message("reply", "conv-other", map[string]any{"expected_revision": v.Revision, "wait_id": "input", "input": "续跑"})
	req.Message.TaskID = task.ID
	_, err = c.SendMessage(ctx, req)
	require.ErrorIs(t, err, api.ErrInvalidParams)
}

// contextId 最多 256 字节，超限以参数错误拒绝且不建会话。
func TestA2AContextIDLengthLimit(t *testing.T) {
	ctx := testContext(t)
	f := managementtest.NewFixture(t)
	ag, _ := f.Register(t)
	f.StartWorker(t)
	c := a2aAs(t, ctx, f.Service, ag.ID, f.Actor)

	_, err := c.SendMessage(ctx, message("long", strings.Repeat("x", 257), "工作"))
	require.ErrorIs(t, err, api.ErrInvalidParams)
	sessions, _, _ := creations(t, ctx, f.Store, f.Actor.TenantID)
	require.Zero(t, sessions)
	max := strings.Repeat("会", 85) + "x" // 256 字节
	require.Len(t, max, 256)
	task, err := sendTask(ctx, c, message("max", max, "工作"))
	require.NoError(t, err)
	require.Equal(t, max, task.ContextID)
}

// 未传 contextId 时由服务端分配，且不是会话 ID；同一消息重试得到同一任务与同一 contextId。
func TestA2AEmptyContextIDAssigned(t *testing.T) {
	ctx := testContext(t)
	f := managementtest.NewFixture(t)
	ag, _ := f.Register(t)
	f.StartWorker(t)
	c := a2aAs(t, ctx, f.Service, ag.ID, f.Actor)

	first, err := sendTask(ctx, c, message("m1", "", "工作"))
	require.NoError(t, err)
	require.NotEmpty(t, first.ContextID)
	require.NotEqual(t, sessionOf(t, ctx, f, first.ID), first.ContextID, "contextId 不应暴露会话 ID")
	again, err := sendTask(ctx, c, message("m1", "", "工作"))
	require.NoError(t, err)
	require.Equal(t, first.ID, again.ID)
	require.Equal(t, first.ContextID, again.ContextID)

	other, err := sendTask(ctx, c, message("m2", "", "工作"))
	require.NoError(t, err)
	require.NotEqual(t, first.ContextID, other.ContextID)
	require.NotEqual(t, sessionOf(t, ctx, f, first.ID), sessionOf(t, ctx, f, other.ID))

	// 分配的 contextId 可以用来继续同一会话。
	next, err := sendTask(ctx, c, message("m3", first.ContextID, "继续"))
	require.NoError(t, err)
	require.Equal(t, sessionOf(t, ctx, f, first.ID), sessionOf(t, ctx, f, next.ID))
}

// SessionID 与 ContextID 同时给出时拒绝，不建会话。
func TestStartRejectsSessionAndContextID(t *testing.T) {
	ctx := testContext(t)
	f := managementtest.NewFixture(t)
	ag, _ := f.Register(t)
	p, err := protocol.New(f.Service, time.Millisecond)
	require.NoError(t, err)
	_, err = p.Start(ctx, f.Actor, protocol.StartRequest{AgentID: ag.ID, SessionID: "s", ContextID: "conv", MessageID: "m", Input: json.RawMessage(`"x"`)})
	require.ErrorIs(t, err, mg.ErrManagementInvalid)
	sessions, _, _ := creations(t, ctx, f.Store, f.Actor.TenantID)
	require.Zero(t, sessions)
}

// 会话正在删除（已标为 deleting、尚未删净）时，同一 contextId 不建新会话，返回冲突；删净后才建新会话。
func TestStartContextIDWhileSessionDeleting(t *testing.T) {
	ctx := testContext(t)
	f := managementtest.NewFixture(t)
	ag, _ := f.Register(t)
	se, err := f.Service.ContextSession(ctx, f.Actor, ag.ID, "conv")
	require.NoError(t, err)
	se.Status = "deleting"
	require.NoError(t, f.Store.Put(ctx, "sessions", se))
	p, err := protocol.New(f.Service, time.Millisecond)
	require.NoError(t, err)
	_, err = p.Start(ctx, f.Actor, protocol.StartRequest{AgentID: ag.ID, ContextID: "conv", MessageID: "m", Input: json.RawMessage(`"x"`)})
	require.ErrorIs(t, err, mg.ErrManagementConflict)
	sessions, _, _ := creations(t, ctx, f.Store, f.Actor.TenantID)
	require.Equal(t, 1, sessions)
}
