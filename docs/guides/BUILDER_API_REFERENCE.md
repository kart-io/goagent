# GoAgent Builder API Reference

[English](BUILDER_API_REFERENCE.md) | [中文](BUILDER_API_REFERENCE_CN.md)

Quick reference for the `builder` package's declarative `Spec` and its config groups, and `ConfigurableAgent` methods, grouped by purpose. `go doc github.com/kart-io/goagent/builder` is authoritative for signatures; for design notes see the [builder README](../../builder/README.md), and to get started see the [Quickstart](QUICKSTART.md).

## Creation

| Function / Type | Description |
|---|---|
| `Build(ctx context.Context, spec Spec) (*ConfigurableAgent, error)` | The single declarative constructor; validates the complete `Spec` at once and rejects nil or canceled contexts; see [Host Integration](HOST_INTEGRATION.md) |
| `Spec` | Declarative specification struct: `Client` (required), `SystemPrompt`, `Tools`, `Dispatcher`, `State`, `Middleware`, `Retriever`, `Retrieval`, `Compaction`, `Images`, `ErrorHandler`, `InputSerializer`, `Metadata`, and the groups `Identity` (`IdentityConfig`), `Loop` (`LoopConfig`), `Model` (`ModelConfig`), `Context` (`ContextConfig`), `Hooks` (`HooksConfig`), `Output` (`OutputConfig`) |

State is kept in process only; `Build` neither loads nor saves state. For session persistence set `Context.SessionLog` and `Identity.DurableScope`; `Context.SessionState: true` additionally restores the state from the session log.

## Basic Configuration

| Field (`Spec` path) | Default | Description |
|---|---|---|
| `Spec.SystemPrompt` (`string`) | empty | System prompt |
| `Spec.Tools` (`[]interfaces.Tool`) | none | Tools offered to the model (mutually exclusive with `Spec.Dispatcher`); nil tools, blank names, and duplicate names are rejected |
| `Spec.Dispatcher` (`*tools.Dispatcher`) | none | Unified tool dispatcher (mutually exclusive with `Spec.Tools`) |
| `Loop.MaxIterations` (`int`) | 0 (unlimited) | Upper bound on model requests, including the final answer; 0 means unlimited, negative values are rejected. Running out returns `*builder.LoopExhaustedError` (`errors.KindRateLimited`) |
| `Loop.Unbounded` (`bool`) | false | Must be true for an agent with tools to run a turn with no limit: `MaxIterations` and `Timeout` are 0 and the context has neither a deadline nor a budget with a limit (`Controller.Bounded`). Otherwise the turn fails with `errors.KindInvalidConfig` |
| `Loop.Timeout` (`time.Duration`) | 0 (unlimited) | Timeout per execution (concurrent calls on a busy instance fail fast with `errors.KindConflict` instead of queueing) |
| `Model.MaxTokens` (`int`) | unset, uses client config | Maximum model output tokens; negative values are rejected |
| `Model.Temperature` (`float64`) + `Model.TemperatureSet` (`bool`) | unset, uses client config | Sampling temperature; set `TemperatureSet: true` to send explicitly (supports `0`); the Spec value takes precedence over the client config; values outside [0, 2] are rejected |
| `Output.OutputFormat` (`OutputFormat`) | `OutputFormatDefault` | Appends format instructions after the system prompt: `OutputFormatPlainText`, `OutputFormatMarkdown`, `OutputFormatJSON`; other values are rejected |
| `Output.CustomOutputPrompt` (`string`) | none | Custom format instructions (takes effect when `OutputFormat == OutputFormatCustom`, and must then be non-empty) |
| `Spec.InputSerializer` (`InputSerializer`) | `DefaultInputSerializer` | Converts arbitrary input into prompt text |
| `Identity.Verbose` (`bool`) | false | Adds logging and timing middleware |

## Native Tool Streaming

The following fields apply only to native tool streaming: the client implements `llm.ToolStreamClient` (OpenAI, DeepSeek, Gemini, Anthropic providers), tools are configured, and execution goes through `AsRunnable`, `ExecuteStream`, or `Start`.

