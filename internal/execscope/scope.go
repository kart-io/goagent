// Package execscope carries an immutable runtime view in context so lower
// layers can read host-supplied capabilities via minimal consumer interfaces
// without circular imports or context key proliferation.
package execscope

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
)

type key struct{}

// With binds an immutable runtime scope view into ctx.
func With(ctx context.Context, view any) context.Context {
	if ctx == nil || view == nil {
		return ctx
	}
	return context.WithValue(ctx, key{}, view)
}

// Find extracts the bound runtime view asserted to consumer interface T.
func Find[T any](ctx context.Context) (T, bool) {
	var zero T
	if ctx == nil {
		return zero, false
	}
	v, ok := ctx.Value(key{}).(T)
	return v, ok
}

// Clock returns the deterministic Clock bound in ctx, or interfaces.SystemClock
// when no scope or clock is present.
func Clock(ctx context.Context) interfaces.Clock {
	if c, ok := Find[interface{ Clock() interfaces.Clock }](ctx); ok {
		if clk := c.Clock(); clk != nil {
			return clk
		}
	}
	return interfaces.SystemClock()
}

// Now returns the current business/event time from ctx's deterministic clock.
// Do not use this for distributed lease expiration or monotonic wall deadlines.
func Now(ctx context.Context) time.Time {
	return Clock(ctx).Now()
}

// DispatchedToken is an internal-only token preventing external packages from
// forging DispatchedTool implementations.
type DispatchedToken struct{}

// DispatchedTool is implemented exclusively by tools.Dispatcher tool wrappers
// so builder can distinguish Dispatcher-managed tools (which reserve budget
// internally) from direct Spec.Tools without trusting public ToolMetadata.
type DispatchedTool interface {
	GoAgentDispatchedTool(DispatchedToken)
}

// TransparentWrapper marks wrappers whose Invoke always calls the wrapped tool,
// so governance of the inner tool still applies. A plain Unwrap does not prove
// that.
type TransparentWrapper interface {
	interfaces.Tool
	GoAgentTransparentUnwrap(DispatchedToken) interfaces.Tool
}

// IsDispatched reports whether tool is a DispatchedTool, looking only through
// TransparentWrapper layers.
func IsDispatched(tool interfaces.Tool) bool {
	for {
		w, ok := tool.(TransparentWrapper)
		if !ok {
			break
		}
		tool = w.GoAgentTransparentUnwrap(DispatchedToken{})
	}
	_, ok := tool.(DispatchedTool)
	return ok
}

type taintRecorderKey struct{}

// TaintRecorder collects taint labels emitted during one nested tool or agent
// execution without cross-talk between concurrent sibling calls.
type TaintRecorder struct {
	mu     sync.Mutex
	labels []string
	parent *TaintRecorder
	onNew  func()
}

// WithTaintRecorder attaches a fresh TaintRecorder to ctx, chaining to any
// outer recorder so grandchild taints propagate upward as well.
func WithTaintRecorder(ctx context.Context) (context.Context, *TaintRecorder) {
	parent, _ := ctx.Value(taintRecorderKey{}).(*TaintRecorder)
	r := &TaintRecorder{parent: parent}
	return context.WithValue(ctx, taintRecorderKey{}, r), r
}

// RecordTaint records untrusted source labels into every active TaintRecorder
// attached to ctx (innermost to outermost).
func RecordTaint(ctx context.Context, labels ...string) {
	r, _ := ctx.Value(taintRecorderKey{}).(*TaintRecorder)
	for ; r != nil; r = r.parent {
		r.add(labels...)
	}
}

// OnNew registers fn to run after a label not seen before is recorded, before
// RecordTaint returns. Calls may be concurrent.
func (r *TaintRecorder) OnNew(fn func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.onNew = fn
}

func (r *TaintRecorder) add(labels ...string) {
	if notify := r.merge(labels); notify != nil {
		notify()
	}
}

// merge 加入未记录过的标签；有新增时返回要在锁外调用的 onNew。
func (r *TaintRecorder) merge(labels []string) func() {
	r.mu.Lock()
	defer r.mu.Unlock()
	before := len(r.labels)
	for _, l := range labels {
		if l = strings.TrimSpace(l); l != "" && !slices.Contains(r.labels, l) {
			r.labels = append(r.labels, l)
		}
	}
	slices.Sort(r.labels)
	if len(r.labels) == before {
		return nil
	}
	return r.onNew
}

// Labels returns a sorted copy of the recorded taint labels, or nil when empty.
func (r *TaintRecorder) Labels() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.labels) == 0 {
		return nil
	}
	return slices.Clone(r.labels)
}

