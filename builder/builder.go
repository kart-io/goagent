package builder

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/middleware"
	"github.com/kart-io/goagent/core/state"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/tools"
)

// InputSerializer defines how input is serialized.
type InputSerializer interface {
	Serialize(input interface{}) (string, error)
}

// DefaultInputSerializer is the default input serializer (uses fmt.Sprintf).
type DefaultInputSerializer struct{}

// Serialize formats input with fmt.Sprintf("%v", input).
func (s *DefaultInputSerializer) Serialize(input interface{}) (string, error) {
	return fmt.Sprintf("%v", input), nil
}

// specBuilder 是 Build 内部的构建状态载体。
type specBuilder struct {
	// 核心组件
	llmClient  llm.Client
	dispatcher *tools.Dispatcher
	tools      []interfaces.Tool
	// toolOverrides 是宿主对裸工具治理元数据的确认。
	toolOverrides map[string]tools.MetadataOverride
	systemPrompt  string

	state *state.UnifiedState

	// Phase 2 组件
	middlewares []middleware.Middleware

	// 对话记忆管理（支持多轮对话）
	retriever       interfaces.DocumentRetriever
	retrievalConfig RetrievalConfig

	// 配置
	config       *agentConfig
	boundSession string
	sessionFrom  sessionSource

	// 错误处理
	errorHandler func(error) error

	// 输入序列化
	inputSerializer InputSerializer

	// 元数据
	metadata map[string]interface{}

	// Build 阶段发现的配置错误，并入 build 的统一校验一次报出
	specErrs []error
}

func joinBuildErrors(errs []error) error {
	switch len(errs) {
	case 0:
		return nil
	case 1:
		return errs[0]
	default:
		return errors.Join(errs...)
	}
}

// validateToolset 拒绝 nil 工具、空名与重名：重名会让模型调用落到哪个工具取决于注册顺序。
func validateToolset(toolset []interfaces.Tool) []error {
	var errs []error
	seen := make(map[string]bool, len(toolset))
	for i, tool := range toolset {
		if isNilValue(tool) {
			errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "第 %d 个工具不能为 nil", i))
			continue
		}
		name := tool.Name()
		switch {
		case strings.TrimSpace(name) == "":
			errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "第 %d 个工具的工具名不能为空", i))
		case seen[name]:
			errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "工具名 %q 重复", name))
		}
		seen[name] = true
	}
	return errs
}

// validateToolGovernance 要求裸工具经宿主确认只读：写工具需要 Dispatcher 的权限、审批与台账。
func validateToolGovernance(toolset []interfaces.Tool, overrides map[string]tools.MetadataOverride) []error {
	var errs []error
	bare := make(map[string]bool, len(toolset))
	for _, tool := range toolset {
		if isNilValue(tool) || isDispatchedTool(tool) {
			continue
		}
		name := tool.Name()
		bare[name] = true
		if !overrides[name].ReadOnly {
			errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig,
				"裸工具 %q 未经宿主确认只读：在 Spec.ToolOverrides 中确认，或改由 tools.Dispatcher 治理", name))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(overrides)) {
		if !bare[name] {
			errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "Spec.ToolOverrides %q 没有对应的裸工具", name))
		} else if err := overrides[name].Validate(); err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

