package builder

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/observe"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/tools"
)

// HookRule pairs a loop hook with its declaration. Spec.Name identifies the
// hook and must be unique across the agent, including the Dispatcher
// pipeline's hooks; Spec.Stage may be left empty and is filled in by the
// registration point. Rules of one stage run in Spec.Priority order, then
// registration order. Build validates all declarations with
// tools.BuildHookGraph. A hook declared FailOpen is skipped when it fails
// (context cancellation excepted) and a hook_fail_open event is emitted.
type HookRule[H any] struct {
	Spec tools.HookSpec
	Hook H
}

// ToolSelection is the state a ToolFilter hook sees before one model request.
// Messages and Tools are read-only.
type ToolSelection struct {
	// Step is the index of the model request within the turn.
	Step int
	// Final is the same as Step.Final. Filters run before the final request is
	// narrowed to ReturnDirectTools.
	Final    bool
	Messages []llm.Message
	// Tools are the tools still offered, already narrowed by earlier filters.
	Tools []interfaces.Tool
}

// ToolFilterResult is a ToolFilter hook's decision. A nil Keep offers every
// tool it was given; otherwise only the named tools remain, and naming a tool
// it was not given is an error. Reason is recorded in the durable journal.
type ToolFilterResult struct {
	Keep   []string `json:"keep"`
	Reason string   `json:"reason,omitempty"`
}

// ToolFilterHook narrows the tools offered to the model for one request. It
// only changes what the model sees; authorization stays with the Dispatcher.
type ToolFilterHook func(ctx context.Context, selection *ToolSelection) (ToolFilterResult, error)

// WithToolFilter appends a ToolFilter hook (stage tools.StageToolSelect). It
// runs before every model request, before the final request is narrowed to
// ReturnDirectTools. Each removed tool emits a tool_filtered event; in
// monitor mode (tools.HookMonitor) the result is recorded as hook_monitor
// events and nothing is narrowed. In durable runs the result and Reason are
// journaled per step and replayed on resume.
func (b *AgentBuilder[S]) WithToolFilter(spec tools.HookSpec, hook ToolFilterHook) *AgentBuilder[S] {
	b.config.ToolFilters = append(b.config.ToolFilters, HookRule[ToolFilterHook]{Spec: spec, Hook: hook})
	return b
}

// hookSpecsOf 补齐阶段并检查钩子非空，返回按注册顺序的声明。
func hookSpecsOf[H any](stage tools.HookStage, rules []HookRule[H]) ([]tools.HookSpec, error) {
	specs := make([]tools.HookSpec, 0, len(rules))
	var errs []error
	for _, r := range rules {
		spec, err := r.Spec.WithStage(stage)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if v := reflect.ValueOf(r.Hook); !v.IsValid() || v.Kind() == reflect.Func && v.IsNil() {
			errs = append(errs, agentErrors.Newf(agentErrors.CodeInvalidConfig, "%s 阶段的钩子 %q 为 nil", stage, spec.Name).WithComponent("builder").WithOperation("validate_hooks"))
		}
		specs = append(specs, spec)
	}
	return specs, errors.Join(errs...)
}

// validateHooks 把循环钩子与 Dispatcher 管道钩子的声明合成一张图：名字唯一、同阶段写入不冲突、模式与失败策略受阶段支持。
func (b *AgentBuilder[S]) validateHooks() error {
	var specs []tools.HookSpec
	var errs []error
	collect := func(s []tools.HookSpec, err error) {
		specs = append(specs, s...)
		errs = append(errs, err)
	}
	collect(hookSpecsOf(tools.StagePreStep, b.config.PreStep))
	collect(hookSpecsOf(tools.StageToolSelect, b.config.ToolFilters))
	collect(hookSpecsOf(tools.StagePreModel, b.config.RequestHooks))
	collect(hookSpecsOf(tools.StageModelError, b.config.RequestErrorHooks))
	collect(hookSpecsOf(tools.StageTurnStopping, b.config.TurnStopping))
	if err := errors.Join(errs...); err != nil {
		return err
	}
	if b.dispatcherSet && b.dispatcher != nil {
		specs = append(specs, b.dispatcher.HookSpecs()...)
	}
	_, err := tools.BuildHookGraph(specs)
	return err
}

// sortedRules 返回按 Priority 稳定排序的副本，同优先级保持注册顺序。
func sortedRules[H any](rules []HookRule[H]) []HookRule[H] {
	out := slices.Clone(rules)
	slices.SortStableFunc(out, func(a, b HookRule[H]) int { return a.Spec.Priority - b.Spec.Priority })
	return out
}

