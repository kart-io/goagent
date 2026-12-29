package protocol_test

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	api "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	mg "github.com/kart-io/goagent/management"
	"github.com/kart-io/goagent/management/internal/managementtest"
	"github.com/kart-io/goagent/management/mcpserver"
	"github.com/kart-io/goagent/management/protocol"
	mcpremote "github.com/kart-io/goagent/mcp/remote"
)

// pausedRefund 让退款任务停在一个等待点后停掉 Worker，之后提交的命令保持 pending。
func pausedRefund(t *testing.T, ctx context.Context, f *managementtest.Fixture, kind string) (endpoints, protocol.TaskView, string) {
	t.Helper()
	se := f.ReadySession(t)
	f.Factory.RunFunc = func(_ context.Context, s mg.RunSpec) (mg.RunResult, error) {
		if v, ok := s.ResumeInputs["reply"]; ok {
			return mg.RunResult{Outcome: "completed", Output: []byte(v)}, nil
		}
		return mg.RunResult{Outcome: "waiting", Waits: []mg.WaitPoint{{ID: "wait", Kind: kind, Key: "reply", IntentHash: "h", Info: []byte(`{"message":"确认退款"}`)}}}, nil
	}
	w := f.StartWorker(t)
	e := serve(t, ctx, f, se.AgentID)
	out, err := e.a2a.SendMessage(ctx, message("提交", "对话-1", "退款"))
	require.NoError(t, err)
	task := out.(*api.Task)
	require.NoError(t, w.Shutdown(ctx))
	return e, view(t, task.Metadata["goagent"]), task.ContextID
}

// waitReads 统计回答提交后对命令列表的查询，用来确认 task_wait 已看到未应用的命令再启动 Worker。
type waitReads struct {
	mg.Store
	commands atomic.Int32
}

func (s *waitReads) List(ctx context.Context, kind string, sel mg.Selection) ([]mg.Document, error) {
	if kind == "commands" && sel.Query.TaskID != "" {
		s.commands.Add(1)
	}
	return s.Store.List(ctx, kind, sel)
}

func TestTaskWaitAfterRespondDoesNotAskAgain(t *testing.T) {
	for _, kind := range []string{"approval", "input"} {
		t.Run(kind, func(t *testing.T) {
			ctx := testContext(t)
			f := managementtest.NewFixture(t)
			cfg := f.Config()
			reads := &waitReads{Store: cfg.Store}
			cfg.Store = reads
			var err error
			f.Service, err = mg.New(cfg)
			require.NoError(t, err)
			e, v, _ := pausedRefund(t, ctx, f, kind)
			answer := map[string]any{"message_id": "回答", "expected_revision": v.Revision, "wait_id": "wait", "input": "同意"}
			if kind == "approval" {
				answer = map[string]any{"message_id": "回答", "approval_id": v.Approvals[0].ID, "approval_revision": v.Approvals[0].Revision, "decision": "approve"}
			}
			call(t, ctx, e.mcp, "task_respond", map[string]any{"task_id": v.ID, "response": answer})

			reads.commands.Store(0)
			type reply struct {
				res *mcp.CallToolResult
				err error
			}
			got := make(chan reply, 1)
			go func() {
				res, err := e.mcp.CallTool(ctx, &mcp.CallToolParams{Name: "task_wait", Arguments: map[string]any{"task_id": v.ID}})
				got <- reply{res, err}
			}()
			// 命令尚未应用：task_wait 应持续轮询，而不是返回。
			require.Eventually(t, func() bool { return reads.commands.Load() >= 3 || len(got) > 0 }, 5*time.Second, time.Millisecond)
			require.Empty(t, got, "回答尚未应用时 task_wait 不应返回")
			f.StartWorker(t)
			r := <-got
			require.NoError(t, r.err)
			require.False(t, r.res.IsError, fmt.Sprint(r.res.Content))
			require.False(t, r.res.NeedsInput(), "已回答的等待点不应再次索要输入")
			require.Equal(t, mg.Succeeded, view(t, r.res.StructuredContent).State)
		})
	}
}

// Agent 停用时提交的回答已持久接纳，启用后照常执行：不能报失败，也不能再次索要。
func TestResponseBlockedByHostIsAccepted(t *testing.T) {
	ctx := testContext(t)
	f := managementtest.NewFixture(t)
	e, v, contextID := pausedRefund(t, ctx, f, "input")
	setEnabled := func(key string, on bool) {
		ag, err := f.Service.GetAgent(ctx, f.Actor, v.AgentID)
		require.NoError(t, err)
		_, err = f.Service.SetAgentEnabled(ctx, f.Actor, mg.SetEnabledRequest{IdempotencyKey: key, AgentID: ag.ID, ExpectedRevision: ag.Revision, Enabled: on})
		require.NoError(t, err)
	}
	setEnabled("停用", false)
	f.StartWorker(t)
	req := message("回答", contextID, map[string]any{"expected_revision": v.Revision, "wait_id": "wait", "input": "同意"})
	req.Message.TaskID = api.TaskID(v.ID)
	out, err := e.a2a.SendMessage(ctx, req)
	require.NoError(t, err)
	require.Equal(t, api.TaskStateInputRequired, out.(*api.Task).Status.State)
	require.False(t, v.ResumeAccepted, "还没有回答")
	require.True(t, view(t, out.(*api.Task).Metadata["goagent"]).ResumeAccepted, "调用方要能看出回答已接纳")

	res := call(t, ctx, e.mcp, "task_wait", map[string]any{"task_id": v.ID})
	require.False(t, res.NeedsInput())
	require.Equal(t, mg.WaitingInput, view(t, res.StructuredContent).State)
	require.True(t, view(t, res.StructuredContent).ResumeAccepted)

	setEnabled("启用", true)
	require.Eventually(t, func() bool {
		x, err := f.Service.GetTask(ctx, f.Actor, v.ID)
		return err == nil && x.State == mg.Succeeded
	}, 5*time.Second, 5*time.Millisecond)
}

