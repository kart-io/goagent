package observability

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/observe"
	"github.com/kart-io/goagent/core/usage"
	"github.com/kart-io/goagent/interfaces"
)

func newTestObserverMetrics(t *testing.T) (*ObserverMetrics, *prometheus.Registry) {
	t.Helper()
	reg := prometheus.NewRegistry()
	m, err := NewObserverMetrics(reg)
	require.NoError(t, err)
	return m, reg
}

// toFloat64 读取只含一个序列的计数器或仪表的当前值。
func toFloat64(c prometheus.Collector) float64 {
	ch := make(chan prometheus.Metric, 1)
	c.Collect(ch)
	close(ch)
	var metric dto.Metric
	for m := range ch {
		if err := m.Write(&metric); err != nil {
			panic(err)
		}
	}
	if metric.Counter != nil {
		return metric.Counter.GetValue()
	}
	return metric.Gauge.GetValue()
}

func seriesCount(t *testing.T, reg *prometheus.Registry, name string) int {
	t.Helper()
	families, err := reg.Gather()
	require.NoError(t, err)
	for _, f := range families {
		if f.GetName() == name {
			return len(f.GetMetric())
		}
	}
	return 0
}

func histogramCount(t *testing.T, reg *prometheus.Registry, name string, labels map[string]string) (count uint64, sum float64) {
	t.Helper()
	families, err := reg.Gather()
	require.NoError(t, err)
	for _, f := range families {
		if f.GetName() != name {
			continue
		}
	metric:
		for _, metric := range f.GetMetric() {
			for _, l := range metric.GetLabel() {
				if want, ok := labels[l.GetName()]; ok && want != l.GetValue() {
					continue metric
				}
			}
			return metric.GetHistogram().GetSampleCount(), metric.GetHistogram().GetSampleSum()
		}
	}
	return 0, 0
}

func TestObserverMetricsRegistersOnHostRegistryOnly(t *testing.T) {
	_, err := NewObserverMetrics(nil)
	require.Error(t, err)

	reg := prometheus.NewRegistry()
	_, err = NewObserverMetrics(reg)
	require.NoError(t, err)
	_, err = NewObserverMetrics(reg)
	require.Error(t, err, "同一个注册表上第二个实例必须报错，而不是 panic 或静默共用")

	// 失败的注册不留下残余：换一个空注册表仍可创建。
	_, err = NewObserverMetrics(prometheus.NewRegistry())
	require.NoError(t, err)
}

func TestObserverMetricsCountsLifecyclesByOutcome(t *testing.T) {
	m, reg := newTestObserverMetrics(t)
	ctx := t.Context()
	agent := &usage.Invocation{Owner: usage.Owner{AgentID: "客服"}}

	m.Observe(ctx, observe.Event{Type: "agent_start", Agent: agent})
	require.Equal(t, 1.0, toFloat64(m.inflight.WithLabelValues("agent")))
	m.Observe(ctx, observe.Event{Type: "agent_end", Agent: agent, Duration: 1500 * time.Millisecond})
	require.Zero(t, toFloat64(m.inflight.WithLabelValues("agent")))

	for _, c := range []struct{ eventType, errorKind, outcome string }{
		{"tool_end", "", "ok"},
		{"tool_replayed", "", "replayed"},
		{"tool_waiting", observe.ErrorKindWaiting, "waiting"},
		{"tool_error", observe.ErrorKindCanceled, "canceled"},
		{"tool_error", observe.ErrorKindDeadline, "deadline"},
		{"tool_error", observe.ErrorKindAttention, "attention"},
		{"tool_error", observe.ErrorKindPanic, "panic"},
		{"tool_error", observe.ErrorKindExecution, "error"},
	} {
		m.Observe(ctx, observe.Event{Type: "tool_start", Path: "agent/search"})
		m.Observe(ctx, observe.Event{Type: c.eventType, ErrorKind: c.errorKind, Path: "agent/search", Duration: 200 * time.Millisecond})
		require.Equal(t, 1.0, toFloat64(m.calls.WithLabelValues("tool", "search", c.outcome)), c.eventType+" "+c.errorKind)
	}
	require.Zero(t, toFloat64(m.inflight.WithLabelValues("tool")), "每个开始都有一个结束")

	require.Equal(t, 1.0, toFloat64(m.calls.WithLabelValues("agent", "客服", "ok")))
	n, sum := histogramCount(t, reg, "goagent_call_duration_seconds", map[string]string{"kind": "agent", "name": "客服"})
	require.Equal(t, uint64(1), n)
	require.InDelta(t, 1.5, sum, 1e-9)

	// 重放的生命周期不计时：只有 7 次真实结束被计入直方图。
	n, _ = histogramCount(t, reg, "goagent_call_duration_seconds", map[string]string{"kind": "tool", "name": "search"})
	require.Equal(t, uint64(7), n)
}

