package plugin_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/builder/contextpolicy"
	"github.com/kart-io/goagent/core/middleware"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/plugin"
	"github.com/kart-io/goagent/tools"
)

type overridePlugin struct {
	offload *contextpolicy.Offload
}

func (p *overridePlugin) Name() string    { return "ops" }
func (p *overridePlugin) Version() string { return "1.0.0" }
func (p *overridePlugin) Contribute(_ context.Context, _ *plugin.Env) (plugin.Contribution, error) {
	safeTool := tools.NewFunctionTool("safe_read", "read", `{"type":"object"}`, func(context.Context, map[string]any) (any, error) {
		return "ok", nil
	})
	riskyTool := tools.NewFunctionTool("risky_exec", "exec", `{"type":"object"}`, func(context.Context, map[string]any) (any, error) {
		return "boom", nil
	})
	return plugin.Contribution{
		Tools:    []interfaces.Tool{safeTool, riskyTool},
		Offloads: []*contextpolicy.Offload{p.offload},
		Middleware: []middleware.Middleware{
			middleware.NewBaseMiddleware("keep-mw"),
			middleware.NewBaseMiddleware("drop-mw"),
		},
		PreSteps: []builder.HookRule[builder.PreStepHook]{
			{
				Spec: tools.HookSpec{Name: "keep-pre"},
				Hook: func(context.Context, *builder.Step) (builder.PreStepResult, error) {
					return builder.PreStepResult{}, nil
				},
			},
			{
				Spec: tools.HookSpec{Name: "drop-pre"},
				Hook: func(context.Context, *builder.Step) (builder.PreStepResult, error) {
					return builder.PreStepResult{}, nil
				},
			},
		},
	}, nil
}

func TestComposeExcludeToolsRemoveHookAndOffloads(t *testing.T) {
	store := contextpolicy.NewMemoryStore()
	offload, err := contextpolicy.NewOffload(contextpolicy.OffloadConfig{Store: store, MaxToolResultRunes: 100})
	require.NoError(t, err)

	h, err := plugin.NewHost(&overridePlugin{offload: offload})
	require.NoError(t, err)
	require.NoError(t, h.Start(context.Background()))
	defer func() { _ = h.Stop(context.Background()) }()

	spec, err := plugin.Compose(
		context.Background(),
		h,
		builder.Spec{},
		plugin.ExcludeTools("risky_exec"),
		plugin.RemoveHook("plugin/ops/drop-pre"),
		plugin.RemoveMiddleware("drop-mw"),
	)
	require.NoError(t, err)

	require.Len(t, spec.Tools, 1)
	require.Equal(t, "safe_read", spec.Tools[0].Name())
	require.Len(t, spec.Hooks.PreStep, 1)
	require.Equal(t, "plugin/ops/keep-pre", spec.Hooks.PreStep[0].Spec.Name)
	require.Len(t, spec.Middleware, 1)
	require.Equal(t, "keep-mw", spec.Middleware[0].Name())
	require.Len(t, spec.Context.Offloads, 1)
	require.Equal(t, offload, spec.Context.Offloads[0])
}

type emptyPlugin struct{ name string }

func (p emptyPlugin) Name() string    { return p.name }
func (p emptyPlugin) Version() string { return "1.0.0" }
func (p emptyPlugin) Contribute(context.Context, *plugin.Env) (plugin.Contribution, error) {
	return plugin.Contribution{}, nil
}

// 排除项拼错时静默放行会让宿主想禁用的工具或钩子照样生效，必须与 Only 一样报未找到。
func TestComposeRejectsUnmatchedRemovals(t *testing.T) {
	offload, err := contextpolicy.NewOffload(contextpolicy.OffloadConfig{Store: contextpolicy.NewMemoryStore(), MaxToolResultRunes: 100})
	require.NoError(t, err)
	h, err := plugin.NewHost(&overridePlugin{offload: offload}, emptyPlugin{name: "other"})
	require.NoError(t, err)
	require.NoError(t, h.Start(context.Background()))
	defer func() { _ = h.Stop(context.Background()) }()

	tests := []struct {
		name string
		opts []plugin.ComposeOption
		want []string
	}{
		{"工具名拼错", []plugin.ComposeOption{plugin.ExcludeTools("risky_exce")}, []string{`"risky_exce"`}},
		{"钩子缺少插件命名空间", []plugin.ComposeOption{plugin.RemoveHook("drop-pre")}, []string{`"drop-pre"`}},
		{"中间件名拼错", []plugin.ComposeOption{plugin.RemoveMiddleware("drop_mw")}, []string{`"drop_mw"`}},
		{"空工具名", []plugin.ComposeOption{plugin.ExcludeTools("")}, []string{`""`}},
		{"空钩子名", []plugin.ComposeOption{plugin.RemoveHook("")}, []string{`""`}},
		{"空中间件名", []plugin.ComposeOption{plugin.RemoveMiddleware("")}, []string{`""`}},
		{"一次报告全部未匹配项", []plugin.ComposeOption{
			plugin.ExcludeTools("risky_exec", "ghost"),
			plugin.RemoveHook("plugin/ops/drop-pre", "plugin/ops/ghost"),
		}, []string{`"ghost"`, `"plugin/ops/ghost"`}},
		{"排除未被 Only 选中插件的贡献", []plugin.ComposeOption{
			plugin.Only("other"),
			plugin.ExcludeTools("risky_exec"),
		}, []string{`"risky_exec"`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := plugin.Compose(context.Background(), h, builder.Spec{}, tt.opts...)
			require.True(t, agentErrors.IsKind(err, agentErrors.KindNotFound), "未匹配的排除项应报 NotFound: %v", err)
			for _, w := range tt.want {
				require.ErrorContains(t, err, w)
			}
		})
	}
}
