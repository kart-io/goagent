package plugin_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/builder/contextpolicy"
	"github.com/kart-io/goagent/core/middleware"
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
