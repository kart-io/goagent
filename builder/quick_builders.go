package builder

import (
	"context"
	"fmt"
	"time"

	shared "github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/middleware"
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
		Config: AgentConfig{
			MaxIterations: shared.DefaultAgentMaxIterations,
			Timeout:       shared.DefaultAgentExecutionTimeout,
		},
	}
}

// presetRetrieval 是 RAGAgent 沿用的检索篇数与字数上限。
var presetRetrieval = RetrievalConfig{MaxDocuments: 4, MaxContextRunes: 12000}

// QuickAgent creates a simple agent with minimal configuration.
func QuickAgent(llmClient llm.Client, systemPrompt string) (*ConfigurableAgent, error) {
	spec := quickSpec(llmClient)
	spec.SystemPrompt = systemPrompt
	return Build(context.Background(), spec)
}

// RAGAgent creates a retrieval-grounded agent. It accepts a DocumentRetriever,
// a retriever exposing Retrieve, or a VectorStore (top 4 results).
// A nil retriever preserves the legacy prompt-only preset.
func RAGAgent(llmClient llm.Client, retriever interface{}) (*ConfigurableAgent, error) {
	spec := ConfigureForRAG(quickSpec(llmClient))
	spec.SystemPrompt = "You are a helpful assistant. Answer questions based on the provided context."
	spec.Metadata = map[string]any{"type": "rag"}
	if retriever == nil {
		return Build(context.Background(), spec)
	}
	if isNilRetriever(retriever) {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "%s: %s: %s", "builder", "retriever", "retriever must not be a typed nil")
	}
	switch r := retriever.(type) {
	case interfaces.DocumentRetriever:
		spec.Retriever = r
		spec.Retrieval = presetRetrieval
	case interface {
		Retrieve(context.Context, string) ([]*interfaces.Document, error)
	}:
		spec.Retriever = documentRetrieverFunc(r.Retrieve)
		spec.Retrieval = presetRetrieval
	case interfaces.VectorStore:
		spec.Retriever = documentRetrieverFunc(func(ctx context.Context, query string) ([]*interfaces.Document, error) {
			return r.SimilaritySearch(ctx, query, 4)
		})
		spec.Retrieval = presetRetrieval
	default:
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "%s: %s: %s", "builder", "retriever", "expected DocumentRetriever, Retrieve method, or VectorStore")
	}
	return Build(context.Background(), spec)
}

// ChatAgent creates a preconfigured chatbot agent.
func ChatAgent(llmClient llm.Client, userName string) (*ConfigurableAgent, error) {
	spec := ConfigureForChatbot(quickSpec(llmClient))
	spec.SystemPrompt = fmt.Sprintf("You are a helpful assistant chatting with %s.", userName)
	spec.Metadata = map[string]any{
		"type":      "chatbot",
		"user_name": userName,
	}
	return Build(context.Background(), spec)
}

// AnalysisAgent creates a preconfigured data analysis agent.
func AnalysisAgent(llmClient llm.Client, dataSource interface{}) (*ConfigurableAgent, error) {
	spec := ConfigureForAnalysis(quickSpec(llmClient))
	spec.SystemPrompt = "You are a data analysis expert. Analyze data thoroughly and provide structured, accurate insights."
	spec.Metadata = map[string]any{
		"type":             "analysis",
		"data_source_type": fmt.Sprintf("%T", dataSource),
		"data_source":      dataSource,
	}
	return Build(context.Background(), spec)
}

// WorkflowAgent creates a preconfigured workflow orchestration agent.
func WorkflowAgent(llmClient llm.Client, workflows map[string]interface{}) (*ConfigurableAgent, error) {
	spec := quickSpec(llmClient)
	spec.SystemPrompt = "You are a workflow orchestrator. Execute tasks systematically, validate results, and handle errors gracefully."
	spec.Config.MaxIterations = 15
	spec.Middleware = []middleware.Middleware{
		middleware.NewLoggingMiddleware(nil),
		middleware.NewCircuitBreakerMiddleware(5, 30*time.Second),
		middleware.NewValidationMiddleware(func(req *middleware.MiddlewareRequest) error {
			if req.Input == nil {
				return agentErrors.Newf(agentErrors.KindInvalidInput, "%s: %s: %s", "workflow", "input", "workflow input cannot be nil")
			}
			return nil
		}),
	}
	spec.Metadata = map[string]any{
		"type":      "workflow",
		"workflows": workflows,
	}
	return Build(context.Background(), spec)
}

// MonitoringAgent creates a preconfigured monitoring agent.
func MonitoringAgent(llmClient llm.Client, checkInterval time.Duration) (*ConfigurableAgent, error) {
	spec := quickSpec(llmClient)
	spec.SystemPrompt = "You are a system monitoring expert. Observe metrics, detect anomalies, and alert on issues promptly."
	spec.Config.MaxIterations = 100
	spec.Config.Temperature = 0.3
	spec.Config.TemperatureSet = true
	spec.Middleware = []middleware.Middleware{
		middleware.NewRateLimiterMiddleware(60, time.Minute),
		middleware.NewTimingMiddleware(),
	}
	spec.Metadata = map[string]any{
		"type":           "monitoring",
		"check_interval": checkInterval.String(),
	}
	return Build(context.Background(), spec)
}

// ResearchAgent creates a preconfigured research and information-gathering
// agent.
func ResearchAgent(llmClient llm.Client, sources []string) (*ConfigurableAgent, error) {
	spec := quickSpec(llmClient)
	spec.SystemPrompt = "You are a research expert. Gather information from multiple sources, synthesize findings, and provide comprehensive, well-cited reports."
	spec.Config.MaxTokens = 4000
	spec.Config.Temperature = 0.5
	spec.Config.TemperatureSet = true
	spec.Config.MaxIterations = 15
	spec.Middleware = []middleware.Middleware{
		middleware.NewTimingMiddleware(),
	}
	spec.Metadata = map[string]any{
		"type":          "research",
		"sources_count": len(sources),
		"sources":       sources,
	}
	return Build(context.Background(), spec)
}
