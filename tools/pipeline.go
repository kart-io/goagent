package tools

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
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
	Call   *Call
	Reason string
	// Grant, when non-nil, lets the approval UI offer "allow for this session"
	// and show Grant.Describe().
	Grant SessionGrant
}

// ApprovalResult is the approver's answer; Feedback is passed to the model on
// denial.
type ApprovalResult struct {
	Outcome  ApprovalOutcome
	Feedback string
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
	// for the answer asynchronously; the wait Info is persisted and must not
	// contain secrets or tool arguments.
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
	// encoded to non-empty JSON stay in memory. Renaming a hook invalidates its
	// grants. Store errors fail the call (fail closed), including a failure to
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

	grantsMu sync.Mutex // 串行协调授权映射的清理、新增和撤销
	grants   sync.Map   // SessionID -> *grantSet
	inflight sync.Map   // 审批合并键 -> *pendingApproval
}

// StopError reports that PreStop terminated the run.
type StopError struct {
	Tool   string
	Reason string
}

func (e *StopError) Error() string {
	return fmt.Sprintf("tool %q stopped the run: %s", e.Tool, e.Reason)
}

// grantSet 按提出 Ask 的钩子名分别记录授权，一个钩子的授权不会满足另一个钩子的 Ask。
type grantSet struct {
	mu     sync.Mutex
	grants []hookGrant
}

type hookGrant struct {
	hook      string
	grant     SessionGrant
	digest    string // 空表示 Grant 无法持久化
	subject   string
	tenant    string
	expiresAt time.Time
}

// storedGrant 是持久化的会话授权。恢复后不调用 Matches：只有钩子新提出的 Grant 摘要相同才放行。
type storedGrant struct {
	Hook      string    `json:"hook"`
	Digest    string    `json:"digest"`
	Describe  string    `json:"describe"`
	Subject   string    `json:"subject"`
	Tenant    string    `json:"tenant,omitempty"`
	ExpiresAt time.Time `json:"expires_at,omitzero"`
}

const grantStoreVersion = "goagent-grants-v1"

func grantStorageID(sessionID string) string { return "goagent/grants/" + sessionID }

// grantDigest 对 Grant 的类型、JSON 与描述取摘要；无法序列化或序列化后不含内容的 Grant 返回空串，只留在内存。
func grantDigest(g SessionGrant) string {
	data, err := json.Marshal(g)
	if err != nil || string(data) == "{}" || string(data) == "null" {
		return ""
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%T\x00%s\x00%s", g, data, g.Describe())))
	return hex.EncodeToString(sum[:])
}

func (g hookGrant) expired(now time.Time) bool {
	return !g.expiresAt.IsZero() && !now.Before(g.expiresAt)
}

func (g storedGrant) expired(now time.Time) bool {
	return !g.ExpiresAt.IsZero() && !now.Before(g.ExpiresAt)
}

// granted 报告每个提出 Ask 的钩子是否都已有本会话内匹配的授权：先查内存，再查 GrantStore 中同主体、同摘要的授权。
func (p *Pipeline) granted(ctx context.Context, call *Call, asks []hookAsk) (bool, error) {
	if call.SessionID == "" {
		return false, nil
	}
	grants := p.grantSnapshot(call.SessionID)
	now := execscope.Now(ctx)
	principal, ok := grantPrincipal(ctx)
	var stored []storedGrant
	loaded := false
	for _, a := range asks {
		if slices.ContainsFunc(grants, func(g hookGrant) bool {
			return !g.expired(now) && g.hook == a.hook && g.subject == principal.Subject && g.tenant == principal.TenantID && g.grant.Matches(call)
		}) {
			continue
		}
		digest := ""
		if a.decision.Grant != nil {
			digest = grantDigest(a.decision.Grant)
		}
		if !ok || digest == "" || p.GrantStore == nil {
			return false, nil
		}
		if !loaded {
			var err error
			if stored, err = p.loadGrants(ctx, call.SessionID); err != nil {
				return false, err
			}
			loaded = true
		}
		if !slices.ContainsFunc(stored, func(g storedGrant) bool {
			return !g.expired(now) && g.Hook == a.hook && g.Digest == digest && g.Subject == principal.Subject && g.Tenant == principal.TenantID
		}) {
			return false, nil
		}
	}
	return len(asks) > 0, nil
}

// grantPrincipal 返回可以持有持久授权的主体；没有主体时授权只留在内存。
func grantPrincipal(ctx context.Context) (interfaces.Principal, bool) {
	principal, ok := interfaces.PrincipalFrom(ctx)
	return principal, ok && principal.Subject != ""
}

func (p *Pipeline) loadGrants(ctx context.Context, sessionID string) ([]storedGrant, error) {
	snap, err := p.GrantStore.Load(ctx, grantStorageID(sessionID))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if snap.Version != grantStoreVersion {
		return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "unsupported grant record version %q", snap.Version)
	}
	var grants []storedGrant
	if err := json.Unmarshal(snap.Data, &grants); err != nil {
		return nil, err
	}
	return grants, nil
}

