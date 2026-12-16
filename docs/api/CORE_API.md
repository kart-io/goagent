<!-- generated-by: gsd-doc-writer -->
# GoAgent 核心 API 参考

本文概述 `builder` 与 `core` 的主要 API。完整签名以 Go 文档为准：

```bash
go doc -all github.com/kart-io/goagent/builder
go doc -all github.com/kart-io/goagent/core
```

执行入口与扩展点的行为契约见 [执行入口与扩展契约](../guides/EXTENSION_CONTRACT_CN.md)，宿主装配见 [宿主接入指南](../guides/HOST_INTEGRATION.md)。

## Builder

```go
func Build(ctx context.Context, spec Spec) (*ConfigurableAgent, error)
```

`Build` 是唯一的声明式构造入口：一次性校验完整的 `Spec`，拒绝 nil 或已取消的 context。

### Spec

| 字段 | 内容 |
|---|---|
| 顶层 | `Client`（必填）、`SystemPrompt`、`Tools` / `Dispatcher`（二选一）、`State`、`Middleware`、`Retriever` + `Retrieval`、`Compaction`、`Images`、`ErrorHandler`、`InputSerializer`、`Metadata` |
| `Identity`（`IdentityConfig`） | `AgentID`、`SessionID`、`DurableScope`、`TurnMigration`、`Logger`、`UsageHook`、`Verbose` |
| `Loop`（`LoopConfig`） | `MaxIterations`、`Timeout`、`PersistTimeout`、`ParallelToolCalls`、`ReturnDirectTools`、`EmptyAnswerRetries`、`ToolErrorFeedback`、`AllowTaintedUngovernedCalls`、`ReplayablePartialOutput`、`InterruptedModelResends`、`MaxRequestRecoveries` |
| `Model`（`ModelConfig`） | `MaxTokens`、`Temperature` + `TemperatureSet`、`Reasoning`、`ModelCache`、`TokenEstimator` |
| `Context`（`ContextConfig`） | `SessionLog`、`SessionState`、`Offloads`、`LongTermMemory`、`PromptSections`、`PromptContexts` |
| `Hooks`（`HooksConfig`） | `PreStep`、`ToolFilters`、`RequestHooks`、`RequestErrorHooks`、`ResponseHooks`、`TurnStopping`，元素均为 `HookRule[H]{Spec, Hook}` |
| `Output`（`OutputConfig`） | `OutputFormat`、`CustomOutputPrompt`、`OutputValidators` |

预设 `ConfigureForChatbot`、`ConfigureForRAG`、`ConfigureForAnalysis` 接收并返回 `Spec`。

所有循环钩子以 `HookRule{Spec: tools.HookSpec{...}, Hook: ...}` 声明；`HookSpec.Name` 在整个 Agent（含 Dispatcher 管道）内唯一，`Mode`、`FailurePolicy`、`Priority` 生效，声明冲突时 `Build` 失败。循环钩子、`Loop.ReturnDirectTools`、`Loop.EmptyAnswerRetries`、`Context.Offloads` 只作用于原生工具流，要求客户端实现 `llm.ToolStreamClient`。`Loop.ParallelToolCalls >= 2` 只对声明 `ToolMetadata.ConcurrentSafe` 的工具并发执行。`Spec.Middleware` 的中间件见 [Middleware API](MIDDLEWARE_API.md)。

`OutputFormat` 取值：`OutputFormatDefault`（空字符串）、`OutputFormatPlainText`、`OutputFormatMarkdown`、`OutputFormatJSON`、`OutputFormatCustom`。各字段默认值与说明见 [Builder API 参考](../guides/BUILDER_API_REFERENCE_CN.md)。

快捷构造函数返回 `*ConfigurableAgent`：`QuickAgent(client, systemPrompt)`、`ChatAgent`、`RAGAgent`、`AnalysisAgent`、`ResearchAgent`、`MonitoringAgent`、`WorkflowAgent`。

### 模型请求恢复

```go
type RequestErrorHook func(ctx context.Context, failure *RequestFailure) (RequestErrorDecision, error)
func RetryTransient(retries int, backoff func(retry int) time.Duration) RequestErrorHook
```

`RequestFailure` 携带 `Step`、`Attempt`、`Err`、`Class`（`llm.ClassifiedError`）、`Messages` 和 `Emitted`。钩子返回 `RequestErrorDecision{Action: RequestRetry, ...}` 时可替换 `Messages`（压缩）、`Client`（回退）或设置 `Delay`；`RequestFail` 交给下一个钩子。`RetryTransient` 只原样重试 `ClassifyError` 判为可重试且尚未输出内容的失败，优先遵循 `Retry-After`，`backoff` 为 nil 时从 500ms 指数增长、上限 8s。

```go
agent, err := builder.Build(ctx, builder.Spec{
    Client: client,
    Loop:   builder.LoopConfig{MaxRequestRecoveries: 3},
    Hooks: builder.HooksConfig{
        RequestErrorHooks: []builder.HookRule[builder.RequestErrorHook]{{
            Spec: tools.HookSpec{Name: "retry-transient"},
            Hook: builder.RetryTransient(3, nil),
        }},
    },
})
```

其他钩子类型：`PreStepHook func(ctx, *Step) (PreStepResult, error)`、`ToolFilterHook func(ctx, *ToolSelection) (ToolFilterResult, error)`、`RequestHook func(ctx, *ModelRequest) error`、`ResponseHook func(ctx, *ModelResponse) error`（只读副本，返回错误即中止运行）、`TurnStoppingHook func(ctx, *Stopping) (continueWith string, err error)`。

