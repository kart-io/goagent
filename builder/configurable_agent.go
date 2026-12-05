package builder

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/logging"
	"github.com/kart-io/goagent/core/middleware"
	"github.com/kart-io/goagent/core/observe"
	"github.com/kart-io/goagent/core/state"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
)

// ConfigurableAgent is a built agent with its full configuration.
type ConfigurableAgent struct {
	llmClient       llm.Client
	tools           []interfaces.Tool
	systemPrompt    string
	state           *state.UnifiedState
	chain           *middleware.MiddlewareChain
	config          *AgentConfig
	callbacks       []core.Callback
	errorHandler    func(error) error
	metadata        map[string]interface{}
	inputSerializer InputSerializer
	retriever       interfaces.DocumentRetriever
	retrievalConfig RetrievalConfig
	mu              sync.RWMutex
	executionGate   chan struct{}
	unboundedWarned sync.Once
	// initialState 是构建时状态的编码；stateSession/stateSeq 是当前状态对应的会话与 turn/end 序号。
	// 进行中的轮次 stateSeq 为 -1，stateBase/stateBaseSeq 是它开始前的状态与对应序号，用于撤回失败轮次的修改。
	// 这些字段只在 executionGate 内读写。
	initialState json.RawMessage
	stateSession string
	stateSeq     int64
	stateBase    json.RawMessage
	stateBaseSeq int64
}

// Initialize prepares the agent for execution.
func (a *ConfigurableAgent) Initialize(ctx context.Context) (err error) {
	defer recoverPanic("Agent 初始化", &err)
	if ctx == nil {
		return agentErrors.Newf(agentErrors.CodeInvalidInput, "初始化 Agent 的 context 不能为空").WithComponent("builder").WithOperation("initialize")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// 通知回调
	for _, cb := range a.callbacks {
		if err := ctx.Err(); err != nil {
			return err
		}
		callbackErr := cb.OnStart(ctx, a.metadata)
		if err := ctx.Err(); err != nil {
			return err
		}
		if callbackErr != nil {
			return callbackErr
		}
	}

	return nil
}

// agentStateKey 记录 Agent 自己绑定的状态，用来区分外层 Agent 与宿主的绑定。
type (
	agentStateKey struct{}
	outerTaintKey struct{}
)

func (a *ConfigurableAgent) execute(ctx context.Context, input interface{}, chain *middleware.MiddlewareChain) (*AgentOutput, error) {
	// 如果配置了超时则应用
	if a.config.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, a.config.Timeout)
		defer cancel()
	}

	// 工具参数绑定与污点检查读写本 Agent 的状态。外层 Agent 绑定的状态由嵌套 Agent 遮蔽；
	// 宿主自行绑定的状态不能被静默替换。
	outer, _ := ctx.Value(agentStateKey{}).(*state.UnifiedState)
	mechanical, mechanicalBound := state.MechanicalStateFrom(ctx)
	unified, unifiedBound := state.UnifiedStateFrom(ctx)
	if (mechanicalBound && (outer == nil || mechanical != outer.Mechanical)) || (unifiedBound && unified != outer) {
		return nil, agentErrors.Newf(agentErrors.CodeInvalidConfig, "context 已绑定状态，Agent 使用 WithState 提供的状态").WithComponent("builder").WithOperation("execute")
	}
	ctx = context.WithValue(state.WithUnifiedState(ctx, a.state), agentStateKey{}, a.state)
	// 嵌套 Agent 读到的不可信内容同样进入外层上下文：开始时继承外层污点，结束时（含失败）把自己的污点交回。
	if outer != nil && outer != a.state {
		ctx = context.WithValue(ctx, outerTaintKey{}, outer)
		a.state.AddTaint(outer.TaintedBy()...)
		defer func() { outer.AddTaint(a.state.TaintedBy()...) }()
	}

	// 创建请求
	request := &middleware.MiddlewareRequest{
		Input:     input,
		State:     a.state,
		Metadata:  make(map[string]interface{}),
		Headers:   make(map[string]string),
		Timestamp: time.Now(),
	}

	// 添加元数据
	for k, v := range a.metadata {
		request.Metadata[k] = v
	}

	// 通过中间件链执行；链内（中间件、模型、工具）的 panic 转为 *agentErrors.PanicError，
	// 与普通错误一样经过 errorHandler、OnError 与观测。
	response, err := func() (response *middleware.MiddlewareResponse, err error) {
		defer recoverPanic("Agent 执行", &err)
		return chain.Execute(ctx, request)
	}()
	if err != nil {
		return nil, a.handleError(ctx, err)
	}

	// 创建输出
	output := &AgentOutput{
		Result:     response.Output,
		State:      response.State,
		Metadata:   response.Metadata,
		Duration:   response.Duration,
		Timestamp:  time.Now(),
		TokenUsage: response.TokenUsage,
	}

	if err := a.validateOutput(ctx, output); err != nil {
		return nil, a.outputValidationError(ctx, err)
	}
	if err := a.notifyEnd(ctx, output); err != nil {
		return nil, err
	}
	if err := a.validateOutput(ctx, output); err != nil {
		return nil, a.outputValidationError(ctx, err)
	}
	return output, nil
}

