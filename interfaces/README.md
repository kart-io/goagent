# interfaces: Interface Definition Layer

[English](README.md) | [中文](README_CN.md)

`interfaces` is a base layer that depends on no other internal package and defines the interfaces and data types shared across packages. For the full definitions see `go doc -all github.com/kart-io/goagent/interfaces`.

## Interfaces at a Glance

| Interface | Purpose | Use / implementation in this repository |
|---|---|---|
| `Tool` and optional interfaces | Tool execution | `builder.Spec.Tools`, all tools in the `tools` package |
| `DocumentRetriever` | Evidence retrieval | `builder.Spec.Retriever` |
| `RequestRetriever` | Retrieval with `TopK` and a metadata filter (tenant, permissions) | `builder.Spec.Retriever`; required when `RetrievalConfig.Filter` is set |
| `VectorStore` | Vector search | Implemented by the vector store adapters in goagent-contrib/retrieval |

## Tool

```go
type Tool interface {
    Name() string
    Description() string
    Invoke(ctx context.Context, input *ToolInput) (*ToolOutput, error)
    ArgsSchema() string // JSON Schema
}
```

| Optional interface | Method | Meaning |
|---|---|---|
| `ValidatableTool` | `Validate(ctx, *ToolInput) error` | Custom validation before execution; runs only when the call goes through the Dispatcher |
| `DescribedTool` | `Descriptor() ToolMetadata` | Declares capabilities as data; read with `DescribeTool(tool)`, zero value when not implemented |

Capability fields of `ToolMetadata` include `ReturnArgErrors` (argument errors are returned to the model as results so it can correct them), `ConcurrentSafe` (multiple calls in the same turn may run concurrently), `EmitsEvents`, `Interruptible`, `IntentVersion` and `Timeout`.

A wrapping tool must forward the wrapped tool's `Descriptor()` and any behavioral interface such as `ValidatableTool`; otherwise they are treated as not declared.

```go
type ToolInput struct {
    CallID       string // stable child operation ID assigned by the host, never read from model arguments
    ExecutionKey string // host execution key; side-effecting services implement idempotency with it
    Args         map[string]interface{}
    CallerID     string
    TraceID      string
}

type ToolOutput struct {
    Result            interface{}
    Success           bool
    Error             string
    Metadata          map[string]interface{}
    AdditionalContext []string          // appended by Builder to this call's tool message; taints with source:tool-context
    Labels            map[string]string // trust=untrusted taints the run; the Dispatcher sets trust and tool, source comes from the tool
}
```

There is also `ToolCall` (a call record).

## Retrieval

```go
type DocumentRetriever interface {
    GetRelevantDocuments(ctx context.Context, query string) ([]*Document, error)
}

type RequestRetriever interface {
    Retrieve(ctx context.Context, req RetrievalRequest) ([]*Document, error)
}
```

- `RetrievalRequest`: `Query`, `TopK` (0 uses the retriever's default), `Filter` (every key must equal the document metadata field of the same name; nil means no filter). An implementation that cannot apply a filter must return an error rather than unfiltered results.

- `Document`: `ID`, `PageContent`, `Metadata`, `Embedding`, `Score`; methods `Clone` (copies maps and slices nested in `Metadata`; pointers and structs stay shared), `GetMetadata`, `SetMetadata`, `String`.
- `RetrievalSource`: `Reference`, `ID`, `Source`, `Score`; identifies the material actually sent to the model, not a verified citation.

## Other Types

- `TokenUsage`: `PromptTokens`, `CompletionTokens`, `TotalTokens`, `CachedTokens`, `ReasoningTokens`, `ToolUsePromptTokens`; methods `Add`, `IsEmpty`. Used by `llm.CompletionResponse.Usage` and the Builder's `AgentOutput.TokenUsage`.

## Constants

This package defines no string constants. The message roles `RoleSystem`, `RoleUser`, `RoleAssistant`, and the constants for field names, status values and HTTP, live in the [constants](../constants/README.md) package.

## Code Structure

```text
interfaces/
├── doc.go               # package documentation
├── tool.go              # Tool and optional interfaces, ToolInput/ToolOutput/ToolCall
├── store.go             # VectorStore, Document
├── retrieval.go         # DocumentRetriever, RequestRetriever, RetrievalRequest
├── retrieval_source.go  # RetrievalSource
└── token.go             # TokenUsage
```

## Related Packages

- [core](../core/) - execution contract and state
- [builder](../builder/) - Agent builder
- [memory](../memory/) - memory implementations
- [tools](../tools/) - tool system