## ConfigurableAgent

| 方法 | 说明 |
|---|---|
| `AsRunnable() *core.StreamRunnable[any, *AgentOutput]` | 推荐入口；`Invoke` / `Stream` / `Batch` 共享执行源，接受任意 `llm.Client` |
| `ExecuteStream(ctx, input) (<-chan AgentEvent, error)` | 事件流；只有 `done` 事件的 `Output` 是最终结果 |
| `Start(ctx, input string) *Handle` | 后台运行；`Handle` 提供 `Steer`、`Inject`、`Redirect`、`Followup`、`Interrupt`、`Wait`，只支持原生工具流 |
| `Initialize`、`Shutdown`、`GetState`、`GetMetrics` | 生命周期与诊断 |

`AgentOutput` 字段：`Result`、`State`、`Metadata`、`Duration`、`Timestamp`、`TokenUsage`。`AgentEvent.Type` 为 `sources`、`step`、`text`、`usage`、`error` 或 `done`；持久运行暂停时返回 `*WaitingError`（`errors.Is(err, agentErrors.ErrAgentWaiting)`，`agentErrors` 即 `github.com/kart-io/goagent/errors`）。

### 示例

```go
client, err := providers.NewOpenAIWithOptions(
    llm.WithAPIKey(os.Getenv("OPENAI_API_KEY")),
    llm.WithModel("gpt-4o"),
)
if err != nil {
    return err
}

agent, err := builder.Build(ctx, builder.Spec{
    Client:       client,
    SystemPrompt: "你是一个有帮助的助手",
    Tools:        []interfaces.Tool{calculatorTool},
    Loop:         builder.LoopConfig{MaxIterations: 5, MaxRequestRecoveries: 3},
    Hooks: builder.HooksConfig{
        RequestErrorHooks: []builder.HookRule[builder.RequestErrorHook]{{
            Spec: tools.HookSpec{Name: "retry-transient"},
            Hook: builder.RetryTransient(3, nil),
        }},
    },
})
if err != nil {
    return err
}

out, err := agent.AsRunnable().Invoke(ctx, "计算 (3+4)*5")
if err != nil {
    return err
}
fmt.Println(out.Result)

// 流式：增量在 chunk.Event 中，Done 且无错误时 chunk.Data 是最终结果
chunks, err := agent.AsRunnable().Stream(ctx, "再算一次")
if err != nil {
    return err
}
for chunk := range chunks {
    if chunk.Error != nil {
        return chunk.Error
    }
    if chunk.Event != nil && chunk.Event.Type == "text" {
        fmt.Print(chunk.Event.Delta)
    }
    if chunk.Done {
        fmt.Println("\n最终结果：", chunk.Data.Result)
    }
}
```

## core 执行契约

```go
type Runnable[I, O any] interface {
    Invoke(ctx context.Context, input I) (O, error)
    Stream(ctx context.Context, input I) (<-chan StreamChunk[O], error)
    Batch(ctx context.Context, inputs []I) ([]O, error)
    Pipe(next Runnable[O, any]) Runnable[I, any]
    WithConfig(config RunnableConfig) Runnable[I, O]
}

type StreamChunk[T any] struct {
    Data  T
    Error error
    Done  bool
    Event *StreamEvent // 可选增量事件：Type、Delta、Step、Tool、Sources、Usage
}
```

- `StreamRunnable[I, O]`（`NewStreamRunnable(mode, source)`）从同一执行源提供 `Invoke`、`Stream`、`Batch`、`Pipe`；`StreamMode()` 说明实际输出能力。
- `RunnableFunc`（`NewRunnableFunc`）、`RunnablePipe`（`NewRunnablePipe`）、`RunnableSequence` 用于组合；组合语义见 [扩展契约](../guides/EXTENSION_CONTRACT_CN.md#pipe-与-sequence-的一致性修复)。
- 生命周期观察用 `core/observe`：`observe.WithObserver(ctx, o)` 注入只读观察器；token 用量用 `Spec.Identity.UsageHook` 或 `budget.WithUsageHook`。

## State

Agent 状态是 `*state.UnifiedState`（`core/state`），由叙事（目标锚点）、机械（带来源的权威参数）、工作区（计划 DAG）三个平面组成：

```go
us := state.NewUnifiedState(state.GoalAnchor{GoalID: "g1", Objective: "..."})
err := us.Mechanical.SetCell(state.StateCell{Scope: "tenant-1", Key: "order_id", Value: "A-42",
    Provenance: state.Provenance{ProducerTool: "lookup_order", CallID: "call-1"}})
```

Builder 用 `Spec.State` 接收它，每次执行把机械平面绑定到 context，工具用 `state.MechanicalStateFrom(ctx)` 读取。完整说明见 [core/state](../../core/state/README_CN.md)。

## 持久化

会话持久化与恢复使用 `core/session` 的会话日志（`Spec.Context.SessionLog`）与 `core/durable`（`Spec.Identity.DurableScope`），接入见 [宿主接入指南](../guides/HOST_INTEGRATION.md)。

## 相关文档

- [Tool API 参考](TOOL_API.md)
- [LLM API 参考](LLM_API.md)
- [Middleware API 参考](MIDDLEWARE_API.md)
- [快速入门](../guides/QUICKSTART.md)
