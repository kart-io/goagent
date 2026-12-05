package multiagent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/codec/json"
	shared "github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/durable"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

// Member describes one isolated subagent exposed via HandoffTools.
// Version must be bumped whenever the member's behavior, prompts, or tools change.
type Member struct {
	Name, Description, Version string
	Factory                    AgentFactory
	// RoleScope is this member's permission envelope; at invocation time it is
	// intersected with the parent scope and HandoffPacket.DelegatedScope (C5).
	RoleScope interfaces.AuthorityScope
	// CanHandoffTo lists downstream roles this member is permitted to hand off to.
	CanHandoffTo []string
	// RevokeGrants is called on member exit or failure to revoke temporary
	// SessionGrants or handles created for this subagent invocation.
	RevokeGrants func(context.Context) error
	// IsolateEnv optionally creates an isolated workspace/environment view for
	// the subagent and returns a cleanup callback.
	IsolateEnv      func(context.Context) (context.Context, func(context.Context) error, error)
	Resumable       bool
	MaxAttempts     int           // 见 tools.RunnableToolConfig.MaxAttempts：0 = 默认 3 次，1 = 中断后不重入
	Timeout         time.Duration // 0 继承 Dispatcher 默认；< 0 构造报错
	ConcurrentCalls bool          // 见 tools.RunnableToolConfig.ConcurrentCalls：成员无副作用时才声明，默认同轮串行
}

const handoffArgsSchema = `{"type":"object","properties":{"handoff_id":{"type":"string"},"goal":{"type":"object","properties":{"goal_id":{"type":"string"},"objective":{"type":"string"},"non_goals":{"type":"array","items":{"type":"string"}},"hard_constraints":{"type":"array","items":{"type":"string"}},"acceptance_criteria":{"type":"array","items":{"type":"string"}},"required_writes":{"type":"array","items":{"type":"object"}},"created_at":{"type":"string"}},"required":["objective"]},"from_role":{"type":"string"},"artifacts":{"type":"array","items":{"type":"object"}},"decisions":{"type":"array","items":{"type":"object"}},"rejected_paths":{"type":"array","items":{"type":"string"}},"open_questions":{"type":"array","items":{"type":"string"}},"delegated_scope":{"type":"object"},"acceptance_checks":{"type":"array","items":{"type":"string"}},"next_required":{"type":"array","items":{"type":"string"}},"visited":{"type":"array","items":{"type":"string"}},"max_hops":{"type":"integer"}},"required":["goal"],"additionalProperties":false}`

