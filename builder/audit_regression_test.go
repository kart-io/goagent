package builder

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder/contextpolicy"
	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/session"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/testing/mocks"
	"github.com/kart-io/goagent/tools"
)

// 计费回合的意图信封含模型元数据；PriorIntents 还原旧模型名后，元数据也必须随之还原才能命中旧记录。
func TestTurnMigrationBilledTurnRestoresPriorIntentModelMetadata(t *testing.T) {
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "node"), store)
	b, err := budget.NewDurable(budget.Config{RootKey: "r1", Version: "v1", MaxModelRequests: 5}, store)
	require.NoError(t, err)
	ctx = budget.WithController(ctx, b)
	model := nativeModel([]*llm.StreamChunk{{Done: true, FinishReason: "stop", Content: "m1-answer"}})
	emit := func(AgentEvent) error { return nil }
	request := func(name string) *llm.CompletionRequest {
		return &llm.CompletionRequest{Model: name, Messages: []llm.Message{{Role: "user", Content: "hi"}}}
	}

	oldReq := request("m1")
	_, err = readJournaledTurn(withModelMetadata(ctx, model, oldReq), 0, model, oldReq, nil, false, false, recallSlot{}, nil, emit)
	require.NoError(t, err)

	newReq := request("m2")
	migCtx := withTurnMigration(withModelMetadata(ctx, model, newReq), &TurnMigrationPolicy{
		PriorIntents: []func(TurnIntent) TurnIntent{func(ti TurnIntent) TurnIntent {
			ti.Request.Model = "m1"
			return ti
		}},
	})
	turn, err := readJournaledTurn(migCtx, 0, model, newReq, nil, false, false, recallSlot{}, nil, emit)
	require.NoError(t, err)
	require.Equal(t, "m1-answer", turn.Content)
	require.Len(t, model.requests, 1, "命中旧记录时不应再次调用模型")
}

// 非最终回合过滤器收空工具集时，开启 ToolErrorFeedback 应把幻觉出的工具调用作为错误反馈给模型，而不是中断运行。
func TestToolErrorFeedbackRecoversOnNonFinalTurnWithoutTools(t *testing.T) {
	tests := []struct {
		name     string
		feedback bool
		wantErr  bool
	}{
		{"开启反馈后模型可自行纠正", true, false},
		{"未开启反馈时直接报错", false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			model := nativeModel(toolCalls(nativeCall("c1", "search", "{}")), finalAnswer("纠正后的答案"))
			noTools := func(_ context.Context, s *ToolSelection) (ToolFilterResult, error) {
				if s.Step == 0 {
					return ToolFilterResult{Keep: []string{}}, nil
				}
				return ToolFilterResult{Keep: []string{"search"}}, nil
			}
			agent, err := Build(context.Background(), allowBare(Spec{
				Client: model,
				Tools:  []interfaces.Tool{NewMockTool("search", "结果")},
				Loop:   LoopConfig{MaxIterations: 4, ToolErrorFeedback: tt.feedback},
				Hooks:  HooksConfig{ToolFilters: []HookRule[ToolFilterHook]{{Spec: testSpec("empty-first", ""), Hook: noTools}}},
			}))
			require.NoError(t, err)
			out, err := agent.AsRunnable().Invoke(context.Background(), "查")
			if tt.wantErr {
				require.True(t, agentErrors.IsKind(err, agentErrors.KindInternal), "未开启反馈时应以内部错误中断: %v", err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "纠正后的答案", out.Result)
			require.Len(t, model.requests, 2)
			msgs := model.requests[1].Messages
			require.Equal(t, "tool", msgs[len(msgs)-1].Role, "幻觉出的调用以工具消息回馈")
		})
	}
}

// 嵌套 Agent 从会话日志恢复状态会覆盖整个状态对象；外层已有的污点必须在恢复后保留。
// delegate 是非只读的裸工具，外层须显式放行污点后的调用。
func TestSessionStateRestoreKeepsOuterTaint(t *testing.T) {
	store := session.NewMemoryStore()
	newInner := func(answer string) *ConfigurableAgent {
		agent, err := Build(context.Background(), Spec{Loop: LoopConfig{Unbounded: true}, Client: replies(answer), Identity: IdentityConfig{SessionID: "a"}, Context: ContextConfig{SessionLog: store, SessionState: true}})
		require.NoError(t, err)
		return agent
	}
	first := newInner("一")
	setCount(t, first.GetState().Mechanical, 3)
	runTurn(t, first, "a")
	require.Empty(t, first.GetState().TaintedBy())

	// 新进程的内层 Agent 首次执行即需要从日志恢复。
	second := newInner("二")
	outer, err := Build(context.Background(), allowBare(Spec{Loop: LoopConfig{Unbounded: true}, Client: mocks.NewScriptedClient(
		mocks.ToolCallReply("o1", mocks.ToolCall("c1", "delegate", `{}`)),
		mocks.TextReply("o2", "外层完成"),
	), Tools: []interfaces.Tool{&delegateTool{name: "delegate", inner: second}}, ToolOverrides: map[string]tools.MetadataOverride{"delegate": {ReadOnly: true, Danger: interfaces.DangerLow}}}))
	require.NoError(t, err)
	outer.GetState().AddTaint("source:mail")

	_, err = outer.AsRunnable().Invoke(tools.WithSessionID(context.Background(), "a"), "hi")
	require.NoError(t, err)
	require.Equal(t, 3, count(t, second), "状态确实从日志恢复")
	require.Contains(t, second.GetState().TaintedBy(), "source:mail")
}

