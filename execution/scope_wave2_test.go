package execution_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/session"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/execution"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/testing/mocks"
	"github.com/kart-io/goagent/tools"
	"github.com/kart-io/goagent/workflow"
)

type hostServices struct {
	Tenant string
	Prefix string
}

func TestWave2SingleScopeServicesBudgetAndSessionInheritance(t *testing.T) {
	journal, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	sessStore := session.NewMemoryStore()

	// 零重复传参：BudgetConfig 自动继承 RunID、Journal 与 Clock，SessionLog 与 Services 随 Scope 单载体透传。
	scope, err := execution.NewScope(execution.Config{
		RunID:        "run-wave2-1",
		SessionID:    "sess-wave2-1",
		Journal:      journal,
		SessionLog:   sessStore,
		BudgetConfig: &budget.Config{Version: "v1", MaxModelRequests: 4, MaxToolCalls: 4},
		Services:     &hostServices{Tenant: "acme", Prefix: "ORD-"},
	})
	require.NoError(t, err)
	require.NotNil(t, scope.Budget())
	require.True(t, scope.Budget().IsDurable())

	ctx, cancel, err := scope.Bind(context.Background())
	require.NoError(t, err)
	defer cancel()

	// 验证强类型宿主服务在工具内部可直接通过 execution.ServicesOf 读取。
	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(tools.NewFunctionTool(
		"lookup_tenant_order",
		"按租户查询订单",
		`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`,
		func(ctx context.Context, args map[string]any) (any, error) {
			svc, ok := execution.ServicesOf[*hostServices](ctx)
			if !ok {
				return nil, errors.New("missing host services")
			}
			return map[string]any{
				"tenant": svc.Tenant,
				"order":  svc.Prefix + args["id"].(string),
			}, nil
		},
	)))
	disp, err := tools.NewDispatcher(reg, tools.DispatchConfig{ReturnArgumentErrors: true})
	require.NoError(t, err)

	client := mocks.NewScriptedClient(
		mocks.ToolCallReply("lookup", mocks.ToolCall("c1", "lookup_tenant_order", `{"id":"42"}`)),
		mocks.TextReply("done", "ok"),
	)
	// 不再在 Spec 中重复配置 SessionLog 或 SessionID：直接从 Scope 继承。
	agent, err := builder.Build(ctx, builder.Spec{
		Client: client,
		Tools:  disp.Tools(), Identity: builder.IdentityConfig{
			AgentID:      "wave2-agent",
			DurableScope: "wave2-agent",
		}, Loop: builder.LoopConfig{MaxIterations: 3},
	})
	require.NoError(t, err)

	out, err := agent.AsRunnable().Invoke(ctx, "查单 42")
	require.NoError(t, err)
	require.Equal(t, "ok", out.Result)

	// 验证会话日志确实写入了 Scope 提供的 sessStore。
	events, err := sessStore.Read(ctx, "sess-wave2-1", 0)
	require.NoError(t, err)
	require.NotEmpty(t, events)

	// 验证 Spec.Context.SessionLog 与 Scope.SessionLog 冲突时显式报错。
	_, err = builder.Build(ctx, builder.Spec{
		Client: client, Context: builder.ContextConfig{SessionLog: session.NewMemoryStore()},
	})
	require.Error(t, err)
	require.Equal(t, agentErrors.KindInvalidConfig, agentErrors.KindOf(err))
}

func TestWave2DurablePartialBindingFailsLoudly(t *testing.T) {
	journal, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)

	// 只绑 Journal 却漏绑 ExecutionKey，必须显式返回 KindInvalidConfig，而非静默跳过日志。
	ctx := durable.WithJournal(context.Background(), journal)
	_, err = durable.Do(ctx, "step-1", json.RawMessage(`{}`), durable.OperationPolicy{MaxAttempts: 1}, func(context.Context) (json.RawMessage, error) {
		return json.RawMessage(`"ok"`), nil
	})
	require.Error(t, err)
	require.Equal(t, agentErrors.KindInvalidConfig, agentErrors.KindOf(err))
}

func TestWave2WorkflowInheritsRunIDFromScope(t *testing.T) {
	journal, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)

	scope, err := execution.NewScope(execution.Config{
		RunID:   "wf-run-inherited",
		Journal: journal,
	})
	require.NoError(t, err)
	ctx, cancel, err := scope.Bind(context.Background())
	require.NoError(t, err)
	defer cancel()

	g := workflow.NewGraph[string]()
	require.NoError(t, g.AddNode("step", func(_ context.Context, s string) (string, error) {
		return s + "-done", nil
	}))
	require.NoError(t, g.AddEdge(constants.WorkflowStart, "step"))
	require.NoError(t, g.AddEdge("step", constants.WorkflowEnd))

	dg, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: journal, Version: "v1"})
	require.NoError(t, err)

	// RunID 留空，自动继承 Scope.RunID()。
	snap, err := dg.AsRunnable().Invoke(ctx, workflow.RunRequest[string]{Initial: "hello"})
	require.NoError(t, err)
	require.True(t, snap.Done)
	require.Equal(t, "hello-done", snap.State)
}

