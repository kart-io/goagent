package multiagent

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/session"
	hostexec "github.com/kart-io/goagent/execution"
	hostenv "github.com/kart-io/goagent/harness/env"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/testing/mocks"
	"github.com/kart-io/goagent/tools"
)

// memberModel 固定作答，并记录每次请求的全部消息正文。
type memberModel struct {
	mu   sync.Mutex
	reqs []string
}

func (m *memberModel) client() llm.Client {
	var rules []mocks.ScriptedRule
	for range 4 {
		rules = append(rules, mocks.ScriptedRule{Name: "成员", Respond: func(_ context.Context, r *llm.CompletionRequest) (mocks.ScriptedReply, error) {
			var b strings.Builder
			for _, msg := range r.Messages {
				b.WriteString(msg.Content + "\n")
			}
			m.mu.Lock()
			m.reqs = append(m.reqs, b.String())
			m.mu.Unlock()
			return mocks.ScriptedReply{Text: "已核对"}, nil
		}})
	}
	return mocks.NewScriptedClient(rules...)
}

func handoffCall(id, objective string) mocks.ScriptedRule {
	return mocks.ToolCallReply(id, mocks.ToolCall(id, "refund", `{"goal":{"objective":"`+objective+`"}}`))
}

// refundTool 返回只含一个退款成员的交接工具。
func refundTool(t *testing.T, factory AgentFactory, policy IsolationPolicy) interfaces.Tool {
	t.Helper()
	list, err := HandoffTools(Member{Name: "refund", Description: "核对退款", Version: "v1", Factory: factory, IsolationPolicy: policy})
	require.NoError(t, err)
	return list[0]
}

// runParent 在 ctx 中运行一轮父 Agent。
func runParent(t *testing.T, ctx context.Context, tool interfaces.Tool, input string, rules ...mocks.ScriptedRule) error {
	t.Helper()
	spec := builder.Spec{Client: mocks.NewScriptedClient(rules...)}
	withTools(t, tools.DispatchConfig{}, tool)(&spec)
	agent, err := builder.Build(ctx, spec)
	require.NoError(t, err)
	_, err = agent.AsRunnable().Invoke(ctx, input)
	return err
}

// 成员用自己声明的会话，或宿主在 IsolateEnv、工厂 ctx 中绑定的会话；两种都不与委派方冲突。
func TestHandoffMemberDeclaresSession(t *testing.T) {
	s := &sessions{}
	bound := func(ctx context.Context) context.Context { return tools.WithSessionID(ctx, "成员会话") }
	for name, tc := range map[string]struct {
		build  func(AgentFactory) AgentFactory
		spec   func(*builder.Spec)
		policy IsolationPolicy
	}{
		"Identity.SessionID": {spec: func(spec *builder.Spec) { spec.Identity.SessionID = "成员会话" }},
		"工厂 ctx": {build: func(f AgentFactory) AgentFactory {
			return func(ctx context.Context) (tools.OwnedRunnable[any, *builder.AgentOutput], error) {
				return f(bound(ctx))
			}
		}},
		"IsolateEnv": {policy: IsolationPolicy{IsolateEnv: func(ctx context.Context) (context.Context, func(context.Context) error, error) {
			return bound(ctx), nil, nil
		}}},
	} {
		t.Run(name, func(t *testing.T) {
			model, store := &memberModel{}, session.NewMemoryStore()
			factory := s.scripted(model.client(), "", func(spec *builder.Spec) {
				spec.Context.SessionLog = store
				if tc.spec != nil {
					tc.spec(spec)
				}
			})
			if tc.build != nil {
				factory = tc.build(factory)
			}
			require.NoError(t, runParent(t, memoryBudget(t), refundTool(t, factory, tc.policy), "帮我退款", handoffCall("c1", "核对订单 42"), mocks.TextReply("p", "完成")))
			require.Len(t, model.reqs, 1)
			_, err := store.Read(context.Background(), "成员会话", 0)
			require.NoError(t, err)
		})
	}
}

