# GoAgent 使用指南

[English](USER_GUIDE.md) | [中文](USER_GUIDE_CN.md)

新应用以 Builder.AsRunnable 和类型化 Workflow 组合业务。Go 版本要求见 [go.mod](../../go.mod)；精确签名见 [核心 API](../api/CORE_API.md) 和 [Builder 参考](BUILDER_API_REFERENCE_CN.md)。

## 选择入口

| 需求 | 入口 |
| --- | --- |
| 模型回答、检索、原生工具循环 | `builder.Build(ctx, builder.Spec{Client: client, ...})` → `AsRunnable().Invoke/Stream` |
| 固定步骤、分支、循环与并行 | `workflow.Graph[T]` → Compile |
| 节点/分支级恢复、审批 | CompileDurable 与持久模型/工具记录 |
| 子 Agent 或子图作为能力 | NewRunnableTool / NewRunnableToolFactory，经 Dispatcher 调用 |

## 运行第一个案例

以下命令使用仓内模拟模型，无需密钥：

```bash
go run ./examples/execution-scope
go run ./examples/workflow
```

接入真实模型见 [快速入门](QUICKSTART_CN.md)、[LLM API](../api/LLM_API.md) 和 [Provider 能力](PROVIDER_CAPABILITIES_CN.md)。实现 `llm.Client` 不等于支持 ToolStreamClient；工具场景先检查具体 Provider 的原生能力。

## 工具与业务效果

工具实现 interfaces.Tool，其 Invoke 输入是 *interfaces.ToolInput，不是裸 map。参数由 ArgsSchema 声明，结果为 *interfaces.ToolOutput。使用 Dispatcher.Tools() 注册到 Builder，获得校验、调用身份和持久回放路径；裸工具调用不会自动写入操作日志。裸工具必须由宿主在 `Spec.ToolOverrides`（键为工具名，`Danger` 必填）中确认只读，否则 `Build` 失败；有副作用的工具必须经 Dispatcher 接入。确认值整体替换工具自报的 `Danger`、`ReadOnly`、`PermissionScope`、`UntrustedOutput` 与 `ConcurrentSafe`，返回外部内容的工具要设 `UntrustedOutput`。裸工具在调用时仍会复查 AuthorityScope、扣减根预算并跟踪污点。Dispatcher 同样不采信自报的 `ReadOnly` 与 `ConcurrentSafe`：在 `DispatchConfig.MetadataOverrides` 中确认。

工具失败、模型可修订的参数拒绝、审批等待和业务不支持要分别处理。ReturnArgumentErrors 只作用于模型调用的特定路径，不是自动询问用户的对话管理功能。详见 [Tool API](../api/TOOL_API.md)。

## 会话与恢复

`Identity.SessionID` 设置会话 ID；`Context.SessionLog` 使用会话日志推导模型历史；`Context.LongTermMemory` 接入跨会话的长期记忆（需要 `Context.SessionLog`）。它们不能替代宿主的待澄清任务管理。

会话历史、Agent 会话状态检查点和工作流 durable.Store 职责不同。RunID/CallID/Agent作用域来自宿主并跨恢复稳定；新任务不能误用已完成运行身份。统一装配见 [宿主接入](HOST_INTEGRATION_CN.md)。

## 统一执行入口

```go
// 1. 创建 LLM 客户端
client, err := providers.NewOpenAIWithOptions(
    llm.WithAPIKey(os.Getenv("OPENAI_API_KEY")),
    llm.WithModel("gpt-4o-mini"),
)
if err != nil {
    return err
}

// 2. 构建 Agent
agent, err := builder.Build(ctx, builder.Spec{Loop: builder.LoopConfig{MaxIterations: 10}, Client: client})
if err != nil {
    return err
}

// 3. 执行
output, err := agent.AsRunnable().Invoke(ctx, "你好")
if err != nil {
    return err
}
fmt.Println(output.Result)
```

