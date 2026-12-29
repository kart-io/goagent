package common

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	mathrand "math/rand" // #nosec G404 -- 重试退避抖动，与安全无关
	"os"
	"strings"
	"time"

	shared2 "github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/usage"
	agentErrors "github.com/kart-io/goagent/errors"
	agentllm "github.com/kart-io/goagent/llm"
)

// BaseProvider encapsulates common configuration and logic for all LLM providers.
// It provides unified handling of configuration, parameter resolution, HTTP client
// creation, and retry logic.
type BaseProvider struct {
	Config *agentllm.LLMOptions
}

// NewBaseProvider initializes a BaseProvider with unified options handling.
func NewBaseProvider(opts ...agentllm.ClientOption) *BaseProvider {
	config := agentllm.NewLLMOptionsWithOptions(opts...)
	return &BaseProvider{
		Config: config,
	}
}

// ApplyProviderDefaults applies provider-specific default values.
func (b *BaseProvider) ApplyProviderDefaults(provider shared2.Provider, defaultBaseURL, defaultModel string, envBaseURL, envModel string) {
	b.Config.Provider = provider
	b.EnsureBaseURL(envBaseURL, defaultBaseURL)
	b.EnsureModel(envModel, defaultModel)
}

// ConfigToOptions converts LLMOptions to a list of ClientOptions.
// This is useful for factory methods that need to accept LLMOptions.
func ConfigToOptions(config *agentllm.LLMOptions) []agentllm.ClientOption {
	if config == nil {
		return nil
	}

	var opts []agentllm.ClientOption
	if config.Provider != "" {
		opts = append(opts, agentllm.WithProvider(config.Provider))
	}
	if config.APIKey != "" {
		opts = append(opts, agentllm.WithAPIKey(config.APIKey))
	}
	if config.BaseURL != "" {
		opts = append(opts, agentllm.WithBaseURL(config.BaseURL))
	}
	if config.Model != "" {
		opts = append(opts, agentllm.WithModel(config.Model))
	}
	if config.EmbeddingModel != "" {
		opts = append(opts, agentllm.WithEmbeddingModel(config.EmbeddingModel))
	}
	if config.HTTPClient != nil {
		opts = append(opts, agentllm.WithHTTPClient(config.HTTPClient))
	}
	if config.EmbeddingDimensions != 0 {
		opts = append(opts, agentllm.WithEmbeddingDimensions(config.EmbeddingDimensions))
	}
	if config.DisableStreamUsage {
		opts = append(opts, agentllm.WithStreamUsage(false))
	}
	if config.MaxTokens != 0 {
		opts = append(opts, agentllm.WithMaxTokens(config.MaxTokens))
	}
	if config.EmbeddingRetries != 0 {
		opts = append(opts, agentllm.WithEmbeddingRetries(config.EmbeddingRetries))
	}
	if config.TemperatureSet || config.Temperature > 0 {
		opts = append(opts, agentllm.WithTemperature(config.Temperature))
	}
	if config.Timeout > 0 {
		opts = append(opts, agentllm.WithTimeout(time.Duration(config.Timeout)*time.Second))
	}
	if config.StreamIdleTimeout > 0 {
		opts = append(opts, agentllm.WithStreamIdleTimeout(config.StreamIdleTimeout))
	}
	if config.StreamTimeout > 0 {
		opts = append(opts, agentllm.WithStreamTimeout(config.StreamTimeout))
	}
	if config.ResponseFormat != nil {
		opts = append(opts, agentllm.WithResponseFormat(config.ResponseFormat))
	}
	if config.Reasoning != nil {
		opts = append(opts, agentllm.WithReasoning(*config.Reasoning))
	}
	if config.TopP > 0 {
		opts = append(opts, agentllm.WithTopP(config.TopP))
	}
	if config.SystemPrompt != "" {
		opts = append(opts, agentllm.WithSystemPrompt(config.SystemPrompt))
	}
	if len(config.CustomHeaders) > 0 {
		opts = append(opts, agentllm.WithCustomHeaders(config.CustomHeaders))
	}
	return opts
}

