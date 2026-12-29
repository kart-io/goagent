# 执行契约与能力状态

[English](EXECUTION_CONTRACT.md) | [中文](EXECUTION_CONTRACT_CN.md)

## 推荐入口

新编排统一使用 `core.Runnable[I, O]`；旧 `core.Agent`/`BaseAgent` 与 `interfaces.Agent/Runnable` 已删除，Agent 由 Builder 构建并经 `AsRunnable()` 接入。类型不同的 Runnable 需要显式转换输入输出，不进行隐式消息丢弃。

Builder 通过 `AsRunnable()` 接入相同契约：

```go
agent, err := builder.Build(ctx, builder.Spec{
    Loop:      builder.LoopConfig{MaxIterations: 10},
    Client:    client,
    Retriever: retriever,
    Tools:     []interfaces.Tool{lookupTool},
    // 宿主确认只读；有副作用的工具改经 Dispatcher 接入
    ToolOverrides: map[string]tools.MetadataOverride{lookupTool.Name(): {Danger: interfaces.DangerLow, ReadOnly: true}},
})
if err != nil { return err }
runnable := agent.AsRunnable()
output, err := runnable.Invoke(ctx, "退款政策是什么？")
// output 是经过检索、工具执行、中间件和输出验收后的 *builder.AgentOutput。
```

`Invoke` 和 `Stream` 共用 `ExecuteStream` 执行源；Invoke 只收集最终输出，**不会再额外调用一次同步模型**。Builder 接受任意 `llm.Client`（它只有流式接口），配置工具时还要求 `llm.ToolStreamClient`，不满足时 Build 直接报错。

以下对照用于选择入口；旧 API 示例不代表新能力在旧路径也生效。

| Builder 入口 | 工具与上下文治理 | 同一 Builder 的并发保护 | 用途 |
|---|---|---|---|
| `AsRunnable().Invoke/Stream` | 自动执行已配置工具；原生 `ToolStreamClient` 路径支持 `Context.Offloads` 和 ReturnDirect | 所有入口共享串行执行门 | 新业务与 Runnable 编排的推荐入口 |
| `ExecuteStream` | 与 AsRunnable 共用执行源及能力 | 获取同一串行执行门 | 直接消费 Builder 事件 |

仅实现 `llm.Client` 不等于支持原生工具流。配置 `Context.Offloads` 或 `Loop.ReturnDirectTools` 时还须满足 `ToolStreamClient` 等构建校验；不同 Provider 的能力不能由方法名称推断。

```go
ctx, cancel := context.WithCancel(ctx)
defer cancel()
chunks, err := runnable.Stream(ctx, "退款政策是什么？")
if err != nil { return err }
for chunk := range chunks {
    if chunk.Error != nil { return chunk.Error }
    if chunk.Event != nil {
        // Event.Type: sources、step、text、usage、done。
        // Event.Delta 是新增文本；Event.Usage 是累计用量快照，不要再次求和。
        fmt.Print(chunk.Event.Delta)
    }
    if chunk.Done {
        // Data 是最终输出，中间件可能修改它；中间文本仅供暂态展示。
        fmt.Println(chunk.Data.Result)
    }
}
if err := ctx.Err(); err != nil { return err }
```

标准流以一个 `Done=true` 块终止：`Error != nil` 表示失败，只有无错误才表示成功。`StreamRunnable` 在取消时也保证送达终止块；执行已经完成后才取消的，终止块带成功结果，因此以终止块而非 `ctx.Err()` 判断成败。需要“取消后不再继续”的调用方自查自己的 context。其他流（如 `ExecuteStream`、图的事件流）在取消时终止块仍为尽力发送，没有收到终止块时以 `ctx.Err()` 为准。提前停止读取必须取消 context。

`NewStreamRunnable` 显式绑定执行源，从该执行源提供 Invoke 与 Stream。执行源必须串行发送，恰好提交一个最终块，并传播 emit 错误；取消后 emit 拒绝中间块但仍接受最终块，已经完成的执行源应照常提交它；缺少最终块、重复终止和终止后出错都不会产生成功块。

同一 Builder 的状态和记忆属于一个会话。ExecuteStream、Start 及所有 AsRunnable 适配器共享同一个串行执行门：实例忙时新的调用立即返回 `errors.KindConflict`，不排队。跨会话并发应创建独立 Builder。工具或 Builder 钩子不能重入调用同一个会话；尚未消费完事件时应先取消原调用再发起新调用。配置变更仍应由调用方安排在执行前后。

`Runnable` 只有 `Invoke` 与 `Stream`，没有 `Pipe`。通用编排使用新的 [workflow.Graph[T]](../../workflow/README_CN.md)，支持条件分支、显式并行 Clone/Merge 和有界循环；仍不提供跨节点逐块 Transform。

