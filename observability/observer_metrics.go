package observability

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/kart-io/goagent/core/observe"
	"github.com/kart-io/goagent/core/usage"
)

const (
	maxLabelValues = 128
	maxLabelBytes  = 128
	otherLabel     = "other"
	unknownLabel   = "unknown"
)

// ObserverMetrics is an observe.Observer that aggregates execution events into
// Prometheus collectors owned by the host's registry. It reads only the
// bounded fields of observe.Event (type, error kind, duration, agent ID, model
// evidence) and never raw inputs or outputs.
//
// Label values come from running code (agent IDs, tool names, model names), so
// each label is capped at 128 distinct values and 128 bytes; further values
// collapse into "other". Run, session and call identities are never labels.
type ObserverMetrics struct {
	calls    *prometheus.CounterVec
	duration *prometheus.HistogramVec
	inflight *prometheus.GaugeVec
	tokens   *prometheus.CounterVec
	events   *prometheus.CounterVec
	dropped  prometheus.Counter

	names     map[string]*labelSet // 按生命周期类别（agent、tool、model）分开计数
	providers *labelSet
	models    *labelSet
	types     *labelSet

	mu        sync.Mutex
	running   map[string]running // 以 VisitID 为键
	droppedAt time.Time          // 最近一次上报丢弃的时间
}

// running 是只收到一端事件的生命周期。异步观察者有多个 worker 时，结束事件可能先于开始事件到达。
type running struct {
	kind    string
	startAt time.Time
	ended   bool // 先收到结束事件，未计入 inflight
}

// trackedKinds are the lifecycle kinds with dedicated call metrics; every other
// event type is counted only in goagent_events_total.
var trackedKinds = []string{"agent", "tool", "model"}

var durationBuckets = []float64{0.01, 0.05, 0.1, 0.5, 1, 2, 5, 10, 30, 60, 120}

// NewObserverMetrics creates the metrics and registers them on reg. The host
// owns reg and passes the returned value to observe.WithObserver, directly or
// behind an observe.AsyncObserver. Registration errors, such as a second
// instance on the same registry, are returned and leave nothing registered.
func NewObserverMetrics(reg prometheus.Registerer) (*ObserverMetrics, error) {
	if reg == nil {
		return nil, errors.New("observability: registerer is nil")
	}
	m := &ObserverMetrics{
		calls: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "goagent_calls_total",
			Help: "Finished agent, tool and model lifecycles by outcome (ok, replayed, waiting, canceled, deadline, attention, panic, error).",
		}, []string{"kind", "name", "outcome"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "goagent_call_duration_seconds",
			Help:    "Duration of finished lifecycles; replayed lifecycles are not timed.",
			Buckets: durationBuckets,
		}, []string{"kind", "name"}),
		inflight: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "goagent_inflight",
			Help: "Lifecycles started and not yet finished; after dropped events only lifecycles started later are counted.",
		}, []string{"kind"}),
		tokens: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "goagent_model_tokens_total",
			Help: "Provider-reported tokens by model attempt; replayed deliveries and fields the provider did not report are not counted.",
		}, []string{"provider", "model", "type"}),
		events: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "goagent_events_total",
			Help: "Observed events other than the agent, tool and model lifecycles, by event type.",
		}, []string{"type"}),
		dropped: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "goagent_events_dropped_total",
			Help: "Events reported lost by an upstream asynchronous observer.",
		}),
		names:     map[string]*labelSet{},
		providers: newLabelSet(),
		models:    newLabelSet(),
		types:     newLabelSet(),
		running:   map[string]running{},
	}
	for _, kind := range trackedKinds {
		m.names[kind] = newLabelSet()
	}
	collectors := []prometheus.Collector{m.calls, m.duration, m.inflight, m.tokens, m.events, m.dropped}
	for i, c := range collectors {
		if err := reg.Register(c); err != nil {
			for _, done := range collectors[:i] {
				reg.Unregister(done)
			}
			return nil, err
		}
	}
	return m, nil
}

// Observe implements observe.Observer. It is safe for concurrent use and does
// not block.
func (m *ObserverMetrics) Observe(_ context.Context, e observe.Event) {
	if kind, phase, ok := lifecycle(e.Type); ok {
		m.lifecycle(kind, phase, e)
		return
	}
	switch e.Type {
	case "model_usage":
		m.modelUsage(e)
	case "events_dropped":
		m.dropped.Add(float64(e.Dropped))
		m.resetInflight(e.At)
	}
	m.events.WithLabelValues(m.types.value(e.Type)).Inc()
}

type phase int

const (
	phaseStart phase = iota
	phaseEnd
)

