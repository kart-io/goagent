package plugin

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/builder/contextpolicy"
	"github.com/kart-io/goagent/core/middleware"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

// ComposeOption adjusts Compose behavior.
type ComposeOption func(*composeConfig)

type composeConfig struct {
	only             []string
	onlySet          bool
	dispatch         *tools.DispatchConfig
	excludeTools     map[string]bool
	removeHooks      map[string]bool
	removeMiddleware map[string]bool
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

// ExcludeTools omits named plugin-contributed tools from the composed Spec,
// allowing the host to disable specific tools without rejecting the whole plugin.
// Compose fails with KindNotFound if a name matches no selected plugin tool.
func ExcludeTools(names ...string) ComposeOption {
	return func(c *composeConfig) {
		if c.excludeTools == nil {
			c.excludeTools = make(map[string]bool, len(names))
		}
		for _, name := range names {
			c.excludeTools[name] = true
		}
	}
}

// RemoveHook omits plugin-contributed loop hooks matching the given full hook
// names (e.g., "plugin/<pluginName>/<hookName>") from the composed Spec.
// Compose fails with KindNotFound if a name matches no selected plugin hook.
func RemoveHook(fullNames ...string) ComposeOption {
	return func(c *composeConfig) {
		if c.removeHooks == nil {
			c.removeHooks = make(map[string]bool, len(fullNames))
		}
		for _, name := range fullNames {
			c.removeHooks[name] = true
		}
	}
}

// RemoveMiddleware omits plugin-contributed middleware matching the given
// middleware names from the composed Spec. Compose fails with KindNotFound if
// a name matches no selected plugin middleware.
func RemoveMiddleware(names ...string) ComposeOption {
	return func(c *composeConfig) {
		if c.removeMiddleware == nil {
			c.removeMiddleware = make(map[string]bool, len(names))
		}
		for _, name := range names {
			c.removeMiddleware[name] = true
		}
	}
}

// Compose merges selected plugin contributions from h with hostSpec into a new
// declarative builder.Spec without mutating hostSpec. Plugin contributions
// apply in Host dependency order and explicit host settings take precedence:
//
//   - RequestHooks and ResponseHooks: every plugin hook runs before every host
//     hook, so the host has the last word.
//   - RequestErrorHooks and TurnStopping, where the first decision wins: every
//     host hook runs before every plugin hook.
//
// In those stages Spec.Priority orders plugin hooks only among themselves.
// PreStep and ToolFilters keep plain Spec.Priority order across plugins and
// host (ties run plugins first), because that order is part of the durable
// intent; a host hook that must run last there needs the highest Priority.
// A host prompt section or context replaces the plugin one of the same name.
// Host middleware is registered after plugin middleware: its OnBefore runs
// last, and its OnAfter, which runs in reverse order, runs first.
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
		c, err := contributePlugin(ctx, p, h.envs[p.Name()])
		if err != nil {
			return builder.Spec{}, fmt.Errorf("插件 %q 贡献失败：%w", p.Name(), err)
		}
		contributions[i] = c
	}
	if err := validate(selected, contributions); err != nil {
		return builder.Spec{}, err
	}
	if err := checkRemovals(selected, contributions, cfg); err != nil {
		return builder.Spec{}, err
	}
	toolset, err := collectTools(contributions, cfg.dispatch, cfg.excludeTools)
	if err != nil {
		return builder.Spec{}, err
	}
	return mergeSpec(hostSpec, selected, contributions, toolset, cfg.removeHooks, cfg.removeMiddleware), nil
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
			if isNil(t) {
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
			if isNil(m) {
				bad("第 %d 个中间件为 nil", j)
				continue
			}
			claim("中间件", m.Name(), name)
		}
		hookRules(bad, "PreStep", c.PreSteps)
		hookRules(bad, "ToolFilter", c.ToolFilters)
		hookRules(bad, "RequestHook", c.RequestHooks)
		hookRules(bad, "RequestError", c.RequestErrors)
		hookRules(bad, "ResponseHook", c.ResponseHooks)
		hookRules(bad, "TurnStopping", c.TurnStopping)
		for j, o := range c.Offloads {
			if o == nil {
				bad("第 %d 个 Offload 为 nil", j)
			}
		}
		if c.MaxRecoveries < 0 {
			bad("MaxRecoveries 不能为负数：%d", c.MaxRecoveries)
		}
	}
	return errors.Join(errs...)
}

