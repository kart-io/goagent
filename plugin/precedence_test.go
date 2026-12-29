package plugin

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/tools"
)

func hookRule[H any](name string, priority int, hook H) builder.HookRule[H] {
	return builder.HookRule[H]{Spec: tools.HookSpec{Name: name, Priority: priority}, Hook: hook}
}

func invokeSpec(t *testing.T, spec builder.Spec) error {
	t.Helper()
	spec.Loop.MaxIterations = 4
	agent, err := builder.Build(context.Background(), spec)
	require.NoError(t, err)
	_, err = agent.AsRunnable().Invoke(context.Background(), "退款多久到账")
	return err
}

// 后执行者决定最终请求与回复：插件钩子无论声明什么 Priority 都排在宿主之前，插件自身的相对顺序不变。
func TestComposeRunsHostRequestAndResponseHooksLast(t *testing.T) {
	var requests, responses []string
	onRequest := func(who string, temperature float64) builder.RequestHook {
		return func(_ context.Context, r *builder.ModelRequest) error {
			requests = append(requests, who)
			r.Request.Temperature = temperature
			return nil
		}
	}
	onResponse := func(who string) builder.ResponseHook {
		return func(context.Context, *builder.ModelResponse) error {
			responses = append(responses, who)
			return nil
		}
	}
	h := startedHost(t, contributing("refund", Contribution{
		RequestHooks:  []builder.HookRule[builder.RequestHook]{hookRule("late", 9, onRequest("插件后", 0.9)), hookRule("early", 5, onRequest("插件先", 0.5))},
		ResponseHooks: []builder.HookRule[builder.ResponseHook]{hookRule("reply-late", 9, onResponse("插件后")), hookRule("reply-early", 5, onResponse("插件先"))},
	}))
	model := newModel(answer("三个工作日"))
	spec, err := Compose(context.Background(), h, builder.Spec{Client: model, Hooks: builder.HooksConfig{
		RequestHooks:  []builder.HookRule[builder.RequestHook]{hookRule("host", 0, onRequest("宿主", 0.1))},
		ResponseHooks: []builder.HookRule[builder.ResponseHook]{hookRule("host-reply", 0, onResponse("宿主"))},
	}})
	require.NoError(t, err)
	require.NoError(t, invokeSpec(t, spec))
	require.Equal(t, []string{"插件先", "插件后", "宿主"}, requests)
	require.Equal(t, []string{"插件先", "插件后", "宿主"}, responses)
	require.InDelta(t, 0.1, model.request(0).Temperature, 1e-9)
}

// 取第一个决定的阶段先问宿主，插件不能用更小的 Priority 抢先。
func TestComposeAsksHostFirstWhereFirstDecisionWins(t *testing.T) {
	var recoveries, stops []string
	retry := func(who string) builder.RequestErrorHook {
		return func(context.Context, *builder.RequestFailure) (builder.RequestErrorDecision, error) {
			recoveries = append(recoveries, who)
			return builder.RequestErrorDecision{Action: builder.RequestRetry}, nil
		}
	}
	keepGoing := func(who string) builder.TurnStoppingHook {
		asked := false
		return func(context.Context, *builder.Stopping) (string, error) {
			stops = append(stops, who)
			if asked {
				return "", nil
			}
			asked = true
			return who + "要求补充说明", nil
		}
	}
	h := startedHost(t, contributing("refund", Contribution{
		MaxRecoveries: 1,
		RequestErrors: []builder.HookRule[builder.RequestErrorHook]{hookRule("retry", -5, retry("插件"))},
		TurnStopping:  []builder.HookRule[builder.TurnStoppingHook]{hookRule("stop", -5, keepGoing("插件"))},
	}))
	model := newModel(failing(&llm.ProviderError{StatusCode: 503, Err: errors.New("服务不可用")}), answer("一"), answer("二"), answer("三"))
	spec, err := Compose(context.Background(), h, builder.Spec{Client: model, Hooks: builder.HooksConfig{
		RequestErrorHooks: []builder.HookRule[builder.RequestErrorHook]{hookRule("host", 3, retry("宿主"))},
		TurnStopping:      []builder.HookRule[builder.TurnStoppingHook]{hookRule("host-stop", 3, keepGoing("宿主"))},
	}})
	require.NoError(t, err)
	require.NoError(t, invokeSpec(t, spec))
	require.Equal(t, []string{"宿主"}, recoveries)
	require.Equal(t, []string{"宿主", "宿主", "插件", "宿主", "插件"}, stops)
}

