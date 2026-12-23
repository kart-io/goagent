package builder

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/observe"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

type filterSink struct {
	mu     sync.Mutex
	events []string
}

func (s *filterSink) Observe(_ context.Context, e observe.Event) {
	switch e.Type {
	case "tool_filtered", "hook_monitor", "hook_fail_open":
		s.mu.Lock()
		s.events = append(s.events, e.Type+":"+e.Path)
		s.mu.Unlock()
	}
}

func toolNames(ts []interfaces.Tool) []string {
	names := make([]string, len(ts))
	for i, t := range ts {
		names[i] = t.Name()
	}
	return names
}

func keepFilter(keep ...string) ToolFilterHook {
	return func(context.Context, *ToolSelection) (ToolFilterResult, error) {
		return ToolFilterResult{Keep: keep, Reason: "测试"}, nil
	}
}

// 两步任务每步看到的工具集不同：第一步只给 search，第二步只给 calculator。
func TestToolFilterNarrowsEachStep(t *testing.T) {
	model := nativeModel(toolCalls(nativeCall("1", "search", "{}")), finalAnswer("答案"))
	var steps []int
	agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: []interfaces.Tool{NewMockTool("search", "结果"), NewMockTool("calculator", "")}, Loop: LoopConfig{MaxIterations: 4}, Hooks: HooksConfig{ToolFilters: []HookRule[ToolFilterHook]{{Spec: testSpec("by-step", ""), Hook: func(_ context.Context, s *ToolSelection) (ToolFilterResult, error) {
		steps = append(steps, s.Step)
		require.Equal(t, []string{"search", "calculator"}, toolNames(s.Tools))
		if s.Step == 0 {
			return ToolFilterResult{Keep: []string{"search"}}, nil
		}
		return ToolFilterResult{Keep: []string{"calculator"}}, nil
	}}}}}))
	require.NoError(t, err)
	sink := &filterSink{}
	out, err := agent.AsRunnable().Invoke(observe.WithObserver(context.Background(), sink), "查")
	require.NoError(t, err)
	require.Equal(t, "答案", out.Result)
	require.Equal(t, []int{0, 1}, steps)
	require.Len(t, model.toolSets, 2)
	require.Equal(t, []string{"search"}, toolNames(model.toolSets[0]))
	require.Equal(t, []string{"calculator"}, toolNames(model.toolSets[1]))
	require.Equal(t, []string{"tool_filtered:agent/by-step/calculator", "tool_filtered:agent/by-step/search"}, sink.events)
}

// 后一个过滤器只看到前一个留下的工具；空 Keep 表示本步不提供工具，nil Keep 表示不收窄。
func TestToolFilterChainsInPriorityOrder(t *testing.T) {
	model := nativeModel(finalAnswer("答案"))
	var seen []string
	agent, err := Build(context.Background(), allowBare(Spec{Loop: LoopConfig{Unbounded: true}, Client: model, Tools: []interfaces.Tool{NewMockTool("a", ""), NewMockTool("b", ""), NewMockTool("c", "")}, Hooks: HooksConfig{ToolFilters: []HookRule[ToolFilterHook]{{Spec: tools.HookSpec{Name: "second", Priority: 1}, Hook: func(_ context.Context, s *ToolSelection) (ToolFilterResult, error) {
		seen = toolNames(s.Tools)
		return ToolFilterResult{Keep: []string{}}, nil
	}}, {Spec: tools.HookSpec{Name: "pass"}, Hook: func(context.Context, *ToolSelection) (ToolFilterResult, error) { return ToolFilterResult{}, nil }}, {Spec: tools.HookSpec{Name: "first", Priority: -1}, Hook: keepFilter("a", "b")}}}}))
	require.NoError(t, err)
	_, err = agent.AsRunnable().Invoke(context.Background(), "问")
	require.NoError(t, err)
	require.Equal(t, []string{"a", "b"}, seen)
	require.Empty(t, model.toolSets[0])
}

