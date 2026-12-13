# common: Provider Building Blocks

[English](README.md) | [中文](README_CN.md)

`common` provides shared building blocks for LLM provider implementations: `BaseProvider` (option handling, environment fallback, parameter resolution), retry with exponential backoff, HTTP status to error mapping, capability declaration, and message conversion helpers. The built-in clients in [llm/providers](../providers/README.md) embed it. Reach for it when you write your own `llm.Client` and want the same configuration and error behavior as the built-in providers; application code that only calls models does not need it.

## Usage

```go
type myProvider struct {
    *common.BaseProvider
    *common.ProviderCapabilities
    httpClient *http.Client
}

func newMyProvider(opts ...llm.ClientOption) (*myProvider, error) {
    base := common.NewBaseProvider(opts...)
    // explicit option -> environment variable -> default
    base.ApplyProviderDefaults(constants.Provider("myllm"), "https://api.example.com/v1", "my-model", "MYLLM_BASE_URL", "MYLLM_MODEL")
    if err := base.EnsureAPIKey("MYLLM_API_KEY", constants.Provider("myllm")); err != nil {
        return nil, err
    }
    hc := base.Config.HTTPClient
    if hc == nil {
        hc = &http.Client{Timeout: base.GetTimeout()}
    }
    return &myProvider{
        BaseProvider:         base,
        ProviderCapabilities: common.NewProviderCapabilities(llm.CapabilityCompletion, llm.CapabilityStreaming),
        httpClient:           hc,
    }, nil
}

func (p *myProvider) send(ctx context.Context, payload []byte) (string, error) {
    return common.ExecuteWithRetry(ctx, common.DefaultRetryConfig(), p.ProviderName(), func(ctx context.Context) (string, error) {
        req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.Config.BaseURL+"/chat", bytes.NewReader(payload))
        if err != nil {
            return "", err
        }
        req.Header.Set("Authorization", "Bearer "+p.Config.APIKey)
        resp, err := p.httpClient.Do(req)
        if err != nil {
            return "", err
        }
        defer resp.Body.Close()
        body, _ := io.ReadAll(resp.Body)
        if resp.StatusCode >= 400 {
            return "", common.MapHTTPError(common.HTTPError{StatusCode: resp.StatusCode, Body: string(body)}, p.ProviderName(), p.ModelName(), nil)
        }
        return string(body), nil
    })
}
```

A complete client must still implement `CompleteStream` and `Provider()` from `llm.Client`.

## Key API

| Identifier | Description |
|---|---|
| `BaseProvider`, `NewBaseProvider(opts...)` | Holds the resolved `*llm.LLMOptions` in `Config` |
| `ApplyProviderDefaults`, `EnsureAPIKey`, `EnsureBaseURL`, `EnsureModel` | Fill provider identity, base URL, model, and API key from option, then environment variable, then default |
| `GetModel`, `GetMaxTokens`, `ResolveTemperature`, `GetTopP`, `GetTimeout`, `WithTimeout` | Resolve request parameters against client configuration |
| `ResolveReasoning`, `RejectReasoning` | Resolve the request's reasoning config, or reject it for providers without support |
| `RetryConfig`, `DefaultRetryConfig()`, `ExecuteWithRetry` | Exponential backoff with jitter for retryable errors |
| `IsRetryable(err)` | Uses `llm.ClassifyError` for `*llm.ProviderError`, otherwise rate-limit, timeout, and request error codes |
| `HTTPError`, `MapHTTPError` | Map a non-2xx response to an `*errors.Error` with a `*llm.ProviderError` cause |
| `ProviderCapabilities`, `NewProviderCapabilities` | Embed to implement `HasCapability` / `Capabilities` |
| `ConvertMessages`, `ConvertMessagesWithRoleMapping`, `ToStandardMessage` | Convert `llm.Message` slices to provider message types |
| `RetryAfterDuration`, `GenerateCallID` | Retry-After parsing and tool call ID generation |

## Behavior Notes

- `GetMaxTokens` and `GetTimeout` return 0 when nothing is configured: no `max_tokens` is sent and no timeout is applied. `GetTemperature` and `GetTopP` fall back to `constants.DefaultTemperature` / `constants.DefaultTopP`; `ResolveTemperature` honors an explicit zero (`CompletionRequest.TemperatureSet`).
- `EnsureAPIKey` rejects a client-level reasoning config for providers other than OpenAI, DeepSeek, and Gemini.
- `RetryConfig.Retries` counts retries after the first attempt; 0 means no retry. Negative retries or delays are errors. `DefaultRetryConfig()` gives 3 attempts.
- `ExecuteWithRetry` returns non-retryable errors immediately, stops on context cancellation or deadline (returned as an `*errors.Error` that still matches `context.Canceled` / `context.DeadlineExceeded` via `errors.Is`), and wraps the last error with the attempt count. That error stays retryable, so an outer loop that retries on `errors.IsRetryable` multiplies the requests: its attempts times `Retries+1`. With `GO_TEST_MODE=true` the base delay becomes 10ms.
- `MapHTTPError` takes the kind and retryability from `llm.ProviderError`: 400/413/422 map to `KindInvalidInput`, 401 to `KindInvalidConfig`, 402 to `KindRateLimited` (exhausted quota, not retryable), 403 to `KindPermissionDenied`, 404 to `KindNotFound`, 429 to `KindRateLimited`, 5xx to `KindUnavailable`, and other statuses to `KindInternal`; the message is `LLM request failed (<provider>/<model>)[: <detail>]`, or `LLM rate limit exceeded (<provider>/<model>[, retry after Ns])` for 429. `RetryAfterDuration` returns 0 for missing, unparsable, or expired values; the 429 error text then omits the wait.

## See also

- [LLM Provider Guide](../../docs/guides/LLM_PROVIDERS.md)
- [Provider Capability Boundaries](../../docs/guides/PROVIDER_CAPABILITIES.md)
- [Constants Migration](../../docs/guides/CONSTANTS_MIGRATION.md)
- [llm](../README.md), [llm/providers](../providers/README.md)
