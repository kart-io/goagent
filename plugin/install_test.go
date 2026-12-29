package plugin

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/core/middleware"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/tools"
)

func section(name, text string) builder.PromptSection {
	return builder.PromptSection{Name: name, Text: func(builder.PromptScope) string { return text }}
}

func TestComposeRequiresStartedHost(t *testing.T) {
	h, err := NewHost(contributing("a", Contribution{}))
	require.NoError(t, err)
	spec := builder.Spec{Client: newModel()}
	_, err = Compose(context.Background(), h, spec)
	require.ErrorContains(t, err, "未启动")
	require.NoError(t, h.Start(context.Background()))
	require.NoError(t, h.Stop(context.Background()))
	_, err = Compose(context.Background(), h, spec)
	require.ErrorContains(t, err, "未启动")
	_, err = Compose(context.Background(), nil, spec)
	require.ErrorContains(t, err, "非 nil")
}

func TestComposeOnly(t *testing.T) {
	var otherCalled atomic.Bool
	other := &testPlugin{name: "other", version: "1", contribute: func(context.Context, *Env) (Contribution, error) {
		otherCalled.Store(true)
		return Contribution{}, nil
	}}
	var runs atomic.Int32
	orders := contributing("orders", Contribution{Tools: []interfaces.Tool{toolNamed("lookup_order", &runs)}, PromptSections: []builder.PromptSection{section("orders", "退款须提供订单号")}})
	h := startedHost(t, orders, other)

	_, err := Compose(context.Background(), h, builder.Spec{Client: newModel()}, Only("missing"))
	require.ErrorContains(t, err, `"missing"`)
	_, err = Compose(context.Background(), h, builder.Spec{Client: newModel()}, Only())
	require.ErrorContains(t, err, "至少")

	model := newModel(calls("lookup_order"), answer("已查到"))
	spec, err := Compose(context.Background(), h, builder.Spec{
		Client: model, Loop: builder.LoopConfig{MaxIterations: 4},
	}, Only("orders"))
	require.NoError(t, err)
	confirmBare(&spec)
	agent, err := builder.Build(context.Background(), spec)
	require.NoError(t, err)
	out, err := agent.AsRunnable().Invoke(context.Background(), "订单 A1 呢")
	require.NoError(t, err)
	require.Equal(t, "已查到", out.Result)
	require.EqualValues(t, 1, runs.Load())
	require.False(t, otherCalled.Load())
	require.Contains(t, model.request(0).Messages[0].Content, "退款须提供订单号")
}

func TestComposeRejectsConflictsWithoutMutatingHostSpec(t *testing.T) {
	noop := func(context.Context, *builder.Step) (builder.PreStepResult, error) {
		return builder.PreStepResult{}, nil
	}
	for _, tc := range []struct {
		name string
		bad  Contribution
		want string
	}{
		{"工具重名", Contribution{Tools: []interfaces.Tool{toolNamed("lookup", nil)}}, `插件 "good" 与 "bad" 提供了同名工具 "lookup"`},
		{"片段重名", Contribution{PromptSections: []builder.PromptSection{section("rules", "x")}}, "同名提示词片段"},
		{"上下文重名", Contribution{PromptContexts: []builder.PromptContext{{Name: "ctx", Text: func(builder.PromptScope) string { return "" }}}}, "同名提示词上下文"},
		{"中间件重名", Contribution{Middleware: []middleware.Middleware{middleware.NewBaseMiddleware("audit")}}, "同名中间件"},
		{"片段缺少名称", Contribution{PromptSections: []builder.PromptSection{section("", "x")}}, "缺少 Name"},
		{"钩子缺少名称", Contribution{PreSteps: []builder.HookRule[builder.PreStepHook]{{Hook: noop}}}, "缺少 Spec.Name"},
		{"nil 钩子", Contribution{TurnStopping: []builder.HookRule[builder.TurnStoppingHook]{{Spec: tools.HookSpec{Name: "stop"}}}}, "为 nil"},
		{"nil 响应钩子", Contribution{ResponseHooks: []builder.HookRule[builder.ResponseHook]{{Spec: tools.HookSpec{Name: "guard"}}}}, "为 nil"},
		{"nil 工具", Contribution{Tools: []interfaces.Tool{nil}}, "为 nil"},
		{"带类型的 nil 工具", Contribution{Tools: []interfaces.Tool{(*tools.BaseTool)(nil)}}, "第 0 个工具为 nil"},
		{"带类型的 nil 中间件", Contribution{Middleware: []middleware.Middleware{(*middleware.BaseMiddleware)(nil)}}, "第 0 个中间件为 nil"},
		{"负的恢复次数", Contribution{MaxRecoveries: -1}, "MaxRecoveries"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			good := contributing("good", Contribution{
				Tools:          []interfaces.Tool{toolNamed("lookup", nil)},
				PromptSections: []builder.PromptSection{section("rules", "好插件的规则")},
				PromptContexts: []builder.PromptContext{{Name: "ctx", Text: func(builder.PromptScope) string { return "" }}},
				Middleware:     []middleware.Middleware{middleware.NewBaseMiddleware("audit")},
			})
			h := startedHost(t, good, contributing("bad", tc.bad))
			model := newModel(answer("答"))
			hostSpec := builder.Spec{Client: model, Tools: []interfaces.Tool{toolNamed("host_tool", nil)}}
			confirmBare(&hostSpec)
			_, err := Compose(context.Background(), h, hostSpec)
			require.ErrorContains(t, err, tc.want)

			hostSpec.Loop.Unbounded = true
			agent, err := builder.Build(context.Background(), hostSpec)
			require.NoError(t, err)
			_, err = agent.AsRunnable().Invoke(context.Background(), "问")
			require.NoError(t, err)
			require.NotContains(t, model.request(0).Messages[0].Content, "好插件的规则", "校验失败时宿主 Spec 不变")
		})
	}
}

