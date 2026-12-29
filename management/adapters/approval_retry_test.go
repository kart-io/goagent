package adapters

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/interfaces"
	mg "github.com/kart-io/goagent/management"
	"github.com/kart-io/goagent/management/memstore"
	"github.com/kart-io/goagent/testing/mocks"
	"github.com/kart-io/goagent/tools"
	"github.com/kart-io/goagent/workflow"
)

// blinkStore 在事务外读取“已决定”的审批时返回一次暂时性存储错误，模拟数据库瞬断。
type blinkStore struct {
	*memstore.Store
	armed atomic.Bool
	fired atomic.Int32
}

func (s *blinkStore) Get(ctx context.Context, kind, tenant, id string) (mg.Document, error) {
	d, err := s.Store.Get(ctx, kind, tenant, id)
	if err == nil && kind == "approvals" && s.armed.Load() {
		var ap mg.Approval
		if json.Unmarshal(d.Data, &ap) == nil && ap.State != "pending" && s.armed.CompareAndSwap(true, false) {
			s.fired.Add(1)
			return mg.Document{}, errors.New("数据库连接瞬断")
		}
	}
	return d, err
}

type approvalEnv struct {
	s     *mg.Service
	store *blinkStore
	actor mg.Actor
	task  mg.Task
}

func startApproval(t *testing.T, f mg.Factory) *approvalEnv {
	t.Helper()
	ctx := context.Background()
	st := &blinkStore{Store: memstore.New()}
	logs := session.NewMemoryStore()
	s, err := mg.New(mg.Config{Store: st, Sessions: logs, HistoryReader: memstore.History{Sessions: logs}, Authorizer: mg.TenantAuthorizer{}, Factories: map[string]mg.Factory{"k": f}, UnlimitedRemoteTaskBudget: true, Limits: mg.Limits{BuildRetryDelay: 20 * time.Millisecond}})
	require.NoError(t, err)
	a := mg.Actor{TenantID: "租户", Subject: "张三"}
	ag, err := s.RegisterAgent(ctx, a, mg.RegisterAgentRequest{IdempotencyKey: "a", Name: "退款助手"})
	require.NoError(t, err)
	v, err := s.SaveVersion(ctx, a, mg.SaveVersionRequest{IdempotencyKey: "v", AgentID: ag.ID, Version: "v1", RunnerKind: "k", ImplementationVersion: "i1", Config: []byte(`{}`)})
	require.NoError(t, err)
	_, err = s.PublishVersion(ctx, a, mg.PublishRequest{IdempotencyKey: "p", AgentID: ag.ID, Version: v.Version, ExpectedRevision: ag.Revision})
	require.NoError(t, err)
	se, err := s.CreateSession(ctx, a, mg.CreateSessionRequest{IdempotencyKey: "s", AgentID: ag.ID})
	require.NoError(t, err)
	wctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- mg.NewWorker(s).Run(wctx) }()
	t.Cleanup(func() { cancel(); <-done })
	require.Eventually(t, func() bool { x, e := s.GetSession(ctx, a, se.ID); return e == nil && x.Status == "ready" }, 5*time.Second, 5*time.Millisecond)
	task, err := s.SubmitTask(ctx, a, mg.SubmitTaskRequest{IdempotencyKey: "t", SessionID: se.ID, Input: []byte(`"退款"`)})
	require.NoError(t, err)
	return &approvalEnv{s, st, a, task}
}

func (e *approvalEnv) until(t *testing.T, ok func(mg.Task) bool) mg.Task {
	t.Helper()
	var x mg.Task
	require.Eventually(t, func() bool {
		var err error
		x, err = e.s.GetTask(context.Background(), e.actor, e.task.ID)
		return err == nil && ok(x)
	}, 5*time.Second, 5*time.Millisecond)
	return x
}

// decide 批准当前待决定的审批，返回决定后的审批和已经结束的续跑命令。
func (e *approvalEnv) decide(t *testing.T, key string) (mg.Approval, mg.Command) {
	t.Helper()
	ctx := context.Background()
	p, err := e.s.ListApprovals(ctx, e.actor, mg.Query{TaskID: e.task.ID})
	require.NoError(t, err)
	require.Len(t, p.Items, 1)
	require.Equal(t, "pending", p.Items[0].State)
	ap, err := e.s.DecideApproval(ctx, e.actor, mg.DecisionRequest{IdempotencyKey: key, ApprovalID: p.Items[0].ID, ExpectedRevision: p.Items[0].Revision, Decision: "approve"})
	require.NoError(t, err)
	var c mg.Command
	require.Eventually(t, func() bool {
		c, err = e.s.GetCommand(ctx, e.actor, ap.CommandID)
		return err == nil && (c.State == "applied" || c.State == "conflict")
	}, 5*time.Second, 5*time.Millisecond)
	return ap, c
}

func payGraph(t *testing.T, r mg.Resources, runs *atomic.Int32, opts ...workflow.DurableOption[string]) (*workflow.DurableGraph[string], func(context.Context) error, error) {
	g := workflow.NewGraph[string]()
	require.NoError(t, g.AddNode("pay", func(_ context.Context, s string) (string, error) { runs.Add(1); return s + "完成", nil }))
	require.NoError(t, g.AddEdge(constants.WorkflowStart, "pay"))
	require.NoError(t, g.AddEdge("pay", constants.WorkflowEnd))
	d, err := g.CompileDurable(context.Background(), workflow.DurableConfig{Store: r.Journal, Version: "v1", ApprovalNodes: []string{"pay"}}, opts...)
	return d, nil, err
}

