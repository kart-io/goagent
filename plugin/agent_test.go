package plugin

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/middleware"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/tools"
)

type countingMiddleware struct {
	*middleware.BaseMiddleware
	calls *atomic.Int32
}

func (m *countingMiddleware) OnBefore(ctx context.Context, r *middleware.MiddlewareRequest) (*middleware.MiddlewareRequest, error) {
	m.calls.Add(1)
	return m.BaseMiddleware.OnBefore(ctx, r)
}

// 每类贡献都真正作用于 Agent。
func TestPluginContributionsDriveAgent(t *testing.T) {
	var toolRuns, preSteps, stops, mw atomic.Int32
	p := contributing("orders", Contribution{
		Tools:          []interfaces.Tool{toolNamed("lookup_order", &toolRuns)},
		PromptSections: []builder.PromptSection{section("orders", "退款须提供订单号")},
		PromptContexts: []builder.PromptContext{{Name: "clock", Text: func(builder.PromptScope) string { return "现在是工作时间" }}},
		PreSteps: []builder.HookRule[builder.PreStepHook]{{Spec: tools.HookSpec{Name: "count"}, Hook: func(context.Context, *builder.Step) (builder.PreStepResult, error) {
			preSteps.Add(1)
			return builder.PreStepResult{}, nil
		}}},
		RequestHooks: []builder.HookRule[builder.RequestHook]{{Spec: tools.HookSpec{Name: "temperature"}, Hook: func(_ context.Context, r *builder.ModelRequest) error {
			r.Request.Temperature = 0.3
			return nil
		}}},
		TurnStopping: []builder.HookRule[builder.TurnStoppingHook]{{Spec: tools.HookSpec{Name: "order-id"}, Hook: func(_ context.Context, s *builder.Stopping) (string, error) {
			if stops.Add(1) == 1 {
				return "请给出订单号", nil
			}
			return "", nil
		}}},
		Middleware: []middleware.Middleware{&countingMiddleware{BaseMiddleware: middleware.NewBaseMiddleware("count"), calls: &mw}},
	})
	h := startedHost(t, p)
	model := newModel(calls("lookup_order"), answer("已退款"), answer("订单 A1 已退款"))
	spec, err := Compose(context.Background(), h, builder.Spec{
		Client: model, Loop: builder.LoopConfig{MaxIterations: 6},
	})
	require.NoError(t, err)
	confirmBare(&spec)
	agent, err := builder.Build(context.Background(), spec)
	require.NoError(t, err)
	out, err := agent.AsRunnable().Invoke(context.Background(), "退款")
	require.NoError(t, err)
	require.Equal(t, "订单 A1 已退款", out.Result)

	first := model.request(0)
	require.Contains(t, first.Messages[0].Content, "退款须提供订单号")
	require.Contains(t, first.Messages[len(first.Messages)-1].Content, "现在是工作时间")
	require.Equal(t, 0.3, first.Temperature)
	require.EqualValues(t, 1, toolRuns.Load())
	require.GreaterOrEqual(t, preSteps.Load(), int32(1))
	require.EqualValues(t, 2, stops.Load())
	require.GreaterOrEqual(t, mw.Load(), int32(1))
}