// handleError 让错误依次经过 errorHandler 与各回调的 OnError。
// errorHandler 或 OnError 自身 panic 时直接返回 *PanicError，不再调用剩余回调，
// 也不把这个 panic 再交给 errorHandler 或 OnError，避免回调处理自身 panic 形成递归。
func (a *ConfigurableAgent) handleError(ctx context.Context, err error) (handled error) {
	defer recoverPanic("Agent 错误处理回调", &handled)
	if a.errorHandler != nil {
		err = a.errorHandler(err)
	}
	for _, cb := range a.callbacks {
		if cbErr := cb.OnError(ctx, err); cbErr != nil {
			// 记录回调错误但不覆盖原始错误
			logging.OrDefault(a.config.Logger).ErrorContext(ctx, "回调 OnError 失败", "error", cbErr)
		}
	}
	return err
}

// notifyEnd 通知各回调的 OnEnd。OnEnd 自身 panic 时直接返回 *PanicError，
// 不再调用剩余回调，也不交给 errorHandler 或 OnError（同 handleError，避免回调递归）。
func (a *ConfigurableAgent) notifyEnd(ctx context.Context, output *AgentOutput) (err error) {
	defer recoverPanic("Agent 完成回调", &err)
	for _, cb := range a.callbacks {
		if err := cb.OnEnd(ctx, output); err != nil {
			return err
		}
	}
	return nil
}

// buildSystemPromptContent 构建完整的系统提示内容（包含输出格式指示）
func (a *ConfigurableAgent) buildSystemPromptContent() string {
	if a.systemPrompt == "" && a.config.OutputFormat == OutputFormatDefault {
		return ""
	}

	var sb strings.Builder
	if a.systemPrompt != "" {
		sb.WriteString(a.systemPrompt)
	}

	// 追加输出格式指示
	var formatPrompt string
	if a.config.OutputFormat == OutputFormatCustom {
		formatPrompt = a.config.CustomOutputPrompt
	} else {
		formatPrompt = GetOutputFormatPrompt(a.config.OutputFormat)
	}

	if formatPrompt != "" {
		if sb.Len() > 0 {
			sb.WriteString(" ")
		}
		sb.WriteString(formatPrompt)
	}

	return sb.String()
}

// invokeToolCall 为未声明 ToolMetadata.EmitsEvents 的工具发出 tool 生命周期事件；Dispatcher 派发的工具自己发出，不重复。
func (a *ConfigurableAgent) invokeToolCall(ctx context.Context, call ToolCall) (out *interfaces.ToolOutput, err error) {
	if a.emitsToolEvents(call.Name) {
		return a.callTool(ctx, call)
	}
	ctx, end := observe.Start(ctx, observe.Event{Type: "tool", Path: call.Name})
	// 不 recover：panic 照常上抛并保留原始调用栈，事件按 panic 类别结束。
	returned := false
	defer func() {
		if !returned {
			err = agentErrors.NewPanicError(fmt.Sprintf("工具 %q", call.Name), "panic")
		}
		end(err, false)
	}()
	out, err = a.callTool(ctx, call)
	returned = true
	return out, err
}

func (a *ConfigurableAgent) emitsToolEvents(name string) bool {
	for _, tool := range a.tools {
		if tool.Name() == name {
			return interfaces.DescribeTool(tool).EmitsEvents
		}
	}
	return false
}

// callTool 保留工具状态，供直接返回路径校验成功标志。
func (a *ConfigurableAgent) callTool(ctx context.Context, call ToolCall) (*interfaces.ToolOutput, error) {
	// 查找工具
	for _, tool := range a.tools {
		if tool.Name() == call.Name {
			// 创建工具输入
			toolInput := &interfaces.ToolInput{
				CallID: call.ID,
				Args:   call.Input,
			}

			// 执行工具
			output, err := tool.Invoke(ctx, toolInput)
			if err != nil {
				return nil, err
			}
			if output == nil {
				return nil, agentErrors.Newf(agentErrors.CodeInvalidOutput, "tool %s returned nil output", call.Name).WithComponent("builder").WithOperation("invoke_tool_call")
			}
			if output.Error != "" {
				return nil, agentErrors.Newf(agentErrors.CodeToolExecution, "tool %s: %s", call.Name, output.Error).WithComponent("builder").WithOperation("invoke_tool_call")
			}
			return output, nil
		}
	}
	return nil, agentErrors.NewToolNotFoundError(call.Name)
}

// GetState returns the current state.
func (a *ConfigurableAgent) GetState() *state.UnifiedState {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.state
}

// GetMetrics returns agent metrics.
func (a *ConfigurableAgent) GetMetrics() map[string]interface{} {
	metrics := make(map[string]interface{})

	// 添加基本指标
	metrics["session_id"] = a.config.SessionID
	metrics["tools_count"] = len(a.tools)

	metrics["mechanical_cells"] = len(a.state.Mechanical.Snapshot())

	return metrics
}

// Shutdown gracefully shuts down the agent.
func (a *ConfigurableAgent) Shutdown(ctx context.Context) (err error) {
	defer recoverPanic("Agent 关闭", &err)
	// 通知回调
	for _, cb := range a.callbacks {
		if shutdown, ok := cb.(interface{ OnShutdown(context.Context) error }); ok {
			if err := shutdown.OnShutdown(ctx); err != nil {
				return err
			}
		}
	}

	return nil
}

// ToolCall represents a tool call request.
type ToolCall struct {
	ID    string
	Name  string
	Input map[string]interface{}
}

// AgentOutput represents the result of an agent execution.
type AgentOutput struct {
	Result     interface{}
	State      *state.UnifiedState
	Metadata   map[string]interface{}
	Duration   time.Duration
	Timestamp  time.Time
	TokenUsage *interfaces.TokenUsage
}