// 成员有自己的会话日志但未声明会话：两次委派互不可见。
func TestHandoffDelegationsDoNotShareHistory(t *testing.T) {
	s, model, store := &sessions{}, &memberModel{}, session.NewMemoryStore()
	tool := refundTool(t, s.scripted(model.client(), "", func(spec *builder.Spec) { spec.Context.SessionLog = store }), IsolationPolicy{})
	require.NoError(t, runParent(t, memoryBudget(t), tool, "核对两单", handoffCall("c1", "核对甲客户订单"), handoffCall("c2", "核对乙客户订单"), mocks.TextReply("p", "完成")))
	require.Len(t, model.reqs, 2)
	require.NotContains(t, model.reqs[1], "甲客户")
}

// 宿主用 execution.Scope 绑定会话日志，成员不做会话配置：成员看不到父对话，也不写父日志。
// 成员在工厂里用工厂 ctx 或委派方 ctx 构建，结果相同。
func TestHandoffMemberDoesNotSeeParentHistory(t *testing.T) {
	for _, captured := range []bool{false, true} {
		s, model, store := &sessions{}, &memberModel{}, session.NewMemoryStore()
		var parentCtx context.Context
		inner := s.scripted(model.client(), "", nil)
		tool := refundTool(t, func(ctx context.Context) (tools.OwnedRunnable[any, *builder.AgentOutput], error) {
			if captured {
				ctx = parentCtx
			}
			return inner(ctx)
		}, IsolationPolicy{})
		turn := func(run, input string, rules ...mocks.ScriptedRule) error {
			scope, err := hostexec.NewScope(hostexec.Config{RunID: run, SessionID: "客户会话", SessionLog: store,
				BudgetConfig: &budget.Config{Version: "v1", MaxModelRequests: 20, MaxToolCalls: 20}})
			require.NoError(t, err)
			ctx, cancel, err := scope.Bind(context.Background())
			require.NoError(t, err)
			defer cancel()
			parentCtx = ctx
			return runParent(t, ctx, tool, input, rules...)
		}
		require.NoError(t, turn("run-1", "我的银行卡尾号 6222，仅限你知道", mocks.TextReply("p0", "好的")))
		require.NoError(t, turn("run-2", "帮我退款", handoffCall("c1", "核对订单 42"), mocks.TextReply("p", "完成")))
		require.Len(t, model.reqs, 1)
		require.NotContains(t, model.reqs[0], "6222")
		events, err := store.Read(context.Background(), "客户会话", 0)
		require.NoError(t, err)
		starts := 0
		for _, ev := range events {
			if ev.Type == constants.SessionEventTurnStart {
				starts++
			}
		}
		require.Equal(t, 2, starts, "父日志只含父 Agent 的两轮")
	}
}

// 宿主复用同一个未声明会话的成员实例时报错，不把上一次委派的对话带给下一次。
func TestHandoffReusedMemberInstanceRejected(t *testing.T) {
	model, store := &memberModel{}, session.NewMemoryStore()
	agent, err := builder.Build(context.Background(), builder.Spec{Client: model.client(), Context: builder.ContextConfig{SessionLog: store}})
	require.NoError(t, err)
	tool := refundTool(t, func(context.Context) (tools.OwnedRunnable[any, *builder.AgentOutput], error) {
		return tools.OwnedRunnable[any, *builder.AgentOutput]{Runnable: agent.AsRunnable(), Close: func(context.Context) error { return nil }}, nil
	}, IsolationPolicy{})
	for i, objective := range []string{"核对甲客户订单", "核对乙客户订单"} {
		out, err := tool.Invoke(memoryBudget(t), &interfaces.ToolInput{Args: map[string]any{"goal": map[string]any{"objective": objective}}})
		require.NoError(t, err)
		raw, err := json.Marshal(out.Result)
		require.NoError(t, err)
		require.Equal(t, i == 1, strings.Contains(string(raw), "failure"), string(raw))
	}
	require.Len(t, model.reqs, 1)
}

