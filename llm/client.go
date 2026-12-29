package llm

import (
	"context"
	"net/http"
	"time"

	"github.com/kart-io/goagent/codec/json"
	shared "github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/usage"
	"github.com/kart-io/goagent/interfaces"
)

// Client is the only required interface for an LLM client: streaming
// completion plus the provider identity. Use Complete to collect the stream
// when a full response is needed; callers must cancel ctx when they stop
// reading.
type Client interface {
	CompleteStream(ctx context.Context, req *CompletionRequest) (<-chan *StreamChunk, error)
	Provider() shared.Provider
}

// Message defines a chat message.
type Message struct {
	Role    string `json:"role"`           // "system", "user", "assistant"
	Content string `json:"content"`        // message content
	Name    string `json:"name,omitempty"` // optional message name
	// ToolCalls and ToolCallID preserve the native assistant/tool conversation
	// relationship.
	ToolCalls        []ToolCall `json:"tool_calls,omitempty"`
	ReasoningContent string     `json:"reasoning_content,omitempty"`
	ToolCallID       string     `json:"tool_call_id,omitempty"`
	// ProviderState preserves opaque response parts (e.g. Gemini signatures).
	// Replay unchanged with the matching assistant content and tool calls.
	ProviderState *ProviderState `json:"provider_state,omitzero"`
	// Images are sent with the message. OpenAI-compatible, Anthropic and native
	// Gemini providers support them; DeepSeek rejects them.
	Images []ImagePart `json:"images,omitempty"`
	// Kind is the out-of-band identity of the message. It is never serialized
	// to providers or hashed into request intents; session logs persist it
	// separately.
	Kind Kind `json:"-"`
}

// Kind identifies messages that context policies must recognize regardless of
// their text.
type Kind string

const (
	// KindNone is an ordinary message.
	KindNone Kind = ""
	// KindAnchor is a pinned goal anchor.
	KindAnchor Kind = "anchor"
	// KindSummary is a compaction summary.
	KindSummary Kind = "summary"
	// KindContextResult is a reference that replaced an offloaded tool result.
	KindContextResult Kind = "context_result"
)

// ImagePart is one image carried by a message.
type ImagePart struct {
	// URL is an https address or a data: URI. It is what providers send.
	URL string `json:"url,omitempty"`
	// Ref is an opaque host reference to the image. It lives in stored history
	// only: a resolver must fill URL before a request, and providers refuse a
	// part with Ref set and URL empty.
	Ref string `json:"ref,omitempty"`
	// MIME is the media type of the referenced image.
	MIME string `json:"mime,omitempty"`
	// SHA256 is the hex digest of the referenced image bytes.
	SHA256 string `json:"sha256,omitempty"`
}

// ProviderState holds opaque provider-specific continuation state attached to a message.
type ProviderState struct {
	Provider shared.Provider `json:"provider"`
	Data     json.RawMessage `json:"data"`
}

// CompletionRequest defines a completion request.
type CompletionRequest struct {
	Reasoning *usage.ReasoningConfig `json:"reasoning,omitzero"`
	// TemperatureSet makes Temperature=0 explicitly override the client default;
	// JSON maintains it automatically based on whether the field is present.
	TemperatureSet bool      `json:"-"`
	Messages       []Message `json:"messages"`             // message list
	Temperature    float64   `json:"temperature,omitzero"` // temperature (0.0-2.0)
	MaxTokens      int       `json:"max_tokens,omitzero"`  // maximum tokens
	Model          string    `json:"model,omitempty"`      // model name
	Stop           []string  `json:"stop,omitempty"`       // stop sequences
	TopP           float64   `json:"top_p,omitzero"`       // top-p sampling
}

// CompletionResponse defines a completion response.
type CompletionResponse struct {
	ResponseModel string `json:"response_model,omitempty"`
	Content       string `json:"content"` // generated content
	Model         string `json:"model"`   // model used

	TokensUsed   int                    `json:"tokens_used,omitzero"`    // tokens used
	FinishReason string                 `json:"finish_reason,omitempty"` // finish reason
	Provider     string                 `json:"provider,omitempty"`      // provider
	Usage        *interfaces.TokenUsage `json:"usage,omitzero"`          // detailed token usage
}