// hookIntent 是循环钩子记录的意图：按执行顺序的 Name@Version，钩子增删、改名或升级版本后恢复旧运行以意图变更失败。
func hookIntent[H any](rules []HookRule[H]) (json.RawMessage, error) {
	ids := make([]string, len(rules))
	for i, r := range rules {
		ids[i] = r.Spec.Name + "@" + r.Spec.Version
	}
	return json.Marshal(struct {
		Version string   `json:"version"`
		Hooks   []string `json:"hooks"`
	}{"goagent-loop-v1", ids})
}

// runRule 执行一个钩子并把 panic 转为错误。声明 FailOpen 的钩子失败时（上下文取消除外）记录 hook_fail_open 并返回 false，
// 调用方当作该钩子未执行。
func runRule(ctx context.Context, kind string, spec tools.HookSpec, fn func() error) (bool, error) {
	err := callHook(kind, fn)
	if err == nil {
		return true, nil
	}
	if spec.FailurePolicy != tools.FailOpen || ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false, err
	}
	observe.Emit(ctx, observe.Event{Type: "hook_fail_open", Path: spec.Name, ErrorKind: observe.ErrorKind(err)})
	return false, nil
}

// keepTools 返回 offered 中名字在 keep 里的工具；keep 含未提供的工具时报错。
func keepTools(name string, offered []interfaces.Tool, keep []string) ([]interfaces.Tool, error) {
	var unknown []string
	for _, k := range keep {
		if !slices.ContainsFunc(offered, func(t interfaces.Tool) bool { return t.Name() == k }) {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		return nil, agentErrors.Newf(agentErrors.CodeInvalidOutput, "工具过滤器 %q 只能从给定的工具中选择，未提供：%v", name, unknown).WithComponent("builder").WithOperation("filter_tools")
	}
	var out []interfaces.Tool
	for _, t := range offered {
		if slices.Contains(keep, t.Name()) {
			out = append(out, t)
		}
	}
	return out, nil
}

// toolFilterOutcome 是一个过滤器在某一步的结果，持久运行中连同理由记入日志。
type toolFilterOutcome struct {
	Name    string   `json:"name"`
	Keep    []string `json:"keep"`
	Reason  string   `json:"reason,omitempty"`
	Monitor bool     `json:"monitor,omitzero"`
	Skipped bool     `json:"skipped,omitzero"`
}

// toolSelection 是一步工具选择的日志记录：Tools 为 nil 表示不收窄。
type toolSelection struct {
	Tools   []string            `json:"tools"`
	Filters []toolFilterOutcome `json:"filters"`
}

// filterTools 依次执行工具过滤器，返回本步提供给模型的工具。
func (a *ConfigurableAgent[S]) filterTools(ctx context.Context, round int, final bool, messages []llm.Message) ([]interfaces.Tool, error) {
	if len(a.config.ToolFilters) == 0 {
		return a.tools, nil
	}
	intent, err := hookIntent(a.config.ToolFilters)
	if err != nil {
		return nil, err
	}
	record, err := journaledIntent(ctx, fmt.Sprintf("loop/tools/%d", round), intent, func(ctx context.Context) (toolSelection, error) {
		offered := a.tools
		narrowed := false
		var outcomes []toolFilterOutcome
		for _, rule := range a.config.ToolFilters {
			var kept []interfaces.Tool
			var r ToolFilterResult
			ok, err := runRule(ctx, "ToolFilter", rule.Spec, func() (e error) {
				if r, e = rule.Hook(ctx, &ToolSelection{Step: round, Final: final, Messages: messages, Tools: slices.Clone(offered)}); e != nil || r.Keep == nil {
					return e
				}
				kept, e = keepTools(rule.Spec.Name, offered, r.Keep)
				return e
			})
			if err != nil {
				return toolSelection{}, err
			}
			monitor := rule.Spec.Mode == tools.HookMonitor
			outcomes = append(outcomes, toolFilterOutcome{Name: rule.Spec.Name, Keep: r.Keep, Reason: r.Reason, Monitor: monitor, Skipped: !ok})
			if !ok || r.Keep == nil {
				continue
			}
			event := "tool_filtered"
			if monitor {
				event = "hook_monitor"
			}
			for _, t := range offered {
				if !slices.Contains(r.Keep, t.Name()) {
					observe.Emit(ctx, observe.Event{Type: event, Path: rule.Spec.Name + "/" + t.Name(), ErrorKind: "tool_filtered"})
				}
			}
			if !monitor {
				offered, narrowed = kept, true
			}
		}
		sel := toolSelection{Filters: outcomes}
		if narrowed {
			sel.Tools = make([]string, 0, len(offered))
			for _, t := range offered {
				sel.Tools = append(sel.Tools, t.Name())
			}
		}
		return sel, nil
	})
	if err != nil || record.Tools == nil {
		return a.tools, err
	}
	return keepTools("journal", a.tools, record.Tools)
}