// EnsureAPIKey validates and sets the API key, supporting environment variable fallback.
func (b *BaseProvider) EnsureAPIKey(envVar string, providerName shared2.Provider) error {
	if b.Config.Reasoning != nil && !reasoningProviders[providerName] {
		return b.RejectReasoning(nil)
	}
	if b.Config.APIKey == "" {
		b.Config.APIKey = os.Getenv(envVar)
	}
	if b.Config.APIKey == "" {
		return agentErrors.Newf(agentErrors.KindInvalidConfig, "%s: %s: %s", string(providerName), agentllm.ErrorFieldAPIKey, fmt.Sprintf(agentllm.MessageAPIKeyMissing, string(providerName)))
	}
	return nil
}

// EnsureBaseURL validates and sets the base URL, supporting environment variable fallback and default value.
func (b *BaseProvider) EnsureBaseURL(envVar string, defaultURL string) {
	if b.Config.BaseURL == "" {
		b.Config.BaseURL = os.Getenv(envVar)
	}
	if b.Config.BaseURL == "" {
		b.Config.BaseURL = defaultURL
	}
}

// EnsureModel validates and sets the model, supporting environment variable fallback and default value.
func (b *BaseProvider) EnsureModel(envVar string, defaultModel string) {
	if b.Config.Model == "" {
		b.Config.Model = os.Getenv(envVar)
	}
	if b.Config.Model == "" {
		b.Config.Model = defaultModel
	}
}

// GetModel returns the model name, preferring the request model over the configured model.
func (b *BaseProvider) GetModel(reqModel string) string {
	if reqModel != "" {
		return reqModel
	}
	return b.Config.Model
}

// GetMaxTokens returns the request's max tokens, else the configured value;
// 0 means none is set and max_tokens should not be sent (it previously fell
// back to 1000).
func (b *BaseProvider) GetMaxTokens(reqMaxTokens int) int {
	if reqMaxTokens > 0 {
		return reqMaxTokens
	}
	return max(b.Config.MaxTokens, 0)
}

// GetTemperature returns the temperature parameter with fallback to default value.
func (b *BaseProvider) GetTemperature(reqTemperature float64) float64 {
	if reqTemperature > 0 {
		return reqTemperature
	}
	if b.Config.TemperatureSet || b.Config.Temperature > 0 {
		return b.Config.Temperature
	}
	return shared2.DefaultTemperature
}

// ResolveTemperature prefers the request's temperature when explicitly set
// (including zero), and otherwise falls back to the client and default values.
func (b *BaseProvider) ResolveTemperature(req *agentllm.CompletionRequest) float64 {
	if req == nil {
		return b.GetTemperature(0)
	}
	if req.TemperatureSet {
		return req.Temperature
	}
	return b.GetTemperature(req.Temperature)
}

// GetTimeout returns the configured request timeout; 0 means no timeout (it
// previously fell back to 30 seconds).
func (b *BaseProvider) GetTimeout() time.Duration {
	return time.Duration(max(b.Config.Timeout, 0)) * time.Second
}

// WithTimeout bounds ctx by the configured timeout, or only by ctx when none
// is set.
func (b *BaseProvider) WithTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	if timeout := b.GetTimeout(); timeout > 0 {
		return context.WithTimeout(ctx, timeout)
	}
	return context.WithCancel(ctx)
}

// GetTopP returns the TopP parameter with fallback to default value.
func (b *BaseProvider) GetTopP(reqTopP float64) float64 {
	if reqTopP > 0 {
		return reqTopP
	}
	if b.Config.TopP > 0 {
		return b.Config.TopP
	}
	return shared2.DefaultTopP
}

// ModelName returns the configured model name.
// This is a convenience method that delegates to GetModel with an empty request model.
func (b *BaseProvider) ModelName() string {
	return b.GetModel("")
}

// MaxTokensValue returns the configured max tokens value.
// This is a convenience method that delegates to GetMaxTokens with zero request tokens.
func (b *BaseProvider) MaxTokensValue() int {
	return b.GetMaxTokens(0)
}

// CacheIdentity identifies the deployment for response caches: provider, base
// URL (trailing slashes ignored) and configured model, so the same model name
// behind different endpoints never shares cached responses. Client-level
// defaults that change the answer (system prompt, response format,
// temperature, top-p, max tokens, reasoning) add a digest when any of them is
// configured. The API key, custom headers and network settings are not part
// of it. It is empty when no model is configured.
func (b *BaseProvider) CacheIdentity() string {
	model := b.ModelName()
	if model == "" {
		return ""
	}
	return b.ProviderName() + "\x00" + strings.TrimRight(b.Config.BaseURL, "/") + "\x00" + model + b.defaultsDigest()
}

