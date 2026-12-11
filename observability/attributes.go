package observability

// Standard OpenTelemetry attribute keys shared by AgentTracer and AgentMetrics.
const (
	AttrAgentName       = "agent.name"
	AttrAgentType       = "agent.type"
	AttrToolName        = "tool.name"
	AttrToolType        = "tool.type"
	AttrLLMModel        = "llm.model"
	AttrLLMProvider     = "llm.provider"
	AttrLLMTokens       = "llm.tokens"
	AttrMemoryOperation = "memory.operation"
	AttrMemoryType      = "memory.type"
	AttrMemorySize      = "memory.size"
	AttrChainName       = "chain.name"
	AttrChainSteps      = "chain.steps"
	AttrErrorType       = "error.type"
	AttrErrorMessage    = "error.message"
	AttrSuccess         = "success"
)

// Standard OpenTelemetry span names emitted by AgentTracer.
const (
	SpanAgentExecute = "agent.execute"
	SpanToolCall     = "tool.call"
	SpanLLMCall      = "llm.call"
	SpanMemoryAccess = "memory.access"
	SpanChainExecute = "chain.execute"
)