func TestToolFilterModesAndFailures(t *testing.T) {
	boom := errors.New("选择器后端不可用")
	failing := func(context.Context, *ToolSelection) (ToolFilterResult, error) { return ToolFilterResult{}, boom }
	tests := []struct {
		name      string
		spec      tools.HookSpec
		hook      ToolFilterHook
		wantTools []string
		wantErr   string
		events    []string
	}{
		{"enforce 收窄", tools.HookSpec{Name: "f"}, keepFilter("search"), []string{"search"}, "", []string{"tool_filtered:agent/f/calculator"}},
		{"monitor 只记录不收窄", tools.HookSpec{Name: "f", Mode: tools.HookMonitor}, keepFilter("search"), []string{"search", "calculator"}, "", []string{"hook_monitor:agent/f/calculator"}},
		{"选未提供的工具报错", tools.HookSpec{Name: "f"}, keepFilter("search", "delete"), nil, "只能从给定的工具中选择", nil},
		{"选未提供的工具在 FailOpen 下跳过", tools.HookSpec{Name: "f", FailurePolicy: tools.FailOpen}, keepFilter("delete"), []string{"search", "calculator"}, "", []string{"hook_fail_open:agent/f"}},
		{"钩子出错中止运行", tools.HookSpec{Name: "f"}, failing, nil, boom.Error(), nil},
		{"钩子出错在 FailOpen 下跳过", tools.HookSpec{Name: "f", FailurePolicy: tools.FailOpen}, failing, []string{"search", "calculator"}, "", []string{"hook_fail_open:agent/f"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			model := nativeModel(finalAnswer("答案"))
			agent, err := Build(context.Background(), allowBare(Spec{Loop: LoopConfig{Unbounded: true}, Client: model, Tools: []interfaces.Tool{NewMockTool("search", ""), NewMockTool("calculator", "")}, Hooks: HooksConfig{ToolFilters: []HookRule[ToolFilterHook]{{Spec: tt.spec, Hook: tt.hook}}}}))
			require.NoError(t, err)
			sink := &filterSink{}
			_, err = agent.AsRunnable().Invoke(observe.WithObserver(context.Background(), sink), "问")
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				require.Empty(t, model.toolSets, "过滤失败时不发模型请求")
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.wantTools, toolNames(model.toolSets[0]))
			require.Equal(t, tt.events, sink.events)
		})
	}
}

// 过滤器只改变模型看到的工具，授权仍由 Dispatcher 负责。
func TestToolFilterCannotBypassHostAuthorization(t *testing.T) {
	denied := errors.New("宿主拒绝授权")
	executed := false
	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(tools.NewBaseTool("search", "查询", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		executed = true
		return &interfaces.ToolOutput{Success: true, Result: "结果"}, nil
	})))
	d, err := tools.NewDispatcher(reg, tools.DispatchConfig{Authorization: interfaces.AuthorizationFunc(func(context.Context, interfaces.AuthRequest) (interfaces.AuthResult, error) {
		return interfaces.AuthResult{}, denied
	})})
	require.NoError(t, err)
	model := nativeModel(toolCalls(nativeCall("1", "search", "{}")))
	agent, err := Build(context.Background(), Spec{Client: model, Dispatcher: d, Loop: LoopConfig{MaxIterations: 2}, Hooks: HooksConfig{ToolFilters: []HookRule[ToolFilterHook]{{Spec: testSpec("keep-search", ""), Hook: keepFilter("search")}}}})
	require.NoError(t, err)
	_, err = agent.AsRunnable().Invoke(context.Background(), "search")
	require.ErrorIs(t, err, denied)
	require.False(t, executed)
}

