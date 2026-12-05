package builder

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/state"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
	"github.com/kart-io/goagent/workflow"
)

func stepInput(s state.PlanStep) any { return s.Title }

func TestNewPlanStepExecutorValidatesConfig(t *testing.T) {
	agent, err := Build(context.Background(), Spec{Client: nativeModel()})
	require.NoError(t, err)
	for name, build := range map[string]func() (workflow.StepExecutor, error){
		"缺 Agent": func() (workflow.StepExecutor, error) { return NewPlanStepExecutor(nil, stepInput) },
		"缺输入函数":   func() (workflow.StepExecutor, error) { return NewPlanStepExecutor(agent, nil) },
	} {
		t.Run(name, func(t *testing.T) {
			_, err := build()
			require.Equal(t, agentErrors.KindInvalidConfig, agentErrors.KindOf(err))
		})
	}
}

// 步骤只向模型提供 AllowedTools 中的工具；空白名单不提供工具；不存在的工具在调用模型前失败。
func TestPlanStepExecutorNarrowsTools(t *testing.T) {
	tests := []struct {
		name    string
		allowed []string
		offered []string
		code    agentErrors.Kind
	}{
		{name: "收窄到白名单", allowed: []string{"calculator"}, offered: []string{"calculator"}},
		{name: "保持 Agent 的工具顺序", allowed: []string{"calculator", "search"}, offered: []string{"search", "calculator"}},
		{name: "空白名单不提供工具", allowed: nil, offered: []string{}},
		{name: "未知工具", allowed: []string{"search", "shell"}, code: agentErrors.KindInvalidInput},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			model := nativeModel(finalAnswer("答案"))
			agent, err := Build(context.Background(), Spec{Client: model, Tools: []interfaces.Tool{NewMockTool("search", ""), NewMockTool("calculator", "")}})
			require.NoError(t, err)
			exec, err := NewPlanStepExecutor(agent, stepInput)
			require.NoError(t, err)
			out, err := exec.ExecuteStep(context.Background(), state.PlanStep{ID: "s", Title: "算", AllowedTools: tt.allowed})
			if tt.code != "" {
				require.Equal(t, tt.code, agentErrors.KindOf(err))
				require.ErrorContains(t, err, "shell")
				require.Empty(t, model.toolSets, "未知工具不应调用模型")
				return
			}
			require.NoError(t, err)
			require.JSONEq(t, `"答案"`, string(out.Output))
			require.Len(t, model.toolSets, 1)
			require.Equal(t, tt.offered, append([]string{}, toolNames(model.toolSets[0])...))
		})
	}
}

// 启用暴露授权时，白名单先收窄、授权只审白名单内的工具，未被拒的工具不会因授权而放宽。
func TestPlanStepExecutorNarrowsBeforeAuthorization(t *testing.T) {
	tests := []struct {
		name      string
		decisions map[string]interfaces.AuthDecision
		offered   []string
	}{
		{name: "授权全部放行", offered: []string{"calculator", "search"}},
		{name: "授权拒绝白名单内工具", decisions: map[string]interfaces.AuthDecision{"search": interfaces.AuthDeny}, offered: []string{"calculator"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var layer1 int
			model := nativeModel(finalAnswer("答案"))
			agent, err := Build(context.Background(), Spec{Client: model, Dispatcher: authDispatcher(t, tt.decisions, &layer1, NewMockTool("search", ""), NewMockTool("calculator", ""), NewMockTool("delete", ""))})
			require.NoError(t, err)
			exec, err := NewPlanStepExecutor(agent, stepInput)
			require.NoError(t, err)
			_, err = exec.ExecuteStep(context.Background(), state.PlanStep{ID: "s", Title: "问", AllowedTools: []string{"search", "calculator"}})
			require.NoError(t, err)
			require.Equal(t, tt.offered, toolNames(model.toolSets[0]))
			require.Equal(t, 2, layer1, "授权只审白名单内的工具")
		})
	}
}

// 工具过滤器在白名单之后运行，只能从白名单内选择；选了白名单外的工具时步骤失败，不调用模型。
func TestPlanStepExecutorFilterSeesAllowedToolsOnly(t *testing.T) {
	var seen []string
	model := nativeModel(finalAnswer("答案"))
	agent, err := Build(context.Background(), Spec{Client: model, Tools: []interfaces.Tool{NewMockTool("search", ""), NewMockTool("calculator", "")}, Config: AgentConfig{ToolFilters: []HookRule[ToolFilterHook]{{Spec: tools.HookSpec{Name: "pick"}, Hook: func(_ context.Context, s *ToolSelection) (ToolFilterResult, error) {
		seen = toolNames(s.Tools)
		return ToolFilterResult{Keep: []string{"search"}}, nil
	}}}}})
	require.NoError(t, err)
	exec, err := NewPlanStepExecutor(agent, stepInput)
	require.NoError(t, err)
	_, err = exec.ExecuteStep(context.Background(), state.PlanStep{ID: "s", Title: "算", AllowedTools: []string{"calculator"}})
	require.Equal(t, agentErrors.KindInternal, agentErrors.KindOf(err))
	require.ErrorContains(t, err, "search")
	require.Equal(t, []string{"calculator"}, seen)
	require.Empty(t, model.toolSets)
}

