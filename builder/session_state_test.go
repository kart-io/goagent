package builder

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/core/state"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/testing/mocks"
	"github.com/kart-io/goagent/tools"
)

var countRef = state.CellRef{Scope: "test", Key: "count"}

func setCount(t *testing.T, m *state.MechanicalState, n int) {
	t.Helper()
	require.NoError(t, m.SetCell(state.StateCell{
		Scope: countRef.Scope, Key: countRef.Key, Value: n,
		Provenance: state.Provenance{ProducerTool: "test", CallID: "set"},
	}))
}

// readCount 统一读出 count：内存中是 int，从会话日志恢复后是 JSON 数字。
func readCount(t *testing.T, m *state.MechanicalState) int {
	t.Helper()
	cell, ok := m.GetCell(countRef)
	if !ok {
		return 0
	}
	raw, err := json.Marshal(cell.Value)
	require.NoError(t, err)
	var n int
	require.NoError(t, json.Unmarshal(raw, &n))
	return n
}

func replies(answers ...string) *mocks.ScriptedClient {
	rules := make([]mocks.ScriptedRule, len(answers))
	for i, a := range answers {
		rules[i] = mocks.TextReply(a, a)
	}
	return mocks.NewScriptedClient(rules...)
}

func newCounterAgent(t *testing.T, store session.Store, answers ...string) *ConfigurableAgent {
	t.Helper()
	agent, err := Build(context.Background(), Spec{Loop: LoopConfig{Unbounded: true}, Client: replies(answers...), Identity: IdentityConfig{SessionID: "a"}, Context: ContextConfig{SessionLog: store, SessionState: true}})
	require.NoError(t, err)
	return agent
}

func runTurn(t *testing.T, agent *ConfigurableAgent, session string) {
	t.Helper()
	_, err := agent.AsRunnable().Invoke(tools.WithSessionID(context.Background(), session), "hi")
	require.NoError(t, err)
}

func count(t *testing.T, agent *ConfigurableAgent) int {
	t.Helper()
	return readCount(t, agent.GetState().Mechanical)
}

// 新进程中的 Agent 从会话日志恢复统一状态。
func TestSessionStateRestoresAcrossProcesses(t *testing.T) {
	store := session.NewMemoryStore()
	first := newCounterAgent(t, store, "一")
	setCount(t, first.GetState().Mechanical, 3)
	runTurn(t, first, "a")

	second := newCounterAgent(t, store, "二")
	runTurn(t, second, "a")
	require.Equal(t, 3, count(t, second))
}

// 一个 Agent 实例终身绑定单一会话，切换会话报错；不同会话使用各自实例共享同一日志存储时状态完全隔离。
func TestSessionStateFollowsSession(t *testing.T) {
	store := session.NewMemoryStore()
	agentA := newCounterAgent(t, store, "1", "3")
	setCount(t, agentA.GetState().Mechanical, 5)
	runTurn(t, agentA, "a")

	_, err := agentA.AsRunnable().Invoke(tools.WithSessionID(context.Background(), "b"), "hi")
	require.Error(t, err)
	require.Equal(t, agentErrors.KindConflict, agentErrors.KindOf(err), "%v", err)

	agentB, err := Build(context.Background(), Spec{Loop: LoopConfig{Unbounded: true}, Client: replies("2"), Identity: IdentityConfig{SessionID: "b"}, Context: ContextConfig{SessionLog: store, SessionState: true}})
	require.NoError(t, err)
	runTurn(t, agentB, "b")
	require.Equal(t, 0, count(t, agentB), "会话 b 不应继承会话 a 的状态")
	setCount(t, agentB.GetState().Mechanical, 7)

	runTurn(t, agentA, "a")
	require.Equal(t, 5, count(t, agentA))
}

// 退回会话后状态随之退回到被保留的最后一轮。
func TestSessionStateFollowsRewind(t *testing.T) {
	ctx := context.Background()
	store := session.NewMemoryStore()
	agent := newCounterAgent(t, store, "1", "2", "3")
	setCount(t, agent.GetState().Mechanical, 1)
	runTurn(t, agent, "a")
	kept := session.LastSeq(sessionEvents(t, store, "a"))
	setCount(t, agent.GetState().Mechanical, 2)
	runTurn(t, agent, "a")

	_, err := session.Rewind(ctx, store, "a", kept, session.LastSeq(sessionEvents(t, store, "a")))
	require.NoError(t, err)
	runTurn(t, agent, "a")
	require.Equal(t, 1, count(t, agent))
}

