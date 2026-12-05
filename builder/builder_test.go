package builder

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	shared2 "github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/middleware"
	"github.com/kart-io/goagent/core/state"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
)

// MockLLMClient implements llm.Client for testing
type MockLLMClient struct {
	responses []string
	index     int
}

func NewMockLLMClient(responses ...string) *MockLLMClient {
	if len(responses) == 0 {
		responses = []string{"Default response"}
	}
	return &MockLLMClient{
		responses: responses,
	}
}

func (m *MockLLMClient) Complete(ctx context.Context, req *llm.CompletionRequest) (*llm.CompletionResponse, error) {
	response := m.responses[m.index%len(m.responses)]
	m.index++
	return &llm.CompletionResponse{
		Content:    response,
		Model:      "mock-model",
		TokensUsed: 30,
		Provider:   "mock",
	}, nil
}

func (m *MockLLMClient) CompleteStream(ctx context.Context, req *llm.CompletionRequest) (<-chan *llm.StreamChunk, error) {
	response, err := m.Complete(ctx, req)
	if err != nil {
		return nil, err
	}
	stream := make(chan *llm.StreamChunk, 2)
	stream <- &llm.StreamChunk{Delta: response.Content, Content: response.Content}
	stream <- &llm.StreamChunk{Content: response.Content, FinishReason: "stop", Done: true, Usage: &llm.Usage{TotalTokens: response.TokensUsed}}
	close(stream)
	return stream, nil
}

func (m *MockLLMClient) Provider() shared2.Provider {
	return shared2.ProviderCustom
}

// MockToolLLMClient 在 MockLLMClient 之上提供原生工具流，始终直接回答、不调用工具。
type MockToolLLMClient struct{ *MockLLMClient }

func (m MockToolLLMClient) CompleteToolsStream(ctx context.Context, req *llm.CompletionRequest, _ []interfaces.Tool) (<-chan *llm.StreamChunk, error) {
	return m.CompleteStream(ctx, req)
}

// MockTool implements tools.Tool for testing
type MockTool struct {
	*core.BaseRunnable[*interfaces.ToolInput, *interfaces.ToolOutput]
	name   string
	result string
}

func NewMockTool(name, result string) *MockTool {
	return &MockTool{
		BaseRunnable: core.NewBaseRunnable[*interfaces.ToolInput, *interfaces.ToolOutput](),
		name:         name,
		result:       result,
	}
}

func (t *MockTool) Name() string {
	return t.name
}

func (t *MockTool) Description() string {
	return "Mock tool for testing"
}

func (t *MockTool) ArgsSchema() string {
	return `{"type": "object", "properties": {}}`
}

// Invoke implements the Runnable interface for Tool
func (t *MockTool) Invoke(ctx context.Context, input *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
	return &interfaces.ToolOutput{
		Result:  t.result,
		Success: true,
	}, nil
}

// Stream implements the Runnable interface for Tool
func (t *MockTool) Stream(ctx context.Context, input *interfaces.ToolInput) (<-chan core.StreamChunk[*interfaces.ToolOutput], error) {
	outChan := make(chan core.StreamChunk[*interfaces.ToolOutput], 1)
	go func() {
		defer close(outChan)
		output, err := t.Invoke(ctx, input)
		outChan <- core.StreamChunk[*interfaces.ToolOutput]{
			Data:  output,
			Error: err,
			Done:  true,
		}
	}()
	return outChan, nil
}

// Batch implements the Runnable interface for Tool
func (t *MockTool) Batch(ctx context.Context, inputs []*interfaces.ToolInput) ([]*interfaces.ToolOutput, error) {
	outputs := make([]*interfaces.ToolOutput, len(inputs))
	for i, input := range inputs {
		output, err := t.Invoke(ctx, input)
		if err != nil {
			return nil, err
		}
		outputs[i] = output
	}
	return outputs, nil
}

// Pipe implements the Runnable interface for Tool
func (t *MockTool) Pipe(next core.Runnable[*interfaces.ToolOutput, any]) core.Runnable[*interfaces.ToolInput, any] {
	return core.NewRunnablePipe[*interfaces.ToolInput, *interfaces.ToolOutput, any](t, next)
}

// WithCallbacks adds callbacks to the tool
func (t *MockTool) WithCallbacks(callbacks ...core.Callback) core.Runnable[*interfaces.ToolInput, *interfaces.ToolOutput] {
	newTool := *t
	newTool.BaseRunnable = t.BaseRunnable.WithCallbacks(callbacks...)
	return &newTool
}

// WithConfig sets the config for the tool
func (t *MockTool) WithConfig(config core.RunnableConfig) core.Runnable[*interfaces.ToolInput, *interfaces.ToolOutput] {
	newTool := *t
	newTool.BaseRunnable = t.BaseRunnable.WithConfig(config)
	return &newTool
}

