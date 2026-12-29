package providers

import (
	"context"
	"io"
	"iter"
	"net/http"
	"os"
	"strings"
	"time"

	"google.golang.org/genai"

	"github.com/kart-io/goagent/codec/json"
	shared "github.com/kart-io/goagent/constants"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
	agentllm "github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/llm/internal/common"
)

// GeminiProvider retains the legacy public API and uses Google's native Gemini API.
// Native structured streams retain Gemini content parts for tool continuation.
type GeminiProvider struct {
	providerCore
	client *genai.Client
}

// NewGeminiWithOptions creates a Gemini client on the native Gemini API. The
// API key is required (option or environment); the SDK never retries, so one
// call makes one upstream request.
func NewGeminiWithOptions(opts ...agentllm.ClientOption) (*GeminiProvider, error) {
	base := common.NewBaseProvider(opts...)
	base.ApplyProviderDefaults(shared.ProviderGemini, shared.GeminiBaseURL, shared.GeminiDefaultModel, shared.EnvGeminiBaseURL, shared.EnvGeminiModel)
	if err := base.EnsureAPIKey(shared.EnvGeminiAPIKey, shared.ProviderGemini); err != nil {
		return nil, err
	}
	if err := validateEmbeddingDimensions(shared.ProviderGemini, base.Config.EmbeddingDimensions); err != nil {
		return nil, err
	}
	// Explicit backend prevents ambient Vertex settings from changing authentication.
	// No implicit SDK retries: one provider invocation is one upstream request.
	attempts := int32(1)
	headers := http.Header{}
	for key, value := range base.Config.CustomHeaders {
		headers.Set(key, value)
	}
	// 与 OpenAI/Anthropic/DeepSeek 对齐：WithTimeout 仅限制响应头等待，流式生命周期由 StreamIdleTimeout/StreamTimeout 控制。
	httpClient := responseHeaderTimeoutClient(base.GetTimeout(), nil, base.Config.HTTPClient)
	client, err := genai.NewClient(context.Background(), &genai.ClientConfig{
		APIKey: base.Config.APIKey, Backend: genai.BackendGeminiAPI, HTTPClient: httpClient,
		HTTPOptions: genai.HTTPOptions{BaseURL: base.Config.BaseURL, APIVersion: shared.GeminiAPIVersion, RetryOptions: &genai.HTTPRetryOptions{Attempts: &attempts}, Headers: headers},
	})
	if err != nil {
		return nil, agentErrors.Wrapf(err, agentErrors.KindInternal, "agent %s initialization failed", "gemini_provider")
	}
	if base.Config.EmbeddingModel == "" {
		base.Config.EmbeddingModel = os.Getenv(shared.EnvGeminiEmbeddingModel)
	}
	if base.Config.EmbeddingModel == "" {
		base.Config.EmbeddingModel = shared.GeminiDefaultEmbeddingModel
	}
	return &GeminiProvider{providerCore: providerCore{base: base, caps: common.NewProviderCapabilities(agentllm.CapabilityCompletion, agentllm.CapabilityChat, agentllm.CapabilityStreaming, agentllm.CapabilityToolCalling, agentllm.CapabilityStructuredStreaming, agentllm.CapabilityToolStreaming, agentllm.CapabilityEmbedding)}, client: client}, nil
}

