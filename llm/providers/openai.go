package providers

import (
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/sashabaranov/go-openai"

	shared "github.com/kart-io/goagent/constants"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	agentllm "github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/llm/internal/common"
)

// OpenAIProvider implements LLM interface for OpenAI
type OpenAIProvider struct {
	providerCore
	client *openai.Client
	// reasoning 表示服务接受 reasoning_effort；不接受时显式推理配置在请求前报错。
	reasoning bool
	// thinkingSwitch 为 true 时，effort=none 不发送 reasoning_effort。
	thinkingSwitch bool
	// imageCompletionTokens 为 true 时，带图片的请求把输出上限发为 max_completion_tokens。
	imageCompletionTokens bool
	// imageMIMEs 是服务文档列出的图片类型；nil 表示不校验。
	imageMIMEs map[string]bool
	// thinkingNoneOnly 用于不接受 reasoning_effort 的服务（DeepSeek）：只接受 effort=none 并改发 thinking 禁用，
	// 其余推理配置仍在请求前报错。
	thinkingNoneOnly bool
	// disableThinkingForModel 在 thinkingSwitch 为 true 且 effort=none 时，判断目标模型是否需要注入 thinking 禁用字段。
	disableThinkingForModel func(model string) bool
	// quotaMarkers 声明服务专有的额度耗尽错误消息片段。
	quotaMarkers []string
}

// NewOpenAIWithOptions creates a new OpenAI provider using options pattern
func NewOpenAIWithOptions(opts ...agentllm.ClientOption) (*OpenAIProvider, error) {
	return newOpenAICompatible(openAICompatibleSpec{
		provider:       shared.ProviderOpenAI,
		defaultBaseURL: shared.OpenAIBaseURL,
		defaultModel:   openai.GPT4TurboPreview,
		envAPIKey:      shared.EnvOpenAIAPIKey,
		envBaseURL:     shared.EnvOpenAIBaseURL,
		envModel:       shared.EnvOpenAIModel,
		reasoning:      true,
		imageMIMEs:     openAIImageMIMEs,
		capabilities: []agentllm.Capability{
			agentllm.CapabilityCompletion,
			agentllm.CapabilityChat,
			agentllm.CapabilityStreaming,
			agentllm.CapabilityStructuredStreaming,
			agentllm.CapabilityToolStreaming,
			agentllm.CapabilityToolCalling,
			agentllm.CapabilityEmbedding,
			agentllm.CapabilityVision,
			agentllm.CapabilityJSON,
		},
	}, opts...)
}

// openAICompatibleSpec 描述走 OpenAI Chat Completions 协议的服务：身份、默认值与声明的能力。
type openAICompatibleSpec struct {
	provider                        shared.Provider
	defaultBaseURL, defaultModel    string
	envAPIKey, envBaseURL, envModel string
	// apiKeyOptional 用于本地服务：未提供密钥时发送占位值，SDK 要求非空。
	apiKeyOptional bool
	reasoning      bool
	// thinkingSwitch 表示服务用 thinking 开关控制推理：effort=none 时按模型改写为 thinking 禁用。
	thinkingSwitch bool
	// disableThinkingForModel 在 thinkingSwitch 为 true 时指定哪些模型需要发送 thinking 禁用字段。
	disableThinkingForModel func(model string) bool
	// quotaMarkers 声明该服务专有的额度耗尽错误消息片段。
	quotaMarkers []string
	// reasoningSplit 表示服务缺省把思维链内联在 content 中，须在请求体声明 reasoning_split 才分到 reasoning_content。
	reasoningSplit bool
	// imageCompletionTokens 表示服务的视觉接口只读 max_completion_tokens、忽略 max_tokens。
	imageCompletionTokens bool
	// imageMIMEs 是服务文档列出的图片类型，出站前据此校验 data: URI；nil 表示类型依模型而定、原样转发。
	imageMIMEs   map[string]bool
	capabilities []agentllm.Capability
}

// openAICompatibleCapabilities 是兼容服务的保守能力集：Embed 固定使用 OpenAI 的向量模型，
// 视觉与 JSON 模式依赖具体模型，因此不声明。
var openAICompatibleCapabilities = []agentllm.Capability{
	agentllm.CapabilityCompletion,
	agentllm.CapabilityChat,
	agentllm.CapabilityStreaming,
	agentllm.CapabilityStructuredStreaming,
	agentllm.CapabilityToolStreaming,
	agentllm.CapabilityToolCalling,
}

// unlimitedEmptyMessages 取消 SDK 对连续非数据行的上限（默认 300）：服务排队时会一直发送保活注释，
// 等待多久由 StreamIdleTimeout 与 StreamTimeout 决定。
const unlimitedEmptyMessages = math.MaxUint32