func TestObserverMetricsAgentNames(t *testing.T) {
	m, _ := newTestObserverMetrics(t)
	m.Observe(t.Context(), observe.Event{Type: "agent_end"})
	m.Observe(t.Context(), observe.Event{Type: "agent_end", Agent: &usage.Invocation{}})
	require.Equal(t, 1.0, toFloat64(m.calls.WithLabelValues("agent", "unknown", "ok")))
	require.Equal(t, 1.0, toFloat64(m.calls.WithLabelValues("agent", "anonymous", "ok")))
}

func TestObserverMetricsModelTokensOnlyCountReportedFreshFields(t *testing.T) {
	m, _ := newTestObserverMetrics(t)
	ctx := t.Context()
	evidence := func(replayed bool, errorKind string, fields usage.Fields) observe.Event {
		return observe.Event{Type: "model_usage", Replayed: replayed, ErrorKind: errorKind, Usage: &usage.ModelEvidence{
			Provider: "openai", Model: "gpt-x",
			Evidence: usage.Evidence{KnownFields: fields, Tokens: interfaces.TokenUsage{PromptTokens: 100, CompletionTokens: 20, TotalTokens: 120, CachedTokens: 30, ReasoningTokens: 5}},
		}}
	}
	label := func(typ string) float64 { return toFloat64(m.tokens.WithLabelValues("openai", "gpt-x", typ)) }

	m.Observe(ctx, evidence(false, "", usage.Prompt|usage.Completion|usage.Total|usage.Cached))
	require.Equal(t, 100.0, label("prompt"))
	require.Equal(t, 20.0, label("completion"))
	require.Equal(t, 30.0, label("cached"))
	require.Zero(t, label("reasoning"), "提供方没报告的字段不计")

	m.Observe(ctx, evidence(true, "", usage.AllFields))
	m.Observe(ctx, evidence(false, "usage_invalid", usage.AllFields))
	m.Observe(ctx, observe.Event{Type: "model_usage"})
	require.Equal(t, 100.0, label("prompt"), "重放、无效证据与无证据的事件都不重复计数")
	require.Equal(t, 4.0, toFloat64(m.events.WithLabelValues("model_usage")))
}

func TestObserverMetricsStandaloneEventsAndDrops(t *testing.T) {
	m, _ := newTestObserverMetrics(t)
	ctx := t.Context()
	m.Observe(ctx, observe.Event{Type: "model_cache_hit", Cached: true})
	m.Observe(ctx, observe.Event{Type: "model_cache_hit", Cached: true})
	m.Observe(ctx, observe.Event{Type: "model_attempt_start"}) // 形如生命周期开始，但不属于被跟踪的类别
	m.Observe(ctx, observe.Event{Type: "events_dropped", Dropped: 7})
	require.Equal(t, 2.0, toFloat64(m.events.WithLabelValues("model_cache_hit")))
	require.Equal(t, 1.0, toFloat64(m.events.WithLabelValues("model_attempt_start")))
	require.Equal(t, 7.0, toFloat64(m.dropped))
	require.Zero(t, toFloat64(m.inflight.WithLabelValues("model")), "model_attempt_start 不是 model 的生命周期")
}

