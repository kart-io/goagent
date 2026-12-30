package builder

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/middleware"
	"github.com/kart-io/goagent/core/observe"
	"github.com/kart-io/goagent/core/state"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/tools"
)

// ConfigurableAgent is a built agent with its full configuration.
type ConfigurableAgent struct {
	llmClient       llm.Client
	tools           []interfaces.Tool
	toolOverrides   map[string]tools.MetadataOverride
	systemPrompt    string
	state           *state.UnifiedState
	chain           *middleware.MiddlewareChain
	config          *agentConfig
	errorHandler    func(error) error
	metadata        map[string]interface{}
	inputSerializer InputSerializer
	retriever       interfaces.DocumentRetriever
	retrievalConfig RetrievalConfig
	mu              sync.RWMutex
	executionGate   chan struct{}
	// boundSession 是实例终身绑定的会话 ID；构建时显式配置或从构建 ctx 继承时立即锁定，
	// 否则在首次执行时锁定。只在 executionGate 内读写。
	boundSession string
	sessionFrom  sessionSource
	// initialState 是构建时状态的编码；stateSession/stateSeq 是当前状态对应的会话与 turn/end 序号。
	// 进行中的轮次 stateSeq 为 -1，stateBase/stateBaseSeq 是它开始前的状态与对应序号，用于撤回失败轮次的修改。
	// 这些字段只在 executionGate 内读写。
	initialState json.RawMessage
	stateSession string
	stateSeq     int64
	stateBase    json.RawMessage
	stateBaseSeq int64
	// learnedTurns 是本实例已成功登记长期记忆任务的轮次的 turn/start 序号，只在 executionGate 内读写。
	learnedTurns map[int64]bool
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
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "context 已绑定状态，Agent 使用 Spec.State 提供的状态")
	}
	ctx = context.WithValue(state.WithUnifiedState(ctx, a.state), agentStateKey{}, a.state)
	// 嵌套 Agent 与图节点 Agent 读到的不可信内容同样进入外层运行上下文：
	// 开始时继承外层 Agent 与图基线污点，结束时（含失败）交回新增污点并记入本层 TaintRecorder。
	var outerTaint []string
	if outer != nil && outer != a.state {
		ctx = context.WithValue(ctx, outerTaintKey{}, outer)
		outerTaint = outer.TaintedBy()
	}
	inherited := execscope.MergeTaint(outerTaint, execscope.CurrentTaint(ctx))
	preChild := a.state.TaintedBy()
	if len(inherited) > 0 {
		a.state.AddTaint(inherited...)
	}
	defer func() {
		taint := a.state.TaintedBy()
		if outer != nil && outer != a.state {
			outer.AddTaint(taint...)
		}
		if len(preChild) > 0 {
			execscope.RecordTaint(ctx, preChild...)
		}
		for _, label := range taint {
			if !slices.Contains(inherited, label) {
				execscope.RecordTaint(ctx, label)
			}
		}
	}()

	// 创建请求
	request := &middleware.MiddlewareRequest{
		Input:     input,
		State:     a.state,
		Metadata:  make(map[string]interface{}),
		Headers:   make(map[string]string),
		Timestamp: execscope.Now(ctx),
	}

	// 添加元数据
	for k, v := range a.metadata {
		request.Metadata[k] = v
	}

	// 通过中间件链执行；链内（中间件、模型、工具）的 panic 转为 *agentErrors.PanicError，
	// 与普通错误一样经过 errorHandler、OnError 与观测。
	response, err := func() (response *middleware.MiddlewareResponse, err error) {
		defer recoverPanic(ctx, "Agent 执行", &err)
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
		Timestamp:  execscope.Now(ctx),
		TokenUsage: response.TokenUsage,
	}

	if err := a.validateOutput(ctx, output); err != nil {
		return nil, a.outputValidationError(ctx, err)
	}
	return output, nil
}

// handleError 让错误经过 errorHandler；它返回 nil 时保留原错误，否则调用方会得到没有输出的“成功”。
// errorHandler 自身 panic 时直接返回 *PanicError，避免递归。
func (a *ConfigurableAgent) handleError(ctx context.Context, err error) (handled error) {
	defer recoverPanic(ctx, "Agent 错误处理回调", &handled)
	if a.errorHandler != nil {
		if replaced := a.errorHandler(err); replaced != nil {
			return replaced
		}
	}
	return err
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
	// Build 要求裸工具经宿主确认只读，且不接受已派发工具的覆盖项。
	_, confirmed := a.toolOverrides[call.Name]
	ctx, end := observe.Start(ctx, observe.Event{Type: "tool", Path: call.Name, HostConfirmed: confirmed})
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
			// 只信 Dispatcher 工具的声明：裸工具自称发事件会让这次调用没有任何记录。
			return isDispatchedTool(tool) && interfaces.DescribeTool(tool).EmitsEvents
		}
	}
	return false
}

// isDispatchedTool 判断工具是否由 tools.Dispatcher 治理。只穿透 middleware.Wrap：
// 其他包装器可以在 Invoke 里绕过内层工具，Unwrap 不能证明调用会经过 Dispatcher。
func isDispatchedTool(tool interfaces.Tool) bool { return execscope.IsDispatched(tool) }

// callTool 保留工具状态，供直接返回路径校验成功标志。
func (a *ConfigurableAgent) callTool(ctx context.Context, call ToolCall) (*interfaces.ToolOutput, error) {
	// 查找工具
	for _, tool := range a.tools {
		if tool.Name() == call.Name {
			// 未经 Dispatcher 包装的直连工具一律经 InvokeUngoverned 检查并扣减根预算。
			dispatched := isDispatchedTool(tool)
			// 创建工具输入
			toolInput := &interfaces.ToolInput{
				CallID: call.ID,
				Args:   call.Input,
			}

			var output *interfaces.ToolOutput
			var err error
			if dispatched {
				output, err = tool.Invoke(ctx, toolInput)
			} else {
				output, err = tools.InvokeUngoverned(ctx, tool, toolInput, a.toolOverrides[call.Name])
			}
			if err != nil {
				return nil, err
			}
			if output == nil {
				return nil, agentErrors.Newf(agentErrors.KindInternal, "tool %s returned nil output", call.Name)
			}
			if output.Error != "" {
				return nil, agentErrors.Newf(agentErrors.KindInternal, "tool %s: %s", call.Name, output.Error)
			}
			return output, nil
		}
	}
	return nil, agentErrors.Newf(agentErrors.KindNotFound, "tool not found: %s", call.Name)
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
