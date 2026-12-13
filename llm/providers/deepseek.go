package providers

import (
	"context"
	"strings"
	"time"

	"github.com/go-resty/resty/v2"

	"github.com/kart-io/goagent/codec/json"
	shared "github.com/kart-io/goagent/constants"
	agentErrors "github.com/kart-io/goagent/errors"
	agentllm "github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/llm/common"
	"github.com/kart-io/goagent/utils/httpclient"
)

func restyResponseToHTTPError(resp *resty.Response) common.HTTPError {
	headers := make(map[string]string)
	for k, v := range resp.Header() {
		if len(v) > 0 {
			headers[k] = v[0]
		}
	}
	return common.HTTPError{
		StatusCode: resp.StatusCode(),
		Body:       resp.String(),
		Headers:    headers,
	}
}

// DeepSeekProvider implements LLM interface for DeepSeek
type DeepSeekProvider struct {
	*common.BaseProvider
	*common.ProviderCapabilities
	client  *httpclient.Client
	apiKey  string
	baseURL string
}

// NewDeepSeekWithOptions creates a new DeepSeek provider using options pattern
func NewDeepSeekWithOptions(opts ...agentllm.ClientOption) (*DeepSeekProvider, error) {
	// 创建 common.BaseProvider，统一处理 Options
	base := common.NewBaseProvider(opts...)
	if base.Config.EmbeddingRetries < 0 {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "%s: %s: %s", string(shared.ProviderDeepSeek), "embedding_retries", "deepseek embedding retries must not be negative")
	}

	// 应用 Provider 特定的默认值
	base.ApplyProviderDefaults(
		shared.ProviderDeepSeek,
		shared.DeepSeekBaseURL,
		shared.DeepSeekDefaultModel,
		shared.EnvDeepSeekBaseURL,
		shared.EnvDeepSeekModel,
	)

	// 统一处理 API Key
	if err := base.EnsureAPIKey(shared.EnvDeepSeekAPIKey, shared.ProviderDeepSeek); err != nil {
		return nil, err
	}

	headers := map[string]string{
		"Content-Type":  "application/json",
		"Accept":        "application/json",
		"Authorization": "Bearer " + base.Config.APIKey,
	}
	for k, v := range base.Config.CustomHeaders {
		headers[k] = v
	}
	client := httpclient.GetOrCreateClient(&httpclient.Config{
		Timeout:    base.GetTimeout(),
		Headers:    headers,
		BaseURL:    base.Config.BaseURL,
		HTTPClient: base.Config.HTTPClient,
	})

	provider := &DeepSeekProvider{
		BaseProvider: base,
		ProviderCapabilities: common.NewProviderCapabilities(
			agentllm.CapabilityCompletion,
			agentllm.CapabilityChat,
			agentllm.CapabilityStreaming,
			agentllm.CapabilityStructuredStreaming,
			agentllm.CapabilityToolStreaming,
			agentllm.CapabilityToolCalling,
		),
		client:  client,
		apiKey:  base.Config.APIKey,
		baseURL: base.Config.BaseURL,
	}

	return provider, nil
}

// Embed retains a legacy OpenAI-compatible embedding request for custom
// endpoints. It is not advertised as a verified DeepSeek embedding capability.
func (p *DeepSeekProvider) Embed(ctx context.Context, text string) ([]float32, error) {
	// DeepSeek embeddings API
	type EmbedRequest struct {
		Model string   `json:"model"`
		Input []string `json:"input"`
	}

	type EmbedResponse struct {
		Object string `json:"object"`
		Data   []struct {
			Object    string    `json:"object"`
			Embedding []float32 `json:"embedding"`
			Index     int       `json:"index"`
		} `json:"data"`
		Model string `json:"model"`
		Usage struct {
			PromptTokens int `json:"prompt_tokens"`
			TotalTokens  int `json:"total_tokens"`
		} `json:"usage"`
	}

	embedModel := p.Config.EmbeddingModel
	if embedModel == "" {
		embedModel = shared.DeepSeekDefaultEmbeddingModel
	}
	req := EmbedRequest{
		Model: embedModel,
		Input: []string{text},
	}

	resp, err := p.callAPI(ctx, "/embeddings", embedModel, req)
	if err != nil {
		return nil, err
	}

	var embedResp EmbedResponse
	if err := json.Decode(strings.NewReader(resp.String()), &embedResp); err != nil {
		return nil, agentErrors.Wrap(err, agentErrors.KindInternal, "invalid JSON")
	}

	if len(embedResp.Data) == 0 {
		return nil, agentErrors.Newf(agentErrors.KindInternal, "LLM response error (%s/%s): %s", p.ProviderName(), embedModel, "no embeddings in response")
	}

	return embedResp.Data[0].Embedding, nil
}