// request builds fresh configuration for every invocation; concurrent requests
// never mutate a shared model. System messages stay outside conversation history.
func (p *GeminiProvider) request(req *agentllm.CompletionRequest, tools []interfaces.Tool) ([]*genai.Content, *genai.GenerateContentConfig, error) {
	if req == nil || len(req.Messages) == 0 {
		return nil, nil, agentErrors.Newf(agentErrors.KindInvalidInput, "gemini: messages are required")
	}
	contents, system, err := geminiMessages(req.Messages, p.base.Config.SystemPrompt)
	if err != nil {
		return nil, nil, err
	}
	maxTokens := min(p.base.GetMaxTokens(req.MaxTokens), 0x7fffffff)
	temperature, topP := float32(p.base.ResolveTemperature(req)), float32(p.base.GetTopP(req.TopP))
	thinking, err := p.thinkingConfig(req)
	if err != nil {
		return nil, nil, err
	}
	mimeType, err := geminiResponseMIMEType(p.base.Config.ResponseFormat)
	if err != nil {
		return nil, nil, err
	}
	cfg := &genai.GenerateContentConfig{ThinkingConfig: thinking, MaxOutputTokens: int32(maxTokens), Temperature: &temperature, TopP: &topP, StopSequences: append([]string(nil), req.Stop...)} // #nosec G115 -- maxTokens 已用 min 截到 int32 上限
	cfg.ResponseMIMEType = mimeType
	// 与关闭 SDK 重试同理：自动续传会在一次调用内追加计费请求，绕过请求预算与中断重发策略；CONTINUATION 按未完成报错。
	cfg.AutomaticContinuation = genai.Ptr(false)
	if len(system) > 0 {
		cfg.SystemInstruction = &genai.Content{Parts: []*genai.Part{{Text: strings.Join(system, "\n\n")}}}
	}
	if len(tools) > 0 {
		declarations, err := p.convertToolsToFunctions(tools)
		if err != nil {
			return nil, nil, err
		}
		cfg.Tools = []*genai.Tool{{FunctionDeclarations: declarations}}
	}
	return contents, cfg, nil
}

// geminiResponseMIMEType maps llm.ResponseFormat to Gemini's responseMimeType.
func geminiResponseMIMEType(format *agentllm.ResponseFormat) (string, error) {
	if format == nil {
		return "", nil
	}
	switch format.Type {
	case agentllm.ResponseFormatText.Type:
		return "text/plain", nil
	case agentllm.ResponseFormatJSON.Type:
		return "application/json", nil
	}
	return "", agentErrors.Newf(agentErrors.KindInvalidInput, "gemini: unsupported response format %q", format.Type)
}

func geminiUsage(usage *agentllm.Usage) *interfaces.TokenUsage {
	if usage == nil {
		return nil
	}
	tokens := usage.Tokens()
	return &tokens
}

// geminiReplayableParts 去掉不含任何字段的 part（如流收尾帧的空文本）：回放时 API 要求每个 part
// 都有数据字段。只带 thoughtSignature 的 part 不为空，原样保留。
func geminiReplayableParts(parts []*genai.Part) []*genai.Part {
	kept := parts[:0:0]
	for _, part := range parts {
		// 按编码结果判断：解码 "thoughtSignature":"" 得到的空切片字段非零，但按 omitempty 仍编码为 {}。
		if part != nil {
			if data, err := json.Marshal(part); err == nil && string(data) == "{}" {
				continue
			}
		}
		kept = append(kept, part)
	}
	return kept
}

// 内容策略拦截的结束原因；其余非 STOP 原因是截断或输出缺陷。
var geminiPolicyFinish = map[genai.FinishReason]bool{
	genai.FinishReasonSafety: true, genai.FinishReasonRecitation: true, genai.FinishReasonBlocklist: true,
	genai.FinishReasonProhibitedContent: true, genai.FinishReasonSPII: true, genai.FinishReasonImageSafety: true,
	genai.FinishReasonImageProhibitedContent: true, genai.FinishReasonImageRecitation: true,
	genai.FinishReasonEscalation: true, genai.FinishReasonModelArmor: true, genai.FinishReasonLanguage: true,
}

