package builder

import (
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/kart-io/goagent/builder/contextpolicy"
	shared "github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/core/logging"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/core/usage"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
)

// 本文件定义 Spec 的配置分组（Identity、Loop、Model、Context、Hooks、Output）与输出格式。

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

// IdentityConfig holds agent identity, durable scope, and lightweight runtime
// logging/usage overrides when no execution.Scope is bound.
type IdentityConfig struct {
	AgentID string `json:",omitempty"`
	// SessionID is the default session ID for the session log; a session ID
	// supplied in the request context via execution.Scope or tools.WithSessionID takes precedence.
	SessionID string
	// DurableScope identifies one logical Agent invocation within a durable node.
	// It must be unique among siblings and stable across restarts: invoking the
	// same DurableScope twice inside one durable node replays the first result
	// when inputs match and fails with conflict when inputs differ (K-08).
	DurableScope string
	// TurnMigration declares which non-structural intent differences are
	// accepted when replaying already-completed durable model turns.
	TurnMigration *TurnMigrationPolicy `json:"-"`
	// Logger receives run lifecycle records and build warnings.
	// It is not written to the durable configuration.
	Logger logging.Logger `json:"-"`
	// UsageHook receives read-only per-attempt model usage notifications.
	UsageHook budget.UsageHook `json:"-"`
	// Verbose enables verbose logging.
	Verbose bool
}

// LoopConfig holds turn loop bounds, timeouts, tool concurrency, and recovery policies.
type LoopConfig struct {
	// MaxIterations limits the number of model rounds per turn, including the
	// final answer request. 0 means unlimited; negative values are rejected.
	MaxIterations int
	// Unbounded declares that turns may run without any limit. It must be true
	// for an agent with tools when MaxIterations and Timeout are 0 and the
	// context carries neither a deadline nor a budget with a limit (see
	// budget.Controller.Bounded); otherwise the turn fails before the first request.
	// It is not written to the durable configuration.
	Unbounded bool `json:"-"`
	// Timeout bounds one turn. A busy agent rejects a new call immediately, so
	// it never includes queueing time.
	// 0 means no turn timeout; negative values are rejected.
	Timeout time.Duration
	// PersistTimeout bounds persistence operations at turn boundaries.
	PersistTimeout time.Duration
	// ParallelToolCalls is the maximum number of tool calls in one round that
	// may run concurrently; below 2 (default 0) they run sequentially.
	ParallelToolCalls int
	// ReturnDirectTools lets a single tool call provide the final answer
	// directly; it applies only to the native tool stream.
	ReturnDirectTools []string
	// EmptyAnswerRetries is the number of times to re-ask when the model
	// finishes normally but returns an empty answer; it applies only to the
	// native tool stream. 0 means no re-asking.
	EmptyAnswerRetries int
	// ToolErrorFeedback hands recoverable tool failures to the model as tool
	// results; it applies only to the native tool stream. The result carries
	// the error's Kind, a retry hint and errors.PublicMessage, never err.Error().
	ToolErrorFeedback bool
	// ReplayablePartialOutput declares that the caller can discard deltas
	// already emitted by a failed request.
	ReplayablePartialOutput bool
	// InterruptedModelResends bounds automatic resends for interrupted model turns.
	// A resend happens only when a later invocation resumes the run, and it
	// streams the turn again from the start: hosts that join event streams
	// across invocations must drop fragments from the interrupted one.
	InterruptedModelResends int
	// MaxRequestRecoveries limits automatic retries performed by RequestErrorHooks.
	MaxRequestRecoveries int
}

// ModelConfig holds model sampling, reasoning, caching, and token estimation settings.
type ModelConfig struct {
	// MaxTokens limits the maximum number of tokens in the LLM response; 0
	// means it is not sent and the LLM client configuration decides.
	MaxTokens int
	// Temperature controls the randomness of LLM sampling; it is sent only when
	// TemperatureSet is true.
	Temperature float64
	// TemperatureSet reports whether Temperature was set explicitly; when
	// false, the LLM client configuration decides.
	TemperatureSet bool
	// Reasoning configures optional model reasoning settings.
	Reasoning *usage.ReasoningConfig `json:"reasoning,omitzero"`
	// ModelCache is the model call cache configuration.
	ModelCache *ModelCache `json:"-"`
	// TokenEstimator is the host's conservative token estimator; it is not
	// written to the durable configuration.
	TokenEstimator TokenEstimator `json:"-"`
}

// ContextConfig holds session log, memory, result offload, and prompt assembly settings.
type ContextConfig struct {
	// SessionLog is the optional session store fallback when no execution.Scope is bound.
	SessionLog session.Store `json:"-"`
	// SessionState enables persisting and restoring agent state in SessionLog.
	SessionState bool
	// Offloads are the result offloads installed on the native tool stream.
	Offloads []*contextpolicy.Offload `json:"-"`
	// LongTermMemory is the long-term memory attached to the agent.
	LongTermMemory interfaces.LongTermMemory `json:"-"`
	// PromptSections appends static/scoped sections to the system prompt.
	PromptSections []PromptSection `json:"-"`
	// PromptContexts appends dynamic turn contexts to the prompt.
	PromptContexts []PromptContext `json:"-"`
	// TrustedSources lists context sources whose content does not taint the
	// run. Empty means every source taints; Build rejects unknown sources.
	TrustedSources []ContextSource
	// RequestBudget optionally bounds total estimated tokens across all
	// assembled request sections (system, anchors, history, memory recall,
	// retrieval evidence, and step PromptContexts) before each model call (K-16).
	RequestBudget *contextpolicy.RequestBudget `json:"-"`
	// RecordRequestManifest writes a request/manifest event to the session log
	// before each model call: per-segment source, message count, character count
	// and estimated tokens, never content. Off by default; it needs a session
	// log and adds one event per model step. Segments are classified on the
	// request after RequestHooks ran; recall, evidence and step context are
	// recognised by position and text, so hooks that rewrite those messages may
	// shift them into history, and a history message whose text equals an
	// evidence item is counted as retrieval. Chars counts message text only,
	// while Tokens also covers tool calls and reasoning, so a tool-call-only
	// message shows Chars 0 with Tokens above 0; images are not counted.
	// Replayed steps are not recorded twice, so a crash between a step's
	// session sync and its manifest write leaves that step without a manifest
	// after resume: treat the log as best-effort. A failed write aborts the
	// step, like any other session log write.
	RecordRequestManifest bool
}