// updateGrants 在存储锁内读取、改写并保存会话的持久授权。
func (p *Pipeline) updateGrants(ctx context.Context, sessionID string, update func([]storedGrant) []storedGrant) (err error) {
	id := grantStorageID(sessionID)
	unlock, err := p.GrantStore.Lock(ctx, id)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, unlock()) }()
	grants, err := p.loadGrants(ctx, sessionID)
	if err != nil {
		return err
	}
	data, err := json.Marshal(update(grants))
	if err != nil {
		return err
	}
	return p.GrantStore.Save(ctx, id, &durable.Snapshot{Version: grantStoreVersion, RunID: id, Data: data})
}

// 调用宿主 Matches/Describe 前取得快照，避免持锁执行宿主回调。
func (p *Pipeline) grantSnapshot(sessionID string) []hookGrant {
	p.grantsMu.Lock()
	defer p.grantsMu.Unlock()
	v, ok := p.grants.Load(sessionID)
	if !ok {
		return nil
	}
	set := v.(*grantSet)
	set.mu.Lock()
	defer set.mu.Unlock()
	return slices.Clone(set.grants)
}

// addGrants 登记会话授权。按（钩子名, 摘要）幂等，先登记者为准、不延长有效期，回放的审批可以重复登记。
func (p *Pipeline) addGrants(ctx context.Context, sessionID string, asks []hookAsk) error {
	var expiresAt time.Time
	if p.GrantTTL > 0 {
		expiresAt = execscope.Now(ctx).Add(p.GrantTTL)
	}
	principal, ok := grantPrincipal(ctx)
	added := make([]hookGrant, len(asks))
	for i, a := range asks {
		added[i] = hookGrant{
			hook:      a.hook,
			grant:     a.decision.Grant,
			digest:    grantDigest(a.decision.Grant),
			subject:   principal.Subject,
			tenant:    principal.TenantID,
			expiresAt: expiresAt,
		}
	}
	if ok && p.GrantStore != nil {
		now := execscope.Now(ctx)
		if err := p.updateGrants(ctx, sessionID, func(grants []storedGrant) []storedGrant {
			grants = slices.DeleteFunc(grants, func(g storedGrant) bool { return g.expired(now) })
			for _, g := range added {
				if g.digest == "" || slices.ContainsFunc(grants, func(s storedGrant) bool {
					return s.Hook == g.hook && s.Digest == g.digest && s.Subject == principal.Subject && s.Tenant == principal.TenantID
				}) {
					continue
				}
				grants = append(grants, storedGrant{Hook: g.hook, Digest: g.digest, Describe: g.grant.Describe(), Subject: principal.Subject, Tenant: principal.TenantID, ExpiresAt: g.expiresAt})
			}
			return grants
		}); err != nil {
			return err
		}
	}
	p.addMemoryGrants(ctx, sessionID, added)
	return nil
}

