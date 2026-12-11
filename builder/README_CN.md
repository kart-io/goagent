# builder Agent 构建器

[English](README.md) | [中文](README_CN.md)

`builder` 通过声明式 `Spec` 构建 `ConfigurableAgent`，并实现原生工具循环、循环扩展点与运行句柄。字段与默认值速查见 [Builder API 参考](../docs/guides/BUILDER_API_REFERENCE_CN.md)，入门见[快速入门](../docs/guides/QUICKSTART_CN.md)，各执行入口的能力对照见[执行契约](../docs/guides/EXECUTION_CONTRACT_CN.md)。

## 核心类型

- `Spec` / `Build(ctx, spec)`：声明式 Agent 规格（包含 `Client`、`SystemPrompt`、`Tools`、`Dispatcher`、`State`、`Middleware`、`Retriever`、`Retrieval`、`Compaction`、`Images`、`ErrorHandler`、`InputSerializer`、`Metadata`，以及 6 个语义配置分组 `Identity`、`Loop`、`Model`、`Context`、`Hooks`、`Output`）。Agent 状态是 `*state.UnifiedState`（`Spec.State`），见 [core/state](../core/state/README_CN.md)。
- `ConfigurableAgent`：`Build(ctx, spec)` 的结果。`Build` 一次性校验完整 `Spec`（汇总返回所有配置问题），组装中间件链并调用 `Initialize`。会话持久化与恢复使用 `Context.SessionLog`、`Identity.DurableScope`，长期记忆使用 `Context.LongTermMemory`。
- 分组配置结构体（`IdentityConfig`、`LoopConfig`、`ModelConfig`、`ContextConfig`、`HooksConfig`、`OutputConfig`）：零值不设任何限额，`Loop.MaxIterations` 与 `Loop.Timeout` 为 0 表示不限；`Model.MaxTokens` 与 `Model.Temperature` 未显式设置时（`Model.TemperatureSet: true`）不下发，由 LLM 客户端配置决定。限额属于调用方策略，要保持 v0.60 之前的行为请设置 `Loop: builder.LoopConfig{MaxIterations: 10, Timeout: 5 * time.Minute}`；快捷构造函数（`RAGAgent`、`ChatAgent` 等）仍沿用这两个值。

## 使用

```go
agent, err := builder.Build(ctx, builder.Spec{
    Client:       client,
    SystemPrompt: "你是一个专业的数据分析师",
    Tools:        []interfaces.Tool{calculatorTool, searchTool},
    Middleware:   []middleware.Middleware{middleware.NewTimingMiddleware()},
    Identity: builder.IdentityConfig{
        SessionID: "session-001",
    },
    Loop: builder.LoopConfig{
        MaxIterations: 5,
        Timeout:       2 * time.Minute,
    },
    Model: builder.ModelConfig{
        Temperature:    0.5,
        TemperatureSet: true,
    },
    Context: builder.ContextConfig{
        SessionLog: session.NewMemoryStore(),
    },
    Output: builder.OutputConfig{
        OutputFormat: builder.OutputFormatJSON,
    },
})
if err != nil {
    return err
}
output, err := agent.AsRunnable().Invoke(ctx, "分析这些数据……")
```

输出格式：`OutputFormatPlainText`、`OutputFormatMarkdown`、`OutputFormatJSON` 在系统提示词后追加对应说明；设置 `Output.OutputFormat: builder.OutputFormatCustom` 与 `Output.CustomOutputPrompt: "请以 YAML 格式输出结果"` 使用自定义说明。