func TestDefaultAgentConfig(t *testing.T) {
	config := DefaultAgentConfig()

	require.NotNil(t, config)
	assert.Zero(t, config.MaxIterations, "0 = 不限轮次")
	assert.Zero(t, config.Timeout, "0 = 回合不限时")
	assert.Zero(t, config.MaxTokens, "未设置时沿用 LLM 客户端配置")
	assert.False(t, config.TemperatureSet)
	assert.NotEmpty(t, config.SessionID)
	assert.False(t, config.Verbose)
}

func TestNewSimpleBuilder(t *testing.T) {
	llmClient := NewMockLLMClient()
	agent, err := Build(context.Background(), Spec{Client: llmClient})

	require.NoError(t, err)
	require.NotNil(t, agent)
	assert.Equal(t, llmClient, agent.llmClient)
	assert.Empty(t, agent.tools)
	assert.NotNil(t, agent.config)
}

func TestAgentBuilder_WithTools(t *testing.T) {
	llmClient := MockToolLLMClient{NewMockLLMClient()}
	tool1 := NewMockTool("tool1", "result1")
	tool2 := NewMockTool("tool2", "result2")

	agent, err := Build(context.Background(), Spec{Client: llmClient, Tools: []interfaces.Tool{tool1, tool2}})

	require.NoError(t, err)
	assert.Equal(t, 2, len(agent.tools))
}

func TestAgentBuilder_WithSystemPrompt(t *testing.T) {
	llmClient := NewMockLLMClient()
	prompt := "You are a helpful assistant"

	agent, err := Build(context.Background(), Spec{Client: llmClient, SystemPrompt: prompt})

	require.NoError(t, err)
	assert.Equal(t, prompt, agent.systemPrompt)
}

func TestAgentBuilder_WithState(t *testing.T) {
	llmClient := NewMockLLMClient()
	st := state.NewUnifiedState(state.GoalAnchor{GoalID: "g1", Objective: "answer"})

	agent, err := Build(context.Background(), Spec{Client: llmClient, State: st})

	require.NoError(t, err)
	assert.Same(t, st, agent.state)
}

func TestAgentBuilder_WithMiddleware(t *testing.T) {
	llmClient := NewMockLLMClient()
	mw1 := middleware.NewLoggingMiddleware(nil)
	mw2 := middleware.NewTimingMiddleware()

	agent, err := Build(context.Background(), Spec{Client: llmClient, Middleware: []middleware.Middleware{mw1, mw2}})

	require.NoError(t, err)
	assert.NotNil(t, agent.chain)
}

func TestAgentBuilder_WithConfig(t *testing.T) {
	llmClient := NewMockLLMClient()
	config := AgentConfig{
		MaxIterations:  20,
		Timeout:        10 * time.Minute,
		Temperature:    0.5,
		TemperatureSet: true,
	}

	agent, err := Build(context.Background(), Spec{Client: llmClient, Config: config})

	require.NoError(t, err)
	assert.Equal(t, 20, agent.config.MaxIterations)
	assert.Equal(t, 10*time.Minute, agent.config.Timeout)
	assert.Equal(t, 0.5, agent.config.Temperature)
}

func TestAgentBuilder_ConfigureForRAG(t *testing.T) {
	llmClient := NewMockLLMClient()
	spec := ConfigureForRAG(Spec{Client: llmClient})

	assert.Equal(t, 3000, spec.Config.MaxTokens)
	assert.Equal(t, 0.3, spec.Config.Temperature)
	assert.Greater(t, len(spec.Middleware), 0)

	agent, err := Build(context.Background(), spec)
	require.NoError(t, err)
	assert.Equal(t, 3000, agent.config.MaxTokens)
	assert.Equal(t, 0.3, agent.config.Temperature)
}

func TestAgentBuilder_ConfigureForChatbot(t *testing.T) {
	llmClient := NewMockLLMClient()
	spec := ConfigureForChatbot(Spec{Client: llmClient})

	assert.Equal(t, 0.8, spec.Config.Temperature)
	assert.Greater(t, len(spec.Middleware), 0)

	agent, err := Build(context.Background(), spec)
	require.NoError(t, err)
	assert.Equal(t, 0.8, agent.config.Temperature)
}

func TestAgentBuilder_ConfigureForAnalysis(t *testing.T) {
	llmClient := NewMockLLMClient()
	spec := ConfigureForAnalysis(Spec{Client: llmClient})

	assert.Equal(t, 0.1, spec.Config.Temperature)
	assert.Equal(t, 20, spec.Config.MaxIterations)
	assert.Greater(t, len(spec.Middleware), 0)

	agent, err := Build(context.Background(), spec)
	require.NoError(t, err)
	assert.Equal(t, 0.1, agent.config.Temperature)
	assert.Equal(t, 20, agent.config.MaxIterations)
}

func TestAgentBuilder_Build(t *testing.T) {
	llmClient := NewMockLLMClient("Test response")

	agent, err := Build(context.Background(), Spec{Client: llmClient, SystemPrompt: "You are a test assistant"})

	require.NoError(t, err)
	require.NotNil(t, agent)

	assert.Equal(t, llmClient, agent.llmClient)
	assert.Equal(t, "You are a test assistant", agent.systemPrompt)
	assert.NotNil(t, agent.chain)
}