| Field / Helper | Description |
|---|---|
| `Loop.ParallelToolCalls` (`int`) | Concurrency limit for tool calls within one round; default 0 means sequential; negative values are rejected. Calls run concurrently only when every tool declares `ToolMetadata.ConcurrentSafe` as confirmed by the host (`DispatchConfig.MetadataOverrides` or `Spec.ToolOverrides`) |
| `Loop.ReturnDirectTools` (`[]string`) | A single terminal tool's result is used directly as the answer, skipping the summarization request; the tool name must be registered uniquely |
| `Loop.EmptyAnswerRetries` (`int`) | Number of re-asks when the model returns an empty answer; default 0, negative values are rejected, and each re-ask consumes one iteration |
| `Context.Offloads` (`[]*contextpolicy.Offload`) | Replaces oversized tool results with references read back page by page through a read tool; `offload` must also be registered as a tool, see [Context Governance](CONTEXT_POLICY.md) |
| `Hooks.PreStep` (`[]HookRule[PreStepHook]`) | Rewrites `Step.Messages` before each model request, ends the run successfully with `PreStepResult{Halt: true}`, or fails it with `PreStepResult{Stop: reason}` (`*builder.LoopExhaustedError`, `errors.KindRejected`); after any PreStep's `Name@Version` changes, resuming an old durable run fails with `intent changed` |
| `Hooks.ToolFilters` (`[]HookRule[ToolFilterHook]`) | Narrows the tools offered to the model before each request; durable runs replay the journaled selection |
| `Hooks.RequestHooks` (`[]HookRule[RequestHook]`) | Replaces `ModelRequest.Client` or modifies `Request` parameters before sending |
| `Hooks.RequestErrorHooks` (`[]HookRule[RequestErrorHook]`) | Decides on a model request failure whether to retry, replace messages, or replace the client |
| `Loop.MaxRequestRecoveries` (`int`) | Per-step recovery limit for `RequestErrorHooks` (default 0: no recovery) |
| `RetryTransient(retries, backoff)` | Helper `RequestErrorHook`: retries unchanged the failures that `llm.ClassifyError` classifies as transient (429, 5xx, connection errors); does not retry once text has been emitted |
| `Hooks.ResponseHooks` (`[]HookRule[ResponseHook]`) | Inspects a read-only copy of each model response before its tool calls run or the answer is accepted; returning an error aborts the run, and the rejected response does not enter history, the session log, or the model cache |
| `Hooks.TurnStopping` (`[]HookRule[TurnStoppingHook]`) | When the model gives its final reply, a non-empty returned string is sent as a user message to continue the run |
| `Context.PromptSections` (`[]PromptSection`) | Computed once at the start of each turn and placed in system, keeping the prompt cache prefix stable |
| `Context.PromptContexts` (`[]PromptContext`) | Recomputed every step and attached as one user message at the end of the current request; not added to history |
| `Context.SessionLog` (`session.Store`) | Writes the session to the [core/session](../../core/session/README.md) event log; model history is derived from the log. Opening a session whose log has turns but no `session/schema` event, or a different version, returns `session.ErrSessionSchema`; use a new session ID or clear the old log |
| `Model.TokenEstimator` (`TokenEstimator`) | Request token estimation when the root budget enables a token limit |
| `Identity.DurableScope` (`string`) | Required for durable execution: a stable name for each logical call within the same durable node |

In durable runs, PreStep, TurnStopping, prompt sections, and contexts are logged per step and replayed on recovery; RequestError's unchanged retries happen within the same turn record, while decisions to replace messages or the client end with an error. Response hooks are re-run on the replayed response when a durable run resumes, so they must be deterministic and side-effect free.

