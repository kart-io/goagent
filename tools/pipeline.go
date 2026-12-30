package tools

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/observe"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
)

// Call is one tool call handed to the pipeline stages. Args is read-only: the
// arguments have already been shown to the model and humans, so the pipeline
// does not rewrite them; to take a different approach, declare a replacement
// call with PreSubstitute.
type Call struct {
	Tool         string
	CallID       string
	ExecutionKey string
	CallerID     string
	SessionID    string
	Args         map[string]any
}

// PreKind is the verdict of the pre-call stage. The zero value is PreAllow.
type PreKind int

const (
	// PreAllow raises no objection; when every PreHook allows, the call
	// proceeds to Guard.
	PreAllow PreKind = iota
	// PreDeny does not execute the tool and returns Rejected(Feedback) to the
	// model for revision.
	PreDeny
	// PreAsk hands the call to the Approver for human confirmation.
	PreAsk
	// PreStop terminates the whole run and returns *StopError.
	PreStop
	// PreSubstitute executes the other tool declared by Substitute in place of
	// this call; the result metadata records the substitution.
	PreSubstitute
)

// PreDecision is the verdict of a PreHook.
type PreDecision struct {
	Kind PreKind
	// Feedback is passed to the model on Deny, shown to the approver on Ask,
	// and used as the termination reason on Stop.
	Feedback string
	// Grant is only used with Ask: when the approver chooses "allow for this
	// session", it allows subsequent matching calls in the same session. When
	// nil, or when the call has no session ID, no session-level approval is
	// offered and AllowedSession is treated as AllowedOnce.
	Grant SessionGrant
	// Substitute is only used with PreSubstitute.
	Substitute *Substitution
}

// Substitution declares a replacement call. The replacement is validated
// against the target tool's schema and goes through the full pipeline again,
// but cannot itself be substituted.
type Substitution struct {
	Tool string
	Args map[string]any
}

// SessionGrant is the scope of calls allowed by a session-level approval. It
// should be narrowed to the argument level where possible (such as a command
// prefix or path prefix) rather than the whole tool. Describe presents it to
// the approver in human-readable form.
//
// When Pipeline.GrantStore persists a grant, it is identified only by a digest
// of its type, the JSON encoding of its exported fields and Describe, so the
// whole scope must be encoded in exported fields. After a restart Matches is
// not called: a hook should propose only grants that match the current call.
type SessionGrant interface {
	Describe() string
	Matches(call *Call) bool
}

// PreHook hooks all run in order, and verdicts are aggregated as Stop > Deny >
// Substitute > Ask > Allow regardless of hook order: feedback from multiple
// Denys is merged and passed to the model; multiple Asks are merged into one
// approval; multiple Substitutes are an error. A returned error (or panic) is
// handled by the rule's FailurePolicy.
type PreHook func(ctx context.Context, call *Call) (PreDecision, error)

// PreRule is a PreHook with its declaration. Spec.Stage is StagePreTool.
// Spec.Mode applies to the hook's verdict: HookMonitor records the verdict in
// observe and allows the call; HookSoft turns a Deny into an Ask without a
// session grant. Spec.FailurePolicy applies when the hook fails: FailOpen
// allows the call, FailClosed rejects it, FailEscalate asks the Approver.
type PreRule struct {
	Spec HookSpec
	Hook PreHook
}

// Guard can only deny, never allow, and is meant for non-bypassable hard
// constraints; returning a non-empty string denies the call, which is passed
// to the model as Rejected. It runs after PreHook and approval, so even human
// approval cannot override it.
type Guard func(ctx context.Context, call *Call) (denyReason string)

// Around wraps tool execution (within the per-call timeout) and composes like
// an onion; it must call next or return a result itself.
type Around func(ctx context.Context, call *Call, next func(context.Context) (*interfaces.ToolOutput, error)) (*interfaces.ToolOutput, error)

// PostDecision is the verdict of a PostHook. A nil Replace accepts the result.
type PostDecision struct {
	Replace *interfaces.ToolOutput
	// AdditionalContext is appended to the result's AdditionalContext; the
	// Builder injects it as a user message after this batch of tool results.
	AdditionalContext []string
}