// defaultsDigest 返回影响回答的客户端默认值的摘要；全部为默认时返回空串，身份保持不变。
func (b *BaseProvider) defaultsDigest() string {
	c := b.Config
	var format string
	if c.ResponseFormat != nil {
		format = c.ResponseFormat.Type
	}
	var reasoning usage.ReasoningConfig
	if c.Reasoning != nil {
		reasoning = *c.Reasoning
	}
	temperature, topP, maxTokens := b.GetTemperature(0), b.GetTopP(0), b.GetMaxTokens(0)
	if c.SystemPrompt == "" && format == "" && c.Reasoning == nil && maxTokens == 0 &&
		temperature == shared2.DefaultTemperature && topP == shared2.DefaultTopP {
		return ""
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%q %q %g %g %d %#v", c.SystemPrompt, format, temperature, topP, maxTokens, reasoning))
	return "\x00" + hex.EncodeToString(sum[:])
}

// ProviderName returns the provider name as a string.
func (b *BaseProvider) ProviderName() string {
	return string(b.Config.Provider)
}

// RetryConfig holds configuration for retry behavior.
type RetryConfig struct {
	// Retries is how many times a retryable failure is retried, not counting
	// the first attempt; 0 means no retry.
	Retries int `json:"retries,omitzero"`
	// BaseDelay is the initial delay between retries
	BaseDelay time.Duration `json:"base_delay"`
	// MaxDelay is the maximum delay between retries
	MaxDelay time.Duration `json:"max_delay"`
}

// DefaultRetryConfig returns the default retry configuration.
func DefaultRetryConfig() RetryConfig {
	return RetryConfig{
		Retries:   shared2.DefaultMaxAttempts - 1,
		BaseDelay: shared2.DefaultBaseDelay,
		MaxDelay:  shared2.DefaultMaxDelay,
	}
}

// attempts 返回总尝试次数：首次尝试加 Retries 次重试。
func (cfg RetryConfig) attempts(providerName string) (int, error) {
	if cfg.Retries < 0 {
		return 0, agentErrors.Newf(agentErrors.KindInvalidConfig, "%s: %s: %s", providerName, "retries", "重试次数不能为负数")
	}
	return cfg.Retries + 1, nil
}

// ExecuteFunc is a function type for executing a single request.
// It should return the response and any error encountered.
type ExecuteFunc[T any] func(ctx context.Context) (T, error)

// ExecuteWithRetry executes a function with exponential backoff retry logic.
// It respects context cancellation; delays come only from cfg.BaseDelay and cfg.MaxDelay.
// The error from the last attempt stays retryable, so an outer loop that retries
// on errors.IsRetryable sends up to its attempts times cfg.Retries+1 requests.
func ExecuteWithRetry[T any](ctx context.Context, cfg RetryConfig, providerName string, execute ExecuteFunc[T]) (T, error) {
	return executeWithRetry(ctx, cfg, providerName, execute, retryClock{jitter: mathrand.Int63n, sleep: sleepContext})
}

// retryClock 是退避的注入点：jitter 返回 [0,n) 的随机数，sleep 等待 d 或 ctx 结束，测试可替换为确定性实现。
type retryClock struct {
	jitter func(n int64) int64
	sleep  func(ctx context.Context, d time.Duration) error
}

func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func executeWithRetry[T any](ctx context.Context, cfg RetryConfig, providerName string, execute ExecuteFunc[T], clk retryClock) (T, error) {
	var zero T
	if cfg.BaseDelay < 0 || cfg.MaxDelay < 0 {
		return zero, agentErrors.Newf(agentErrors.KindInvalidConfig, "%s: %s: %s", providerName, "retry_delay", "重试延迟不能为负数")
	}

	maxAttempts, err := cfg.attempts(providerName)
	if err != nil {
		return zero, err
	}

	delay := cfg.BaseDelay
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return zero, retryContextError(err)
		}
		result, err := execute(ctx)
		if err == nil {
			return result, nil
		}

		if contextErr := ctx.Err(); contextErr != nil {
			return zero, retryContextError(contextErr)
		}

		// Check if error is retryable
		if !IsRetryable(err) {
			return zero, err
		}

		// Last attempt failed
		if attempt == maxAttempts {
			// 外层错误先于原因被 errors.As 命中，须带上本函数已判定的可重试结论，供外层重试循环使用。
			retry := true
			return zero, &agentErrors.Error{
				Kind:    agentErrors.KindOf(err),
				Message: fmt.Sprintf("attempt %d/%d failed", attempt, maxAttempts),
				Err:     err,
				Retry:   &retry,
			}
		}

		// 纳秒级或零延迟不需要随机抖动；饱和运算避免大退避值溢出。
		if cfg.MaxDelay > 0 && delay > cfg.MaxDelay {
			delay = cfg.MaxDelay
		}
		wait := delay
		if bound := int64(delay) / 2; bound > 0 {
			wait += min(time.Duration(clk.jitter(bound)), time.Duration(math.MaxInt64)-wait)
		}
		if cfg.MaxDelay > 0 && wait > cfg.MaxDelay {
			wait = cfg.MaxDelay
		}
		if err := clk.sleep(ctx, wait); err != nil {
			return zero, retryContextError(err)
		}
		delay += min(delay, time.Duration(math.MaxInt64)-delay)
	}

	return zero, agentErrors.Wrapf(agentErrors.Newf(agentErrors.KindInternal, "%s", agentllm.MessageMaxRetriesExceeded), agentErrors.KindInternal, "%s %s failed", providerName, "execute_with_retry")
}

