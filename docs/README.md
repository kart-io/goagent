# GoAgent Documentation

[English](README.md) | [中文](README_CN.md)

GoAgent is an agent execution kernel embedded in Go services: a native tool loop, typed workflow graphs, durable execution with approval and resume, request budgets, session logs, read-only observation and MCP. Assembly features such as presets and coding tools live in the separate goagent-harness project (see the [migration guide](guides/HARNESS_MIGRATION.md)), retrievers and multi-instance durable stores live in [goagent-contrib](https://github.com/kart-io/goagent-contrib), and business examples live in [goagent-examples](https://github.com/kart-io/goagent-examples). The two repositories are split by third-party dependency: interfaces, generic logic without third-party dependencies, in-memory implementations and conformance suites stay here, and goagent-contrib holds only the implementations bound to a specific driver or service (the rules are in the "模块边界" section of its README).

Pages marked *(Chinese)* are not translated yet.

## Reading path (L1 → L2 → L3)

Read only what matches your adoption stage:

| Stage | Goal | Start Here |
| --- | --- | --- |
| **L1 · Tool Loop** | Build a bounded native tool loop in 15 lines | [Quick start](guides/QUICKSTART.md) · [Builder API reference](guides/BUILDER_API_REFERENCE.md) · [Execution contract](guides/EXECUTION_CONTRACT.md) |
| **L2 · Durable & HITL** | Survive restarts and pause for human approval | [Human in the loop](guides/HUMAN_IN_THE_LOOP.md) · [Native orchestration](guides/NATIVE_ORCHESTRATION.md) · [Workflow](../workflow/README.md) |
| **L3 · Production Governed** | Budgets, tool admission, principal scoping, logging & OTel | [Host integration](guides/HOST_INTEGRATION.md) · [Execution governance](guides/EXECUTION_GOVERNANCE.md) · [API stability policy](API_STABILITY.md) |

## Getting started

- [Quick start](guides/QUICKSTART.md): the `AsRunnable` entry point, tools, RAG, streaming and migrating from older interfaces
- [User guide](guides/USER_GUIDE.md): tools, memory, middleware, error handling
- [Builder API reference](guides/BUILDER_API_REFERENCE.md): Builder methods, defaults and loop extension points
- [Execution contract](guides/EXECUTION_CONTRACT.md): what each execution entry point can and cannot do

## Orchestration and durable execution

- [Human in the loop: pause, resume and checkpoints](guides/HUMAN_IN_THE_LOOP.md): human input, state edits, approval branches and cross-process resume

- [Native orchestration and tools](guides/NATIVE_ORCHESTRATION.md): `workflow.Graph`, durable graphs, Dispatcher and approval resume
- [Workflow orchestration](../workflow/README.md): graph compilation, branches, parallel joins, bounded loops and agent adapters
- [Composable orchestration](guides/COMPOSABLE_ORCHESTRATION.md): root budgets, sub-agent tools, durable context references and read-only observation
- [Session log](../core/session/README.md): event log, forks, trajectory export
- [Context policy](guides/CONTEXT_POLICY.md): tool result offloading and custom PreStep
- [Grounded RAG and streaming](guides/GROUNDED_RAG_AND_STREAMING.md)

## Host integration and governance

- [AgentRevision and session binding](guides/AGENT_REVISIONS.md): immutable configuration and artifact archives, loading old programs, version isolation between old and new sessions

- [Skills loading](guides/SKILLS.md): reusable Catalog, on-demand bodies and resources, optional tool adapter and host boundaries
- [Host integration](guides/HOST_INTEGRATION.md): Scope, BuildContext, resume identity and resource lifecycle
- [Unified run management](../management/README.md) *(Chinese, experimental)*: Agent, Session, Task, Approval, Worker and read-only run observation; [migration guide](guides/MANAGEMENT_MIGRATION.md)
- [HTTP/SSE/WebSocket, webhooks and hooks](guides/HTTP_AGENT.md): installation, page and client examples, host assembly, replaceable connection interfaces
- [Extension contract](guides/EXTENSION_CONTRACT.md)
- [Execution governance](guides/EXECUTION_GOVERNANCE.md): budgets, diagnostics and resource governance
- [MCP and resumable steps](guides/PRIORITY_CAPABILITIES.md)
- [Tool middleware](guides/TOOL_MIDDLEWARE.md), [caching](guides/CACHING_GUIDE.md), [plugins: agent capability packs](guides/PLUGIN_SYSTEM_GUIDE.md)
- [Option pattern](guides/OPTION_PATTERN_BEST_PRACTICES.md)

## LLM providers

- [LLM provider guide](guides/LLM_PROVIDERS.md), [capability matrix](guides/PROVIDER_CAPABILITIES.md), [best practices](guides/PROVIDER_BEST_PRACTICES.md), [continuous regression](guides/PROVIDER_REGRESSION.md)
- [MiniMax via the Anthropic protocol](guides/MINIMAX_ANTHROPIC.md): China endpoints, explicit credentials, native tool continuation and verification limits
- [Embedder providers](https://github.com/kart-io/goagent-contrib/blob/master/retrieval/EMBEDDER_PROVIDERS.md) (goagent-contrib)

| Provider | Constructor (`llm/providers`) | `AsRunnable` and native tool streaming |
|---|---|---|
| OpenAI and compatible endpoints | `NewOpenAIWithOptions` | Supported |
| DeepSeek | `NewDeepSeekWithOptions` | Supported |
| Gemini | `NewGeminiWithOptions` | Supported |
| Anthropic | `NewAnthropicWithOptions` | Supported (official SDK) |
| Kimi | `NewKimiWithOptions` | Supported (OpenAI-compatible preset) |
| SiliconFlow | `NewSiliconFlowWithOptions` | Supported (OpenAI-compatible preset) |
| Ollama | `NewOllamaWithOptions` | Supported (OpenAI-compatible preset) |
| MiniMax | `NewMiniMaxWithOptions` | Supported (OpenAI-compatible preset) |

`AsRunnable` and `ExecuteStream` accept any `llm.Client`; the native tool loop, `Start` handles and loop extension points need `llm.ToolStreamClient`. Every provider marked "Supported" implements both.

## Architecture and design *(Chinese)*

- [Positioning and 4-repo boundaries](design/GOAGENT_POSITIONING.md): execution kernel scope, dual-track experimental modules and repo split
- [Architecture overview](architecture/ARCHITECTURE.md), [component diagram](architecture/COMPONENT_DIAGRAM.md), [import layering](architecture/IMPORT_LAYERING.md)
- [Capability and topology separation](architecture/CAPABILITY_TOPOLOGY_SEPARATION.md)
- Architecture evolution, Phase 0 audit: [overview](architecture/overview.md), [current state and gaps](architecture/current-state.md), [capability matrix](architecture/capability-matrix.md), [module boundaries](architecture/module-boundaries.md), [dependency graph](architecture/dependency-graph.md), [ADR 0001](architecture/adr/0001-agent-architecture-evolution.md)
- [Design overview](design/DESIGN_OVERVIEW.md), [sequence diagrams](design/SEQUENCE_DIAGRAMS.md), [flow diagrams](design/FLOW_DIAGRAMS.md)
- [Harness core design](design/HARNESS_CORE_DESIGN.md)
- [Error semantics](design/ERROR_SEMANTICS.md): one classifier for fault, kind and retry; public text boundary; failure artifact round trip
- [Runtime readiness](guides/RUNTIME_READINESS.md): implemented capabilities, deployment limits, memory migration and pending evaluations
- [Memory design](design/MEMORY_DESIGN.md), [deletion first for long-term memory](design/MEMORY_GOVERNANCE.md), [memory administration](design/MEMORY_ADMIN.md)
- [HTTP agent design](design/HTTP_AGENT_DESIGN.md): boundary between the kernel and the network module

## API reference

- [Core API](api/CORE_API.md), [Tool API](api/TOOL_API.md), [LLM API](api/LLM_API.md), [Middleware API](api/MIDDLEWARE_API.md) *(Chinese)*
- Signatures on [pkg.go.dev](https://pkg.go.dev/github.com/kart-io/goagent) or `go doc` are authoritative
- [API stability policy](API_STABILITY.md): which packages are covered, the deprecation process and the road to v1.0

## Evaluation *(Chinese)*

- [GoAgent evaluation](../evaluation/agentbench/README.md)

## Development *(Chinese)*

- [Development guide](development/DEVELOPMENT_GUIDE.md), [testing best practices](development/TESTING_BEST_PRACTICES.md), [panic handling](development/PANIC_HANDLING.md)
- [Business integration and failure recovery acceptance](development/BUSINESS_ACCEPTANCE.md)

## Related links

- [Project README](../README.md)
- [Changelog](../CHANGELOG.md)
- [Examples](../examples/README.md)
