package plugin

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/middleware"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

// ComposeOption adjusts Compose behavior.
type ComposeOption func(*composeConfig)

type composeConfig struct {
	only     []string
	onlySet  bool
	dispatch *tools.DispatchConfig
}

// Only restricts Compose to the named plugins; execution still follows Host's
// dependency order.
func Only(names ...string) ComposeOption {
	return func(c *composeConfig) {
		c.only = append(c.only, names...)
		c.onlySet = true
	}
}

// Dispatch wraps all selected plugin tools in a Dispatcher before composing
// into the returned builder.Spec; durable runs require journaled tools.
func Dispatch(cfg tools.DispatchConfig) ComposeOption {
	return func(c *composeConfig) { c.dispatch = &cfg }
}

// Compose merges selected plugin contributions from h with hostSpec into a new
// declarative builder.Spec without mutating hostSpec. Precedence is strictly
// deterministic: plugin contributions apply in Host dependency order, followed
// by hostSpec so explicit host settings always take precedence.
func Compose(ctx context.Context, h *Host, hostSpec builder.Spec, opts ...ComposeOption) (builder.Spec, error) {
	if h == nil {
		return builder.Spec{}, agentErrors.New(agentErrors.KindInvalidInput, "plugin.Compose 需要非 nil 的 Host")
	}
	var cfg composeConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	selected, err := h.selectStarted(cfg)
	if err != nil {
		return builder.Spec{}, err
	}
	contributions := make([]Contribution, len(selected))
	for i, p := range selected {
		c, err := p.Contribute(ctx, h.envs[p.Name()])
		if err != nil {
			return builder.Spec{}, fmt.Errorf("插件 %q 贡献失败：%w", p.Name(), err)
		}
		contributions[i] = c
	}
	if err := validate(selected, contributions); err != nil {
		return builder.Spec{}, err
	}
	toolset, err := collectTools(contributions, cfg.dispatch)
	if err != nil {
		return builder.Spec{}, err
	}
	return mergeSpec(hostSpec, selected, contributions, toolset), nil
}

func (h *Host) selectStarted(cfg composeConfig) ([]Plugin, error) {
	h.mu.Lock()
	state := h.state
	h.mu.Unlock()
	if state != hostStarted {
		return nil, agentErrors.New(agentErrors.KindInvalidConfig, "Host 未启动或已停止，Compose 前须先调用 Start")
	}
	if !cfg.onlySet {
		return append([]Plugin(nil), h.order...), nil
	}
	if len(cfg.only) == 0 {
		return nil, agentErrors.New(agentErrors.KindInvalidInput, "Only 至少需要一个插件名")
	}
	wanted := map[string]bool{}
	var unknown []error
	for _, name := range cfg.only {
		if _, ok := h.envs[name]; !ok {
			unknown = append(unknown, agentErrors.Newf(agentErrors.KindNotFound, "插件 %q 未注册", name))
		}
		wanted[name] = true
	}
	if len(unknown) > 0 {
		return nil, errors.Join(unknown...)
	}
	var out []Plugin
	for _, p := range h.order {
		if wanted[p.Name()] {
			out = append(out, p)
		}
	}
	return out, nil
}

func validate(selected []Plugin, cs []Contribution) error {
	var errs []error
	owners := map[string]string{}
	claim := func(kind, key, plugin string) {
		k := kind + "\x00" + key
		if prev, ok := owners[k]; ok {
			errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "插件 %q 与 %q 提供了同名%s %q", prev, plugin, kind, key))
			return
		}
		owners[k] = plugin
	}
	for i, p := range selected {
		name, c := p.Name(), cs[i]
		bad := func(format string, args ...any) {
			errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "插件 %q 贡献无效：%s", name, fmt.Sprintf(format, args...)))
		}
		for j, t := range c.Tools {
			if t == nil {
				bad("第 %d 个工具为 nil", j)
				continue
			}
			claim("工具", t.Name(), name)
		}
		for j, s := range c.PromptSections {
			if s.Name == "" {
				bad("提示词片段（第 %d 个）缺少 Name", j)
				continue
			}
			if s.Text == nil {
				bad("提示词片段 %q（第 %d 个）的 Text 为 nil", s.Name, j)
			}
			claim("提示词片段", s.Name, name)
		}
		for j, s := range c.PromptContexts {
			if s.Name == "" {
				bad("提示词上下文（第 %d 个）缺少 Name", j)
				continue
			}
			if s.Text == nil {
				bad("提示词上下文 %q（第 %d 个）的 Text 为 nil", s.Name, j)
			}
			claim("提示词上下文", s.Name, name)
		}
		for j, m := range c.Middleware {
			if m == nil {
				bad("第 %d 个中间件为 nil", j)
				continue
			}
			claim("中间件", m.Name(), name)
		}
		hookRules(bad, "PreStep", c.PreSteps)
		hookRules(bad, "ToolFilter", c.ToolFilters)
		hookRules(bad, "RequestHook", c.RequestHooks)
		hookRules(bad, "RequestError", c.RequestErrors)
		hookRules(bad, "TurnStopping", c.TurnStopping)
		for j, cb := range c.Callbacks {
			if cb == nil {
				bad("第 %d 个回调为 nil", j)
			}
		}
		if c.MaxRecoveries < 0 {
			bad("MaxRecoveries 不能为负数：%d", c.MaxRecoveries)
		}
	}
	return errors.Join(errs...)
}

