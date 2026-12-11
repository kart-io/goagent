# builder: Agent Builder

[English](README.md) | [中文](README_CN.md)

`builder` constructs a `ConfigurableAgent` from a declarative `Spec` and implements the native tool loop, loop extension points, and run handles. For a quick reference of fields and defaults see the [Builder API Reference](../docs/guides/BUILDER_API_REFERENCE.md); to get started see the [Quick Start](../docs/guides/QUICKSTART.md); for a comparison of what each execution entry point supports see the [Execution Contract](../docs/guides/EXECUTION_CONTRACT.md).

## Core Types

- `Spec` / `Build(ctx, spec)`: declarative agent specification (`Client`, `SystemPrompt`, `Tools`, `Dispatcher`, `State`, `Middleware`, `Retriever`, `Retrieval`, `Compaction`, `Images`, `ErrorHandler`, `InputSerializer`, `Metadata`, plus six grouped config structs: `Identity`, `Loop`, `Model`, `Context`, `Hooks`, `Output`). Agent state is `*state.UnifiedState` (`Spec.State`); see [core/state](../core/state/README.md).
- `ConfigurableAgent`: the result of `Build(ctx, spec)`. `Build` validates the complete `Spec` at once (returning all configuration errors joined together), assembles the middleware chain, and calls `Initialize`. Session persistence and recovery use `Context.SessionLog` and `Identity.DurableScope`; long-term memory uses `Context.LongTermMemory`.
- Grouped config structs (`IdentityConfig`, `LoopConfig`, `ModelConfig`, `ContextConfig`, `HooksConfig`, `OutputConfig`): zero values impose no limits (`Loop.MaxIterations` 0 and `Loop.Timeout` 0 mean unlimited; `Model.MaxTokens` and `Model.Temperature` are not sent unless set explicitly via `Model.TemperatureSet: true`, so the LLM client configuration decides). Limits are caller policy; set `Loop: builder.LoopConfig{MaxIterations: 10, Timeout: 5 * time.Minute}` to keep the values used before v0.60. The quick constructors (`RAGAgent`, `ChatAgent`, ...) still apply those values.

## Usage

```go
agent, err := builder.Build(ctx, builder.Spec{
    Client:       client,
    SystemPrompt: "You are a professional data analyst",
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
output, err := agent.AsRunnable().Invoke(ctx, "Analyze this data...")
```

Output formats: `OutputFormatPlainText`, `OutputFormatMarkdown`, and `OutputFormatJSON` append the corresponding instruction after the system prompt; setting `Output.OutputFormat: builder.OutputFormatCustom` with `Output.CustomOutputPrompt: "Output the result in YAML format"` uses a custom instruction.

