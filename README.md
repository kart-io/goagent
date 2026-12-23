# GoAgent - AI Agent Framework for Go

[![Go Reference](https://pkg.go.dev/badge/github.com/kart-io/goagent.svg)](https://pkg.go.dev/github.com/kart-io/goagent)
[![Latest Release](https://img.shields.io/github/v/release/kart-io/goagent?style=flat-square&logo=github)](https://github.com/kart-io/goagent/releases/latest)
[![Build](https://img.shields.io/github/actions/workflow/status/kart-io/goagent/ci.yml?branch=master&style=flat-square&logo=github)](https://github.com/kart-io/goagent/actions/workflows/ci.yml)
[![Go Version](https://img.shields.io/github/go-mod/go-version/kart-io/goagent?style=flat-square&logo=go)](go.mod)
[![License](https://img.shields.io/github/license/kart-io/goagent?style=flat-square)](LICENSE)
[![DeepWiki](https://img.shields.io/badge/deepwiki-view-blueviolet?style=flat-square)](https://deepwiki.com/kart-io/goagent)

[English](README.md) | [Chinese](README_CN.md)

[Quick Start](docs/guides/QUICKSTART.md) · [API Reference](https://pkg.go.dev/github.com/kart-io/goagent) · [Examples](examples/README.md) · [Changelog](CHANGELOG.md)

[Architecture](docs/architecture/ARCHITECTURE.md) · [Development Guide](docs/development/DEVELOPMENT_GUIDE.md) · [Testing Guide](docs/development/TESTING_BEST_PRACTICES.md) · [Provider Capabilities](docs/guides/PROVIDER_CAPABILITIES.md)

GoAgent is a recoverable, budgeted and observable agent execution kernel for Go services: a native tool loop, typed workflow graphs with durable checkpoints and approvals, request budgets, session logs, OpenTelemetry events and MCP.

Related repositories:

- [goagent-contrib](https://github.com/kart-io/goagent-contrib) - retrievers (BM25, hybrid, reranking, Qdrant), document loaders, practical tools and the multi-instance Postgres `durable.Store`.
- [goagent-examples](https://github.com/kart-io/goagent-examples) - business cases (DevOps, content review, auto-reply, refund recovery, live-model orchestration).
- [goagent-harness](https://github.com/kart-io/goagent-harness) - presets, plan mode, compaction, Skills assembly, sub-agent components and coding tools. See the [Harness migration guide](docs/guides/HARNESS_MIGRATION.md).

| Repository | Role | Compatibility Notes |
| --- | --- | --- |
| `goagent` (`v0.72+`) | Execution kernel (24 [stable packages](docs/API_STABILITY.md)) | Heading to `v1.0.0`; `memory`, `management`, `harness/env` remain experimental |
| `goagent-contrib` | External backends (Postgres `durable.Store`, Redis, Qdrant, retrievers) | Match minor version to `goagent` when upgrading |
| `goagent-harness` | Product presets, sandbox policies, permissions, coding tools | Pin to a tested `goagent` release; verify locally via `go.work` |
| `goagent-examples` | End-to-end business cases & live-model benchmarks | Standalone scenarios consuming the above repos |

## Why GoAgent

Services that run agents in production need each run to **survive a restart, wait for a human, and stay within a budget**. GoAgent builds these into the execution kernel instead of leaving them to the host:

- **Durable** - `core/durable` journals every model turn and tool call of the agent loop, and durable graphs checkpoint each step; a restarted process replays completed operations and continues. A file store is built in; a multi-instance Postgres store is in goagent-contrib.
- **Human approval as a first-class pause** - a graph node, parallel branch or tool can stop and wait for validated human input, then resume in another process.
- **Governed** - one root budget per run caps model requests, reserved tokens, tool calls, sub-agent calls and the deadline, and can be journaled with the run (`core/budget`); tool admission, approvals and guards sit on the single tool path (`tools.Dispatcher`/`Pipeline`).
- **Observable** - read-only execution events (`core/observe`) and optional OpenTelemetry tracing and metrics.

```mermaid
flowchart LR
    host["Your Go service"] --> scope["execution.Scope<br/>run/session ID, budget, deadline"]
    scope --> agent["builder agent<br/>native tool loop"]
    scope --> wf["workflow.DurableGraph<br/>branches, parallel, approvals"]
    agent --> llm["llm/providers<br/>OpenAI, DeepSeek, Gemini, Anthropic, ..."]
    agent --> disp["tools.Dispatcher<br/>schema, authorize, admission"]
    wf --> disp
    disp --> tools["function tools, MCP, A2A"]
    agent -. journal .-> durable[("core/durable<br/>file or Postgres store")]
    wf -. checkpoint .-> durable
    disp -. tool calls .-> durable
    agent -. events .-> observe["core/observe -> OpenTelemetry"]
```

See it offline in three commands (no API key; the first process exits while waiting for approval):

```bash
DIR=$(mktemp -d)
go run ./examples/human-in-the-loop -dir "$DIR" -text 'Draft reply to customer'
# -> "Node": "review", "Waiting": true, "Key": "189efb28..."   (process exits)

go run ./examples/human-in-the-loop -dir "$DIR" -action resume -key '<Key>' \
  -reviewer demo-reviewer -decision approve -text 'Edited reply'
# -> "Node": "__end__", "Done": true, "status": "accepted", "text": "Edited reply"
```

> **Status:** GoAgent is converging toward `v1.0.0`. The 24 execution-path packages follow the [API Stability Policy](docs/API_STABILITY.md); breaking changes and migration notes are listed in [CHANGELOG.md](CHANGELOG.md).

## Progressive Adoption Path

Start with only the packages you need—every layer is opt-in and adds no external service dependency until you choose one:

| Level | Goal | Minimal Imports | Offline Example / Guide |
| --- | --- | --- | --- |
| **L1 · Tool Loop** | Run a bounded native tool loop in 15 lines (no store, no workflow, no OTel) | `builder` + `llm/providers` (+ `tools` when needed) | [Quick Start](docs/guides/QUICKSTART.md) |
| **L2 · Durable & HITL** | Survive restarts without replaying side effects; pause for human approval | + `core/durable` (`FileStore`) + `workflow` | [human-in-the-loop](examples/human-in-the-loop/) · [HITL Guide](docs/guides/HUMAN_IN_THE_LOOP.md) |
| **L3 · Production Governed** | Enforce root budgets, tool admission/approvals, principal scoping, logging & OTel | + `execution` + `tools.Dispatcher`/`Pipeline` + `core/budget` + `core/observe` (+ `goagent-contrib` Postgres store) | [execution-governed](examples/execution-governed/) · [Host Integration](docs/guides/HOST_INTEGRATION.md) |

## Features

- **Skills loading** - standalone read-only `skills.Catalog` for metadata, instructions and resources, with an optional `load_skill` tool. See the [Skills guide](docs/guides/SKILLS.md).
- **One execution entry** - `agent.AsRunnable()` serves `Invoke` and `Stream` from the same stream source, so tools, retrieval, middleware and hooks run on one path.
- **Native tool loop** - the model picks tools or answers in a single streaming request (OpenAI, DeepSeek, Gemini and Anthropic providers, plus the Kimi, SiliconFlow and Ollama presets); optional parallel tool calls and direct-return tools.
- **Loop extension points** - PreStep, Request, RequestError, Response, TurnStopping hooks, prompt sections/contexts, and a running `Handle` that accepts Steer/Inject/Redirect/Followup.
- **Durable execution** - `core/durable` journals model turns and tool calls; `workflow.Graph` compiles typed graphs with branches, parallel joins, bounded loops and approval resume.
- **Human in the loop** - approval gates accept validated human input via `DurableGraph.Resume`; nodes, parallel branches, interruptible tools and nested graphs pause mid-execution with `durable.Await[T]` (via a typed `durable.WaitToken[T]`) and resume from the checkpoint. See the [HITL guide](docs/guides/HUMAN_IN_THE_LOOP.md).
- **Governance** - root request budgets (`core/budget`), `tools.Dispatcher`/`Pipeline` with approvals, guards and admission limits, tool-result offloading, session logs (`core/session`).
- **LLM providers** - OpenAI (and compatible endpoints), DeepSeek and Gemini support `AsRunnable` and the native tool loop; Kimi, SiliconFlow and Ollama are OpenAI-compatible presets with the same support, and Anthropic uses the official SDK with the same support. See the [provider table](docs/README.md#llm-providers).
- **Observability** - read-only execution events (`core/observe`) and OpenTelemetry integration (`observability`).
- **A2A / MCP** - connect to external agents and MCP tools, and expose GoAgent through a shared task service with human input, approvals and cancellation. See the [protocol adapters guide](docs/guides/PROTOCOL_ADAPTERS.md).

## Quick Start

```bash
go get github.com/kart-io/goagent
export OPENAI_API_KEY=...
export OPENAI_MODEL=...   # optional: OPENAI_BASE_URL for OpenAI-compatible endpoints
```

```go
package main

import (
    "context"
    "fmt"
    "log"
    "time"

    "github.com/kart-io/goagent/builder"
    "github.com/kart-io/goagent/llm/providers"
)

func main() {
    // Reads OPENAI_API_KEY / OPENAI_MODEL / OPENAI_BASE_URL unless set with llm.With* options.
    client, err := providers.NewOpenAIWithOptions()
    if err != nil {
        log.Fatal(err)
    }

    agent, err := builder.Build(context.Background(), builder.Spec{
        Client:       client,
        SystemPrompt: "You are a helpful assistant.",
        Loop: builder.LoopConfig{
            MaxIterations: 6,
            Timeout:       30 * time.Second,
        },
    })
    if err != nil {
        log.Fatal(err)
    }

    out, err := agent.AsRunnable().Invoke(context.Background(), "Introduce yourself in one sentence.")
    if err != nil {
        log.Fatal(err)
    }
    fmt.Println(out.Result)
}
```

### Tools

Tools implement `interfaces.Tool` (`Name`, `Description`, `ArgsSchema`, `Invoke`). `tools.NewFunctionTool` wraps a function:

```go
weather := tools.NewFunctionTool(
    "get_weather",
    "Look up the current weather for a city",
    `{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}`,
    func(ctx context.Context, args map[string]interface{}) (interface{}, error) {
        city, _ := args["city"].(string)
        return map[string]string{"city": city, "weather": "sunny"}, nil
    },
)

agent, err := builder.Build(ctx, builder.Spec{
    Client:       client,
    SystemPrompt: "You can look up the weather.",
    Tools:        []interfaces.Tool{weather},
    // host confirms read-only; tools with side effects go through a Dispatcher
    ToolOverrides: map[string]tools.MetadataOverride{weather.Name(): {Danger: interfaces.DangerSafe, ReadOnly: true}},
    Loop: builder.LoopConfig{
        MaxIterations:        6, // includes the final answer
        MaxRequestRecoveries: 3,
    },
    Hooks: builder.HooksConfig{
        RequestErrorHooks: []builder.HookRule[builder.RequestErrorHook]{
            {
                Spec: tools.HookSpec{Name: "retry-transient"},
                Hook: builder.RetryTransient(3, func(retry int) time.Duration {
                    return time.Duration(retry) * 200 * time.Millisecond
                }),
            },
        },
    },
})
if err != nil {
    return err
}
out, err := agent.AsRunnable().Invoke(ctx, "What's the weather in Paris?")
```

### Streaming

```go
ctx, cancel := context.WithCancel(ctx)
defer cancel() // cancel when you stop consuming early

chunks, err := agent.AsRunnable().Stream(ctx, question)
if err != nil {
    return err
}
for chunk := range chunks {
    if chunk.Error != nil {
        return chunk.Error
    }
    if chunk.Event != nil && chunk.Event.Type == "text" {
        fmt.Print(chunk.Event.Delta) // transient text; may precede a tool call
    }
    if chunk.Done {
        fmt.Println(chunk.Data.Result) // final result after middleware
    }
}
return ctx.Err()
```

Other event types are `sources`, `step` (e.g. `tool_start`/`tool_end`) and `usage`; `usage` is a cumulative snapshot. See the [Quick Start guide](docs/guides/QUICKSTART.md) and the [execution contract](docs/guides/EXECUTION_CONTRACT.md).

### Common Configurations

Every agent is an explicit `builder.Spec`; there are no preset or quick constructors.

```go
agent, err := builder.Build(ctx, builder.Spec{
    Client:       client,
    SystemPrompt: "You are a helpful assistant.",
    Loop:         builder.LoopConfig{MaxIterations: 10, Timeout: 5 * time.Minute},
})
rag, err := builder.Build(ctx, builder.Spec{
    Loop:      builder.LoopConfig{MaxIterations: 10},
    Client:    client,
    Retriever: retriever, // interfaces.DocumentRetriever
    Retrieval: builder.RetrievalConfig{MaxDocuments: 4, MaxContextRunes: 12000},
})
```

### Grounded RAG

Setting `Spec.Retriever` and `Spec.Retrieval` (`builder.RetrievalConfig{MaxDocuments: 4, MaxContextRunes: 12000}`) retrieves evidence for every request and returns provenance in the output metadata key `retrieval_sources`. Retrievers satisfy `interfaces.DocumentRetriever`; implementations live in [goagent-contrib/retrieval](https://github.com/kart-io/goagent-contrib/tree/master/retrieval). See the [RAG and streaming guide](docs/guides/GROUNDED_RAG_AND_STREAMING.md).

### Running Handle and Loop Hooks

With a `llm.ToolStreamClient` and at least one tool, `agent.Start(ctx, input)` runs in the background and returns a `*builder.Handle` (`Steer`, `Inject`, `Redirect`, `Followup`, `Interrupt`, `Wait`, `PendingInputs`). `PendingInputs` snapshots queued, unclaimed input; it is not a durable delivery receipt. Hooks (`Hooks.PreStep`, `Hooks.ToolFilters`, `Hooks.RequestHooks`, `Hooks.RequestErrorHooks`, `Hooks.ResponseHooks`, `Hooks.TurnStopping`, `Context.PromptSections`, `Context.PromptContexts`), tool-result offloading (`Context.Offloads`) and session logs (`Context.SessionLog`) are described in the [builder README](builder/README.md), the [context policy guide](docs/guides/CONTEXT_POLICY.md) and [core/session](core/session/README.md).

### Durable Execution and Orchestration

- [Native orchestration](docs/guides/NATIVE_ORCHESTRATION.md) - `workflow.Graph`, durable graphs via `AsRunnable`, branch-level resume and `tools.Dispatcher`.
- [Human in the loop](docs/guides/HUMAN_IN_THE_LOOP.md) - approval with human input, mid-execution interrupts, checkpoint and failure semantics; offline examples: `examples/human-in-the-loop`, `examples/human-in-the-loop-interrupt`.
- [Workflow](workflow/README.md) - typed graphs, branches, parallel joins and bounded loops.
- [Multi-agent usage](docs/guides/MULTI_AGENT_USAGE.md) - `Identity.UsageHook` for per-attempt tokens and cumulative statistics, agent identity and unified accounting; examples: [goagent-examples/agent-usage](https://github.com/kart-io/goagent-examples/tree/main/agent-usage).
- [Multi-agent patterns](docs/guides/MULTI_AGENT_PATTERNS.md) - `multiagent`: Sequential, Loop, RouterSupervisor, `ParallelStep`, and `HandoffPacket` / `HandoffTools` (C4/C5 isolation) on top of `workflow`; offline example: `go run ./examples/multi-agent-patterns`.
- [Composable orchestration](docs/guides/COMPOSABLE_ORCHESTRATION.md) - wrap a child agent or `workflow.DurableGraph` as a tool with `tools.NewRunnableToolFactory`; a child waiting for approval suspends the parent with `builder.ErrAgentWaiting`.
- [Agent composition and input boundaries](docs/guides/AGENT_COMPOSITION.md) - direct workflows, child-agent tools, pending input and completion scopes.
- [Host integration](docs/guides/HOST_INTEGRATION.md) - `execution.NewScope` + `execution.ConfigureSpec` + `builder.Build`; offline example: `go run ./examples/execution-scope`.
- [Final validation, governance setup and upgrade checks](docs/guides/EXECUTION_ACCEPTANCE.md) - final-output validation, governed specs, recovery manifests and scale benchmarks.
- [Extension contract](docs/guides/EXTENSION_CONTRACT.md) and [execution governance](docs/guides/EXECUTION_GOVERNANCE.md) - budgets, diagnostics and resource limits.

## Packages

Adopt packages by layer—most services only import the stable execution path below and ignore everything else until needed. See [API Stability Policy](docs/API_STABILITY.md) for the exact 24-package stability list.

### Core Execution Path (Stable)

| Level | Package | Description |
|-------|---------|-------------|
| **L1** | [builder](builder/) | Declarative `Spec` agent construction, native tool loop, hooks, `Handle` |
| **L1** | [llm](llm/) | Client interfaces and options; `llm/providers` implementations |
| **L1** | [tools](tools/) | Tool registry, function tools, `Dispatcher`, `Pipeline`; `tools/policy`, `tools/spill`, `tools/toolargs` |
| **L2** | [core](core/) | `Runnable`/`StreamRunnable`, panic handling, state; subpackages `durable`, `budget`, `session`, `observe`, `logging`, `middleware` |
| **L2** | [workflow](workflow/) | Typed graph compilation and durable graphs |
| **L3** | [execution](execution/) | Host scope: run/session identity, journal, budget, deadline, observer |
| **L3** | [builder/contextpolicy](builder/contextpolicy/) | Tool-result offloading (`Offload`) and context compaction |
| **L3** | [mcp](mcp/) | MCP client adapter (`mcp/remote`) on the official SDK |

Core foundation packages: `interfaces`, `errors`, `constants`.

### Optional & Experimental Modules (Opt-in)

| Package | Description |
|---------|-------------|
| [multiagent](multiagent/) | Multi-agent presets (`Sequential`, `Loop`, `RouterSupervisor`, `HandoffTools`) |
| [memory](memory/) | Long-term memory, temporal knowledge graphs, cascading invalidation and indexes; [readiness](docs/guides/RUNTIME_READINESS.md), [runtime](docs/guides/MEMORY_RUNTIME.md) |
| [management](management/README.md) | Embeddable Agent, Session, Task, Approval and run-observation service (HTTP / MCP / A2A) |
| [harness/env](harness/env/) | File system and command execution interfaces (`LocalFS`, `LocalExecutor`, one-shot `DockerExecutor`) |
| [observability](observability/) | OpenTelemetry tracing and metrics |
| [evaluation/agentbench](evaluation/agentbench/README.md) | Reproducible kernel regression benchmarks |
| [testing](testing/) | Mocks (`ScriptedClient`), test utilities (`agenttest`) and session-log replay |

Other optional utilities: `a2a/remote`, `cache`, `codec`, `devtools`, `plugin`, `revision`, `skills`, `store`, `utils`.

## Documentation

- [Quick Start](docs/guides/QUICKSTART.md)
- [User Guide](docs/guides/USER_GUIDE.md)
- [Builder API Reference](docs/guides/BUILDER_API_REFERENCE.md)
- [HTTP / SSE / WebSocket, Webhooks and Hooks](docs/guides/HTTP_AGENT.md) · [Design](docs/design/HTTP_AGENT_DESIGN.md)
- [LLM Providers](docs/guides/LLM_PROVIDERS.md)

See [docs/README.md](docs/README.md) for the full index and [CHANGELOG.md](CHANGELOG.md) for breaking changes.

## Examples

Runnable examples live in [`examples/`](examples/README.md); business cases live in [goagent-examples](https://github.com/kart-io/goagent-examples).

```bash
go run ./examples/workflow
```

## Development

```bash
git clone https://github.com/kart-io/goagent.git
cd goagent
go test ./...
golangci-lint run
bash scripts/verify_imports.sh   # import layering
bash scripts/check_coverage.sh   # coverage threshold
```

## Contributing

Bug reports, questions and pull requests are welcome. See [CONTRIBUTING.md](CONTRIBUTING.md) for the development workflow, commit conventions and checks to run before opening a PR.

## License

Apache License 2.0 - see [LICENSE](LICENSE).

## Support

- **Issues**: [GitHub Issues](https://github.com/kart-io/goagent/issues)

## Acknowledgments

GoAgent is inspired by [LangChain](https://github.com/langchain-ai/langchain), [LangGraph](https://github.com/langchain-ai/langgraph) and [AutoGen](https://github.com/microsoft/autogen).

See [management](management/README.md) for unified agent, session, task and approval management and execution observability. Database and Harness adapters remain in extension projects.