// PostHook hooks process successful results and Rejected results (including
// denied calls) in order, and may replace the result or append context. A
// returned error (or panic) aborts the run unless the rule is FailOpen.
type PostHook func(ctx context.Context, call *Call, out *interfaces.ToolOutput) (PostDecision, error)

// PostRule is a PostHook with its declaration. Spec.Stage is StagePostTool.
// The tool has already run, so FailClosed is not allowed; FailOpen keeps the
// result unchanged when the hook fails.
type PostRule struct {
	Spec HookSpec
	Hook PostHook
}

// ApprovalOutcome is the outcome of an approval. The zero value is
// ApprovalUnavailable: when no one can answer, the call is treated as denied.
type ApprovalOutcome int

const (
	ApprovalUnavailable ApprovalOutcome = iota
	ApprovalAllowedOnce
	ApprovalAllowedSession
	ApprovalRejected
	ApprovalCancelled
)

// ApprovalRequest is a call awaiting confirmation, passed to the Approver.
type ApprovalRequest struct {
	Call          *Call
	Reason        string
	PolicyID      string
	PolicyVersion string
	// Grant, when non-nil, lets the approval UI offer "allow for this session"
	// and show Grant.Describe().
	Grant SessionGrant
}

// ApprovalResult is the approver's answer; Feedback is passed to the model on
// denial. PolicyID and PolicyVersion record the authorizing policy provenance
// when the approval decision is journaled.
type ApprovalResult struct {
	Outcome       ApprovalOutcome
	Feedback      string
	PolicyID      string `json:",omitempty"`
	PolicyVersion string `json:",omitempty"`
}

// Approver is implemented by the host (command-line prompt, IM card, etc.).
// Returning an error aborts the run.
type Approver interface {
	Approve(ctx context.Context, req ApprovalRequest) (ApprovalResult, error)
}

// ApproverFunc adapts a function to an Approver.
type ApproverFunc func(ctx context.Context, req ApprovalRequest) (ApprovalResult, error)

// Approve implements Approver.
func (f ApproverFunc) Approve(ctx context.Context, req ApprovalRequest) (ApprovalResult, error) {
	return f(ctx, req)
}

// Pipeline is the pipeline the Dispatcher runs for each model-visible call:
// PreHook → approval → Guard → Around (including timeout) → tool → PostHook.
// Calls with invalid arguments do not enter the pipeline. The admission stages
// (PreHook, approval, Guard) run outside the operation journal: termination,
// cancellation and errors leave no record and consume no attempts; rejection
// results are journaled like execution results, and replayed completed calls
// do not pass through admission again. Approval answers are journaled per
// call: with a journal and a CallID, a recovered call replays the answer
// instead of asking again, while PreHooks and Guards rerun on every recovery
// and must be idempotent. Admission uses separately configurable
// admission slots, occupies no tool execution slot, and does not count toward
// DispatchConfig.Timeout; Around, the tool and PostHook run within the
// timeout. Hooks and the Approver must not modify Call.Args: the Dispatcher
// fails the call if they do. Use PreSubstitute to change arguments.
//
// Pre and Post rules run in HookSpec.Priority order (lowest first, ties in
// slice order). NewDispatcher validates them with BuildHookGraph and fixes the
// order; changing Pre or Post afterwards has no effect.
type Pipeline struct {
	Pre []PreRule
	// Approver answers Ask verdicts. With a journal and a CallID it runs inside
	// a resumable durable operation, so it may call durable.Await to wait
	// for the answer asynchronously; the wait Info is persisted and shown to
	// the approver, so it may carry the tool arguments under review but must
	// not contain secrets.
	Approver Approver
	// ApprovalTimeout bounds a single synchronous wait for approval; after it
	// expires, a late approval is still treated as denied. It does not bound an
	// asynchronous wait through durable.Await. 0 means no timeout, so the
	// wait ends only with the call's context; NewDispatcher rejects negative
	// values.
	ApprovalTimeout time.Duration
	// GrantTTL bounds the validity of new session grants from the time of
	// approval; zero or less means they never expire.
	GrantTTL time.Duration
	// GrantStore, when set, persists session grants of calls whose context
	// carries an interfaces.Principal with a Subject, keyed by session ID. A
	// persisted grant is recorded per HookSpec.Name with a digest of the
	// grant's type, JSON encoding and description; after a restart it allows a
	// call only when the same hook proposes a grant with the same digest for
	// the same principal, without calling Matches. Grants that cannot be
	// encoded to non-empty JSON, and grants of calls without a Subject, stay in
	// memory; every call that asks still reads the store, so any RevokeGrants
	// on the same tenant and session, from any instance, ends them. Renaming a
	// hook invalidates its grants. Store errors fail the call (fail closed), including a failure to
	// record a grant after the approver allowed it; with a journal the retried
	// call replays the answer without recording the grant, so later calls ask
	// again.
	// RevokeGrants overwrites a record that cannot be decoded. When nil, grants
	// live in memory only.
	GrantStore durable.Store
	Guards     []Guard
	Around     []Around
	Post       []PostRule

	prepared  sync.Once
	preRules  []PreRule
	postRules []PostRule
	specs     []HookSpec
	initErr   error

	grantsMu  sync.Mutex // 串行协调授权映射的清理、新增和撤销
	grants    sync.Map   // SessionID -> *grantSet
	revokeGen uint64     // 撤销代际，由 grantsMu 保护；不按会话分键以免随会话数增长，代价是并发撤销会让无关会话的内存登记被丢弃
	inflight  sync.Map   // 审批合并键 -> *pendingApproval
}