func TestSessionStateRequiresLog(t *testing.T) {
	_, err := Build(context.Background(), Spec{Client: replies(), Context: ContextConfig{SessionState: true}})
	require.ErrorContains(t, err, "SessionState")
}

// 恢复写回构建时的同一个状态对象：GetState 与工具在 ctx 中看到的机械状态始终一致。
func TestSessionStateRestoresInPlace(t *testing.T) {
	store := session.NewMemoryStore()
	first := newCounterAgent(t, store, "一")
	setCount(t, first.GetState().Mechanical, 4)
	runTurn(t, first, "a")

	var seen *state.MechanicalState
	probe := &mechanicalTool{name: "probe", run: func(m *state.MechanicalState) (string, error) {
		seen = m
		return "ok", nil
	}}
	client := mocks.NewScriptedClient(
		mocks.ToolCallReply("t1", mocks.ToolCall("c1", "probe", `{}`)),
		mocks.TextReply("t2", "完成"),
	)
	second, err := Build(context.Background(), allowBare(Spec{Loop: LoopConfig{Unbounded: true}, Client: client, Tools: []interfaces.Tool{probe}, Identity: IdentityConfig{SessionID: "a"}, Context: ContextConfig{SessionLog: store, SessionState: true}}))
	require.NoError(t, err)
	mechanical := second.GetState().Mechanical
	runTurn(t, second, "a")

	require.Same(t, mechanical, second.GetState().Mechanical)
	require.Same(t, mechanical, seen)
	require.Equal(t, 4, readCount(t, seen))
}

// mechanicalTool 在执行时读写 ctx 绑定的机械状态，供测试观察 Agent 的绑定行为。
type mechanicalTool struct {
	name string
	run  func(*state.MechanicalState) (string, error)
}

func (t *mechanicalTool) Name() string        { return t.name }
func (t *mechanicalTool) Description() string { return t.name }
func (t *mechanicalTool) ArgsSchema() string  { return `{"type":"object"}` }
func (t *mechanicalTool) Invoke(ctx context.Context, _ *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
	m, ok := state.MechanicalStateFrom(ctx)
	if !ok {
		return nil, errors.New("ctx 未绑定机械状态")
	}
	out, err := t.run(m)
	if err != nil {
		return nil, err
	}
	return &interfaces.ToolOutput{Success: true, Result: out}, nil
}

// newBumpTool 把 count 改写为 99，用来观察失败轮次的修改是否被撤回。
func newBumpTool() *mechanicalTool {
	return &mechanicalTool{name: "bump", run: func(m *state.MechanicalState) (string, error) {
		return "ok", m.SetCell(state.StateCell{
			Scope: countRef.Scope, Key: countRef.Key, Value: 99,
			Provenance: state.Provenance{ProducerTool: "bump", CallID: "c1"},
		})
	}}
}

// 失败的轮次被撤销，它对状态的修改也随之撤回：下一轮从最后一次成功记录的状态开始。
func TestSessionStateDiscardsAbortedTurn(t *testing.T) {
	store := session.NewMemoryStore()
	client := mocks.NewScriptedClient(
		mocks.TextReply("t1", "一"),
		mocks.ToolCallReply("t2", mocks.ToolCall("c1", "bump", `{}`)),
		mocks.ScriptedRule{Name: "fail", Respond: func(context.Context, *llm.CompletionRequest) (mocks.ScriptedReply, error) {
			return mocks.ScriptedReply{}, errors.New("模型不可用")
		}},
		mocks.TextReply("t3", "三"),
	)
	agent, err := Build(context.Background(), allowBare(Spec{Loop: LoopConfig{Unbounded: true}, Client: client, Tools: []interfaces.Tool{newBumpTool()}, Identity: IdentityConfig{SessionID: "a"}, Context: ContextConfig{SessionLog: store, SessionState: true}}))
	require.NoError(t, err)
	setCount(t, agent.GetState().Mechanical, 1)
	runTurn(t, agent, "a")
	_, err = agent.AsRunnable().Invoke(tools.WithSessionID(context.Background(), "a"), "改")
	require.Error(t, err)

	runTurn(t, agent, "a")
	require.Equal(t, 1, count(t, agent))
	recorded, _, err := session.LastState(sessionEvents(t, store, "a"))
	require.NoError(t, err)
	restored := state.NewUnifiedState(state.GoalAnchor{})
	require.NoError(t, json.Unmarshal(recorded, restored))
	require.Equal(t, 1, readCount(t, restored.Mechanical))
}

