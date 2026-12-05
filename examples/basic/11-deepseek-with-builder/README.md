# DeepSeek + Builder Spec 示例

用 `builder.Build`（`builder.Spec`）与 DeepSeek（`deepseek-chat`）构建 Agent，演示工具、回调、常用配置和预设。

## 运行

```bash
export DEEPSEEK_API_KEY=your-api-key
go run ./examples/basic/11-deepseek-with-builder
```

未设置 `DEEPSEEK_API_KEY` 时进入模拟模式：只打印功能说明和一段示例代码，不发起请求。

## 内容

| 示例 | 函数 | 要点 |
| --- | --- | --- |
| 1 基础 | `runBasicAgentBuilder` | `Spec.SystemPrompt`，`AsRunnable().Invoke` |
| 2 工具 | `runAgentBuilderWithTools` | `Spec.Tools`（calculator、weather、time）、`AgentConfig{MaxIterations: 10, Timeout: 30s, Verbose: true}`，`AsRunnable().Invoke(ctx, "请帮我计算 15 * 8，然后告诉我现在的时间")` |
| 3 回调 | `runAgentBuilderWithMiddleware` | `core.NewCostTrackingCallback(pricing)` 经 `Spec.Callbacks` 接入，结束后打印 `GetTotalTokens()` 与 `GetTotalCost()` |
| 4 配置 | `runAgentBuilderWithConfig` | 通过 `Spec.Metadata` 与 `builder.AgentConfig` 配置 `MaxIterations`、`Timeout`、`MaxTokens`、`Temperature` 等 |
| 5 预设 | `runChatbotAgent` | `builder.ConfigureForChatbot(spec)`（限流、输入长度校验、温度 0.8）后进行三轮对话 |

工具均由 `tools.NewFunctionToolBuilder` 创建：`calculator` 解析以空格分隔的 `a op b` 四则运算，`get_weather` 返回模拟数据，`get_current_time` 返回当前时间。

```go
agent, err := builder.Build(ctx, builder.Spec{
    Client:       llmClient,
    SystemPrompt: "你是一个智能助手，可以使用工具来帮助用户完成任务。",
    Tools:        []interfaces.Tool{calculatorTool, weatherTool, timeTool},
    Config: builder.AgentConfig{
        MaxIterations: 10,
        Timeout:       30 * time.Second,
    },
})
output, err := agent.AsRunnable().Invoke(ctx, input)
```

其余预设 `builder.ConfigureForRAG(spec)`、`builder.ConfigureForAnalysis(spec)` 见 [builder/presets.go](../../../builder/presets.go)。