编排与恢复按入口区分：

| 组件 | 已提供 | 不应据此推断 |
|---|---|---|
| `workflow.Graph[T].Compile` | 同一状态类型的分支、并行汇合、有界循环、节点事件转发 | 异构字段自动映射、跨节点流变换、自动持久化 |
| `workflow.Graph[T].CompileDurable` | 节点及并行分支检查点、条件分支、循环预算、审批和重启恢复；AsRunnable 统一入口 | 节点内部调用栈恢复、持久化流事件重放、自动调度续跑 |
| `core/durable` | 已注册顺序步骤的持久化、审批、进程重启恢复 | 自动保存任意 Agent 调用栈、自动恢复 workflow 图 |

`core/durable` 经 `durable.Store` 持久化：主模块的 `durable.FileStore` 面向单机本地文件系统，多实例共享运行用 goagent-contrib 的 [`durable/pgstore`](https://github.com/kart-io/goagent-contrib/tree/master/durable/pgstore)（租约锁，持有者崩溃后其他实例可接管）。`Store.Lock` 返回的 ctx 在租约丢失时以 `durable.ErrLeaseLost` 取消；不响应取消的代码仍会跑完当前步骤，但写入会被拒绝。步骤按至少一次语义执行；外部写操作需要服务端幂等。`CompileDurable` 通过同一 Store 保存状态和节点位置；拓扑变化拒绝旧检查点，函数或状态结构变化须提升版本。业务写入须使用 `workflow.DurableKey(ctx)` 或业务请求 ID 去重，宿主负责审批授权。详见 [workflow 恢复契约](../../workflow/README_CN.md#节点边界的持久化恢复)。

## 可选上下文治理

`Context.Offloads` 为原生工具流增加大结果卸载与分页读取（PreStep 组件），历史压缩用 `Spec.Compaction`（`contextpolicy.NewCompaction(...)`）。默认关闭；最后一次请求还原已卸载的原文，避免只剩无法读取的引用。详见[工具上下文](CONTEXT_POLICY_CN.md)。

入门代码统一见[快速入门与迁移](QUICKSTART_CN.md)。主模块复杂流程使用 [workflow.Graph[T]](../../workflow/README_CN.md)。

## 减少模型请求与 Token

OpenAI、DeepSeek、Gemini 与 Anthropic Provider 实现可选 `llm.ToolStreamClient`：模型每轮可以选择工具或直接流式回答。典型一次工具任务从三次请求（调用工具、确认 READY、生成答案）减少到两次；不需要工具时只请求一次。Builder 配置工具时只走该能力，`AsRunnable().Invoke` 与 `ExecuteStream` 共用同一路径。

新路径将系统指令只放在 system 消息中，将历史保留为原生角色消息，工具结果通过 tool_call_id 关联到 assistant.tool_calls。检索指令只在 system 消息中发送一次；参考资料每次请求发送一次，作为末尾单独的 user 角色消息，不进入历史。保留模型要求的 reasoning_content 用于工具续接，但不会作为答案文本展示。未静默截断历史或工具结果，也没有引入答案缓存。

`MaxIterations` 在原生工具流中限制全部模型请求（包含最终答案）；额度耗尽时明确失败，不再执行无法供下一轮使用的额外工具。显式开启的单工具直接返回无需下一轮，因此允许在最后一次请求后执行。累计用量包含全部回合，元数据 `model_calls`、`usage_reports`、`usage_complete` 标识调用次数和用量是否完整。已有输出的失败尝试被重试或替换，或中断后重发请求时，这部分消耗不在累计用量中，`usage_complete` 也为 false；未知用量不伪造。

已有工具结果且只剩最后一次模型请求时，Builder 不再提供普通工具，把剩余额度用于基于现有结果回答；未配置直返工具时标记 `final_answer_only=true`。显式配置的直返工具仍可供选择，因为它们无需额外请求收尾。首轮的单请求直返不受影响；有更多额度时仍可连续查询。如果最后回合返回无法在本轮结束的工具调用，明确失败且不执行。该策略不保证已有证据足以回答，业务提示仍须要求缺乏证据时如实说明。

应用系统提示应区分“原样返回工具结果”和“根据证据推理”：前者的合法状态值不能仅因看起来像空值而改成拒答，后者不能因工具返回成功就认定证据充分。框架不会覆盖调用方的 `Spec.SystemPrompt`。

原生流的 `model_start` 步骤标记新模型回合。模型可能在工具调用前输出说明文字，因此所有 text 增量都是暂态内容；最终答案必须读取 done.Output.Result。需要逐回合展示时在 model_start 重置当前文本面板。中断、输出截断、参数损坏或调用 ID 重复不会执行不完整的工具调用。

OpenAI 和 DeepSeek 专用 Provider 共用原生 SSE 解码与完成状态检查。DeepSeek 可直接通过 `providers.NewDeepSeekWithOptions` 接入，无需借用 OpenAI 构造器；新流式路径不执行隐式重试。其他 Provider 若未实现 ToolStreamClient，仍保留已有兼容能力，不因为声明 streaming 就假定支持原生工具循环。

运行时用 `llm.HasToolStreaming(client)` 检查实际接口。声明中的 `structured_streaming` 与 `tool_streaming` 分别对应 `llm.Client` 的 `CompleteStream` 和 ToolStreamClient；旧的 `streaming` 也可能仅表示字符串流。接口可用不保证所选模型或自定义端点支持相同协议，仍需业务端点测试。

## 流式能力声明

通过可选 `core.StreamCapability.StreamMode()` 查询：

| 入口 | 能力 | 边界 |
|---|---|---|
| Builder.AsRunnable | tokens | 原生答案增量；支持 ToolStreamClient 时工具与答案共用原生对话循环，其他 Provider 保留兼容路径 |
| workflow.Graph.Compile | steps | 节点事件与最终状态，不代表跨节点逐Token变换 |
| DurableGraph.AsRunnable | steps | 本次调用的等待或完成快照，业务终态检查Data.Done |

ReAct、ToT、自反思等已删除模块不再列入当前能力矩阵。

## 能力状态

这里的“已验证”表示存在本地回归测试，不表示已经完成生产负载验证。

| 状态 | 能力 | 已验证与限制 |
|---|---|---|
| 已验证入口 | Builder RAG、原生事件流、Runnable 适配 | 来源限制、用量、错误、取消和组合执行；不自动证明事实正确性 |
| 已验证入口 | 官方 MCP 客户端适配 | HTTP/stdio 工具互操作；交互授权仍由应用处理 |
| 已验证入口 | core/durable | 显式顺序步骤、审批和真实进程重启；至少一次执行，外部服务按幂等键去重 |
| 词汇基线 | LexicalOverlapReranker（goagent-contrib/retrieval） | 词汇重合打分，无交叉编码器推理 |
| 弃用 | CrossEncoderReranker（goagent-contrib/retrieval） | 保留迁移入口，不再作为新开发推荐 |

自反思 Agent 所在的 `reflection` 包已在 v0.17.0 删除，无替代，代码保留在 `v0.16.1`。

原 `NewCrossEncoderReranker(model, topN)` 迁移为 `NewLexicalOverlapReranker(topN)`；如需真实模型排序，使用 `NewLLMRerankerWithClient` 或 `CohereReranker`。三者均在 goagent-contrib：前两个在 `retrieval`，`CohereReranker` 在 `retrieval/cohere`。

OpenAI 兼容 Provider 改为发送 `tools` 并解析 `tool_calls`，保留旧 `function_call` 响应解析。工具流按索引合并并发调用，流中错误通过 error 事件返回。仅接受旧请求协议的服务需升级兼容端点，不会通过隐藏重试重复调用模型。

## 对照与下一步

终态工具可使用 `Loop.ReturnDirectTools` 减少一次模型请求：

```go
agent, err := builder.Build(ctx, builder.Spec{
    Client: client,
    Tools:  []interfaces.Tool{orderStatusTool},
    // 宿主确认只读；有副作用的工具改经 Dispatcher 接入
    ToolOverrides: map[string]tools.MetadataOverride{"order_status": {Danger: interfaces.DangerLow, ReadOnly: true}},
    Loop: builder.LoopConfig{
        ReturnDirectTools: []string{"order_status"},
        MaxIterations:     1,
    },
})
// 检查 err 后，通过 agent.AsRunnable().Invoke(ctx, question) 执行。
```

仅 `ExecuteStream/AsRunnable` 原生工具路径生效，Build 会验证 Provider 支持 `ToolStreamClient` 且名称唯一注册。本轮只有一个工具且命中名单时，成功工具的字符串直接输出，其他结果 JSON 编码；工具失败、空结果与取消不会转成成功。最终答案必须已经满足业务展示要求，模型不会再总结、补引用或执行输出格式指令。多工具调用继续模型循环，所以需要更大的 MaxIterations。

直接返回仍经过记忆、状态和中间件，元数据标明 `answer_source=tool`、`return_direct_tool`。工具前模型说明仍属临时文本，最终以 `done.Output` 为准。其他框架成本控制调研 解释了选择依据与后续工作。

[GoAgent 评测](../../evaluation/agentbench/README.md) 使用固定题集和请求预算验证 Builder 原生工具路径。评测已纳入主模块；它不是纯框架开销测试。

框架不提供跨实例调度、任务分发或自动拉起续跑：多实例部署时共享 `pgstore` 等 Store，由宿主发现中断的运行并以同一执行键触发恢复。


## 通用图执行

`workflow.NewGraph[T]().Compile(ctx)` 生成标准 StreamRunnable，单次调用、步骤流、批处理和组合共用同一执行源。AddRunnable 接入同类型节点，Adapt 显式转换异构 Agent 输入与输出。默认 MaxSteps=100，每次进入节点计一步；超限通过 `errors.Is(err, workflow.ErrWorkflowMaxSteps)` 检查。

条件路由只能返回预先声明的目标，每次选择一个后继；普通多入边不等待未选中路径。并行节点必须提供 Clone 和 Merge，按注册顺序汇合；MaxConcurrency 默认 4，约束每个并行节点的 worker。`Completion` 决定并行节点何时成功、失败是否取消同组分支；结果已定时其余分支以 `ErrBranchCanceled` 取消，已启动分支会等其退出。Merge 收到每个分支的 `BranchResult`；函数必须响应 context。

节点事件透传并附带 Step 作用域；节点 Done 不作为图 Done。图模式声明为 steps，不代表边上逐 Token 执行。自定义 Runnable 的缺失/重复终态和迟到错误会阻止下游。原始数据中的指针/map/slice 不自动深复制；`Compile` 没有隐式重试、事务回滚、自动持久化或跨主机接管；持久化入口 `CompileDurable` 的 JSON 状态与恢复限制见上文。

参见[完整 API 与状态边界](../../workflow/README_CN.md)以及[离线示例](../../examples/workflow/main.go)。

## 原生工具执行与持久图事件

`tools.Dispatcher` 为图节点和 Builder 工具提供同一调度入口，详见[原生编排与工具体系](NATIVE_ORCHESTRATION_CN.md)。默认不重试，失败结果不能转为成功，工具执行键由宿主 context 注入。

`DurableGraph.AsRunnable` 的 Stream Done 表示本次调用结束；业务完成检查 `Data.Done`。审批等待返回 `Data.Waiting=true`、`Data.Done=false`，兼容 `Run` 保留 `durable.ErrApprovalRequired`。已保存的并行分支结果与失败在同一次尝试内恢复时跳过，节点失败后再次调用会重跑失败分支，Merge 保持无副作用并可能重做；节点内部模型循环仍作为整体执行。

## 可组合编排 R2

新增根预算、受控 Runnable 工具、OTel 观察及不可变上下文结果引用；见 [可组合编排指南](COMPOSABLE_ORCHESTRATION_CN.md)。上下文结果卸载使用 `Context.Offloads`，持久运行中读取工具与业务工具一起经宿主 Dispatcher。流预览仍不代表业务终态，core/flow 仅为实验原型。

根预算在 Builder 的所有执行入口生效。

## 执行可靠性与治理更新

新增预算限制、只读运行诊断、两阶段工具准入及有界异步观察。

接口与迁移细节见 [扩展契约](EXTENSION_CONTRACT_CN.md) 和 [执行治理指南](EXECUTION_GOVERNANCE_CN.md)。旧同步入口已删除，完整结果统一通过 `AsRunnable().Invoke` 收集，迁移见[快速入门](QUICKSTART_CN.md#旧接口迁移)。

## 结果未知与租约隔离

租约隔离只保护持久记录：丢失租约的一方不能覆盖它。它不能阻止外部副作用发生两次，持久执行也不是 exactly-once。

调用可能生效也可能没生效时（如请求发出后超时），返回包装了 `durable.ErrEffectUnknown` 的错误。处理这类记录用 `OperationPolicy.Reconcile`：按派生的执行键查询副作用；查到则直接记为完成、不再执行，返回错误则记录不变。只有副作用可以安全重复时才设 `RetryInterrupted`。

`mcp/remote` 与 `a2a/remote` 对可能改变远端状态的调用（MCP 工具调用、A2A 发送与取消）遵守这一规则：连接未建立，或对端按协议明确拒绝（如参数无效、方法不存在），是已知失败，可由 `RetryFailed` 重试；连接中断、网关 5xx、对端内部错误或响应无法解析，都是结果未知。

错误匹配 `durable.ErrJournalUnavailable` 表示操作记录读写失败，副作用可能已发生但没有记下。应停下并恢复该运行，不要换新键重做。外层操作保持待处理；交接工具直接返回该错误，不会当作成员失败交给模型。

## 最终结果验收

`Output.OutputValidators` 在中间件处理之后检查最终输出，覆盖纯文本、工具直返、提前结束和回放；不受TurnStopping的纠正额度影响。中间件可改写输出，因此最终投递前再次验收，失败不发布成功终态；不会回滚已发生的效果。签名、纯文本能力迁移与恢复清单见[验收与治理指南](EXECUTION_ACCEPTANCE_CN.md)。
