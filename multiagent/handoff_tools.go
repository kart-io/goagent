package multiagent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/codec/json"
	shared "github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/session"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
	"github.com/kart-io/goagent/tools"
)

// Member describes one isolated subagent exposed via HandoffTools.
// Version must be bumped whenever the member's behavior, prompts, or tools change.
type Member struct {
	Name, Description, Version string
	Factory                    AgentFactory
	// IsolationPolicy is applied on every invocation; its RoleScope is also
	// intersected with HandoffPacket.DelegatedScope (C5).
	IsolationPolicy
	// CanHandoffTo lists downstream roles this member is permitted to hand off to.
	// Every entry must name a member passed to the same HandoffTools call. Nil
	// leaves the member unrestricted; a non-nil empty slice forbids every handoff.
	CanHandoffTo    []string
	Resumable       bool
	MaxAttempts     int           // 见 tools.RunnableToolConfig.MaxAttempts：0 = 默认 3 次，1 = 中断后不重入
	Timeout         time.Duration // 0 继承 Dispatcher 默认；< 0 构造报错
	ConcurrentCalls bool          // 见 tools.RunnableToolConfig.ConcurrentCalls：成员无副作用时才声明，默认同轮串行
}

const handoffArgsSchema = `{"type":"object","properties":{"handoff_id":{"type":"string"},"goal":{"type":"object","properties":{"goal_id":{"type":"string"},"objective":{"type":"string"},"non_goals":{"type":"array","items":{"type":"string"}},"hard_constraints":{"type":"array","items":{"type":"string"}},"acceptance_criteria":{"type":"array","items":{"type":"string"}},"created_at":{"type":"string"}},"required":["objective"]},"artifacts":{"type":"array","items":{"type":"object"}},"decisions":{"type":"array","items":{"type":"object"}},"rejected_paths":{"type":"array","items":{"type":"string"}},"open_questions":{"type":"array","items":{"type":"string"}},"delegated_scope":{"type":"object","description":"进一步收窄成员权限，不能放宽","properties":{"allowed_tools":{"type":"array","items":{"type":"string"}},"denied_tools":{"type":"array","items":{"type":"string"}},"resource_scopes":{"type":"object","additionalProperties":{"type":"string"}},"max_risk_level":{"type":"string","enum":["low","medium","high","critical"]},"expires_at_unix":{"type":"integer"}}},"acceptance_checks":{"type":"array","items":{"type":"string"}},"next_required":{"type":"array","items":{"type":"string"}}},"required":["goal"],"additionalProperties":false}`

// HandoffTools wraps each member as a model-callable tool accepting a
// structured HandoffPacket (C4). Each invocation opens a fresh isolated member
// session (C5): parent conversation history is never inherited, authority is
// narrowed to ParentScope ∩ Member.RoleScope ∩ DelegatedScope with DelegationChain
// appended, and temporary grants/environment handles are revoked on exit or failure.
//
// Each call binds its own default session ID, derived from the execution key in
// a durable call and random otherwise. A session declared by the member
// (Identity.SessionID or its own execution.Scope) or bound in IsolateEnv with
// tools.WithSessionID takes precedence. The session log, tool grants, tool cache
// and events of the member therefore belong to that session, not the caller's.
// The host removes member session logs it no longer needs.
//
// It returns KindInvalidConfig when a CanHandoffTo entry names no member of the set.
//
// The caller role and visited chain are derived from the context chain built by
// nested HandoffTools calls, never from model arguments: the schema rejects
// from_role, visited and max_hops. A delegated_scope field outside
// interfaces.AuthorityScope is an argument error. A top-level call has no caller, so
// CanHandoffTo does not restrict the supervising model; nested calls enforce
// the caller's CanHandoffTo and escalate any repeated member, which bounds
// handoff depth by the number of members. The chain is scoped to one
// HandoffTools set.
//
// On success the tool result is {"output": text}. When the member run fails,
// the call returns {"output": null, "failure": FailureArtifact} so the caller
// can choose another member or escalate; its message is errors.PublicMessage
// of the member's error, never err.Error(). Infrastructure/wait/budget errors
// are propagated as Go errors, including durable.ErrOperationIntentChanged and
// durable.ErrWaitNotResumable: both need a host fix, and another attempt by the
// model could repeat effects the member has already committed. So are
// durable.ErrReplayOnly and tools.ErrDispatcherReentry, which no other member
// can resolve. A member run that
// fails with ErrHandoffEscalated is propagated too, through every outer member.
func HandoffTools(members ...Member) ([]interfaces.Tool, error) {
	if len(members) == 0 {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "%s: %s: %s", "multiagent", "members", "HandoffTools 需要至少一个成员")
	}
	seen := map[string]bool{}
	canHandoff := map[string][]string{}
	// 链按工具集隔离：成员名只在本集合内有意义，嵌套的另一套 HandoffTools 从顶层起算。
	chainKey := &handoffChainKey{}
	for _, m := range members {
		// 非 nil 空切片（[]string{}）显式表示禁止所有下游交接（Fail-Closed），与 nil（未配置策略）区分。
		if m.CanHandoffTo != nil {
			canHandoff[m.Name] = slices.Clone(m.CanHandoffTo)
		}
	}
	out := make([]interfaces.Tool, 0, len(members))
	for _, m := range members {
		switch {
		case m.Name == "" || m.Description == "" || m.Version == "" || m.Factory == nil:
			return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "成员 %q 需要 Name、Description、Version 与 Factory", m.Name)
		case seen[m.Name]:
			return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "成员名 %q 重复", m.Name)
		case m.Timeout < 0:
			return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "成员 %q 的 Timeout 不能为负", m.Name)
		}
		seen[m.Name] = true
		memberCopy := m
		memberCopy.RoleScope = m.RoleScope.Clone()
		memberCopy.CanHandoffTo = slices.Clone(m.CanHandoffTo)
		tool, err := tools.NewRunnableToolFactory(handoffOutcomeFactory(memberCopy, canHandoff, chainKey), tools.RunnableToolConfig[HandoffPacket, memberOutcome]{
			Name: m.Name, Description: m.Description, ArgsSchema: handoffArgsSchema, Version: m.Version,
			Decode: func(args map[string]any) (HandoffPacket, error) {
				return decodeHandoffPacket(memberCopy.Name, args)
			},
			Encode:        encodeOutcome,
			ModelInvoking: true, Resumable: m.Resumable, MaxAttempts: m.MaxAttempts, Timeout: m.Timeout, ConcurrentCalls: m.ConcurrentCalls,
		})
		if err != nil {
			return nil, fmt.Errorf("成员 %q: %w", m.Name, err)
		}
		out = append(out, tool)
	}
	for _, m := range members {
		for _, to := range m.CanHandoffTo {
			if !seen[to] {
				return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "成员 %q 的 CanHandoffTo 含未知成员 %q", m.Name, to)
			}
		}
	}
	return out, nil
}