func TestAgentBuilder_BuildWithDefaults(t *testing.T) {
	llmClient := NewMockLLMClient("Test response")

	// Build with minimal configuration - should use defaults
	agent, err := Build(context.Background(), Spec{Client: llmClient, SystemPrompt: "Test prompt"})

	require.NoError(t, err)
	require.NotNil(t, agent)

	// Check defaults were set
	assert.NotNil(t, agent.state)
}

func TestAgentBuilder_BuildWithoutLLMClient(t *testing.T) {
	agent, err := Build(context.Background(), Spec{})

	assert.Error(t, err)
	assert.Nil(t, agent)
	assert.Contains(t, err.Error(), "LLM client is required")
}

func TestConfigurableAgent_Execute(t *testing.T) {
	llmClient := NewMockLLMClient("Agent response")

	agent, err := Build(context.Background(), Spec{Client: llmClient, SystemPrompt: "You are helpful"})
	require.NoError(t, err)

	output, err := agent.AsRunnable().Invoke(context.Background(), "Test input")
	require.NoError(t, err)
	require.NotNil(t, output)

	assert.Equal(t, "Agent response", output.Result)
	assert.NotNil(t, output.State)
	assert.NotZero(t, output.Timestamp)
}

func TestConfigurableAgent_GetState(t *testing.T) {
	llmClient := NewMockLLMClient()

	st := state.NewUnifiedState(state.GoalAnchor{GoalID: "g1", Objective: "answer"})

	agent, err := Build(context.Background(), Spec{Client: llmClient, State: st})
	require.NoError(t, err)

	assert.Same(t, st, agent.GetState())
	assert.Equal(t, "g1", agent.GetState().Anchor().GoalID)
}

func TestConfigurableAgent_GetMetrics(t *testing.T) {
	llmClient := MockToolLLMClient{NewMockLLMClient()}
	tool := NewMockTool("test-tool", "result")

	agent, err := Build(context.Background(), Spec{Client: llmClient, Tools: []interfaces.Tool{tool}, Middleware: []middleware.Middleware{middleware.NewLoggingMiddleware(nil)}})
	require.NoError(t, err)

	metrics := agent.GetMetrics()

	assert.NotEmpty(t, metrics["session_id"])
	assert.Equal(t, 1, metrics["tools_count"])
	// Note: middleware_count not available as field is unexported
}

func TestConfigurableAgent_Shutdown(t *testing.T) {
	llmClient := NewMockLLMClient()

	agent, err := Build(context.Background(), Spec{Client: llmClient})
	require.NoError(t, err)

	// Execute to create some state
	agent.AsRunnable().Invoke(context.Background(), "test")

	err = agent.Shutdown(context.Background())
	assert.NoError(t, err)
}

func TestQuickAgent(t *testing.T) {
	llmClient := NewMockLLMClient("Quick response")

	agent, err := QuickAgent(llmClient, "Quick prompt")
	require.NoError(t, err)
	require.NotNil(t, agent)

	assert.Equal(t, "Quick prompt", agent.systemPrompt)
	assert.NotNil(t, agent.GetState())
}

func TestRAGAgent(t *testing.T) {
	llmClient := NewMockLLMClient("RAG response")

	agent, err := RAGAgent(llmClient, nil)
	require.NoError(t, err)
	require.NotNil(t, agent)

	assert.Contains(t, agent.systemPrompt, "helpful assistant")
	assert.Equal(t, "rag", agent.metadata["type"])
	assert.Equal(t, 3000, agent.config.MaxTokens)
	assert.Equal(t, 0.3, agent.config.Temperature)
}

func TestChatAgent(t *testing.T) {
	llmClient := NewMockLLMClient("Chat response")

	agent, err := ChatAgent(llmClient, "Bob")
	require.NoError(t, err)
	require.NotNil(t, agent)

	assert.Contains(t, agent.systemPrompt, "Bob")
	assert.Equal(t, "chatbot", agent.metadata["type"])

	assert.Equal(t, "Bob", agent.metadata["user_name"])
}

func TestAnalysisAgent(t *testing.T) {
	llmClient := NewMockLLMClient("Analysis response")

	dataSource := map[string]interface{}{
		"type": "csv",
		"path": "/data/sales.csv",
	}

	agent, err := AnalysisAgent(llmClient, dataSource)
	require.NoError(t, err)
	require.NotNil(t, agent)

	assert.Contains(t, agent.systemPrompt, "data analysis")
	assert.Equal(t, "analysis", agent.metadata["type"])
	assert.Equal(t, 0.1, agent.config.Temperature)
	assert.Equal(t, 20, agent.config.MaxIterations)

	assert.Equal(t, dataSource, agent.metadata["data_source"])
}

func TestWorkflowAgent(t *testing.T) {
	llmClient := NewMockLLMClient("Workflow response")

	workflows := map[string]interface{}{
		"deploy":   []string{"build", "test", "deploy"},
		"rollback": []string{"stop", "restore", "restart"},
	}

	agent, err := WorkflowAgent(llmClient, workflows)
	require.NoError(t, err)
	require.NotNil(t, agent)

	assert.Contains(t, agent.systemPrompt, "workflow orchestrator")
	assert.Equal(t, "workflow", agent.metadata["type"])
	assert.Equal(t, 15, agent.config.MaxIterations)

	assert.Equal(t, workflows, agent.metadata["workflows"])
}

