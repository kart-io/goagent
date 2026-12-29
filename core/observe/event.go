// Package observe provides optional execution events and existing OTel context propagation.
// Events are observations, never business checkpoints or accounting evidence.
package observe

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/usage"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
)

// ComponentVersions records the component, prompt, model, policy, and skill
// versions active for an observed execution span.
type ComponentVersions struct {
	PromptVersion     string   `json:"prompt_version,omitempty"`
	ModelVersion      string   `json:"model_version,omitempty"`
	PolicyVersion     string   `json:"policy_version,omitempty"`
	ToolSchemaVersion string   `json:"tool_schema_version,omitempty"`
	SkillVersions     []string `json:"skill_versions,omitempty"`
}

func (v ComponentVersions) clone() ComponentVersions {
	v.SkillVersions = slices.Clone(v.SkillVersions)
	return v
}

// Event deliberately excludes raw inputs, outputs and provider error messages.
type Event struct {
	Agent                                       *usage.Invocation     `json:",omitzero"`
	Usage                                       *usage.ModelEvidence  `json:",omitzero"`
	Principal                                   *interfaces.Principal `json:",omitzero"`
	Versions                                    *ComponentVersions    `json:",omitzero"`
	RunID, OperationKey, VisitID, EventID, Type string
	SessionID                                   string `json:",omitzero"`
	WorkflowID                                  string `json:",omitzero"`
	CallID                                      string `json:",omitzero"`
	TraceID, SpanID, ParentSpanID               string
	Path, ErrorKind                             string
	IntentID, ApprovalID, OutcomeKey            string
	StateDeltaDigest                            string
	At                                          time.Time
	Duration                                    time.Duration
	Replayed                                    bool
	// Cached reports that the result came from a cache rather than a real call;
	// see MarkCached.
	Cached bool `json:",omitzero"`
	// HostConfirmed reports, on tool events, that a host MetadataOverride
	// supplied the tool's governance metadata instead of its self-declaration.
	// Events a tool emits itself do not carry it.
	HostConfirmed bool   `json:",omitzero"`
	PolicyID      string `json:",omitzero"`
	PolicyVersion string `json:",omitzero"`
	Dropped       uint64 `json:",omitzero"`
}

// Observer must support concurrent calls. Custom callbacks must return promptly.
type (
	Observer interface{ Observe(context.Context, Event) }
	// ObserverFunc adapts an ordinary function to Observer.
	ObserverFunc func(context.Context, Event)
	observerKey  struct{}
	tracerKey    struct{}
	scopeKey     struct{}
	pathKey      struct{}
	cachedKey    struct{}
	versionsKey  struct{}
	outcomeKey   struct{}
	scope        struct {
		id         string
		invocation string
		seq        atomic.Uint64
	}
)

// Observe calls f(ctx, e).
func (f ObserverFunc) Observe(ctx context.Context, e Event) {
	if f != nil {
		f(ctx, e)
	}
}

// WithVersions attaches active component versions to observation events.
func WithVersions(ctx context.Context, v ComponentVersions) context.Context {
	return context.WithValue(ctx, versionsKey{}, v.clone())
}

// WithOutcomeKey attaches the delayed business outcome correlation key to events.
func WithOutcomeKey(ctx context.Context, key string) context.Context {
	return context.WithValue(ctx, outcomeKey{}, key)
}

var noTracer = noop.NewTracerProvider().Tracer("goagent")

// WithObserver binds a host sink. Panics are isolated; blocking custom sinks are not.
// A nil o means unset, not disabled: events still go to the observer of the
// enclosing execution scope, if any.
func WithObserver(ctx context.Context, o Observer) context.Context {
	return context.WithValue(ctx, observerKey{}, o)
}

// WithTracer injects an existing tracer without configuring a global provider.
func WithTracer(ctx context.Context, t trace.Tracer) context.Context {
	return context.WithValue(ctx, tracerKey{}, t)
}