func TestObserverMetricsBoundsLabelCardinality(t *testing.T) {
	m, reg := newTestObserverMetrics(t)
	for i := range maxLabelValues + 50 {
		m.Observe(t.Context(), observe.Event{Type: "tool_end", Path: fmt.Sprintf("agent/tool-%d", i)})
	}
	require.Equal(t, 50.0, toFloat64(m.calls.WithLabelValues("tool", otherLabel, "ok")), "超出上限的名字合并为 other")
	require.Equal(t, 1.0, toFloat64(m.calls.WithLabelValues("tool", "tool-0", "ok")))
	require.Equal(t, maxLabelValues+1, seriesCount(t, reg, "goagent_calls_total"))

	// 过长或非 UTF-8 的值被裁剪，不会让 Prometheus 拒绝或 panic。
	require.NotPanics(t, func() {
		m.Observe(t.Context(), observe.Event{Type: "agent_end", Agent: &usage.Invocation{Owner: usage.Owner{AgentID: strings.Repeat("长", 100) + "\xff"}}})
		m.Observe(t.Context(), observe.Event{Type: "weird\xfftype"})
	})
}

func TestObserverMetricsEndToEndThroughObserve(t *testing.T) {
	m, _ := newTestObserverMetrics(t)
	ctx := observe.WithObserver(usage.WithInvocation(t.Context(), usage.Invocation{Owner: usage.Owner{AgentID: "写作"}}), m)

	agentCtx, endAgent := observe.Start(ctx, observe.Event{Type: "agent", Path: "agent"})
	require.Equal(t, 1.0, toFloat64(m.inflight.WithLabelValues("agent")))
	_, endTool := observe.Start(agentCtx, observe.Event{Type: "tool", Path: "search"})
	endTool(nil, false)
	_, endFailing := observe.Start(agentCtx, observe.Event{Type: "tool", Path: "write"})
	endFailing(errors.New("boom"), false)
	_, endWaiting := observe.Start(agentCtx, observe.Event{Type: "tool", Path: "approve"})
	endWaiting(durable.ErrApprovalRequired, false)
	observe.Emit(agentCtx, observe.Event{Type: "model_cache_miss", Path: "cache"})
	endAgent(nil, false)

	require.Equal(t, 1.0, toFloat64(m.calls.WithLabelValues("agent", "写作", "ok")))
	require.Equal(t, 1.0, toFloat64(m.calls.WithLabelValues("tool", "search", "ok")))
	require.Equal(t, 1.0, toFloat64(m.calls.WithLabelValues("tool", "write", "error")))
	require.Equal(t, 1.0, toFloat64(m.calls.WithLabelValues("tool", "approve", "waiting")))
	require.Equal(t, 1.0, toFloat64(m.events.WithLabelValues("model_cache_miss")))
	require.Zero(t, toFloat64(m.inflight.WithLabelValues("agent")))
	require.Zero(t, toFloat64(m.inflight.WithLabelValues("tool")))
}

func TestObserverMetricsConcurrentObserve(t *testing.T) {
	m, _ := newTestObserverMetrics(t)
	done := make(chan struct{})
	for i := range 8 {
		go func() {
			defer func() { done <- struct{}{} }()
			for n := range 200 {
				visit := fmt.Sprintf("%d-%d", i, n)
				m.Observe(t.Context(), observe.Event{Type: "tool_start", VisitID: visit, Path: "a"})
				m.Observe(t.Context(), observe.Event{Type: "tool_end", VisitID: visit, Path: fmt.Sprintf("a/t%d", i%3)})
			}
		}()
	}
	for range 8 {
		<-done
	}
	require.Zero(t, toFloat64(m.inflight.WithLabelValues("tool")))
	total := 0.0
	for i := range 3 {
		total += toFloat64(m.calls.WithLabelValues("tool", fmt.Sprintf("t%d", i), "ok"))
	}
	require.Equal(t, 1600.0, total)
}

