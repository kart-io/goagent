package providers

import (
	"context"
	"math"
	"reflect"
	"strings"

	"google.golang.org/genai"

	"github.com/kart-io/goagent/codec/json"
	shared "github.com/kart-io/goagent/constants"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	llm "github.com/kart-io/goagent/llm"
)

var (
	_ llm.ToolStreamClient     = (*GeminiProvider)(nil)
	_ llm.EmbeddingClient      = (*GeminiProvider)(nil)
	_ llm.BatchEmbeddingClient = (*GeminiProvider)(nil)
)

// CompleteStream streams a completion without tools. The first response is
// fetched before returning, so initial HTTP errors are returned directly.
func (p *GeminiProvider) CompleteStream(ctx context.Context, req *llm.CompletionRequest) (<-chan *llm.StreamChunk, error) {
	return p.stream(ctx, req, nil)
}

// CompleteToolsStream is CompleteStream with tools exposed as Gemini function
// declarations.
func (p *GeminiProvider) CompleteToolsStream(ctx context.Context, req *llm.CompletionRequest, tools []interfaces.Tool) (<-chan *llm.StreamChunk, error) {
	return p.stream(ctx, req, tools)
}

// geminiMessages reconstructs tool responses from the matching assistant calls.
// Parallel results form one user content, in call order, including native IDs.
func geminiMessages(messages []llm.Message, configuredSystem string) ([]*genai.Content, []string, error) {
	var contents []*genai.Content
	var system []string
	if configuredSystem != "" {
		system = append(system, configuredSystem)
	}
	pending := map[string]*genai.FunctionCall{}
	var order []string
	responses := map[string]*genai.Part{}
	for _, msg := range messages {
		if len(msg.Images) > 0 && msg.Role != shared.RoleUser {
			return nil, nil, agentErrors.New(agentErrors.KindInvalidInput, "gemini: images are only supported on user messages")
		}
		if msg.Role != shared.RoleTool && len(pending) > 0 {
			return nil, nil, agentErrors.Newf(agentErrors.KindInvalidInput, "gemini: missing tool responses before next message")
		}
		if msg.Role != shared.RoleAssistant && (msg.ProviderState != nil || len(msg.ToolCalls) > 0) {
			return nil, nil, agentErrors.Newf(agentErrors.KindInvalidInput, "gemini: native state and calls require assistant role")
		}
		if msg.Role != shared.RoleTool && msg.ToolCallID != "" {
			return nil, nil, agentErrors.Newf(agentErrors.KindInvalidInput, "gemini: tool_call_id requires tool role")
		}
		switch msg.Role {
		case shared.RoleSystem:
			system = append(system, msg.Content)
		case shared.RoleUser:
			if len(msg.Images) == 0 {
				contents = append(contents, &genai.Content{Role: shared.RoleUser, Parts: []*genai.Part{{Text: msg.Content}}})
				break
			}
			parts := make([]*genai.Part, 0, len(msg.Images)+1)
			if msg.Content != "" {
				parts = append(parts, &genai.Part{Text: msg.Content})
			}
			for _, img := range msg.Images {
				part, err := geminiImagePart(img)
				if err != nil {
					return nil, nil, err
				}
				parts = append(parts, part)
			}
			contents = append(contents, &genai.Content{Role: shared.RoleUser, Parts: parts})
		case shared.RoleAssistant:
			content, calls, err := geminiAssistant(msg)
			if err != nil {
				return nil, nil, err
			}
			contents = append(contents, content)
			order = nil
			responses = map[string]*genai.Part{}
			for i, call := range msg.ToolCalls {
				if call.ID == "" || pending[call.ID] != nil {
					return nil, nil, agentErrors.Newf(agentErrors.KindInvalidInput, "gemini: missing or duplicate tool call ID")
				}
				pending[call.ID] = calls[i]
				order = append(order, call.ID)
			}
		case shared.RoleTool:
			call := pending[msg.ToolCallID]
			if call == nil || responses[msg.ToolCallID] != nil || (msg.Name != "" && msg.Name != call.Name) {
				return nil, nil, agentErrors.Newf(agentErrors.KindInvalidInput, "gemini: unmatched or duplicate tool response")
			}
			// Preserve the tool's exact text, even when it happens to be valid JSON.
			responses[msg.ToolCallID] = &genai.Part{FunctionResponse: &genai.FunctionResponse{ID: call.ID, Name: call.Name, Response: map[string]any{"output": msg.Content}}}
			if len(responses) == len(pending) {
				content := &genai.Content{Role: shared.RoleUser}
				for _, id := range order {
					content.Parts = append(content.Parts, responses[id])
				}
				contents = append(contents, content)
				pending = map[string]*genai.FunctionCall{}
			}
		default:
			return nil, nil, agentErrors.Newf(agentErrors.KindInvalidInput, "gemini: unsupported message role %q", msg.Role)
		}
	}
	if len(pending) > 0 {
		return nil, nil, agentErrors.Newf(agentErrors.KindInvalidInput, "gemini: missing tool responses")
	}
	if len(contents) == 0 || contents[len(contents)-1].Role != shared.RoleUser {
		return nil, nil, agentErrors.Newf(agentErrors.KindInvalidInput, "gemini: last message must be a user or completed tool response")
	}
	return contents, system, nil
}

