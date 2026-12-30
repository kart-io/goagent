package constants

import "time"

// Provider identifies a model provider. Custom providers convert from a
// string.
type Provider string

// Model providers.
const (
	ProviderOpenAI      Provider = "openai"
	ProviderGemini      Provider = "gemini"
	ProviderDeepSeek    Provider = "deepseek"
	ProviderOllama      Provider = "ollama"
	ProviderSiliconFlow Provider = "siliconflow"
	ProviderKimi        Provider = "kimi"
	ProviderMiniMax     Provider = "minimax"
	ProviderCustom      Provider = "custom"
	ProviderAnthropic   Provider = "anthropic"
)

// Provider environment variable names.
const (
	EnvOpenAIAPIKey         = "OPENAI_API_KEY" // #nosec G101 -- variable name, not a credential
	EnvOpenAIBaseURL        = "OPENAI_BASE_URL"
	EnvOpenAIModel          = "OPENAI_MODEL"
	EnvAnthropicAPIKey      = "ANTHROPIC_API_KEY" // #nosec G101 -- variable name, not a credential
	EnvAnthropicBaseURL     = "ANTHROPIC_BASE_URL"
	EnvAnthropicModel       = "ANTHROPIC_MODEL"
	EnvKimiAPIKey           = "KIMI_API_KEY" // #nosec G101 -- variable name, not a credential
	EnvKimiBaseURL          = "KIMI_BASE_URL"
	EnvKimiModel            = "KIMI_MODEL"
	EnvMiniMaxAPIKey        = "MINIMAX_API_KEY" // #nosec G101 -- variable name, not a credential
	EnvMiniMaxBaseURL       = "MINIMAX_BASE_URL"
	EnvMiniMaxModel         = "MINIMAX_MODEL"
	EnvSiliconFlowAPIKey    = "SILICONFLOW_API_KEY" // #nosec G101 -- variable name, not a credential
	EnvSiliconFlowBaseURL   = "SILICONFLOW_BASE_URL"
	EnvSiliconFlowModel     = "SILICONFLOW_MODEL"
	EnvDeepSeekAPIKey       = "DEEPSEEK_API_KEY" // #nosec G101 -- variable name, not a credential
	EnvDeepSeekBaseURL      = "DEEPSEEK_BASE_URL"
	EnvDeepSeekModel        = "DEEPSEEK_MODEL"
	EnvGeminiAPIKey         = "GEMINI_API_KEY" // #nosec G101 -- variable name, not a credential
	EnvGeminiBaseURL        = "GEMINI_BASE_URL"
	EnvGeminiModel          = "GEMINI_MODEL"
	EnvGeminiEmbeddingModel = "GEMINI_EMBEDDING_MODEL"
	EnvOllamaBaseURL        = "OLLAMA_BASE_URL"
	EnvOllamaModel          = "OLLAMA_MODEL"
)

// Provider defaults.
const (
	DefaultTemperature = 0.7
	DefaultTopP        = 1.0
)

// Provider endpoints and models.
const (
	OpenAIBaseURL               = "https://api.openai.com/v1"
	AnthropicBaseURL            = "https://api.anthropic.com"
	AnthropicDefaultModel       = "claude-opus-5-5"
	GeminiBaseURL               = "https://generativelanguage.googleapis.com"
	GeminiDefaultModel          = "gemini-3.5-flash-lite"
	GeminiDefaultEmbeddingModel = "gemini-embedding-001"
	GeminiAPIVersion            = "v1beta"
	KimiBaseURL                 = "https://api.moonshot.cn/v1"
	MiniMaxBaseURL              = "https://api.minimaxi.com/v1"
	SiliconFlowBaseURL          = "https://api.siliconflow.cn/v1"
	DeepSeekDefaultModel        = "deepseek-flash"
	DeepSeekBaseURL             = "https://api.deepseek.com/v1"
)

// Image generation endpoints and models. Base URLs exclude the API version path.
const (
	OpenAIImageBaseURL      = "https://api.openai.com"
	OpenAIImageDefaultModel = "gpt-image-2.5-flare"
	// MiniMaxImageBaseURL is the international API root. Mainland China
	// accounts use https://api.minimaxi.com or https://api.minimax.cn.
	MiniMaxImageBaseURL      = "https://api.minimax.io"
	MiniMaxImageDefaultModel = "image-01"
	GeminiImageDefaultModel  = "gemini-nano-banana-3"
)

// Common LLM finish reasons and tool call types.
const (
	FinishReasonStop          = "stop"
	FinishReasonToolCalls     = "tool_calls"
	FinishReasonLength        = "length"
	FinishReasonContentFilter = "content_filter"
	ToolTypeFunction          = "function"

	// FinishReasonInsufficientResource is returned by DeepSeek when the backend
	// runs out of resources and interrupts the generation.
	FinishReasonInsufficientResource = "insufficient_system_resource"
	// FinishReasonAborted is returned by DeepSeek when the generation was
	// interrupted.
	FinishReasonAborted = "aborted"
)

// Retry settings.
const (
	DefaultMaxAttempts = 3
	DefaultBaseDelay   = 1 * time.Second
	DefaultMaxDelay    = 30 * time.Second
)

// Local provider endpoint.
const (
	OllamaBaseURL = "http://localhost:11434/v1"
)

// Provider default models.
const (
	KimiDefaultModel        = "kimi-k3.2-flash"
	MiniMaxDefaultModel     = "MiniMax-M3.1-Flash"
	SiliconFlowDefaultModel = "Qwen/Qwen3.6-35B-A3B"
	OllamaDefaultModel      = "llama3.1"
)
