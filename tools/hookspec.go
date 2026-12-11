package tools

import (
	"cmp"
	"errors"
	"slices"
	"strings"

	agentErrors "github.com/kart-io/goagent/errors"
)

// HookStage is the point in the agent loop where a hook runs.
type HookStage string

const (
	// StagePreStep runs before each model request is assembled (builder.HooksConfig.PreStep).
	StagePreStep HookStage = "pre_step"
	// StageToolSelect narrows the tools visible to the model for one step (builder.HooksConfig.ToolFilters).
	StageToolSelect HookStage = "tool_select"
	// StagePreModel runs just before a model request is sent (builder.HooksConfig.RequestHooks).
	StagePreModel HookStage = "pre_model"
	// StagePostModel runs after a model response is received, before the loop acts on it (builder.HooksConfig.ResponseHooks).
	StagePostModel HookStage = "post_model"
	// StageModelError runs when a model request fails (builder.HooksConfig.RequestErrorHooks).
	StageModelError HookStage = "model_error"
	// StagePreTool runs before a tool call is admitted (Pipeline.Pre).
	StagePreTool HookStage = "pre_tool"
	// StagePostTool runs after a tool call has finished or been rejected (Pipeline.Post).
	StagePostTool HookStage = "post_tool"
	// StageTurnStopping runs when the model gives its final reply (builder.HooksConfig.TurnStopping).
	StageTurnStopping HookStage = "turn_stopping"
)

// FailurePolicy decides what happens when a hook itself fails (returns an
// error or panics). The zero value aborts the run, as an unhandled hook error
// always has. A run context that is already done, or a hook error that wraps
// context.Canceled or context.DeadlineExceeded, always aborts.
type FailurePolicy string

const (
	// FailClosed rejects the tool call and tells the model why. PreTool only.
	FailClosed FailurePolicy = "fail_closed"
	// FailOpen ignores the failed hook, as if it had raised no objection, and
	// records the failure in observe.
	FailOpen FailurePolicy = "fail_open"
	// FailEscalate hands the tool call to the Approver. PreTool only.
	FailEscalate FailurePolicy = "escalate"
)

// HookMode is the rollout mode of a hook's verdicts. The zero value enforces
// them. New rules are meant to start in HookMonitor, move to HookSoft once
// their false-positive rate is known, and end in enforce.
type HookMode string

const (
	// HookEnforce applies the hook's verdicts as given.
	HookEnforce HookMode = ""
	// HookMonitor only records the verdict in observe and lets the call or
	// step proceed unchanged. PreTool and ToolSelect only.
	HookMonitor HookMode = "monitor"
	// HookSoft turns a PreTool Deny into an approval request (without a
	// session grant). PreTool only.
	HookSoft HookMode = "soft"
)

// HookSpec declares a hook: who it is, where and in what order it runs, which
// state it reads and writes, and how its verdicts and failures are applied.
type HookSpec struct {
	// Name identifies the hook; it must be unique among all hooks of one agent
	// (builder hooks and the Dispatcher's Pipeline together).
	Name string `json:"name"`
	// Stage is filled in by the registration point; a different non-empty
	// value is a configuration error.
	Stage HookStage `json:"stage,omitempty"`
	// Priority orders hooks within a stage, lowest first; ties keep
	// registration order.
	Priority int `json:"priority,omitzero"`
	// Reads and Writes name the state the hook reads and modifies (for
	// example "messages", "tools", "result"). Two hooks of the same stage may
	// not write the same thing.
	Reads         []string      `json:"reads,omitempty"`
	Writes        []string      `json:"writes,omitempty"`
	FailurePolicy FailurePolicy `json:"failure_policy,omitempty"`
	Mode          HookMode      `json:"mode,omitempty"`
	Owner         string        `json:"owner,omitempty"`
	// Version identifies the hook's behavior. For PreStep and ToolSelect hooks
	// it becomes part of the durable intent together with Name: resuming a run
	// recorded under another name or version fails with intent changed instead
	// of replaying results computed by different logic.
	Version string `json:"version,omitempty"`
}

// stageRule lists the modes and failure policies a stage can honor.
type stageRule struct {
	modes    []HookMode
	policies []FailurePolicy
}