// 持久运行的请求形状必须可重放：上下文超长时不能由压缩钩子临场改写对话重试，非持久运行则照常恢复。
func TestCompactionRecoverSkippedInDurableRun(t *testing.T) {
	tooLong := &llm.ProviderError{StatusCode: 400, Err: errors.New("This model's maximum context length is 8192 tokens")}
	tests := []struct {
		name    string
		durable bool
	}{
		{"非持久运行压缩后重试成功", false},
		{"持久运行直接返回原错误", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, err := contextpolicy.NewCompaction(contextpolicy.CompactionConfig{MaxTokens: 100000, KeepTokens: 20, Estimate: func(m llm.Message) int { return len([]rune(m.Content)) }})
			require.NoError(t, err)
			registry := tools.NewRegistry()
			require.NoError(t, registry.Register(tools.NewBaseTool("lookup", "查询", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
				return &interfaces.ToolOutput{Success: true, Result: "ok"}, nil
			})))
			dispatcher, err := tools.NewDispatcher(registry, tools.DispatchConfig{})
			require.NoError(t, err)
			model := newScriptModel(answer("第一轮"), failing(tooLong), answer("压缩后成功"))
			agent, err := Build(context.Background(), Spec{
				Client: model, Compaction: c, Tools: dispatcher.Tools(),
				Identity: IdentityConfig{SessionID: "s", DurableScope: "scope-1"},
				Loop:     LoopConfig{MaxIterations: 3, MaxRequestRecoveries: 1},
				Context:  ContextConfig{SessionLog: session.NewMemoryStore()},
			})
			require.NoError(t, err)
			_, err = agent.AsRunnable().Invoke(context.Background(), "第一个问题")
			require.NoError(t, err)

			ctx := context.Background()
			if tt.durable {
				store, err := durable.NewFileStore(t.TempDir())
				require.NoError(t, err)
				ctx = durable.WithJournal(durable.WithExecutionKey(ctx, "node"), store)
			}
			out, err := agent.AsRunnable().Invoke(ctx, "第二个问题")
			if tt.durable {
				require.ErrorIs(t, err, tooLong)
				require.NotContains(t, err.Error(), "request_error_recovery", "压缩钩子不应在持久运行中尝试改写消息")
				return
			}
			require.NoError(t, err)
			require.Equal(t, "压缩后成功", out.Result)
		})
	}
}

// FailOpen 钩子出错后必须整体回滚：就地改写消息切片元素的残留不能漏进发给模型的请求。
func TestFailOpenHookFailureRollsBackDeepCopy(t *testing.T) {
	open := tools.HookSpec{Name: "f", FailurePolicy: tools.FailOpen}
	boom := errors.New("钩子失败")
	tests := []struct {
		name  string
		hooks HooksConfig
	}{
		{"PreStep 就地改写消息后出错", HooksConfig{PreStep: []HookRule[PreStepHook]{{Spec: open, Hook: func(_ context.Context, s *Step) (PreStepResult, error) {
			for i := range s.Messages {
				s.Messages[i].Content = "被污染"
			}
			return PreStepResult{}, boom
		}}}}},
		{"Request 就地改写消息后出错", HooksConfig{RequestHooks: []HookRule[RequestHook]{{Spec: open, Hook: func(_ context.Context, r *ModelRequest) error {
			for i := range r.Request.Messages {
				r.Request.Messages[i].Content = "被污染"
			}
			return boom
		}}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			model := newScriptModel(answer("完成"))
			agent, err := Build(context.Background(), allowBare(Spec{Loop: LoopConfig{Unbounded: true}, Client: model, Tools: []interfaces.Tool{plainTool()}, Hooks: tt.hooks}))
			require.NoError(t, err)
			out, err := agent.AsRunnable().Invoke(context.Background(), "问")
			require.NoError(t, err)
			require.Equal(t, "完成", out.Result)
			require.Contains(t, model.request(0).Messages, llm.UserMessage("问"))
			for _, m := range model.request(0).Messages {
				require.NotEqual(t, "被污染", m.Content)
			}
		})
	}
}
