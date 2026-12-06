package agenttest

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/observe"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/execution"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

// Option customizes a Harness constructed by New.
type Option func(*config)

type config struct {
	runID      string
	sessionID  string
	timeout    time.Duration
	budgetCfg  *budget.Config
	principal  interfaces.Principal
	authority  interfaces.AuthorityScope
	durable    bool
	journalDir string
}

// WithRunID overrides the default run identifier.
func WithRunID(id string) Option {
	return func(c *config) { c.runID = id }
}

// WithSessionID overrides the default session identifier.
func WithSessionID(id string) Option {
	return func(c *config) { c.sessionID = id }
}

// WithTimeout sets the root scope timeout.
func WithTimeout(d time.Duration) Option {
	return func(c *config) { c.timeout = d }
}

// WithBudget attaches a root budget controller using the harness clock.
func WithBudget(cfg budget.Config) Option {
	return func(c *config) { c.budgetCfg = &cfg }
}

// WithDurable enables a per-test durable FileStore rooted in t.TempDir().
func WithDurable() Option {
	return func(c *config) { c.durable = true }
}

// WithJournalDir enables a durable FileStore rooted at dir, allowing tests to
// simulate process restarts against the same on-disk journal.
func WithJournalDir(dir string) Option {
	return func(c *config) {
		c.durable = true
		c.journalDir = dir
	}
}

// WithPrincipal attaches a trusted principal and optional authority scope.
func WithPrincipal(p interfaces.Principal, a interfaces.AuthorityScope) Option {
	return func(c *config) {
		c.principal = p
		c.authority = a
	}
}

// Harness boots an isolated execution environment for testing agents and
// workflows with production-equivalent execution.Scope wiring, a controllable
// clock, recorded observation events, and captured fault reports.
type Harness struct {
	t        testing.TB
	clock    *Clock
	session  *session.MemoryStore
	journal  durable.Store
	budget   *budget.Controller
	observer *recorder
	reports  *errorRecorder
	scope    *execution.Scope
	ctx      context.Context
	cancel   context.CancelFunc
}

type errorRecorder struct {
	mu      sync.Mutex
	reports []execution.ErrorReport
}

func (r *errorRecorder) record(_ context.Context, rep execution.ErrorReport) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reports = append(r.reports, rep)
}

func (r *errorRecorder) snapshot() []execution.ErrorReport {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.reports)
}

type recorder struct {
	mu     sync.Mutex
	events []observe.Event
}

func (r *recorder) Observe(_ context.Context, ev observe.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, ev)
}

func (r *recorder) snapshot() []observe.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.events)
}