// internalTaintPrefix 开头的标签只在运行内部传递，不是不可信来源。
const internalTaintPrefix = "goagent/internal:"

// SharedMemoryTaint marks a run whose agent was granted a shared memory
// namespace. It travels with taint labels across graph steps, checkpoints and
// durable records so later agents keep the write restriction; PublicTaint
// removes it wherever taint leaves the runtime.
const SharedMemoryTaint = internalTaintPrefix + "shared-memory"

// PublicTaint returns labels without the runtime's internal markers, or nil
// when none remain.
func PublicTaint(labels []string) []string {
	var out []string
	for _, l := range labels {
		if !strings.HasPrefix(l, internalTaintPrefix) {
			out = append(out, l)
		}
	}
	return out
}

type inheritedTaintKey struct{}

// MergeTaint returns a sorted, deduplicated union of all non-empty taint labels.
func MergeTaint(sets ...[]string) []string {
	var out []string
	for _, set := range sets {
		for _, l := range set {
			if l = strings.TrimSpace(l); l != "" && !slices.Contains(out, l) {
				out = append(out, l)
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	slices.Sort(out)
	return out
}

// WithInheritedTaint attaches a read-only run-level taint baseline to ctx,
// unioning with any baseline already present on ctx.
func WithInheritedTaint(ctx context.Context, labels []string) context.Context {
	merged := MergeTaint(InheritedTaint(ctx), labels)
	if len(merged) == 0 {
		return ctx
	}
	return context.WithValue(ctx, inheritedTaintKey{}, merged)
}

// InheritedTaint returns a sorted copy of the read-only taint baseline bound to ctx.
func InheritedTaint(ctx context.Context) []string {
	if ctx == nil {
		return nil
	}
	labels, _ := ctx.Value(inheritedTaintKey{}).([]string)
	if len(labels) == 0 {
		return nil
	}
	return slices.Clone(labels)
}

// WithIsolatedTaintRecorder attaches a fresh TaintRecorder to ctx that does not
// automatically chain to any outer recorder. Used by graph nodes and parallel
// branches so sibling executions never cross-contaminate before merge/commit.
func WithIsolatedTaintRecorder(ctx context.Context) (context.Context, *TaintRecorder) {
	r := &TaintRecorder{}
	return context.WithValue(ctx, taintRecorderKey{}, r), r
}

// CurrentTaint returns the sorted union of the read-only taint baseline and the
// taint recorded in the active TaintRecorder and every recorder it chains to.
// An isolated recorder has no parent, so sibling nodes and branches stay invisible.
func CurrentTaint(ctx context.Context) []string {
	if ctx == nil {
		return nil
	}
	taint := InheritedTaint(ctx)
	r, _ := ctx.Value(taintRecorderKey{}).(*TaintRecorder)
	for ; r != nil; r = r.parent {
		taint = MergeTaint(taint, r.Labels())
	}
	return taint
}

// InputOriginUpstream is the value exported as session.InputOriginUpstream.
const InputOriginUpstream = "upstream"

type inputOriginKey struct{}

// inputOrigin 是绑定在 ctx 上的输入来源。graph 与 later 只由图执行器写入，供图内声明沿用来源的节点
// 与嵌套图使用，不改变 InputOrigin 的返回值；再次调用 WithInputOrigin 会清掉它们，显式声明优先。
type inputOrigin struct {
	origin string
	graph  string // 所在图的输入来源
	inStep bool   // graph 有效：ctx 属于图的某一步
	later  bool   // 该步不是首步，其输入经过前序节点
}

func inputOriginOf(ctx context.Context) inputOrigin {
	if ctx == nil {
		return inputOrigin{}
	}
	o, _ := ctx.Value(inputOriginKey{}).(inputOrigin)
	return o
}

// WithInputOrigin binds the origin of the turn input started under ctx.
func WithInputOrigin(ctx context.Context, origin string) context.Context {
	return context.WithValue(ctx, inputOriginKey{}, inputOrigin{origin: origin})
}

// GraphInputOrigin returns the origin of the input of a graph started under
// ctx: upstream when it runs inside a non-first step of another graph, that
// graph's own origin when it runs inside the first step.
func GraphInputOrigin(ctx context.Context) string {
	o := inputOriginOf(ctx)
	switch {
	case o.later:
		return InputOriginUpstream
	case o.inStep:
		return o.graph
	default:
		return o.origin
	}
}

// WithGraphStep marks ctx as a step of a graph whose own input has origin
// graph. InputOrigin(ctx) is unchanged.
func WithGraphStep(ctx context.Context, graph string, later bool) context.Context {
	return context.WithValue(ctx, inputOriginKey{}, inputOrigin{origin: InputOrigin(ctx), graph: graph, inStep: true, later: later})
}

// WithInheritedInputOrigin binds the input origin of the graph that ctx is a
// step of; outside a graph step it keeps the origin already bound.
func WithInheritedInputOrigin(ctx context.Context) context.Context {
	if o := inputOriginOf(ctx); o.inStep {
		return WithInputOrigin(ctx, o.graph)
	}
	return ctx
}

// InputOrigin returns the origin bound by WithInputOrigin, or "" when unbound.
func InputOrigin(ctx context.Context) string {
	return inputOriginOf(ctx).origin
}

type sessionIDKey struct{}

// sessionBinding 是 ctx 绑定的会话。parents 从最外层起列出委派方的会话，委派方没有会话时含空串。
type sessionBinding struct {
	id string
	// pending 表示 id 只是委派时生成的默认值，成员开始执行前可换成自己声明的会话。
	pending bool
	parents []string
}

func sessionOf(ctx context.Context) sessionBinding {
	if ctx == nil {
		return sessionBinding{}
	}
	b, _ := ctx.Value(sessionIDKey{}).(sessionBinding)
	return b
}

// WithSessionID binds the session ID to ctx so both lower layers (such as
// harness/env) and higher layers (tools.SessionIDFrom) observe the same session.
// The session is independent: it drops the delegating sessions of ctx.
func WithSessionID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, sessionIDKey{}, sessionBinding{id: id})
}

// WithDelegatedSession binds id as the default session of a delegated member
// and records the current session of ctx as its parent.
func WithDelegatedSession(ctx context.Context, id string) context.Context {
	parents := append(slices.Clone(sessionOf(ctx).parents), SessionID(ctx))
	return context.WithValue(ctx, sessionIDKey{}, sessionBinding{id: id, pending: true, parents: parents})
}

// SessionPending reports whether the session of ctx is still the default bound
// by WithDelegatedSession, which the member may replace with ClaimSession.
func SessionPending(ctx context.Context) bool { return sessionOf(ctx).pending }

// ClaimSession settles a pending session on id, keeping its parents. It returns
// ctx unchanged when the session is not pending.
func ClaimSession(ctx context.Context, id string) context.Context {
	b := sessionOf(ctx)
	if !b.pending {
		return ctx
	}
	return context.WithValue(ctx, sessionIDKey{}, sessionBinding{id: id, parents: b.parents})
}

// ParentSessions returns the sessions that delegated to the session of ctx,
// outermost first; an entry is "" when that caller had no session.
func ParentSessions(ctx context.Context) []string { return slices.Clone(sessionOf(ctx).parents) }

// RootSession returns the outermost delegating session of ctx, or its own
// session outside a delegation.
func RootSession(ctx context.Context) string {
	if parents := sessionOf(ctx).parents; len(parents) > 0 {
		return parents[0]
	}
	return SessionID(ctx)
}

// SessionID returns the session ID set by WithSessionID or the bound execution
// scope view, or "" when unbound.
func SessionID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if id := sessionOf(ctx).id; id != "" {
		return id
	}
	if view, ok := Find[interface{ SessionID() string }](ctx); ok {
		return view.SessionID()
	}
	return ""
}

type panicReporterKey struct{}

// PanicReporter observes recovered panics attached via core.WithPanicHook.
type PanicReporter func(ctx context.Context, component, operation string, value any, stack []byte)

// WithPanicReporter binds a panic reporter to ctx; nil clears any inherited reporter.
func WithPanicReporter(ctx context.Context, r PanicReporter) context.Context {
	return context.WithValue(ctx, panicReporterKey{}, r)
}

// ReportPanic notifies any PanicReporter bound to ctx with the recovered PanicError.
func ReportPanic(ctx context.Context, component, operation string, pe *agentErrors.PanicError) {
	if ctx == nil || pe == nil {
		return
	}
	if r, _ := ctx.Value(panicReporterKey{}).(PanicReporter); r != nil {
		r(ctx, component, operation, pe.Value, pe.Stack)
	}
}

// RecoverPanicError wraps recovered as *agentErrors.PanicError and reports it
// to any PanicHook bound on ctx. Must be called inside the defer recover site
// so the captured stack points at the panic origin.
func RecoverPanicError(ctx context.Context, component, operation string, recovered any) *agentErrors.PanicError {
	pe := agentErrors.NewPanicError(operation, recovered)
	ReportPanic(ctx, component, operation, pe)
	return pe
}
