package mocks

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/kart-io/goagent/codec/json"
	shared "github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/usage"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
)

var (
	_ llm.ToolStreamClient = (*MockLLMClient)(nil)
	_ llm.ToolStreamClient = (*MockStreamingLLMClient)(nil)
)

// MockLLMClient provides a mock implementation of the LLM client for testing
type MockLLMClient struct {
	mu                sync.Mutex
	responses         []llm.CompletionResponse
	currentIndex      int
	shouldError       bool
	errorMessage      string
	requestHistory    []llm.CompletionRequest
	functionCallsMode bool
	functionResponses map[string]interface{}
}

// NewMockLLMClient creates a new mock LLM client
func NewMockLLMClient() *MockLLMClient {
	return &MockLLMClient{
		responses:         []llm.CompletionResponse{},
		functionResponses: make(map[string]interface{}),
		requestHistory:    []llm.CompletionRequest{},
	}
}

// SetResponses sets the predefined responses to return
func (m *MockLLMClient) SetResponses(responses ...llm.CompletionResponse) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.responses = responses
	m.currentIndex = 0
}

// SetError configures the client to return an error
func (m *MockLLMClient) SetError(shouldError bool, message string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.shouldError = shouldError
	m.errorMessage = message
}

// SetFunctionCallMode enables function calling mode
func (m *MockLLMClient) SetFunctionCallMode(enabled bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.functionCallsMode = enabled
}

// SetFunctionResponse sets the response of a function. In function call mode the
// reply that names the function then carries it on a second line, "Function
// result: ...", as is for a string and as JSON otherwise. The mode only ever
// calls "calculator" and "search".
func (m *MockLLMClient) SetFunctionResponse(functionName string, response interface{}) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.functionResponses[functionName] = response
}

// Complete implements the LLM completion method
func (m *MockLLMClient) Complete(ctx context.Context, req *llm.CompletionRequest) (*llm.CompletionResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	// Store request for inspection
	m.requestHistory = append(m.requestHistory, copyRequest(req))

	// Check if error mode
	if m.shouldError {
		return nil, fmt.Errorf("%s", m.errorMessage)
	}

	// If in function call mode, generate function call response
	if m.functionCallsMode {
		// Look for tool-related keywords in the messages
		for _, msg := range req.Messages {
			if strings.Contains(msg.Content, "calculate") {
				return &llm.CompletionResponse{
					Content:    m.functionCall("calculator", "expression='2 + 2'"),
					Model:      "mock-model",
					TokensUsed: 10,
				}, nil
			}
			if strings.Contains(msg.Content, "search") {
				return &llm.CompletionResponse{
					Content:    m.functionCall("search", "query='test query'"),
					Model:      "mock-model",
					TokensUsed: 8,
				}, nil
			}
		}
	}

	// Return predefined response if available
	if m.currentIndex < len(m.responses) {
		response := m.responses[m.currentIndex]
		m.currentIndex++
		return &response, nil
	}

	// Default response
	return &llm.CompletionResponse{
		Content:    "This is a mock response",
		Model:      "mock-model",
		TokensUsed: 5,
	}, nil
}

// functionCall 拼出函数调用回复，设置过该函数的响应时附在第二行；调用方须持锁。
func (m *MockLLMClient) functionCall(name, args string) string {
	call := fmt.Sprintf("Function call: %s(%s)", name, args)
	response, ok := m.functionResponses[name]
	if !ok {
		return call
	}
	text, ok := response.(string)
	if !ok {
		if data, err := json.Marshal(response); err == nil {
			text = string(data)
		} else {
			text = fmt.Sprint(response)
		}
	}
	return call + "\nFunction result: " + text
}

// CompleteStream 把 Complete 的结果作为一个增量块和一个终止块返回，供 Builder 等流式入口使用；
// 结束原因、模型与用量明细随终止块给出。
func (m *MockLLMClient) CompleteStream(ctx context.Context, req *llm.CompletionRequest) (<-chan *llm.StreamChunk, error) {
	response, err := m.Complete(ctx, req)
	if err != nil {
		return nil, err
	}
	return streamChunks(ctx, []string{response.Content}, llm.StreamChunk{
		FinishReason:  cmp.Or(response.FinishReason, "stop"),
		ResponseModel: cmp.Or(response.ResponseModel, response.Model),
		Usage:         streamUsage(response),
	}), nil
}