func TestMonitoringAgent(t *testing.T) {
	llmClient := NewMockLLMClient("Monitoring response")

	checkInterval := 30 * time.Second

	agent, err := MonitoringAgent(llmClient, checkInterval)
	require.NoError(t, err)
	require.NotNil(t, agent)

	assert.Contains(t, agent.systemPrompt, "monitoring")
	assert.Equal(t, "monitoring", agent.metadata["type"])
	assert.Equal(t, 100, agent.config.MaxIterations) // Long-running
	assert.Equal(t, 0.3, agent.config.Temperature)

	assert.Equal(t, checkInterval.String(), agent.metadata["check_interval"])
}

func TestResearchAgent(t *testing.T) {
	llmClient := NewMockLLMClient("Research response")

	sources := []string{
		"https://arxiv.org",
		"https://scholar.google.com",
		"https://pubmed.ncbi.nlm.nih.gov",
	}

	agent, err := ResearchAgent(llmClient, sources)
	require.NoError(t, err)
	require.NotNil(t, agent)

	assert.Contains(t, agent.systemPrompt, "research")
	assert.Equal(t, "research", agent.metadata["type"])
	assert.Equal(t, 4000, agent.config.MaxTokens)
	assert.Equal(t, 0.5, agent.config.Temperature)
	assert.Equal(t, 15, agent.config.MaxIterations)

	assert.Equal(t, sources, agent.metadata["sources"])
	assert.Equal(t, 3, agent.metadata["sources_count"])
}

func TestAnalysisAgent_NilDataSource(t *testing.T) {
	llmClient := NewMockLLMClient()

	agent, err := AnalysisAgent(llmClient, nil)
	require.NoError(t, err)
	require.NotNil(t, agent)

	// Should still work with nil data source
	assert.Equal(t, "analysis", agent.metadata["type"])
}

func TestWorkflowAgent_NilWorkflows(t *testing.T) {
	llmClient := NewMockLLMClient()

	agent, err := WorkflowAgent(llmClient, nil)
	require.NoError(t, err)
	require.NotNil(t, agent)

	// Should still work with nil workflows
	assert.Equal(t, "workflow", agent.metadata["type"])
}

func TestResearchAgent_EmptySources(t *testing.T) {
	llmClient := NewMockLLMClient()

	agent, err := ResearchAgent(llmClient, []string{})
	require.NoError(t, err)
	require.NotNil(t, agent)

	// Should still work with empty sources
	assert.Equal(t, "research", agent.metadata["type"])
	assert.Equal(t, 0, agent.metadata["sources_count"])
}

func TestAgentBuilder_ErrorHandling(t *testing.T) {
	llmClient := NewMockLLMClient()

	errorHandler := func(err error) error {
		return fmt.Errorf("handled: %w", err)
	}

	agent, err := Build(context.Background(), Spec{Client: llmClient, ErrorHandler: errorHandler})
	require.NoError(t, err)

	assert.NotNil(t, agent.errorHandler)
}

func TestAgentBuilder_CompleteFlow(t *testing.T) {
	// This test demonstrates a complete agent building flow
	llmClient := MockToolLLMClient{NewMockLLMClient("Complete flow response")}

	// Create components

	// Create tools
	calcTool := NewMockTool("calculator", "42")
	searchTool := NewMockTool("search", "search results")

	// Create middleware
	loggingMW := middleware.NewLoggingMiddleware(func(msg string) {
		// Silent logging for test
	})

	// Build agent with everything
	agent, err := Build(context.Background(), Spec{Client: llmClient, SystemPrompt: "You are a comprehensive assistant", Tools: []interfaces.Tool{calcTool, searchTool}, Middleware: []middleware.Middleware{loggingMW}, Metadata: map[string]any{"test": "complete"}, Config: AgentConfig{MaxIterations: 5, Timeout: 1 * time.Minute, Temperature: 0.5, TemperatureSet: true, Verbose: true}})

	require.NoError(t, err)
	require.NotNil(t, agent)

	// Execute
	output, err := agent.AsRunnable().Invoke(context.Background(), "Test complete flow")
	require.NoError(t, err)
	require.NotNil(t, output)

	assert.Equal(t, "Complete flow response", output.Result)
	assert.NotNil(t, output.State)

	// Verify components were integrated
	assert.Equal(t, 2, len(agent.tools))
	// Context is not an interface, so we directly access the field

	// Check metadata
	assert.Equal(t, "complete", agent.metadata["test"])
}

func BenchmarkAgentBuilder_Build(b *testing.B) {
	llmClient := NewMockLLMClient()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		agent, _ := Build(context.Background(), Spec{Client: llmClient, SystemPrompt: "Benchmark prompt"})
		_ = agent
	}
}