func (p *Pipeline) addMemoryGrants(ctx context.Context, sessionID string, added []hookGrant) {
	p.grantsMu.Lock()
	defer p.grantsMu.Unlock()
	v, _ := p.grants.LoadOrStore(sessionID, &grantSet{})
	set := v.(*grantSet)
	set.mu.Lock()
	defer set.mu.Unlock()
	now := execscope.Now(ctx)
	for _, g := range added {
		if g.digest != "" && slices.ContainsFunc(set.grants, func(old hookGrant) bool {
			return !old.expired(now) && old.hook == g.hook && old.digest == g.digest && old.subject == g.subject && old.tenant == g.tenant
		}) {
			continue
		}
		set.grants = append(set.grants, g)
	}
}

// Grants returns descriptions of the unexpired session-level grants of the
// session, from memory and from GrantStore, for the host to display or check
// before revoking.
func (p *Pipeline) Grants(ctx context.Context, sessionID string) ([]string, error) {
	now := execscope.Now(ctx)
	var out []string
	seen := map[[2]string]bool{}
	for _, g := range p.grantSnapshot(sessionID) {
		if g.expired(now) {
			continue
		}
		if g.digest != "" {
			seen[[2]string{g.hook, g.digest}] = true
		}
		out = append(out, g.grant.Describe())
	}
	if p.GrantStore == nil {
		return out, nil
	}
	stored, err := p.loadGrants(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	for _, g := range stored {
		key := [2]string{g.Hook, g.Digest}
		if !g.expired(now) && !seen[key] {
			seen[key] = true
			out = append(out, g.Describe)
		}
	}
	return out, nil
}

// RevokeGrants clears all session-level grants of the session, in memory and
// in GrantStore. It overwrites the stored record without reading it, so it
// also clears a record that can no longer be decoded. A grant recorded
// concurrently with the revocation counts as recorded after it and survives.
func (p *Pipeline) RevokeGrants(ctx context.Context, sessionID string) (err error) {
	p.grantsMu.Lock()
	p.grants.Delete(sessionID)
	p.grantsMu.Unlock()
	if p.GrantStore == nil {
		return nil
	}
	id := grantStorageID(sessionID)
	if _, err := p.GrantStore.Load(ctx, id); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	// 不解析旧记录：版本不符或已损坏的记录也能被清除，否则该会话会一直报错。
	unlock, err := p.GrantStore.Lock(ctx, id)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, unlock()) }()
	return p.GrantStore.Save(ctx, id, &durable.Snapshot{Version: grantStoreVersion, RunID: id, Data: []byte("[]")})
}

// PruneGrants removes expired in-memory grants and empty session entries and
// returns the number of grant entries removed; GrantStore drops expired
// entries whenever it is written. It does not modify or cancel in-flight
// approvals; expired grants cannot allow calls even before they are pruned.
func (p *Pipeline) PruneGrants() int {
	p.grantsMu.Lock()
	defer p.grantsMu.Unlock()
	now := interfaces.SystemClock().Now()
	removed := 0
	p.grants.Range(func(key, value any) bool {
		set := value.(*grantSet)
		set.mu.Lock()
		before := len(set.grants)
		set.grants = slices.DeleteFunc(set.grants, func(g hookGrant) bool { return g.expired(now) })
		removed += before - len(set.grants)
		if len(set.grants) == 0 {
			p.grants.Delete(key)
		}
		set.mu.Unlock()
		return true
	})
	return removed
}

type pendingApproval struct {
	done   chan struct{}
	result ApprovalResult
	err    error
}