// HandoffTools wraps each member as a model-callable tool accepting a
// structured HandoffPacket (C4). Each invocation opens a fresh isolated member
// session (C5): parent conversation history is never inherited, authority is
// narrowed to ParentScope ∩ Member.RoleScope ∩ DelegatedScope with DelegationChain
// appended, and temporary grants/environment handles are revoked on exit or failure.
//
// On success the tool result is {"output": text}. When the member run fails,
// the call returns {"output": null, "failure": FailureArtifact} so the caller
// can choose another member or escalate; infrastructure/wait/budget errors are
// propagated as Go errors.
func HandoffTools(members ...Member) ([]interfaces.Tool, error) {
	if len(members) == 0 {
		return nil, agentErrors.NewInvalidConfigError("multiagent", "members", "HandoffTools 需要至少一个成员")
	}
	seen := map[string]bool{}
	canHandoff := map[string][]string{}
	for _, m := range members {
		if len(m.CanHandoffTo) > 0 {
			canHandoff[m.Name] = slices.Clone(m.CanHandoffTo)
		}
	}
	out := make([]interfaces.Tool, 0, len(members))
	for _, m := range members {
		switch {
		case m.Name == "" || m.Description == "" || m.Version == "" || m.Factory == nil:
			return nil, agentErrors.Newf(agentErrors.CodeInvalidConfig, "成员 %q 需要 Name、Description、Version 与 Factory", m.Name).WithComponent("multiagent").WithOperation("handoff_tools")
		case seen[m.Name]:
			return nil, agentErrors.Newf(agentErrors.CodeInvalidConfig, "成员名 %q 重复", m.Name).WithComponent("multiagent").WithOperation("handoff_tools")
		case m.Timeout < 0:
			return nil, agentErrors.Newf(agentErrors.CodeInvalidConfig, "成员 %q 的 Timeout 不能为负", m.Name).WithComponent("multiagent").WithOperation("handoff_tools")
		}
		seen[m.Name] = true
		memberCopy := m
		memberCopy.RoleScope = m.RoleScope.Clone()
		memberCopy.CanHandoffTo = slices.Clone(m.CanHandoffTo)
		tool, err := tools.NewRunnableToolFactory(handoffOutcomeFactory(memberCopy, canHandoff), tools.RunnableToolConfig[HandoffPacket, memberOutcome]{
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
	return out, nil
}

func decodeHandoffPacket(targetRole string, args map[string]any) (HandoffPacket, error) {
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

// propagatedCodes 列出成员失败时仍须上抛的错误类别：它们属于宿主或持久基础设施，交给模型无从处理。
var propagatedCodes = []agentErrors.ErrorCode{
	agentErrors.CodeWaiting,
	agentErrors.CodeApprovalRequired,
	agentErrors.CodeAttentionRequired,
	agentErrors.CodeLeaseLost,
	agentErrors.CodeLockUnavailable,
	agentErrors.CodeScopeRemoved,
}

func propagates(ctx context.Context, err error) bool {
	var panicErr *agentErrors.PanicError
	return ctx.Err() != nil || durable.Waits(err) != nil || errors.As(err, &panicErr) ||
		agentErrors.IsBudgetStop(err) || hasPropagatedCode(err)
}

func hasPropagatedCode(err error) bool {
	if slices.Contains(propagatedCodes, agentErrors.GetCode(err)) {
		return true
	}
	switch node := err.(type) {
	case interface{ Unwrap() error }:
		return node.Unwrap() != nil && hasPropagatedCode(node.Unwrap())
	case interface{ Unwrap() []error }:
		return slices.ContainsFunc(node.Unwrap(), hasPropagatedCode)
	}
	return false
}

func handoffOutcomeFactory(member Member, canHandoff map[string][]string) func(context.Context) (tools.OwnedRunnable[HandoffPacket, memberOutcome], error) {
	return func(ctx context.Context) (tools.OwnedRunnable[HandoffPacket, memberOutcome], error) {
		return tools.OwnedRunnable[HandoffPacket, memberOutcome]{
			Runnable: core.NewRunnableFunc(func(callCtx context.Context, pkt HandoffPacket) (out memberOutcome, err error) {
				if pkt.FromRole != "" {
					if allowed, hasPolicy := canHandoff[pkt.FromRole]; hasPolicy && !slices.Contains(allowed, member.Name) {
						return memberOutcome{}, fmt.Errorf("%w: %s -> %s", ErrHandoffDenied, pkt.FromRole, member.Name)
					}
				}
				visited := slices.Clone(pkt.Visited)
				if pkt.FromRole != "" && !slices.Contains(visited, pkt.FromRole) {
					visited = append(visited, pkt.FromRole)
				}
				if slices.Contains(visited, member.Name) {
					return memberOutcome{}, fmt.Errorf("%w: handoff cycle detected for %s", ErrHandoffEscalated, member.Name)
				}
				if pkt.MaxHops > 0 && len(visited) >= pkt.MaxHops {
					return memberOutcome{}, fmt.Errorf("%w: max hops %d reached", ErrHandoffEscalated, pkt.MaxHops)
				}
				pkt.Visited = visited
				childCtx, cleanup, isoErr := IsolateMember(callCtx, member, pkt)
				if isoErr != nil {
					return memberOutcome{}, isoErr
				}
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
					return memberOutcome{}, agentErrors.NewInvalidConfigError("multiagent", "session_factory", "会话需要 Runnable")
				}
				agentOut, runErr := owned.Runnable.Invoke(childCtx, pkt)
				switch {
				case runErr == nil:
					if agentOut == nil {
						return memberOutcome{}, agentErrors.New(agentErrors.CodeInvalidOutput, "成员 Agent 没有返回输出").WithComponent("multiagent").WithOperation("member_outcome")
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
		return map[string]any{"output": nil, "failure": map[string]any{"branch": f.Branch, "code": f.Code, "message": f.Message, "attempt": f.Attempt}}, nil
	}
	text, err := resultText(o.Output.Result)
	if err != nil {
		return nil, err
	}
	return map[string]any{"output": text}, nil
}
