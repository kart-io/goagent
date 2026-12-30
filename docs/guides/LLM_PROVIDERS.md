<!-- generated-by: gsd-doc-writer -->
# LLM Provider Guide

[English](LLM_PROVIDERS.md) | [中文](LLM_PROVIDERS_CN.md)

`llm/providers` offers one `NewXxxWithOptions(opts ...llm.ClientOption)` constructor per provider, returning a client that implements `llm.Client`. See the [LLM API reference](../api/LLM_API.md) for interfaces and options; see [Provider Capability Boundaries](PROVIDER_CAPABILITIES.md) for actual support of streaming, tools, and embeddings.

## Configuration Sources

`APIKey`, `BaseURL`, and `Model` each take the first non-empty value in this order: explicit option (`llm.WithAPIKey` / `WithBaseURL` / `WithModel`) → environment variable → built-in default. The API key has no default; except for Ollama, the constructor returns an error when it is missing. Constructors send no requests, so a successful construction does not mean the service or model is available.

| Provider | Constructor | API key env var | BaseURL / Model env vars | Default BaseURL | Default model |
|---|---|---|---|---|---|
| OpenAI | `NewOpenAIWithOptions` | `OPENAI_API_KEY` | `OPENAI_BASE_URL` / `OPENAI_MODEL` | `https://api.openai.com/v1` | `gpt-4-turbo-preview` |
| Anthropic | `NewAnthropicWithOptions` | `ANTHROPIC_API_KEY` | `ANTHROPIC_BASE_URL` / `ANTHROPIC_MODEL` | `https://api.anthropic.com` | `claude-opus-5-5` |
| Gemini | `NewGeminiWithOptions` | `GEMINI_API_KEY` | `GEMINI_BASE_URL` / `GEMINI_MODEL` | `https://generativelanguage.googleapis.com` | `gemini-3.5-flash-lite` |
| DeepSeek | `NewDeepSeekWithOptions` | `DEEPSEEK_API_KEY` | `DEEPSEEK_BASE_URL` / `DEEPSEEK_MODEL` | `https://api.deepseek.com/v1` | `deepseek-flash` |
| Kimi | `NewKimiWithOptions` | `KIMI_API_KEY` | `KIMI_BASE_URL` / `KIMI_MODEL` | `https://api.moonshot.cn/v1` | `kimi-k3.2-flash` |
| SiliconFlow | `NewSiliconFlowWithOptions` | `SILICONFLOW_API_KEY` | `SILICONFLOW_BASE_URL` / `SILICONFLOW_MODEL` | `https://api.siliconflow.cn/v1` | `Qwen/Qwen3.6-35B-A3B` |
| Ollama | `NewOllamaWithOptions` | Not required | `OLLAMA_BASE_URL` / `OLLAMA_MODEL` | `http://localhost:11434/v1` | `llama3.1` |

Environment variable names and Provider types are defined centrally in `github.com/kart-io/goagent/constants` (e.g. `constants.EnvOpenAIAPIKey`). Default models are only fallbacks; production deployments should explicitly specify a model that is currently available.

### Provider Notes

- **Gemini**: Calls the native API through the Google GenAI SDK with API key authentication. Set `GEMINI_BASE_URL` to the native root URL, not the OpenAI-compatible `/v1beta/openai` path. Automatic continuation is disabled: a response that ends with `CONTINUATION` is reported as incomplete instead of triggering another billed request. Specify the embedding model with `llm.WithEmbeddingModel` or `GEMINI_EMBEDDING_MODEL`; the default is `gemini-embedding-001`. The native tool loop keeps signatures in `Message.ProviderState`; if you manage message history yourself, send them back unchanged. See [gemini-verify](../../examples/llm/gemini-verify/README.md) for the verification case.
- **DeepSeek**: `NewDeepSeekWithOptions` implements structured streaming and native tool streaming directly; `NewDeepSeekStreamingWithOptions` is only a wrapper that embeds it. The old `Embed` method sends a compatible request but does not declare the Embedding capability; DeepSeek lists no embedding model, so set one with `llm.WithEmbeddingModel`, otherwise the call fails before sending.
- **OpenAI**: `WithBaseURL` can point to an OpenAI-compatible endpoint; verify the degree of compatibility yourself. Reasoning models are recognized by model name on every OpenAI-compatible provider: `o1`/`o3`/`o4`/`gpt-5` models and the gpt-6 models listed by go-openai receive `max_completion_tokens` instead of `max_tokens`. `o1`/`o3`/`o4`/`gpt-5` never receive `temperature` or `top_p`; neither do gpt-6 models unless reasoning effort is `none`, so `WithTemperature` and `TopP` have no effect there. Tool calls on gpt-6 with reasoning enabled require the Responses API; such requests fail before being sent and are not retryable.
- **Anthropic**: Based on the official `anthropic-sdk-go/v2`; supports structured streaming and native tool streaming, and the SDK does no implicit retries. The API version `2026-10-21` sent by the SDK rejects sampling parameters, so `WithTemperature` and `TopP` have no effect on Anthropic. Thinking blocks are kept in `Message.ProviderState` along with the native tool loop; if you manage message history yourself, send them back unchanged. The SDK sends the API key as `Authorization: Bearer`; when going through a proxy or gateway that only accepts `x-api-key`, also send that header with `WithCustomHeaders(map[string]string{"X-Api-Key": key})`. The variables the SDK itself reads, such as `ANTHROPIC_AUTH_TOKEN` and `ANTHROPIC_CUSTOM_HEADERS`, are ignored; only the GoAgent variables listed in this guide take effect.
- **Models with fixed sampling**: `kimi-k3*`, `MiniMax-M3.1*`, and `MiniMax-M4*` accept only fixed sampling parameters, so `temperature` and `top_p` are not sent and `WithTemperature` and `TopP` have no effect; `kimi-k3*` receives `max_completion_tokens`. The Kimi and DeepSeek default models think by default, and thinking counts toward the output limit: a small `MaxTokens` may leave only reasoning content.
- **Kimi, SiliconFlow, Ollama**: Return `*OpenAIProvider` and support structured streaming and native tool streaming over the OpenAI-compatible protocol; `ListModels(ctx)` reads `/models`.
- **Ollama**: Uses the `/v1` compatible endpoint; a custom `OLLAMA_BASE_URL` must include `/v1`. `NewOllamaWithOptions(llm.WithModel(model))` sets only the model; when no timeout is set, there is no timeout.