// 成员自建 Scope 时用 Scope 的会话；成员改动的文件仍可由宿主按父会话查询和回滚。
func TestHandoffMemberScopeAndCheckpoint(t *testing.T) {
	fs, err := hostenv.NewLocalFS(t.TempDir())
	require.NoError(t, err)
	files := hostenv.NewCheckpointed(fs)
	var seen string
	tool := refundTool(t, func(context.Context) (tools.OwnedRunnable[any, *builder.AgentOutput], error) {
		return tools.OwnedRunnable[any, *builder.AgentOutput]{Runnable: core.NewRunnableFunc(func(ctx context.Context, _ any) (*builder.AgentOutput, error) {
			controller, _ := budget.FromContext(ctx)
			scope, err := hostexec.NewScope(hostexec.Config{RunID: controller.Configuration().RootKey, SessionID: "成员会话", Budget: controller})
			if err != nil {
				return nil, err
			}
			ctx, cancel, err := scope.Bind(ctx)
			if err != nil {
				return nil, err
			}
			defer cancel()
			seen = tools.SessionIDFrom(ctx)
			_, err = files.WriteFile(ctx, "退款单.txt", []byte("同意"), hostenv.WriteIntent{})
			return &builder.AgentOutput{Result: "已写入"}, err
		}), Close: func(context.Context) error { return nil }}, nil
	}, IsolationPolicy{})
	for _, parent := range []string{"客户会话", ""} {
		ctx := tools.WithSessionID(memoryBudget(t), parent)
		_, err := tool.Invoke(ctx, &interfaces.ToolInput{Args: map[string]any{"goal": map[string]any{"objective": "写退款单"}}})
		require.NoError(t, err)
		require.Equal(t, "成员会话", seen)
		require.Len(t, files.ChangesFor(ctx), 1)
		require.NoError(t, files.Revert(ctx))
		require.Empty(t, files.Changes())
	}
}

// 持久调用重入时派生会话不变；不同调用、不同成员各不相同。
func TestHandoffSessionStableAcrossResume(t *testing.T) {
	e := newEnv(t, "run-1")
	at := func(key, member string) string {
		return tools.SessionIDFrom(withOwnSession(durable.WithJournal(durable.WithExecutionKey(context.Background(), key), e.store), "handoff-", member))
	}
	require.Equal(t, at("调用一", "refund"), at("调用一", "refund"))
	require.NotEqual(t, at("调用一", "refund"), at("调用二", "refund"))
	require.NotEqual(t, at("调用一", "refund"), at("调用一", "audit"))

	// 经 Dispatcher 真实派发：第一次因日志故障中断，重入后成员仍在同一会话中。
	var ids []string
	list, err := HandoffTools(Member{Name: "refund", Description: "核对退款", Version: "v1", Resumable: true,
		Factory: (&sessions{}).fake(func(ctx context.Context, _ any) (any, error) {
			ids = append(ids, tools.SessionIDFrom(ctx))
			if len(ids) == 1 {
				return nil, durable.ErrJournalUnavailable
			}
			return "已核对", nil
		})})
	require.NoError(t, err)
	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(list[0]))
	d, err := tools.NewDispatcher(reg, tools.DispatchConfig{})
	require.NoError(t, err)
	call := func() error {
		ctx := durable.WithJournal(durable.WithExecutionKey(e.ctx(), "run-1"), e.store)
		_, err := d.Invoke(ctx, tools.ToolRequest{Name: "refund", Input: &interfaces.ToolInput{CallID: "c1", ExecutionKey: "run-1/c1", Args: map[string]any{"goal": map[string]any{"objective": "核对订单 42"}}}})
		return err
	}
	require.ErrorIs(t, call(), durable.ErrJournalUnavailable)
	e.restart()
	require.NoError(t, call())
	require.Len(t, ids, 2)
	require.Equal(t, ids[0], ids[1])
	require.True(t, strings.HasPrefix(ids[0], "handoff-"))
}
