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
	agent, err := NewSimpleBuilder(model).WithTools(NewMockTool("search", "结果"), NewMockTool("calculator", "")).WithMaxIterations(4).
		WithToolFilter(testSpec("by-step", ""), func(_ context.Context, s *ToolSelection) (ToolFilterResult, error) {
			steps = append(steps, s.Step)
			require.Equal(t, []string{"search", "calculator"}, toolNames(s.Tools))
			if s.Step == 0 {
				return ToolFilterResult{Keep: []string{"search"}}, nil
			}
			return ToolFilterResult{Keep: []string{"calculator"}}, nil
		}).Build()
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
	agent, err := NewSimpleBuilder(model).WithTools(NewMockTool("a", ""), NewMockTool("b", ""), NewMockTool("c", "")).
		WithToolFilter(tools.HookSpec{Name: "second", Priority: 1}, func(_ context.Context, s *ToolSelection) (ToolFilterResult, error) {
			seen = toolNames(s.Tools)
			return ToolFilterResult{Keep: []string{}}, nil
		}).
		WithToolFilter(tools.HookSpec{Name: "pass"}, func(context.Context, *ToolSelection) (ToolFilterResult, error) { return ToolFilterResult{}, nil }).
		WithToolFilter(tools.HookSpec{Name: "first", Priority: -1}, keepFilter("a", "b")).Build()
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
			agent, err := NewSimpleBuilder(model).WithTools(NewMockTool("search", ""), NewMockTool("calculator", "")).WithToolFilter(tt.spec, tt.hook).Build()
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
	d, err := tools.NewDispatcher(reg, tools.DispatchConfig{Authorize: func(context.Context, string, *interfaces.ToolInput) error { return denied }})
	require.NoError(t, err)
	model := nativeModel(toolCalls(nativeCall("1", "search", "{}")))
	agent, err := NewSimpleBuilder(model).WithDispatcher(d).WithToolFilter(testSpec("keep-search", ""), keepFilter("search")).WithMaxIterations(2).Build()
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
		agent, err := NewSimpleBuilder(model).WithDurableScope("filter").WithTools(dispatched(t, NewMockTool("search", ""), NewMockTool("calculator", ""))...).WithToolFilter(spec, hook).Build()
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

func TestBuildRejectsConflictingHookSpecs(t *testing.T) {
	pre := func(context.Context, *Step) (PreStepResult, error) { return PreStepResult{}, nil }
	allow := func(context.Context, *tools.Call) (tools.PreDecision, error) { return tools.PreDecision{}, nil }
	tests := []struct {
		name    string
		build   func(*SimpleAgentBuilder) *SimpleAgentBuilder
		wantErr string
	}{
		{"不同阶段重名", func(b *SimpleAgentBuilder) *SimpleAgentBuilder {
			return b.WithPreStep(testSpec("guard", ""), pre).WithToolFilter(testSpec("guard", ""), keepFilter())
		}, "more than once"},
		{"与 Dispatcher 管道钩子重名", func(b *SimpleAgentBuilder) *SimpleAgentBuilder {
			reg := tools.NewRegistry()
			require.NoError(t, reg.Register(NewMockTool("search", "")))
			d, err := tools.NewDispatcher(reg, tools.DispatchConfig{Pipeline: &tools.Pipeline{Pre: []tools.PreRule{{Spec: testSpec("guard", ""), Hook: allow}}}})
			require.NoError(t, err)
			return b.WithDispatcher(d).WithToolFilter(testSpec("guard", ""), keepFilter())
		}, "more than once"},
		{"同阶段写同一处", func(b *SimpleAgentBuilder) *SimpleAgentBuilder {
			return b.WithToolFilter(tools.HookSpec{Name: "a", Writes: []string{"tools"}}, keepFilter()).
				WithToolFilter(tools.HookSpec{Name: "b", Writes: []string{"tools"}}, keepFilter())
		}, `both write "tools"`},
		{"ToolSelect 不支持 soft", func(b *SimpleAgentBuilder) *SimpleAgentBuilder {
			return b.WithToolFilter(tools.HookSpec{Name: "a", Mode: tools.HookSoft}, keepFilter())
		}, `mode "soft"`},
		{"PreStep 不支持 FailClosed", func(b *SimpleAgentBuilder) *SimpleAgentBuilder {
			return b.WithPreStep(tools.HookSpec{Name: "a", FailurePolicy: tools.FailClosed}, pre)
		}, "fail_closed"},
		{"阶段与注册点不符", func(b *SimpleAgentBuilder) *SimpleAgentBuilder {
			return b.WithPreStep(tools.HookSpec{Name: "a", Stage: tools.StageToolSelect}, pre)
		}, "registered at"},
		{"名字为空", func(b *SimpleAgentBuilder) *SimpleAgentBuilder {
			return b.WithToolFilter(tools.HookSpec{}, keepFilter())
		}, "must be non-empty"},
		{"钩子为空", func(b *SimpleAgentBuilder) *SimpleAgentBuilder { return b.WithToolFilter(testSpec("a", ""), nil) }, "为 nil"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.build(NewSimpleBuilder(nativeModel()).WithDispatcher(dispatcherFor(t, NewMockTool("search", "")))).Build()
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}
