package builder

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder/contextpolicy"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/observe"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/testing/mocks"
	"github.com/kart-io/goagent/tools"
)

// K-16：Builder 请求组装点通过 ContextConfig.RequestBudget 统一裁剪并记录 context_budget_trimmed 事件。
func TestBuilderRequestBudgetTrimsAndEmitsObserveEvent(t *testing.T) {
	rb, err := contextpolicy.NewRequestBudget(contextpolicy.RequestBudgetConfig{
		MaxTokens: 30,
		Estimate:  func(m llm.Message) int { return len([]rune(m.Content)) },
	})
	require.NoError(t, err)

	ltm := newMinimalLTM("t1", "u1")
	ltm.entries["topic"] = strings.Repeat("记", 40)

	model := mocks.NewScriptedClient(mocks.TextReply("答", "好的"))
	agent, err := Build(context.Background(), Spec{
		Client:       model,
		SystemPrompt: "简短系统提示",
		Identity:     IdentityConfig{SessionID: "s-budget"},
		Context: ContextConfig{
			SessionLog:     session.NewMemoryStore(),
			LongTermMemory: ltm,
			PromptContexts: []PromptContext{{
				Name: "extra",
				Text: func(PromptScope) string { return strings.Repeat("动", 40) },
			}},
			RequestBudget: rb,
		},
	})
	require.NoError(t, err)

	var events []observe.Event
	ctx := observe.WithObserver(context.Background(), observe.ObserverFunc(func(_ context.Context, e observe.Event) {
		events = append(events, e)
	}))

	out, err := agent.AsRunnable().Invoke(ctx, "topic")
	require.NoError(t, err)
	require.Equal(t, "好的", out.Result)

	reqs := model.Requests()
	require.Len(t, reqs, 1)
	total := 0
	for _, m := range reqs[0].Messages {
		total += len([]rune(m.Content))
		require.NotContains(t, m.Content, strings.Repeat("动", 10), "超限的 PromptContext 应被请求级预算裁掉")
		require.NotContains(t, m.Content, strings.Repeat("记", 10), "超限的长期记忆召回块应被请求级预算裁掉")
	}
	require.LessOrEqual(t, total, 30)

	var trimmedEvent bool
	for _, ev := range events {
		if ev.Type == "context_budget_trimmed" {
			trimmedEvent = true
		}
	}
	require.True(t, trimmedEvent, "触发请求级上下文裁剪时应发出 context_budget_trimmed 事件")
}

// RequestError 钩子缩短消息后重试时，必须基于未污染的 baseSlot 重新评估 RequestBudget，
// 不能因为首次尝试裁剪掉记忆而永久丢失记忆。
func TestBuilderRequestBudgetRequestErrorRetryRestoresMemory(t *testing.T) {
	rb, err := contextpolicy.NewRequestBudget(contextpolicy.RequestBudgetConfig{
		MaxTokens: 55,
		Estimate:  func(m llm.Message) int { return len([]rune(m.Content)) },
	})
	require.NoError(t, err)

	ltm := newMinimalLTM("t1", "u1")
	ltm.entries["topic"] = "关键记忆"

	model := mocks.NewScriptedClient(
		mocks.ScriptedRule{
			Name: "err",
			Respond: func(context.Context, *llm.CompletionRequest) (mocks.ScriptedReply, error) {
				return mocks.ScriptedReply{}, errors.New("context too long")
			},
		},
		mocks.TextReply("答", "重试成功"),
	)
	agent, err := Build(context.Background(), Spec{
		Client:       model,
		SystemPrompt: "系统",
		Identity:     IdentityConfig{SessionID: "s-retry-budget"},
		Loop:         LoopConfig{MaxRequestRecoveries: 1},
		Context: ContextConfig{
			SessionLog:     session.NewMemoryStore(),
			LongTermMemory: ltm,
			RequestBudget:  rb,
		},
		Hooks: HooksConfig{
			RequestErrorHooks: []HookRule[RequestErrorHook]{{
				Spec: testSpec("shrink", ""),
				Hook: func(_ context.Context, _ *RequestFailure) (RequestErrorDecision, error) {
					return RequestErrorDecision{
						Action:   RequestRetry,
						Messages: []llm.Message{llm.SystemMessage("系统"), llm.UserMessage("短问")},
					}, nil
				},
			}},
		},
	})
	require.NoError(t, err)

	// 首次输入很长，总预算下会先裁掉记忆；RequestError 将消息替换为短消息后，第二次请求必须重新带回记忆。
	out, err := agent.AsRunnable().Invoke(context.Background(), "topic "+strings.Repeat("长", 40))
	require.NoError(t, err)
	require.Equal(t, "重试成功", out.Result)

	reqs := model.Requests()
	require.Len(t, reqs, 2)
	var firstHasMem, secondHasMem bool
	for _, m := range reqs[0].Messages {
		if strings.Contains(m.Content, "关键记忆") {
			firstHasMem = true
		}
	}
	for _, m := range reqs[1].Messages {
		if strings.Contains(m.Content, "关键记忆") {
			secondHasMem = true
		}
	}
	require.False(t, firstHasMem, "首次请求超限时应裁掉记忆")
	require.True(t, secondHasMem, "RequestError 释放空间后，重试请求必须恢复记忆")
}