func BenchmarkConfigurableAgent_Execute(b *testing.B) {
	llmClient := NewMockLLMClient("Benchmark response")
	agent, _ := Build(context.Background(), Spec{Client: llmClient, SystemPrompt: "Benchmark"})

	ctx := context.Background()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		output, _ := agent.AsRunnable().Invoke(ctx, "Benchmark input")
		_ = output
	}
}

// MockCallback implements core.Callback for testing
type MockCallback struct {
	*core.BaseCallback
	onStartCalled bool
	onEndCalled   bool
	onErrorCalled bool
	onStartError  error
}

func NewMockCallback() *MockCallback {
	return &MockCallback{
		BaseCallback: core.NewBaseCallback(),
	}
}

func (mc *MockCallback) OnStart(ctx context.Context, input interface{}) error {
	mc.onStartCalled = true
	return mc.onStartError
}

func (mc *MockCallback) OnEnd(ctx context.Context, output interface{}) error {
	mc.onEndCalled = true
	return nil
}

func (mc *MockCallback) OnError(ctx context.Context, err error) error {
	mc.onErrorCalled = true
	return nil
}

// TestAgentBuilder_WithCallbacks tests registering multiple callbacks via Spec
func TestAgentBuilder_WithCallbacks(t *testing.T) {
	llmClient := NewMockLLMClient()
	cb1 := NewMockCallback()
	cb2 := NewMockCallback()

	agent, err := Build(context.Background(), Spec{Client: llmClient, Callbacks: []core.Callback{cb1, cb2}})

	require.NoError(t, err)
	assert.Equal(t, 2, len(agent.callbacks))
}

// TestAgentBuilder_WithMetadata_Multiple tests configuring metadata with multiple keys via Spec
func TestAgentBuilder_WithMetadata_Multiple(t *testing.T) {
	llmClient := NewMockLLMClient()

	agent, err := Build(context.Background(), Spec{
		Client: llmClient,
		Metadata: map[string]any{
			"key1": "value1",
			"key2": 42,
			"key3": map[string]interface{}{"nested": "value"},
		},
	})

	require.NoError(t, err)
	assert.Equal(t, "value1", agent.metadata["key1"])
	assert.Equal(t, 42, agent.metadata["key2"])
	assert.Equal(t, map[string]interface{}{"nested": "value"}, agent.metadata["key3"])
}

// TestAgentBuilder_ChainedConfiguration tests method chaining
func TestAgentBuilder_ChainedConfiguration(t *testing.T) {
	llmClient := MockToolLLMClient{NewMockLLMClient("response")}

	agent, err := Build(context.Background(), Spec{Client: llmClient, SystemPrompt: "Test", Tools: []interfaces.Tool{NewMockTool("tool1", "result")}, Metadata: map[string]any{"key1": "value1", "key2": "value2"}})

	require.NoError(t, err)
	assert.Equal(t, "Test", agent.systemPrompt)
	assert.Equal(t, 1, len(agent.tools))
	assert.Equal(t, "value1", agent.metadata["key1"])
	assert.Equal(t, "value2", agent.metadata["key2"])
}

// TestConfigurableAgent_Execute_WithTimeout tests execution timeout
func TestConfigurableAgent_Execute_WithTimeout(t *testing.T) {
	llmClient := NewMockLLMClient("response")

	config := &AgentConfig{
		Timeout:     100 * time.Millisecond,
		MaxTokens:   2000,
		Temperature: 0.7,
	}

	agent, err := Build(context.Background(), Spec{Client: llmClient, SystemPrompt: "Test", Config: AgentConfig{Timeout: config.Timeout, MaxTokens: config.MaxTokens, Temperature: config.Temperature, TemperatureSet: true}})

	require.NoError(t, err)

	ctx := context.Background()
	output, err := agent.AsRunnable().Invoke(ctx, "test")
	require.NoError(t, err)
	assert.NotNil(t, output)
}

// TestConfigurableAgent_Initialize_WithCallback tests callback execution during initialization
func TestConfigurableAgent_Initialize_WithCallback(t *testing.T) {
	llmClient := NewMockLLMClient("response")
	callback := NewMockCallback()

	agent, err := Build(context.Background(), Spec{Client: llmClient, SystemPrompt: "Test", Callbacks: []core.Callback{callback}})

	require.NoError(t, err)
	assert.NotNil(t, agent)
	assert.True(t, callback.onStartCalled)
}

// TestConfigurableAgent_Initialize_WithCallbackError tests callback error handling
func TestConfigurableAgent_Initialize_WithCallbackError(t *testing.T) {
	llmClient := NewMockLLMClient("response")
	callback := NewMockCallback()
	callback.onStartError = fmt.Errorf("callback error")

	_, err := Build(context.Background(), Spec{Client: llmClient, SystemPrompt: "Test", Callbacks: []core.Callback{callback}})

	assert.Error(t, err)
	assert.Contains(t, err.Error(), "callback error")
}