// 持久运行回放记录的工具选择，不再执行过滤器；过滤器版本变化时恢复以意图变更失败。
func TestToolFilterReplaysFromJournal(t *testing.T) {
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "filter"), store)
	run := func(spec tools.HookSpec, hook ToolFilterHook) (*nativeEventModel, error) {
		model := nativeModel(finalAnswer("答案"))
		agent, err := Build(context.Background(), allowBare(Spec{Loop: LoopConfig{Unbounded: true}, Client: model, Tools: dispatched(t, NewMockTool("search", ""), NewMockTool("calculator", "")), Identity: IdentityConfig{DurableScope: "filter"}, Hooks: HooksConfig{ToolFilters: []HookRule[ToolFilterHook]{{Spec: spec, Hook: hook}}}}))
		require.NoError(t, err)
		_, err = agent.AsRunnable().Invoke(ctx, "问")
		return model, err
	}
	model, err := run(testSpec("f", "v1"), keepFilter("search"))
	require.NoError(t, err)
	require.Equal(t, []string{"search"}, toolNames(model.toolSets[0]))
	_, err = run(testSpec("f", "v1"), func(context.Context, *ToolSelection) (ToolFilterResult, error) {
		return ToolFilterResult{}, errors.New("回放时不应执行")
	})
	require.NoError(t, err, "声明不变时回放记录")
	_, err = run(testSpec("f", "v2"), keepFilter("search"))
	require.ErrorContains(t, err, "intent")
}

// authDispatcher 的提供方按工具名裁决并记录 Layer 1 请求次数；名单外的工具允许。
func authDispatcher(t *testing.T, decisions map[string]interfaces.AuthDecision, layer1 *int, ts ...interfaces.Tool) *tools.Dispatcher {
	t.Helper()
	reg := tools.NewRegistry()
	for _, tool := range ts {
		require.NoError(t, reg.Register(tool))
	}
	d, err := tools.NewDispatcher(reg, tools.DispatchConfig{Authorization: interfaces.AuthorizationFunc(func(_ context.Context, req interfaces.AuthRequest) (interfaces.AuthResult, error) {
		if req.Args == nil {
			*layer1++
		}
		if dec, ok := decisions[req.Tool]; ok {
			return interfaces.AuthResult{Decision: dec, Reason: "策略"}, nil
		}
		return interfaces.AuthResult{Decision: interfaces.AuthAllow}, nil
	})})
	require.NoError(t, err)
	return d
}