func hookRules[F any](bad func(string, ...any), kind string, rules []builder.HookRule[F]) {
	for j, r := range rules {
		if strings.TrimSpace(r.Spec.Name) == "" {
			bad("第 %d 个 %s 钩子缺少 Spec.Name", j, kind)
		}
		if isNilFunc(r.Hook) {
			bad("第 %d 个 %s 钩子为 nil", j, kind)
		}
	}
}

// pluginRules 把钩子声明改写到插件命名空间，避免不同插件同名，并让插件版本进入持久意图。
func pluginRules[F any](p Plugin, rules []builder.HookRule[F]) []builder.HookRule[F] {
	out := make([]builder.HookRule[F], len(rules))
	for i, r := range rules {
		r.Spec.Name = "plugin/" + p.Name() + "/" + r.Spec.Name
		version := p.Version()
		if r.Spec.Version != "" {
			version += "/" + r.Spec.Version
		}
		r.Spec.Version = version
		if r.Spec.Owner == "" {
			r.Spec.Owner = p.Name()
		}
		out[i] = r
	}
	return out
}

// isNilFunc 判断函数类型的值是否为 nil；钩子都是函数类型，装进 any 后不能直接与 nil 比较。
func isNilFunc[F any](f F) bool {
	v := reflect.ValueOf(f)
	return v.Kind() == reflect.Func && v.IsNil()
}

func collectTools(cs []Contribution, dispatch *tools.DispatchConfig) ([]interfaces.Tool, error) {
	var all []interfaces.Tool
	for _, c := range cs {
		all = append(all, c.Tools...)
	}
	if dispatch == nil || len(all) == 0 {
		return all, nil
	}
	reg := tools.NewRegistry()
	for _, t := range all {
		if err := reg.Register(t); err != nil {
			return nil, fmt.Errorf("注册插件工具 %q：%w", t.Name(), err)
		}
	}
	d, err := tools.NewDispatcher(reg, *dispatch)
	if err != nil {
		return nil, fmt.Errorf("创建插件工具的 Dispatcher：%w", err)
	}
	return d.Tools(), nil
}

func mergeSpec(host builder.Spec, selected []Plugin, cs []Contribution, toolset []interfaces.Tool) builder.Spec {
	out := host
	out.Tools = slices.Concat(toolset, host.Tools)

	var (
		sections      []builder.PromptSection
		contexts      []builder.PromptContext
		preSteps      []builder.HookRule[builder.PreStepHook]
		toolFilters   []builder.HookRule[builder.ToolFilterHook]
		requestHooks  []builder.HookRule[builder.RequestHook]
		requestErrors []builder.HookRule[builder.RequestErrorHook]
		turnStopping  []builder.HookRule[builder.TurnStoppingHook]
		mws           = make([]middleware.Middleware, 0)
		cbs           = make([]core.Callback, 0)
		hasRecoveries bool
		maxRecoveries int
	)
	for i, p := range selected {
		c := cs[i]
		sections = append(sections, c.PromptSections...)
		contexts = append(contexts, c.PromptContexts...)
		preSteps = append(preSteps, pluginRules(p, c.PreSteps)...)
		toolFilters = append(toolFilters, pluginRules(p, c.ToolFilters)...)
		requestHooks = append(requestHooks, pluginRules(p, c.RequestHooks)...)
		if len(c.RequestErrors) > 0 {
			requestErrors = append(requestErrors, pluginRules(p, c.RequestErrors)...)
			hasRecoveries = true
		}
		turnStopping = append(turnStopping, pluginRules(p, c.TurnStopping)...)
		mws = append(mws, c.Middleware...)
		cbs = append(cbs, c.Callbacks...)
		maxRecoveries = max(maxRecoveries, c.MaxRecoveries)
	}

	// 插件贡献在前，宿主显式配置在后，保证宿主永远拥有最终覆盖权。
	out.Middleware = slices.Concat(mws, host.Middleware)
	out.Callbacks = slices.Concat(cbs, host.Callbacks)
	out.Config.PromptSections = slices.Concat(sections, host.Config.PromptSections)
	out.Config.PromptContexts = slices.Concat(contexts, host.Config.PromptContexts)
	out.Config.PreStep = slices.Concat(preSteps, host.Config.PreStep)
	out.Config.ToolFilters = slices.Concat(toolFilters, host.Config.ToolFilters)
	out.Config.RequestHooks = slices.Concat(requestHooks, host.Config.RequestHooks)
	out.Config.RequestErrorHooks = slices.Concat(requestErrors, host.Config.RequestErrorHooks)
	out.Config.TurnStopping = slices.Concat(turnStopping, host.Config.TurnStopping)

	if host.Config.MaxRequestRecoveries == 0 && hasRecoveries {
		out.Config.MaxRequestRecoveries = maxRecoveries
	}
	return out
}