// CompleteToolsStream 不发起工具调用，直接给出回答。
func (m *MockLLMClient) CompleteToolsStream(ctx context.Context, req *llm.CompletionRequest, _ []interfaces.Tool) (<-chan *llm.StreamChunk, error) {
	return m.CompleteStream(ctx, req)
}

// Provider returns the provider type
func (m *MockLLMClient) Provider() shared.Provider {
	return shared.ProviderCustom
}

// GetRequestHistory returns a deep copy of the requests made
func (m *MockLLMClient) GetRequestHistory() []llm.CompletionRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	return copyRequests(m.requestHistory)
}

// Reset resets the mock client state
func (m *MockLLMClient) Reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.responses = []llm.CompletionResponse{}
	m.currentIndex = 0
	m.shouldError = false
	m.errorMessage = ""
	m.requestHistory = []llm.CompletionRequest{}
	m.functionCallsMode = false
	m.functionResponses = make(map[string]interface{})
}

// MockStreamingLLMClient provides streaming capabilities
type MockStreamingLLMClient struct {
	*MockLLMClient
	streamChunks []string
}

// NewMockStreamingLLMClient creates a new streaming mock client
func NewMockStreamingLLMClient() *MockStreamingLLMClient {
	return &MockStreamingLLMClient{
		MockLLMClient: NewMockLLMClient(),
		streamChunks:  []string{},
	}
}

// Reset resets the mock client state, including the chunks to stream
func (m *MockStreamingLLMClient) Reset() {
	m.MockLLMClient.Reset()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.streamChunks = nil
}

// SetStreamChunks sets the chunks to stream
func (m *MockStreamingLLMClient) SetStreamChunks(chunks ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.streamChunks = slices.Clone(chunks)
}

// CompleteStream 依次返回 SetStreamChunks 设置的增量，最后一个块为终止块。
func (m *MockStreamingLLMClient) CompleteStream(ctx context.Context, req *llm.CompletionRequest) (<-chan *llm.StreamChunk, error) {
	m.mu.Lock()
	m.requestHistory = append(m.requestHistory, copyRequest(req))
	shouldError, message := m.shouldError, m.errorMessage
	chunks := slices.Clone(m.streamChunks)
	m.mu.Unlock()
	if shouldError {
		return nil, fmt.Errorf("%s", message)
	}
	return streamChunks(ctx, chunks, llm.StreamChunk{FinishReason: "stop", Usage: &llm.Usage{}}), nil
}

// CompleteToolsStream 不发起工具调用，直接流式回答。
func (m *MockStreamingLLMClient) CompleteToolsStream(ctx context.Context, req *llm.CompletionRequest, _ []interfaces.Tool) (<-chan *llm.StreamChunk, error) {
	return m.CompleteStream(ctx, req)
}

// streamUsage 转换回复的用量；没有明细时只有 TokensUsed 给出的总数。
func streamUsage(response *llm.CompletionResponse) *llm.Usage {
	u := response.Usage
	if u == nil {
		return &llm.Usage{TotalTokens: response.TokensUsed}
	}
	fields := usage.BasicFields
	if u.CachedTokens != 0 {
		fields |= usage.Cached
	}
	if u.ReasoningTokens != 0 {
		fields |= usage.Reasoning
	}
	if u.ToolUsePromptTokens != 0 {
		fields |= usage.ToolUsePrompt
	}
	return &llm.Usage{
		PromptTokens: u.PromptTokens, CompletionTokens: u.CompletionTokens, TotalTokens: u.TotalTokens,
		CachedTokens: u.CachedTokens, ReasoningTokens: u.ReasoningTokens, ToolUsePromptTokens: u.ToolUsePromptTokens,
		KnownFields: &fields,
	}
}

// streamChunks 逐个发送增量，最后发送补全了完整内容的成功终止块 final。
func streamChunks(ctx context.Context, deltas []string, final llm.StreamChunk) <-chan *llm.StreamChunk {
	ch := make(chan *llm.StreamChunk)
	go func() {
		defer close(ch)
		var content strings.Builder
		for i, delta := range deltas {
			content.WriteString(delta)
			select {
			case <-ctx.Done():
				return
			case ch <- &llm.StreamChunk{Delta: delta, Content: content.String(), Index: i}:
			}
		}
		final.Content, final.Index, final.Done = content.String(), len(deltas), true
		select {
		case <-ctx.Done():
		case ch <- &final:
		}
	}()
	return ch
}
