package builder

import (
	"context"
	"slices"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/state"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/workflow"
)

// stepTools 是计划步骤给某个 Agent 实例的工具白名单；嵌套的其他 Agent 不受影响。
type stepTools struct {
	agent *ConfigurableAgent
	tools []string
}

type stepToolsKey struct{}

func stepToolsFrom(ctx context.Context, a *ConfigurableAgent) ([]string, bool) {
	s, ok := ctx.Value(stepToolsKey{}).(stepTools)
	if !ok || s.agent != a {
		return nil, false
	}
	return s.tools, true
}

// NewPlanStepExecutor adapts agent to workflow.StepExecutor: each step runs
// one agent turn with input(step) as the input and offers the model only the
// tools named in step.AllowedTools (none when it is empty); a step naming a
// tool the agent does not have fails before the model is called. The result
// is JSON-encoded into StepOutput.Output.
//
// The step runs with the PlanExecutor's ctx, so it shares the budget
// Controller bound to that ctx and journals its model turns and tool calls
// under the step's durable key; declare PlanConfig.Policy Resumable so a
// resumed step replays them instead of starting over.
func NewPlanStepExecutor(agent *ConfigurableAgent, input func(state.PlanStep) any) (workflow.StepExecutor, error) {
	if agent == nil || input == nil {
		return nil, agentErrors.Newf(agentErrors.CodeInvalidConfig, "计划步骤执行器需要 Agent 与输入函数").WithComponent("builder").WithOperation("plan_step")
	}
	return workflow.StepExecutorFunc(func(ctx context.Context, step state.PlanStep) (workflow.StepOutput, error) {
		for _, name := range step.AllowedTools {
			if !slices.ContainsFunc(agent.tools, func(t interfaces.Tool) bool { return t.Name() == name }) {
				return workflow.StepOutput{}, agentErrors.Newf(agentErrors.CodeInvalidInput, "计划步骤 %q 允许的工具 %q 不存在", step.ID, name).WithComponent("builder").WithOperation("plan_step")
			}
		}
		ctx = context.WithValue(ctx, stepToolsKey{}, stepTools{agent: agent, tools: append([]string{}, step.AllowedTools...)})
		out, err := agent.AsRunnable().Invoke(ctx, input(step))
		if err != nil {
			return workflow.StepOutput{}, err
		}
		data, err := json.Marshal(out.Result)
		if err != nil {
			return workflow.StepOutput{}, err
		}
		return workflow.StepOutput{Output: data}, nil
	}), nil
}