// 持久运行中使用 RequestBudget 裁剪掉大型记忆并暂停等待审批后，即使恢复前记忆被 Forget 删除，
// 回放第 0 步模型请求也不得因记忆尺寸缩小而改变裁剪决策并触发 ErrOperationIntentChanged。
func TestBuilderRequestBudgetDurableReplayAfterForgetKeepsStableIntent(t *testing.T) {
	rb, err := contextpolicy.NewRequestBudget(contextpolicy.RequestBudgetConfig{
		MaxTokens: 35,
		Estimate:  func(m llm.Message) int { return len([]rune(m.Content)) },
	})
	require.NoError(t, err)

	ltm := newMinimalLTM("t1", "u1")
	ltm.entries["topic"] = strings.Repeat("密", 40)

	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(plainTool()))
	disp, err := tools.NewDispatcher(reg, tools.DispatchConfig{
		Pipeline: &tools.Pipeline{
			Pre: []tools.PreRule{{
				Spec: tools.HookSpec{Name: "ask"},
				Hook: func(context.Context, *tools.Call) (tools.PreDecision, error) {
					return tools.PreDecision{Kind: tools.PreAsk, Feedback: "approve"}, nil
				},
			}},
			Approver: tools.ApproverFunc(func(ctx context.Context, _ tools.ApprovalRequest) (tools.ApprovalResult, error) {
				decision, err := durable.Await(ctx, durable.WaitToken[string]("approve"), "approve", nil)
				if err != nil {
					return tools.ApprovalResult{}, err
				}
				if decision == "allow" {
					return tools.ApprovalResult{Outcome: tools.ApprovalAllowedOnce}, nil
				}
				return tools.ApprovalResult{Outcome: tools.ApprovalRejected}, nil
			}),
		},
	})
	require.NoError(t, err)

	model := mocks.NewScriptedClient(
		mocks.ToolCallReply("call", mocks.ToolCall("c1", "lookup", `{}`)),
		mocks.TextReply("终", "完成"),
	)
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	agent, err := Build(context.Background(), Spec{
		Client:       model,
		SystemPrompt: "系统",
		Identity:     IdentityConfig{SessionID: "s-durable-forget", DurableScope: "budget-forget"},
		Loop:         LoopConfig{MaxIterations: 4},
		Tools:        disp.Tools(),
		Context: ContextConfig{
			SessionLog:     session.NewMemoryStore(),
			LongTermMemory: ltm,
			RequestBudget:  rb,
		},
	})
	require.NoError(t, err)

	runCtx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "run-budget-forget"), store)
	_, err = agent.AsRunnable().Invoke(runCtx, "topic")
	waits := durable.Waits(err)
	require.Len(t, waits, 1, "工具审批应暂停运行: %v", err)
	waitKey := waits[0].Path[len(waits[0].Path)-1].Key

	// 恢复前删除记忆（模拟 Forget）：若未持久化记忆估算开销，回放时 RecallPrefix 极短会落入预算内导致意图漂移。
	ltm.mu.Lock()
	delete(ltm.entries, "topic")
	ltm.mu.Unlock()

	resumeCtx := durable.WithResume(runCtx, waitKey, `"allow"`)
	out, err := agent.AsRunnable().Invoke(resumeCtx, "topic")
	require.NoError(t, err, "Forget 删除记忆后回放不得触发 ErrOperationIntentChanged")
	require.Equal(t, "完成", out.Result)
}