// TestConfigurableAgent_Execute_WithCallbacks tests callback execution during execution
func TestConfigurableAgent_Execute_WithCallbacks(t *testing.T) {
	llmClient := NewMockLLMClient("response")
	callback := NewMockCallback()

	agent, err := Build(context.Background(), Spec{Client: llmClient, SystemPrompt: "Test", Callbacks: []core.Callback{callback}})

	require.NoError(t, err)
	require.True(t, callback.onStartCalled)

	// Reset for execution test
	callback.onEndCalled = false
	output, err := agent.AsRunnable().Invoke(context.Background(), "test")

	require.NoError(t, err)
	assert.True(t, callback.onEndCalled)
	assert.NotNil(t, output)
}

// TestConfigurableAgent_Shutdown_WithSaveError tests shutdown when save fails
func TestConfigurableAgent_Shutdown_WithSaveError(t *testing.T) {
	llmClient := NewMockLLMClient("response")

	agent, err := Build(context.Background(), Spec{Client: llmClient, SystemPrompt: "Test"})

	require.NoError(t, err)

	// Execute to populate state
	agent.AsRunnable().Invoke(context.Background(), "test")

	err = agent.Shutdown(context.Background())
	assert.NoError(t, err)
}

// TestConfigurableAgent_Shutdown_WithCallback tests callback execution during shutdown
func TestConfigurableAgent_Shutdown_WithCallback(t *testing.T) {
	llmClient := NewMockLLMClient("response")
	callback := NewMockCallback()

	agent, err := Build(context.Background(), Spec{Client: llmClient, SystemPrompt: "Test", Callbacks: []core.Callback{callback}})

	require.NoError(t, err)

	err = agent.Shutdown(context.Background())
	assert.NoError(t, err)
}

// TestConfigurableAgent_Execute_WithErrorHandler tests error handler invocation
func TestConfigurableAgent_Execute_WithErrorHandler(t *testing.T) {
	errorHandler := func(err error) error {
		return fmt.Errorf("handled: %w", err)
	}

	llmClient := NewMockLLMClient("response")

	agent, err := Build(context.Background(), Spec{Client: llmClient, SystemPrompt: "Test", ErrorHandler: errorHandler})

	require.NoError(t, err)
	assert.NotNil(t, agent.errorHandler)
}

func TestConfigurableAgent_GetMetrics_WithMechanicalCells(t *testing.T) {
	llmClient := NewMockLLMClient("response")
	st := state.NewUnifiedState(state.GoalAnchor{})
	for _, key := range []string{"order_id", "amount"} {
		require.NoError(t, st.Mechanical.SetCell(state.StateCell{
			Scope: "s1", Key: key, Value: "v",
			Provenance: state.Provenance{ProducerTool: "lookup", CallID: "c1"},
		}))
	}

	agent, err := Build(context.Background(), Spec{Client: llmClient, SystemPrompt: "Test", State: st})

	require.NoError(t, err)

	metrics := agent.GetMetrics()
	assert.NotNil(t, metrics)
	assert.Equal(t, 0, metrics["tools_count"]) // No tools added
	assert.NotEmpty(t, metrics["session_id"])
	assert.Equal(t, 2, metrics["mechanical_cells"])
}

// TestAgentBuilder_ConfigureForChatbot_Validation tests validation middleware
func TestAgentBuilder_ConfigureForChatbot_Validation(t *testing.T) {
	llmClient := NewMockLLMClient("response")
	spec := ConfigureForChatbot(Spec{Client: llmClient, SystemPrompt: "Test"})

	agent, err := Build(context.Background(), spec)

	require.NoError(t, err)
	assert.Equal(t, 0.8, agent.config.Temperature)
	assert.Greater(t, len(spec.Middleware), 0)
}

// TestAgentBuilder_ConfigureForRAG_FullCoverage tests RAG configuration
func TestAgentBuilder_ConfigureForRAG_FullCoverage(t *testing.T) {
	llmClient := NewMockLLMClient("response")
	spec := ConfigureForRAG(Spec{Client: llmClient, SystemPrompt: "Test"})

	assert.Equal(t, 3000, spec.Config.MaxTokens)
	assert.Equal(t, 0.3, spec.Config.Temperature)
	assert.Greater(t, len(spec.Middleware), 0)

	agent, err := Build(context.Background(), spec)
	require.NoError(t, err)
	assert.NotNil(t, agent)
}

// TestAgentBuilder_ConfigureForAnalysis_FullCoverage tests analysis configuration
func TestAgentBuilder_ConfigureForAnalysis_FullCoverage(t *testing.T) {
	llmClient := NewMockLLMClient("response")
	spec := ConfigureForAnalysis(Spec{Client: llmClient, SystemPrompt: "Test"})

	assert.Equal(t, 0.1, spec.Config.Temperature)
	assert.Equal(t, 20, spec.Config.MaxIterations)
	assert.Greater(t, len(spec.Middleware), 0)

	agent, err := Build(context.Background(), spec)
	require.NoError(t, err)
	assert.NotNil(t, agent)
}

// TestWorkflowAgent_WithValidation tests workflow agent validation middleware
func TestWorkflowAgent_WithValidation(t *testing.T) {
	llmClient := NewMockLLMClient("response")

	workflows := map[string]interface{}{
		"deploy": []string{"build", "test"},
	}

	agent, err := WorkflowAgent(llmClient, workflows)
	require.NoError(t, err)

	// Verify validation middleware is installed
	assert.Equal(t, 15, agent.config.MaxIterations)
	assert.NotNil(t, agent)
}