// 重放已完成的持久轮次后，状态是该轮结束时记录的状态，而不是轮次开始前的状态。
func TestSessionStateAfterCompletedReplay(t *testing.T) {
	store := session.NewMemoryStore()
	run := func() *ConfigurableAgent {
		client := mocks.NewScriptedClient(
			mocks.ToolCallReply("t1", mocks.ToolCall("c1", "bump", `{}`)),
			mocks.TextReply("t2", "完成"),
		)
		dispatched, err := dispatcherTools(tools.DispatchConfig{}, newBumpTool())
		require.NoError(t, err)
		agent, err := Build(context.Background(), allowBare(Spec{Loop: LoopConfig{Unbounded: true}, Client: client, Tools: dispatched, Identity: IdentityConfig{SessionID: "a", DurableScope: "replay"}, Context: ContextConfig{SessionLog: store, SessionState: true}}))
		require.NoError(t, err)
		ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "run-1"), session.DurableStore(store, "a"))
		_, err = agent.AsRunnable().Invoke(ctx, "改")
		require.NoError(t, err)
		return agent
	}
	require.Equal(t, 99, count(t, run()))
	require.Equal(t, 99, count(t, run()), "新进程重放已完成的轮次")
}

// 宿主已在 ctx 绑定状态时拒绝执行，不静默替换成 Agent 自己的状态，绑定的就是 Agent 自己的状态也一样。
func TestExecuteRejectsHostBoundState(t *testing.T) {
	agent, err := Build(context.Background(), Spec{Loop: LoopConfig{Unbounded: true}, Client: replies("不会到达")})
	require.NoError(t, err)
	for _, tc := range []struct {
		name string
		bind func(context.Context) context.Context
	}{
		{"机械状态", func(ctx context.Context) context.Context {
			return state.WithMechanicalState(ctx, state.NewMechanicalState())
		}},
		{"整份状态", func(ctx context.Context) context.Context {
			return state.WithUnifiedState(ctx, state.NewUnifiedState(state.GoalAnchor{}))
		}},
		{"Agent 自己的状态", func(ctx context.Context) context.Context { return state.WithUnifiedState(ctx, agent.GetState()) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := agent.AsRunnable().Invoke(tc.bind(context.Background()), "hi")
			require.Error(t, err)
			require.Equal(t, agentErrors.KindInvalidConfig, agentErrors.KindOf(err), "%v", err)
		})
	}
}