```go
offload, err := contextpolicy.NewOffload(contextpolicy.OffloadConfig{
    Store:              contextpolicy.NewMemoryStore(),
    MaxToolResultRunes: 8000,
})
if err != nil {
    return nil, err
}
return builder.Build(ctx, builder.Spec{
    Client:       client,
    SystemPrompt: "You are a customer support assistant",
    Tools:        []interfaces.Tool{searchTool, offload}, // offload is itself a read tool and must be registered too
    // host confirms read-only; tools with side effects go through a Dispatcher
    ToolOverrides: map[string]tools.MetadataOverride{searchTool.Name(): {Danger: interfaces.DangerLow, ReadOnly: true, UntrustedOutput: true}, "read_context_result": {Danger: interfaces.DangerLow, ReadOnly: true, UntrustedOutput: true}},
    Loop: builder.LoopConfig{
        MaxIterations:        12,
        ParallelToolCalls:    4,
        MaxRequestRecoveries: 3,
    },
    Context: builder.ContextConfig{
        Offloads:   []*contextpolicy.Offload{offload},
        SessionLog: session.NewMemoryStore(),
        PromptSections: []builder.PromptSection{{
            Name: "rules",
            Text: func(builder.PromptScope) string { return "Only answer questions about orders." },
        }},
    },
    Hooks: builder.HooksConfig{
        RequestHooks: []builder.HookRule[builder.RequestHook]{{
            Spec: tools.HookSpec{Name: "temperature"},
            Hook: func(ctx context.Context, req *builder.ModelRequest) error {
                req.Request.Temperature = 0.2
                return nil
            },
        }},
        RequestErrorHooks: []builder.HookRule[builder.RequestErrorHook]{{
            Spec: tools.HookSpec{Name: "retry-transient"},
            Hook: builder.RetryTransient(3, func(retry int) time.Duration {
                return time.Duration(retry) * 200 * time.Millisecond
            }),
        }},
        TurnStopping: []builder.HookRule[builder.TurnStoppingHook]{{
            Spec: tools.HookSpec{Name: "require-answer"},
            Hook: func(ctx context.Context, s *builder.Stopping) (string, error) {
                if s.Answer == "" && s.Continued == 0 {
                    return "Please give your final answer.", nil
                }
                return "", nil
            },
        }},
    },
})
```

When the loop ends without an answer, the error is a `*builder.LoopExhaustedError`. `Attempts` lists every tool call the model requested, in order, with its round, tool name, arguments (JSON with sorted keys, cut to 200 characters) and an error kind (`errors.Kind`, empty on success); hand it to a person or another agent instead of reading the run journal. `Error()` never contains arguments, which may hold user data.

```go
_, err := agent.AsRunnable().Invoke(ctx, input)
var ex *builder.LoopExhaustedError
if errors.As(err, &ex) {
    // ex.Code is errors.KindRateLimited when MaxIterations ran out, or errors.KindRejected when a PreStep hook (ex.Hook) returned Stop.
    for _, a := range ex.Attempts {
        log.Printf("round %d %s %s -> %q", a.Round, a.Tool, a.Args, a.Code)
    }
}
```

## Retrieval, Memory, and State

