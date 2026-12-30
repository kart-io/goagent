# 工具上下文：结果卸载与历史压缩

[English](CONTEXT_POLICY.md) | [中文](CONTEXT_POLICY_CN.md)

上下文治理只有一种机制：PreStep 钩子在每次模型请求前改写对话，改写后的对话成为之后的历史；持久运行中每步的结果记入日志，恢复时回放。结果卸载（`contextpolicy.Offload`）与历史压缩（`contextpolicy.Compaction`）都是 PreStep 组件。要求原生工具流：配置工具并使用 `llm.ToolStreamClient`。

## 大结果卸载

```go
offload, err := contextpolicy.NewOffload(contextpolicy.OffloadConfig{
    Store:                contextpolicy.NewMemoryStore(), // 持久运行用 contextpolicy.NewDurableResultStore(store)
    MaxToolResultRunes:   8000,
    KeepRecentToolRounds: 2,
    ReadPageRunes:        1024,
    ExcludeTools:         []string{"payment_receipt"},
})
agent, err := builder.Build(ctx, builder.Spec{
    Client: client,
    Tools:  []interfaces.Tool{searchTool, offload}, // 读取工具即 offload 本身；持久运行与其他工具一起经 Dispatcher
    // 宿主确认只读；有副作用的工具改经 Dispatcher 接入
    ToolOverrides: map[string]tools.MetadataOverride{searchTool.Name(): {Danger: interfaces.DangerLow, ReadOnly: true, UntrustedOutput: true}, "read_context_result": {Danger: interfaces.DangerLow, ReadOnly: true, UntrustedOutput: true}},
    Loop: builder.LoopConfig{
        MaxIterations: 12,
    },
    Context: builder.ContextConfig{
        Offloads: []*contextpolicy.Offload{offload},
    },
})
```

每次模型请求前，保留最近 `KeepRecentToolRounds` 个完整工具回合（一轮多个工具视为同一回合），更早且超过 `MaxToolResultRunes` 的工具正文写入 `Store`，在对话中换成引用：

```json
{"context_result":"r1","runes":12000,"read_tool":"read_context_result","stored":{"key":"…","sha256":"…"}}
```

assistant 的工具调用、reasoning_content、结果角色和 tool_call_id 保持不变。模型以 `read_context_result` 的 `key`（`context_result` 的值）和可选 `offset` 分页读取原文；offset 按 Unicode 字符计数，每页至多 `ReadPageRunes` 个字符，`ReadPageRunes` 为 0 时一次返回从 `offset` 到末尾的全部内容。返回 `text`、`next_offset` 和 `done`。别名在结果作用域内递增编号（`r1`、`r2`…），避免模型抄写长哈希出错；压缩删掉引用后，其编号在引用表仍保留期间不会分配给别的结果，同一结果作用域上的新实例则从摘要、assistant 正文与旧读取调用中提到的最大编号之后继续；键不存在时返回 `{"error":"unknown context_result key","valid_keys":[...]}`，`offset` 非法时返回 `{"error":"invalid offset","min_offset":0,"max_offset":<原文字符数>}`，都不中止执行。读取工具本身与排除名单中的工具不卸载。

最后一次模型请求（`Step.Final`）不再提供工具，模型无法读取，因此把引用全部还原为原文；不承诺最终请求的上下文变小，需要时在此前用工具提取业务字段或增加预算。`LoopConfig.ReturnDirectTools` 返回完整工具原文。

### 实例、作用域与恢复

- 一个 `Offload` 供多次执行并发共享，引用表按结果作用域区分；同一 Agent 只能装一个，读取工具须恰好注册一次（Build 时校验）。
- 作用域：宿主经 `contextpolicy.WithResultScope` 提供时由宿主在运行不再恢复后调用 `offload.Release`；否则持久执行使用执行键（同样由宿主释放），非持久执行使用临时作用域，执行结束（成功或失败）时释放，已成功的执行释放失败时只记警告日志、仍返回答案；嵌套 Agent 不沿用外层的临时作用域。
- 引用由消息的 `llm.KindContextResult` 识别，不看正文。
- 引用只在本轮内使用：轮次结束时，会话日志与 Followup 续接的对话中的引用换回本轮记下的原文，下一轮按需重新外置，因此会话日志会随轮次记录原文。被 `MaxFinalRestoreTokens` 截断的结果保持截断；在 Offload 之前被其他 PreStep 改过正文的结果不换回，保留引用。
- 证据已释放或墓碑已回收时不中止执行：读取返回 `{"error":"context_result released","message":...}`，最后一次请求以说明文字代替原文；摘要不符、越权等其他存储错误照常返回。
- 证据先写入存储再发出引用；存储从不覆盖已有证据；压缩后轮次重新计数、服务商又复用工具调用 ID 时，新结果另存一份，读回时核对摘要。
- 持久运行要求持久的结果存储与稳定的执行键。恢复时 PreStep 的结果被回放、不重新计算，Builder 用回放的对话重建引用表，读取不受影响。
- `Offload.Identity()` 由 ID、Version、Namespace 与各项限制计算，作为 PreStep 的 `Version` 进入日志：改了配置再恢复旧运行，在请求模型前以 `intent changed` 失败。`Namespace` 须标识真实的存储后端，切换后端时修改它。
- `offload.Stats()["offloaded_results"]` 是实例累计的卸载数。