func TestComposeContributeError(t *testing.T) {
	boom := errors.New("配置缺失")
	h := startedHost(t, &testPlugin{name: "a", version: "1", contribute: func(context.Context, *Env) (Contribution, error) { return Contribution{}, boom }})
	_, err := Compose(context.Background(), h, builder.Spec{Client: newModel()})
	require.ErrorIs(t, err, boom)
	require.ErrorContains(t, err, `插件 "a" 贡献失败`)
}

func TestComposeMergesRequestErrorsAndHostPrecedence(t *testing.T) {
	down := &llm.ProviderError{StatusCode: 503, Err: errors.New("unavailable")}
	var observed, retried atomic.Int32
	observer := contributing("observer", Contribution{
		MaxRecoveries: 1,
		RequestErrors: []builder.HookRule[builder.RequestErrorHook]{{Spec: tools.HookSpec{Name: "observe"}, Hook: func(context.Context, *builder.RequestFailure) (builder.RequestErrorDecision, error) {
			observed.Add(1)
			return builder.RequestErrorDecision{}, nil
		}}},
	})
	retry := contributing("retry", Contribution{
		Tools:         []interfaces.Tool{toolNamed("lookup", nil)},
		MaxRecoveries: 2,
		RequestErrors: []builder.HookRule[builder.RequestErrorHook]{{Spec: tools.HookSpec{Name: "retry"}, Hook: func(context.Context, *builder.RequestFailure) (builder.RequestErrorDecision, error) {
			retried.Add(1)
			return builder.RequestErrorDecision{Action: builder.RequestRetry}, nil
		}}},
	})
	h := startedHost(t, observer, retry)

	spec, err := Compose(context.Background(), h, builder.Spec{Client: newModel(failing(down), failing(down), answer("恢复"))})
	require.NoError(t, err)
	confirmBare(&spec)
	spec.Loop.Unbounded = true
	agent, err := builder.Build(context.Background(), spec)
	require.NoError(t, err)
	out, err := agent.AsRunnable().Invoke(context.Background(), "问")
	require.NoError(t, err)
	require.Equal(t, "恢复", out.Result)
	require.EqualValues(t, 2, observed.Load(), "先安装的插件的钩子先执行")
	require.EqualValues(t, 2, retried.Load())

	spec, err = Compose(context.Background(), h, builder.Spec{Client: newModel(failing(down), failing(down), failing(down))})
	require.NoError(t, err)
	confirmBare(&spec)
	spec.Loop.Unbounded = true
	agent, err = builder.Build(context.Background(), spec)
	require.NoError(t, err)
	_, err = agent.AsRunnable().Invoke(context.Background(), "问")
	require.ErrorIs(t, err, down, "恢复次数取各插件的最大值 2")

	// 宿主显式设置的 MaxRequestRecoveries 始终优先于插件值（确定性优先级：插件 < 宿主）。
	hostSpec, err := Compose(context.Background(), h, builder.Spec{
		Client: newModel(failing(down), failing(down), answer("不应到达")), Loop: builder.LoopConfig{MaxRequestRecoveries: 1},
	})
	require.NoError(t, err)
	require.Equal(t, 1, hostSpec.Loop.MaxRequestRecoveries)
	confirmBare(&hostSpec)
	hostSpec.Loop.Unbounded = true
	agent, err = builder.Build(context.Background(), hostSpec)
	require.NoError(t, err)
	_, err = agent.AsRunnable().Invoke(context.Background(), "问")
	require.ErrorIs(t, err, down, "宿主显式限制恢复次数为 1，不被插件的 2 覆盖")
}

func TestComposeDispatchWrapsPluginTools(t *testing.T) {
	var runs atomic.Int32
	h := startedHost(t, contributing("orders", Contribution{Tools: []interfaces.Tool{toolNamed("lookup_order", &runs)}}))
	model := newModel(calls("lookup_order"), answer("好"))
	spec, err := Compose(context.Background(), h, builder.Spec{
		Client: model, Loop: builder.LoopConfig{MaxIterations: 4},
	}, Dispatch(tools.DispatchConfig{MaxConcurrency: 1}))
	require.NoError(t, err)
	agent, err := builder.Build(context.Background(), spec)
	require.NoError(t, err)
	_, err = agent.AsRunnable().Invoke(context.Background(), "问")
	require.NoError(t, err)
	require.EqualValues(t, 1, runs.Load())
	var sawResult bool
	for _, m := range model.request(1).Messages {
		sawResult = sawResult || (m.Role == "tool" && strings.Contains(m.Content, "lookup_order 的结果"))
	}
	require.True(t, sawResult)
}