## Basic Chat

```go
client, err := providers.NewDeepSeekWithOptions(
    llm.WithAPIKey(os.Getenv("DEEPSEEK_API_KEY")),
    llm.WithModel("deepseek-flash"),
)
if err != nil {
    return err
}

resp, err := llm.Chat(ctx, client, []llm.Message{
    llm.SystemMessage("You are a helpful assistant."),
    llm.UserMessage("Hello!"),
})
if err != nil {
    return err
}
fmt.Println(resp.Content)
if resp.Usage != nil {
    fmt.Printf("input %d / output %d / total %d tokens\n",
        resp.Usage.PromptTokens, resp.Usage.CompletionTokens, resp.Usage.TotalTokens)
}
```

`llm.Chat` / `llm.Complete` collect the `CompleteStream` stream and return a response only on a successful terminal chunk. When `Temperature`, `MaxTokens`, `TopP`, or `Model` in `CompletionRequest` is zero, the client configuration is used.

## Streaming Chat

Every `llm.Client` provides structured streaming through `CompleteStream`:

```go
ctx, cancel := context.WithCancel(ctx)
defer cancel() // release the connection on early exit
stream, err := client.CompleteStream(ctx, &llm.CompletionRequest{
    Messages: []llm.Message{llm.UserMessage("Write a poem.")},
})
if err != nil {
    return err
}
for chunk := range stream {
    if chunk == nil {
        return fmt.Errorf("received nil chunk")
    }
    if chunk.Error != nil {
        return chunk.Error
    }
    fmt.Print(chunk.Delta)
}
```

## Switching Providers

Choose the constructor from configuration, return a uniform `llm.Client`, and hand it to the Builder:

```go
func createClient(name string) (llm.Client, error) {
    switch name {
    case "openai":
        return providers.NewOpenAIWithOptions(llm.WithModel("gpt-4o"))
    case "gemini":
        return providers.NewGeminiWithOptions(llm.WithModel("gemini-3.5-flash-lite"))
    case "deepseek":
        return providers.NewDeepSeekWithOptions(llm.WithModel("deepseek-flash"))
    default:
        return nil, fmt.Errorf("unsupported provider: %s", name)
    }
}

client, err := createClient(os.Getenv("LLM_PROVIDER"))
if err != nil {
    return err
}
agent, err := builder.Build(ctx, builder.Spec{Loop: builder.LoopConfig{MaxIterations: 10}, Client: client})
```

In the example above, API keys are read from each provider's environment variable. The native tool loop requires the client to implement `ToolStreamClient`; check the [capability matrix](PROVIDER_CAPABILITIES.md) before choosing a provider.

## Error Handling and Retries

Use `llm.ClassifyError` to determine the failure type; do not match on error text:

```go
resp, err := llm.Chat(ctx, client, messages)
if err != nil {
    switch c := llm.ClassifyError(err); {
    case c.ShouldCompress:
        // context window exceeded: shorten messages and retry
    case c.Retryable:
        // rate limit, 5xx, or transient connection error
    default:
        return err
    }
}
```

Classification relies on `*llm.ProviderError`, which every Provider constructs for both streaming and non-streaming request failures. To retry model requests in `builder.Spec`, set `LoopConfig.MaxRequestRecoveries` and `HooksConfig.RequestErrorHooks` (with `tools.HookSpec{Name: "retry-transient"}` and `builder.RetryTransient(n, nil)`); see [Core API](../api/CORE_API.md#模型请求恢复).

Retries at different layers multiply. Provider-internal retry (`common.ExecuteWithRetry`) is opt-in and currently covers only DeepSeek `Embed`, through `llm.WithEmbeddingRetries(n)` (default 0, so one request); the error after the last retry stays retryable. A caller that retries `Embed` on `errors.IsRetryable` therefore sends at most `(n+1) x outer attempts` requests. Chat requests are not retried inside providers: the outer layers are `LoopConfig.MaxRequestRecoveries` (default 0), `LoopConfig.InterruptedModelResends` (default 0, each resend allows one more durable attempt) and the durable `OperationPolicy.MaxAttempts` (default 1). With every default, the upper bound is 1 request; if you raise several of them, the total is their product.

## Timeouts

For the relationship between `llm.WithTimeout` and the request ctx, see [Provider Best Practices](PROVIDER_BEST_PRACTICES.md#timeout-configuration). Control per-call deadlines with ctx:

```go
ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
defer cancel()
resp, err := llm.Chat(ctx, client, messages)
```

## Related Documents

- [Quickstart](QUICKSTART.md)
- [Provider Best Practices](PROVIDER_BEST_PRACTICES.md)
- [Provider Capability Boundaries](PROVIDER_CAPABILITIES.md)