var stageRules = map[HookStage]stageRule{
	StagePreStep:      {modes: []HookMode{HookEnforce}, policies: []FailurePolicy{"", FailOpen}},
	StageToolSelect:   {modes: []HookMode{HookEnforce, HookMonitor}, policies: []FailurePolicy{"", FailOpen}},
	StagePreModel:     {modes: []HookMode{HookEnforce}, policies: []FailurePolicy{"", FailOpen}},
	StagePostModel:    {modes: []HookMode{HookEnforce}, policies: []FailurePolicy{"", FailOpen}},
	StageModelError:   {modes: []HookMode{HookEnforce}, policies: []FailurePolicy{"", FailOpen}},
	StagePreTool:      {modes: []HookMode{HookEnforce, HookMonitor, HookSoft}, policies: []FailurePolicy{"", FailOpen, FailClosed, FailEscalate}},
	StagePostTool:     {modes: []HookMode{HookEnforce}, policies: []FailurePolicy{"", FailOpen}},
	StageTurnStopping: {modes: []HookMode{HookEnforce}, policies: []FailurePolicy{"", FailOpen}},
}

// WithStage returns s registered at stage: an empty Stage is filled in, a
// different one is an error.
func (s HookSpec) WithStage(stage HookStage) (HookSpec, error) {
	if s.Stage != "" && s.Stage != stage {
		return s, hookSpecError("hook %q declares stage %q but is registered at %q", s.Name, s.Stage, stage)
	}
	s.Stage = stage
	return s, nil
}

// HookGraph is the validated control order of a set of hooks.
type HookGraph struct {
	stages map[HookStage][]HookSpec
}

// BuildHookGraph validates specs and orders them per stage. It reports every
// problem found: an empty, padded or duplicate Name; an unknown Stage; a Mode
// or FailurePolicy the stage cannot honor (a PostTool hook runs after the
// action and so cannot be FailClosed); and two hooks of one stage that write
// the same state.
func BuildHookGraph(specs []HookSpec) (HookGraph, error) {
	var errs []error
	seen := map[string]bool{}
	g := HookGraph{stages: map[HookStage][]HookSpec{}}
	for _, s := range specs {
		switch {
		case s.Name == "" || strings.TrimSpace(s.Name) != s.Name:
			errs = append(errs, hookSpecError("hook name %q must be non-empty without surrounding spaces", s.Name))
		case seen[s.Name]:
			errs = append(errs, hookSpecError("hook name %q is registered more than once", s.Name))
		}
		seen[s.Name] = true
		rule, ok := stageRules[s.Stage]
		if !ok {
			errs = append(errs, hookSpecError("hook %q has unknown stage %q", s.Name, s.Stage))
			continue
		}
		if !slices.Contains(rule.modes, s.Mode) {
			errs = append(errs, hookSpecError("hook %q: stage %s does not support mode %q", s.Name, s.Stage, s.Mode))
		}
		if !slices.Contains(rule.policies, s.FailurePolicy) {
			errs = append(errs, hookSpecError("hook %q: stage %s does not support failure policy %q", s.Name, s.Stage, s.FailurePolicy))
		}
		for _, other := range g.stages[s.Stage] {
			for _, w := range s.Writes {
				if slices.Contains(other.Writes, w) {
					errs = append(errs, hookSpecError("hooks %q and %q both write %q at stage %s", other.Name, s.Name, w, s.Stage))
				}
			}
		}
		g.stages[s.Stage] = append(g.stages[s.Stage], s)
	}
	if len(errs) > 0 {
		return HookGraph{}, errors.Join(errs...)
	}
	for stage, list := range g.stages {
		g.stages[stage] = sortHookSpecs(list)
	}
	return g, nil
}

// Order returns the names of the stage's hooks in the order they run.
func (g HookGraph) Order(stage HookStage) []string {
	list := g.stages[stage]
	names := make([]string, len(list))
	for i, s := range list {
		names[i] = s.Name
	}
	return names
}

// Specs returns the stage's hooks in the order they run.
func (g HookGraph) Specs(stage HookStage) []HookSpec {
	return slices.Clone(g.stages[stage])
}

// sortHookSpecs 按 Priority 升序稳定排序，同优先级保持注册顺序。
func sortHookSpecs(specs []HookSpec) []HookSpec {
	slices.SortStableFunc(specs, func(a, b HookSpec) int { return cmp.Compare(a.Priority, b.Priority) })
	return specs
}

func hookSpecError(format string, args ...any) error {
	return agentErrors.Newf(agentErrors.KindInvalidConfig, format, args...)
}