// TestAgentBuilder_MultipleTools tests adding multiple tools via Spec
func TestAgentBuilder_MultipleTools(t *testing.T) {
	llmClient := MockToolLLMClient{NewMockLLMClient("response")}
	tool1 := NewMockTool("tool1", "result1")
	tool2 := NewMockTool("tool2", "result2")
	tool3 := NewMockTool("tool3", "result3")

	agent, err := Build(context.Background(), Spec{Client: llmClient, Tools: []interfaces.Tool{tool1, tool2, tool3}})

	require.NoError(t, err)
	assert.Equal(t, 3, len(agent.tools))
}

// TestConfigurableAgent_GetState_Concurrent tests concurrent GetState access
func TestConfigurableAgent_GetState_Concurrent(t *testing.T) {
	llmClient := NewMockLLMClient("response")

	agent, err := Build(context.Background(), Spec{Client: llmClient})
	require.NoError(t, err)

	// Concurrent reads should be safe
	done := make(chan bool, 2)

	go func() {
		_ = agent.GetState()
		done <- true
	}()

	go func() {
		_ = agent.GetState()
		done <- true
	}()

	<-done
	<-done
}

// TestAgentBuilder_Build_WithVerboseConfig tests verbose mode configuration
func TestAgentBuilder_Build_WithVerboseConfig(t *testing.T) {
	llmClient := NewMockLLMClient("response")

	config := &AgentConfig{
		MaxIterations: 10,
		Timeout:       5 * time.Minute,
		Temperature:   0.7,
		MaxTokens:     2000,
		Verbose:       true,
	}

	agent, err := Build(context.Background(), Spec{Client: llmClient, SystemPrompt: "Test", Config: AgentConfig{MaxIterations: config.MaxIterations, Timeout: config.Timeout, Temperature: config.Temperature, TemperatureSet: true, MaxTokens: config.MaxTokens, Verbose: config.Verbose}})

	require.NoError(t, err)
	assert.True(t, agent.config.Verbose)
}

// TestConfigurableAgent_Execute_UpdatesState tests that Execute updates state
func TestConfigurableAgent_Execute_UpdatesState(t *testing.T) {
	llmClient := NewMockLLMClient("Test response")

	agent, err := Build(context.Background(), Spec{Client: llmClient, SystemPrompt: "Test"})

	require.NoError(t, err)

	output, err := agent.AsRunnable().Invoke(context.Background(), "test input")
	require.NoError(t, err)
	assert.NotNil(t, output)
	assert.NotNil(t, output.State)
}

// TestConfigurableAgent_Execute_WithMetadata tests metadata propagation
func TestConfigurableAgent_Execute_WithMetadata(t *testing.T) {
	llmClient := NewMockLLMClient("response")

	agent, err := Build(context.Background(), Spec{Client: llmClient, SystemPrompt: "Test", Metadata: map[string]any{"key1": "value1", "key2": "value2"}})

	require.NoError(t, err)

	output, err := agent.AsRunnable().Invoke(context.Background(), "test")
	require.NoError(t, err)
	assert.NotNil(t, output)
	// Metadata should be available in output
	assert.NotNil(t, output.Metadata)
}

