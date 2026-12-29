package tools

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/kart-io/goagent/codec/json"
	shared "github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/observe"
	"github.com/kart-io/goagent/core/state"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
)

// DefaultAuthorizationProvider returns the built-in conservative fallback
// authorization policy used whenever DispatchConfig.Authorization is nil:
//   - DangerHigh and DangerCritical (including unconfirmed Remote tools) -> AuthAsk
//   - empty, DangerLow, and DangerMedium -> AuthAllow
//   - unknown non-empty DangerLevel -> AuthDeny (fail-closed)
//
// Providing DispatchConfig.Authorization replaces this fallback wholesale.
// Taint approval for non-ReadOnly tools remains a kernel invariant regardless
// of the authorization provider's verdict.
func DefaultAuthorizationProvider() interfaces.AuthorizationProvider {
	return defaultAuthorizationProvider
}

var defaultAuthorizationProvider = interfaces.AuthorizationFunc(func(_ context.Context, req interfaces.AuthRequest) (interfaces.AuthResult, error) {
	switch req.Meta.Danger {
	case "", interfaces.DangerLow, interfaces.DangerMedium:
		return interfaces.AuthResult{
			Decision:      interfaces.AuthAllow,
			PolicyID:      shared.DefaultAuthorizationPolicyID,
			PolicyVersion: shared.DefaultAuthorizationPolicyVersion,
		}, nil
	case interfaces.DangerHigh, interfaces.DangerCritical:
		return interfaces.AuthResult{
			Decision:      interfaces.AuthAsk,
			Reason:        fmt.Sprintf("工具 %q 风险等级为 %s，默认授权策略要求审批", req.Tool, req.Meta.Danger),
			PolicyID:      shared.DefaultAuthorizationPolicyID,
			PolicyVersion: shared.DefaultAuthorizationPolicyVersion,
		}, nil
	default:
		return interfaces.AuthResult{
			Decision:      interfaces.AuthDeny,
			Reason:        fmt.Sprintf("工具 %q 风险等级 %q 未知，默认授权策略拒绝执行", req.Tool, req.Meta.Danger),
			PolicyID:      shared.DefaultAuthorizationPolicyID,
			PolicyVersion: shared.DefaultAuthorizationPolicyVersion,
		}, nil
	}
})

const (
	labelTrust     = "trust"
	labelTool      = "tool"
	labelSource    = "source"
	trustUntrusted = "untrusted"
)

// admission 是准入阶段的结论：rejected 非 nil 时不执行工具，否则执行 entry 与 input（替代调用时为目标工具）。
type admission struct {
	call           *Call
	entry          dispatchEntry
	input          interfaces.ToolInput
	rejected       *interfaces.ToolOutput
	substitutedFor string
	// pinned 是绑定注入时的单元，RequiresFreshState 工具执行前据此复核。
	pinned []state.StateCell
	// args 是进入管线前的参数编码。Call.Args 与执行参数共用同一个 map，钩子改写它会让执行偏离审批过的参数。
	args json.RawMessage
}

// checkArgs 拒绝管线钩子对调用参数的改写；改参数须经 PreSubstitute 重新校验与准入。
func (a *admission) checkArgs(operation string) error {
	now, err := json.Marshal(a.input.Args)
	if err != nil {
		return err
	}
	if string(now) != string(a.args) {
		return agentErrors.Newf(agentErrors.KindInternal, "tool %q: pipeline hook modified call arguments; use PreSubstitute to change them", a.entry.name)
	}
	return nil
}

func newAdmission(ctx context.Context, entry dispatchEntry, input interfaces.ToolInput, substitutedFor string) (*admission, error) {
	args, err := json.Marshal(input.Args)
	if err != nil {
		return nil, err
	}
	return &admission{call: newCall(ctx, entry, input), entry: entry, input: input, substitutedFor: substitutedFor, args: args}, nil
}

func newCall(ctx context.Context, entry dispatchEntry, input interfaces.ToolInput) *Call {
	return &Call{Tool: entry.name, CallID: input.CallID, ExecutionKey: input.ExecutionKey, CallerID: input.CallerID, SessionID: SessionIDFrom(ctx), Args: input.Args}
}