// 白名单只作用于步骤绑定的 Agent：其工具里嵌套调用的子 Agent 仍看到自己的全部工具。
func TestPlanStepExecutorDoesNotNarrowNestedAgent(t *testing.T) {
	childModel := nativeModel(finalAnswer("子答案"))
	child, err := Build(context.Background(), Spec{Client: childModel, Tools: []interfaces.Tool{NewMockTool("search", ""), NewMockTool("calculator", "")}})
	require.NoError(t, err)
	delegate := tools.NewBaseTool("delegate", "委派", `{"type":"object"}`, func(ctx context.Context, _ *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		out, err := child.AsRunnable().Invoke(ctx, "子任务")
		if err != nil {
			return nil, err
		}
		return &interfaces.ToolOutput{Success: true, Result: out.Result}, nil
	})
	parentModel := nativeModel(toolCalls(nativeCall("1", "delegate", "{}")), finalAnswer("答案"))
	parent, err := Build(context.Background(), Spec{Client: parentModel, Tools: []interfaces.Tool{delegate, NewMockTool("search", "")}, Config: AgentConfig{MaxIterations: 3}})
	require.NoError(t, err)
	exec, err := NewPlanStepExecutor(parent, stepInput)
	require.NoError(t, err)
	_, err = exec.ExecuteStep(context.Background(), state.PlanStep{ID: "s", Title: "委派", AllowedTools: []string{"delegate"}})
	require.NoError(t, err)
	require.Equal(t, []string{"delegate"}, toolNames(parentModel.toolSets[0]))
	require.Equal(t, []string{"search", "calculator"}, toolNames(childModel.toolSets[0]))
}

// 白名单进入工具选择的日志意图：白名单不变时回放记录，变了则拒绝回放。
func TestPlanStepExecutorReplaysToolSelection(t *testing.T) {
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "plan-step"), store)
	run := func(allowed ...string) (*nativeEventModel, error) {
		model := nativeModel(finalAnswer("答案"))
		agent, err := Build(context.Background(), Spec{Client: model, Tools: dispatched(t, NewMockTool("search", ""), NewMockTool("calculator", "")), Config: AgentConfig{DurableScope: "plan-step"}})
		require.NoError(t, err)
		exec, err := NewPlanStepExecutor(agent, stepInput)
		require.NoError(t, err)
		_, err = exec.ExecuteStep(ctx, state.PlanStep{ID: "s", Title: "问", AllowedTools: allowed})
		return model, err
	}
	model, err := run("search")
	require.NoError(t, err)
	require.Equal(t, []string{"search"}, toolNames(model.toolSets[0]))
	model, err = run("search")
	require.NoError(t, err, "白名单不变时回放记录")
	require.Empty(t, model.toolSets, "回放不应再调用模型")
	_, err = run("calculator")
	require.ErrorContains(t, err, "intent")
}

// PlanExecutor 经适配器逐步运行 Agent：每步看到自己的工具集，输出按步骤记录。
func TestPlanStepExecutorRunsPlan(t *testing.T) {
	model := nativeModel(toolCalls(nativeCall("1", "search", "{}")), finalAnswer("找到了"), finalAnswer("写好了"))
	agent, err := Build(context.Background(), Spec{Client: model, Tools: []interfaces.Tool{NewMockTool("search", "结果"), NewMockTool("calculator", "")}, Config: AgentConfig{MaxIterations: 3}})
	require.NoError(t, err)
	exec, err := NewPlanStepExecutor(agent, stepInput)
	require.NoError(t, err)
	plan, err := workflow.NewPlanExecutor(workflow.PlanConfig{Executor: exec}, []state.PlanStep{
		{ID: "find", Title: "查资料", AllowedTools: []string{"search"}, Status: state.StepPending},
		{ID: "write", Title: "写结论", DependsOn: []string{"find"}, Status: state.StepPending},
	})
	require.NoError(t, err)
	res, err := plan.Run(context.Background())
	require.NoError(t, err)
	require.Len(t, model.toolSets, 3)
	require.Equal(t, []string{"search"}, toolNames(model.toolSets[0]))
	require.Equal(t, []string{"search"}, toolNames(model.toolSets[1]))
	require.Empty(t, model.toolSets[2])
	var found, written string
	require.NoError(t, json.Unmarshal(res.Outputs["find"].Output, &found))
	require.NoError(t, json.Unmarshal(res.Outputs["write"].Output, &written))
	require.Equal(t, []string{"找到了", "写好了"}, []string{found, written})
}
