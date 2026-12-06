# Builder API 分层示例

按配置复杂度分层的 `builder` 包示例。`simple`、`core`、`advanced` 各包含 5 个示例，均需真实模型。

| 目录 | 内容 | 用到的字段 / 函数 |
| --- | --- | --- |
| [simple/](simple/main.go) | 最简 Agent、带工具、常用配置、`QuickAgent`/`ChatAgent`、输出格式 | `builder.Build`、`Spec{Client, SystemPrompt, Tools}`、`Loop.MaxIterations`、`Model.Temperature`、`Output{OutputFormat, CustomOutputPrompt}` |
| [core/](core/main.go) | 观察监控、超时与 token 控制、对话记忆多轮对话、错误处理、输出格式 | 上表加 `observe.WithObserver`、`Spec.ErrorHandler`、`Identity{Verbose, SessionID}`、`Loop.Timeout`、`Model.MaxTokens`、`Context.SessionLog` |
| [advanced/](advanced/main.go) | 统一状态（目标锚点）、带中间件（日志、限流、缓存）的 Agent、会话管理、企业级配置（元数据 + 遥测）、输出格式 | 上表加 `Spec{State, Middleware, Metadata}` |
| [serialization/](serialization/) | 用 `Spec.InputSerializer` 在输入发给模型前脱敏 | `Spec.InputSerializer` |

## 运行

`simple`、`core`、`advanced` 优先使用 `DEEPSEEK_API_KEY`（模型 `deepseek-chat`），未设置时使用 `KIMI_API_KEY`（模型 `moonshot-v1-8k`）；两者都未设置时打印配置提示后退出。

```bash
export DEEPSEEK_API_KEY=your-key   # 或 export KIMI_API_KEY=your-key
go run ./examples/builder/simple
go run ./examples/builder/core
go run ./examples/builder/advanced
```

## 代码摘要

```go
// simple：最简 Agent
agent, err := builder.Build(ctx, builder.Spec{
    Client:       llmClient,
    SystemPrompt: "你是一个翻译助手，专门将中文翻译成英文。",
    Output:       builder.OutputConfig{OutputFormat: builder.OutputFormatPlainText},
})

// core：对话记忆
agent, err := builder.Build(ctx, builder.Spec{
    Client: llmClient,
    Identity: builder.IdentityConfig{
        SessionID: sessionID,
    },
    Context: builder.ContextConfig{
        SessionLog: session.NewMemoryStore(),
    },
})

// advanced：统一状态承载目标锚点，业务上下文走元数据
agent, err := builder.Build(ctx, builder.Spec{
    Client:   llmClient,
    State:    state.NewUnifiedState(state.GoalAnchor{GoalID: "vip-request-001", Objective: "处理 VIP 用户的计算请求"}),
    Metadata: map[string]any{"tenant_id": "tenant-001"},
})
```

完整方法列表见 [Builder API 速查表](../../docs/guides/BUILDER_API_REFERENCE.md)。