func observerFrom(ctx context.Context) Observer {
	if ctx == nil {
		return nil
	}
	if o, ok := ctx.Value(observerKey{}).(Observer); ok && o != nil {
		return o
	}
	if view, ok := execscope.Find[interface{ Observer() Observer }](ctx); ok {
		return view.Observer()
	}
	return nil
}

func tracerFrom(ctx context.Context) trace.Tracer {
	if ctx == nil {
		return nil
	}
	if t, ok := ctx.Value(tracerKey{}).(trace.Tracer); ok && t != nil {
		return t
	}
	if view, ok := execscope.Find[interface{ Tracer() trace.Tracer }](ctx); ok {
		return view.Tracer()
	}
	return nil
}

// TracerFromContext defaults to a noop tracer.
func TracerFromContext(ctx context.Context) trace.Tracer {
	if t := tracerFrom(ctx); t != nil {
		return t
	}
	return noTracer
}

// WithRunID retains business identity and creates a fresh invocation scope.
// EventID and VisitID are opaque, invocation-unique identities, not operation keys.
func WithRunID(ctx context.Context, id string) context.Context {
	if id == "" {
		id = uuid.NewString()
	}
	return context.WithValue(ctx, scopeKey{}, &scope{id: id, invocation: uuid.NewString()})
}

// Enabled reports whether a sink or tracer is configured.
func Enabled(ctx context.Context) bool {
	return observerFrom(ctx) != nil || tracerFrom(ctx) != nil
}

func send(ctx context.Context, e Event) {
	defer func() { _ = recover() }()
	if o := observerFrom(ctx); o != nil {
		o.Observe(ctx, cloneEvent(e))
	}
}

// cloneEvent isolates all mutable metadata pointers from sinks and producers.
func cloneEvent(e Event) Event {
	if e.Agent != nil {
		v := *e.Agent
		e.Agent = &v
	}
	if e.Usage != nil {
		v := *e.Usage
		e.Usage = &v
	}
	if e.Principal != nil {
		v := e.Principal.Clone()
		e.Principal = &v
	}
	if e.Versions != nil {
		v := e.Versions.clone()
		e.Versions = &v
	}
	return e
}

func enrichEventFromContext(ctx context.Context, e *Event) {
	if e.Principal == nil {
		if p, ok := interfaces.PrincipalFrom(ctx); ok && p.Valid() {
			e.Principal = &p
		}
	}
	if e.Versions == nil {
		if v, ok := ctx.Value(versionsKey{}).(ComponentVersions); ok {
			cv := v.clone()
			e.Versions = &cv
		}
	}
	if e.OutcomeKey == "" {
		if k, ok := ctx.Value(outcomeKey{}).(string); ok && k != "" {
			e.OutcomeKey = k
		}
	}
	if e.SessionID == "" {
		if sid := execscope.SessionID(ctx); sid != "" {
			e.SessionID = sid
		}
	}
	if e.WorkflowID == "" {
		if wid := WorkflowIDFromContext(ctx); wid != "" {
			e.WorkflowID = wid
		}
	}
}

// scopedPath 把 path 接在外层生命周期的路径之后；path 为空时即外层路径。
func scopedPath(ctx context.Context, path string) string {
	prefix, _ := ctx.Value(pathKey{}).(string)
	if prefix == "" || path == "" {
		return prefix + path
	}
	return prefix + "/" + path
}

