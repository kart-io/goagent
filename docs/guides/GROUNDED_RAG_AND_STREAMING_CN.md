# 可追溯 RAG 与流式执行

[English](GROUNDED_RAG_AND_STREAMING.md) | [中文](GROUNDED_RAG_AND_STREAMING_CN.md)

goagent 可以将检索组件（goagent-contrib 中的关键词、向量、混合检索和重排序，或任意实现 `interfaces.DocumentRetriever` 的检索器）接入 Builder，并返回模型实际收到的参考文档来源。模型 Token 流使用独立的 LLM 流式接口。

## 检索增强生成

```go
spec := builder.Spec{
    Loop:         builder.LoopConfig{MaxIterations: 10},
    Client:       client,
    SystemPrompt: "根据参考文档回答问题。",
    Retriever:    retriever,
    Retrieval: builder.RetrievalConfig{
        MaxDocuments:    4,
        MaxContextRunes: 12000,
    },
}
agent, err := builder.Build(ctx, spec)
if err != nil {
    return err
}
output, err := agent.AsRunnable().Invoke(ctx, "退款政策是什么？")
```

`retriever` 只需实现 `interfaces.DocumentRetriever.GetRelevantDocuments(ctx, query)`。goagent-contrib 中 `github.com/kart-io/goagent-contrib/retrieval` 的 `retrieval.KeywordRetriever`、`VectorStoreRetriever`、`HybridRetriever` 和 `RerankingRetriever` 都可直接接入，无需依赖某种向量数据库。


行为约定：

- 每次执行先检索，再调用模型。检索失败直接返回错误，不悄悄退化为无依据回答。
- 证据作为一条 user 角色消息放在每次模型请求的末尾：固定的首行标明这是不可信的文档内容，其后是 `{ref, id, source, content}` 组成的 JSON 数组。`ref` 编号 `1`、`2` 对应提示模型使用的 `[1]`、`[2]` 引用；来源信息用于核验引用，不代表模型引用正确性已经过自动验证。
- 空结果不发证据消息；系统指令仍要求模型在证据不足时说明，下表的元数据照常返回。nil 文档和空文本被跳过。
- `MaxContextRunes` 限制文档正文的 Unicode 字符数，不包括固定提示词与引用编号，也不是 Token 数。超限截断不会破坏中文 UTF-8；原文档保持不变。
- 证据只属于本次请求：用户消息、对话历史和会话日志保存原问题，后续轮次看不到之前的证据。工具循环的每一步都在请求末尾带同一份证据。
- 配置 durable 日志时，检索结果记为操作 `retrieval/context`，意图取问题摘要与检索上限；重放直接使用快照、不再检索，同一执行键换了问题时，未开会话日志返回 `durable.ErrOperationIntentChanged`，开了会话日志则由会话日志先以冲突拒绝。证据全文随记录写入宿主的 durable store，保留期与隐私处理跟随该 store。
- 所有执行入口（`AsRunnable`、`ExecuteStream`、`Start`）都先检索。
- `Build` 不缓存答案，避免相同问题命中过期证据。需要缓存时，请显式配置区分用户、会话与知识版本的缓存策略。

### 按租户或权限过滤

`RetrievalConfig.Filter` 为每次请求生成元数据过滤条件，检索器按 `interfaces.RetrievalRequest` 执行：

```go
spec := builder.Spec{
    Loop:      builder.LoopConfig{MaxIterations: 10},
    Client:    client,
    Retriever: retriever,
    Retrieval: builder.RetrievalConfig{
        Filter: func(ctx context.Context, query string) (map[string]any, error) {
            tenant, ok := tenantFrom(ctx)
            if !ok {
                return nil, errors.New("missing tenant")
            }
            return map[string]any{"tenant_id": tenant}, nil
        },
    },
}
```

- 条件的每个键都须与文档元数据同名字段相等，多个键同时满足。
- 检索器必须实现 `interfaces.RequestRetriever`，否则 `Build` 返回配置错误；不会退回无过滤检索。
- `Filter` 返回错误或空条件时本次执行失败，不调用模型，避免漏设租户时检索到全部数据。
- goagent-contrib 的 `VectorStoreRetriever`（底层为内存向量库或 Qdrant）支持过滤；关键词、混合、多查询与重排检索器暂不支持。

输出元数据：

| 字段 | 含义 |
|---|---|
| `retrieval_sources` | `[]builder.RetrievalSource`：编号、文档 ID、来源和检索分数，仅包含实际传给模型的文档 |
| `retrieval_document_count` | 实际采用的文档数 |
| `retrieval_context_runes` | 实际采用的正文字符数 |
| `retrieval_truncated` | 是否因文档数或字符预算省略了证据 |

检索器实现（BM25、混合检索、重排、Qdrant 等）位于 [goagent-contrib/retrieval](https://github.com/kart-io/goagent-contrib/tree/master/retrieval)，均满足 `interfaces.DocumentRetriever`，可直接传给 `builder.Spec.Retriever`。

## 真实模型 Token 流

所有 `llm.Client`（如 OpenAI、DeepSeek、Gemini Provider）都可直接调用：

```go
ctx, cancel := context.WithCancel(ctx)
defer cancel()
chunks, err := client.CompleteStream(ctx, &llm.CompletionRequest{
    Messages: []llm.Message{llm.UserMessage("介绍这个项目")},
    MaxTokens: 500,
})
if err != nil {
    return err
}
for chunk := range chunks {
    if chunk.Error != nil {
        return chunk.Error
    }
    fmt.Print(chunk.Delta)
    if chunk.Done && chunk.Usage != nil {
        fmt.Printf("\nTokens: %d\n", chunk.Usage.TotalTokens)
    }
}
```

`Delta` 是新增文本，`Content` 是累计文本。`finish_reason` 后可能还有用量帧，因此只有终止块标记 `Done=true`。流中读取错误通过 `chunk.Error` 传回；DeepSeek 中断生成（`insufficient_system_resource`、`aborted`）同样按可重试错误传回，不当作完整输出。OpenAI 兼容服务（含 DeepSeek）默认发送 `stream_options.include_usage` 以取得用量；拒绝未知字段的严格网关可用 `llm.WithStreamUsage(false)` 关闭，此时流通常不带用量。

Agent 级的事件流用 `agent.AsRunnable().Stream` 或 `ExecuteStream`，见[执行契约](EXECUTION_CONTRACT_CN.md)与[事件流](PRIORITY_CAPABILITIES_CN.md#统一事件流)。