func answerWait(t *testing.T, ctx context.Context, e endpoints, id string, input string) *mcp.CallToolResult {
	t.Helper()
	pending := call(t, ctx, e.mcp, "task_wait", map[string]any{"task_id": id})
	require.True(t, pending.NeedsInput())
	res, err := e.mcp.CallTool(ctx, &mcp.CallToolParams{Name: "task_wait", Arguments: map[string]any{"task_id": id}, RequestState: pending.RequestState, InputResponses: mcp.InputResponseMap{"wait": &mcp.ElicitResult{Action: "accept", Content: map[string]any{"input": input}}}})
	require.NoError(t, err)
	require.False(t, res.IsError, fmt.Sprint(res.Content))
	return res
}

// 输入未通过校验时再次索要；命令可能在两次轮询之间就已结束，结果不能取决于校验快慢。
func TestTaskWaitAsksAgainAfterRejectedInput(t *testing.T) {
	ctx := testContext(t)
	f := managementtest.NewFixture(t)
	se := f.ReadySession(t)
	f.Factory.RunFunc = func(_ context.Context, s mg.RunSpec) (mg.RunResult, error) {
		w := mg.WaitPoint{ID: "wait", Kind: "input", Key: "wait", Info: []byte(`{"message":"请输入金额"}`)}
		if v, ok := s.ResumeInputs["wait"]; ok {
			if v == "100" {
				return mg.RunResult{Outcome: "completed", Output: []byte(v)}, nil
			}
			w.Rejected, w.Reason = true, "金额必须为正数"
		}
		return mg.RunResult{Outcome: "waiting", Waits: []mg.WaitPoint{w}}, nil
	}
	f.StartWorker(t)
	e := serve(t, ctx, f, se.AgentID)
	// 轮询间隔远大于校验耗时，轮询只能看到已经结束的命令。
	h, err := mcpserver.NewHTTPHandler(f.Service, mcpserver.Config{Agents: []mcpserver.Agent{{ID: se.AgentID, Name: "assistant"}}, PollInterval: 300 * time.Millisecond, ActorFromRequest: func(context.Context, *mcp.CallToolRequest) (mg.Actor, error) { return f.Actor, nil }})
	require.NoError(t, err)
	hs := httptest.NewServer(h)
	t.Cleanup(hs.Close)
	e.mcp, err = mcpremote.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: hs.URL})
	require.NoError(t, err)
	t.Cleanup(func() { _ = e.mcp.Close() })
	task := view(t, call(t, ctx, e.mcp, "assistant", map[string]any{"message_id": "提交", "input": "付款"}).StructuredContent)
	require.True(t, answerWait(t, ctx, e, task.ID, `-1`).NeedsInput())
	require.Equal(t, mg.Succeeded, view(t, answerWait(t, ctx, e, task.ID, `100`).StructuredContent).State)
}

type unstableBuildFactory struct {
	*managementtest.Factory
	builds atomic.Int32
}

func (f *unstableBuildFactory) Build(ctx context.Context, v mg.Version, r mg.Resources) (mg.Binding, error) {
	if f.builds.Add(1) == 2 { // 第一次用于初始执行，第二次用于恢复
		return mg.Binding{}, &mg.RetryableBuildError{Err: errors.New("归档存储暂不可用")}
	}
	return f.Factory.Build(ctx, v, r)
}

// 恢复命令因可重试的故障转为 blocked 后会自动继续，task_wait 应等到结果。
func TestTaskWaitFollowsRetriedResume(t *testing.T) {
	ctx := testContext(t)
	f := managementtest.NewFixture(t)
	uf := &unstableBuildFactory{Factory: f.Factory}
	cfg := f.Config()
	cfg.Factories = map[string]mg.Factory{"offline": uf}
	cfg.Limits.BuildRetryDelay = 100 * time.Millisecond
	var err error
	f.Service, err = mg.New(cfg)
	require.NoError(t, err)
	se := f.ReadySession(t)
	f.Factory.RunFunc = func(_ context.Context, s mg.RunSpec) (mg.RunResult, error) {
		if v, ok := s.ResumeInputs["wait"]; ok {
			return mg.RunResult{Outcome: "completed", Output: []byte(v)}, nil
		}
		return mg.RunResult{Outcome: "waiting", Waits: []mg.WaitPoint{{ID: "wait", Kind: "input", Key: "wait", Info: []byte(`{}`)}}}, nil
	}
	f.StartWorker(t)
	e := serve(t, ctx, f, se.AgentID)
	task := view(t, call(t, ctx, e.mcp, "assistant", map[string]any{"message_id": "提交", "input": "付款"}).StructuredContent)
	res := answerWait(t, ctx, e, task.ID, `100`)
	require.False(t, res.NeedsInput())
	require.Equal(t, mg.Succeeded, view(t, res.StructuredContent).State)
	require.EqualValues(t, 3, uf.builds.Load())
}