// Emit delivers a standalone read-only event without creating a lifecycle span.
// Disabled observation performs no allocation. Delivery is best effort.
func Emit(ctx context.Context, e Event) {
	if !Enabled(ctx) {
		return
	}
	sc, _ := ctx.Value(scopeKey{}).(*scope)
	if sc == nil {
		in, _ := usage.FromContext(ctx)
		ctx = WithRunID(ctx, in.RunID)
		sc = ctx.Value(scopeKey{}).(*scope)
	}
	e.RunID = sc.id
	if in, ok := usage.FromContext(ctx); ok {
		e.Agent = &in
	}
	enrichEventFromContext(ctx, &e)
	e.Path = scopedPath(ctx, e.Path)
	if e.OperationKey == "" {
		e.OperationKey = durable.ExecutionKey(ctx)
	}
	id := sc.invocation + "/" + strconv.FormatUint(sc.seq.Add(1), 10)
	e.VisitID, e.EventID, e.At = id, id, execscope.Now(ctx)
	if current := trace.SpanContextFromContext(ctx); current.IsValid() {
		e.TraceID = current.TraceID().String()
		e.SpanID = current.SpanID().String()
	}
	send(ctx, e)
}

// Bounded ErrorKind categories and lifecycle event suffixes.
const (
	ErrorKindPanic     = "panic"
	ErrorKindCanceled  = "canceled"
	ErrorKindDeadline  = "deadline"
	ErrorKindWaiting   = "waiting"
	ErrorKindAttention = "attention"
	ErrorKindExecution = "execution"

	SuffixStart    = "_start"
	SuffixEnd      = "_end"
	SuffixReplayed = "_replayed"
	SuffixError    = "_error"
	SuffixWaiting  = "_waiting"
)

// ErrorKind returns a bounded category, never the original error text.
// For panics only the category is recorded; the panic value and call stack
// never enter the Event or span.
func ErrorKind(err error) string {
	var panicErr *agentErrors.PanicError
	switch {
	case err == nil:
		return ""
	case errors.As(err, &panicErr):
		return ErrorKindPanic
	case errors.Is(err, context.Canceled):
		return ErrorKindCanceled
	case errors.Is(err, context.DeadlineExceeded):
		return ErrorKindDeadline
	case errors.Is(err, durable.ErrApprovalRequired) || durable.Waits(err) != nil:
		return ErrorKindWaiting
	case errors.Is(err, durable.ErrOperationAttention):
		return ErrorKindAttention
	default:
		return ErrorKindExecution
	}
}
func disabledEnd(error, bool) {}

// MarkCached marks the most recently started lifecycle that ctx belongs to, so
// its end event carries Cached. It does nothing when observation is disabled.
func MarkCached(ctx context.Context) {
	if m, ok := ctx.Value(cachedKey{}).(*marks); ok {
		m.cached.Store(true)
	}
}

// SetIntentID records the intent of the most recently started lifecycle that
// ctx belongs to, so its end event carries IntentID. Callers set it once the
// intent is final, e.g. after approval may have rewritten tool arguments. It
// does nothing when observation is disabled.
func SetIntentID(ctx context.Context, id string) {
	if m, ok := ctx.Value(cachedKey{}).(*marks); ok {
		m.intent.Store(&id)
	}
}

// SetPolicy records the authorizing policy ID and version on the most recently
// started lifecycle that ctx belongs to, so its end event carries PolicyID and
// PolicyVersion. It does nothing when observation is disabled.
func SetPolicy(ctx context.Context, policyID, policyVersion string) {
	if m, ok := ctx.Value(cachedKey{}).(*marks); ok {
		if policyID != "" {
			m.policyID.Store(&policyID)
			// 切换策略 ID 时同步覆盖版本（含清空），防止残留先前策略的版本号。
			m.policyVersion.Store(&policyVersion)
		} else if policyVersion != "" {
			m.policyVersion.Store(&policyVersion)
		}
	}
}

// marks 承载生命周期开始后才确定、要写进结束事件的标注。
type marks struct {
	cached        atomic.Bool
	intent        atomic.Pointer[string]
	policyID      atomic.Pointer[string]
	policyVersion atomic.Pointer[string]
}

// Start propagates the actual OTel child context; end must be called exactly once.
func Start(ctx context.Context, e Event) (context.Context, func(error, bool)) {
	if !Enabled(ctx) {
		return ctx, disabledEnd
	}
	return startEnabled(ctx, e)
}

