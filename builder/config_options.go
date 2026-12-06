package builder

import (
	"fmt"
	"time"

	"github.com/kart-io/goagent/builder/contextpolicy"
	shared "github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/core/logging"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/core/usage"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/memory"
)

// Runtime 配置定义
// 本文件包含 AgentConfig 与输出格式等运行时配置定义
//
// API 分层说明：
// - [Simple]: 日常 API，覆盖 80% 使用场景（常用配置）
// - [Core]: 标准 API，覆盖 95% 使用场景（性能调优）
// - [Advanced]: 完整 API，覆盖所有场景（细粒度控制）

// OutputFormat defines the LLM output format type.
type OutputFormat string

const (
	// OutputFormatDefault specifies no format; the LLM decides.
	OutputFormatDefault OutputFormat = ""

	// OutputFormatPlainText is plain text without Markdown syntax.
	OutputFormatPlainText OutputFormat = "plain_text"

	// OutputFormatMarkdown is Markdown format.
	OutputFormatMarkdown OutputFormat = "markdown"

	// OutputFormatJSON is JSON format.
	OutputFormatJSON OutputFormat = "json"

	// OutputFormatCustom is a custom format (used with CustomOutputPrompt).
	OutputFormatCustom OutputFormat = "custom"
)

// outputFormatPrompts 存储各格式对应的提示词
var outputFormatPrompts = map[OutputFormat]string{
	OutputFormatPlainText: "请使用纯文本格式回复，不要使用 Markdown 语法。",
	OutputFormatMarkdown:  "请使用 Markdown 格式回复。",
	OutputFormatJSON:      "请使用 JSON 格式回复。",
}

// AgentConfig holds agent configuration options.
type AgentConfig struct {
	OutputValidators []OutputValidator      `json:"-"`
	Reasoning        *usage.ReasoningConfig `json:"reasoning,omitzero"`
	UsageHook        budget.UsageHook       `json:"-"`
	AgentID          string                 `json:",omitempty"`
	// TokenEstimator is the host's conservative token estimator; it is not
	// written to the durable configuration.
	TokenEstimator TokenEstimator `json:"-"`
	// Logger receives run lifecycle records and build warnings.
	// It is not written to the durable configuration.
	Logger logging.Logger `json:"-"`

	// DurableScope identifies one logical Agent invocation within a durable node.
	// It must be unique among siblings and stable across restarts.
	DurableScope string

	// TurnMigration declares which non-structural intent differences are
	// accepted when replaying already-completed durable model turns.
	TurnMigration *TurnMigrationPolicy `json:"-"`

	// Offloads are the result offloads installed on the native tool stream.
	Offloads []*contextpolicy.Offload `json:"-"`

	// LongTermMemory is the long-term memory attached to the agent.
	LongTermMemory *memory.Memory `json:"-"`

	// ModelCache is the model call cache configuration.
	ModelCache *ModelCache `json:"-"`

	// images 是 Spec.Images 配置的解析器与策略。
	images *imageConfig

	// ReturnDirectTools lets a single tool call provide the final answer
	// directly; it applies only to the native tool stream.
	ReturnDirectTools []string

	// EmptyAnswerRetries is the number of times to re-ask when the model
	// finishes normally but returns an empty answer; it applies only to the
	// native tool stream. 0 means no re-asking.
	EmptyAnswerRetries int

	// ParallelToolCalls is the maximum number of tool calls in one round that
	// may run concurrently; below 2 (default 0) they run sequentially.
	ParallelToolCalls int

	// ToolErrorFeedback hands recoverable tool failures to the model as tool
	// results; it applies only to the native tool stream.
	ToolErrorFeedback bool
	// ReplayablePartialOutput declares that the caller can discard deltas
	// already emitted by a failed request.
	ReplayablePartialOutput bool

	// Loop extension points and prompt assembly; see loop_hooks.go. They apply
	// only to the native tool stream.
	PreStep              []HookRule[PreStepHook]      `json:"-"`
	ToolFilters          []HookRule[ToolFilterHook]   `json:"-"`
	RequestHooks         []HookRule[RequestHook]      `json:"-"`
	RequestErrorHooks    []HookRule[RequestErrorHook] `json:"-"`
	MaxRequestRecoveries int
	TurnStopping         []HookRule[TurnStoppingHook] `json:"-"`
	PromptSections       []PromptSection              `json:"-"`
	PromptContexts       []PromptContext              `json:"-"`
	SessionLog           session.Store                `json:"-"`
	// SessionState enables persisting and restoring agent state in SessionLog.
	SessionState bool

	// InterruptedModelResends bounds automatic resends for interrupted model turns.
	InterruptedModelResends int

	// MaxIterations limits the number of model rounds per turn, including the
	// final answer request. 0 means unlimited; negative values are rejected.
	MaxIterations int

	// Timeout bounds one turn, including the wait for the execution gate.
	// 0 means no turn timeout; negative values are rejected.
	Timeout time.Duration

	// PersistTimeout bounds persistence operations at turn boundaries.
	PersistTimeout time.Duration

	// MaxTokens limits the maximum number of tokens in the LLM response; 0
	// means it is not sent and the LLM client configuration decides.
	MaxTokens int

	// Temperature controls the randomness of LLM sampling; it is sent only when
	// TemperatureSet is true.
	Temperature float64

	// TemperatureSet reports whether Temperature was set explicitly; when
	// false, the LLM client configuration decides.
	TemperatureSet bool

	// SessionID is the default session ID for the session log; a session ID
	// supplied in the request context via tools.WithSessionID takes precedence.
	SessionID string

	// Verbose enables verbose logging.
	Verbose bool

	// OutputFormat specifies the LLM output format. Supported values:
	// OutputFormatDefault (default), OutputFormatPlainText,
	// OutputFormatMarkdown, OutputFormatJSON, and OutputFormatCustom.
	OutputFormat OutputFormat

	// CustomOutputPrompt is the custom output format prompt. It takes effect
	// only when OutputFormat is OutputFormatCustom.
	CustomOutputPrompt string
}