// New constructs an isolated Harness bound to t and registers cleanup via
// t.Cleanup.
func New(t testing.TB, opts ...Option) *Harness {
	t.Helper()

	cfg := config{
		runID:     "test-run",
		sessionID: "test-session",
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	clk := NewClock()
	memSession := session.NewMemoryStore()
	obs := &recorder{}
	reps := &errorRecorder{}

	var journal durable.Store
	if cfg.durable {
		dir := cfg.journalDir
		if dir == "" {
			dir = t.TempDir()
		}
		fs, err := durable.NewFileStore(dir, durable.WithFileStoreClock(clk))
		if err != nil {
			t.Fatalf("agenttest: 创建持久存储失败: %v", err)
		}
		journal = fs
	}

	var ctrl *budget.Controller
	if cfg.budgetCfg != nil {
		bcfg := *cfg.budgetCfg
		if bcfg.RootKey == "" {
			bcfg.RootKey = cfg.runID
		}
		if bcfg.Version == "" {
			bcfg.Version = "test-v1"
		}
		var err error
		if journal != nil {
			ctrl, err = budget.NewDurable(bcfg, journal, budget.WithClock(clk))
		} else {
			ctrl, err = budget.New(bcfg, budget.WithClock(clk))
		}
		if err != nil {
			t.Fatalf("agenttest: 创建预算控制器失败: %v", err)
		}
	}

	scope, err := execution.NewScope(execution.Config{
		RunID:     cfg.runID,
		SessionID: cfg.sessionID,
		Journal:   journal,
		Budget:    ctrl,
		Timeout:   cfg.timeout,
		Observer:  obs,
		Principal: cfg.principal,
		Authority: cfg.authority,
		Clock:     clk,
		Errors: execution.ErrorPolicy{
			Report: reps.record,
		},
	})
	if err != nil {
		t.Fatalf("agenttest: 创建 execution.Scope 失败: %v", err)
	}

	ctx, cancel, err := scope.Bind(t.Context())
	if err != nil {
		t.Fatalf("agenttest: 绑定 Scope 上下文失败: %v", err)
	}
	t.Cleanup(cancel)

	return &Harness{
		t:        t,
		clock:    clk,
		session:  memSession,
		journal:  journal,
		budget:   ctrl,
		observer: obs,
		reports:  reps,
		scope:    scope,
		ctx:      ctx,
		cancel:   cancel,
	}
}

// Context returns the Scope-bound context for invoking agents and workflows.
func (h *Harness) Context() context.Context { return h.ctx }

// Scope returns the underlying production execution.Scope.
func (h *Harness) Scope() *execution.Scope { return h.scope }

// Clock returns the test instance's controllable clock.
func (h *Harness) Clock() *Clock { return h.clock }

// Budget returns the configured budget controller, or nil if unset.
func (h *Harness) Budget() *budget.Controller { return h.budget }

// SessionStore returns the isolated in-memory session store.
func (h *Harness) SessionStore() *session.MemoryStore { return h.session }

// Journal returns the durable store when WithDurable was passed, or nil.
func (h *Harness) Journal() durable.Store { return h.journal }

// Travel advances the harness clock by d and returns h for chaining.
func (h *Harness) Travel(d time.Duration) *Harness {
	h.clock.Travel(d)
	return h
}

// Freeze stops the harness clock at its current time and returns h for chaining.
func (h *Harness) Freeze() *Harness {
	h.clock.Freeze()
	return h
}

// Events returns a copy of all recorded observation events.
func (h *Harness) Events() []observe.Event {
	return h.observer.snapshot()
}

// AssertEvent fails the test if no recorded event satisfies predicate.
func (h *Harness) AssertEvent(desc string, predicate func(observe.Event) bool) {
	h.t.Helper()
	events := h.Events()
	for _, ev := range events {
		if predicate(ev) {
			return
		}
	}
	h.t.Errorf("agenttest: 期望出现满足条件 %q 的观测事件，但未找到（已记录 %d 条事件）", desc, len(events))
}

// AssertEventType fails the test if no recorded event has the given Type.
func (h *Harness) AssertEventType(eventType string) {
	h.t.Helper()
	h.AssertEvent("type="+eventType, func(ev observe.Event) bool {
		return ev.Type == eventType
	})
}

// AssertNoEventType fails the test if any recorded event has the given Type.
func (h *Harness) AssertNoEventType(eventType string) {
	h.t.Helper()
	for _, ev := range h.Events() {
		if ev.Type == eventType {
			h.t.Errorf("agenttest: 期望不出现类型为 %q 的观测事件，但已记录", eventType)
			return
		}
	}
}

// Reported returns a copy of all system faults reported through execution.Report.
func (h *Harness) Reported() []execution.ErrorReport {
	return h.reports.snapshot()
}

// AssertNothingReported fails the test if any system fault was reported.
func (h *Harness) AssertNothingReported() {
	h.t.Helper()
	if reps := h.Reported(); len(reps) > 0 {
		h.t.Errorf("agenttest: 期望未上报任何系统故障，但实际收到 %d 条（首条: %v）", len(reps), reps[0].Err)
	}
}

// AssertReported fails the test unless a reported fault matches target via errors.Is.
func (h *Harness) AssertReported(target error) {
	h.t.Helper()
	for _, rep := range h.Reported() {
		if errors.Is(rep.Err, target) {
			return
		}
	}
	h.t.Errorf("agenttest: 期望上报匹配 %v 的系统故障，但未找到（共上报 %d 条）", target, len(h.Reported()))
}

// ConfigureSpec wires spec with the harness's Scope identity and in-memory
// SessionStore (when spec.Context.SessionLog is nil), failing t on error.
func (h *Harness) ConfigureSpec(spec builder.Spec, agentID string) builder.Spec {
	h.t.Helper()
	if spec.Context.SessionLog == nil {
		spec.Context.SessionLog = h.session
	}
	configured, err := execution.ConfigureSpec(spec, h.scope, agentID)
	if err != nil {
		h.t.Fatalf("agenttest: ConfigureSpec 失败: %v", err)
	}
	return configured
}

// BuildAgent configures and builds a ConfigurableAgent bound to this harness.
func (h *Harness) BuildAgent(spec builder.Spec, agentID string) *builder.ConfigurableAgent {
	h.t.Helper()
	configured := h.ConfigureSpec(spec, agentID)
	agent, err := builder.Build(h.ctx, configured)
	if err != nil {
		h.t.Fatalf("agenttest: builder.Build 失败: %v", err)
	}
	return agent
}

// NewDispatcher creates a tools.Registry, registers ts, and returns a snapshot
// tools.Dispatcher, failing t on any registration or configuration error.
func (h *Harness) NewDispatcher(cfg tools.DispatchConfig, ts ...interfaces.Tool) *tools.Dispatcher {
	h.t.Helper()
	reg := tools.NewRegistry()
	for _, tool := range ts {
		if err := reg.Register(tool); err != nil {
			h.t.Fatalf("agenttest: 注册工具失败: %v", err)
		}
	}
	disp, err := tools.NewDispatcher(reg, cfg)
	if err != nil {
		h.t.Fatalf("agenttest: 创建 Dispatcher 失败: %v", err)
	}
	return disp
}

// AssertReportedWhere fails the test unless a reported fault unwraps to type E
// and satisfies match (or any match when match is nil).
func AssertReportedWhere[E error](h *Harness, match func(E) bool) {
	h.t.Helper()
	for _, rep := range h.Reported() {
		var typed E
		if errors.As(rep.Err, &typed) && (match == nil || match(typed)) {
			return
		}
	}
	h.t.Errorf("agenttest: 期望上报满足条件的 %T 故障，但未找到（共上报 %d 条）", *new(E), len(h.Reported()))
}