func startEnabled(ctx context.Context, e Event) (context.Context, func(error, bool)) {
	e = cloneEvent(e)
	if in, ok := usage.FromContext(ctx); ok {
		e.Agent = &in
	}
	enrichEventFromContext(ctx, &e)
	sc, _ := ctx.Value(scopeKey{}).(*scope)
	if sc == nil {
		in, _ := usage.FromContext(ctx)
		ctx = WithRunID(ctx, in.RunID)
		sc = ctx.Value(scopeKey{}).(*scope)
	}
	e.RunID = sc.id
	e.Path = scopedPath(ctx, e.Path)
	m := new(marks)
	ctx = context.WithValue(context.WithValue(ctx, pathKey{}, e.Path), cachedKey{}, m)
	if e.OperationKey == "" {
		e.OperationKey = durable.ExecutionKey(ctx)
	}
	n := sc.seq.Add(1)
	e.VisitID = sc.invocation + "/" + strconv.FormatUint(n, 10)
	e.At = execscope.Now(ctx)
	kind := e.Type
	parent := trace.SpanContextFromContext(ctx)
	attrs := []attribute.KeyValue{
		attribute.String("goagent.run_id", e.RunID),
		attribute.String("goagent.path", e.Path),
	}
	if e.SessionID != "" {
		attrs = append(attrs, attribute.String("goagent.session_id", e.SessionID))
	}
	if e.WorkflowID != "" {
		attrs = append(attrs, attribute.String("goagent.workflow_id", e.WorkflowID))
	}
	if e.CallID != "" {
		attrs = append(attrs, attribute.String("goagent.call_id", e.CallID))
	}
	spanOpts := []trace.SpanStartOption{trace.WithAttributes(attrs...)}
	if nextCtx, link, ok := consumeSpanLink(ctx); ok {
		ctx = nextCtx
		spanOpts = append(spanOpts, trace.WithLinks(link))
	}
	ctx, span := TracerFromContext(ctx).Start(ctx, kind, spanOpts...)
	current := span.SpanContext()
	if current.IsValid() {
		e.TraceID = current.TraceID().String()
		e.SpanID = current.SpanID().String()
	}
	// 未启用追踪时 Start 返回宿主自己的 span，它不是本事件的父级。
	if parent.IsValid() && parent.SpanID() != current.SpanID() {
		e.ParentSpanID = parent.SpanID().String()
	}
	e.Type = kind + SuffixStart
	e.EventID = sc.invocation + "/" + strconv.FormatUint(n, 10)
	send(ctx, e)
	var once sync.Once
	return ctx, func(err error, replayed bool) {
		once.Do(func() {
			endAt := execscope.Now(ctx)
			e.Duration = endAt.Sub(e.At)
			e.At = endAt
			e.ErrorKind = ErrorKind(err)
			e.Replayed = replayed
			e.Cached = m.cached.Load()
			if id := m.intent.Load(); id != nil {
				e.IntentID = *id
			}
			if id := m.policyID.Load(); id != nil {
				e.PolicyID = *id
			}
			if ver := m.policyVersion.Load(); ver != nil {
				e.PolicyVersion = *ver
			}
			e.Type = kind + SuffixEnd
			if replayed {
				e.Type = kind + SuffixReplayed
			}
			if err != nil {
				e.Type = kind + SuffixError
				if e.ErrorKind == ErrorKindWaiting {
					// 等待审批或输入是正常的控制流，span 不计为失败。
					e.Type = kind + SuffixWaiting
				} else {
					span.SetStatus(codes.Error, e.ErrorKind)
				}
			}
			e.EventID = sc.invocation + "/" + strconv.FormatUint(sc.seq.Add(1), 10)
			send(ctx, e)
			span.End()
		})
	}
}