func textInput(raw json.RawMessage) (s string, err error) { err = json.Unmarshal(raw, &s); return }
func acceptVersion(context.Context, mg.Version) error     { return nil }

func keepState(_ context.Context, _ string, s *workflow.GraphSnapshot[string], _ json.RawMessage) (string, error) {
	return s.State, nil
}

func TestNativeApprovalReadFailureKeepsDecision(t *testing.T) {
	var effects atomic.Int32
	model := mocks.NewScriptedClient(mocks.ToolCallReply("申请退款", mocks.ToolCall("c1", "refund", `{}`)), mocks.TextReply("回复", "已退款"))
	e := startApproval(t, NativeFactory{Check: acceptVersion, BuildAgent: func(_ context.Context, _ mg.Version, _ mg.Resources, ap tools.Approver) (builder.Spec, func(context.Context) error, error) {
		reg := tools.NewRegistry()
		if err := reg.Register(tools.NewBaseTool("refund", "退款", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			effects.Add(1)
			return &interfaces.ToolOutput{Success: true, Result: "回执"}, nil
		})); err != nil {
			return builder.Spec{}, nil, err
		}
		d, err := tools.NewDispatcher(reg, tools.DispatchConfig{Pipeline: &tools.Pipeline{Approver: ap, Pre: []tools.PreRule{{Spec: tools.HookSpec{Name: "ask"}, Hook: func(context.Context, *tools.Call) (tools.PreDecision, error) {
			return tools.PreDecision{Kind: tools.PreAsk}, nil
		}}}}})
		if err != nil {
			return builder.Spec{}, nil, err
		}
		return builder.Spec{Client: model, Tools: d.Tools(), Loop: builder.LoopConfig{MaxIterations: 4}}, nil, nil
	}})
	e.until(t, func(x mg.Task) bool { return x.State == mg.WaitingApproval })
	requireDecisionKept(t, e, &effects)
}

// requireDecisionKept 在应用决定时让审批记录读取失败一次：决定不能丢，也不需要再次决定。
func requireDecisionKept(t *testing.T, e *approvalEnv, effects *atomic.Int32) {
	t.Helper()
	e.store.armed.Store(true)
	ap, c := e.decide(t, "批准")
	require.EqualValues(t, 1, e.store.fired.Load())
	require.Equal(t, "applied", c.State, c.ErrorKind)
	e.until(t, func(x mg.Task) bool { return x.State == mg.Succeeded })
	now, err := e.s.GetApproval(context.Background(), e.actor, ap.ID)
	require.NoError(t, err)
	require.Equal(t, "approved", now.State)
	require.EqualValues(t, 1, effects.Load())
}

func startPayGraph(t *testing.T, runs *atomic.Int32, opts ...workflow.DurableOption[string]) *approvalEnv {
	t.Helper()
	e := startApproval(t, GraphFactory[string]{Check: acceptVersion, Initial: textInput, BuildGraph: func(_ context.Context, _ mg.Version, r mg.Resources) (*workflow.DurableGraph[string], func(context.Context) error, error) {
		return payGraph(t, r, runs, opts...)
	}})
	e.until(t, func(x mg.Task) bool { return x.State == mg.WaitingApproval })
	return e
}

func TestGraphApprovalReadFailureKeepsDecision(t *testing.T) {
	var runs atomic.Int32
	requireDecisionKept(t, startPayGraph(t, &runs, workflow.WithResumeHandler(keepState)), &runs)
}

// 图没有采纳审批决定时任务仍在等待，审批须回到待决定，条件满足后再次批准即可继续。
func TestGraphRejectedDecisionCanBeDecidedAgain(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts func(check func() error) []workflow.DurableOption[string]
	}{
		{"ResumeHandler拒绝", func(check func() error) []workflow.DurableOption[string] {
			return []workflow.DurableOption[string]{workflow.WithResumeHandler(func(_ context.Context, _ string, s *workflow.GraphSnapshot[string], _ json.RawMessage) (string, error) {
				return s.State, check()
			})}
		}},
		{"BeforeApprove拒绝", func(check func() error) []workflow.DurableOption[string] {
			return []workflow.DurableOption[string]{workflow.WithResumeHandler(keepState), workflow.WithBeforeApprove(func(context.Context, string, *workflow.GraphSnapshot[string]) error {
				return check()
			})}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var runs, checks atomic.Int32
			e := startPayGraph(t, &runs, tc.opts(func() error {
				if checks.Add(1) == 1 {
					return errors.New("额度尚未到账")
				}
				return nil
			})...)
			_, c := e.decide(t, "首次批准")
			require.Equal(t, "conflict", c.State)
			require.Equal(t, "validation_rejected", c.ErrorKind)
			x := e.until(t, func(mg.Task) bool { return true })
			require.Equal(t, mg.WaitingApproval, x.State)
			require.Len(t, x.Waits, 1)
			require.True(t, x.Waits[0].Rejected)
			require.Zero(t, runs.Load())

			ap, c := e.decide(t, "再次批准")
			require.Equal(t, "applied", c.State, c.ErrorKind)
			e.until(t, func(x mg.Task) bool { return x.State == mg.Succeeded })
			now, err := e.s.GetApproval(context.Background(), e.actor, ap.ID)
			require.NoError(t, err)
			require.Equal(t, "approved", now.State)
			require.EqualValues(t, 1, runs.Load())
		})
	}
}
