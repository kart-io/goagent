# interfaces 接口定义层

[English](README.md) | [中文](README_CN.md)

`interfaces` 是不依赖其他内部包的基础层，定义跨包共享的接口与数据类型。完整定义见 `go doc -all github.com/kart-io/goagent/interfaces`。

## 接口一览

| 接口 | 用途 | 仓库内的使用 / 实现 |
|---|---|---|
| `Tool` 及可选接口 | 工具执行 | `builder.Spec.Tools`、`tools` 包的全部工具 |
| `DocumentRetriever` | 检索证据 | `builder.Spec.Retriever` |
| `RequestRetriever` | 带 `TopK` 与元数据过滤（租户、权限）的检索 | `builder.Spec.Retriever`；设置 `RetrievalConfig.Filter` 时必须实现 |
| `VectorStore` | 向量检索 | 由 goagent-contrib/retrieval 的向量库适配实现 |

## Tool

```go
type Tool interface {
    Name() string
    Description() string
    Invoke(ctx context.Context, input *ToolInput) (*ToolOutput, error)
    ArgsSchema() string // JSON Schema
}
```

| 可选接口 | 方法 | 含义 |
|---|---|---|
| `ValidatableTool` | `Validate(ctx, *ToolInput) error` | 执行前自定义校验，仅经 Dispatcher 调用时执行 |
| `DescribedTool` | `Descriptor() ToolMetadata` | 以数据声明能力；经 `DescribeTool(tool)` 读取，未实现时为零值 |

`ToolMetadata` 的能力字段包括 `ReturnArgErrors`（参数错误作为结果交还模型改正）、`ConcurrentSafe`（允许同一轮多个调用并发执行）、`EmitsEvents`、`Interruptible`、`IntentVersion` 与 `Timeout`。

包装工具时必须转发内层工具的 `Descriptor()` 及 `ValidatableTool` 等行为接口，否则视为未声明。

```go
type ToolInput struct {
    CallID       string // 宿主分配的稳定子操作 ID，不从模型参数读取
    ExecutionKey string // 宿主执行键，副作用服务据此实现幂等
    Args         map[string]interface{}
    CallerID     string
    TraceID      string
}

type ToolOutput struct {
    Result            interface{}
    Success           bool
    Error             string
    Metadata          map[string]interface{}
    AdditionalContext []string          // Builder 并入该调用的 tool 消息，并打 source:tool-context 污点
    Labels            map[string]string // trust=untrusted 会使本次运行带污点；Dispatcher 设置 trust 与 tool，source 由工具自带
}
```

另有 `ToolCall`（调用记录）。

## 检索

```go
type DocumentRetriever interface {
    GetRelevantDocuments(ctx context.Context, query string) ([]*Document, error)
}

type RequestRetriever interface {
    Retrieve(ctx context.Context, req RetrievalRequest) ([]*Document, error)
}
```

- `RetrievalRequest`：`Query`、`TopK`（0 使用检索器默认值）、`Filter`（每个键须与文档元数据同名字段相等，nil 表示不过滤）。实现无法执行过滤条件时必须返回错误，不得返回未过滤的结果。

- `Document`：`ID`、`PageContent`、`Metadata`、`Embedding`、`Score`，方法 `Clone`（复制 `Metadata` 内嵌套的 map 与切片，指针与结构体仍共享）、`GetMetadata`、`SetMetadata`、`String`。
- `RetrievalSource`：`Reference`、`ID`、`Source`、`Score`，标识实际送入模型的资料，不代表已核验引用。

## 其他类型

- `TokenUsage`：`PromptTokens`、`CompletionTokens`、`TotalTokens`、`CachedTokens`、`ReasoningTokens`、`ToolUsePromptTokens`，方法 `Add`、`IsEmpty`。`llm.CompletionResponse.Usage` 与 Builder 的 `AgentOutput.TokenUsage` 使用此类型。

## 常量

本包不定义字符串常量。消息角色 `RoleSystem`、`RoleUser`、`RoleAssistant` 及字段名、状态值、HTTP 相关常量统一在 [constants](../constants/README.md) 包。

## 代码结构

```text
interfaces/
├── doc.go               # 包文档
├── tool.go              # Tool 及可选接口、ToolInput/ToolOutput/ToolCall
├── store.go             # VectorStore、Document
├── retrieval.go         # DocumentRetriever、RequestRetriever、RetrievalRequest
├── retrieval_source.go  # RetrievalSource
└── token.go             # TokenUsage
```

## 相关包

- [core](../core/README_CN.md) - 执行契约与状态
- [builder](../builder/README_CN.md) - Agent 构建器
- [memory](../memory/) - 记忆实现
- [tools](../tools/README_CN.md) - 工具系统
