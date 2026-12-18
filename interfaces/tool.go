package interfaces

import (
	"context"
	"time"
)

// DangerLevel classifies the operational risk of invoking a tool.
type DangerLevel string

const (
	// DangerLow indicates read-only or low-impact operations.
	DangerLow DangerLevel = "low"
	// DangerMedium indicates reversible or bounded state changes.
	DangerMedium DangerLevel = "medium"
	// DangerHigh indicates irreversible or externally visible side effects.
	DangerHigh DangerLevel = "high"
	// DangerCritical indicates privileged operations requiring strict gates.
	DangerCritical DangerLevel = "critical"
)

// ToolMetadata declares governance, concurrency, durability, and recovery
// semantics of a tool in one immutable descriptor.
type ToolMetadata struct {
	// Version is a descriptive version for observation and certification; it
	// never affects durable replay.
	Version string `json:"version,omitempty"`
	// IntentVersion is the durable intent version folded into journaled
	// intents. Change it only when replaying records of the old version would
	// be wrong: a change refuses pending and completed records.
	IntentVersion string `json:"intent_version,omitempty"`
	ReadOnly      bool   `json:"read_only,omitzero"`
	Idempotent    bool   `json:"idempotent,omitzero"`
	// ConcurrentSafe declares that Invoke may run concurrently with other
	// calls of the same turn and limits its own concurrency. It only permits
	// concurrency; the builder also needs Loop.ParallelToolCalls >= 2.
	ConcurrentSafe bool `json:"concurrent_safe,omitzero"`
	// RequiresFreshState declares that the tool must not run on stale bound
	// state. A Dispatcher requires input bindings for it and, after admission
	// and approval, aborts the call if an injected cell is gone, expired or
	// replaced by another version.
	RequiresFreshState bool `json:"requires_fresh_state,omitzero"`
	// EmitsEvents declares that Invoke emits the tool lifecycle observe events
	// (tool_start, tool_end, tool_error, tool_replayed) itself, so Builder
	// does not record them a second time.
	EmitsEvents bool `json:"emits_events,omitzero"`
	// DurableCalls declares that Invoke journals ToolInput.CallID under the
	// host execution key and store, preserving child keys and replaying
	// completed results. Dispatcher.Tools sets it; a bare Tool implies no
	// recovery.
	DurableCalls bool `json:"durable_calls,omitzero"`
	// ReturnArgErrors declares that Invoke returns invalid model-supplied
	// arguments to the model as a result for correction, so the host does not
	// validate them beforehand. It is a derived projection of
	// tools.DispatchConfig.ReturnArgumentErrors, which is its single source;
	// Dispatcher.Tools sets it and callers should not configure it separately.
	ReturnArgErrors bool `json:"return_arg_errors,omitzero"`
	// Interruptible declares that Invoke may call durable.Await
	// mid-execution. It requires IntentVersion and excludes an explicit
	// durable policy. Resuming reruns the whole tool, so side effects before
	// Await that were not recorded via durable.Do are repeated.
	Interruptible bool `json:"interruptible,omitzero"`
	// Remote marks a tool executed by another process or service, such as
	// an MCP or A2A remote. Its self-reported Danger, ReadOnly and
	// PermissionScope are untrusted: a Dispatcher treats it as DangerHigh,
	// not read-only, without a permission scope and with UntrustedOutput
	// unless DispatchConfig.MetadataOverrides registers it.
	Remote           bool        `json:"remote,omitzero"`
	Danger           DangerLevel `json:"danger_level,omitempty"`
	PermissionScope  string      `json:"permission_scope,omitempty"`
	RollbackStrategy string      `json:"rollback_strategy,omitempty"`
	// UntrustedOutput marks results that come from sources outside the
	// host's control, such as web pages, search results or mail. After such a
	// result enters the context, the Dispatcher asks for approval before any
	// tool that is not ReadOnly runs. A tool can only mark itself untrusted;
	// DispatchConfig.MetadataOverrides is the only way to clear it.
	UntrustedOutput bool `json:"untrusted_output,omitzero"`
	// Timeout replaces DispatchConfig.Timeout for calls through the
	// Dispatcher when positive; 0 keeps the Dispatcher default.
	Timeout time.Duration `json:"timeout,omitzero"`
}

// DescribedTool is implemented by tools that declare ToolMetadata. A tool
// that does not implement it has zero-value metadata. Wrappers must forward
// the wrapped tool's Descriptor.
type DescribedTool interface {
	Tool
	Descriptor() ToolMetadata
}

// DescribeTool returns tool's ToolMetadata, or the zero value when tool is nil
// or does not implement DescribedTool.
func DescribeTool(tool Tool) ToolMetadata {
	if described, ok := tool.(DescribedTool); ok {
		return described.Descriptor()
	}
	return ToolMetadata{}
}