// ResponseFormat defines the response format type.
type ResponseFormat struct {
	Type string `json:"type"` // "text" or "json_object"
}

// Predefined response format constants.
var (
	// ResponseFormatText is the plain text format.
	ResponseFormatText = &ResponseFormat{Type: "text"}
	// ResponseFormatJSON is the JSON object format.
	ResponseFormatJSON = &ResponseFormat{Type: "json_object"}
)

// LLMOptions defines the LLM configuration.
type LLMOptions struct {
	Reasoning *usage.ReasoningConfig `json:"reasoning,omitzero"`
	// TemperatureSet distinguishes an explicit zero from an unset value;
	// WithTemperature and JSON decoding maintain it automatically.
	TemperatureSet bool `json:"-"`
	// Basic settings.
	Provider       shared.Provider `json:"provider"`                  // provider
	APIKey         string          `json:"api_key"`                   // API key
	BaseURL        string          `json:"base_url,omitempty"`        // custom API endpoint
	Model          string          `json:"model"`                     // default model
	EmbeddingModel string          `json:"embedding_model,omitempty"` // Separate embedding model, used by OpenAI, Gemini and DeepSeek.
	// EmbeddingDimensions requests a vector size from OpenAI-family and Gemini embeddings; 0 leaves it to the model.
	EmbeddingDimensions int `json:"embedding_dimensions,omitempty"`
	// EmbeddingRetries is set by WithEmbeddingRetries; negative values are
	// rejected at construction by providers that use it.
	EmbeddingRetries int `json:"embedding_retries,omitempty"`

	// Generation parameters.
	MaxTokens      int             `json:"max_tokens"`               // default maximum tokens
	Temperature    float64         `json:"temperature"`              // default temperature (0.0-2.0)
	TopP           float64         `json:"top_p,omitzero"`           // top-p sampling (0.0-1.0)
	ResponseFormat *ResponseFormat `json:"response_format,omitzero"` // response format (json_object or text)

	// Network settings.
	Timeout int `json:"timeout"` // request timeout in seconds
	// StreamIdleTimeout is the maximum gap between two data receipts in a streaming
	// response (keep-alive comments are not data), excluding time spent waiting for the caller to read, and StreamTimeout is the upper bound on the total duration of one
	// streaming request; when exceeded, the stream is aborted with a retryable
	// timeout error. 0 means no limit. They apply to OpenAI-compatible (including
	// DeepSeek), Anthropic, and Gemini streams.
	StreamIdleTimeout time.Duration `json:"stream_idle_timeout,omitzero"`
	StreamTimeout     time.Duration `json:"stream_timeout,omitzero"`
	// DisableStreamUsage stops OpenAI-compatible streaming requests (including
	// DeepSeek) from sending stream_options; see WithStreamUsage.
	DisableStreamUsage bool `json:"disable_stream_usage,omitzero"`

	// Other settings.
	SystemPrompt  string            `json:"system_prompt,omitempty"`  // default system prompt
	CustomHeaders map[string]string `json:"custom_headers,omitempty"` // custom HTTP headers

	// HTTPClient supplies the transport and redirect policy for provider requests;
	// see WithHTTPClient. Never serialized.
	HTTPClient *http.Client `json:"-"`
}

// DefaultLLMOptions returns the default configuration. It sets no max_tokens
// and no timeout; see WithMaxTokens and WithTimeout.
func DefaultLLMOptions() *LLMOptions {
	return &LLMOptions{
		Provider:    shared.ProviderOpenAI,
		Temperature: shared.DefaultTemperature,
		TopP:        shared.DefaultTopP,
	}
}

// NewMessage creates a new message.
func NewMessage(role, content string) Message {
	return Message{
		Role:    role,
		Content: content,
	}
}

// SystemMessage creates a system message.
func SystemMessage(content string) Message {
	return NewMessage(shared.RoleSystem, content)
}

// UserMessage creates a user message.
func UserMessage(content string) Message {
	return NewMessage(shared.RoleUser, content)
}

// AssistantMessage creates an assistant message.
func AssistantMessage(content string) Message {
	return NewMessage(shared.RoleAssistant, content)
}