// Layer 1：拒绝的工具不进入模型可见工具集，Ask 保留；过滤器只能从授权后的集合中选择；模型仍调用被拒工具时不执行。
func TestToolExposureAuthorization(t *testing.T) {
	deny := map[string]interfaces.AuthDecision{"delete": interfaces.AuthDeny, "write": interfaces.AuthAsk}
	executed := false
	deleteTool := tools.NewBaseTool("delete", "删除", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		executed = true
		return &interfaces.ToolOutput{Success: true}, nil
	})
	newTools := func() []interfaces.Tool {
		return []interfaces.Tool{NewMockTool("search", ""), NewMockTool("write", ""), deleteTool}
	}

	t.Run("无过滤器", func(t *testing.T) {
		var layer1 int
		model := nativeModel(finalAnswer("答案"))
		agent, err := Build(context.Background(), Spec{Loop: LoopConfig{Unbounded: true}, Client: model, Dispatcher: authDispatcher(t, deny, &layer1, newTools()...)})
		require.NoError(t, err)
		sink := &filterSink{}
		_, err = agent.AsRunnable().Invoke(observe.WithObserver(context.Background(), sink), "问")
		require.NoError(t, err)
		require.Equal(t, []string{"search", "write"}, toolNames(model.toolSets[0]))
		require.Equal(t, []string{"tool_filtered:agent/authorization/delete"}, sink.events)
		require.Equal(t, 3, layer1)
	})

	t.Run("过滤器只看到授权后的工具", func(t *testing.T) {
		var layer1 int
		var seen []string
		model := nativeModel(finalAnswer("答案"))
		agent, err := Build(context.Background(), Spec{Loop: LoopConfig{Unbounded: true}, Client: model, Dispatcher: authDispatcher(t, deny, &layer1, newTools()...), Hooks: HooksConfig{ToolFilters: []HookRule[ToolFilterHook]{{Spec: testSpec("f", ""), Hook: func(_ context.Context, s *ToolSelection) (ToolFilterResult, error) {
			seen = toolNames(s.Tools)
			return ToolFilterResult{Keep: []string{"search"}}, nil
		}}}}})
		require.NoError(t, err)
		_, err = agent.AsRunnable().Invoke(context.Background(), "问")
		require.NoError(t, err)
		require.Equal(t, []string{"search", "write"}, seen)
		require.Equal(t, []string{"search"}, toolNames(model.toolSets[0]))
	})

	t.Run("模型调用被拒工具", func(t *testing.T) {
		// 只在 Layer 1 拒绝，证明本轮调用按收窄后的工具集校验，而不只靠 Layer 2。
		reg := tools.NewRegistry()
		for _, tool := range newTools() {
			require.NoError(t, reg.Register(tool))
		}
		d, err := tools.NewDispatcher(reg, tools.DispatchConfig{Authorization: interfaces.AuthorizationFunc(func(_ context.Context, req interfaces.AuthRequest) (interfaces.AuthResult, error) {
			if req.Args == nil && req.Tool == "delete" {
				return interfaces.AuthResult{Decision: interfaces.AuthDeny}, nil
			}
			return interfaces.AuthResult{Decision: interfaces.AuthAllow}, nil
		})})
		require.NoError(t, err)
		model := nativeModel(toolCalls(nativeCall("1", "delete", "{}")), finalAnswer("答案"))
		agent, err := Build(context.Background(), Spec{Client: model, Dispatcher: d, Loop: LoopConfig{MaxIterations: 3}})
		require.NoError(t, err)
		_, _ = agent.AsRunnable().Invoke(context.Background(), "删")
		require.False(t, executed)
	})

	t.Run("提供方出错中止且不发模型请求", func(t *testing.T) {
		boom := errors.New("策略服务不可用")
		reg := tools.NewRegistry()
		require.NoError(t, reg.Register(NewMockTool("search", "")))
		d, err := tools.NewDispatcher(reg, tools.DispatchConfig{Authorization: interfaces.AuthorizationFunc(func(context.Context, interfaces.AuthRequest) (interfaces.AuthResult, error) {
			return interfaces.AuthResult{}, boom
		})})
		require.NoError(t, err)
		model := nativeModel(finalAnswer("答案"))
		agent, err := Build(context.Background(), Spec{Loop: LoopConfig{Unbounded: true}, Client: model, Dispatcher: d})
		require.NoError(t, err)
		_, err = agent.AsRunnable().Invoke(context.Background(), "问")
		require.ErrorIs(t, err, boom)
		require.Empty(t, model.toolSets)
	})
}

// 持久运行恢复时沿用日志中的 Layer 1 结果，不再询问提供方；开启或关闭授权后恢复以意图变更失败。
func TestToolExposureReplaysFromJournal(t *testing.T) {
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "exposure"), store)
	run := func(d *tools.Dispatcher) (*nativeEventModel, error) {
		model := nativeModel(finalAnswer("答案"))
		agent, err := Build(context.Background(), Spec{Loop: LoopConfig{Unbounded: true}, Client: model, Dispatcher: d, Identity: IdentityConfig{DurableScope: "exposure"}})
		require.NoError(t, err)
		_, err = agent.AsRunnable().Invoke(ctx, "问")
		return model, err
	}
	var first, second int
	model, err := run(authDispatcher(t, map[string]interfaces.AuthDecision{"delete": interfaces.AuthDeny}, &first, NewMockTool("search", ""), NewMockTool("delete", "")))
	require.NoError(t, err)
	require.Equal(t, []string{"search"}, toolNames(model.toolSets[0]))
	require.Equal(t, 2, first)

	_, err = run(authDispatcher(t, nil, &second, NewMockTool("search", ""), NewMockTool("delete", "")))
	require.NoError(t, err)
	require.Zero(t, second, "恢复时回放日志，不重新裁决")

	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(NewMockTool("search", "")))
	require.NoError(t, reg.Register(NewMockTool("delete", "")))
	unauthorized, err := tools.NewDispatcher(reg, tools.DispatchConfig{})
	require.NoError(t, err)
	_, err = run(unauthorized)
	require.ErrorContains(t, err, "intent")
}