// StopError reports that PreStop terminated the run.
type StopError struct {
	Tool   string
	Reason string
}

// Error implements the error interface.
func (e *StopError) Error() string {
	return fmt.Sprintf("tool %q stopped the run: %s", e.Tool, e.Reason)
}

// ErrorKind implements errors.Kinded, classifying PreStop as a policy rejection.
func (*StopError) ErrorKind() agentErrors.Kind { return agentErrors.KindRejected }

// Retryable implements errors.RetryClassifier; a policy stop is never retried.
func (*StopError) Retryable() bool { return false }

// authorizationAsk 是授权提供方给出的 Ask 所用的钩子名；HookSpec.Name 不能为空，不会与钩子重合。
const authorizationAsk = ""

// taintAsk 是污点检查给出的 Ask 所用的钩子名；HookSpec.Name 不能有首尾空白，不会与钩子重合。
const taintAsk = " taint"

// hookAsk 是名为 hook 的 PreHook 给出的 Ask。
type hookAsk struct {
	hook          string
	decision      PreDecision
	policyID      string
	policyVersion string
}

// gate 执行全部 PreHook 并聚合裁决，再执行 Guard。返回非 nil 的 out 表示调用不执行（拒绝），返回 sub 表示改为执行替代调用。
// extra 是授权提供方与污点检查的 Ask，与钩子的 Ask 合并询问。approval 是审批意图，非空时审批答复写入运行日志。
func (p *Pipeline) gate(ctx context.Context, call *Call, readOnly, allowSubstitute bool, extra []hookAsk, approval json.RawMessage) (out *interfaces.ToolOutput, sub *Substitution, err error) {
	var (
		stop   *StopError
		denied []string
		subs   []*Substitution
	)
	asks := slices.Clone(extra)
	for _, rule := range p.preRules {
		d, err := callPre(ctx, rule.Hook, call)
		if err != nil {
			if d, err = preFailure(ctx, rule.Spec, call, err); err != nil {
				return nil, nil, err
			}
		}
		if _, ok := preKindNames[d.Kind]; ok {
			d = applyMode(ctx, rule.Spec, call, d)
		}
		switch d.Kind {
		case PreAllow:
		case PreDeny:
			denied = append(denied, nonEmpty(d.Feedback, call.Tool+" is denied by policy"))
		case PreStop:
			if stop == nil {
				stop = &StopError{Tool: call.Tool, Reason: d.Feedback}
			}
		case PreSubstitute:
			subs = append(subs, d.Substitute)
		case PreAsk:
			asks = append(asks, hookAsk{hook: rule.Spec.Name, decision: d})
		default:
			return nil, nil, agentErrors.Newf(agentErrors.KindInternal, "tool %q: unknown pre decision %d", call.Tool, d.Kind)
		}
	}
	switch {
	case stop != nil:
		return nil, nil, stop
	case len(denied) > 0:
		return Rejected(strings.Join(denied, "; "), nil), nil, nil
	case len(subs) > 0:
		if !allowSubstitute || len(subs) > 1 || subs[0] == nil {
			return nil, nil, agentErrors.Newf(agentErrors.KindInternal, "tool %q: invalid substitution", call.Tool)
		}
		return nil, subs[0], nil
	case len(asks) > 0:
		if out, err = p.ask(ctx, call, readOnly, asks, approval); out != nil || err != nil {
			return out, nil, err
		}
	}
	for _, guard := range p.Guards {
		reason, gerr := callGuard(ctx, guard, call)
		if gerr != nil {
			return nil, nil, gerr
		}
		if reason != "" {
			return Rejected(reason, nil), nil, nil
		}
	}
	return nil, nil, nil
}

