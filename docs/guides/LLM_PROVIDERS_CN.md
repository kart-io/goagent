<!-- generated-by: gsd-doc-writer -->
# LLM 提供商指南

[English](LLM_PROVIDERS.md) | [中文](LLM_PROVIDERS_CN.md)

`llm/providers` 为每个提供商提供一个 `NewXxxWithOptions(opts ...llm.ClientOption)` 构造函数，返回实现 `llm.Client` 的客户端。接口与选项见 [LLM API 参考](../api/LLM_API.md)；流式、工具和 Embedding 的实际支持见 [Provider 能力边界](PROVIDER_CAPABILITIES_CN.md)。

## 配置来源

`APIKey`、`BaseURL`、`Model` 按以下顺序取第一个非空值：显式选项（`llm.WithAPIKey` / `WithBaseURL` / `WithModel`）→ 环境变量 → 内置默认值。API Key 没有默认值，除 Ollama 外缺失时构造函数返回错误。构造函数不发请求，构造成功不代表服务或模型可用。

| 提供商 | 构造函数 | API Key 环境变量 | BaseURL / Model 环境变量 | 默认 BaseURL | 默认模型 |
|---|---|---|---|---|---|
| OpenAI | `NewOpenAIWithOptions` | `OPENAI_API_KEY` | `OPENAI_BASE_URL` / `OPENAI_MODEL` | `https://api.openai.com/v1` | `gpt-4-turbo-preview` |
| Anthropic | `NewAnthropicWithOptions` | `ANTHROPIC_API_KEY` | `ANTHROPIC_BASE_URL` / `ANTHROPIC_MODEL` | `https://api.anthropic.com` | `claude-opus-5-5` |
| Gemini | `NewGeminiWithOptions` | `GEMINI_API_KEY` | `GEMINI_BASE_URL` / `GEMINI_MODEL` | `https://generativelanguage.googleapis.com` | `gemini-3.5-flash-lite` |
| DeepSeek | `NewDeepSeekWithOptions` | `DEEPSEEK_API_KEY` | `DEEPSEEK_BASE_URL` / `DEEPSEEK_MODEL` | `https://api.deepseek.com/v1` | `deepseek-flash` |
| Kimi | `NewKimiWithOptions` | `KIMI_API_KEY` | `KIMI_BASE_URL` / `KIMI_MODEL` | `https://api.moonshot.cn/v1` | `kimi-k3.2-flash` |
| SiliconFlow | `NewSiliconFlowWithOptions` | `SILICONFLOW_API_KEY` | `SILICONFLOW_BASE_URL` / `SILICONFLOW_MODEL` | `https://api.siliconflow.cn/v1` | `Qwen/Qwen3.6-35B-A3B` |
| Ollama | `NewOllamaWithOptions` | 不需要 | `OLLAMA_BASE_URL` / `OLLAMA_MODEL` | `http://localhost:11434/v1` | `llama3.1` |

环境变量名与 Provider 类型统一定义在 `github.com/kart-io/goagent/constants`（如 `constants.EnvOpenAIAPIKey`）。默认模型只是兜底值，生产环境应显式指定当前可用的模型。

### 提供商说明

- **Gemini**：基于 Google GenAI SDK 调用原生 API，使用 API Key 认证。`GEMINI_BASE_URL` 填原生根地址，不要填 OpenAI 兼容的 `/v1beta/openai` 路径。已关闭自动续传：以 `CONTINUATION` 结束的响应按未完成报错，不再追加计费请求。向量模型通过 `llm.WithEmbeddingModel` 或 `GEMINI_EMBEDDING_MODEL` 指定，默认 `gemini-embedding-001`。原生工具循环在 `Message.ProviderState` 中保留签名，自管消息历史时须原样回传。验证案例见 [gemini-verify](../../examples/llm/gemini-verify/README.md)。
- **DeepSeek**：`NewDeepSeekWithOptions` 直接实现结构化流与原生工具流；`NewDeepSeekStreamingWithOptions` 只是嵌入它的包装。旧 `Embed` 方法发送兼容请求，但不声明 Embedding 能力；DeepSeek 没有列出嵌入模型，须用 `llm.WithEmbeddingModel` 指定，否则在发送前报错。
- **OpenAI**：`WithBaseURL` 可指向 OpenAI 兼容端点，兼容程度需自行验证。推理模型在所有 OpenAI 兼容 Provider 上都按模型名识别：`o1`/`o3`/`o4`/`gpt-5` 系列与 go-openai 列出的 gpt-6 型号改发 `max_completion_tokens`，不发 `max_tokens`。`o1`/`o3`/`o4`/`gpt-5` 不发 `temperature` 与 `top_p`；gpt-6 除非推理强度为 `none`，同样不发，此时 `WithTemperature` 与 `TopP` 不生效。gpt-6 开启推理时调用工具须走 Responses API，这类请求在发送前即报错，且不可重试。
- **Anthropic**：基于官方 `anthropic-sdk-go/v2`，支持结构化流与原生工具流，SDK 不做隐式重试。SDK 发送的 API 版本 `2026-10-21` 拒绝采样参数，因此 `WithTemperature`、`TopP` 对 Anthropic 不生效。思考块随原生工具循环保存在 `Message.ProviderState` 中，自管消息历史时须原样回传。SDK 以 `Authorization: Bearer` 发送 API Key，经只认 `x-api-key` 的代理或网关接入时，用 `WithCustomHeaders(map[string]string{"X-Api-Key": key})` 同时发送该头。SDK 自己读取的环境变量（`ANTHROPIC_AUTH_TOKEN`、`ANTHROPIC_CUSTOM_HEADERS` 等）不生效，只认本文列出的 GoAgent 环境变量。
- **采样参数固定的模型**：`kimi-k3*`、`MiniMax-M3.1*`、`MiniMax-M4*` 只接受固定采样参数，因此不发送 `temperature` 与 `top_p`，`WithTemperature`、`TopP` 不生效；`kimi-k3*` 改发 `max_completion_tokens`。Kimi 与 DeepSeek 的默认模型默认开启思考，思考计入输出上限，`MaxTokens` 过小可能只得到思考内容。
- **Kimi、SiliconFlow、Ollama**：返回 `*OpenAIProvider`，经 OpenAI 兼容协议支持结构化流与原生工具流；`ListModels(ctx)` 读取 `/models`。
- **Ollama**：使用 `/v1` 兼容端点，自定义 `OLLAMA_BASE_URL` 须带 `/v1`。`NewOllamaWithOptions(llm.WithModel(model))` 只设置模型；未设置超时时不设超时。