func TestWave2ClassifyErrorWithCustomClassifier(t *testing.T) {
	customErr := errors.New("gateway-9999: custom context overflow")
	got := llm.ClassifyErrorWith(customErr, func(err error) (llm.ClassifiedError, bool) {
		if errors.Is(err, customErr) {
			return llm.ClassifiedError{Reason: llm.ReasonContextLength, ShouldCompress: true}, true
		}
		return llm.ClassifiedError{}, false
	})
	require.Equal(t, llm.ReasonContextLength, got.Reason)
	require.True(t, got.ShouldCompress)
}

func TestScopeUsageHookSingleCarrierAndExplicitClear(t *testing.T) {
	var seen int
	scope, err := execution.NewScope(execution.Config{
		RunID: "run-usage-hook",
		UsageHook: func(_ context.Context, ev budget.UsageEvent) {
			seen += ev.Model.Tokens.TotalTokens
		},
	})
	require.NoError(t, err)

	ctx, cancel, err := scope.Bind(context.Background())
	require.NoError(t, err)
	defer cancel()

	require.True(t, budget.HasUsageHook(ctx))
	client := mocks.NewScriptedClient(mocks.TextReply("ok", "done"))
	agent, err := builder.Build(ctx, builder.Spec{Loop: builder.LoopConfig{Unbounded: true}, Client: client})
	require.NoError(t, err)
	_, err = agent.AsRunnable().Invoke(ctx, "hi")
	require.NoError(t, err)

	// 显式传 nil 可以清除从 Scope 继承的 UsageHook。
	cleared := budget.WithUsageHook(ctx, nil)
	require.False(t, budget.HasUsageHook(cleared))
	_ = seen
}

// 外层 ctx 已绑定或清除用量钩子时，Scope 显式配置的钩子生效，与 Observer 一致；未配置时继续沿用外层。
func TestScopeUsageHookOverridesOuterBinding(t *testing.T) {
	outer, inner := 0, 0
	outerHook := func(context.Context, budget.UsageEvent) { outer++ }
	innerHook := func(context.Context, budget.UsageEvent) { inner++ }
	for _, tt := range []struct {
		name                 string
		ctx                  context.Context
		hook                 budget.UsageHook
		wantOuter, wantInner int
	}{
		{"外层未绑定", t.Context(), innerHook, 0, 1},
		{"外层已绑定", budget.WithUsageHook(t.Context(), outerHook), innerHook, 0, 1},
		{"外层已清除", budget.WithUsageHook(t.Context(), nil), innerHook, 0, 1},
		{"Scope 未配置", budget.WithUsageHook(t.Context(), outerHook), nil, 1, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			outer, inner = 0, 0
			scope, err := execution.NewScope(execution.Config{RunID: "订单-1", UsageHook: tt.hook})
			require.NoError(t, err)
			ctx, cancel, err := scope.Bind(tt.ctx)
			require.NoError(t, err)
			defer cancel()
			client := mocks.NewScriptedClient(mocks.TextReply("已查到", "stop"))
			agent, err := builder.Build(ctx, builder.Spec{Loop: builder.LoopConfig{Unbounded: true}, Client: client})
			require.NoError(t, err)
			_, err = agent.AsRunnable().Invoke(ctx, "查询订单")
			require.NoError(t, err)
			require.Equal(t, []int{tt.wantOuter, tt.wantInner}, []int{outer, inner})
		})
	}
}

// SessionLog 冲突与其他配置错误须一次报出，宿主不必逐个修了再试。
func TestBuildReportsSessionLogConflictWithOtherErrors(t *testing.T) {
	scope, err := execution.NewScope(execution.Config{RunID: "run-conflict", SessionLog: session.NewMemoryStore()})
	require.NoError(t, err)
	ctx, cancel, err := scope.Bind(context.Background())
	require.NoError(t, err)
	defer cancel()

	_, err = builder.Build(ctx, builder.Spec{Context: builder.ContextConfig{SessionLog: session.NewMemoryStore()}})
	require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidConfig), "%v", err)
	require.ErrorContains(t, err, "SessionLog 冲突")
	require.ErrorContains(t, err, "LLM client is required")
}