// 嵌套 Agent 开始时继承外层污点（fetch 只读，不受污点审批影响），读到的不可信内容在返回时（含失败）交回外层。
// delegate 是裸工具，外层把它确认为只读后污点下仍可调用。
func TestNestedAgentPropagatesTaint(t *testing.T) {
	for _, tc := range []struct {
		name    string
		replies []mocks.ScriptedRule
		failed  bool
	}{
		{name: "成功", replies: []mocks.ScriptedRule{
			mocks.ToolCallReply("i1", mocks.ToolCall("c1", "fetch", `{}`)),
			mocks.TextReply("i2", "内层完成"),
		}},
		{name: "失败", replies: []mocks.ScriptedRule{mocks.ToolCallReply("i1", mocks.ToolCall("c1", "fetch", `{}`))}, failed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := tools.NewRegistry()
			fetch := tools.NewBaseTool("fetch", "fetch", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
				return &interfaces.ToolOutput{Success: true, Result: "page", Labels: map[string]string{"source": "web"}}, nil
			}).WithMetadata(interfaces.ToolMetadata{ReadOnly: true, UntrustedOutput: true})
			require.NoError(t, reg.Register(fetch))
			d, err := tools.NewDispatcher(reg, tools.DispatchConfig{MetadataOverrides: map[string]tools.MetadataOverride{"fetch": selfReported(fetch)}})
			require.NoError(t, err)
			inner, err := Build(context.Background(), Spec{Loop: LoopConfig{Unbounded: true}, Client: mocks.NewScriptedClient(tc.replies...), Dispatcher: d})
			require.NoError(t, err)

			outer, err := Build(context.Background(), allowBare(Spec{Loop: LoopConfig{Unbounded: true}, Client: mocks.NewScriptedClient(
				mocks.ToolCallReply("o1", mocks.ToolCall("c1", "delegate", `{}`)),
				mocks.TextReply("o2", "外层完成"),
			), Tools: []interfaces.Tool{&delegateTool{name: "delegate", inner: inner}}, ToolOverrides: map[string]tools.MetadataOverride{"delegate": {ReadOnly: true, Danger: interfaces.DangerLow}}}))
			require.NoError(t, err)
			outer.GetState().AddTaint("source:mail")

			_, err = outer.AsRunnable().Invoke(context.Background(), "hi")
			if tc.failed {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			want := []string{"source:mail", "source:web", "tool:fetch"}
			require.Equal(t, want, inner.GetState().TaintedBy())
			require.Equal(t, want, outer.GetState().TaintedBy())
		})
	}
}

// 嵌套 Agent 的工具读写嵌套 Agent 自己的机械状态，返回外层后外层工具仍看到外层状态。
func TestNestedAgentShadowsOuterMechanicalState(t *testing.T) {
	var innerSeen, outerSeen *state.MechanicalState
	inner, err := Build(context.Background(), allowBare(Spec{Loop: LoopConfig{Unbounded: true}, Client: mocks.NewScriptedClient(
		mocks.ToolCallReply("i1", mocks.ToolCall("c1", "inner_probe", `{}`)),
		mocks.TextReply("i2", "内层完成"),
	), Tools: []interfaces.Tool{&mechanicalTool{name: "inner_probe", run: func(m *state.MechanicalState) (string, error) {
		innerSeen = m
		return "ok", nil
	}}}}))
	require.NoError(t, err)

	delegate := &delegateTool{name: "delegate", inner: inner}
	outerProbe := &mechanicalTool{name: "outer_probe", run: func(m *state.MechanicalState) (string, error) {
		outerSeen = m
		return "ok", nil
	}}
	outer, err := Build(context.Background(), allowBare(Spec{Loop: LoopConfig{Unbounded: true}, Client: mocks.NewScriptedClient(
		mocks.ToolCallReply("o1", mocks.ToolCall("c1", "delegate", `{}`)),
		mocks.ToolCallReply("o2", mocks.ToolCall("c2", "outer_probe", `{}`)),
		mocks.TextReply("o3", "外层完成"),
	), Tools: []interfaces.Tool{delegate, outerProbe}}))
	require.NoError(t, err)

	_, err = outer.AsRunnable().Invoke(context.Background(), "hi")
	require.NoError(t, err)
	require.Same(t, inner.GetState().Mechanical, innerSeen)
	require.Same(t, outer.GetState().Mechanical, outerSeen)
	require.NotSame(t, innerSeen, outerSeen)
}

// delegateTool 在工具调用的 ctx 中运行另一个 Agent。
type delegateTool struct {
	name  string
	inner *ConfigurableAgent
}

func (t *delegateTool) Name() string        { return t.name }
func (t *delegateTool) Description() string { return t.name }
func (t *delegateTool) ArgsSchema() string  { return `{"type":"object"}` }
func (t *delegateTool) Invoke(ctx context.Context, _ *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
	if _, err := t.inner.AsRunnable().Invoke(ctx, "子任务"); err != nil {
		return nil, err
	}
	return &interfaces.ToolOutput{Success: true, Result: "ok"}, nil
}

// 零值 UnifiedState 缺少机械平面与工作区，构建时拒绝而不是在执行时空指针。
func TestBuildRejectsZeroValueState(t *testing.T) {
	_, err := Build(context.Background(), Spec{Client: replies(), State: &state.UnifiedState{}})
	require.Error(t, err)
	require.Equal(t, agentErrors.KindInvalidConfig, agentErrors.KindOf(err), "%v", err)
}