// around 按注册顺序由外到内包住 body。
func (p *Pipeline) around(ctx context.Context, call *Call, body func(context.Context) (*interfaces.ToolOutput, error)) (*interfaces.ToolOutput, error) {
	next := body
	for i := len(p.Around) - 1; i >= 0; i-- {
		wrap, inner := p.Around[i], next
		next = func(c context.Context) (out *interfaces.ToolOutput, err error) {
			defer func() {
				if v := recover(); v != nil {
					out, err = nil, execscope.RecoverPanicError(c, "tools.Pipeline", fmt.Sprintf("工具 %q 的执行包装", call.Tool), v)
				}
			}()
			return wrap(c, call, inner)
		}
	}
	return next(ctx)
}

// post 依次执行 PostHook。
func (p *Pipeline) post(ctx context.Context, call *Call, out *interfaces.ToolOutput) (*interfaces.ToolOutput, error) {
	for _, rule := range p.postRules {
		d, err := callPost(ctx, rule.Hook, call, out)
		if err != nil {
			if rule.Spec.FailurePolicy != FailOpen || ctx.Err() != nil || isContextError(err) {
				return nil, err
			}
			emitHook(ctx, "hook_fail_open", rule.Spec, observe.ErrorKind(err))
			continue
		}
		if d.Replace != nil {
			out = d.Replace
		}
		if len(d.AdditionalContext) > 0 {
			copied := *out
			copied.AdditionalContext = append(append([]string(nil), out.AdditionalContext...), d.AdditionalContext...)
			out = &copied
		}
	}
	return out, nil
}

var preKindNames = map[PreKind]string{
	PreAllow:      "allow",
	PreDeny:       "deny",
	PreAsk:        "ask",
	PreStop:       "stop",
	PreSubstitute: "substitute",
}

// prepare 在首个 Dispatcher 创建时校验规则并按 Priority 固定执行顺序；共享同一 Pipeline 的 Dispatcher 复用结果。
func (p *Pipeline) prepare() error {
	p.prepared.Do(func() {
		pre, post := slices.Clone(p.Pre), slices.Clone(p.Post)
		var errs []error
		for i := range pre {
			pre[i].Spec, errs = withStage(pre[i].Spec, StagePreTool, pre[i].Hook == nil, errs)
		}
		for i := range post {
			post[i].Spec, errs = withStage(post[i].Spec, StagePostTool, post[i].Hook == nil, errs)
		}
		if len(errs) > 0 {
			p.initErr = errors.Join(errs...)
			return
		}
		slices.SortStableFunc(pre, func(a, b PreRule) int { return cmp.Compare(a.Spec.Priority, b.Spec.Priority) })
		slices.SortStableFunc(post, func(a, b PostRule) int { return cmp.Compare(a.Spec.Priority, b.Spec.Priority) })
		specs := make([]HookSpec, 0, len(pre)+len(post))
		for _, r := range pre {
			specs = append(specs, r.Spec)
		}
		for _, r := range post {
			specs = append(specs, r.Spec)
		}
		if _, p.initErr = BuildHookGraph(specs); p.initErr != nil {
			return
		}
		p.preRules, p.postRules, p.specs = pre, post, specs
	})
	return p.initErr
}

func withStage(spec HookSpec, stage HookStage, nilHook bool, errs []error) (HookSpec, []error) {
	if nilHook {
		errs = append(errs, hookSpecError("hook %q at stage %s is nil", spec.Name, stage))
	}
	spec, err := spec.WithStage(stage)
	if err != nil {
		errs = append(errs, err)
	}
	return spec, errs
}