// checkRemovals 要求每个排除项都命中所选插件的贡献：拼错的名字若被静默忽略，宿主想禁用的工具或钩子会照样生效。
func checkRemovals(selected []Plugin, cs []Contribution, cfg composeConfig) error {
	toolNames, hookNames, mwNames := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for i, p := range selected {
		c := cs[i]
		for _, t := range c.Tools {
			toolNames[t.Name()] = true
		}
		for _, m := range c.Middleware {
			mwNames[m.Name()] = true
		}
		addHookNames(hookNames, p, c.PreSteps)
		addHookNames(hookNames, p, c.ToolFilters)
		addHookNames(hookNames, p, c.RequestHooks)
		addHookNames(hookNames, p, c.RequestErrors)
		addHookNames(hookNames, p, c.ResponseHooks)
		addHookNames(hookNames, p, c.TurnStopping)
	}
	var errs []error
	for _, r := range []struct {
		kind       string
		want, have map[string]bool
	}{
		{"工具", cfg.excludeTools, toolNames},
		{"钩子", cfg.removeHooks, hookNames},
		{"中间件", cfg.removeMiddleware, mwNames},
	} {
		for _, name := range slices.Sorted(maps.Keys(r.want)) {
			if !r.have[name] {
				errs = append(errs, agentErrors.Newf(agentErrors.KindNotFound, "要排除的%s %q 不在所选插件的贡献中", r.kind, name))
			}
		}
	}
	return errors.Join(errs...)
}

func addHookNames[F any](set map[string]bool, p Plugin, rules []builder.HookRule[F]) {
	for _, r := range pluginRules(p, rules) {
		set[r.Spec.Name] = true
	}
}