// approve 向审批人请求确认。同一会话中工具、参数与提出 Ask 的钩子（hooks）都相同的并发请求只询问一次；
// 没有会话 ID 时无法区分运行，不合并。
func (p *Pipeline) approve(ctx context.Context, req ApprovalRequest, hooks string) (ApprovalResult, error) {
	if p.Approver == nil {
		return ApprovalResult{Outcome: ApprovalUnavailable}, nil
	}
	if req.Call.SessionID == "" {
		return p.askApprover(ctx, req)
	}
	// encoding/json 按键排序，相同参数得到相同的合并键。
	args, err := json.Marshal(req.Call.Args)
	if err != nil {
		return ApprovalResult{}, err
	}
	key := req.Call.SessionID + "\x00" + req.Call.Tool + "\x00" + hooks + "\x00" + string(args)
	for {
		pending := &pendingApproval{done: make(chan struct{})}
		v, loaded := p.inflight.LoadOrStore(key, pending)
		if !loaded {
			return p.leadApproval(ctx, key, pending, req)
		}
		other := v.(*pendingApproval)
		select {
		case <-other.done:
			// 发起询问的调用自身 ctx 结束时，结果不是审批人的答复，仍在等待的调用重新发起询问；
			// 异步等待的续跑路径属于发起者的审批操作，跟随者也要自己发起等待。
			if (isContextError(other.err) || durable.Waits(other.err) != nil) && ctx.Err() == nil {
				continue
			}
			return other.result, other.err
		case <-ctx.Done():
			return ApprovalResult{}, ctx.Err()
		}
	}
}

func (p *Pipeline) leadApproval(ctx context.Context, key string, pending *pendingApproval, req ApprovalRequest) (ApprovalResult, error) {
	defer func() {
		p.inflight.Delete(key)
		close(pending.done)
	}()
	pending.result, pending.err = p.askApprover(ctx, req)
	return pending.result, pending.err
}

// askApprover 在 ApprovalTimeout 内等待答复（0 = 只受 ctx 约束）。审批人不响应 ctx 时也按时返回，迟到的答复被丢弃。
func (p *Pipeline) askApprover(ctx context.Context, req ApprovalRequest) (ApprovalResult, error) {
	var actx context.Context
	var cancel context.CancelFunc
	if p.ApprovalTimeout > 0 {
		actx, cancel = context.WithTimeout(ctx, p.ApprovalTimeout)
	} else {
		actx, cancel = context.WithCancel(ctx)
	}
	defer cancel()
	type answer struct {
		result ApprovalResult
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		res, err := callApprover(actx, p.Approver, req)
		answered <- answer{res, err}
	}()
	select {
	case a := <-answered:
		if actx.Err() == nil {
			return a.result, a.err
		}
	case <-actx.Done():
	}
	if err := ctx.Err(); err != nil {
		return ApprovalResult{}, err
	}
	return ApprovalResult{}, errApprovalTimeout
}