func (d *Dispatcher) admitCall(ctx, vctx context.Context, ms *state.MechanicalState, entry dispatchEntry, input interfaces.ToolInput, pinned []state.StateCell, asks []hookAsk, deadline *time.Time) (*admission, error) {
	completed, err := completedCall(vctx, input.CallID)
	if err != nil {
		return nil, err
	}
	if completed != nil {
		return nil, nil
	}
	if conflict := immutableConflict(ms, entry); conflict != "" {
		// 不可变单元已存在时执行前拒绝，交还模型；不必再走审批。
		return &admission{call: newCall(ctx, entry, input), entry: entry, input: input, rejected: Rejected(conflict, nil)}, nil
	}
	return d.admit(ctx, entry, input, pinned, asks, deadline)
}

// admit 执行管线的调用前钩子、审批与守卫；替代调用按目标工具重新校验、授权并经过准入，但不能再被替代。
// asks 是授权与污点检查要求的审批，与钩子的 Ask 合并为一次询问。pinned 是绑定注入的单元。
func (d *Dispatcher) admit(ctx context.Context, entry dispatchEntry, input interfaces.ToolInput, pinned []state.StateCell, asks []hookAsk, deadline *time.Time) (*admission, error) {
	p := d.config.Pipeline
	if p == nil {
		a := &admission{call: newCall(ctx, entry, input), entry: entry, input: input, pinned: pinned}
		if len(asks) > 0 {
			a.rejected = Rejected(entry.name+" requires approval but no approver is available", nil)
		}
		return a, nil
	}
	a, err := newAdmission(ctx, entry, input, "")
	if err != nil {
		return nil, err
	}
	a.pinned = pinned
	// 仅管线准入暂停原超时计时；替代目标的校验、授权仍消耗原调用的剩余额度。
	gate := func(a *admission, allowSubstitution bool, asks []hookAsk) (*interfaces.ToolOutput, *Substitution, error) {
		approval, err := approvalIntent(ctx, a.entry, a.input, a.pinned)
		if err != nil {
			return nil, nil, err
		}
		resume, err := pauseClock(deadline)
		if err != nil {
			return nil, nil, err
		}
		rejected, sub, err := p.gate(ctx, a.call, a.entry.metadata.ReadOnly, allowSubstitution, asks, approval)
		resume()
		return rejected, sub, err
	}
	rejected, sub, err := gate(a, true, asks)
	if err != nil {
		return nil, err
	}
	if sub == nil {
		a.rejected = rejected
		return a, a.checkArgs("admit")
	}
	target, ok := d.entries[sub.Tool]
	if !ok {
		return nil, fmt.Errorf("tool %q substitution %q: %w", entry.name, sub.Tool, ErrSubstituteUnknown)
	}
	if sub.Args == nil {
		return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "tool %q substitution %q requires object arguments", entry.name, sub.Tool)
	}
	input.Args = sub.Args
	vctx, cancel := withCallDeadline(ctx, *deadline)
	defer cancel()
	targetAsks, targetPinned, err := d.checkSubstitute(vctx, target, &input)
	if err != nil {
		return nil, fmt.Errorf("tool %q substitution %q: %w", entry.name, sub.Tool, err)
	}
	if a, err = newAdmission(ctx, target, input, entry.name); err != nil {
		return nil, err
	}
	a.pinned = targetPinned
	if a.rejected, _, err = gate(a, false, targetAsks); err != nil {
		return nil, err
	}
	return a, a.checkArgs("admit")
}

// checkSubstitute 对替代调用执行与模型调用相同的校验与授权。替代参数来自宿主钩子，不合法即中止。
func (d *Dispatcher) checkSubstitute(ctx context.Context, target dispatchEntry, input *interfaces.ToolInput) ([]hookAsk, []state.StateCell, error) {
	vctx := ctx
	if target.timeout > 0 {
		var cancel context.CancelFunc
		vctx, cancel = context.WithTimeout(ctx, target.timeout)
		defer cancel()
	}
	ms, err := boundState(vctx, target, input.CallID)
	if err != nil {
		return nil, nil, err
	}
	pinned, err := bindInputs(vctx, ms, target, input)
	if err != nil {
		return nil, nil, err
	}
	if err := target.resolved.Validate(input.Args); err != nil {
		return nil, nil, err
	}
	if custom, ok := unwrapToolAs[interfaces.ValidatableTool](target.tool); ok {
		if err := custom.Validate(vctx, input); err != nil {
			return nil, nil, err
		}
		if err := target.resolved.Validate(input.Args); err != nil {
			return nil, nil, err
		}
	}
	asks, err := d.authorize(vctx, target, input)
	return asks, pinned, err
}