func newOpenAICompatible(spec openAICompatibleSpec, opts ...agentllm.ClientOption) (*OpenAIProvider, error) {
	base := common.NewBaseProvider(opts...)
	base.ApplyProviderDefaults(spec.provider, spec.defaultBaseURL, spec.defaultModel, spec.envBaseURL, spec.envModel)
	if err := validateEmbeddingDimensions(spec.provider, base.Config.EmbeddingDimensions); err != nil {
		return nil, err
	}

	if spec.apiKeyOptional {
		if err := base.RejectReasoning(nil); err != nil {
			return nil, err
		}
		if base.Config.APIKey == "" && spec.envAPIKey != "" {
			base.Config.APIKey = os.Getenv(spec.envAPIKey)
		}
		if base.Config.APIKey == "" {
			base.Config.APIKey = string(spec.provider)
		}
	} else if err := base.EnsureAPIKey(spec.envAPIKey, spec.provider); err != nil {
		return nil, err
	}

	timeout := base.GetTimeout()

	clientConfig := openai.DefaultConfig(base.Config.APIKey)
	if base.Config.BaseURL != "" {
		clientConfig.BaseURL = base.Config.BaseURL
	}
	var doer openai.HTTPDoer = retryAfterDoer{next: nonSSEDoer{next: responseHeaderTimeoutClient(timeout, base.Config.CustomHeaders, base.Config.HTTPClient)}}
	if spec.thinkingSwitch {
		doer = thinkingDisabledDoer{next: doer}
	}
	if spec.reasoningSplit {
		doer = reasoningSplitDoer{next: doer}
	}
	clientConfig.HTTPClient = omittedFieldsDoer{next: doer}
	clientConfig.EmptyMessagesLimit = unlimitedEmptyMessages

	return &OpenAIProvider{
		providerCore:            providerCore{base: base, caps: common.NewProviderCapabilities(spec.capabilities...)},
		client:                  openai.NewClientWithConfig(clientConfig),
		reasoning:               spec.reasoning,
		thinkingSwitch:          spec.thinkingSwitch,
		disableThinkingForModel: spec.disableThinkingForModel,
		quotaMarkers:            spec.quotaMarkers,
		imageCompletionTokens:   spec.imageCompletionTokens,
		imageMIMEs:              spec.imageMIMEs,
	}, nil
}

// responseHeaderTimeoutClient 把超时用作拿到响应头的时限：非流式请求在生成完毕后才返回响应头，因而整体受限；
// 流式请求的响应头随首块到达，之后的读取只受 ctx 控制，长回复不会被截断。
// headers 来自 WithCustomHeaders，覆盖 SDK 设置的同名头，不随跨主机重定向发出；
// SDK 用专用头发送的密钥同样去掉，net/http 只会去掉标准的认证头。
// injected 来自 WithHTTPClient：其 Transport 取代 http.DefaultTransport，CheckRedirect 原样沿用。
func responseHeaderTimeoutClient(timeout time.Duration, headers map[string]string, injected *http.Client) *http.Client {
	t := headerTimeoutTransport{timeout: timeout, headers: headers}
	client := &http.Client{}
	if injected != nil {
		t.base = injected.Transport
		client.CheckRedirect = injected.CheckRedirect
	}
	client.Transport = t
	return client
}

// headerTimeoutTransport 默认每次请求都使用当时的 http.DefaultTransport（宿主可能替换为 otelhttp、httpmock 等任意实现），
// 连接池也由它统一持有；base 非空时改用 base。计时从发起请求开始，覆盖建连与写请求。
type headerTimeoutTransport struct {
	timeout time.Duration
	headers map[string]string
	base    http.RoundTripper
}

func (t headerTimeoutTransport) roundTripper() http.RoundTripper {
	if t.base != nil {
		return t.base
	}
	return http.DefaultTransport
}

func (t headerTimeoutTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	configured := onConfiguredHost(req)
	if len(t.headers) > 0 || !configured {
		req = req.Clone(req.Context())
	}
	if configured {
		for key, value := range t.headers {
			req.Header.Set(key, value)
		}
	} else {
		req.Header.Del("X-Goog-Api-Key") // Gemini SDK 的密钥头，标准库重定向时不当作敏感头剥离
	}
	if t.timeout <= 0 {
		return t.roundTripper().RoundTrip(req)
	}
	ctx, cancel := context.WithCancel(req.Context())
	timer := time.AfterFunc(t.timeout, cancel)
	resp, err := t.roundTripper().RoundTrip(req.WithContext(ctx))
	// 定时器已触发时 ctx 已取消，即便响应恰好返回其 Body 也不可读，统一按超时处理。
	if !timer.Stop() {
		if err == nil {
			_ = resp.Body.Close()
		}
		return nil, errResponseHeaderTimeout
	}
	if err != nil {
		cancel()
		return nil, err
	}
	resp.Body = &cancelOnCloseBody{ReadCloser: resp.Body, cancel: cancel}
	return resp, nil
}

// onConfiguredHost 判断本跳是否仍发往最初请求的主机或其子域名，与标准库保留敏感头的条件一致。
// 自定义头可能是网关凭据，跨主机重定向后不能重新加上；找不到最初请求时按已离开处理。
func onConfiguredHost(req *http.Request) bool {
	first := req
	for first.Response != nil {
		if first = first.Response.Request; first == nil {
			return false
		}
	}
	host, origin := strings.ToLower(req.URL.Hostname()), strings.ToLower(first.URL.Hostname())
	return host == origin || strings.HasSuffix(host, "."+origin)
}

type cancelOnCloseBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelOnCloseBody) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

// errResponseHeaderTimeout 实现 net.Error 且 Timeout() 为 true，与 http.Transport.ResponseHeaderTimeout 的错误可同样识别。
var errResponseHeaderTimeout error = responseHeaderTimeoutError{}

type responseHeaderTimeoutError struct{}

func (responseHeaderTimeoutError) Error() string   { return "等待响应头超时" }
func (responseHeaderTimeoutError) Timeout() bool   { return true }
func (responseHeaderTimeoutError) Temporary() bool { return true }

// convertTools 复用现有 JSON Schema 转换，并采用现代工具协议。
func (p *OpenAIProvider) convertTools(tools []interfaces.Tool) ([]openai.Tool, error) {
	functions, err := p.convertToolsToFunctions(tools)
	if err != nil {
		return nil, err
	}
	result := make([]openai.Tool, len(functions))
	for i := range functions {
		result[i] = openai.Tool{Type: openai.ToolTypeFunction, Function: &functions[i]}
	}
	return result, nil
}

// Embed embeds one text through EmbedBatch.
func (p *OpenAIProvider) Embed(ctx context.Context, text string) ([]float32, error) {
	vecs, err := p.EmbedBatch(ctx, []string{text})
	if err != nil {
		return nil, err
	}
	return vecs[0], nil
}

// EmbedBatch sends all texts in one request and returns vectors in input order.
// It uses the model set by llm.WithEmbeddingModel, defaulting to text-embedding-ada-002.
func (p *OpenAIProvider) EmbedBatch(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "%s: embedding input is required", p.ProviderName())
	}
	model := openai.EmbeddingModel(p.base.Config.EmbeddingModel)
	if model == "" {
		model = openai.AdaEmbeddingV2
	}

	ctx, retryAfter := withRetryAfterSlot(ctx)
	resp, err := p.client.CreateEmbeddings(ctx, openai.EmbeddingRequest{
		Input:      texts,
		Model:      model,
		Dimensions: p.base.Config.EmbeddingDimensions,
	})
	if err != nil {
		return nil, wrapProviderError(p.ProviderName(), string(model), openAIProviderError(err, *retryAfter, p.quotaMarkers))
	}

	if len(resp.Data) != len(texts) {
		return nil, agentErrors.Newf(agentErrors.KindInternal, "LLM response error (%s/%s): %s", p.ProviderName(), string(model), fmt.Sprintf("expected %d embeddings, got %d", len(texts), len(resp.Data)))
	}
	out := make([][]float32, len(texts))
	for _, d := range resp.Data {
		if d.Index < 0 || d.Index >= len(texts) || out[d.Index] != nil {
			return nil, agentErrors.Newf(agentErrors.KindInternal, "LLM response error (%s/%s): %s", p.ProviderName(), string(model), fmt.Sprintf("invalid or duplicate embedding index %d", d.Index))
		}
		if len(d.Embedding) == 0 {
			return nil, agentErrors.Newf(agentErrors.KindInternal, "LLM response error (%s/%s): %s", p.ProviderName(), string(model), fmt.Sprintf("empty embedding at index %d", d.Index))
		}
		out[d.Index] = d.Embedding
	}
	return out, nil
}

func validateEmbeddingDimensions(provider shared.Provider, n int) error {
	if n < 0 {
		return agentErrors.Newf(agentErrors.KindInvalidConfig, "%s: %s: %s", string(provider), "embedding_dimensions", "must not be negative")
	}
	return nil
}

// Provider returns the provider type
func (p *OpenAIProvider) Provider() shared.Provider {
	return p.base.Config.Provider
}

// ModelName returns the model name
func (p *OpenAIProvider) ModelName() string {
	return p.base.GetModel("")
}

// MaxTokens returns the max tokens setting
func (p *OpenAIProvider) MaxTokens() int {
	return p.base.GetMaxTokens(0)
}

// convertToolsToFunctions converts our tools to OpenAI function format.
// It returns an error when a tool schema is not a valid JSON object.
func (p *OpenAIProvider) convertToolsToFunctions(tools []interfaces.Tool) ([]openai.FunctionDefinition, error) {
	functions := make([]openai.FunctionDefinition, len(tools))
	for i, tool := range tools {
		raw := tool.ArgsSchema()
		schema, err := parseToolSchema(p.ProviderName(), tool.Name(), raw)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(raw) == "" {
			schema = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		functions[i] = openai.FunctionDefinition{Name: tool.Name(), Description: tool.Description(), Parameters: schema}
	}
	return functions, nil
}

// TokenWithMetadata represents a streaming token with additional info
// Used by advanced streaming implementations
type TokenWithMetadata struct {
	Type     string // "token", "error", "finish"
	Content  string
	Error    error
	Metadata map[string]interface{}
}