// lifecycle splits an event type of a tracked kind into kind and phase. Types
// such as model_attempt_start are standalone events, not lifecycles of a tracked kind.
func lifecycle(eventType string) (string, phase, bool) {
	for _, kind := range trackedKinds {
		rest, ok := strings.CutPrefix(eventType, kind)
		if !ok {
			continue
		}
		switch rest {
		case observe.SuffixStart:
			return kind, phaseStart, true
		case observe.SuffixEnd, observe.SuffixReplayed, observe.SuffixError, observe.SuffixWaiting:
			return kind, phaseEnd, true
		}
	}
	return "", 0, false
}

func (m *ObserverMetrics) lifecycle(kind string, p phase, e observe.Event) {
	m.trackInflight(kind, p, e)
	if p == phaseStart {
		return
	}
	name := m.names[kind].value(lifecycleName(kind, e))
	outcome := outcomeOf(e)
	m.calls.WithLabelValues(kind, name, outcome).Inc()
	if !e.Replayed && outcome != "replayed" { // 重放也可能以错误结束，此时 outcome 为 error
		m.duration.WithLabelValues(kind, name).Observe(e.Duration.Seconds())
	}
}

// trackInflight 按 VisitID 对应开始与结束事件。在最近一次丢弃上报之前开始的不计入：
// 丢弃先于仍在队列中的事件上报，它们的另一端可能已经丢失。
func (m *ObserverMetrics) trackInflight(kind string, p phase, e observe.Event) {
	startAt := e.At
	if p == phaseEnd {
		startAt = e.At.Add(-e.Duration)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if r, ok := m.running[e.VisitID]; ok && r.ended == (p == phaseStart) {
		delete(m.running, e.VisitID)
		if !r.ended {
			m.inflight.WithLabelValues(kind).Dec()
		}
		return
	}
	if !m.droppedAt.IsZero() && !startAt.After(m.droppedAt) {
		return
	}
	m.running[e.VisitID] = running{kind: kind, startAt: startAt, ended: p == phaseEnd}
	if p == phaseStart {
		m.inflight.WithLabelValues(kind).Inc()
	}
}

// resetInflight 在事件丢失后不再计入 at 之前开始的生命周期：无法得知丢的是哪些结束事件，
// 继续保留会使在途数一直偏高。
func (m *ObserverMetrics) resetInflight(at time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if at.After(m.droppedAt) {
		m.droppedAt = at
	}
	for id, r := range m.running {
		if r.startAt.After(at) {
			continue
		}
		delete(m.running, id)
		if !r.ended {
			m.inflight.WithLabelValues(r.kind).Dec()
		}
	}
}

// lifecycleName 取低基数的名字：Agent 用 AgentID，工具用路径的最后一段，模型没有稳定名字。
func lifecycleName(kind string, e observe.Event) string {
	switch kind {
	case "agent":
		if e.Agent == nil {
			return unknownLabel
		}
		if e.Agent.AgentID == "" {
			return "anonymous"
		}
		return e.Agent.AgentID
	case "tool":
		return e.Path[strings.LastIndex(e.Path, "/")+1:]
	}
	return "-"
}

func outcomeOf(e observe.Event) string {
	switch {
	case strings.HasSuffix(e.Type, observe.SuffixReplayed):
		return "replayed"
	case strings.HasSuffix(e.Type, observe.SuffixWaiting):
		return "waiting"
	case strings.HasSuffix(e.Type, observe.SuffixError):
		switch e.ErrorKind {
		case observe.ErrorKindCanceled, observe.ErrorKindDeadline, observe.ErrorKindAttention, observe.ErrorKindPanic:
			return e.ErrorKind
		}
		return "error"
	}
	return "ok"
}

func (m *ObserverMetrics) modelUsage(e observe.Event) {
	if e.Usage == nil || e.Replayed || e.ErrorKind != "" {
		return
	}
	t, known := e.Usage.Tokens, e.Usage.KnownFields
	provider, model := m.providers.value(e.Usage.Provider), m.models.value(e.Usage.Model)
	for _, c := range []struct {
		field  usage.Fields
		name   string
		tokens int
	}{
		{usage.Prompt, "prompt", t.PromptTokens},
		{usage.Completion, "completion", t.CompletionTokens},
		{usage.Cached, "cached", t.CachedTokens},
		{usage.Reasoning, "reasoning", t.ReasoningTokens},
	} {
		if known&c.field != 0 && c.tokens > 0 {
			m.tokens.WithLabelValues(provider, model, c.name).Add(float64(c.tokens))
		}
	}
}

// labelSet bounds the distinct values of one label.
type labelSet struct {
	mu   sync.Mutex
	seen map[string]struct{}
}

func newLabelSet() *labelSet { return &labelSet{seen: map[string]struct{}{}} }

func (s *labelSet) value(v string) string {
	if v == "" {
		return unknownLabel
	}
	if len(v) > maxLabelBytes {
		v = v[:maxLabelBytes]
	}
	if !utf8.ValidString(v) {
		v = strings.ToValidUTF8(v, "?")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.seen[v]; ok {
		return v
	}
	if len(s.seen) >= maxLabelValues {
		return otherLabel
	}
	s.seen[v] = struct{}{}
	return v
}