持久结果存储的释放、墓碑与 `PruneReleased` 见 [可组合编排指南](COMPOSABLE_ORCHESTRATION_CN.md#上下文结果卸载)。

## 历史压缩

```go
sessions := session.NewMemoryStore()
compaction, err := contextpolicy.NewCompaction(contextpolicy.CompactionConfig{
    MaxTokens:  100000,        // 估算长度超过时压缩
    KeepTokens: 25000,         // 原样保留的最近消息，默认 MaxTokens/4
    Model:      summaryClient, // nil 时不请求模型，只省略旧消息并说明省略了什么
})
recall, err := contextpolicy.NewRecallTool(sessions)
agent, err := builder.Build(ctx, builder.Spec{
    Loop:       builder.LoopConfig{MaxIterations: 10},
    Client:     client,
    Tools:      []interfaces.Tool{searchTool, recall},
    // 宿主确认只读；有副作用的工具改经 Dispatcher 接入
    ToolOverrides: map[string]tools.MetadataOverride{searchTool.Name(): {Danger: interfaces.DangerLow, ReadOnly: true, UntrustedOutput: true}, "recall_history": {Danger: interfaces.DangerLow, ReadOnly: true, UntrustedOutput: true}},
    Compaction: compaction,
    Context: builder.ContextConfig{
        SessionLog: sessions,
    },
})
```

- 对话估算长度超过 `MaxTokens` 时，system 之后、最近约 `KeepTokens` 之前的消息换成一条 `llm.KindSummary` 的用户消息，正文以 `[此前对话的摘要]` 开头；摘要按 Kind 识别，用户文本带同样前缀不会被当作摘要。保留区从非 tool 消息开始，不拆开工具调用与结果；本步新收到的输入，以及模型还没读过的工具结果（之后只跟着用户消息，例如工具执行期间的 Steer）连同发起它们的调用总是保留；被压缩区间中第一条与最近的用户原话在 `KeepTokens/2` 内原样保留（`Keep` 可替换）。
- 再次压缩时旧摘要与新消息一起交给摘要模型，旧摘要不截断；`Annotate` 返回的附注附在摘要后，不交给摘要模型。
- 摘要遇到可重试错误时重试一次；因输出长度截断或被内容策略拦截的摘要按失败处理；仍失败时退化为省略说明，说明里只写错误类别、不写供应方错误原文，旧摘要原样接在后面；取消、根预算耗尽与预算账本读写失败时返回错误。摘要请求计入根预算。
- 请求因超出上下文失败时，只保留最近一次交互强制压缩一次后重试。
- `Estimate` 默认按 UTF-8 字节数的三分之一估算 token，对英文偏保守。
- `Compaction.Identity()` 由 ID、Version 与各项限制计算，作为 PreStep 的 `Version` 进入持久日志；`Keep`、`Annotate` 的行为改变时修改 `Version`。

压缩后的对话由会话日志记为带 `Surface` 的 `history/rewrite`：原文仍在日志中，`session/rewind` 撤销摘要，持久运行恢复时回放摘要、不再请求模型。`recall_history` 取回本会话被改写掉的原始消息，助手消息附带工具调用的名称与参数（`tool_calls`）：`query` 按子串过滤正文与工具调用，`before` 用上次结果的 `next_before` 向前翻页，`limit` 默认 20、最大 100；会话 ID 取自请求上下文，读不到其他会话与已撤销的区间。

## 自定义改写

其他改写直接写成 PreStep：

```go
agent, err := builder.Build(ctx, builder.Spec{
    Loop:   builder.LoopConfig{MaxIterations: 10},
    Client: client,
    Hooks: builder.HooksConfig{
        PreStep: []builder.HookRule[builder.PreStepHook]{
            {
                Spec: tools.HookSpec{Name: "glossary", Version: version + "/" + hash},
                Hook: func(ctx context.Context, step *builder.Step) (builder.PreStepResult, error) {
                    step.Messages = withGlossary(step.Messages) // 改写后的消息成为之后的历史；须幂等
                    return builder.PreStepResult{}, nil
                },
            },
        },
    },
})
```

全部 PreStep 的 `Name@Version` 构成持久意图；把钩子的配置写进 `Version`，改变后旧的持久日志不被复用。钩子可以改写任意消息，须自行保持工具调用与结果的配对，并且不改动带 `ProviderState` 的消息（原生签名会失效）。

## 迁移

| 旧 | 新 |
|---|---|
| `WithContextPolicy(ContextPolicy{MaxToolResultRunes, …})` | `ContextConfig.Offloads`（`[]*contextpolicy.Offload{offload}`），并把 `offload` 注册为工具；`ExcludeTools` 等字段移到 `OffloadConfig` |
| `ContextPolicy.HistorySummary` | `Spec.Compaction`（`contextpolicy.NewCompaction(...)`） |
| `WithContextPolicies(factories...)` + `WithPolicyToolAdapter` | Offload：`ContextConfig.Offloads`，读取工具与业务工具一起经 Dispatcher；自定义策略：`HooksConfig.PreStep` |
| `contextpolicy.Policy`、`Descriptor`、`Turn`、`Factory` | 删除；`Descriptor.ConfigHash` 的作用由 PreStep 的 `Version` 承担 |
| 元数据 `context_offloaded_results`、`policy.<id>.*`、`summary_calls` | 删除；用 `offload.Stats()` |

用旧版本记录的持久运行在升级前须结束：模型请求的意图不再包含策略描述符，Offload 的引用格式也已改变。