func hookRules[F any](bad func(string, ...any), kind string, rules []builder.HookRule[F]) {
	for j, r := range rules {
		if strings.TrimSpace(r.Spec.Name) == "" {
			bad("第 %d 个 %s 钩子缺少 Spec.Name", j, kind)
		}
		if isNil(r.Hook) {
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

// isNil 识别 nil 接口以及装在接口里的 nil 指针与 nil 函数；后两者直接与 nil 比较为假。
func isNil(value any) bool {
	v := reflect.ValueOf(value)
	switch v.Kind() {
	case reflect.Invalid:
		return true
	case reflect.Pointer, reflect.Func:
		return v.IsNil()
	default:
		return false
	}
}

// yieldToHost 按 Priority 稳定排序插件钩子，再把越过宿主钩子的 Priority 收到边界：hostLast 时不高于宿主的最小值，
// 否则不低于宿主的最大值。builder 按 Priority 稳定排序，边界上的先后由拼接顺序决定。
func yieldToHost[F any](rules, host []builder.HookRule[F], hostLast bool) []builder.HookRule[F] {
	if len(rules) == 0 || len(host) == 0 {
		return rules
	}
	byPriority := func(a, b builder.HookRule[F]) int { return cmp.Compare(a.Spec.Priority, b.Spec.Priority) }
	out := slices.Clone(rules)
	slices.SortStableFunc(out, byPriority)
	for i := range out {
		if hostLast {
			out[i].Spec.Priority = min(out[i].Spec.Priority, slices.MinFunc(host, byPriority).Spec.Priority)
		} else {
			out[i].Spec.Priority = max(out[i].Spec.Priority, slices.MaxFunc(host, byPriority).Spec.Priority)
		}
	}
	return out
}

func filterRules[F any](rules []builder.HookRule[F], removed map[string]bool) []builder.HookRule[F] {
	if len(removed) == 0 || len(rules) == 0 {
		return rules
	}
	out := make([]builder.HookRule[F], 0, len(rules))
	for _, r := range rules {
		if removed[r.Spec.Name] {
			continue
		}
		out = append(out, r)
	}
	return out
}

// withoutHostNamed 去掉与宿主同名的插件片段，由宿主的片段取代。
func withoutHostNamed[T any](contributed, host []T, name func(T) string) []T {
	return slices.DeleteFunc(slices.Clone(contributed), func(c T) bool {
		return slices.ContainsFunc(host, func(h T) bool { return name(h) == name(c) })
	})
}

func collectTools(cs []Contribution, dispatch *tools.DispatchConfig, exclude map[string]bool) ([]interfaces.Tool, error) {
	var all []interfaces.Tool
	for _, c := range cs {
		for _, t := range c.Tools {
			if exclude[t.Name()] {
				continue
			}
			all = append(all, t)
		}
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

func mergeSpec(host builder.Spec, selected []Plugin, cs []Contribution, toolset []interfaces.Tool, removedHooks, removedMiddleware map[string]bool) builder.Spec {
	out := host
	out.Tools = slices.Concat(toolset, host.Tools)
	// 复制映射：调用方会在合成结果上确认只读工具，共用底层映射会把确认带给同一宿主 Spec 的其他 Agent。
	out.ToolOverrides = maps.Clone(host.ToolOverrides)
	out.Metadata = maps.Clone(host.Metadata)

	var (
		sections      []builder.PromptSection
		contexts      []builder.PromptContext
		preSteps      []builder.HookRule[builder.PreStepHook]
		toolFilters   []builder.HookRule[builder.ToolFilterHook]
		requestHooks  []builder.HookRule[builder.RequestHook]
		requestErrors []builder.HookRule[builder.RequestErrorHook]
		responseHooks []builder.HookRule[builder.ResponseHook]
		turnStopping  []builder.HookRule[builder.TurnStoppingHook]
		offloads      []*contextpolicy.Offload
		mws           = make([]middleware.Middleware, 0)
		hasRecoveries bool
		maxRecoveries int
	)
	for i, p := range selected {
		c := cs[i]
		sections = append(sections, c.PromptSections...)
		contexts = append(contexts, c.PromptContexts...)
		preSteps = append(preSteps, filterRules(pluginRules(p, c.PreSteps), removedHooks)...)
		toolFilters = append(toolFilters, filterRules(pluginRules(p, c.ToolFilters), removedHooks)...)
		requestHooks = append(requestHooks, filterRules(pluginRules(p, c.RequestHooks), removedHooks)...)
		filteredErrs := filterRules(pluginRules(p, c.RequestErrors), removedHooks)
		if len(filteredErrs) > 0 {
			requestErrors = append(requestErrors, filteredErrs...)
			hasRecoveries = true
			maxRecoveries = max(maxRecoveries, c.MaxRecoveries)
		}
		responseHooks = append(responseHooks, filterRules(pluginRules(p, c.ResponseHooks), removedHooks)...)
		turnStopping = append(turnStopping, filterRules(pluginRules(p, c.TurnStopping), removedHooks)...)
		offloads = append(offloads, c.Offloads...)
		for _, mw := range c.Middleware {
			if mw != nil && removedMiddleware[mw.Name()] {
				continue
			}
			mws = append(mws, mw)
		}
	}

	// 后执行者生效的阶段宿主在后，取第一个决定的阶段宿主在前。PreStep 与 ToolFilters 的执行顺序写入持久意图，
	// 调整会使在途运行无法恢复，因此保持 Priority 原样。
	out.Middleware = slices.Concat(mws, host.Middleware)
	out.Context.Offloads = slices.Concat(offloads, host.Context.Offloads)
	out.Context.PromptSections = slices.Concat(withoutHostNamed(sections, host.Context.PromptSections, func(s builder.PromptSection) string { return s.Name }), host.Context.PromptSections)
	out.Context.PromptContexts = slices.Concat(withoutHostNamed(contexts, host.Context.PromptContexts, func(c builder.PromptContext) string { return c.Name }), host.Context.PromptContexts)
	out.Hooks.PreStep = slices.Concat(preSteps, host.Hooks.PreStep)
	out.Hooks.ToolFilters = slices.Concat(toolFilters, host.Hooks.ToolFilters)
	out.Hooks.RequestHooks = slices.Concat(yieldToHost(requestHooks, host.Hooks.RequestHooks, true), host.Hooks.RequestHooks)
	out.Hooks.RequestErrorHooks = slices.Concat(host.Hooks.RequestErrorHooks, yieldToHost(requestErrors, host.Hooks.RequestErrorHooks, false))
	out.Hooks.ResponseHooks = slices.Concat(yieldToHost(responseHooks, host.Hooks.ResponseHooks, true), host.Hooks.ResponseHooks)
	out.Hooks.TurnStopping = slices.Concat(host.Hooks.TurnStopping, yieldToHost(turnStopping, host.Hooks.TurnStopping, false))

	if host.Loop.MaxRequestRecoveries == 0 && hasRecoveries {
		out.Loop.MaxRequestRecoveries = maxRecoveries
	}
	return out
}