场景预设 `ConfigureForRAG`、`ConfigureForChatbot`、`ConfigureForAnalysis` 与快速函数 `QuickAgent`、`ChatAgent`、`RAGAgent`、`AnalysisAgent`、`WorkflowAgent`、`MonitoringAgent`、`ResearchAgent` 的具体配置见 [API 参考](../docs/guides/BUILDER_API_REFERENCE_CN.md#场景预设与快速函数)。

## 执行入口

| 入口 | 客户端要求 | 行为 |
|---|---|---|
| `AsRunnable().Invoke/Stream/Batch/Pipe` | `llm.Client` | 推荐入口；配置了工具且实现 `llm.ToolStreamClient` 时走原生工具循环 |
| `ExecuteStream` | `llm.Client` | 同一事件源的通道形式（`sources`、`step`、`text`、`usage`、`error`、`done`） |
| `Start` | `llm.ToolStreamClient` 且配置了工具 | 后台运行，返回 `*Handle` |

所有入口按会话串行执行，排队等待计入 Timeout；跨会话并发应创建独立 Agent。

`Build(ctx, spec)` 为生成的 Agent 保存配置快照，后续修改 `Spec` 的字段、工具列表、钩子列表和顶层元数据不会追溯修改已有 Agent。客户端、状态、存储、记忆、钩子函数及元数据中的业务对象仍按引用共享；跨会话应构建独立 Agent，并按需提供独立状态。

## 运行中交互与循环扩展点

以下能力只作用于原生工具流（`llm.ToolStreamClient` 且配置了工具）。

```go
h := agent.Start(ctx, "修复登录页的样式")
_ = h.Steer(ctx, "顺便检查移动端")   // 当前工具批次结束后作为 user 消息追加；模型即将结束时唤醒续跑
_ = h.Inject(ctx, "用户偏好深色主题") // 随下一次请求发送，不唤醒
_ = h.Redirect(ctx, "先别改 CSS")     // 取消进行中的模型请求，保留已流出的文本后重新请求；工具执行中降级为 Steer
_ = h.Followup(ctx, "再写个测试")     // 本轮结束后作为新一轮输入，续接对话
out, err := h.Wait(ctx)         // h.Interrupt(cause) 中止运行
pending := h.PendingInputs()   // 独立快照：仍在队列、尚未被执行循环领取的输入
```

入队成功不代表处理完成。Inject 不唤醒、Steer 到达过晚或额度耗尽时可能留下输入；失败时未领取的 Followup 也会保留。`PendingInputs` 不消费、不自动续跑，已领取但处理失败的输入不在其中。`Wait` 的 context 只控制等待；等待超时不代表 Handle 结束。收件箱是进程内对象，不提供跨重启可靠接收，详见[组合与输入契约](../docs/guides/AGENT_COMPOSITION_CN.md)。

`Interrupt` 后，Handle 等待本轮 ExecuteStream 退出（包括其同步执行的工具与清理），再完成 Wait。宿主工具和钩子必须合作返回；需要限制等待时间时给 Wait 单独设置 context。取消原因与已收到的执行错误通过错误链保留，不把取消解释成业务效果已撤销。

| 字段 | 时机 | 能力 |
|---|---|---|
| `Hooks.PreStep` | 领取收件箱输入之后、发送请求之前 | 改写消息（如压缩），或以 `Halt` 不请求模型直接结束；钩子的 `Name@Version` 构成持久意图，改变后拒绝恢复旧的持久运行 |
| `Hooks.ToolFilters` | 每次模型请求前 | 收窄本步提供给模型的工具；授权仍由 Dispatcher 负责，持久运行回放记录的选择 |
| `Context.Offloads` | 同 PreStep | 超长工具结果换成引用，见[上下文治理](../docs/guides/CONTEXT_POLICY_CN.md) |
| `Hooks.RequestHooks` | 发送模型请求前 | 替换客户端（路由、换模型）、调整参数 |
| `Hooks.RequestErrorHooks` | 模型请求失败 | 依据 `llm.ClassifyError` 的分类决定重试、压缩（替换消息）或回退（替换客户端）；`RetryTransient` 是原样重试暂时性失败的组件；`Loop.MaxRequestRecoveries` 设置单步恢复上限（默认 0，不恢复） |
| `Hooks.ResponseHooks` | 每次模型成功响应后、执行其工具调用或采纳答复之前 | 只读检查；返回错误即中止运行，该响应不进入历史、会话日志和模型缓存，其工具调用不执行；已流出的文本不撤回 |
| `Hooks.TurnStopping` | 模型给出最终答复、没有待处理的 Steer | 返回一条 user 消息续跑（目标驱动、Stop 钩子） |
| `Context.PromptSections` | 每轮开始时计算一次 | 追加到 system，同一轮内字节不变，保持提示词缓存前缀 |
| `Context.PromptContexts` | 每步重算 | 作为一条 user 消息附在本次请求末尾，不进入之后的历史 |

持久运行中，PreStep、TurnStopping、提示词段落与上下文、按步领取的 Steer/Inject 和唤醒决定记入日志，恢复时回放而不重新计算；以 `Start` 开始的持久运行须同样以 `Start` 恢复。持久运行中，`Steer`、`Inject`、`Redirect`、`Followup` 写入持久收件箱后才返回成功，写入失败时返回错误；`SteerOnce` 还按键去重，投递方崩溃后重投不产生第二条；用同一执行键再次 `Start` 会恢复未领取的输入，并按记录的批次继续 Followup 轮次，宿主不需要重建，也不应重复提交。Request 钩子须是确定性的；Response 钩子还须无副作用，它决定模型缓存能否写入或复用响应，持久运行恢复时也会对回放的响应重新执行；RequestError 的原样重试在同一条回合记录内进行，持久运行中替换消息或客户端的决定以错误结束；Redirect 只在非持久运行中生效（持久运行中降级为 Steer）。被进程停止或崩溃打断的模型请求默认不重发（可能已计费），恢复时报 `durable.ErrOperationAttention`；`Loop.InterruptedModelResends` 允许最多重发 n 次（n=2 即同一回合最多发出 3 次），每次各占一份预算，n 须在运行的整个生命周期内保持一致。子流程等待宿主续跑时，执行以 `builder.ErrAgentWaiting`（`*WaitingError`）暂停，见[可组合编排](../docs/guides/COMPOSABLE_ORCHESTRATION_CN.md)。

## 计划步骤

`NewPlanStepExecutor(agent, input)` 把 Agent 包成 `workflow.StepExecutor` 供 `workflow.NewPlanExecutor` 使用：每个步骤以 `input(step)` 跑一次 Agent，返回 JSON 编码后的 `AgentOutput.Result`。模型只看到 `step.AllowedTools` 中的工具（为空时不提供工具，顺序同 Agent 自身）；步骤列出 Agent 没有的工具时，在调用模型前以 `errors.KindInvalidInput` 失败。收窄只作用于这个 Agent，其工具里调用的子 Agent 仍用自己的工具。白名单最先收窄：Layer 1 授权（`tools.AuthorizeExposure`）只审白名单内的工具，`Hooks.ToolFilters` 钩子再从剩下的工具中选择，选了白名单外的工具时步骤以 `errors.KindInternal` 失败。持久运行中白名单计入工具选择的日志意图，改动后拒绝回放。步骤共用 ctx 上绑定的预算 `Controller`。见[计划执行](../workflow/README_CN.md#计划执行与局部重规划)。

## 会话日志

设置 `Context.SessionLog` 把会话记入 [`core/session`](../core/session/README_CN.md) 的事件日志：模型历史从日志推导（不再读取记忆），每次模型请求前记录与日志不同的对话，PreStep 等对历史的改写记为 `history/rewrite`，因此每次请求都能由日志重建。持久运行可用 `session.DurableStore(store, id)` 作为 durable 日志，操作快照与对话位于同一份日志；`session.BuildTrajectory` 把日志导出为训练轨迹。支持普通流式聊天与原生工具循环；纯聊天无需配置占位工具。

同时设置 `Context.SessionState: true` 时状态随会话日志跨进程恢复：每轮结束把状态编码进 `turn/end`，下一轮开始时若日志中的状态不是当前状态对应的那条（新进程、换了会话或退回过），就用它替换当前状态，没有记录的会话从构建时的状态开始。状态原地恢复，`GetState` 返回的 `*state.UnifiedState` 与工具在 context 中看到的机械状态始终是同一个对象；恢复出的单元值是通用 JSON 类型（数字为 float64）。

每个 Agent 只写入自己显式配置的日志；工具中调用的子 Agent 和 Handle 不继承父轮次的日志写入权。子 Agent 需要独立日志且共享同一个 Store 时，宿主应通过 `tools.WithSessionID(ctx, childID)` 为子调用绑定独立会话身份。

## 代码结构

```text
builder/
├── spec.go                 # Spec 与 Build
├── builder.go              # 内部 specBuilder 校验与构建
├── config_options.go       # Identity/Loop/Model/Context/Hooks/Output 配置分组与 OutputFormat
├── configurable_agent.go   # 中间件链执行与生命周期
├── runnable.go             # AsRunnable
├── events.go               # ExecuteStream 与事件
├── tool_events.go          # 原生工具循环
├── hooks.go                # HookRule、ToolFilterHook 与钩子图校验
├── loop_hooks.go           # PreStep、Request、RequestError、Response、TurnStopping、提示词段落与上下文
├── handle.go               # Start 与 Handle
├── offload.go              # 结果卸载接线
├── long_term_memory.go     # 长期记忆集成
├── retrieval.go            # Retriever 与 RetrievalConfig
├── session_log.go          # SessionLog 与 SessionState
├── durable_turn.go         # 持久模型回合
├── model_call.go           # 模型调用计数与用量记录
├── model_budget.go         # TokenEstimator 与模型预算预留
├── image_resolver.go       # Spec.Images（ImageConfig）
├── waiting.go              # WaitingError
├── errors.go               # 领域哨兵错误（ErrAgentHandleDone、ErrModelRedirected、ErrAgentWaiting、ErrImageUnavailable）
├── presets.go              # ConfigureFor* 场景预设
├── quick_builders.go       # 快速创建函数
└── contextpolicy/          # Offload、Compaction、recall_history 与结果存储
```

## 多 Agent 用量钩子

`Identity.UsageHook`（`func(ctx context.Context, e budget.UsageEvent)`）直接获取逐尝试 Token 和可用的累计统计，父钩子向子 Agent 继承。无需自行筛选 Observer 事件；查询错误与回调 panic 不改变业务结果。未绑定预算时仍提供单次用量，详见下述指南。

`Identity.AgentID` 标识角色；子 Agent 使用父 context 共享预算与 Observer。model_attempt_start/model_usage 提供尝试键、父子身份和字段证据，可靠累计通过统一预算的 Attribution 查询。Self、Inclusive、Root 不可重复相加，见[指南](../docs/guides/MULTI_AGENT_USAGE_CN.md)与[离线示例](https://github.com/kart-io/goagent-examples/tree/main/agent-usage)。

Token 统计钩子还可读取供应商报告的 `ReasoningTokens`、`ToolUsePromptTokens` 和 `ResponseModel`；先检查对应 `KnownFields`。通过设置 `Model.Reasoning: &usage.ReasoningConfig{Effort: "low"}` 为本 Agent 配置显式推理控制，Gemini 思考预算使用 `BudgetSet: true` 与 `BudgetTokens`。不支持的客户端明确报错。见[用量指南](../docs/guides/MULTI_AGENT_USAGE_CN.md)。