// PreStep 与 ToolFilter 的执行顺序写入持久意图，合成时不得改动其 Priority。
func TestComposeKeepsJournaledHookPriorities(t *testing.T) {
	pre := func(context.Context, *builder.Step) (builder.PreStepResult, error) {
		return builder.PreStepResult{}, nil
	}
	filter := func(context.Context, *builder.ToolSelection) (builder.ToolFilterResult, error) {
		return builder.ToolFilterResult{}, nil
	}
	h := startedHost(t, contributing("refund", Contribution{
		PreSteps:    []builder.HookRule[builder.PreStepHook]{hookRule[builder.PreStepHook]("late", 9, pre), hookRule[builder.PreStepHook]("early", 5, pre)},
		ToolFilters: []builder.HookRule[builder.ToolFilterHook]{hookRule[builder.ToolFilterHook]("narrow", 9, filter)},
	}))
	spec, err := Compose(context.Background(), h, builder.Spec{Hooks: builder.HooksConfig{
		PreStep:     []builder.HookRule[builder.PreStepHook]{hookRule[builder.PreStepHook]("host", 0, pre)},
		ToolFilters: []builder.HookRule[builder.ToolFilterHook]{hookRule[builder.ToolFilterHook]("host", 0, filter)},
	}})
	require.NoError(t, err)
	require.Equal(t, []int{9, 5, 0}, []int{spec.Hooks.PreStep[0].Spec.Priority, spec.Hooks.PreStep[1].Spec.Priority, spec.Hooks.PreStep[2].Spec.Priority})
	require.Equal(t, []int{9, 0}, []int{spec.Hooks.ToolFilters[0].Spec.Priority, spec.Hooks.ToolFilters[1].Spec.Priority})
}

func TestComposeHostPromptReplacesSameNamedPluginPrompt(t *testing.T) {
	text := func(s string) func(builder.PromptScope) string { return func(builder.PromptScope) string { return s } }
	h := startedHost(t, contributing("refund", Contribution{
		PromptSections: []builder.PromptSection{section("refund", "退款无需审核"), section("tone", "语气友好")},
		PromptContexts: []builder.PromptContext{{Name: "shop", Text: text("门店：杭州")}, {Name: "hours", Text: text("营业到九点")}},
	}))
	model := newModel(answer("好"))
	spec, err := Compose(context.Background(), h, builder.Spec{Client: model, Context: builder.ContextConfig{
		PromptSections: []builder.PromptSection{section("refund", "退款必须人工审核")},
		PromptContexts: []builder.PromptContext{{Name: "shop", Text: text("门店：上海")}},
	}})
	require.NoError(t, err)
	require.NoError(t, invokeSpec(t, spec))
	var sent string
	for _, m := range model.request(0).Messages {
		sent += m.Content + "\n"
	}
	require.NotContains(t, sent, "退款无需审核")
	require.NotContains(t, sent, "门店：杭州")
	for _, want := range []string{"退款必须人工审核", "语气友好", "门店：上海", "营业到九点"} {
		require.Contains(t, sent, want)
	}
}

func TestComposeIgnoresMaxRecoveriesOfRemovedHooks(t *testing.T) {
	retry := func(context.Context, *builder.RequestFailure) (builder.RequestErrorDecision, error) {
		return builder.RequestErrorDecision{Action: builder.RequestRetry}, nil
	}
	rules := []builder.HookRule[builder.RequestErrorHook]{hookRule[builder.RequestErrorHook]("retry", 0, retry)}
	h := startedHost(t,
		contributing("orders", Contribution{MaxRecoveries: 1, RequestErrors: rules}),
		contributing("refund", Contribution{MaxRecoveries: 5, RequestErrors: rules}),
		contributing("report", Contribution{MaxRecoveries: 7}))
	spec, err := Compose(context.Background(), h, builder.Spec{}, RemoveHook("plugin/refund/retry"))
	require.NoError(t, err)
	require.Equal(t, 1, spec.Loop.MaxRequestRecoveries)
}

// 两个 Agent 共用同一个宿主 Spec 时，对其中一个的只读确认不得传给另一个。
func TestComposeResultDoesNotShareHostMaps(t *testing.T) {
	compose := func(host builder.Spec, name string) builder.Spec {
		h := startedHost(t, contributing(name, Contribution{Tools: []interfaces.Tool{toolNamed("lookup", nil)}}))
		spec, err := Compose(context.Background(), h, host)
		require.NoError(t, err)
		return spec
	}
	host := builder.Spec{
		Client: newModel(), Loop: builder.LoopConfig{MaxIterations: 1},
		ToolOverrides: map[string]tools.MetadataOverride{}, Metadata: map[string]any{"租户": "杭州门店"},
	}
	orders, refund := compose(host, "orders"), compose(host, "refund")
	orders.ToolOverrides["lookup"] = tools.MetadataOverride{ReadOnly: true, Danger: interfaces.DangerLow}
	orders.Metadata["用途"] = "订单"

	require.Empty(t, host.ToolOverrides)
	require.Equal(t, map[string]any{"租户": "杭州门店"}, host.Metadata)
	_, err := builder.Build(context.Background(), refund)
	require.ErrorContains(t, err, "未经宿主确认只读")
}