// 插件的响应钩子与宿主的合并后生效：插件钩子先于宿主钩子运行，拒绝即终止运行；RemoveHook 与 Only 能把它去掉。
func TestPluginResponseHooksGuardAgent(t *testing.T) {
	errRejected := errors.New("响应含敏感词")
	var order []string
	guard := contributing("guard", Contribution{
		Tools: []interfaces.Tool{toolNamed("lookup_order", nil)},
		ResponseHooks: []builder.HookRule[builder.ResponseHook]{{Spec: tools.HookSpec{Name: "reject"}, Hook: func(_ context.Context, r *builder.ModelResponse) error {
			order = append(order, "plugin")
			if r.Content == "敏感" {
				return errRejected
			}
			return nil
		}}},
	})
	other := contributing("other", Contribution{Tools: []interfaces.Tool{toolNamed("noop", nil)}})
	h := startedHost(t, guard, other)
	host := builder.HookRule[builder.ResponseHook]{Spec: tools.HookSpec{Name: "host"}, Hook: func(context.Context, *builder.ModelResponse) error {
		order = append(order, "host")
		return nil
	}}

	tests := []struct {
		name      string
		opts      []ComposeOption
		wantErr   bool
		wantOrder []string
	}{
		{"插件钩子拒绝时运行终止", nil, true, []string{"plugin"}},
		{"RemoveHook 去掉插件钩子", []ComposeOption{RemoveHook("plugin/guard/reject")}, false, []string{"host"}},
		{"Only 未选中的插件不贡献钩子", []ComposeOption{Only("other")}, false, []string{"host"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			order = nil
			spec, err := Compose(context.Background(), h, builder.Spec{
				Client: newModel(answer("敏感")),
				Hooks:  builder.HooksConfig{ResponseHooks: []builder.HookRule[builder.ResponseHook]{host}},
			}, tt.opts...)
			require.NoError(t, err)
			confirmBare(&spec)
			spec.Loop.Unbounded = true
			agent, err := builder.Build(context.Background(), spec)
			require.NoError(t, err)
			_, err = agent.AsRunnable().Invoke(context.Background(), "问")
			if tt.wantErr {
				require.ErrorIs(t, err, errRejected)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tt.wantOrder, order)
		})
	}

	_, err := Compose(context.Background(), h, builder.Spec{}, RemoveHook("plugin/guard/ghost"))
	require.True(t, agentErrors.IsKind(err, agentErrors.KindNotFound), "RemoveHook 指向不存在的响应钩子应报 NotFound: %v", err)
	require.ErrorContains(t, err, `"plugin/guard/ghost"`)
}

// 持久运行中插件钩子的声明包含名称与版本：升级版本后恢复旧运行以 intent or attempt policy changed 失败。
func TestPluginVersionEntersDurableIdentity(t *testing.T) {
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "plugin-run"), store)
	var runs atomic.Int32
	run := func(version string, model *scriptModel) (*builder.AgentOutput, error) {
		p := &testPlugin{name: "redact", version: version, contribute: func(context.Context, *Env) (Contribution, error) {
			return Contribution{
				Tools: []interfaces.Tool{toolNamed("lookup_order", &runs)},
				PreSteps: []builder.HookRule[builder.PreStepHook]{{Spec: tools.HookSpec{Name: "mask"}, Hook: func(context.Context, *builder.Step) (builder.PreStepResult, error) {
					return builder.PreStepResult{}, nil
				}}},
			}, nil
		}}
		h := startedHost(t, p)
		spec, err := Compose(ctx, h, builder.Spec{
			Client: model, Identity: builder.IdentityConfig{DurableScope: "support"}, Loop: builder.LoopConfig{MaxIterations: 4},
		}, Dispatch(tools.DispatchConfig{MaxConcurrency: 1}))
		if err != nil {
			return nil, err
		}
		agent, err := builder.Build(ctx, spec)
		if err != nil {
			return nil, err
		}
		return agent.AsRunnable().Invoke(ctx, "查订单")
	}

	out, err := run("1", newModel(calls("lookup_order"), answer("已查到")))
	require.NoError(t, err)
	require.Equal(t, "已查到", out.Result)

	replay := newModel()
	out, err = run("1", replay)
	require.NoError(t, err)
	require.Equal(t, "已查到", out.Result)
	require.Zero(t, replay.count(), "同版本恢复只回放")
	require.EqualValues(t, 1, runs.Load())

	_, err = run("2", newModel())
	require.ErrorContains(t, err, "intent or attempt policy changed")
}

var _ llm.ToolStreamClient = (*scriptModel)(nil)