// decodeGeminiResponse does not assume candidates, content or usage are present.
// Thought parts are not exposed as answer text. FunctionCall is a field of Part
// in the Google GenAI SDK, rather than a pointer type assertion on a legacy Part.
func decodeGeminiResponse(resp *genai.GenerateContentResponse) (*agentllm.StreamChunk, error) {
	if resp == nil {
		return nil, geminiProviderError(io.ErrUnexpectedEOF)
	}
	chunk := &agentllm.StreamChunk{ResponseModel: resp.ModelVersion}
	if u := resp.UsageMetadata; u != nil {
		chunk.Usage = sdkUsageDetails(sdkUsage(int(u.PromptTokenCount), int(u.CandidatesTokenCount), int(u.TotalTokenCount), int(u.CachedContentTokenCount)), int(u.ThoughtsTokenCount), int(u.ToolUsePromptTokenCount))
	}
	if resp.PromptFeedback != nil && resp.PromptFeedback.BlockReason != "" {
		return chunk, agentErrors.Newf(agentErrors.KindRejected, "gemini: prompt blocked (%s)", resp.PromptFeedback.BlockReason)
	}
	if len(resp.Candidates) == 0 {
		return chunk, nil
	} // A stream may have a usage-only frame.
	candidate := resp.Candidates[0]
	if candidate == nil {
		return chunk, agentErrors.Newf(agentErrors.KindInternal, "gemini: nil candidate")
	}
	chunk.FinishReason = string(candidate.FinishReason)
	if geminiPolicyFinish[candidate.FinishReason] {
		return chunk, agentErrors.Newf(agentErrors.KindRejected, "gemini: response blocked (finish=%q)", chunk.FinishReason)
	}
	if chunk.FinishReason != "" && chunk.FinishReason != "STOP" {
		// 中断的末帧仍可能带文本，保留给调用方；工具调用与续接状态不完整，不返回。
		if candidate.Content != nil {
			chunk.Content, chunk.ReasoningContent = geminiText(candidate.Content.Parts)
			chunk.Delta = chunk.Content
		}
		return chunk, agentErrors.Newf(agentErrors.KindInternal, "gemini: incomplete response (finish=%q)", chunk.FinishReason)
	}
	if chunk.FinishReason == "STOP" {
		chunk.FinishReason = "stop"
	}
	if candidate.Content == nil {
		return chunk, nil
	}
	nativeContent := *candidate.Content
	nativeContent.Role = "model"
	nativeContent.Parts = geminiReplayableParts(nativeContent.Parts)
	data, err := json.Marshal(&nativeContent)
	if err != nil {
		return chunk, err
	}
	chunk.ProviderState = &agentllm.ProviderState{Provider: shared.ProviderGemini, Data: data}
	for _, part := range candidate.Content.Parts {
		if part == nil || part.Thought {
			continue
		}
		if f := part.FunctionCall; f != nil {
			if len(f.PartialArgs) > 0 || (f.WillContinue != nil && *f.WillContinue) {
				return chunk, agentErrors.Newf(agentErrors.KindInternal, "gemini: incomplete function arguments")
			}
			if f.Name == "" {
				return chunk, agentErrors.Newf(agentErrors.KindInternal, "gemini: function call without a name")
			}
			args := f.Args
			if args == nil {
				args = map[string]any{}
			}
			data, err := json.Marshal(args)
			if err != nil {
				return chunk, err
			}
			call := agentllm.ToolCall{ID: f.ID, Type: "function"}
			if call.ID == "" {
				call.ID = common.GenerateCallID()
			}
			call.Function.Name, call.Function.Arguments = f.Name, string(data)
			chunk.ToolCalls = append(chunk.ToolCalls, call)
		}
	}
	chunk.Content, chunk.ReasoningContent = geminiText(candidate.Content.Parts)
	if chunk.FinishReason == "stop" && len(chunk.ToolCalls) > 0 {
		chunk.FinishReason = "tool_calls"
	}
	chunk.Delta = chunk.Content
	return chunk, nil
}

func geminiText(parts []*genai.Part) (text, thought string) {
	var textBuf, thoughtBuf strings.Builder
	for _, part := range parts {
		switch {
		case part == nil:
		case part.Thought:
			thoughtBuf.WriteString(part.Text)
		default:
			textBuf.WriteString(part.Text)
		}
	}
	return textBuf.String(), thoughtBuf.String()
}