func TestObserverMetricsCountsDropsFromAsyncObserver(t *testing.T) {
	m, _ := newTestObserverMetrics(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	sink := observe.ObserverFunc(func(ctx context.Context, e observe.Event) {
		m.Observe(ctx, e)
		once.Do(func() { close(entered); <-release })
	})
	a, err := observe.NewAsyncObserver(sink, 1, 1)
	require.NoError(t, err)
	a.Observe(t.Context(), observe.Event{Type: "model_cache_hit"})
	<-entered
	a.Observe(t.Context(), observe.Event{Type: "model_cache_hit"})
	for range 4 {
		a.Observe(t.Context(), observe.Event{Type: "model_cache_hit"})
	}
	close(release)
	require.NoError(t, a.Close(t.Context()))
	require.EqualValues(t, 4, a.Dropped())
	require.Equal(t, 4.0, toFloat64(m.dropped))
}

func TestObserverMetrics_ReplayedErrorIsNotTimed(t *testing.T) {
	reg := prometheus.NewRegistry()
	m, err := NewObserverMetrics(reg)
	require.NoError(t, err)
	_, end := observe.Start(observe.WithObserver(context.Background(), m), observe.Event{Type: "tool", Path: "退款"})
	end(errors.New("结果回调失败"), true)
	require.Equal(t, 1.0, toFloat64(m.calls.WithLabelValues("tool", "退款", "error")))
	n, _ := histogramCount(t, reg, "goagent_call_duration_seconds", map[string]string{"kind": "tool"})
	require.Zero(t, n)
}

// 丢掉的开始或结束事件不能让在途数永久偏离；丢弃上报之后开始的生命周期照常计数。
func TestObserverMetricsInflightRecoversAfterDrops(t *testing.T) {
	m, _ := newTestObserverMetrics(t)
	base := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	send := func(kind, suffix, visit string, startAt, at int) {
		e := observe.Event{Type: kind + suffix, VisitID: visit, At: base.Add(time.Duration(at) * time.Second)}
		if suffix != observe.SuffixStart {
			e.Duration = time.Duration(at-startAt) * time.Second
		}
		m.Observe(context.Background(), e)
	}
	inflight := func(kind string) float64 { return toFloat64(m.inflight.WithLabelValues(kind)) }

	send("tool", observe.SuffixStart, "查询库存", 1, 1) // 结束事件被丢弃
	m.Observe(context.Background(), observe.Event{Type: "events_dropped", At: base.Add(5 * time.Second), Dropped: 3})
	require.Zero(t, inflight("tool"), "结束事件可能已丢失的不再计入")

	send("model", observe.SuffixEnd, "总结", 2, 6) // 开始事件被丢弃
	require.Zero(t, inflight("model"), "没有对应开始的结束不减")
	send("tool", observe.SuffixStart, "查询物流", 4, 4) // 丢弃上报时仍在队列中，结束事件已丢失
	require.Zero(t, inflight("tool"))

	send("tool", observe.SuffixStart, "查询订单", 7, 7)
	require.Equal(t, 1.0, inflight("tool"))
	m.Observe(context.Background(), observe.Event{Type: "events_dropped", At: base.Add(6 * time.Second), Dropped: 1})
	require.Equal(t, 1.0, inflight("tool"), "晚到的丢弃上报不影响之后开始的")
	send("tool", observe.SuffixEnd, "查询订单", 7, 8)
	require.Zero(t, inflight("tool"))

	send("tool", observe.SuffixEnd, "退款", 9, 10) // 多个 worker 时结束可能先到
	send("tool", observe.SuffixStart, "退款", 9, 9)
	require.Zero(t, inflight("tool"))
	require.Empty(t, m.running)
}

// 提供方与模型各自计数，提供方不占模型标签的名额。
func TestObserverMetricsCountsProviderAndModelLabelsSeparately(t *testing.T) {
	m, reg := newTestObserverMetrics(t)
	for i := range maxLabelValues {
		m.Observe(context.Background(), observe.Event{Type: "model_usage", Usage: &usage.ModelEvidence{
			Provider: fmt.Sprintf("服务商-%d", i), Model: fmt.Sprintf("模型-%d", i),
			KnownFields: usage.Prompt, Tokens: interfaces.TokenUsage{PromptTokens: 1},
		}})
	}
	require.Equal(t, maxLabelValues, seriesCount(t, reg, "goagent_model_tokens_total"))
}
