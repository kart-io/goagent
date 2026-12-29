// Package plugin 提供 Agent 能力包：在 Go 中静态组合工具、提示词片段、循环钩子、中间件与进程级资源，
// 由 Host 管理启停，经 Compose 按“插件贡献 → 宿主 Spec”的确定性优先级合成为 builder.Spec。
package plugin

import (
	"context"
	"strings"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/builder/contextpolicy"
	"github.com/kart-io/goagent/core/middleware"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
)

// Plugin 是一个 Agent 能力包。
type Plugin interface {
	// Name 在一个 Host 内唯一：非空、无首尾空白、不含 "/"、"@" 与 "."（"." 是资源命名空间的分隔符）。
	Name() string
	// Version 进入插件循环钩子的 HookSpec.Version，持久运行的意图随之变化：非空、无首尾空白、不含 "/"。
	Version() string
	// Contribute 在每次 Compose 时调用，返回要装进本次构建的 Agent 的能力。
	Contribute(ctx context.Context, env *Env) (Contribution, error)
}

// Starter 由持有进程级资源的插件实现：Host.Start 时按依赖顺序调用 Start，Host.Stop 时逆序调用 Stop。
// Start 失败的插件不会再被调用 Stop，须自行释放已打开的部分。
type Starter interface {
	Start(ctx context.Context, env *Env) error
	Stop(ctx context.Context) error
}

// Dependent 声明必须先于本插件启动的插件名。
type Dependent interface {
	Requires() []string
}

// Contribution 是插件向 Agent 贡献的能力，各字段对应 Builder 的同名扩展点。
//
// 循环钩子的 Spec.Name 在插件内唯一且非空，安装时改写为 "plugin/<插件名>/<Name>"，Version 改写为插件版本
// （Spec.Version 非空时为 "<插件版本>/<Version>"），Owner 为空时取插件名。持久运行的意图包含 PreSteps 与 ToolFilters
// 按执行顺序的 Name@Version，因此增删含这两类钩子的插件、改变 Only 选择、升级这类插件的版本（含补丁版本）都会使在途持久运行
// 无法恢复，须先排空在途运行再做这些变更；其余钩子不进入意图，变更它们须由宿主通过 workflow.DurableConfig.Version 管理。
type Contribution struct {
	Tools          []interfaces.Tool
	PromptSections []builder.PromptSection
	PromptContexts []builder.PromptContext
	PreSteps       []builder.HookRule[builder.PreStepHook]
	ToolFilters    []builder.HookRule[builder.ToolFilterHook]
	RequestHooks   []builder.HookRule[builder.RequestHook]
	RequestErrors  []builder.HookRule[builder.RequestErrorHook]
	// MaxRecoveries 只对 RequestErrors 生效，是首次请求之后的重试次数；取仍有 RequestErrors（未被 RemoveHook 全部去掉）的
	// 所选插件的最大值，全为 0 时不恢复。
	// 若宿主 Spec 已显式设置 MaxRequestRecoveries（>0），宿主值始终优先。
	MaxRecoveries int
	ResponseHooks []builder.HookRule[builder.ResponseHook]
	TurnStopping  []builder.HookRule[builder.TurnStoppingHook]
	Offloads      []*contextpolicy.Offload
	Middleware    []middleware.Middleware
}

func validateName(name string) error {
	if err := validateIdent("插件名", name); err != nil {
		return err
	}
	if strings.Contains(name, "@") {
		return agentErrors.Newf(agentErrors.KindInvalidConfig, "插件名 %q 不能包含 @", name)
	}
	if strings.Contains(name, ".") {
		return agentErrors.Newf(agentErrors.KindInvalidConfig, "插件名 %q 不能包含点号", name)
	}
	return nil
}

func validateVersion(version string) error { return validateIdent("插件版本", version) }

func validateIdent(kind, v string) error {
	switch {
	case v == "":
		return agentErrors.Newf(agentErrors.KindInvalidConfig, "%s为空", kind)
	case strings.TrimSpace(v) != v:
		return agentErrors.Newf(agentErrors.KindInvalidConfig, "%s %q 含首尾空白", kind, v)
	case strings.Contains(v, "/"):
		return agentErrors.Newf(agentErrors.KindInvalidConfig, "%s %q 不能包含 /", kind, v)
	}
	return nil
}