// Replaying the original parts preserves signature placement, empty signed
// parts and reasoning parts. Never rebuild or merge signed parts from text.
func geminiAssistant(msg llm.Message) (*genai.Content, []*genai.FunctionCall, error) {
	content := &genai.Content{Role: "model"}
	if state := msg.ProviderState; state != nil {
		if state.Provider != shared.ProviderGemini || json.Unmarshal(state.Data, content) != nil || content.Role != "model" {
			return nil, nil, agentErrors.Newf(agentErrors.KindInvalidInput, "gemini: invalid provider state")
		}
	} else {
		if msg.Content != "" {
			content.Parts = append(content.Parts, &genai.Part{Text: msg.Content})
		}
		for _, call := range msg.ToolCalls {
			// genai 构造请求时经 encoding/json 转成 map，数字总会变成 float64，这里无法保留原文。
			args, ok := call.ArgumentsObject()
			if !ok || call.Function.Name == "" {
				return nil, nil, agentErrors.Newf(agentErrors.KindInvalidInput, "gemini: tool arguments must be an object with a function name")
			}
			content.Parts = append(content.Parts, &genai.Part{FunctionCall: &genai.FunctionCall{ID: call.ID, Name: call.Function.Name, Args: args}})
		}
	}
	var text strings.Builder
	var calls []*genai.FunctionCall
	for _, part := range content.Parts {
		if part == nil {
			return nil, nil, agentErrors.Newf(agentErrors.KindInvalidInput, "gemini: nil native content part")
		}
		if !part.Thought {
			text.WriteString(part.Text)
		}
		if part.FunctionCall != nil {
			calls = append(calls, part.FunctionCall)
		}
	}
	if text.String() != msg.Content || len(calls) != len(msg.ToolCalls) {
		return nil, nil, agentErrors.Newf(agentErrors.KindInvalidInput, "gemini: provider state does not match assistant content")
	}
	for i, call := range calls {
		logical := msg.ToolCalls[i]
		actual := call.Args
		if actual == nil {
			actual = map[string]any{}
		}
		args, ok := logical.ArgumentsObject()
		if logical.Type != "function" || call.Name != logical.Function.Name || (call.ID != "" && call.ID != logical.ID) || !ok || !reflect.DeepEqual(args, actual) {
			return nil, nil, agentErrors.Newf(agentErrors.KindInvalidInput, "gemini: provider state does not match tool call")
		}
	}
	return content, calls, nil
}

// Embed embeds one text through EmbedBatch.
func (p *GeminiProvider) Embed(ctx context.Context, text string) ([]float32, error) {
	vecs, err := p.EmbedBatch(ctx, []string{text})
	if err != nil {
		return nil, err
	}
	return vecs[0], nil
}

// EmbedBatch sends all texts in one EmbedContent call and returns vectors in
// input order. It uses a separate embedding model; chat model settings never select it.
func (p *GeminiProvider) EmbedBatch(ctx context.Context, texts []string) ([][]float32, error) {
	if err := ctx.Err(); err != nil {
		return nil, geminiProviderError(err)
	}
	if len(texts) == 0 {
		return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "gemini: embedding text is required")
	}
	contents := make([]*genai.Content, len(texts))
	for i, text := range texts {
		if strings.TrimSpace(text) == "" {
			return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "gemini: embedding text is required")
		}
		contents[i] = genai.NewContentFromText(text, genai.RoleUser)
	}
	var config *genai.EmbedContentConfig
	if n := p.base.Config.EmbeddingDimensions; n > 0 {
		if n > math.MaxInt32 {
			return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "gemini: embedding dimensions %d exceed int32", n)
		}
		dims := int32(n)
		config = &genai.EmbedContentConfig{OutputDimensionality: &dims}
	}
	ctx, cancel := p.base.WithTimeout(ctx)
	defer cancel()
	response, err := geminiSDKEmbed(func() (*genai.EmbedContentResponse, error) {
		return p.client.Models.EmbedContent(ctx, p.base.Config.EmbeddingModel, contents, config)
	})
	if err != nil {
		return nil, geminiProviderError(err)
	}
	if response == nil || len(response.Embeddings) != len(texts) {
		return nil, agentErrors.Newf(agentErrors.KindInternal, "gemini: missing embedding vector")
	}
	out := make([][]float32, len(texts))
	for i, embedding := range response.Embeddings {
		if embedding == nil || len(embedding.Values) == 0 {
			return nil, agentErrors.Newf(agentErrors.KindInternal, "gemini: missing embedding vector")
		}
		nonzero := false
		for _, value := range embedding.Values {
			v := float64(value)
			if math.IsNaN(v) || math.IsInf(v, 0) {
				return nil, agentErrors.Newf(agentErrors.KindInternal, "gemini: non-finite embedding value")
			}
			nonzero = nonzero || value != 0
		}
		if !nonzero {
			return nil, agentErrors.Newf(agentErrors.KindInternal, "gemini: zero embedding vector")
		}
		out[i] = embedding.Values
	}
	return out, nil
}

func geminiSDKEmbed(call func() (*genai.EmbedContentResponse, error)) (response *genai.EmbedContentResponse, err error) {
	defer func() {
		if recover() != nil {
			response, err = nil, agentErrors.Newf(agentErrors.KindInternal, "gemini: SDK failed to decode embedding response")
		}
	}()
	return call()
}