// delegatedScopeFields 是 delegated_scope 接受的字段，与 handoffArgsSchema 及 interfaces.AuthorityScope 的 JSON 字段一致。
var delegatedScopeFields = []string{"allowed_tools", "denied_tools", "resource_scopes", "max_risk_level", "expires_at_unix"}

func decodeHandoffPacket(targetRole string, args map[string]any) (HandoffPacket, error) {
	// 忽略写错的字段等于不收窄权限。在这里而不在 schema 中拒绝：这里的错误能告诉模型可用字段。
	if scope, ok := args["delegated_scope"].(map[string]any); ok {
		for _, field := range slices.Sorted(maps.Keys(scope)) {
			if !slices.Contains(delegatedScopeFields, field) {
				return HandoffPacket{}, &tools.ArgumentError{Message: fmt.Sprintf("delegated_scope 不支持字段 %q，可用字段：%s", field, strings.Join(delegatedScopeFields, ", "))}
			}
		}
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return HandoffPacket{}, &tools.ArgumentError{Message: "无法编码交接参数"}
	}
	var pkt HandoffPacket
	if err := json.Unmarshal(raw, &pkt); err != nil {
		return HandoffPacket{}, &tools.ArgumentError{Message: "交接参数格式无效: " + err.Error()}
	}
	if pkt.Goal.Objective == "" {
		return HandoffPacket{}, &tools.ArgumentError{Message: "goal.objective 不能为空"}
	}
	pkt.ToRole = targetRole
	if pkt.Status == "" {
		pkt.Status = HandoffPending
	}
	return pkt, nil
}

// memberOutcome 是成员一次运行的结果：成功时 Output 非 nil，失败时 Failure 非 nil。
type memberOutcome struct {
	Output  *builder.AgentOutput
	Failure *core.FailureArtifact
}

// propagatedSentinels 列出成员失败时仍须上抛、不能交给模型处理的信号。
var propagatedSentinels = []error{
	durable.ErrOperationAttention,
	durable.ErrOperationIntentChanged,
	durable.ErrWaitNotResumable,
	durable.ErrApprovalRequired,
	durable.ErrJournalUnavailable,
	durable.ErrLockUnavailable,
	durable.ErrLeaseLost,
	durable.ErrScopeRemoved,
	builder.ErrAgentWaiting,
	tools.ErrToolWorkflowWaiting,
	durable.ErrReplayOnly,      // 换成员重试也没有可重放的记录
	tools.ErrDispatcherReentry, // 接线错误，须由宿主改配置
	ErrHandoffEscalated,        // 回环须交给人或上级处理，转成失败后模型会当作可重试的限流
}

func propagates(ctx context.Context, err error) bool {
	var panicErr *agentErrors.PanicError
	var stopErr *tools.StopError
	if ctx.Err() != nil || durable.Waits(err) != nil || errors.As(err, &panicErr) || errors.As(err, &stopErr) || budget.IsBudgetStop(err) {
		return true
	}
	for _, sentinel := range propagatedSentinels {
		if errors.Is(err, sentinel) {
			return true
		}
	}
	return false
}