// retryContextError 保留原始上下文原因，调用方可继续使用 errors.Is。
func retryContextError(err error) error {
	if err == context.DeadlineExceeded {
		return agentErrors.Wrap(context.DeadlineExceeded, agentErrors.KindTimeout, "llm_request timed out")
	}
	return agentErrors.Wrap(context.Canceled, agentErrors.KindCanceled, "llm_request"+" canceled")
}

// HTTPError represents an HTTP error with status code and response body.
type HTTPError struct {
	StatusCode int
	Body       string
	Headers    map[string]string
}

// ProviderCapabilities holds the capabilities supported by a provider.
// Embed this in providers to easily implement the CapabilityChecker interface.
type ProviderCapabilities struct {
	caps map[agentllm.Capability]bool
}

// NewProviderCapabilities creates a new ProviderCapabilities with the given capabilities.
func NewProviderCapabilities(capabilities ...agentllm.Capability) *ProviderCapabilities {
	caps := make(map[agentllm.Capability]bool)
	for _, cap := range capabilities {
		caps[cap] = true
	}
	return &ProviderCapabilities{caps: caps}
}

// HasCapability checks if the provider supports the given capability.
func (p *ProviderCapabilities) HasCapability(cap agentllm.Capability) bool {
	if p.caps == nil {
		return false
	}
	return p.caps[cap]
}

// Capabilities returns all supported capabilities.
func (p *ProviderCapabilities) Capabilities() []agentllm.Capability {
	if p.caps == nil {
		return nil
	}
	result := make([]agentllm.Capability, 0, len(p.caps))
	for cap := range p.caps {
		result = append(result, cap)
	}
	return result
}

// AddCapability adds a capability to the provider.
func (p *ProviderCapabilities) AddCapability(cap agentllm.Capability) {
	if p.caps == nil {
		p.caps = make(map[agentllm.Capability]bool)
	}
	p.caps[cap] = true
}

// MapHTTPError maps a non-2xx response to an *errors.Error whose cause is a
// *llm.ProviderError. Its Kind and retry decision are taken from the
// ProviderError so that every classification path agrees.
func MapHTTPError(err HTTPError, providerName, model string, parseError func(body string) string) error {
	// wallclock: Retry-After 的 HTTP 日期以服务端真实时间为准；只取一次，错误文本与 ProviderError 用同一个值。
	retryAfter := RetryAfterDuration(err.Headers["Retry-After"], time.Now())
	cause := &agentllm.ProviderError{StatusCode: err.StatusCode, RetryAfter: retryAfter, Err: fmt.Errorf("HTTP %d", err.StatusCode)}
	retry := cause.Retryable()
	return &agentErrors.Error{
		Kind:    cause.ErrorKind(),
		Message: httpErrorMessage(err, providerName, model, parseError, retryAfter),
		Err:     cause,
		Retry:   &retry,
	}
}