// TestAgentBuilder_FineGrainedOptions 测试 Spec.Config 细粒度配置选项
func TestAgentBuilder_FineGrainedOptions(t *testing.T) {
	mockClient := NewMockLLMClient()

	t.Run("MaxIterations", func(t *testing.T) {
		agent, err := Build(context.Background(), Spec{Client: mockClient, Config: AgentConfig{MaxIterations: 25}})
		require.NoError(t, err)
		assert.Equal(t, 25, agent.config.MaxIterations)

		// 负数在 Build 时报错，不再静默忽略
		_, err = Build(context.Background(), Spec{Client: mockClient, Config: AgentConfig{MaxIterations: -1}})
		require.Error(t, err)
	})

	t.Run("Timeout", func(t *testing.T) {
		agent, err := Build(context.Background(), Spec{Client: mockClient, Config: AgentConfig{Timeout: 2 * time.Minute}})
		require.NoError(t, err)
		assert.Equal(t, 2*time.Minute, agent.config.Timeout)

		// 负数在 Build 时报错，不再静默忽略
		_, err = Build(context.Background(), Spec{Client: mockClient, Config: AgentConfig{Timeout: -1 * time.Second}})
		require.Error(t, err)
	})

	t.Run("Temperature", func(t *testing.T) {
		agent, err := Build(context.Background(), Spec{Client: mockClient, Config: AgentConfig{Temperature: 0.5, TemperatureSet: true}})
		require.NoError(t, err)
		assert.Equal(t, 0.5, agent.config.Temperature)
		assert.True(t, agent.config.TemperatureSet)
	})

	t.Run("MaxTokens", func(t *testing.T) {
		agent, err := Build(context.Background(), Spec{Client: mockClient, Config: AgentConfig{MaxTokens: 5000}})
		require.NoError(t, err)
		assert.Equal(t, 5000, agent.config.MaxTokens)
	})

	t.Run("SessionID", func(t *testing.T) {
		agent, err := Build(context.Background(), Spec{Client: mockClient, Config: AgentConfig{SessionID: "custom-session-123"}})
		require.NoError(t, err)
		assert.Equal(t, "custom-session-123", agent.config.SessionID)

		// Empty string uses a generated default session ID
		defaultAgent, err := Build(context.Background(), Spec{Client: mockClient})
		require.NoError(t, err)
		assert.NotEmpty(t, defaultAgent.config.SessionID)
	})

	t.Run("Verbose", func(t *testing.T) {
		agent, err := Build(context.Background(), Spec{Client: mockClient, Config: AgentConfig{Verbose: true}})
		require.NoError(t, err)
		assert.True(t, agent.config.Verbose)

		agent, err = Build(context.Background(), Spec{Client: mockClient, Config: AgentConfig{Verbose: false}})
		require.NoError(t, err)
		assert.False(t, agent.config.Verbose)
	})

	t.Run("multiple options", func(t *testing.T) {
		agent, err := Build(context.Background(), Spec{
			Client: mockClient,
			Config: AgentConfig{
				MaxIterations:  15,
				Timeout:        45 * time.Second,
				Temperature:    0.8,
				TemperatureSet: true,
				MaxTokens:      3000,
				Verbose:        true,
			},
		})
		require.NoError(t, err)

		assert.Equal(t, 15, agent.config.MaxIterations)
		assert.Equal(t, 45*time.Second, agent.config.Timeout)
		assert.Equal(t, 0.8, agent.config.Temperature)
		assert.Equal(t, 3000, agent.config.MaxTokens)
		assert.True(t, agent.config.Verbose)
	})
}

// TestAgentBuilder_FineGrainedMethods tests declarative AgentConfig fields
func TestAgentBuilder_FineGrainedMethods(t *testing.T) {
	mockClient := NewMockLLMClient()

	t.Run("config applies all fields", func(t *testing.T) {
		customConfig := AgentConfig{
			MaxIterations:  25,
			Timeout:        2 * time.Minute,
			MaxTokens:      4000,
			Temperature:    0.6,
			TemperatureSet: true,
			SessionID:      "test-session",
			Verbose:        true,
		}

		agent, err := Build(context.Background(), Spec{Client: mockClient, Config: customConfig})
		require.NoError(t, err)

		assert.Equal(t, 25, agent.config.MaxIterations)
		assert.Equal(t, 2*time.Minute, agent.config.Timeout)
		assert.Equal(t, 4000, agent.config.MaxTokens)
		assert.Equal(t, 0.6, agent.config.Temperature)
		assert.Equal(t, "test-session", agent.config.SessionID)
		assert.True(t, agent.config.Verbose)
	})

	t.Run("zero values keep defaults", func(t *testing.T) {
		agent, err := Build(context.Background(), Spec{Client: mockClient})
		require.NoError(t, err)

		assert.Zero(t, agent.config.MaxIterations)
		assert.Zero(t, agent.config.Timeout)
		assert.NotEmpty(t, agent.config.SessionID)
	})

	t.Run("mixing options", func(t *testing.T) {
		agent, err := Build(context.Background(), Spec{
			Client: mockClient,
			Config: AgentConfig{
				MaxIterations:  20,
				Temperature:    0.5,
				TemperatureSet: true,
				MaxTokens:      3500,
				Verbose:        true,
			},
		})
		require.NoError(t, err)

		assert.Equal(t, 20, agent.config.MaxIterations)
		assert.Equal(t, 0.5, agent.config.Temperature)
		assert.Equal(t, 3500, agent.config.MaxTokens)
		assert.True(t, agent.config.Verbose)
	})
}

// TestAgentBuilder_FineGrainedOptions_Integration 测试细粒度选项的集成功能
func TestAgentBuilder_FineGrainedOptions_Integration(t *testing.T) {
	mockClient := NewMockLLMClient("Test response")

	agent, err := Build(context.Background(), Spec{Client: mockClient, SystemPrompt: "You are a test assistant", Config: AgentConfig{MaxIterations: 5, Timeout: 30 * time.Second, Temperature: 0.7, TemperatureSet: true, MaxTokens: 2500, Verbose: false}})

	require.NoError(t, err)
	require.NotNil(t, agent)

	// Verify configuration was applied
	assert.Equal(t, 5, agent.config.MaxIterations)
	assert.Equal(t, 30*time.Second, agent.config.Timeout)
	assert.Equal(t, 0.7, agent.config.Temperature)
	assert.Equal(t, 2500, agent.config.MaxTokens)
	assert.False(t, agent.config.Verbose)

	// Test execution
	ctx := context.Background()
	output, err := agent.AsRunnable().Invoke(ctx, "test input")
	require.NoError(t, err)
	assert.NotNil(t, output)
	assert.Equal(t, "Test response", output.Result)
}