## 基本对话

```go
client, err := providers.NewDeepSeekWithOptions(
    llm.WithAPIKey(os.Getenv("DEEPSEEK_API_KEY")),
    llm.WithModel("deepseek-flash"),
)
if err != nil {
    return err
}

resp, err := llm.Chat(ctx, client, []llm.Message{
    llm.SystemMessage("你是一个有帮助的助手。"),
    llm.UserMessage("你好！"),
})
if err != nil {
    return err
}
fmt.Println(resp.Content)
if resp.Usage != nil {
    fmt.Printf("输入 %d / 输出 %d / 合计 %d Token\n",
        resp.Usage.PromptTokens, resp.Usage.CompletionTokens, resp.Usage.TotalTokens)
}
```

`llm.Chat` / `llm.Complete` 收集 `CompleteStream` 的流，只有成功终止块才返回响应。`CompletionRequest` 的 `Temperature`、`MaxTokens`、`TopP`、`Model` 为零值时使用客户端配置。

## 流式对话

所有 `llm.Client` 都通过 `CompleteStream` 提供结构化流：

```go
ctx, cancel := context.WithCancel(ctx)
defer cancel() // 提前退出时释放连接
stream, err := client.CompleteStream(ctx, &llm.CompletionRequest{
    Messages: []llm.Message{llm.UserMessage("请写一首诗。")},
})
if err != nil {
    return err
}
for chunk := range stream {
    if chunk == nil {
        return fmt.Errorf("收到空响应块")
    }
    if chunk.Error != nil {
        return chunk.Error
    }
    fmt.Print(chunk.Delta)
}
```

## 切换提供商

按配置选择构造函数，返回统一的 `llm.Client`，再交给 Builder：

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
        return nil, fmt.Errorf("不支持的 provider：%s", name)
    }
}

client, err := createClient(os.Getenv("LLM_PROVIDER"))
if err != nil {
    return err
}
agent, err := builder.Build(ctx, builder.Spec{Loop: builder.LoopConfig{MaxIterations: 10}, Client: client})
```

上例中 API Key 从各自的环境变量读取。原生工具循环要求客户端实现 `ToolStreamClient`，选择提供商时先查 [能力矩阵](PROVIDER_CAPABILITIES_CN.md)。

## 错误处理与重试

用 `llm.ClassifyError` 判断失败类型，不要匹配错误文本：

```go
resp, err := llm.Chat(ctx, client, messages)
if err != nil {
    switch c := llm.ClassifyError(err); {
    case c.ShouldCompress:
        // 超出上下文窗口：缩短消息后再试
    case c.Retryable:
        // 限流、5xx 或暂时性连接错误
    default:
        return err
    }
}
```

分类依赖 `*llm.ProviderError`，各 Provider 的流式与非流式请求失败都会构造它。在 `builder.Spec` 中重试模型请求时，配置 `LoopConfig.MaxRequestRecoveries` 与 `HooksConfig.RequestErrorHooks`（配合 `tools.HookSpec{Name: "retry-transient"}` 和 `builder.RetryTransient(n, nil)`），见 [核心 API](../api/CORE_API.md#模型请求恢复)。

各层重试次数相乘。Provider 内层重试（`common.ExecuteWithRetry`）需主动开启，目前只覆盖 DeepSeek `Embed`，由 `llm.WithEmbeddingRetries(n)` 设置（默认 0，即只发一次请求），最后一次重试后的错误仍标为可重试。调用方若对 `Embed` 按 `errors.IsRetryable` 再重试，总请求数上限为 `(n+1) × 外层次数`。对话请求不在 Provider 内部重试，外层是 `LoopConfig.MaxRequestRecoveries`（默认 0）、`LoopConfig.InterruptedModelResends`（默认 0，每次重发多允许一次 durable 尝试）与 durable 的 `OperationPolicy.MaxAttempts`（默认 1）。全部取默认值时请求数上限为 1；同时调高多项时，总数为各项次数之积。

## 超时

`llm.WithTimeout` 与请求 ctx 的关系见 [Provider 最佳实践](PROVIDER_BEST_PRACTICES_CN.md#超时配置)。调用级期限用 ctx 控制：

```go
ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
defer cancel()
resp, err := llm.Chat(ctx, client, messages)
```

## 相关文档

- [快速入门](QUICKSTART_CN.md)
- [Provider 最佳实践](PROVIDER_BEST_PRACTICES_CN.md)
- [Provider 能力边界](PROVIDER_CAPABILITIES_CN.md)