// ContextSource names a context source that taints the run when it supplies
// content, unless listed in ContextConfig.TrustedSources; a tainted run needs
// approval for later calls to non-read-only tools.
type ContextSource string

const (
	// ContextSourceRetrieval is retrieval evidence.
	ContextSourceRetrieval ContextSource = "retrieval"
	// ContextSourceMemory is long-term memory recall.
	ContextSourceMemory ContextSource = "memory"
	// ContextSourceToolContext is AdditionalContext appended to tool results by
	// post-call hooks.
	ContextSourceToolContext ContextSource = "tool-context"
)

var contextSources = []ContextSource{ContextSourceRetrieval, ContextSourceMemory, ContextSourceToolContext}

// HooksConfig holds native tool-loop extension hooks.
type HooksConfig struct {
	PreStep           []HookRule[PreStepHook]      `json:"-"`
	ToolFilters       []HookRule[ToolFilterHook]   `json:"-"`
	RequestHooks      []HookRule[RequestHook]      `json:"-"`
	RequestErrorHooks []HookRule[RequestErrorHook] `json:"-"`
	ResponseHooks     []HookRule[ResponseHook]     `json:"-"`
	TurnStopping      []HookRule[TurnStoppingHook] `json:"-"`
}

// OutputConfig holds output format instructions and final output validators.
type OutputConfig struct {
	// OutputFormat specifies the LLM output format. Supported values:
	// OutputFormatDefault (default), OutputFormatPlainText,
	// OutputFormatMarkdown, OutputFormatJSON, and OutputFormatCustom; Build
	// rejects any other value.
	OutputFormat OutputFormat
	// CustomOutputPrompt is the custom output format prompt. It takes effect
	// only when OutputFormat is OutputFormatCustom, which requires it to be
	// non-blank.
	CustomOutputPrompt string
	// OutputValidators validates final agent outputs before returning or streaming Done.
	OutputValidators []OutputValidator `json:"-"`
}

// agentConfig 是 builder 内部统一持有的只读配置快照，匿名嵌入 6 个语义配置组以保持字段单一真相源。
type agentConfig struct {
	IdentityConfig
	LoopConfig
	ModelConfig
	ContextConfig
	HooksConfig
	OutputConfig

	// images 是 Spec.Images 配置的解析器与策略。
	images *imageConfig
}

func (c *agentConfig) persistTimeout() time.Duration {
	if c.PersistTimeout > 0 {
		return c.PersistTimeout
	}
	return shared.DefaultInboxWriteTimeout
}

// reachedIterations reports whether rounds model rounds use up MaxIterations;
// it is never true when MaxIterations is 0 (unlimited).
func (c *agentConfig) reachedIterations(rounds int) bool {
	return c.MaxIterations > 0 && rounds >= c.MaxIterations
}

// validateLimits rejects out-of-range caller-owned limits and unknown output formats.
func (c *agentConfig) validateLimits() error {
	var errs []error
	for _, v := range []struct {
		name string
		bad  bool
	}{
		{"max_iterations", c.MaxIterations < 0},
		{"timeout", c.Timeout < 0},
		{"persist_timeout", c.PersistTimeout < 0},
		{"parallel_tool_calls", c.ParallelToolCalls < 0},
		{"empty_answer_retries", c.EmptyAnswerRetries < 0},
		{"interrupted_model_resends", c.InterruptedModelResends < 0},
		{"max_request_recoveries", c.MaxRequestRecoveries < 0},
		{"max_tokens", c.MaxTokens < 0},
	} {
		if v.bad {
			errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "%s: %s: %s", "builder", v.name, "must not be negative"))
		}
	}
	// 各厂商取值上限不同（Anthropic 为 1），这里只拦明显越界值，细分范围由客户端校验。
	if c.TemperatureSet && !(c.Temperature >= 0 && c.Temperature <= 2) {
		errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "%s: %s: %s", "builder", "temperature", "must be within [0, 2]"))
	}
	switch {
	case c.OutputFormat == OutputFormatCustom:
		if strings.TrimSpace(c.CustomOutputPrompt) == "" {
			errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "OutputFormatCustom 需要非空的 CustomOutputPrompt"))
		}
	case c.OutputFormat != OutputFormatDefault && outputFormatPrompts[c.OutputFormat] == "":
		errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "未知输出格式 %q", c.OutputFormat))
	}
	for _, src := range c.TrustedSources {
		if !slices.Contains(contextSources, src) {
			errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "未知上下文来源 %q", src))
		}
	}
	return errors.Join(errs...)
}

func defaultAgentConfig() *agentConfig {
	return &agentConfig{
		IdentityConfig: IdentityConfig{
			SessionID: "session-" + uuid.NewString(),
			Verbose:   false,
		},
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
