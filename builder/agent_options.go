package builder

import (
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/state"
)

// Agent 核心配置方法
// 本文件包含 AgentBuilder 的核心 Agent 配置方法
//
// API 分层说明：
// - [Simple]: 日常 API，覆盖 80% 使用场景（5-8 个方法）
// - [Core]: 标准 API，覆盖 95% 使用场景（15-20 个方法）
// - [Advanced]: 完整 API，覆盖所有场景（30+ 个方法）

// WithSystemPrompt sets the system prompt.
//
// [Simple] The most commonly used option; it defines the agent's role and
// behavior.
//
// Example:
//
//	agent, _ := builder.NewSimpleBuilder(llm).
//	    WithSystemPrompt("You are a friendly assistant").
//	    Build()
func (b *AgentBuilder) WithSystemPrompt(prompt string) *AgentBuilder {
	b.systemPrompt = prompt
	return b
}

// WithState sets the agent's unified state.
//
// [Advanced] The default is state.NewUnifiedState with an empty goal anchor;
// pass a state built with state.NewUnifiedState(anchor) to carry the host's
// goal; Build rejects a zero-value UnifiedState. Each execution binds
// st.Mechanical to the context for tool parameter binding. A mechanical state
// bound by the host is rejected; one bound by an outer agent is shadowed.
func (b *AgentBuilder) WithState(st *state.UnifiedState) *AgentBuilder {
	b.state = st
	return b
}

// WithCallbacks adds callbacks for monitoring.
//
// [Core] Standard option for observing agent execution (logging, metrics,
// debugging).
//
// Example:
//
//	agent, _ := builder.NewSimpleBuilder(llm).
//	    WithSystemPrompt("...").
//	    WithCallbacks(core.NewStdoutCallback(true)).
//	    Build()
func (b *AgentBuilder) WithCallbacks(callbacks ...core.Callback) *AgentBuilder {
	b.callbacks = append(b.callbacks, callbacks...)
	return b
}

// WithErrorHandler sets a custom error handler.
//
// [Core] Standard option for custom error handling logic (for example, retry or
// fallback).
func (b *AgentBuilder) WithErrorHandler(handler func(error) error) *AgentBuilder {
	b.errorHandler = handler
	return b
}

// WithMetadata adds metadata to the agent.
//
// [Advanced] Used to store custom key-value data.
func (b *AgentBuilder) WithMetadata(key string, value interface{}) *AgentBuilder {
	b.metadata[key] = value
	return b
}