func (c *AgentConfig) persistTimeout() time.Duration {
	if c.PersistTimeout > 0 {
		return c.PersistTimeout
	}
	return shared.DefaultInboxWriteTimeout
}

// reachedIterations reports whether rounds model rounds use up MaxIterations;
// it is never true when MaxIterations is 0 (unlimited).
func (c *AgentConfig) reachedIterations(rounds int) bool {
	return c.MaxIterations > 0 && rounds >= c.MaxIterations
}

// validateLimits rejects negative caller-owned limits.
func (c *AgentConfig) validateLimits() error {
	for _, v := range []struct {
		name string
		bad  bool
	}{
		{"max_iterations", c.MaxIterations < 0},
		{"timeout", c.Timeout < 0},
		{"persist_timeout", c.PersistTimeout < 0},
		{"interrupted_model_resends", c.InterruptedModelResends < 0},
		{"max_request_recoveries", c.MaxRequestRecoveries < 0},
	} {
		if v.bad {
			return agentErrors.Newf(agentErrors.KindInvalidConfig, "%s: %s: %s", "builder", v.name, "must not be negative")
		}
	}
	return nil
}

// DefaultAgentConfig returns the default configuration.
func DefaultAgentConfig() *AgentConfig {
	return &AgentConfig{
		SessionID: fmt.Sprintf("session-%d", interfaces.SystemClock().Now().UnixNano()),
		Verbose:   false,
	}
}

// GetOutputFormatPrompt returns the prompt for the given output format. It
// returns an empty string for Default or undefined formats.
func GetOutputFormatPrompt(format OutputFormat) string {
	if prompt, ok := outputFormatPrompts[format]; ok {
		return prompt
	}
	return ""
}