// build constructs and initializes the agent using the host context,
// collecting all configuration problems and returning them together.
func (b *specBuilder) build(ctx context.Context) (*ConfigurableAgent, error) {
	if ctx == nil {
		return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "构建 Agent 的 context 不能为空（请传入有效的 context.Context）")
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("构建 Agent 已取消：%w", err)
	}

	errs := slices.Clone(b.specErrs)
	toolset := b.tools
	if b.dispatcher != nil {
		if len(toolset) > 0 {
			errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "Spec.Dispatcher 不能与 Spec.Tools 混用"))
		}
		toolset = b.dispatcher.Tools()
	}
	errs = append(errs, validateToolset(toolset)...)
	errs = append(errs, validateToolGovernance(toolset, b.toolOverrides)...)
	for _, validate := range b.config.OutputValidators {
		if validate == nil {
			errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "最终输出验收器不能为nil"))
			break
		}
	}
	// 验证必需组件
	if b.llmClient == nil {
		errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "%s: %s: %s", "builder", "llm_client", "LLM client is required"))
	} else if _, ok := b.llmClient.(llm.ToolStreamClient); !ok && len(toolset) > 0 {
		errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "%s: %s: %s", "builder", "llm_client", "configured tools require llm.ToolStreamClient"))
	}
	if b.llmClient != nil {
		if err := b.validateLoopCapabilities(); err != nil {
			errs = append(errs, err)
		}
	}
	if err := b.validateHooks(); err != nil {
		errs = append(errs, err)
	}
	if b.inputSerializer == nil {
		errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "%s: %s: %s", "builder", "input_serializer", "input serializer must not be nil"))
	}
	if b.retriever != nil && isNilValue(b.retriever) {
		errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "%s: %s: %s", "builder", "retriever", "retriever must not be a typed nil"))
	}
	if b.retriever != nil && b.retrievalConfig.RequireTenantFilter && b.retrievalConfig.Filter == nil {
		errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "%s: %s: %s", "builder", "retrieval", "require_tenant_filter is enabled but retrieval filter is nil"))
	}
	if b.retrievalConfig.Filter != nil {
		if _, ok := b.retriever.(interfaces.RequestRetriever); !ok {
			errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "%s: %s: %s", "builder", "retrieval", "retrieval filter requires an interfaces.RequestRetriever"))
		}
	}
	if err := b.config.validateLimits(); err != nil {
		errs = append(errs, err)
	}
	if b.retrievalConfig.MaxDocuments < 0 || b.retrievalConfig.MaxContextRunes < 0 {
		errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "%s: %s: %s", "builder", "retrieval", "retrieval limits must not be negative"))
	}
	if len(b.config.ReturnDirectTools) > 0 {
		if _, ok := b.llmClient.(llm.ToolStreamClient); !ok {
			errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "ReturnDirectTools 需要 llm.ToolStreamClient"))
		} else {
			for _, name := range b.config.ReturnDirectTools {
				matches := 0
				for _, tool := range toolset {
					if !isNilValue(tool) && tool.Name() == name {
						matches++
					}
				}
				if strings.TrimSpace(name) == "" || matches != 1 {
					errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "直接返回工具 %q 必须唯一注册", name))
				}
			}
		}
	}
	if len(b.config.Offloads) > 0 {
		if _, ok := b.llmClient.(llm.ToolStreamClient); !ok || len(toolset) == 0 {
			errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "Spec.Context.Offloads requires tools and llm.ToolStreamClient"))
		} else if err := b.validateOffloads(toolset); err != nil {
			errs = append(errs, err)
		}
	}
	if err := b.validateLongTermMemory(); err != nil {
		errs = append(errs, err)
	}
	if err := b.validateModelCache(ctx); err != nil {
		errs = append(errs, err)
	}
	if err := b.validateImages(); err != nil {
		errs = append(errs, err)
	}
	if b.state != nil && b.state.Mechanical == nil {
		errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "%s: %s: %s", "builder", "state", "state must be created with state.NewUnifiedState"))
	}
	if err := joinBuildErrors(errs); err != nil {
		return nil, err
	}

	if b.state == nil {
		b.state = state.NewUnifiedState(state.GoalAnchor{})
	}

	var initialState json.RawMessage
	if b.config.SessionState {
		var err error
		if initialState, err = encodeSessionState(b.config.SessionLog, b.state); err != nil {
			return nil, err
		}
	}

	// 每轮执行通过 WithHandler 替换处理器，这里只承载中间件。
	chain := middleware.NewMiddlewareChain(nil)

	// 如果 verbose,添加默认中间件
	if b.config.Verbose {
		chain.Use(middleware.NewStructuredLoggingMiddleware(b.config.Logger))
		chain.Use(middleware.NewTimingMiddleware())
	}

	// 添加用户指定的中间件
	chain.Use(b.middlewares...)

	// 创建 Agent
	agent := &ConfigurableAgent{
		executionGate:   make(chan struct{}, 1),
		boundSession:    b.boundSession,
		sessionFrom:     b.sessionFrom,
		initialState:    initialState,
		llmClient:       b.llmClient,
		tools:           slices.Clone(toolset),
		toolOverrides:   b.toolOverrides,
		systemPrompt:    b.systemPrompt,
		state:           b.state,
		chain:           chain,
		config:          snapshotAgentConfig(b.config),
		errorHandler:    b.errorHandler,
		metadata:        maps.Clone(b.metadata),
		inputSerializer: b.inputSerializer,
		retriever:       b.retriever,
		retrievalConfig: b.retrievalConfig,
	}

	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("agent configurable_agent initialization failed: %w", err)
	}
	return agent, nil
}