// stream prefetches the first response so initial HTTP failures reach legacy
// callers synchronously. Subsequent errors remain observable on typed streams.
func (p *GeminiProvider) stream(ctx context.Context, req *agentllm.CompletionRequest, tools []interfaces.Tool) (<-chan *agentllm.StreamChunk, error) {
	contents, cfg, err := p.request(req, tools)
	if err != nil {
		return nil, err
	}
	watch := newStreamWatchdog(ctx, p.base.Config.StreamIdleTimeout, p.base.Config.StreamTimeout)
	next, stop := iter.Pull2(p.client.Models.GenerateContentStream(watch.ctx, p.base.GetModel(req.Model), contents, cfg))
	first, err, ok := geminiSDKNext(next)
	if err != nil || !ok {
		stop()
		if stall := watch.stalled(); stall != nil && err != nil {
			err = stall
		}
		watch.stop()
		if err == nil {
			return nil, geminiProviderError(io.ErrUnexpectedEOF)
		}
		return nil, geminiProviderError(err)
	}
	watch.touch()
	// One terminal slot retains evidence even when the caller cancels before
	// reading the failure. Cancellation may discard a pending text delta.
	out := make(chan *agentllm.StreamChunk, 1)
	go func() {
		defer close(out)
		defer watch.stop()
		defer stop()
		index := 0
		send := func(c *agentllm.StreamChunk) bool {
			c.Index = index
			index++
			c.Timestamp = execscope.Now(ctx)
			c.Role = shared.RoleAssistant
			watch.pause()
			defer watch.touch()
			select {
			case out <- c:
				return true
			case <-ctx.Done():
				if c.Done {
					// This goroutine is the only producer. Make room without
					// waiting for a caller that may already have stopped.
					select {
					case <-out:
					default:
					}
					out <- c
					return true
				}
				return false
			}
		}
		total := &agentllm.StreamChunk{Done: true}
		var totalContent, totalReasoning strings.Builder
		fail := func(err error) {
			total.Content = totalContent.String()
			total.ReasoningContent = totalReasoning.String()
			total.Error = err
			total.ToolCalls = nil
			total.ProviderState = nil
			send(total)
		}
		resp := first
		nativeContent := &genai.Content{Role: "model"}
		for {
			chunk, decodeErr := decodeGeminiResponse(resp)
			if chunk != nil && chunk.ResponseModel != "" {
				total.ResponseModel = chunk.ResponseModel
			}
			if chunk != nil && chunk.Usage != nil {
				total.Usage = mergeSDKUsage(total.Usage, chunk.Usage)
			}
			if chunk == nil {
				fail(decodeErr)
				return
			}
			if chunk.ProviderState != nil {
				var content genai.Content
				if err := json.Unmarshal(chunk.ProviderState.Data, &content); err != nil {
					fail(err)
					return
				}
				nativeContent.Parts = append(nativeContent.Parts, geminiReplayableParts(content.Parts)...)
			}
			totalContent.WriteString(chunk.Content)
			totalReasoning.WriteString(chunk.ReasoningContent)
			if chunk.FinishReason != "" {
				total.FinishReason = chunk.FinishReason
			}
			total.ToolCalls = append(total.ToolCalls, chunk.ToolCalls...)
			if chunk.Delta != "" && !send(&agentllm.StreamChunk{Delta: chunk.Delta, Content: totalContent.String()}) {
				fail(ctx.Err())
				return
			}
			if decodeErr != nil {
				fail(decodeErr)
				return
			}
			resp, err, ok = geminiSDKNext(next)
			if err != nil {
				if stall := watch.stalled(); stall != nil {
					err = stall
				}
				fail(geminiProviderError(err))
				return
			}
			if !ok {
				break
			}
			watch.touch()
		}
		total.Content = totalContent.String()
		total.ReasoningContent = totalReasoning.String()
		if total.FinishReason != "stop" && total.FinishReason != "tool_calls" {
			total.ToolCalls = nil
			total.Error = geminiProviderError(io.ErrUnexpectedEOF)
		} else {
			total.FinishReason = "stop"
			if len(total.ToolCalls) > 0 {
				total.FinishReason = "tool_calls"
			}
			data, err := json.Marshal(nativeContent)
			if err != nil {
				total.Error = err
				total.ToolCalls = nil
			} else {
				total.ProviderState = &agentllm.ProviderState{Provider: shared.ProviderGemini, Data: data}
			}
		}
		send(total)
	}()
	return out, nil
}

func geminiSDKNext(next func() (*genai.GenerateContentResponse, error, bool)) (response *genai.GenerateContentResponse, err error, ok bool) {
	defer func() {
		if recover() != nil {
			response, err, ok = nil, agentErrors.Newf(agentErrors.KindInternal, "gemini: SDK failed to decode stream response"), false
		}
	}()
	return next()
}

func (p *GeminiProvider) convertToolsToFunctions(tools []interfaces.Tool) ([]*genai.FunctionDeclaration, error) {
	functions := make([]*genai.FunctionDeclaration, 0, len(tools))
	for _, tool := range tools {
		if tool == nil || tool.Name() == "" {
			return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "gemini: tool name is required")
		}
		schema, err := p.toolSchemaToGeminiSchema(tool.ArgsSchema())
		if err != nil {
			return nil, agentErrors.Wrapf(err, agentErrors.KindInvalidInput, "gemini: tool %s schema", tool.Name())
		}
		functions = append(functions, &genai.FunctionDeclaration{Name: tool.Name(), Description: tool.Description(), ParametersJsonSchema: schema})
	}
	return functions, nil
}

