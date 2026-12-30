package providers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/sashabaranov/go-openai"

	"github.com/kart-io/goagent/codec/json"
	shared "github.com/kart-io/goagent/constants"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
	agentllm "github.com/kart-io/goagent/llm"
)

var _ agentllm.ToolStreamClient = (*OpenAIProvider)(nil)

// CompleteStream implements the structured streaming contract. FinishReason
// does not terminate the stream: a subsequent usage-only frame may still arrive.
// Callers must cancel ctx when they stop consuming the returned channel.
func (p *OpenAIProvider) CompleteStream(ctx context.Context, req *agentllm.CompletionRequest) (<-chan *agentllm.StreamChunk, error) {
	return p.completeStream(ctx, req, nil)
}

// CompleteToolsStream provides both native tool selection and answer deltas,
// without a READY confirmation round.
func (p *OpenAIProvider) CompleteToolsStream(ctx context.Context, req *agentllm.CompletionRequest, tools []interfaces.Tool) (<-chan *agentllm.StreamChunk, error) {
	return p.completeStream(ctx, req, tools)
}

func (p *OpenAIProvider) completeStream(ctx context.Context, req *agentllm.CompletionRequest, tools []interfaces.Tool) (<-chan *agentllm.StreamChunk, error) {
	if req == nil {
		return nil, agentErrors.New(agentErrors.KindInvalidInput, "completion request is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	effort, err := p.reasoningEffort(req)
	if err != nil {
		return nil, err
	}
	if effort == "none" && (p.thinkingSwitch || p.thinkingNoneOnly) {
		effort = ""
		if p.thinkingNoneOnly || (p.disableThinkingForModel != nil && p.disableThinkingForModel(p.base.GetModel(req.Model))) {
			ctx = withThinkingDisabled(ctx)
		}
	}
	model := p.base.GetModel(req.Model)
	limits := openAIModelLimitsFor(model, effort)
	completionTokens := limits.completionTokens
	messages := make([]openai.ChatCompletionMessage, 0, len(req.Messages)+1)
	if p.base.Config.SystemPrompt != "" {
		messages = append(messages, openai.ChatCompletionMessage{Role: openai.ChatMessageRoleSystem, Content: p.base.Config.SystemPrompt})
	}
	for _, msg := range req.Messages {
		message := openai.ChatCompletionMessage{Role: msg.Role, Content: msg.Content, Name: msg.Name, ToolCallID: msg.ToolCallID, ReasoningContent: msg.ReasoningContent}
		if len(msg.Images) > 0 {
			completionTokens = completionTokens || p.imageCompletionTokens
			message.Content = ""
			if msg.Content != "" {
				message.MultiContent = append(message.MultiContent, openai.ChatMessagePart{Type: openai.ChatMessagePartTypeText, Text: msg.Content})
			}
			for _, image := range msg.Images {
				imageURL, err := openAIImageURL(image, p.imageMIMEs)
				if err != nil {
					return nil, err
				}
				message.MultiContent = append(message.MultiContent, openai.ChatMessagePart{Type: openai.ChatMessagePartTypeImageURL, ImageURL: &openai.ChatMessageImageURL{URL: imageURL}})
			}
		}
		for _, call := range msg.ToolCalls {
			message.ToolCalls = append(message.ToolCalls, openai.ToolCall{ID: call.ID, Type: openai.ToolTypeFunction, Function: openai.FunctionCall{Name: call.Function.Name, Arguments: call.Function.Arguments}})
		}
		if msg.Role == openai.ChatMessageRoleTool && msg.Content == "" && len(msg.Images) == 0 {
			ctx = withEmptyToolContent(ctx)
		}
		messages = append(messages, message)
	}
	var responseFormat *openai.ChatCompletionResponseFormat
	if format := p.base.Config.ResponseFormat; format != nil {
		responseFormat = &openai.ChatCompletionResponseFormat{Type: openai.ChatCompletionResponseFormatType(format.Type)}
	}
	maxTokens, maxCompletionTokens := p.base.GetMaxTokens(req.MaxTokens), 0
	if completionTokens {
		maxTokens, maxCompletionTokens = 0, maxTokens
	}
	temperature, topP := p.base.ResolveTemperature(req), req.TopP
	if topP == 0 && p.base.Config.TopP > 0 {
		topP = p.base.Config.TopP
	}
	if limits.omitSampling {
		temperature, topP = 0, 0
	} else {
		ctx = withOpenAITemperature(ctx, temperature)
	}
	openaiTools, err := p.convertTools(tools)
	if err != nil {
		return nil, err
	}
	var streamOptions *openai.StreamOptions
	if !p.base.Config.DisableStreamUsage {
		streamOptions = &openai.StreamOptions{IncludeUsage: true}
	}
	ctx, retryAfter := withRetryAfterSlot(ctx)
	ctx, nonSSE := withNonSSESlot(ctx)
	watch := newStreamWatchdog(ctx, p.base.Config.StreamIdleTimeout, p.base.Config.StreamTimeout)
	//nolint:staticcheck // 兼容服务多数只认 max_tokens；推理模型与只读 max_completion_tokens 的视觉接口才改发后者。
	stream, err := p.client.CreateChatCompletionStream(watch.ctx, openai.ChatCompletionRequest{
		ReasoningEffort: effort, Model: model, Messages: messages, Tools: openaiTools, MaxTokens: maxTokens, MaxCompletionTokens: maxCompletionTokens,
		Temperature: float32(temperature), TopP: float32(topP),
		Stop: req.Stop, ResponseFormat: responseFormat, Stream: true, StreamOptions: streamOptions,
	})
	if err != nil {
		if stall := watch.stalled(); stall != nil {
			err = stall
		}
		watch.stop()
		return nil, wrapProviderError(p.ProviderName(), model, openAIProviderError(err, *retryAfter, p.quotaMarkers))
	}
	out := make(chan *agentllm.StreamChunk)
	go func() {
		defer close(out)
		defer watch.stop()
		defer func() { _ = stream.Close() }()
		var content strings.Builder
		var reasoning strings.Builder
		var refusal strings.Builder
		var usage *agentllm.Usage
		var finishReason string
		var responseModel string
		calls := map[int]*agentllm.ToolCall{}
		callArgs := map[int]*strings.Builder{}
		declared := make(map[string]bool, len(tools))
		for _, tool := range tools {
			declared[tool.Name()] = true
		}
		completeBatchSeen := false
		order := []int{}
		index := 0
		send := func(chunk *agentllm.StreamChunk) bool {
			chunk.Index = index
			index++
			chunk.Timestamp = execscope.Now(ctx)
			watch.pause()
			defer watch.touch()
			select {
			case out <- chunk:
				return true
			case <-ctx.Done():
				return false
			}
		}
		fail := func(err error) {
			send(&agentllm.StreamChunk{
				Done: true, Error: err, Usage: usage, ResponseModel: responseModel,
				Content: content.String(), ReasoningContent: reasoning.String(), FinishReason: finishReason,
			})
		}
		for {
			response, err := stream.Recv()
			if err != nil {
				terminal := &agentllm.StreamChunk{ResponseModel: responseModel, Content: content.String(), ReasoningContent: reasoning.String(), FinishReason: finishReason, Usage: usage, Done: true}
				// 正常结束恰好碰上时限时仍按正常结束处理。
				if stall := watch.stalled(); stall != nil && (!errors.Is(err, io.EOF) || finishReason == "") {
					terminal.Error = wrapProviderError(p.ProviderName(), model, openAIProviderError(stall, 0, p.quotaMarkers))
				} else if nonSSE.Load() && finishReason == "" && (errors.Is(err, io.EOF) || errors.Is(err, openai.ErrTooManyEmptyStreamMessages)) {
					terminal.Error = wrapProviderError(p.ProviderName(), model, openAIProviderError(newNonSSEStreamError(), 0, p.quotaMarkers))
				} else if !errors.Is(err, io.EOF) {
					terminal.Error = wrapProviderError(p.ProviderName(), model, openAIProviderError(err, 0, p.quotaMarkers))
				} else if finishReason == "" {
					// 连接在结束帧前关闭：包成 ProviderError，ClassifyError 才能判为可重试。
					terminal.Error = wrapProviderError(p.ProviderName(), model, openAIProviderError(io.ErrUnexpectedEOF, 0, p.quotaMarkers))
				} else if finishReason == shared.FinishReasonInsufficientResource || finishReason == shared.FinishReasonAborted {
					// 服务端中断了生成，正文与工具参数都可能不完整；与连接提前关闭一样可重试。
					terminal.Error = wrapProviderError(p.ProviderName(), model, openAIProviderError(fmt.Errorf("finish_reason=%q: %w", finishReason, io.ErrUnexpectedEOF), 0, p.quotaMarkers))
				} else if refusal.Len() > 0 {
					terminal.Error = agentErrors.Newf(agentErrors.KindRejected, "%s: request refused: %s", p.ProviderName(), refusal.String())
				} else if len(order) > 0 && (finishReason == shared.FinishReasonLength || finishReason == shared.FinishReasonContentFilter) {
					// 工具参数可能只写了一半，不能交给调用方执行。
					kind := agentErrors.KindInternal
					if finishReason == shared.FinishReasonContentFilter {
						kind = agentErrors.KindRejected
					}
					terminal.Error = agentErrors.Newf(kind, "%s: incomplete tool calls (finish_reason=%q)", p.ProviderName(), finishReason)
				} else {
					for _, index := range order {
						call := calls[index]
						if b := callArgs[index]; b != nil {
							call.Function.Arguments = b.String()
						}
						if call.ID == "" || call.Function.Name == "" {
							terminal.Error = agentErrors.Newf(agentErrors.KindInternal, "工具调用缺少 ID 或名称")
							terminal.ToolCalls = nil
							break
						}
						terminal.ToolCalls = append(terminal.ToolCalls, *call)
					}
				}
				send(terminal)
				return
			}
			watch.touch()
			if response.Model != "" {
				responseModel = response.Model
			}
			if response.Usage != nil {
				usage = mergeSDKUsage(usage, openAIUsage(response.Usage))
			}

			if len(response.Choices) == 0 {
				continue
			}
			choice := response.Choices[0]
			choice.FinishReason = openai.FinishReason(normalizeFinishReason(string(choice.FinishReason)))
			reasoning.WriteString(choice.Delta.ReasoningContent)
			refusal.WriteString(choice.Delta.Refusal)
			if choice.Delta.FunctionCall != nil {
				fail(agentErrors.Newf(agentErrors.KindInternal, "原生工具流需要 tool_calls 响应，服务返回了旧 function_call 协议"))
				return
			}
			if len(choice.Delta.ToolCalls) > 0 {
				if completeBatchSeen {
					fail(agentErrors.Newf(agentErrors.KindInternal, "完整工具调用结束帧后仍收到工具分片"))
					return
				}
				completeBatch, err := indexCompleteToolBatch(choice.Delta.ToolCalls, string(choice.FinishReason), len(calls) > 0)
				if err != nil {
					fail(err)
					return
				}
				completeBatchSeen = completeBatch
			}
			for _, delta := range choice.Delta.ToolCalls {
				if delta.Index == nil || *delta.Index < 0 {
					fail(agentErrors.Newf(agentErrors.KindInternal, "工具分片缺少有效索引"))
					return
				}
				i := *delta.Index
				call := calls[i]
				if call == nil {
					call = &agentllm.ToolCall{Type: shared.ToolTypeFunction}
					calls[i] = call
					callArgs[i] = &strings.Builder{}
					order = append(order, i)
				}
				if delta.ID != "" {
					call.ID = delta.ID
				}
				call.Function.Name = appendToolName(call.Function.Name, delta.Function.Name, declared)
				_, _ = callArgs[i].WriteString(delta.Function.Arguments) // Builder 的写入不会失败
			}
			content.WriteString(choice.Delta.Content)
			if choice.FinishReason != "" {
				finishReason = string(choice.FinishReason)
			}
			if !send(&agentllm.StreamChunk{
				Delta: choice.Delta.Content, Content: content.String(),
				Role: choice.Delta.Role, FinishReason: string(choice.FinishReason),
			}) {
				return
			}
		}
	}()
	return out, nil
}

// finishReasonAliases 把兼容服务常见的非标准结束原因归一到 OpenAI 取值；表外取值原样透传。
var finishReasonAliases = map[string]string{
	"stop":           "stop",
	"length":         "length",
	"tool_calls":     "tool_calls",
	"content_filter": "content_filter",
	"end_turn":       "stop",
	"stop_sequence":  "stop",
	"eos":            "stop",
	"max_tokens":     "length",
	"tool_use":       "tool_calls",
}

func normalizeFinishReason(reason string) string {
	key := strings.ToLower(strings.TrimSpace(reason))
	if mapped, ok := finishReasonAliases[key]; ok {
		return mapped
	}
	return reason
}

// appendToolName 拼接函数名分片；部分兼容网关在每个分片里重复完整名称，
// 已是声明工具名且拼接结果不是声明工具名时视为重复，不再拼接。
func appendToolName(name, fragment string, declared map[string]bool) string {
	if name == fragment && declared[name] && !declared[name+fragment] {
		return name
	}
	return name + fragment
}

// Google may send complete tool calls without indices in a single terminal frame.
// Only that unambiguous form is accepted; fragmented/mixed batches still fail.
func indexCompleteToolBatch(calls []openai.ToolCall, finish string, hasPrevious bool) (bool, error) {
	missing := false
	for _, call := range calls {
		missing = missing || call.Index == nil
	}
	if !missing {
		return false, nil
	}
	invalid := func() (bool, error) {
		return false, agentErrors.Newf(agentErrors.KindInternal, "缺少索引的工具调用必须为独立、完整的结束帧")
	}
	if hasPrevious || finish != "tool_calls" {
		return invalid()
	}
	ids := make(map[string]bool, len(calls))
	for _, call := range calls {
		var args map[string]json.RawMessage
		if call.Index != nil || call.ID == "" || ids[call.ID] || call.Type != "function" || call.Function.Name == "" || json.Unmarshal([]byte(call.Function.Arguments), &args) != nil || args == nil {
			return invalid()
		}
		ids[call.ID] = true
	}
	for i := range calls {
		index := i
		calls[i].Index = &index
	}
	return true, nil
}