| Field (`Spec` path) | Default | Description |
|---|---|---|
| `Spec.Retriever` (`interfaces.DocumentRetriever`) + `Spec.Retrieval` (`RetrievalConfig`) | 4 documents, 12000 characters | Retrieves evidence on every request and writes sources to the output metadata `retrieval_sources`; `RetrievalConfig.Filter` builds metadata filter conditions per request and requires the retriever to implement `interfaces.RequestRetriever` |
| `Context.SessionLog` (`session.Store`) | none | Multi-turn history comes from the session log; without it each call has no history |
| `Spec.Compaction` (`*contextpolicy.Compaction`) | none | Compresses earlier messages when the conversation exceeds the threshold |
| `Context.LongTermMemory` (`interfaces.LongTermMemory`) | none | Cross-session long-term memory: recalls each turn and registers an extraction task at turn end; if registration failed or the process exited before it, the next turn registers the missing turns again under the same keys before starting (unregistered turns ended within 24 hours, at most the latest 16 at a time, oldest first; a failure is logged as a warning and left to the following turn), so a backend's `EnqueueTurn` must be idempotent by `Key`; requires `Context.SessionLog` and a backend namespace binding (such as `memory.WithNamespace` for `*memory.Memory`) in the request context; Request hooks must not rewrite the recall message |
| `Context.TrustedSources` (`[]ContextSource`) | none (every source taints) | Context sources whose non-empty content does not taint the run: `ContextSourceRetrieval`, `ContextSourceMemory`, `ContextSourceToolContext`; `Build` rejects unknown values. See [Untrusted Output and Taint](EXECUTION_GOVERNANCE.md#untrusted-output-and-taint) |
| `Model.ModelCache` (`*builder.ModelCache`) | none | Model call cache keyed by the full request; `Scope` declares a trusted isolation identity (defaults to the long-term memory namespace when long-term memory is configured); `Erase` is `EraseOff` / `EraseAuto` (default) / `EraseRequired`; with tag-based deletion `TagKey` must be at least 32 bytes; `Build` validates the config, see the [Caching Guide](CACHING_GUIDE.md#model-call-caching) |
| `Identity.SessionID` (`string`) | `session-<UUID>` | Default session ID for the session log; `tools.WithSessionID` in the request context takes precedence |
| `Spec.State` (`*state.UnifiedState`) | `state.NewUnifiedState(state.GoalAnchor{})` | Initial state; its mechanical plane is bound to the context of every execution, see [core/state](../../core/state/README.md) |

Multi-step tasks that must resume after a process restart use `core/durable` and `workflow`; see [Native Orchestration](NATIVE_ORCHESTRATION.md).

## User Messages with Images

Pass a `builder.UserInput` (or a pointer to it) as the input of `ExecuteStream` to attach images to the user message; any other input type still goes through the configured `InputSerializer`.

```go
agent, err := builder.Build(ctx, builder.Spec{
    Loop:   builder.LoopConfig{MaxIterations: 10},
    Client: client,
    Images: &builder.ImageConfig{
        Resolve: resolve,
        Policy:  builder.ImagePolicy{Identity: "images/v1", KeepRecentTurns: 3},
    },
    Context: builder.ContextConfig{SessionLog: sessions},
})
events, err := agent.ExecuteStream(ctx, builder.UserInput{
    Text:   "What is in this picture?",
    Images: []llm.ImagePart{{Ref: "image:42", MIME: "image/png", SHA256: sum}},
})
```

- **References, not URLs.** The history, the session log (including `TurnStart.Images`), the durable intent, and the messages seen by `PreStep` and Request hooks keep the `llm.ImagePart` as given, normally with `Ref` set and an empty `URL`. Turn identity is the pair (`Text`, `Images`).
- **Resolution.** `Spec.Images` (`&builder.ImageConfig{Resolve, Policy}`) registers `ImageResolver func(ctx, ImageRequest) (url string, err error)`. It runs only while the outgoing model request is built, right before every real request, and fills `URL` (an https address or a `data:` URI) for that request only. It is not called while a recorded turn replays, and a model call cache hit does not call it again. A nil resolver or a negative policy limit fails `Build` with `errors.KindInvalidConfig`.
- **`ImageRequest`.** `Part` is the image as recorded; `TurnAge` counts session turns back from the current one (0 is the current turn's input, 1 the previous turn's, and so on). Turns are the `turn/start` entries of the session log; steering, corrections, continuations, memory recall, and summaries do not start a turn.
- **Errors.** Returning `builder.ErrImageUnavailable` (possibly wrapped) means the reference can never be resolved, for example the image was deleted or no longer matches its digest; the image becomes a placeholder and the request goes on. Any other error is treated as transient: the request fails and goes through the RequestError hooks like a provider error.
- **Without a resolver.** An image without a URL, or an empty image part, fails the run with `errors.KindInvalidInput` before the session log is written; this covers a part with neither `Ref` nor `URL`, and a part with only a `Ref` when no resolver is configured. A resolver that returns an empty URL fails the request with `errors.KindInternal`. Providers also refuse a part with `Ref` set and `URL` empty.

`ImagePolicy` fields:

| Field | Description |
|---|---|
| `Identity` | Identifies the resolver and policy configuration (for example a version and encoding settings). It enters the model call cache key, so cached turns are not shared across configurations; it is not part of the durable intent |
| `KeepRecentTurns` | Attach images only from user turns whose `TurnAge` is at most this value; older images become placeholders. 0 attaches all |
| `MaxImagesPerRequest` | Cap on attached images per request, keeping the newest; 0 means no limit |
| `Placeholder` | `func(p llm.ImagePart, reason string) string` renders the text appended to the message in place of a degraded image; `reason` is `不可用` (`ErrImageUnavailable`) or `不在当前上下文中` (outside `KeepRecentTurns` or `MaxImagesPerRequest`). When nil, the text is `[图片 <ref>：<reason>]` |

**Compaction.** `contextpolicy.CompactionConfig.ImageTokens` is the estimated token count of one attached image, added on top of `Estimate` for every image of a message; 0 means `constants.DefaultImageTokens` (1500). In the transcript given to the summary model, each image is appended after the message text as `[图片 <ref>]` (`[图片]` when it has no ref), and the summary request carries no images.

**Management adapter.** The native management adapter (`management/adapters`) keeps a JSON string task input as plain text. A task input that is a JSON object with an `images` key is decoded strictly into a `builder.UserInput`:

```json
{"text": "What is in this picture?", "images": [{"ref": "image:42", "mime": "image/png", "sha256": "..."}]}
```

`images` must be an array and every entry needs a non-empty `ref`; `mime` and `sha256` are optional. A `url` inside an image entry, or any unknown key, is rejected with `errors.KindInvalidInput`, so outgoing addresses come only from the host's resolver. An object without an exact lowercase `images` key is not treated as a `UserInput`; like any other JSON input it keeps its previous behavior and is rendered as a value.

Provider support:

| Provider | Images |
|---|---|
| `OpenAIProvider` | Declares `CapabilityVision`. Accepts http(s) URLs and base64 `data:` URIs of png, jpeg, webp or gif; a `data:` URI is decoded and re-encoded in standard form. Any other type, broken base64 or URL scheme returns `KindInvalidInput` before the request is sent |
| MiniMax | Declares `CapabilityVision`; image URLs are forwarded without a type check. A request with images sends `max_completion_tokens` (the only limit the vision endpoint reads) instead of `max_tokens` |
| Kimi, SiliconFlow, Ollama presets | Do not declare vision; image URLs are forwarded without a type check, and whether they are accepted depends on the model |
| Anthropic | Does not declare vision; images are accepted in `user` messages only. Accepts http(s) URLs and base64 `data:` URIs of jpeg, png, gif or webp; base64 is decoded and re-encoded in standard form |
| Native Gemini | Does not declare vision; images are accepted in `user` messages only. Accepts http(s) and `gs://` URLs and base64 `data:` URIs of png, jpeg, webp, heic or heif; gif is rejected. A URL takes its type from `ImagePart.MIME`, or from the file extension (.png, .jpg/.jpeg, .webp, .heic, .heif) when that is empty; a URL with neither is rejected |
| DeepSeek | Rejected |

Every provider rejects an image without a URL (for example, a `Ref` the resolver did not fill in) with `KindInvalidInput`.

## Middleware, Observation, and Metadata

| Field (`Spec`) | Description |
|---|---|
| `Spec.Middleware` (`[]middleware.Middleware`) | `core/middleware` middleware chain, e.g. `NewLoggingMiddleware`, `NewTimingMiddleware` |
| `Identity.UsageHook` (`budget.UsageHook`) | Read-only per-attempt model usage notifications; read-only execution events come from `observe.WithObserver(ctx, observer)` on the call context |
| `Spec.ErrorHandler` (`func(error) error`) | Wraps or replaces execution errors; returning nil keeps the original error |
| `Spec.Metadata` (`map[string]any`) | Agent metadata |

## ConfigurableAgent

| Method | Description |
|---|---|
| `AsRunnable() *core.StreamRunnable[any, *AgentOutput]` | Recommended entry point: `Invoke`, `Stream`; accepts any `llm.Client` |
| `ExecuteStream(ctx, input) (<-chan AgentEvent, error)` | Channel form of the same event source |
| `Start(ctx, input) *Handle` | In-process background run; `Handle` provides `Steer`, `Inject`, `Redirect`, `Followup`, `Interrupt`, `Wait`, `PendingInputs`. Supports native tool streaming only; it is not a durable background scheduling service |
| `GetState()`, `GetMetrics()` | Current `*state.UnifiedState` and metrics (`mechanical_cells` is the mechanical cell count) |

All execution entry points of the same agent are serialized per session; for cross-session concurrency create separate agents. For an entry point behavior comparison see the [Execution Contract](EXECUTION_CONTRACT.md).

`Handle.PendingInputs() []builder.PendingInput` returns a snapshot of the queues not yet picked up by the loop; each item has a `Kind` (steer/inject/redirect/followup) and `Text`. Order is preserved within a queue; no global order is promised across queues. Querying does not consume, and being picked up does not mean processed successfully. Enqueued items and snapshots are not persisted; inputs remaining after the run converges are handled by the host, see the [Composition Guide](AGENT_COMPOSITION.md).

`Interrupt` requests cooperative cancellation; `Wait` still waits for the current turn's execution source to exit and for synchronous tool cleanup, and a timeout on the wait context only ends the wait. Durable Followup chains must be rebuilt by the host in their original batches; `Start` / `durable.WithResumeValue` does not automatically resume their scheduling.

## State and Metadata

Authoritative parameters go in the mechanical plane of the state; business context such as tenant or user goes in metadata, which middleware reads from `MiddlewareRequest.Metadata`.

```go
agent, err := builder.Build(ctx, builder.Spec{
    Loop:         builder.LoopConfig{MaxIterations: 10},
    Client:       client,
    State:        state.NewUnifiedState(state.GoalAnchor{GoalID: "g1", Objective: "Handle tenant requests"}),
    Metadata:     map[string]any{"tenant_id": "t1"},
    SystemPrompt: "You are an enterprise assistant",
})
if err != nil {
    return err
}
fmt.Println(agent.GetState().Anchor().Objective)
```

The context of an execution must not already carry a state the host bound with `state.WithMechanicalState` or `state.WithUnifiedState`; the agent binds its own with `state.WithUnifiedState` and rejects the run otherwise. A state bound by an outer agent is allowed: a nested agent shadows it with its own, starts with the outer taint and adds its own taint back when it returns, including on failure (see [Untrusted Output and Taint](EXECUTION_GOVERNANCE.md#untrusted-output-and-taint)).

## Agent Identity and Usage

`Identity.UsageHook` (`budget.UsageHook`) receives per-call model evidence and, when available, cumulative Attribution reports; it is read-only, concurrency-safe, and inherited by sub-agents, where a non-nil child hook replaces the inherited one. You can also bind it to a context with `budget.WithUsageHook`; this does not replace the Observer. See the [dedicated hook contract](../design/TOKEN_USAGE_HOOK.md).

`Identity.AgentID` sets the logical role, independent of DurableScope; binding a budget automatically establishes call identity, and unnamed roles are anonymous. `observe.Event.Agent/Usage` and model_attempt_start/model_usage provide read-only metadata; `budget.Config.MaxAgentCalls` limits the number of call nodes, all budgets store field evidence uniformly, and `Controller.Attribution` returns Self/Inclusive/Root plus unknown-field statistics. `AsRunnable().Invoke` and the streaming entry points share the same metering path. See the [Multi-Agent Usage Guide](MULTI_AGENT_USAGE.md).

### Explicit Reasoning Configuration

`Model.Reasoning` (`*usage.ReasoningConfig`) overrides the current agent's request configuration. OpenAI-compatible/DeepSeek use `Effort`; Gemini uses a supported level, or `BudgetSet: true` with `BudgetTokens`. Unsupported clients reject it explicitly. The configuration is copied per request, so a RequestHook changing the current settings does not pollute the default.

A UsageHook can read `Model.ResponseModel`, `Model.ReasoningConfigured`, `Model.Reasoning`, `Model.Tokens.ReasoningTokens`, and `Model.Tokens.ToolUsePromptTokens`. Check `KnownFields` first, and do not add optional sub-items into TotalTokens again. For details see the [explainability contract](../design/TOKEN_USAGE_EXPLAINABILITY.md).