// httpStatusDetails 是响应体没有可读错误时各状态码的默认说明。
var httpStatusDetails = map[int]string{
	400: agentllm.MessageBadRequest,
	401: agentllm.MessageInvalidAPIKey,
	403: agentllm.MessageAPIKeyLacksPermissions,
	404: agentllm.MessageModelNotFound,
}

func httpErrorMessage(err HTTPError, providerName, model string, parseError func(body string) string, retryAfter time.Duration) string {
	if err.StatusCode == 429 {
		if retryAfter > 0 {
			// HTTP 日期算出的时长带纳秒零头，文本只保留到秒；不足 1 秒按 1s 写，避免出现 "retry after 0s"。
			return fmt.Sprintf("LLM rate limit exceeded (%s/%s, retry after %s)", providerName, model, max(retryAfter.Round(time.Second), time.Second))
		}
		return fmt.Sprintf("LLM rate limit exceeded (%s/%s)", providerName, model)
	}
	detail := ""
	if parseError != nil {
		detail = parseError(err.Body)
	}
	if detail == "" {
		detail = httpStatusDetails[err.StatusCode]
	}
	if detail == "" {
		return fmt.Sprintf("LLM request failed (%s/%s)", providerName, model)
	}
	return fmt.Sprintf("LLM request failed (%s/%s): %s", providerName, model, detail)
}

// ============================================================================
// Message Conversion Utilities
// ============================================================================

// MessageConverter is a function type that converts an agentllm.Message to a provider-specific message type.
// This enables generic message conversion across different providers.
type MessageConverter[T any] func(msg agentllm.Message) T

// ConvertMessages converts a slice of agentllm.Message to a slice of provider-specific messages
// using the provided converter function. This reduces boilerplate code across providers.
//
// Example usage:
//
//	messages := ConvertMessages(req.Messages, func(msg agentllm.Message) OpenAIMessage {
//	    return OpenAIMessage{Role: msg.Role, Content: msg.Content, Name: msg.Name}
//	})
func ConvertMessages[T any](messages []agentllm.Message, converter MessageConverter[T]) []T {
	result := make([]T, len(messages))
	for i, msg := range messages {
		result[i] = converter(msg)
	}
	return result
}

// StandardMessage represents a common message format used by OpenAI-compatible APIs.
// This struct can be used directly by providers that follow the OpenAI message format.
type StandardMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
	Name    string `json:"name,omitempty"`
}

// ToStandardMessage converts an agentllm.Message to a StandardMessage.
// Use this for providers that follow OpenAI-compatible message formats.
func ToStandardMessage(msg agentllm.Message) StandardMessage {
	return StandardMessage{
		Role:    msg.Role,
		Content: msg.Content,
		Name:    msg.Name,
	}
}

// ConvertToStandardMessages is a convenience function that converts agentllm.Message slice
// to StandardMessage slice. Useful for OpenAI-compatible providers.
func ConvertToStandardMessages(messages []agentllm.Message) []StandardMessage {
	return ConvertMessages(messages, ToStandardMessage)
}

// RoleMapper is a function type for mapping standard roles to provider-specific roles.
type RoleMapper func(role string) string

// DefaultRoleMapper returns the role unchanged (for OpenAI-compatible providers).
func DefaultRoleMapper(role string) string {
	return role
}

// ConvertMessagesWithRoleMapping converts messages with custom role mapping.
// This is useful for providers like Cohere that use different role names.
//
// Example usage:
//
//	messages := ConvertMessagesWithRoleMapping(req.Messages, func(role string) string {
//	    switch role {
//	    case "user": return "USER"
//	    case "assistant": return "CHATBOT"
//	    case "system": return "SYSTEM"
//	    default: return "USER"
//	    }
//	}, func(msg agentllm.Message, mappedRole string) CohereMessage {
//	    return CohereMessage{Role: mappedRole, Message: msg.Content}
//	})
func ConvertMessagesWithRoleMapping[T any](
	messages []agentllm.Message,
	roleMapper RoleMapper,
	converter func(msg agentllm.Message, mappedRole string) T,
) []T {
	result := make([]T, len(messages))
	for i, msg := range messages {
		mappedRole := roleMapper(msg.Role)
		result[i] = converter(msg, mappedRole)
	}
	return result
}