// checkAuthorityScope 在内核层强制执行 ctx 上绑定的 AuthorityScope 硬边界
// （过期时间、工具黑白名单、风险等级上限），不受外部 Authorization 是否配置的影响。
func checkAuthorityScope(ctx context.Context, toolName string, meta interfaces.ToolMetadata) (bool, string) {
	scope, ok := interfaces.AuthorityScopeFrom(ctx)
	if !ok {
		return false, ""
	}
	if scope.ExpiresAtUnix > 0 && execscope.Now(ctx).Unix() >= scope.ExpiresAtUnix {
		return true, "授权作用域已过期"
	}
	if !scope.AllowsTool(toolName) {
		return true, fmt.Sprintf("授权作用域不允许调用工具 %q", toolName)
	}
	danger := meta.Danger
	if danger == "" && !meta.ReadOnly {
		// 设了风险上限时，未确认风险等级的非只读工具按高危裁决，防止漏登记工具绕过 MaxRiskLevel=low。
		danger = interfaces.DangerHigh
	}
	if !scope.AllowsDanger(danger) {
		return true, fmt.Sprintf("工具 %q 风险等级 %q 超出授权上限 %q", toolName, danger, scope.MaxRiskLevel)
	}
	return false, ""
}

// authorize 是 Layer 2：按调用参数裁决，拒绝中止调用。返回的 Ask 都不带 Grant，审批人不会看到"本会话允许"。
// 读过不可信来源后，非只读工具另有一个污点 Ask，授权提供方放行也不能取消它。
// 当 DispatchConfig.Authorization 未配置时，使用 DefaultAuthorizationProvider() 兜底；
// 策略 ID 与版本记录到当前观测生命周期事件及审批请求中（G-17、G-19）。
func (d *Dispatcher) authorize(ctx context.Context, entry dispatchEntry, input *interfaces.ToolInput) ([]hookAsk, error) {
	if denied, reason := checkAuthorityScope(ctx, entry.name, entry.metadata); denied {
		observe.SetPolicy(ctx, "authority_scope", "")
		return nil, authDenied(entry.name, "工具 %q 被授权作用域拒绝：%s", entry.name, reason)
	}
	var asks []hookAsk
	taint := runTaint(ctx)
	if len(taint) > 0 && !entry.metadata.ReadOnly {
		asks = append(asks, hookAsk{
			hook:     taintAsk,
			decision: PreDecision{Kind: PreAsk, Feedback: fmt.Sprintf("读取过不可信来源（%s）后调用非只读工具 %s", strings.Join(taint, "、"), entry.name)},
			policyID: "taint",
		})
	}
	res, err := d.decide(ctx, entry, input.Args, taint)
	if err != nil {
		return nil, err
	}
	observe.SetPolicy(ctx, res.PolicyID, res.PolicyVersion)
	switch res.Decision {
	case interfaces.AuthAsk:
		return append(asks, hookAsk{
			hook:          authorizationAsk,
			decision:      PreDecision{Kind: PreAsk, Feedback: res.Reason},
			policyID:      res.PolicyID,
			policyVersion: res.PolicyVersion,
		}), nil
	case interfaces.AuthDeny:
		e := authDenied(entry.name, "工具 %q 被授权策略拒绝：%s", entry.name, nonEmpty(res.Reason, "未给出原因"))
		return nil, e
	}
	return asks, nil
}

func (d *Dispatcher) effectiveAuthorization() interfaces.AuthorizationProvider {
	if d.config.Authorization != nil {
		return d.config.Authorization
	}
	return defaultAuthorizationProvider
}