func handoffOutcomeFactory(member Member, canHandoff map[string][]string, chainKey *handoffChainKey) func(context.Context) (tools.OwnedRunnable[HandoffPacket, memberOutcome], error) {
	return func(ctx context.Context) (tools.OwnedRunnable[HandoffPacket, memberOutcome], error) {
		return tools.OwnedRunnable[HandoffPacket, memberOutcome]{
			Runnable: core.NewRunnableFunc(func(callCtx context.Context, pkt HandoffPacket) (out memberOutcome, err error) {
				// 调用方角色与已访问链只取自上下文：模型参数可被伪造，不能作为交接策略的依据。
				visited := handoffChainFrom(callCtx, chainKey)
				pkt.FromRole, pkt.Visited, pkt.MaxHops = "", visited, 0
				if n := len(visited); n > 0 {
					pkt.FromRole = visited[n-1]
					if allowed, hasPolicy := canHandoff[pkt.FromRole]; hasPolicy && !slices.Contains(allowed, member.Name) {
						return memberOutcome{}, fmt.Errorf("%w: %s -> %s", ErrHandoffDenied, pkt.FromRole, member.Name)
					}
				}
				if slices.Contains(visited, member.Name) {
					return memberOutcome{}, fmt.Errorf("%w: handoff cycle detected for %s", ErrHandoffEscalated, member.Name)
				}
				childCtx, cleanup, isoErr := IsolateMember(withOwnSession(callCtx, "handoff-", member.Name), member.Name, member.IsolationPolicy, pkt.DelegatedScope)
				if isoErr != nil {
					return memberOutcome{}, isoErr
				}
				childCtx = context.WithValue(childCtx, chainKey, append(slices.Clone(visited), member.Name))
				defer func() {
					err = errors.Join(err, cleanup(callCtx))
				}()
				owned, ferr := member.Factory(childCtx)
				if owned.Close != nil {
					defer func() {
						cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(childCtx), shared.DefaultSessionCleanupTimeout)
						defer cancel()
						err = errors.Join(err, owned.Close(cleanCtx))
					}()
				}
				if ferr != nil {
					return memberOutcome{}, ferr
				}
				if isNil(owned.Runnable) {
					return memberOutcome{}, agentErrors.Newf(agentErrors.KindInvalidConfig, "%s: %s: %s", "multiagent", "session_factory", "会话需要 Runnable")
				}
				agentOut, runErr := owned.Runnable.Invoke(session.WithInputOrigin(childCtx, session.InputOriginUpstream), pkt)
				switch {
				case runErr == nil:
					if agentOut == nil {
						return memberOutcome{}, agentErrors.New(agentErrors.KindInternal, "成员 Agent 没有返回输出")
					}
					return memberOutcome{Output: agentOut}, nil
				case propagates(childCtx, runErr):
					return memberOutcome{}, runErr
				}
				failure := core.NewFailureArtifact(member.Name, runErr, max(1, durable.OperationAttempt(childCtx)))
				return memberOutcome{Failure: &failure}, nil
			}),
			Close: func(context.Context) error { return nil },
		}, nil
	}
}

// withOwnSession 为一次委派或节点访问绑定独立的默认会话，会话 ID 以 prefix 开头。
// 持久调用由执行键与名称算出，重试与恢复后不变；其余每次新建。
func withOwnSession(ctx context.Context, prefix, name string) context.Context {
	id := uuid.NewString()
	if durable.HasJournal(ctx) {
		sum := sha256.Sum256([]byte(durable.ExecutionKey(ctx) + "\x00" + name))
		id = hex.EncodeToString(sum[:16])
	}
	return execscope.WithDelegatedSession(ctx, prefix+id)
}

// handoffChainKey 非零大小，保证每个工具集取到不同的指针。
type handoffChainKey struct{ _ byte }

// handoffChainFrom 返回经 HandoffTools 进入当前上下文的成员链，顶层调用为空。
func handoffChainFrom(ctx context.Context, key *handoffChainKey) []string {
	chain, _ := ctx.Value(key).([]string)
	return slices.Clone(chain)
}

func resultText(result any) (string, error) {
	if s, ok := result.(string); ok {
		return s, nil
	}
	data, err := json.Marshal(result)
	if err != nil {
		return "", fmt.Errorf("编码 Agent 结果: %w", err)
	}
	return string(data), nil
}

func encodeOutcome(o memberOutcome) (any, error) {
	if f := o.Failure; f != nil {
		return map[string]any{"output": nil, "failure": map[string]any{"branch": f.Branch, "code": f.Code, "message": agentErrors.PublicMessage(f.Err()), "attempt": f.Attempt}}, nil
	}
	text, err := resultText(o.Output.Result)
	if err != nil {
		return nil, err
	}
	return map[string]any{"output": text}, nil
}