For the exact configuration of the scenario presets `ConfigureForRAG`, `ConfigureForChatbot`, `ConfigureForAnalysis` and the quick functions `QuickAgent`, `ChatAgent`, `RAGAgent`, `AnalysisAgent`, `WorkflowAgent`, `MonitoringAgent`, `ResearchAgent`, see the [API Reference](../docs/guides/BUILDER_API_REFERENCE.md#scenario-presets-and-quick-functions).

## Execution Entry Points

| Entry point | Client requirement | Behavior |
|---|---|---|
| `AsRunnable().Invoke/Stream/Batch/Pipe` | `llm.Client` | Recommended entry point; uses the native tool loop when tools are configured and the client implements `llm.ToolStreamClient` |
| `ExecuteStream` | `llm.Client` | Channel form of the same event source (`sources`, `step`, `text`, `usage`, `error`, `done`) |
| `Start` | `llm.ToolStreamClient` with tools configured | Runs in the background and returns a `*Handle` |

All entry points execute serially per session, and time spent waiting in the queue counts toward Timeout; for concurrency across sessions, create separate Agents.

`Build(ctx, spec)` saves a configuration snapshot for the generated Agent; later changes to the `Spec`'s fields, tool list, hook lists, and top-level metadata do not retroactively modify existing Agents. The client, state, store, memory, hook functions, and business objects inside metadata are still shared by reference; across sessions, build separate Agents and provide separate state as needed.

## In-Run Interaction and Loop Extension Points

The following capabilities apply only to the native tool stream (`llm.ToolStreamClient` with tools configured).

```go
h := agent.Start(ctx, "Fix the login page styles")
_ = h.Steer(ctx, "Also check mobile")              // appended as a user message after the current tool batch; wakes the run to continue if the model is about to finish
_ = h.Inject(ctx, "The user prefers a dark theme") // sent with the next request; does not wake the run
_ = h.Redirect(ctx, "Don't touch the CSS yet")     // cancels the in-flight model request, keeps the text already streamed, then re-requests; degrades to Steer while tools are running
_ = h.Followup(ctx, "Write a test as well")        // used as the input of a new turn after this turn ends, continuing the conversation
out, err := h.Wait(ctx)                            // h.Interrupt(cause) aborts the run
pending := h.PendingInputs()                       // independent snapshot: inputs still queued and not yet claimed by the execution loop
```

A successful enqueue does not mean the input has been processed. Inputs can be left over because Inject does not wake the run, or because a Steer arrived too late or the quota was exhausted; unclaimed Followups are also kept on failure. `PendingInputs` neither consumes nor automatically continues, and inputs that were claimed but failed are not included. The context passed to `Wait` only controls waiting; a wait timeout does not mean the Handle has finished. The inbox is an in-process object and does not provide reliable delivery across restarts; see [Composition and Input Contract](../docs/guides/AGENT_COMPOSITION.md).

After `Interrupt`, the Handle waits for the current ExecuteStream to exit (including the tools and cleanup it runs synchronously) before completing Wait. Host tools and hooks must cooperate and return; to bound the waiting time, give Wait its own context. The cancellation cause and any execution errors already received are kept in the error chain; cancellation is not interpreted as the business effects having been undone.

| Field | When | Capability |
|---|---|---|
| `Hooks.PreStep` | After claiming inbox inputs, before sending the request | Rewrite messages (e.g. compression), or `Halt` to finish without calling the model; the hooks' `Name@Version` form the durable intent, so changing them refuses to resume old durable runs |
| `Hooks.ToolFilters` | Before every model request | Narrow the tools offered to the model for this step; authorization stays with the Dispatcher, and durable runs replay the journaled selection |
| `Context.Offloads` | Same as PreStep | Replace oversized tool results with references; see [Context Policy](../docs/guides/CONTEXT_POLICY.md) |
| `Hooks.RequestHooks` | Before sending the model request | Replace the client (routing, switching models), adjust parameters |
| `Hooks.RequestErrorHooks` | Model request failed | Decide to retry, compress (replace messages), or fall back (replace the client) based on the classification from `llm.ClassifyError`; `RetryTransient` is the component that retries transient failures unchanged; `Loop.MaxRequestRecoveries` sets the per-step limit (default 0: no recovery) |
| `Hooks.ResponseHooks` | After each successful model response, before its tool calls run or the answer is accepted | Read-only check; returning an error aborts the run, the response does not enter history, the session log, or the model cache, and its tool calls do not run; text already streamed is not withdrawn |
| `Hooks.TurnStopping` | Model gave a final answer and no Steer is pending | Return a user message to continue (goal-driven, Stop hook) |
| `Context.PromptSections` | Computed once at the start of each turn | Appended to the system prompt; bytes stay unchanged within a turn to keep the prompt-cache prefix |
| `Context.PromptContexts` | Recomputed every step | Attached as a user message at the end of this request; does not enter later history |

In durable runs, PreStep, TurnStopping, prompt sections and contexts, per-step claimed Steer/Inject, and wake decisions are recorded in the journal and replayed on recovery instead of being recomputed; a durable run started with `Start` must also be resumed with `Start`. In durable runs, `Steer`, `Inject`, `Redirect`, and `Followup` return success only after writing to the durable inbox, and return an error if the write fails; `SteerOnce` additionally deduplicates by key, so redelivery after the sender crashes does not produce a second message; calling `Start` again with the same execution key restores unclaimed inputs and continues Followup turns by the recorded batches, so the host does not need to rebuild them and should not resubmit. Request hooks must be deterministic; Response hooks must also be side-effect free, because they decide whether the model cache may store or reuse a response and a durable run re-runs them on the replayed response when resuming; RequestError's unchanged retries happen within the same turn record, and in durable runs a decision to replace messages or the client ends with an error; Redirect only takes effect in non-durable runs (in durable runs it degrades to Steer). A model request interrupted by process stop or crash is not resent by default (it may already have been billed), and recovery reports `durable.ErrOperationAttention`; `Loop.InterruptedModelResends` allows up to n resends (n=2 means at most 3 sends per turn), each consuming its own share of the budget, and n must stay the same for the whole lifetime of the run. When a subflow waits for the host to continue, execution pauses with `builder.ErrAgentWaiting` (`*WaitingError`); see [Composable Orchestration](../docs/guides/COMPOSABLE_ORCHESTRATION.md).

## Plan Steps

`NewPlanStepExecutor(agent, input)` turns an agent into a `workflow.StepExecutor` for `workflow.NewPlanExecutor`: each step runs one agent turn with `input(step)` and returns the JSON-encoded `AgentOutput.Result`. The model sees only the tools in `step.AllowedTools` (none when it is empty, in the agent's own order); a step naming a tool the agent does not have fails with `errors.KindInvalidInput` before the model is called. The narrowing applies to this agent only: a sub-agent called from one of its tools keeps its own tools. The allow-list narrows first: Layer 1 authorization (`tools.AuthorizeExposure`) then reviews only the allowed tools, and `Hooks.ToolFilters` hooks choose among what remains, so a filter keeping a tool outside the allow-list fails the step with `errors.KindInternal`. In durable runs the allow-list is part of the journaled tool selection, so changing it refuses to replay. The step shares the budget `Controller` bound to ctx. See [Plan Execution](../workflow/README.md#plan-execution-and-partial-replanning).

## Session Log

Setting `Context.SessionLog` records the session in the event log of [`core/session`](../core/session/README.md): model history is derived from the log (memory is no longer read), the conversation is recorded before each model request wherever it differs from the log, and rewrites of history by PreStep and others are recorded as `history/rewrite`, so every request can be rebuilt from the log. Durable runs can use `session.DurableStore(store, id)` as the durable journal, so operation snapshots and the conversation live in the same log; `session.BuildTrajectory` exports the log as a training trajectory. Both plain streaming chat and the native tool loop are supported; plain chat needs no placeholder tools.

Setting `Context.SessionState: true` restores state across processes along with the session log: at the end of each turn the state is encoded into `turn/end`, and at the start of the next turn, if the state in the log is not the record corresponding to the current state (new process, switched session, or rewound), it replaces the current state; sessions with no record start from the state given at build time. The state is restored in place, so the `*state.UnifiedState` returned by `GetState` and the mechanical state tools see in the context stay the same object; restored cell values are generic JSON types (numbers become float64).

Each Agent writes only to the log it was explicitly configured with; sub-Agents and Handles called from tools do not inherit write access to the parent turn's log. When a sub-Agent needs its own log while sharing the same Store, the host should bind a separate session identity for the child call with `tools.WithSessionID(ctx, childID)`.

## Code Layout

```text
builder/
├── spec.go                 # Spec and Build
├── builder.go              # internal specBuilder validation and construction
├── config_options.go       # Identity/Loop/Model/Context/Hooks/Output configs, OutputFormat
├── configurable_agent.go   # middleware chain execution and lifecycle
├── runnable.go             # AsRunnable
├── events.go               # ExecuteStream and events
├── tool_events.go          # native tool loop
├── hooks.go                # HookRule, ToolFilterHook, hook graph validation
├── loop_hooks.go           # PreStep, Request, RequestError, Response, TurnStopping, prompt sections and contexts
├── handle.go               # Start and Handle
├── offload.go              # result offloading wiring
├── long_term_memory.go     # long-term memory integration
├── retrieval.go            # Retriever and RetrievalConfig
├── session_log.go          # SessionLog and SessionState
├── durable_turn.go         # durable model turns
├── model_call.go           # model call counting and usage recording
├── model_budget.go         # TokenEstimator and model budget reservation
├── image_resolver.go       # Spec.Images (ImageConfig)
├── waiting.go              # WaitingError
├── errors.go               # domain sentinels (ErrAgentHandleDone, ErrModelRedirected, ErrAgentWaiting, ErrImageUnavailable)
├── presets.go              # ConfigureFor* scenario presets
├── quick_builders.go       # quick creation functions
└── contextpolicy/          # Offload, Compaction, recall_history, and the result store
```

## Multi-Agent Usage Hook

`Identity.UsageHook` (`func(ctx context.Context, e budget.UsageEvent)`) directly receives per-attempt tokens and the available cumulative statistics; parent hooks are inherited by sub-Agents. There is no need to filter Observer events yourself; query errors and callback panics do not change the business result. Per-call usage is still provided when no budget is bound; see the guide below.

`Identity.AgentID` identifies the role; sub-Agents share the budget and Observer through the parent context. model_attempt_start/model_usage provide the attempt key, parent/child identity, and field evidence; reliable totals come from the Attribution query on the unified budget. Self, Inclusive, and Root must not be added together; see the [guide](../docs/guides/MULTI_AGENT_USAGE.md) and the [offline example](https://github.com/kart-io/goagent-examples/tree/main/agent-usage).

Token usage hooks can also read the provider-reported `ReasoningTokens`, `ToolUsePromptTokens`, and `ResponseModel`; check the corresponding `KnownFields` first. Set `Model.Reasoning: &usage.ReasoningConfig{Effort: "low"}` for explicit reasoning control on this Agent; Gemini thinking budgets use `BudgetSet: true` and `BudgetTokens`. Unsupported clients return an explicit error. See the [usage guide](../docs/guides/MULTI_AGENT_USAGE.md).
