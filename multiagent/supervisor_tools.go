package multiagent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/durable"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

// Member 是 SupervisorTools 的一个成员 Agent。Version 随成员的行为、提示词或工具集变化而提升。
type Member struct {
	Name, Description, Version string
	Factory                    AgentFactory
	Resumable                  bool
	MaxAttempts                int           // 见 tools.RunnableToolConfig.MaxAttempts：0 = 默认 3 次（日志协议值），1 = 中断后不重入
	Timeout                    time.Duration // 0 继承 Dispatcher 默认；< 0 构造报错；只在经 Dispatcher 调用时生效
	ConcurrentCalls            bool          // 见 tools.RunnableToolConfig.ConcurrentCalls：成员无副作用时才声明，默认同轮串行
}

const memberArgsSchema = `{"type":"object","properties":{"task":{"type":"string"}},"required":["task"],"additionalProperties":false}`

// SupervisorTools wraps each member as a model-callable tool taking
// {"task": string}; every call opens a new member session. Register the tools
// with the supervisor agent's Dispatcher and hand them to the agent through
// Dispatcher.Tools(). The call ctx must carry a root budget, a durable one in
// durable runs.
//
// The tool result is an object. On success it is {"output": text}, where text
// is the member's result as a string, or JSON-encoded when it is not a string.
// When the member run fails, the call still succeeds and the result is
// {"output": null, "failure": FailureArtifact}, so the model can pick another
// member or rewrite the task; in durable runs the failure is journaled and
// replayed like any result. Waits and interrupts, cancellation and timeouts,
// panics, root-budget exhaustion, durable-infrastructure errors and a failure
// to create the session are returned as errors as before.
func SupervisorTools(members ...Member) ([]interfaces.Tool, error) {
	if len(members) == 0 {
		return nil, agentErrors.NewInvalidConfigError("multiagent", "members", "SupervisorTools 需要至少一个成员")
	}
	seen := map[string]bool{}
	out := make([]interfaces.Tool, 0, len(members))
	for _, m := range members {
		switch {
		case m.Name == "" || m.Description == "" || m.Version == "" || m.Factory == nil:
			return nil, agentErrors.Newf(agentErrors.CodeInvalidConfig, "成员 %q 需要 Name、Description、Version 与 Factory", m.Name).WithComponent("multiagent").WithOperation("supervisor_tools")
		case seen[m.Name]:
			return nil, agentErrors.Newf(agentErrors.CodeInvalidConfig, "成员名 %q 重复", m.Name).WithComponent("multiagent").WithOperation("supervisor_tools")
		case m.Timeout < 0:
			return nil, agentErrors.Newf(agentErrors.CodeInvalidConfig, "成员 %q 的 Timeout 不能为负", m.Name).WithComponent("multiagent").WithOperation("supervisor_tools")
		}
		seen[m.Name] = true
		tool, err := tools.NewRunnableToolFactory(outcomeFactory(m.Name, m.Factory), tools.RunnableToolConfig[any, memberOutcome]{
			Name: m.Name, Description: m.Description, ArgsSchema: memberArgsSchema, Version: m.Version,
			Decode: decodeTask, Encode: encodeOutcome,
			ModelInvoking: true, Resumable: m.Resumable, MaxAttempts: m.MaxAttempts, Timeout: m.Timeout, ConcurrentCalls: m.ConcurrentCalls,
		})
		if err != nil {
			return nil, fmt.Errorf("成员 %q: %w", m.Name, err)
		}
		out = append(out, tool)
	}
	return out, nil
}

// decodeTask 只做类型断言：Schema 已在 Decode 前保证 task 存在且为字符串。
func decodeTask(args map[string]any) (any, error) {
	task, ok := args["task"].(string)
	if !ok {
		return nil, &tools.ArgumentError{Message: "task 必须是字符串"}
	}
	return task, nil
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
		errors.Is(err, agentErrors.ErrModelBudgetExceeded) || hasPropagatedCode(err)
}

// hasPropagatedCode 检查错误树上每一层的错误码：成员常把租约丢失等信号包进自己的业务错误，只看最外层会漏掉。
func hasPropagatedCode(err error) bool {
	// GetCode 取该节点起的第一个错误码，并处理自定义 As 投影。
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

// outcomeFactory 把成员运行失败转成 memberOutcome，使工具调用成功返回；会话创建失败仍作为错误上抛。
func outcomeFactory(name string, factory AgentFactory) func(context.Context) (tools.OwnedRunnable[any, memberOutcome], error) {
	return func(ctx context.Context) (tools.OwnedRunnable[any, memberOutcome], error) {
		owned, err := factory(ctx)
		wrapped := tools.OwnedRunnable[any, memberOutcome]{Close: owned.Close}
		if err != nil || isNil(owned.Runnable) {
			return wrapped, err
		}
		inner := owned.Runnable
		wrapped.Runnable = core.NewRunnableFunc(func(ctx context.Context, in any) (memberOutcome, error) {
			out, err := inner.Invoke(ctx, in)
			switch {
			case err == nil:
				if out == nil {
					return memberOutcome{}, agentErrors.New(agentErrors.CodeInvalidOutput, "成员 Agent 没有返回输出").WithComponent("multiagent").WithOperation("member_outcome")
				}
				return memberOutcome{Output: out}, nil
			case propagates(ctx, err):
				return memberOutcome{}, err
			}
			failure := core.NewFailureArtifact(name, err, max(1, durable.OperationAttempt(ctx)))
			return memberOutcome{Failure: &failure}, nil
		})
		return wrapped, nil
	}
}

// encodeOutcome 返回 map：日志回放把结果解码为 map，键按字母序编码，首次运行须与之一致。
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
