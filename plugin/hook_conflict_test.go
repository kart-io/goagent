package plugin

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/testing/mocks"
	"github.com/kart-io/goagent/tools"
)

// K-12: 经 plugin.Dispatch 组装的工具管道钩子与循环钩子重名时，Build 必须与 Spec.Dispatcher 一样报冲突。
func TestPluginDispatchDetectsHookNameConflict(t *testing.T) {
	tool := tools.NewBaseTool("ping", "ping", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		return &interfaces.ToolOutput{Success: true, Result: "pong"}, nil
	})
	h := startedHost(t, contributing("demo", Contribution{Tools: []interfaces.Tool{tool}}))

	dispatchCfg := tools.DispatchConfig{
		Pipeline: &tools.Pipeline{
			Pre: []tools.PreRule{{
				Spec: tools.HookSpec{Name: "shared-hook"},
				Hook: func(context.Context, *tools.Call) (tools.PreDecision, error) {
					return tools.PreDecision{Kind: tools.PreAllow}, nil
				},
			}},
		},
	}
	reqRule := builder.HookRule[builder.RequestHook]{
		Spec: tools.HookSpec{Name: "shared-hook"},
		Hook: func(context.Context, *builder.ModelRequest) error { return nil },
	}

	t.Run("宿主Spec携带同名请求钩子时Build报错", func(t *testing.T) {
		spec, err := Compose(context.Background(), h, builder.Spec{
			Client: mocks.NewScriptedClient(),
			Loop:   builder.LoopConfig{MaxIterations: 2},
			Hooks:  builder.HooksConfig{RequestHooks: []builder.HookRule[builder.RequestHook]{reqRule}},
		}, Dispatch(dispatchCfg))
		if err == nil {
			_, err = builder.Build(context.Background(), spec)
		}
		require.Error(t, err, "与管道钩子重名的循环钩子必须报错")
	})

	t.Run("Compose之后追加同名请求钩子时Build同样报错", func(t *testing.T) {
		spec, err := Compose(context.Background(), h, builder.Spec{
			Client: mocks.NewScriptedClient(),
			Loop:   builder.LoopConfig{MaxIterations: 2},
		}, Dispatch(dispatchCfg))
		require.NoError(t, err)
		spec.Hooks.RequestHooks = append(spec.Hooks.RequestHooks, reqRule)
		_, err = builder.Build(context.Background(), spec)
		require.Error(t, err, "Compose 后追加的同名循环钩子在 Build 时也必须报错")
	})

	t.Run("钩子名不冲突时正常构建", func(t *testing.T) {
		spec, err := Compose(context.Background(), h, builder.Spec{
			Client: mocks.NewScriptedClient(),
			Loop:   builder.LoopConfig{MaxIterations: 2},
			Hooks: builder.HooksConfig{RequestHooks: []builder.HookRule[builder.RequestHook]{{
				Spec: tools.HookSpec{Name: "distinct-hook"},
				Hook: func(context.Context, *builder.ModelRequest) error { return nil },
			}}},
		}, Dispatch(dispatchCfg))
		require.NoError(t, err)
		_, err = builder.Build(context.Background(), spec)
		require.NoError(t, err)
	})
}
