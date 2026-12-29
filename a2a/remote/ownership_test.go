package remote

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/durable"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

type rpcCall struct {
	Method string
	Params map[string]any
}

// fakePeer 是最小 JSON-RPC A2A 对端：send 新建任务并保留客户端 contextId，接续 send 与 get/cancel 按 taskId 查任务。
type fakePeer struct {
	mu    sync.Mutex
	calls []rpcCall
	tasks map[string]string // taskID -> contextId
}

func (p *fakePeer) methods() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, len(p.calls))
	for i, c := range p.calls {
		out[i] = c.Method
	}
	return out
}

func (p *fakePeer) sent() []map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []map[string]any
	for _, c := range p.calls {
		if c.Method == "SendMessage" {
			out = append(out, c.Params["message"].(map[string]any))
		}
	}
	return out
}

func newFakePeer(t *testing.T) (*fakePeer, *httptest.Server) {
	t.Helper()
	p := &fakePeer{tasks: map[string]string{"foreign-task": "someone-elses-context"}}
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/.well-known/agent-card.json" {
			data, _ := json.Marshal(&a2a.AgentCard{Name: "remote", SupportedInterfaces: []*a2a.AgentInterface{a2a.NewAgentInterface(server.URL+"/rpc", a2a.TransportProtocolJSONRPC)}})
			_, _ = w.Write(data)
			return
		}
		body, _ := io.ReadAll(r.Body)
		var rpc struct {
			ID     any            `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		_ = json.Unmarshal(body, &rpc)
		p.mu.Lock()
		p.calls = append(p.calls, rpcCall{Method: rpc.Method, Params: rpc.Params})
		task := func(id, ctxID, state string) map[string]any {
			return map[string]any{"id": id, "contextId": ctxID, "status": map[string]any{"state": state}}
		}
		var result, rpcErr any
		switch rpc.Method {
		case "SendMessage":
			msg := rpc.Params["message"].(map[string]any)
			ctxID, _ := msg["contextId"].(string)
			id, _ := msg["taskId"].(string)
			if id == "" {
				id = "task-" + msg["messageId"].(string)
				if ctxID == "" {
					ctxID = "server-chosen"
				}
				p.tasks[id] = ctxID
			} else {
				ctxID = p.tasks[id]
			}
			result = map[string]any{"task": task(id, ctxID, "TASK_STATE_INPUT_REQUIRED")}
		case "GetTask", "CancelTask":
			id := rpc.Params["id"].(string)
			if _, ok := p.tasks[id]; !ok {
				rpcErr = map[string]any{"code": -32001, "message": "task not found"}
				break
			}
			result = task(id, p.tasks[id], "TASK_STATE_INPUT_REQUIRED")
		}
		p.mu.Unlock()
		reply := map[string]any{"jsonrpc": "2.0", "id": rpc.ID, "result": result}
		if rpcErr != nil {
			reply = map[string]any{"jsonrpc": "2.0", "id": rpc.ID, "error": rpcErr}
		}
		resp, _ := json.Marshal(reply)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(resp)
	}))
	t.Cleanup(server.Close)
	return p, server
}

func newOwnershipTool(t *testing.T) (*fakePeer, interfaces.Tool) {
	t.Helper()
	p, server := newFakePeer(t)
	client, err := Connect(context.Background(), server.URL, server.Client())
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Destroy() })
	tool, err := Tool(client, "remote_agent", "remote peer")
	require.NoError(t, err)
	return p, tool
}

func invoke(ctx context.Context, tool interfaces.Tool, callID string, args map[string]any) (*interfaces.ToolOutput, error) {
	return tool.Invoke(ctx, &interfaces.ToolInput{CallID: callID, Args: args})
}

// 模型不能再提供 message_id 与 context_id：二者从 schema 中移除，严格解码拒绝。
func TestToolRejectsModelChosenIdentifiers(t *testing.T) {
	ctx := tools.WithSessionID(context.Background(), "s1")
	for _, key := range []string{"message_id", "context_id"} {
		t.Run(key, func(t *testing.T) {
			p, tool := newOwnershipTool(t)
			require.NotContains(t, tool.ArgsSchema(), `"`+key+`"`)
			_, err := invoke(ctx, tool, "c1", map[string]any{"action": "send", key: "chosen", "input": "hi"})
			require.Error(t, err)
			require.Empty(t, p.methods(), "被拒绝的调用不能发往远端")
		})
	}
}

// messageId 由工具名、会话、执行键与 CallID 派生：同一调用重试得到同一 ID；供应方跨轮复用 CallID（如每轮都从 call_0 开始）时执行键不同，ID 也不同；
// 缺日志、执行键或 CallID 时没有可靠的调用身份，每次用新 ID。contextId 只由会话决定，不外泄会话 ID。
func TestToolDerivesIdentifiersFromSession(t *testing.T) {
	p, tool := newOwnershipTool(t)
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	s1 := durable.WithJournal(durable.WithExecutionKey(tools.WithSessionID(context.Background(), "s1"), "parent"), store)
	s2 := durable.WithJournal(durable.WithExecutionKey(tools.WithSessionID(context.Background(), "s2"), "parent"), store)
	noJournal := tools.WithSessionID(context.Background(), "s1")
	steps := []struct {
		ctx         context.Context
		key, callID string
	}{
		{s1, "run-1", "call_0"},
		{s1, "run-1", "call_0"},
		{s1, "run-2", "call_0"},
		{s1, "run-1", "call_1"},
		{s2, "run-1", "call_0"},
		{s1, "", "call_0"},
		{s1, "", "call_0"},
		{s1, "run-1", ""},
		{noJournal, "run-1", "call_0"},
		{noJournal, "run-1", "call_0"},
	}
	for _, step := range steps {
		_, err := tool.Invoke(step.ctx, &interfaces.ToolInput{CallID: step.callID, ExecutionKey: step.key, Args: map[string]any{"action": "send", "input": "hi"}})
		require.NoError(t, err)
	}
	msgs := p.sent()
	require.Len(t, msgs, len(steps))
	id := func(i int) string { return msgs[i]["messageId"].(string) }
	ctxID := func(i int) string { return msgs[i]["contextId"].(string) }
	require.Equal(t, id(0), id(1), "同一调用重试复用消息 ID")
	require.NotEqual(t, id(0), id(2), "下一轮复用 CallID")
	require.NotEqual(t, id(0), id(3), "不同 CallID")
	require.NotEqual(t, id(0), id(4), "不同会话同一调用身份")
	require.NotEqual(t, id(5), id(6), "没有执行键时每次调用各用新 ID")
	require.NotEqual(t, id(0), id(5))
	require.NotEqual(t, id(0), id(7), "没有 CallID 时不能退回执行键")
	require.NotEqual(t, id(8), id(9), "没有日志时 CallID 不带轮次，执行键加 CallID 也不唯一")
	for i := range msgs {
		require.NotEmpty(t, id(i))
		require.NotContains(t, id(i), "call_0")
		require.NotContains(t, id(i), "run-1")
	}
	require.NotEmpty(t, ctxID(0))
	for _, i := range []int{1, 2, 3, 5, 6, 7, 8, 9} {
		require.Equal(t, ctxID(0), ctxID(i), "同一会话共享 contextId")
	}
	require.NotEqual(t, ctxID(0), ctxID(4), "不同会话不同 contextId")
	require.NotContains(t, ctxID(0), "s1")
}

// get、cancel 与接续 send 只能作用于本会话建立的任务；其他任务按不存在拒绝，且不向远端发出取消或消息。
func TestToolRejectsTasksOutsideSession(t *testing.T) {
	tests := []struct {
		name string
		args map[string]any
	}{
		{"get", map[string]any{"action": "get", "task_id": "foreign-task"}},
		{"cancel", map[string]any{"action": "cancel", "task_id": "foreign-task"}},
		{"接续 send", map[string]any{"action": "send", "task_id": "foreign-task", "input": "approve"}},
		{"查询不存在的任务", map[string]any{"action": "get", "task_id": "missing-task"}},
		{"取消不存在的任务", map[string]any{"action": "cancel", "task_id": "missing-task"}},
		{"接续不存在的任务", map[string]any{"action": "send", "task_id": "missing-task", "input": "approve"}},
		{"另一会话的任务", map[string]any{"action": "get", "task_id": "OTHER"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, tool := newOwnershipTool(t)
			if tt.args["task_id"] == "OTHER" {
				out, err := invoke(tools.WithSessionID(context.Background(), "s2"), tool, "c0", map[string]any{"action": "send", "input": "hi"})
				require.NoError(t, err)
				tt.args["task_id"] = string(out.Result.(*a2a.Task).ID)
			}
			_, err := invoke(tools.WithSessionID(context.Background(), "s1"), tool, "c1", tt.args)
			require.True(t, agentErrors.IsKind(err, agentErrors.KindNotFound), "%v", err)
			require.EqualError(t, err, "A2A 任务不存在或不属于当前会话", "不能从错误区分任务是否存在")
			for _, m := range p.methods()[1:] {
				require.Equal(t, "GetTask", m, "归属校验失败后不能再发出 %s", m)
			}
		})
	}
}

// 本会话的任务可以查询、取消与接续；接续消息沿用会话的 contextId。
func TestToolAllowsOwnTasks(t *testing.T) {
	p, tool := newOwnershipTool(t)
	ctx := tools.WithSessionID(context.Background(), "s1")
	out, err := invoke(ctx, tool, "c1", map[string]any{"action": "send", "input": "hi"})
	require.NoError(t, err)
	taskID := string(out.Result.(*a2a.Task).ID)
	for i, args := range []map[string]any{
		{"action": "get", "task_id": taskID},
		{"action": "send", "task_id": taskID, "input": "approve"},
		{"action": "cancel", "task_id": taskID},
	} {
		_, err = invoke(ctx, tool, "c"+string(rune('2'+i)), args)
		require.NoError(t, err)
	}
	require.Equal(t, []string{"SendMessage", "GetTask", "GetTask", "SendMessage", "GetTask", "CancelTask"}, p.methods())
	msgs := p.sent()
	require.Equal(t, msgs[0]["contextId"], msgs[1]["contextId"])
	require.Equal(t, taskID, msgs[1]["taskId"])
}

// 没有会话时无法界定任务归属，所有操作拒绝且不访问远端。
func TestToolRequiresSession(t *testing.T) {
	for _, args := range []map[string]any{
		{"action": "send", "input": "hi"},
		{"action": "get", "task_id": "foreign-task"},
		{"action": "cancel", "task_id": "foreign-task"},
	} {
		t.Run(args["action"].(string), func(t *testing.T) {
			p, tool := newOwnershipTool(t)
			_, err := invoke(context.Background(), tool, "c1", args)
			require.ErrorContains(t, err, "会话")
			require.Empty(t, p.methods())
		})
	}
}

// 持久发送靠执行键与 CallID 派生稳定消息 ID 以便回放；宿主在可恢复操作内直接调用且缺任一项时拒绝，不发出无法回放的随机 ID 消息。
func TestDurableSendRequiresCallIdentity(t *testing.T) {
	for _, in := range []struct{ name, key, callID string }{{"无 CallID", "k", ""}, {"无执行键", "", "c1"}} {
		t.Run(in.name, func(t *testing.T) {
			p, server := newFakePeer(t)
			client, err := Connect(context.Background(), server.URL, server.Client())
			require.NoError(t, err)
			t.Cleanup(func() { _ = client.Destroy() })
			tool, err := Tool(client, "remote_agent", "remote peer", WithDurableInput("v1"))
			require.NoError(t, err)
			store, err := durable.NewFileStore(t.TempDir())
			require.NoError(t, err)
			ctx := durable.WithJournal(durable.WithExecutionKey(tools.WithSessionID(context.Background(), "s1"), "parent"), store)
			_, err = durable.Do(ctx, "host-op", json.RawMessage(`{}`), durable.OperationPolicy{MaxAttempts: 1, Resumable: true}, func(ctx context.Context) (json.RawMessage, error) {
				require.True(t, durable.CanWait(ctx))
				_, err := tool.Invoke(ctx, &interfaces.ToolInput{CallID: in.callID, ExecutionKey: in.key, Args: map[string]any{"action": "send", "input": "hi"}})
				return nil, err
			})
			require.ErrorContains(t, err, "CallID")
			require.Empty(t, p.methods())
		})
	}
}

// 会话 ID、执行键与 CallID 的边界不同但拼接后相同时，消息 ID 也必须不同，否则远端会把两条消息当作同一条的重试。
func TestToolMessageIDHasNoConcatenationCollision(t *testing.T) {
	p, tool := newOwnershipTool(t)
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	send := func(session, key, callID string) {
		_, err := tool.Invoke(durable.WithJournal(durable.WithExecutionKey(tools.WithSessionID(context.Background(), session), "parent"), store), &interfaces.ToolInput{CallID: callID, ExecutionKey: key, Args: map[string]any{"action": "send", "input": "hi"}})
		require.NoError(t, err)
	}
	send("sess", "ion-run", "call")
	send("session-", "run", "call")
	send("s", "run-", "call")
	send("s", "run", "-call")
	msgs := p.sent()
	require.NotEqual(t, msgs[0]["messageId"], msgs[1]["messageId"])
	require.NotEqual(t, msgs[2]["messageId"], msgs[3]["messageId"])
	_, server := newFakePeer(t)
	client, err := Connect(context.Background(), server.URL, server.Client())
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Destroy() })
	ids := map[string]bool{}
	for _, c := range []struct{ tool, session string }{{"ab", "c"}, {"a", "bc"}} {
		tl, err := Tool(client, c.tool, "remote peer")
		require.NoError(t, err)
		out, err := tl.Invoke(durable.WithJournal(durable.WithExecutionKey(tools.WithSessionID(context.Background(), c.session), "parent"), store), &interfaces.ToolInput{CallID: "call", ExecutionKey: "run", Args: map[string]any{"action": "send", "input": "hi"}})
		require.NoError(t, err)
		ids[string(out.Result.(*a2a.Task).ID)] = true
	}
	require.Len(t, ids, 2, "工具名与会话边界不同的消息 ID 必须不同")
}

// 持久发送的消息 ID 与 contextId 由会话 ID 派生并记入发送意图：恢复时会话 ID 变了（如每次构建默认生成新会话 ID）按意图冲突拒绝，不向另一对话重发。
func TestDurableResumeRequiresStableSession(t *testing.T) {
	p, server := newFakePeer(t)
	client, err := Connect(context.Background(), server.URL, server.Client())
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Destroy() })
	tool, err := Tool(client, "remote_agent", "remote peer", WithDurableInput("v1"))
	require.NoError(t, err)
	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(tool))
	d, err := tools.NewDispatcher(reg, tools.DispatchConfig{
		MetadataOverrides: map[string]tools.MetadataOverride{
			"remote_agent": {Danger: interfaces.DangerMedium, UntrustedOutput: true},
		},
	})
	require.NoError(t, err)
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	run := func(session string) context.Context {
		return durable.WithJournal(durable.WithExecutionKey(tools.WithSessionID(context.Background(), session), "parent"), store)
	}
	req := tools.ToolRequest{Name: "remote_agent", Input: &interfaces.ToolInput{CallID: "c1", Args: map[string]any{"action": "send", "input": "hi"}}}
	_, err = d.Invoke(run("s1"), req)
	waits := durable.Waits(err)
	require.Len(t, waits, 1, "%v", err)
	_, err = d.Invoke(durable.WithResume(run("s2"), waits[0].Path[len(waits[0].Path)-1].Key, `"approve"`), req)
	require.True(t, agentErrors.IsKind(err, agentErrors.KindConflict), "%v", err)
	require.Len(t, p.sent(), 1, "会话变化后不能再发出消息")
}

// 首次发送已记账后，恢复时不再向对端查询任务归属：对端查不到任务或暂时不可用都不能丢掉人工输入。
func TestDurableResumeSkipsOwnershipQuery(t *testing.T) {
	p, server := newFakePeer(t)
	client, err := Connect(context.Background(), server.URL, server.Client())
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Destroy() })
	tool, err := Tool(client, "remote_agent", "远端代理", WithDurableInput("v1"))
	require.NoError(t, err)
	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(tool))
	d, err := tools.NewDispatcher(reg, tools.DispatchConfig{MetadataOverrides: map[string]tools.MetadataOverride{
		"remote_agent": {Danger: interfaces.DangerMedium, UntrustedOutput: true},
	}})
	require.NoError(t, err)
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	session := tools.WithSessionID(context.Background(), "s1")
	_, err = invoke(session, tool, "c0", map[string]any{"action": "send", "input": "起草合同"})
	require.NoError(t, err)
	taskID := "task-" + p.sent()[0]["messageId"].(string)

	run := durable.WithJournal(durable.WithExecutionKey(session, "parent"), store)
	call := func(ctx context.Context, callID, task string) error {
		_, err := d.Invoke(ctx, tools.ToolRequest{Name: "remote_agent", Input: &interfaces.ToolInput{CallID: callID, Args: map[string]any{"action": "send", "task_id": task, "input": "补充条款"}}})
		return err
	}
	require.Error(t, call(run, "c1", "foreign-task"))
	require.Len(t, p.sent(), 1, "首次发送前仍须核对归属")

	err = call(run, "c2", taskID)
	waits := durable.Waits(err)
	require.Len(t, waits, 1, "%v", err)
	p.mu.Lock()
	delete(p.tasks, taskID)
	p.mu.Unlock()
	err = call(durable.WithResume(run, waits[0].Path[len(waits[0].Path)-1].Key, `"同意"`), "c2", taskID)
	require.Len(t, durable.Waits(err), 1, "%v", err)
	require.Len(t, p.sent(), 3, "人工输入须发出，已完成的发送不重发")
}

func principalCtx(t *testing.T, base context.Context, p *interfaces.Principal) context.Context {
	t.Helper()
	if p == nil {
		return base
	}
	ctx, err := interfaces.BindAuthority(base, *p, interfaces.AuthorityScope{})
	require.NoError(t, err)
	return ctx
}

// contextId 与 messageId 并入入站主体的租户与主体：同一主体重试不变，租户或主体不同则不同；没有主体时只由工具名与会话派生。
func TestToolIdentifiersVaryWithPrincipal(t *testing.T) {
	const name, session, key, callID = "remote_agent", "s1", "run-1", "call_0"
	alice := &interfaces.Principal{TenantID: "t1", Subject: "alice"}
	steps := []struct {
		name      string
		principal *interfaces.Principal
		sameAs    int // 期望与第几步的两个 ID 相同，-1 表示与此前所有步骤都不同
	}{
		{"租户一的 alice", alice, -1},
		{"同一主体重试", &interfaces.Principal{TenantID: "t1", Subject: "alice"}, 0},
		{"同主体名不同租户", &interfaces.Principal{TenantID: "t2", Subject: "alice"}, -1},
		{"同租户不同主体", &interfaces.Principal{TenantID: "t1", Subject: "bob"}, -1},
		{"无主体", nil, -1},
		{"无主体重试", nil, 4},
	}
	p, tool := newOwnershipTool(t)
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	base := durable.WithJournal(durable.WithExecutionKey(tools.WithSessionID(context.Background(), session), "parent"), store)
	for _, s := range steps {
		_, err := tool.Invoke(principalCtx(t, base, s.principal), &interfaces.ToolInput{CallID: callID, ExecutionKey: key, Args: map[string]any{"action": "send", "input": "hi"}})
		require.NoError(t, err, s.name)
	}
	msgs := p.sent()
	require.Len(t, msgs, len(steps))
	for i, s := range steps {
		t.Run(s.name, func(t *testing.T) {
			ctxID, msgID := msgs[i]["contextId"], msgs[i]["messageId"]
			if s.sameAs >= 0 {
				require.Equal(t, msgs[s.sameAs]["contextId"], ctxID)
				require.Equal(t, msgs[s.sameAs]["messageId"], msgID)
				return
			}
			for j := 0; j < i; j++ {
				require.NotEqual(t, msgs[j]["contextId"], ctxID, "与第 %d 步的 contextId 不得相同", j)
				require.NotEqual(t, msgs[j]["messageId"], msgID, "与第 %d 步的 messageId 不得相同", j)
			}
		})
	}
	t.Run("无主体时只由工具名与会话派生", func(t *testing.T) {
		require.Equal(t, derivedID("goagent-ctx-", name, session), msgs[4]["contextId"])
		require.Equal(t, derivedID("goagent-msg-", name, session, key, callID), msgs[4]["messageId"])
	})
}

// 同一会话 ID 下，其他主体（不同主体、不同租户或无主体）不能经 get、cancel 与带 task_id 的 send 触达他人创建的任务。
func TestToolRejectsTasksOfOtherPrincipalsInSameSession(t *testing.T) {
	owner := &interfaces.Principal{TenantID: "t1", Subject: "alice"}
	others := []struct {
		name      string
		principal *interfaces.Principal
	}{
		{"同租户其他主体", &interfaces.Principal{TenantID: "t1", Subject: "bob"}},
		{"其他租户同主体名", &interfaces.Principal{TenantID: "t2", Subject: "alice"}},
		{"无主体", nil},
	}
	actions := []struct {
		name string
		args func(taskID string) map[string]any
	}{
		{"get", func(id string) map[string]any { return map[string]any{"action": "get", "task_id": id} }},
		{"cancel", func(id string) map[string]any { return map[string]any{"action": "cancel", "task_id": id} }},
		{"接续 send", func(id string) map[string]any {
			return map[string]any{"action": "send", "task_id": id, "input": "approve"}
		}},
	}
	for _, o := range others {
		for _, a := range actions {
			t.Run(o.name+"/"+a.name, func(t *testing.T) {
				p, tool := newOwnershipTool(t)
				base := tools.WithSessionID(context.Background(), "s1")
				out, err := invoke(principalCtx(t, base, owner), tool, "c1", map[string]any{"action": "send", "input": "hi"})
				require.NoError(t, err)
				taskID := string(out.Result.(*a2a.Task).ID)
				before := len(p.methods())

				_, err = invoke(principalCtx(t, base, o.principal), tool, "c2", a.args(taskID))

				require.True(t, agentErrors.IsKind(err, agentErrors.KindNotFound), "%v", err)
				for _, m := range p.methods()[before:] {
					require.Equal(t, "GetTask", m, "归属校验失败后不能再发出 %s", m)
				}
				_, err = invoke(principalCtx(t, base, owner), tool, "c3", map[string]any{"action": "get", "task_id": taskID})
				require.NoError(t, err, "创建者仍可访问自己的任务")
			})
		}
	}
}

// 外发的 Principal 属于持久发送意图：暂停后关闭外发再恢复按意图冲突拒绝，设置不变则继续。
func TestDurableResumeRequiresSamePrincipalPropagation(t *testing.T) {
	for _, tt := range []struct {
		name     string
		resume   []Option
		conflict bool
	}{
		{"恢复时仍开启外发", []Option{WithPrincipalPropagation()}, false},
		{"恢复时不再外发", nil, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p, server := newFakePeer(t)
			client, err := Connect(context.Background(), server.URL, server.Client())
			require.NoError(t, err)
			t.Cleanup(func() { _ = client.Destroy() })
			store, err := durable.NewFileStore(t.TempDir())
			require.NoError(t, err)
			base := principalCtx(t, context.Background(), &interfaces.Principal{TenantID: "t1", Subject: "alice"})
			ctx := durable.WithJournal(durable.WithExecutionKey(tools.WithSessionID(base, "s1"), "parent"), store)
			invoke := func(ctx context.Context, opts ...Option) error {
				tool, err := Tool(client, "remote_agent", "remote peer", append(opts, WithDurableInput("v1"))...)
				require.NoError(t, err)
				reg := tools.NewRegistry()
				require.NoError(t, reg.Register(tool))
				d, err := tools.NewDispatcher(reg, tools.DispatchConfig{MetadataOverrides: map[string]tools.MetadataOverride{
					"remote_agent": {Danger: interfaces.DangerMedium, UntrustedOutput: true},
				}})
				require.NoError(t, err)
				_, err = d.Invoke(ctx, tools.ToolRequest{Name: "remote_agent", Input: &interfaces.ToolInput{CallID: "c1", Args: map[string]any{"action": "send", "input": "查询订单"}}})
				return err
			}
			waits := durable.Waits(invoke(ctx, WithPrincipalPropagation()))
			require.Len(t, waits, 1)
			err = invoke(durable.WithResume(ctx, waits[0].Path[len(waits[0].Path)-1].Key, `"同意"`), tt.resume...)
			require.Equal(t, tt.conflict, agentErrors.IsKind(err, agentErrors.KindConflict), "%v", err)
			if tt.conflict {
				require.Len(t, p.sent(), 1, "冲突后不能再发出消息")
				// 拒绝不作废等待：恢复原设置后仍可继续。
				err = invoke(durable.WithResume(ctx, waits[0].Path[len(waits[0].Path)-1].Key, `"同意"`), WithPrincipalPropagation())
				require.False(t, agentErrors.IsKind(err, agentErrors.KindConflict), "%v", err)
			}
			require.Len(t, p.sent(), 2, "应把恢复输入发给同一任务")
		})
	}
}
