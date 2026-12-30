# remote: MCP Client Tools

[English](README.md) | [中文](README_CN.md)

`remote` adapts sessions of the official MCP Go SDK (`github.com/modelcontextprotocol/go-sdk/mcp`) to goagent tools. Reach for it when an Agent should call tools served by a remote MCP server over HTTP (`StreamableClientTransport`) or stdio (`CommandTransport`). `Tools` returns `interfaces.Tool` values that go straight to the Builder; protocol negotiation, transport, pagination, and cancellation stay in the SDK.

## Usage

```go
session, err := remote.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: "https://mcp.example.com/mcp"})
if err != nil {
    return err
}
defer session.Close() // keep the session open while the tools are in use

mcpTools, err := remote.Tools(ctx, session,
    remote.WithToolName(func(name string) (string, bool) {
        return "docs_" + name, !strings.HasPrefix(name, "admin_") // false skips the tool
    }),
    remote.WithToolErrorsAsRejected(),
    remote.WithDurablePolicy(durable.OperationPolicy{MaxAttempts: 1}),
)
if err != nil {
    return err
}
// remote tools have unknown side effects, so they go through a Dispatcher
registry := tools.NewRegistry()
for _, t := range mcpTools {
    if err := registry.Register(t); err != nil {
        return err
    }
}
d, err := tools.NewDispatcher(registry, tools.DispatchConfig{})
if err != nil {
    return err
}
agent, err := builder.Build(ctx, builder.Spec{Loop: builder.LoopConfig{MaxIterations: 10}, Client: client, Tools: d.Tools()})
```

When a remote tool asks for input and no handler is configured, the call fails with a saveable checkpoint:

```go
var pending *remote.InputRequiredError
if errors.As(err, &pending) {
    // Show pending.Requests to the user, then build responses.
    result, err = pending.Continue(ctx, session, responses)
}
```

## Key API

| Identifier | Description |
|---|---|
| `Connect(ctx, transport)` | Negotiates an MCP session over any SDK `mcp.Transport`; the caller must `Close` it |
| `ConnectWithOptions(ctx, transport, *mcp.ClientOptions)` | Same, with SDK client options such as an `ElicitationHandler` for the old protocol or sampling handlers |
| `Tools(ctx, session, opts...)` | Lists all pages of remote tools and adapts each to `interfaces.Tool` |
| `WithToolName(func)` | Chooses the name exposed to the model; returning false omits the tool |
| `WithToolErrorsAsRejected()` | Returns remote `IsError` results to the model as `tools.Rejected` instead of aborting |
| `WithDurablePolicy(durable.OperationPolicy)` | Declares the journal policy for durable runs (`tools.DurablePolicyProvider`) |
| `WithPrincipalPropagation()` | Explicitly opts in to attaching the full caller Principal (after `WithDelegationRole`) to CallTool `_meta` |
| `WithPrincipalFilter(func)` | Explicitly opts in to attaching a filtered caller Principal to CallTool `_meta`; returning false or a Principal without a subject sends none |
| `ExtractTraceContext(ctx, meta)` | Extracts inbound W3C `traceparent`/`tracestate` from MCP request `_meta` |
| `WithInputHandler(handler, maxRounds)` | Host callback that collects input within the same tool call, up to `maxRounds` (1-64) |
| `WithDurableInput(version)` | In durable runs, pauses on input requests with `durable.Await` and `durable.WaitToken[json.RawMessage]` (declares `ToolMetadata.Interruptible`) |
| `InputRequiredError` | JSON-serializable checkpoint: tool name, arguments, request state, and input requests |
| `InputRequiredError.Continue(ctx, session, responses)` | Sends the continuation; returns a new `*InputRequiredError` if more input is needed |

## Behavior Notes

- A successful call returns the complete `*mcp.CallToolResult` (text, images, structured content) as `ToolOutput.Result`, except `io.modelcontextprotocol/serverInfo` in `_meta`: the whole result is passed to the model, and server information is available from `session.InitializeResult()`. Other `_meta` entries are kept and also reach the model.
- A remote error result (`IsError`) is a Go error by default. Connection and protocol errors are always Go errors.
- The tool list is a snapshot taken by `Tools`; list again after the server changes it.
- Authentication, request limits, and the HTTP client are configured on the SDK transport, not here.
- `Connect` declares form elicitation and disables the SDK's multi-round trip unless options set it, so new-protocol input requests reach this adapter. The adapter never auto-approves or guesses input.
- `Continue` requires one response per pending request, with a matching type; an elicitation response must have action `accept`, `decline`, or `cancel`. Whether a reconnected session may continue is up to the server. On a reconnected session call `Tools` (or `session.ListTools`) first: the SDK builds `Mcp-Param-*` headers from the listed schema, and a server that annotates parameters with `x-mcp-header` rejects a continuation without them.
- With `WithInputHandler`, exhausting `maxRounds`, a handler error, cancellation before the answers are sent, or an explicit remote rejection returns an error that still contains the `*InputRequiredError`. If the answers were sent but the outcome is unknown (dropped connection, remote internal error, cancellation after sending), the error does not contain it: check with the remote side before calling again.
- `WithDurableInput` journals each remote call with `MaxAttempts: 1`, replays completed calls on resume, and accepts the JSON of an `mcp.InputResponseMap` as the resume value. It requires a non-empty version, cannot be combined with `WithDurablePolicy`; when the context cannot wait durably (`durable.CanWait` is false), input requests are handled as described above. One durable operation may `Invoke` such tools directly several times, one after another; each call has its own journal record, so the operation must make its calls in the same order when it is re-entered. After a failed call, the same arguments return the recorded failure without resending, and different arguments make a new call. Concurrent direct calls to one remote tool are refused: wrap each in its own `durable.Do`, or call through a Dispatcher. A propagated Principal is part of the journaled intent: if its roles or other fields change while waiting, that resume is refused and the operation stays waiting; resuming with the original Principal continues it.
- By default, **no** caller Principal is sent to remote MCP servers. Opt in with `WithPrincipalPropagation()` (full Principal) or `WithPrincipalFilter` (filtered copy after `WithDelegationRole`). Because `_meta` is unsigned JSON, servers calling `PrincipalFromMeta` must only trust it when the transport authenticates the caller (for example, mTLS or an authenticated internal gateway). The filter is not saved in `InputRequiredError`: a checkpoint from a filtered tool that is restored from JSON continues without any Principal.
- When ctx carries an active OpenTelemetry SpanContext, outbound calls automatically inject W3C `traceparent`/`tracestate` into `_meta`.
- Invalid option combinations are returned by `Tools` as `errors.KindInvalidConfig` errors.

## See also

- [MCP overview](../README.md)
- [Retrieval, Event Streams, MCP, and Resumable Steps](../../docs/guides/PRIORITY_CAPABILITIES.md)
- [Plugins](../../docs/guides/PLUGIN_SYSTEM_GUIDE.md)
- [Protocol Adapters](../../docs/guides/PROTOCOL_ADAPTERS.md)