func isContextError(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func callApprover(ctx context.Context, a Approver, req ApprovalRequest) (res ApprovalResult, err error) {
	defer func() {
		if v := recover(); v != nil {
			err = agentErrors.NewPanicError(fmt.Sprintf("工具 %q 的审批回调", req.Call.Tool), v)
		}
	}()
	return a.Approve(ctx, req)
}

// authorizationAsk 是授权提供方给出的 Ask 所用的钩子名；HookSpec.Name 不能为空，不会与钩子重合。
const authorizationAsk = ""

// taintAsk 是污点检查给出的 Ask 所用的钩子名；HookSpec.Name 不能有首尾空白，不会与钩子重合。
const taintAsk = " taint"

// hookAsk 是名为 hook 的 PreHook 给出的 Ask。
type hookAsk struct {
	hook     string
	decision PreDecision
}

// gate 执行全部 PreHook 并聚合裁决，再执行 Guard。返回非 nil 的 out 表示调用不执行（拒绝），返回 sub 表示改为执行替代调用。
// extra 是授权提供方与污点检查的 Ask，与钩子的 Ask 合并询问。approval 是审批意图，非空时审批答复写入运行日志。
func (p *Pipeline) gate(ctx context.Context, call *Call, allowSubstitute bool, extra []hookAsk, approval json.RawMessage) (out *interfaces.ToolOutput, sub *Substitution, err error) {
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
		if out, err = p.ask(ctx, call, asks, approval); out != nil || err != nil {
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

// ask 把全部 Ask 合并为一次审批：每个钩子都已有匹配的会话授权时直接放行，否则询问审批人。
// 只有每个钩子都给出 Grant 时才提供"本会话允许"。返回 nil, nil 表示放行。
func (p *Pipeline) ask(ctx context.Context, call *Call, asks []hookAsk, approval json.RawMessage) (*interfaces.ToolOutput, error) {
	if ok, err := p.granted(ctx, call, asks); ok || err != nil {
		return nil, err
	}
	var reasons []string
	grants := make(combinedGrant, 0, len(asks))
	for _, a := range asks {
		if a.decision.Feedback != "" {
			reasons = append(reasons, a.decision.Feedback)
		}
		if a.decision.Grant != nil {
			grants = append(grants, a.decision.Grant)
		}
	}
	var grant SessionGrant
	switch {
	case len(grants) < len(asks):
	case len(grants) == 1:
		grant = grants[0]
	default:
		grant = grants
	}
	res, replayed, err := p.journaledApprove(ctx, call, asks, approval, ApprovalRequest{Call: call, Reason: strings.Join(reasons, "; "), Grant: grant})
	if err != nil {
		return nil, err
	}
	switch res.Outcome {
	case ApprovalAllowedSession:
		// 回放的答复不再登记，否则吊销后的恢复会复活授权并重置有效期；登记前崩溃只会让下次调用重新询问。
		if grant != nil && call.SessionID != "" && !replayed {
			return nil, p.addGrants(ctx, call.SessionID, asks)
		}
		return nil, nil
	case ApprovalAllowedOnce:
		return nil, nil
	case ApprovalUnavailable:
		return Rejected(call.Tool+" requires approval but no approver is available", nil), nil
	}
	msg := "the user denied " + call.Tool
	if res.Feedback != "" {
		msg += ": " + res.Feedback
	}
	return Rejected(msg, nil), nil
}

// approvalAttempts 是一次调用的审批操作的尝试上限；无人可答、超时、审批出错与取消各计一次。
// 用尽后审批返回 durable.OperationError，由宿主处理。属于操作身份，不可更改。
const approvalAttempts = 1000

// approvalSignal 是审批阶段内部的失败信号，不离开 Pipeline。不用 AgentError：它按 Code 匹配，
// 审批人返回同 Code 的错误会被误认为信号。
type approvalSignal string

func (s approvalSignal) Error() string { return string(s) }

// 无人可答与超时记为失败而非完成，恢复后重新询问；返回调用方前由 settleApproval 还原为结果。
const (
	errApprovalUnavailable approvalSignal = "no approver is available"
	errApprovalTimeout     approvalSignal = "not approved in time"
)

func settleApproval(res ApprovalResult, err error) (ApprovalResult, error) {
	switch signalOf(err) {
	case errApprovalUnavailable:
		return ApprovalResult{Outcome: ApprovalUnavailable}, nil
	case errApprovalTimeout:
		return ApprovalResult{Outcome: ApprovalRejected, Feedback: "not approved in time"}, nil
	}
	return res, err
}

// signalOf 在 err 只由一个审批信号构成时返回该信号；夹带其他错误（如日志写入失败）时返回空，让调用按错误失败。
func signalOf(err error) approvalSignal {
	for {
		switch e := err.(type) {
		case approvalSignal:
			return e
		case interface{ Unwrap() []error }:
			if errs := e.Unwrap(); len(errs) == 1 {
				err = errs[0]
				continue
			}
		}
		return ""
	}
}

// journaledApprove 在运行日志中记录审批答复：操作键绑定 CallID 与审批意图，同一调用恢复后回放答复，不再询问；
// 意图（参数、绑定单元、提出 Ask 的钩子、主体）变化时得到新的操作键，重新询问。审批人可在其中调用 durable.Await 异步等待。
// replayed 报告答复来自日志回放。
func (p *Pipeline) journaledApprove(ctx context.Context, call *Call, asks []hookAsk, approval json.RawMessage, req ApprovalRequest) (res ApprovalResult, replayed bool, err error) {
	hooks := make([]string, len(asks))
	for i, a := range asks {
		hooks[i] = a.hook
	}
	slices.Sort(hooks)
	mergeKey := strings.Join(hooks, "\x00")
	if p.Approver == nil || call.CallID == "" || len(approval) == 0 || !durable.HasJournal(ctx) {
		res, err = settleApproval(p.approve(ctx, req, mergeKey))
		return res, false, err
	}
	intent, err := json.Marshal(struct {
		Call  json.RawMessage
		Hooks []string
	}{approval, hooks})
	if err != nil {
		return ApprovalResult{}, false, err
	}
	sum := sha256.Sum256(intent)
	id := "approval/" + call.CallID + "/" + hex.EncodeToString(sum[:8])
	policy := durable.OperationPolicy{MaxAttempts: approvalAttempts, Resumable: true, RetryFailed: true, RetryInterrupted: true}
	rec, err := durable.Do(ctx, id, intent, policy, func(ctx context.Context) (json.RawMessage, error) {
		res, err := p.approve(ctx, req, mergeKey)
		if err != nil {
			return nil, err
		}
		if res.Outcome == ApprovalUnavailable {
			return nil, errApprovalUnavailable
		}
		return json.Marshal(res)
	})
	if err != nil {
		res, err = settleApproval(ApprovalResult{}, err)
		return res, false, err
	}
	if err := json.Unmarshal(rec.Value, &res); err != nil {
		return ApprovalResult{}, false, err
	}
	return res, rec.Replayed, nil
}

// combinedGrant 是多个钩子的 Grant 的组合，全部匹配才算匹配。
type combinedGrant []SessionGrant

func (g combinedGrant) Describe() string {
	parts := make([]string, len(g))
	for i, x := range g {
		parts[i] = x.Describe()
	}
	return strings.Join(parts, "；")
}

func (g combinedGrant) Matches(call *Call) bool {
	for _, x := range g {
		if !x.Matches(call) {
			return false
		}
	}
	return true
}

// around 按注册顺序由外到内包住 body。
func (p *Pipeline) around(ctx context.Context, call *Call, body func(context.Context) (*interfaces.ToolOutput, error)) (*interfaces.ToolOutput, error) {
	next := body
	for i := len(p.Around) - 1; i >= 0; i-- {
		wrap, inner := p.Around[i], next
		next = func(c context.Context) (out *interfaces.ToolOutput, err error) {
			defer func() {
				if v := recover(); v != nil {
					out, err = nil, agentErrors.NewPanicError(fmt.Sprintf("工具 %q 的执行包装", call.Tool), v)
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
			err = agentErrors.NewPanicError(fmt.Sprintf("工具 %q 的调用前钩子", call.Tool), v)
		}
	}()
	return hook(ctx, call)
}

func callGuard(ctx context.Context, guard Guard, call *Call) (reason string, err error) {
	defer func() {
		if v := recover(); v != nil {
			err = agentErrors.NewPanicError(fmt.Sprintf("工具 %q 的守卫", call.Tool), v)
		}
	}()
	return guard(ctx, call), nil
}

func callPost(ctx context.Context, hook PostHook, call *Call, out *interfaces.ToolOutput) (d PostDecision, err error) {
	defer func() {
		if v := recover(); v != nil {
			err = agentErrors.NewPanicError(fmt.Sprintf("工具 %q 的调用后钩子", call.Tool), v)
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

// sessionKey 承载 Pipeline 会话级授权使用的会话 ID。
type sessionKey struct{}

// WithSessionID declares the session that calls in ctx belong to; session-level
// approvals only apply within the same session. The Builder sets it via
// SessionID.
func WithSessionID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, sessionKey{}, id)
}

// SessionIDFrom returns the session ID set by WithSessionID or the bound
// execution Scope.
func SessionIDFrom(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if id, _ := ctx.Value(sessionKey{}).(string); id != "" {
		return id
	}
	if view, ok := execscope.Find[interface{ SessionID() string }](ctx); ok {
		return view.SessionID()
	}
	return ""
}