// HookSpecs returns the declarations of the Pre and Post rules, with Stage
// filled in, as validated by NewDispatcher. It returns nil before the
// Pipeline has been given to NewDispatcher or when validation failed.
func (p *Pipeline) HookSpecs() []HookSpec {
	if p == nil {
		return nil
	}
	return slices.Clone(p.specs)
}

// preFailure 按失败策略把钩子自身的失败转为裁决；上下文已结束、取消类错误与未声明策略时原样返回错误。
func preFailure(ctx context.Context, spec HookSpec, call *Call, err error) (PreDecision, error) {
	if ctx.Err() != nil || isContextError(err) {
		return PreDecision{}, err
	}
	reason := fmt.Sprintf("policy hook %s failed", spec.Name)
	switch spec.FailurePolicy {
	case FailOpen:
		emitHook(ctx, "hook_fail_open", spec, observe.ErrorKind(err))
		return PreDecision{}, nil
	case FailClosed:
		emitHook(ctx, "hook_fail_closed", spec, observe.ErrorKind(err))
		return PreDecision{Kind: PreDeny, Feedback: call.Tool + " is denied: " + reason}, nil
	case FailEscalate:
		emitHook(ctx, "hook_escalate", spec, observe.ErrorKind(err))
		return PreDecision{Kind: PreAsk, Feedback: reason}, nil
	}
	return PreDecision{}, err
}

// applyMode 按灰度模式改写裁决：monitor 只记录不拦截，soft 把拒绝降为不带会话授权的审批。
func applyMode(ctx context.Context, spec HookSpec, call *Call, d PreDecision) PreDecision {
	switch spec.Mode {
	case HookMonitor:
		emitHook(ctx, "hook_monitor", spec, preKindNames[d.Kind])
		return PreDecision{}
	case HookSoft:
		if d.Kind == PreDeny {
			emitHook(ctx, "hook_soft", spec, preKindNames[d.Kind])
			return PreDecision{Kind: PreAsk, Feedback: d.Feedback}
		}
	}
	return d
}

// emitHook 记录钩子裁决或失败；Path 为钩子名（工具名已由工具事件的路径前缀给出），ErrorKind 为裁决名或错误类别。
func emitHook(ctx context.Context, typ string, spec HookSpec, kind string) {
	observe.Emit(ctx, observe.Event{Type: typ, Path: spec.Name, ErrorKind: kind})
}

func callPre(ctx context.Context, hook PreHook, call *Call) (d PreDecision, err error) {
	defer func() {
		if v := recover(); v != nil {
			err = execscope.RecoverPanicError(ctx, "tools.Pipeline", fmt.Sprintf("工具 %q 的调用前钩子", call.Tool), v)
		}
	}()
	return hook(ctx, call)
}

func callGuard(ctx context.Context, guard Guard, call *Call) (reason string, err error) {
	defer func() {
		if v := recover(); v != nil {
			err = execscope.RecoverPanicError(ctx, "tools.Pipeline", fmt.Sprintf("工具 %q 的守卫", call.Tool), v)
		}
	}()
	return guard(ctx, call), nil
}

func callPost(ctx context.Context, hook PostHook, call *Call, out *interfaces.ToolOutput) (d PostDecision, err error) {
	defer func() {
		if v := recover(); v != nil {
			err = execscope.RecoverPanicError(ctx, "tools.Pipeline", fmt.Sprintf("工具 %q 的调用后钩子", call.Tool), v)
		}
	}()
	return hook(ctx, call, out)
}

func nonEmpty(s, fallback string) string {
	if s != "" {
		return s
	}
	return fallback
}

// WithSessionID declares the session that calls in ctx belong to; session-level
// approvals only apply within the same session. The Builder sets it via
// SessionID.
func WithSessionID(ctx context.Context, id string) context.Context {
	return execscope.WithSessionID(ctx, id)
}

// SessionIDFrom returns the session ID set by WithSessionID or the bound
// execution Scope.
func SessionIDFrom(ctx context.Context) string {
	return execscope.SessionID(ctx)
}
