package builder

import (
	"context"
	"fmt"

	shared "github.com/kart-io/goagent/constants"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
)

// 快速构建函数
// 本文件包含快速创建预配置 Agent 的便捷函数

// quickSpec 给预设 Agent 显式带上限额默认值，预设行为不变。
func quickSpec(llmClient llm.Client) Spec {
	return Spec{
		Client: llmClient,
		Loop: LoopConfig{
			MaxIterations: shared.DefaultAgentMaxIterations,
			Timeout:       shared.DefaultAgentExecutionTimeout,
		},
	}
}

// presetRetrieval 是 RAGAgent 沿用的检索篇数与字数上限。
var presetRetrieval = RetrievalConfig{MaxDocuments: 4, MaxContextRunes: 12000}

// QuickAgent creates a simple agent with minimal configuration.
func QuickAgent(ctx context.Context, llmClient llm.Client, systemPrompt string) (*ConfigurableAgent, error) {
	spec := quickSpec(llmClient)
	spec.SystemPrompt = systemPrompt
	return Build(ctx, spec)
}

// RAGAgent creates a retrieval-grounded agent using retriever. A nil retriever
// builds a prompt-only RAG preset without automatic retrieval.
func RAGAgent(ctx context.Context, llmClient llm.Client, retriever interfaces.DocumentRetriever) (*ConfigurableAgent, error) {
	spec := ConfigureForRAG(quickSpec(llmClient))
	spec.SystemPrompt = "You are a helpful assistant. Answer questions based on the provided context."
	spec.Metadata = map[string]any{"type": "rag"}
	if retriever == nil {
		return Build(ctx, spec)
	}
	if isNilValue(retriever) {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "%s: %s: %s", "builder", "retriever", "retriever must not be a typed nil")
	}
	spec.Retriever = retriever
	spec.Retrieval = presetRetrieval
	return Build(ctx, spec)
}

// ChatAgent creates a preconfigured chatbot agent.
func ChatAgent(ctx context.Context, llmClient llm.Client, userName string) (*ConfigurableAgent, error) {
	spec := ConfigureForChatbot(quickSpec(llmClient))
	spec.SystemPrompt = fmt.Sprintf("You are a helpful assistant chatting with %s.", userName)
	spec.Metadata = map[string]any{
		"type":      "chatbot",
		"user_name": userName,
	}
	return Build(ctx, spec)
}