// decide 向 DispatchConfig.Authorization（未配置时回退到 DefaultAuthorizationProvider）请求裁决，
// 失败一律关闭：出错与未知裁决返回 ACCESS_DENIED，panic 返回 PanicError，
// 成功时裁决必为 Allow、Ask 或 Deny 之一。Layer 1 与 Layer 2 共用它，保证同一提供方、同一请求形状。
func (d *Dispatcher) decide(ctx context.Context, entry dispatchEntry, args map[string]any, taint []string) (res interfaces.AuthResult, err error) {
	defer func() {
		if v := recover(); v != nil {
			res, err = interfaces.AuthResult{}, execscope.RecoverPanicError(ctx, "tools.Dispatcher", fmt.Sprintf("工具 %q 的授权回调", entry.name), v)
		}
	}()
	principal, _ := interfaces.PrincipalFrom(ctx)
	scope, _ := interfaces.AuthorityScopeFrom(ctx)
	res, err = d.effectiveAuthorization().AuthorizeTool(ctx, interfaces.AuthRequest{Principal: principal, Scope: scope, Tool: entry.name, Meta: entry.metadata, Args: args, TaintedBy: taint})
	if err != nil {
		return interfaces.AuthResult{}, agentErrors.Wrapf(err, agentErrors.KindPermissionDenied, "工具 %q 授权失败", entry.name)
	}
	switch res.Decision {
	case interfaces.AuthAllow, interfaces.AuthAsk, interfaces.AuthDeny:
		return res, nil
	}
	return interfaces.AuthResult{}, authDenied(entry.name, "工具 %q 的授权裁决无效：%q", entry.name, res.Decision)
}

func authDenied(tool, format string, args ...any) *agentErrors.Error {
	return agentErrors.Newf(agentErrors.KindPermissionDenied, format, args...)
}

// labelUntrusted 给不可信工具的结果（含业务拒绝与非成功结果）标上 trust=untrusted 与执行的工具名；
// 结果自带 trust=untrusted 时同样补上工具名。结果是工具所有，改在副本上。
// 准入/审批阶段由框架生成的拒绝结果由调用方跳过本函数，不产生污点。
func labelUntrusted(entry dispatchEntry, out *interfaces.ToolOutput) *interfaces.ToolOutput {
	if out == nil {
		return nil
	}
	if !entry.metadata.UntrustedOutput && out.Labels[labelTrust] != trustUntrusted {
		return out
	}
	copied := *out
	copied.Labels = maps.Clone(out.Labels)
	if copied.Labels == nil {
		copied.Labels = make(map[string]string, 2)
	}
	copied.Labels[labelTrust] = trustUntrusted
	copied.Labels[labelTool] = entry.name
	return &copied
}

// runTaint 返回 ctx 上绑定的 UnifiedState 与运行级污点上下文（图节点基线及本节点已记录污点）的并集。
func runTaint(ctx context.Context) []string {
	var stateTaint []string
	if u, ok := state.UnifiedStateFrom(ctx); ok {
		stateTaint = u.TaintedBy()
	}
	return execscope.MergeTaint(stateTaint, execscope.PublicTaint(execscope.CurrentTaint(ctx)))
}

// absorbTaint 把不可信结果的来源记入绑定的 UnifiedState。首次执行与日志回放都经过这里，恢复后污点不丢。
func absorbTaint(ctx context.Context, out *interfaces.ToolOutput) {
	absorbTaints(ctx, out, nil)
}

// absorbTaints 把结果标签与嵌套执行传播的污点集合一并记入当前 UnifiedState 与外层 TaintRecorder。
func absorbTaints(ctx context.Context, out *interfaces.ToolOutput, extra []string) {
	var labels []string
	if out != nil && out.Labels[labelTrust] == trustUntrusted {
		labels = append(labels, "tool:"+out.Labels[labelTool])
		if source := strings.TrimSpace(out.Labels[labelSource]); source != "" {
			labels = append(labels, "source:"+source)
		}
	}
	for _, label := range extra {
		if label = strings.TrimSpace(label); label != "" {
			labels = append(labels, label)
		}
	}
	if len(labels) == 0 {
		return
	}
	if u, ok := state.UnifiedStateFrom(ctx); ok {
		u.AddTaint(labels...)
	}
	execscope.RecordTaint(ctx, labels...)
}