// 本轮问题之后又出现 user 消息（空回答重问、Steer）时，预算仍保留问题与模型未读的工具结果，只裁更早的历史。
func TestBuilderRequestBudgetKeepsWholeTurn(t *testing.T) {
	budget, err := contextpolicy.NewRequestBudget(contextpolicy.RequestBudgetConfig{MaxTokens: 60, Estimate: runeCount})
	require.NoError(t, err)
	const question = "请查询订单A42的状态"

	t.Run("空回答重问", func(t *testing.T) {
		m := nativeModel(toolCalls(nativeCall("a", "lookup", "{}")), finalAnswer(""), finalAnswer("完成"))
		ag, err := Build(context.Background(), allowBare(Spec{
			Client: m, Tools: []interfaces.Tool{NewMockTool("lookup", strings.Repeat("据", 45))},
			Loop: LoopConfig{MaxIterations: 5, EmptyAnswerRetries: 1}, Context: ContextConfig{RequestBudget: budget},
		}))
		require.NoError(t, err)
		_, err = ag.AsRunnable().Invoke(context.Background(), question)
		require.NoError(t, err)
		require.Len(t, m.requests, 3)
		require.True(t, requestContains(m, 2, question))
		require.True(t, requestContains(m, 2, "据据"))
	})

	t.Run("工具执行期间Steer", func(t *testing.T) {
		log := session.NewMemoryStore()
		spec := func(m *nativeEventModel) Spec {
			return Spec{Client: m, Identity: IdentityConfig{SessionID: "s"}, Context: ContextConfig{RequestBudget: budget, SessionLog: log}}
		}
		ag, err := Build(context.Background(), allowBare(spec(nativeModel(finalAnswer("上一轮的回答")))))
		require.NoError(t, err)
		_, err = ag.AsRunnable().Invoke(context.Background(), "上一轮的问题")
		require.NoError(t, err)

		m := nativeModel(toolCalls(nativeCall("a", "lookup", "{}")), finalAnswer("完成"))
		runSteered(t, spec(m), strings.Repeat("据", 55), question)
		for _, text := range []string{question, "据据", "顺便查运费"} {
			require.True(t, requestContains(m, 1, text), text)
		}
		require.False(t, requestContains(m, 1, "上一轮的问题"), "更早的历史照常裁剪")
	})
}

// 图片计入请求预算，但按 Spec.Images 策略不会发送的旧图不占用预算：旧轮次的文字不会因此被裁掉，图片引用原样保留。
func TestRequestBudgetIgnoresImagesPolicyDrops(t *testing.T) {
	for _, tc := range []struct {
		name   string
		policy ImagePolicy
		want   int // 最后一次请求中的用户消息数
	}{
		{"旧图降级为占位文字", ImagePolicy{KeepRecentTurns: 1}, 3},
		{"全部附带则裁掉最早一轮", ImagePolicy{}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rb, err := contextpolicy.NewRequestBudget(contextpolicy.RequestBudgetConfig{MaxTokens: 2*constants.DefaultImageTokens + 500})
			require.NoError(t, err)
			model := mocks.NewScriptedClient(mocks.TextReply("一", "已核对"), mocks.TextReply("二", "已核对"), mocks.TextReply("三", "已核对"))
			store := session.NewMemoryStore()
			agent := imageAgent(t, model, store, resolveTo(dataURL), tc.policy, func(spec *Spec) { spec.Context.RequestBudget = rb })
			for i := 1; i <= 3; i++ {
				_, err := agent.AsRunnable().Invoke(context.Background(), UserInput{Text: "核对发票", Images: []llm.ImagePart{imageRef(i)}})
				require.NoError(t, err)
			}
			require.Len(t, userMessages(model.Requests()[2]), tc.want)
		})
	}
}