// Tool represents an executable tool that an agent can call.
//
// All tool implementations should implement this interface.
//
// Implementations:
//   - tools.BaseTool - base implementation with common functionality
//   - tools/compute/* - compute tools
//   - tools/http/* - HTTP request tools
//   - tools/search/* - search tools
//   - tools/shell/* - shell execution tools
//
// See tools/tool.go for the base implementation.
type Tool interface {
	// Name 返回工具标识符
	//
	// 名称应在工具注册表中唯一，并遵循命名约定
	// （小写字母，下划线分隔）
	Name() string

	// Description 返回工具的功能描述
	//
	// 此描述供 LLM 理解何时以及如何使用工具
	// 应当清晰简洁
	Description() string

	// Invoke 使用给定输入执行工具
	//
	// 工具应处理输入参数并返回结果
	// 如果执行失败则返回错误
	Invoke(ctx context.Context, input *ToolInput) (*ToolOutput, error)

	// ArgsSchema 返回工具的输入模式（JSON Schema 格式）
	//
	// 此模式定义工具接受的参数结构
	// LLM 使用它生成有效的工具调用
	//
	// 示例模式：
	//   {
	//     "type": "object",
	//     "properties": {
	//       "query": {"type": "string", "description": "搜索查询"}
	//     },
	//     "required": ["query"]
	//   }
	ArgsSchema() string
}

// ValidatableTool is an optional interface a tool can implement to provide
// custom input validation logic.
//
// If a tool implements this interface, the validator calls Validate before
// executing the tool, allowing more complex validation than a JSON schema
// alone.
//
// In the example implementation, agentErrors is the import alias for
// github.com/kart-io/goagent/errors:
//
//	func (t *MyTool) Validate(ctx context.Context, input *ToolInput) error {
//	    // Custom validation logic
//	    if val, ok := input.Args["amount"].(float64); ok && val < 0 {
//	        return agentErrors.New(agentErrors.KindInvalidInput, "amount must be non-negative")
//	    }
//	    return nil
//	}
type ValidatableTool interface {
	Tool

	// Validate 在执行前验证工具输入
	//
	// 如果输入无效则返回错误，错误消息应清楚描述输入的问题
	Validate(ctx context.Context, input *ToolInput) error
}

// ToolInput represents tool execution input.
//
// It contains all the information needed to execute a tool, including the
// arguments and metadata for tracing and debugging.
type ToolInput struct {
	// CallID is a host-owned stable child operation ID. Multiple effects in one
	// durable node require distinct IDs; never read this from model arguments.
	CallID string `json:"call_id,omitempty"`
	// ExecutionKey is supplied by the host/execution context, never inferred from
	// model arguments. Effect services must implement idempotency with this key
	// or a stronger business ID. Empty means execution is not durably identified.
	ExecutionKey string `json:"execution_key,omitempty"`

	// Args contains the tool's input arguments.
	//
	// The structure of Args should match the tool's ArgsSchema. Numbers from the
	// model are generally float64; large integers and high-precision decimals that
	// float64 cannot represent are json.Number (see tools/toolargs).
	Args map[string]interface{} `json:"args"`

	// CallerID identifies the caller of the tool.
	//
	// Optional; used for authorization and auditing.
	CallerID string `json:"caller_id,omitempty"`

	// TraceID is used for distributed tracing.
	//
	// Optional; helps track tool execution across systems.
	TraceID string `json:"trace_id,omitempty"`
}

// ToolOutput represents tool execution output.
//
// It contains the tool's execution result along with status information and
// metadata.
type ToolOutput struct {
	// Result contains the tool's output data.
	//
	// The type depends on the tool; common types:
	//   - string: text output
	//   - map[string]interface{}: structured data
	//   - []byte: binary data
	Result interface{} `json:"result"`

	// Success reports whether the tool executed successfully.
	//
	// It is true if the tool completed without error, false otherwise.
	Success bool `json:"success"`

	// Error contains the error message (when Success is false).
	//
	// It is an empty string when Success is true.
	Error string `json:"error,omitempty"`

	// Metadata contains additional information about the execution.
	//
	// Optional; it may include:
	//   - execution_time: tool run duration
	//   - retries: number of retries
	//   - cost: API call cost (for external services)
	Metadata map[string]interface{} `json:"metadata,omitempty"`

	// AdditionalContext is appended by post-call hooks; Builder appends it to this
	// call's tool message and, unless builder.ContextSourceToolContext is trusted, taints
	// the run. A return_direct answer excludes it.
	AdditionalContext []string `json:"additional_context,omitempty"`

	// Labels carries data source and trust labels. A result labeled
	// trust=untrusted taints the run like a tool with UntrustedOutput, and
	// source names where it came from; the Dispatcher sets both on results of
	// untrusted tools. A label cannot mark a result trusted.
	Labels map[string]string `json:"labels,omitempty"`
}

// ToolCall represents a record of a tool call.
//
// It is used for logging, auditing, and debugging, and captures the full
// context of a tool call.
type ToolCall struct {
	// ID is the unique identifier of this tool call.
	//
	// It is used to correlate calls in logs and traces.
	ID string `json:"id"`

	// ToolName is the name of the called tool.
	ToolName string `json:"tool_name"`

	// Args are the arguments passed to the tool.
	Args map[string]interface{} `json:"args"`

	// Result is the tool's output.
	//
	// It may be nil if the call is still in progress.
	Result *ToolOutput `json:"result,omitzero"`

	// Error contains the error information when the call fails.
	//
	// It is an empty string when the call succeeds.
	Error string `json:"error,omitempty"`

	// StartTime is when the tool call started (Unix timestamp).
	StartTime int64 `json:"start_time"`

	// EndTime is when the tool call completed (Unix timestamp).
	//
	// It is zero if the call is still in progress.
	EndTime int64 `json:"end_time,omitzero"`

	// Metadata contains additional context about the call.
	//
	// It may include caller information, trace IDs, and so on.
	Metadata map[string]interface{} `json:"metadata,omitempty"`
}