// Preserve JSON Schema constraints, including enum, required and additionalProperties.
func (p *GeminiProvider) toolSchemaToGeminiSchema(schema any) (map[string]any, error) {
	if schema == nil {
		return map[string]any{"type": "object", "properties": map[string]any{}}, nil
	}
	var data []byte
	var err error
	switch s := schema.(type) {
	case string:
		if strings.TrimSpace(s) == "" {
			return map[string]any{"type": "object", "properties": map[string]any{}}, nil
		}
		data = []byte(s)
	case []byte:
		data = s
	case json.RawMessage:
		data = s
	default:
		data, err = json.Marshal(s)
	}
	if err != nil {
		return nil, err
	}
	var result map[string]any
	if err = json.Unmarshal(data, &result); err != nil {
		return nil, err
	}
	if result == nil || result["type"] != "object" {
		return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "parameters must be an object schema")
	}
	return result, nil
}

// Provider returns shared.ProviderGemini.
func (p *GeminiProvider) Provider() shared.Provider { return shared.ProviderGemini }

// ProviderName returns the provider name "gemini".
func (p *GeminiProvider) ProviderName() string { return string(shared.ProviderGemini) }

// ModelName returns the configured chat model.
func (p *GeminiProvider) ModelName() string { return p.base.GetModel("") }

// MaxTokens returns the configured output token limit.
func (p *GeminiProvider) MaxTokens() int { return p.base.GetMaxTokens(0) }

// EmbeddingModel returns the model Embed uses, resolved at construction from
// WithEmbeddingModel, GEMINI_EMBEDDING_MODEL or the default.
func (p *GeminiProvider) EmbeddingModel() string { return p.base.Config.EmbeddingModel }

// GeminiStreamingProvider adds StreamWithContext, an event-channel streaming
// API, to GeminiProvider.
type GeminiStreamingProvider struct{ *GeminiProvider }

// NewGeminiStreamingWithOptions creates a GeminiStreamingProvider; options are
// the same as NewGeminiWithOptions.
func NewGeminiStreamingWithOptions(opts ...agentllm.ClientOption) (*GeminiStreamingProvider, error) {
	p, err := NewGeminiWithOptions(opts...)
	if err != nil {
		return nil, err
	}
	return &GeminiStreamingProvider{p}, nil
}

// StreamWithContext streams a single user prompt as StreamEvents: "start",
// then "token" deltas, then "complete" or "error". The channel closes after
// that final event, when the stream ends, or when ctx is canceled.
func (p *GeminiStreamingProvider) StreamWithContext(ctx context.Context, prompt string) (<-chan StreamEvent, error) {
	chunks, err := p.stream(ctx, &agentllm.CompletionRequest{Messages: []agentllm.Message{agentllm.UserMessage(prompt)}}, nil)
	if err != nil {
		return nil, err
	}
	out := make(chan StreamEvent)
	go func() {
		defer close(out)
		send := func(e StreamEvent) bool {
			e.Timestamp = execscope.Now(ctx)
			select {
			case out <- e:
				return true
			case <-ctx.Done():
				return false
			}
		}
		if !send(StreamEvent{Type: "start"}) {
			return
		}
		for c := range chunks {
			if c.Error != nil {
				send(StreamEvent{Type: "error", Error: c.Error})
				return
			}
			if c.Delta != "" && !send(StreamEvent{Type: "token", Content: c.Delta}) {
				return
			}
			if c.Done {
				meta := map[string]any{}
				if c.Usage != nil {
					meta["total_tokens"] = c.Usage.TotalTokens
					meta["usage"] = geminiUsage(c.Usage)
				}
				send(StreamEvent{Type: "complete", Metadata: meta})
				return
			}
		}
	}()
	return out, nil
}

// StreamEvent is one event from GeminiStreamingProvider.StreamWithContext.
// Type is "start", "token" (Content holds the delta), "error" (Error is set)
// or "complete" (Metadata holds token usage when reported).
type StreamEvent struct {
	Type      string
	Content   string
	Error     error
	Timestamp time.Time
	Metadata  map[string]interface{}
}