func TestBuildRejectsConflictingHookSpecs(t *testing.T) {
	pre := func(context.Context, *Step) (PreStepResult, error) { return PreStepResult{}, nil }
	allow := func(context.Context, *tools.Call) (tools.PreDecision, error) { return tools.PreDecision{}, nil }
	tests := []struct {
		name      string
		configure func(*Spec)
		wantErr   string
	}{
		{"不同阶段重名", func(s *Spec) {
			s.Hooks.PreStep = append(s.Hooks.PreStep, HookRule[PreStepHook]{Spec: testSpec("guard", ""), Hook: pre})
			s.Hooks.ToolFilters = append(s.Hooks.ToolFilters, HookRule[ToolFilterHook]{Spec: testSpec("guard", ""), Hook: keepFilter()})
		}, "more than once"},
		{"与 Dispatcher 管道钩子重名", func(s *Spec) {
			reg := tools.NewRegistry()
			require.NoError(t, reg.Register(NewMockTool("search", "")))
			d, err := tools.NewDispatcher(reg, tools.DispatchConfig{Pipeline: &tools.Pipeline{Pre: []tools.PreRule{{Spec: testSpec("guard", ""), Hook: allow}}}})
			require.NoError(t, err)
			s.Dispatcher = d
			s.Hooks.ToolFilters = append(s.Hooks.ToolFilters, HookRule[ToolFilterHook]{Spec: testSpec("guard", ""), Hook: keepFilter()})
		}, "more than once"},
		{"同阶段写同一处", func(s *Spec) {
			s.Hooks.ToolFilters = append(s.Hooks.ToolFilters,
				HookRule[ToolFilterHook]{Spec: tools.HookSpec{Name: "a", Writes: []string{"tools"}}, Hook: keepFilter()},
				HookRule[ToolFilterHook]{Spec: tools.HookSpec{Name: "b", Writes: []string{"tools"}}, Hook: keepFilter()},
			)
		}, `both write "tools"`},
		{"ToolSelect 不支持 soft", func(s *Spec) {
			s.Hooks.ToolFilters = append(s.Hooks.ToolFilters, HookRule[ToolFilterHook]{Spec: tools.HookSpec{Name: "a", Mode: tools.HookSoft}, Hook: keepFilter()})
		}, `mode "soft"`},
		{"PreStep 不支持 FailClosed", func(s *Spec) {
			s.Hooks.PreStep = append(s.Hooks.PreStep, HookRule[PreStepHook]{Spec: tools.HookSpec{Name: "a", FailurePolicy: tools.FailClosed}, Hook: pre})
		}, "fail_closed"},
		{"阶段与注册点不符", func(s *Spec) {
			s.Hooks.PreStep = append(s.Hooks.PreStep, HookRule[PreStepHook]{Spec: tools.HookSpec{Name: "a", Stage: tools.StageToolSelect}, Hook: pre})
		}, "registered at"},
		{"名字为空", func(s *Spec) {
			s.Hooks.ToolFilters = append(s.Hooks.ToolFilters, HookRule[ToolFilterHook]{Spec: tools.HookSpec{}, Hook: keepFilter()})
		}, "must be non-empty"},
		{"钩子为空", func(s *Spec) {
			s.Hooks.ToolFilters = append(s.Hooks.ToolFilters, HookRule[ToolFilterHook]{Spec: testSpec("a", ""), Hook: nil})
		}, "为 nil"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec := Spec{Client: nativeModel(), Dispatcher: dispatcherFor(t, NewMockTool("search", ""))}
			tt.configure(&spec)
			_, err := Build(context.Background(), spec)
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}