// Provider returns the provider type
func (p *DeepSeekProvider) Provider() shared.Provider {
	return shared.ProviderDeepSeek
}

// MaxTokens returns the max tokens setting
func (p *DeepSeekProvider) MaxTokens() int {
	return p.MaxTokensValue()
}

// Helper methods

// callAPI makes an API call to DeepSeek with retry logic; model names the
// requested model in errors.
func (p *DeepSeekProvider) callAPI(ctx context.Context, endpoint, model string, payload interface{}) (*resty.Response, error) {
	url := p.baseURL + endpoint

	// Use the shared retry logic from common.BaseProvider
	retryConfig := common.RetryConfig{
		Retries:   p.Config.EmbeddingRetries,
		BaseDelay: 1 * time.Second,
		MaxDelay:  10 * time.Second,
	}

	return common.ExecuteWithRetry(ctx, retryConfig, p.ProviderName(), func(ctx context.Context) (*resty.Response, error) {
		resp, err := p.client.R().
			SetContext(ctx).
			SetBody(payload).
			Post(url)
		if err != nil {
			return nil, wrapProviderError(p.ProviderName(), model, &agentllm.ProviderError{Err: err})
		}

		if !resp.IsSuccess() {
			// Use shared HTTP error mapping
			httpErr := restyResponseToHTTPError(resp)
			return nil, common.MapHTTPError(httpErr, p.ProviderName(), model, func(body string) string {
				// Extract error message from DeepSeek response if possible
				var errorResp struct {
					Error struct {
						Message string `json:"message"`
						Type    string `json:"type"`
					} `json:"error"`
				}
				if err := json.Unmarshal([]byte(body), &errorResp); err == nil && errorResp.Error.Message != "" {
					return errorResp.Error.Message
				}
				return body
			})
		}

		return resp, nil
	})
}

// DeepSeekStreamingProvider extends DeepSeekProvider with advanced streaming
type DeepSeekStreamingProvider struct {
	*DeepSeekProvider
}

// NewDeepSeekStreamingWithOptions creates a streaming-optimized provider using options pattern
func NewDeepSeekStreamingWithOptions(opts ...agentllm.ClientOption) (*DeepSeekStreamingProvider, error) {
	base, err := NewDeepSeekWithOptions(opts...)
	if err != nil {
		return nil, err
	}

	return &DeepSeekStreamingProvider{
		DeepSeekProvider: base,
	}, nil
}

// NewDeepSeekStreaming creates a streaming-optimized provider
func NewDeepSeekStreaming(config *agentllm.LLMOptions) (*DeepSeekStreamingProvider, error) {
	base, err := NewDeepSeekWithOptions(common.ConfigToOptions(config)...)
	if err != nil {
		return nil, err
	}

	return &DeepSeekStreamingProvider{
		DeepSeekProvider: base,
	}, nil
}

// StreamWithMetadata streams tokens with additional metadata over the native SSE path.
// "finish" is sent only after a complete stream; a truncated stream ends with "error".
// The timeout only bounds receiving the response headers and stops once the
// stream starts; consumers must cancel ctx when they stop reading, otherwise
// the goroutine and connection are not released.
func (p *DeepSeekStreamingProvider) StreamWithMetadata(ctx context.Context, prompt string) (<-chan TokenWithMetadata, error) {
	model := p.GetModel("")
	chunks, err := p.nativeStreamProvider().CompleteStream(ctx, &agentllm.CompletionRequest{Messages: []agentllm.Message{agentllm.UserMessage(prompt)}})
	if err != nil {
		return nil, err
	}

	tokens := make(chan TokenWithMetadata, 100)
	go func() {
		defer close(tokens)

		tokenCount := 0
		for chunk := range chunks {
			var token TokenWithMetadata
			switch {
			case chunk.Done && chunk.Error != nil:
				token = TokenWithMetadata{Type: "error", Error: chunk.Error}
			case chunk.Done:
				token = TokenWithMetadata{
					Type: "finish",
					Metadata: map[string]interface{}{
						"total_tokens": tokenCount,
						"model":        model,
					},
				}
			case chunk.Delta != "":
				tokenCount++
				token = TokenWithMetadata{
					Type:    "token",
					Content: chunk.Delta,
					Metadata: map[string]interface{}{
						"index":         tokenCount,
						"finish_reason": chunk.FinishReason,
					},
				}
			default:
				continue
			}
			select {
			case tokens <- token:
			case <-ctx.Done():
				return
			}
		}
	}()

	return tokens, nil
}