`AsRunnable().Invoke` 是统一入口，配置的工具、检索、中间件与循环钩子走同一路径；Builder 接受任意 `llm.Client`，配置工具时要求 `llm.ToolStreamClient`。入口对照见[快速入门](QUICKSTART_CN.md#旧接口迁移)。

## 上下文、重试与观察

- 长工具结果通过 `Context.Offloads` 和已注册的读取工具处理；旧 ContextPolicy/WithContextPolicies 已删除，迁移见 [上下文指南](CONTEXT_POLICY_CN.md)。
- 自定义请求前改写用 `Hooks.PreStep`，持久运行把配置写进 HookSpec.Version；角色和业务分派不放进通用上下文钩子。
- 模型暂时错误使用 `Hooks.RequestErrorHooks` 与 `builder.RetryTransient`；WithModelRetry 已删除。每次尝试分别占预算，子 Agent 不自动继承父层重试钩子。
- `Spec.Middleware` 接收 core/middleware 的处理链协议；工具准入与 Around/Post 由 tools.Pipeline 处理，详见 [中间件 API](../api/MIDDLEWARE_API.md)。
- Observer 只读，不是业务状态或检查点；宿主负责关闭借用资源。

---

## 工具使用

### 创建工具

```go
import "github.com/kart-io/goagent/tools"

weatherTool := tools.NewFunctionTool(
    "get_weather",
    "查询城市天气",
    `{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}`,
    func(ctx context.Context, args map[string]interface{}) (interface{}, error) {
        city, _ := args["city"].(string)
        return map[string]string{"city": city, "weather": "晴"}, nil
    },
)
```

也可以使用构建器，并从结构体生成参数 Schema：

```go
type WeatherArgs struct {
    City string `json:"city"`
}

weatherTool, err := tools.NewFunctionToolBuilder("get_weather").
    WithDescription("查询城市天气").
    WithArgsSchemaFromStruct(WeatherArgs{}).
    WithFunction(func(ctx context.Context, args map[string]interface{}) (interface{}, error) {
        return "晴", nil
    }).
    Build()
```

### 使用内置工具

```go
import (
    "github.com/kart-io/goagent/tools/compute"
    "github.com/kart-io/goagent/tools/http"
    "github.com/kart-io/goagent/tools/shell"
)

shellTool := shell.NewShellTool([]string{"ls", "cat"}, 10*time.Second)
calculator := compute.NewCalculatorTool()
apiTool := http.NewAPITool("https://api.example.com", 30*time.Second, nil)
```

### 让 Agent 调用工具

```go
agent, err := builder.Build(ctx, builder.Spec{
    Loop:         builder.LoopConfig{MaxIterations: 10},
    Client:       client,
    SystemPrompt: "你可以查询天气和做计算",
    Tools:        []interfaces.Tool{weatherTool, calculator},
    // 宿主确认只读；有副作用的工具改经 Dispatcher 接入
    ToolOverrides: map[string]tools.MetadataOverride{"get_weather": {Danger: interfaces.DangerSafe, ReadOnly: true}, "calculator": {Danger: interfaces.DangerSafe, ReadOnly: true}},
})
if err != nil {
    return err
}

output, err := agent.AsRunnable().Invoke(ctx, "北京天气怎么样？")
```

---

## 内存管理

### 对话记忆

```go
sessions := session.NewMemoryStore() // 持久化用 session.NewFileStore(dir)
compaction, err := contextpolicy.NewCompaction(contextpolicy.CompactionConfig{MaxTokens: 100000, Model: summaryClient})
// 检查 err
recall, err := contextpolicy.NewRecallTool(sessions)
// 检查 err

agent, err := builder.Build(ctx, builder.Spec{
    Loop:       builder.LoopConfig{MaxIterations: 10},
    Client:     client,
    Compaction: compaction,
    Tools:      []interfaces.Tool{recall},
    // 宿主确认只读；有副作用的工具改经 Dispatcher 接入
    ToolOverrides: map[string]tools.MetadataOverride{"recall_history": {Danger: interfaces.DangerSafe, ReadOnly: true, UntrustedOutput: true}},
    Identity: builder.IdentityConfig{
        SessionID: "session-001",
    },
    Context: builder.ContextConfig{
        SessionLog: sessions,
    },
})
```

多轮历史由 [core/session](../../core/session/README_CN.md) 的会话日志推导；请求上下文经 `tools.WithSessionID(ctx, id)` 给出会话 ID 时以请求为准。对话超过阈值时较早的消息被压缩成摘要，原文仍在日志中，模型可用 `recall_history` 取回，见[上下文治理](CONTEXT_POLICY_CN.md#历史压缩)。

### 长期记忆

跨会话的事实、经历与教训由 `memory` 包保存，按宿主给出的命名空间隔离：

```go
mem, err := memory.New(memory.Config{
    Durable:  fs,                      // durable.NewFileStore(dir) 等实现了 durable.Scoped 的存储
    Index:    memory.NewMemoryIndex(), // 可选；与 Embedder 同时提供时启用向量召回
    Embedder: embedClient,             // llm.EmbeddingClient
    Model:    extractClient,           // Worker 抽取、整理与反思用的模型
    Sessions: sessions,                // 与 Context.SessionLog 相同
})
go mem.Run(ctx, nil) // 异步处理每轮结束登记的抽取任务；不运行 Worker 时须运行 mem.RunMaintenance

// 记忆工具含写操作，须经 Dispatcher 接入
registry := tools.NewRegistry()
for _, t := range mem.Tools() {
    if err := registry.Register(t); err != nil {
        return err
    }
}
d, err := tools.NewDispatcher(registry, tools.DispatchConfig{
    MetadataOverrides: map[string]tools.MetadataOverride{
        "memory_search":  {Danger: interfaces.DangerSafe, ReadOnly: true, UntrustedOutput: true},
        "memory_save":    {Danger: interfaces.DangerLow},
        "memory_replace": {Danger: interfaces.DangerLow},
        "memory_forget":  {Danger: interfaces.DangerLow},
    },
})
if err != nil {
    return err
}
agent, err := builder.Build(ctx, builder.Spec{
    Loop:   builder.LoopConfig{MaxIterations: 10},
    Client: client,
    Tools:  d.Tools(), // 可选：memory_search、memory_save、memory_replace、memory_forget
    Context: builder.ContextConfig{
        SessionLog:     sessions,
        LongTermMemory: mem,
    },
})

ctx = memory.WithNamespace(ctx, tenantID, userID) // 必须来自可信身份
out, err := agent.AsRunnable().Invoke(ctx, "推荐一杯咖啡")
```

每轮第一次请求前按输入召回相关记录，连同钉住的核心记忆作为一条低信任的用户消息放进每步请求（在运行上下文之前），召回块不写入会话历史；每轮结束登记抽取任务，Worker 抽取事实与经历，与相似的旧记忆比较后新增、合并或使旧记忆失效。设计见 [记忆系统设计](../design/MEMORY_DESIGN.md)。

### 会话日志

```go
import "github.com/kart-io/goagent/core/session"

store, err := session.NewFileStore(dir) // 或 session.NewMemoryStore()
if err != nil {
    return err
}
agent, err := builder.Build(ctx, builder.Spec{
    Loop:   builder.LoopConfig{MaxIterations: 10},
    Client: client,
    Identity: builder.IdentityConfig{
        SessionID: "session-001",
    },
    Context: builder.ContextConfig{
        SessionLog: store,
    },
})
```

会话历史从日志推导，进程重启后以同一 SessionID 继续，详见 [core/session](../../core/session/README_CN.md)。

需要进程重启后续跑的多步任务使用 `core/durable`，见[原生编排与工具体系](NATIVE_ORCHESTRATION_CN.md)。

---

## 中间件使用

### 添加中间件

```go
import "github.com/kart-io/goagent/core/middleware"

agent, err := builder.Build(ctx, builder.Spec{
    Loop:   builder.LoopConfig{MaxIterations: 10},
    Client: client,
    Middleware: []middleware.Middleware{
        middleware.NewLoggingMiddleware(func(msg string) { log.Println(msg) }),
        middleware.NewTimingMiddleware(),
    },
})
```

缓存模型答案用 `Model.ModelCache`（`Scope` 返回宿主可信的隔离身份；缺省的 `EraseAuto` 在缓存支持标签时要求 `TagKey`）：

```go
import (
    "context"
    "time"

    "github.com/kart-io/goagent/builder"
    "github.com/kart-io/goagent/cache"
)

// client 是 llm.Client，创建方式见 QUICKSTART.md 与 docs/api/LLM_API.md；
// tenantUser 是宿主自己的函数，从已认证的请求上下文取出"租户/用户"身份，取不到时返回 false；
// tagKey 是至少 32 字节的 []byte，生产环境从密钥管理读取，不写进代码。
agent, err := builder.Build(ctx, builder.Spec{
    Loop:   builder.LoopConfig{MaxIterations: 10},
    Client: client,
    Model: builder.ModelConfig{
        ModelCache: &builder.ModelCache{
            Cache:  cache.NewSimpleCache(5 * time.Minute),
            TTL:    5 * time.Minute,
            Scope:  func(ctx context.Context) (string, bool) { return tenantUser(ctx) },
            TagKey: tagKey,
        },
    },
})
```

信任边界、命中场景与删除承诺见[缓存指南](CACHING_GUIDE_CN.md#模型调用缓存)。

### 自定义中间件

嵌入 `*middleware.BaseMiddleware`，只覆盖需要的钩子：

```go
type TraceMiddleware struct {
    *middleware.BaseMiddleware
}

func NewTraceMiddleware() *TraceMiddleware {
    return &TraceMiddleware{BaseMiddleware: middleware.NewBaseMiddleware("trace")}
}

func (m *TraceMiddleware) OnBefore(ctx context.Context, req *middleware.MiddlewareRequest) (*middleware.MiddlewareRequest, error) {
    if req.Metadata == nil {
        req.Metadata = map[string]interface{}{}
    }
    req.Metadata["start_time"] = time.Now()
    return req, nil
}
```

---

## 流式处理

推荐使用 `agent.AsRunnable().Stream`，见[快速入门](QUICKSTART_CN.md#流式调用)。`ExecuteStream` 是同一事件源的通道形式：`text` 事件携带增量文本，`done` 事件携带最终输出，`error` 事件携带错误。

```go
events, err := agent.ExecuteStream(ctx, "请写一首诗")
if err != nil {
    return err
}

var full strings.Builder
for event := range events {
    switch event.Type {
    case "text":
        full.WriteString(event.Delta)
        fmt.Print(event.Delta)
    case "error":
        return event.Error
    case "done":
        fmt.Println("\n完整内容:", full.String())
    }
}
```

消费方须读完通道或取消 ctx，否则上游会因背压挂起。

---

## 错误处理

### 按错误类别判断

```go
import agentErrors "github.com/kart-io/goagent/errors"

output, err := agent.AsRunnable().Invoke(ctx, "你好")
if err != nil {
    switch agentErrors.KindOf(err) {
    case agentErrors.KindInvalidInput:
        log.Printf("输入错误: %v", err)
    case agentErrors.KindTimeout, agentErrors.KindUnavailable, agentErrors.KindRateLimited:
        log.Printf("暂时性错误 (retryable=%v): %v", agentErrors.IsRetryable(err), err)
    default:
        log.Printf("其他错误 (fault=%v): %v", agentErrors.IsFault(err), err)
    }
}
```

### 自定义错误处理

```go
agent, err := builder.Build(ctx, builder.Spec{
    Loop:   builder.LoopConfig{MaxIterations: 10},
    Client: client,
    ErrorHandler: func(err error) error {
        log.Printf("Agent 错误: %v", err)
        return fmt.Errorf("wrapped: %w", err)
    },
})
```

### 模型调用重试

```go
agent, err := builder.Build(ctx, builder.Spec{
    Client: client,
    Loop: builder.LoopConfig{
        MaxIterations: 10,
        MaxRequestRecoveries: 3,
    },
    Hooks: builder.HooksConfig{
        RequestErrorHooks: []builder.HookRule[builder.RequestErrorHook]{{
            Spec: tools.HookSpec{Name: "retry-transient"},
            Hook: builder.RetryTransient(3, func(retry int) time.Duration {
                return time.Duration(retry) * 100 * time.Millisecond
            }),
        }},
    },
})
```

`RetryTransient` 只原样重试 429、5xx 与连接错误，已输出文本后不重试；持久运行中重试发生在同一条回合记录内。

---

## 最佳实践

### 1. 用上下文控制超时与取消

```go
ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
defer cancel()

output, err := agent.AsRunnable().Invoke(ctx, "你好")
```

### 2. 测试中使用 Mock 客户端

```go
import "github.com/kart-io/goagent/testing/mocks"

mockClient := mocks.NewMockLLMClient()
mockClient.SetResponses(llm.CompletionResponse{Content: "预设回答"})

agent, err := builder.Build(ctx, builder.Spec{Loop: builder.LoopConfig{MaxIterations: 10}, Client: mockClient})
// MockLLMClient 实现 llm.ToolStreamClient，可直接经 AsRunnable 调用。
```
