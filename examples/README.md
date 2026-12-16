# GoAgent Examples

Runnable examples for the `github.com/kart-io/goagent` module. Run any of them from the repository root, e.g.:

```bash
go run ./examples/workflow
```

Examples that call a real LLM read the provider's API key from the environment (see each example); the rest run offline with local or mock models.

## Core Kernel Examples (In This Repository)

| Directory | Contents |
| --- | --- |
| [execution-scope/](execution-scope/) | `execution.NewScope` + `execution.ConfigureSpec`: shared run/session ID, request budget and timeout, with a built-in mock model, offline |
| [execution-governed/](execution-governed/) | `execution.NewGovernedSpec` standard governance assembly, final acceptance and zero-request replay after rebuild, offline |
| [task-workspace/](task-workspace/) | `core/taskspace` + `tools/taskspace`: the model writes a note, a finding and an artifact, and a restarted process reads the finding back and cites it, offline |
| [human-in-the-loop/](human-in-the-loop/) | Persisted review gates: inspect checkpoints, approve/reject, edit state and resume in another process, offline |
| [human-in-the-loop-interrupt/](human-in-the-loop-interrupt/) | Node pauses mid-execution for human input and resumes across processes, offline |
| [workflow/](workflow/) | `workflow` graph with branching and streaming events, offline (`go run ./examples/workflow [-stream]`) |
| [multi-agent-patterns/](multi-agent-patterns/) | `multiagent` presets (router, loop, parallel lookup, refund review, supervisor tools, fallback, composed graph) driven by `mocks.ScriptedClient`, offline |
| [logging/slogx/](logging/slogx/) | `slogx.Init` + `builder.IdentityConfig.Logger`: run events as JSON logs with run_id, levels and token usage; separate module (`cd examples/logging/slogx && go run .`), offline unless `DEEPSEEK_API_KEY` is set |
| [llm/](llm/) | Provider examples: Anthropic, Kimi, the Gemini native API verifier ([gemini-verify](llm/gemini-verify/README.md)), the MiniMax Anthropic-compatible verifier (`minimax-verify`), and JSON mode with `WithJSONResponse` ([json-response](llm/json-response/main.go), offline by default) |
| [error_handling/](error_handling/) | `errors` package: error kinds, behavioral interfaces (`ErrorKind`, `IsFault`, `PublicMessage`), and fault classification |

## Migrated Examples (in [goagent-examples](https://github.com/kart-io/goagent-examples))

| Directory | Contents |
| --- | --- |
| [basic/](https://github.com/kart-io/goagent-examples/tree/main/basic) | Single-feature examples: Ollama, providers, DeepSeek/Kimi with the builder |
| [builder/](https://github.com/kart-io/goagent-examples/tree/main/builder) | `builder` API layers (simple, core, advanced) and configuration serialization |
| [tools/](https://github.com/kart-io/goagent-examples/tree/main/tools) | Built-in tools (calculator, HTTP API, shell, search), function tools, tools with an agent |
| [skills/](https://github.com/kart-io/goagent-examples/tree/main/skills) | Skill registration, routing, a layered weather skill and [standalone SKILL.md loading](https://github.com/kart-io/goagent-examples/tree/main/skills/03-catalog) |
| [advanced/](https://github.com/kart-io/goagent-examples/tree/main/advanced) | Multi-agent collaboration (four variants), observability, tool selector |
| [integration/](https://github.com/kart-io/goagent-examples/tree/main/integration) | LangChain-style runnables, observation, cache and parsers; middleware chains; preconfigured agents |
| [memory/](https://github.com/kart-io/goagent-examples/tree/main/memory) | Long-term memory boundaries: namespace isolation, extraction pipeline, model cache consistency, recall budget |
| [translate/](https://github.com/kart-io/goagent-examples/tree/main/translate) | DeepSeek translation agent, batch and interactive |
| [agent-revisions/](https://github.com/kart-io/goagent-examples/tree/main/agent-revisions) | Immutable revisions and archived program reloading (`v1` / `v2` / `v1`, offline) |
| [agent-usage/](https://github.com/kart-io/goagent-examples/tree/main/agent-usage) | Token usage accounting: tasks, single/sub-agent, multi-platform and error boundaries |

## Elsewhere

- Business cases (DevOps, content review, auto-reply, refund approval with crash recovery, composable orchestration and ops AI cases) live in [goagent-examples](https://github.com/kart-io/goagent-examples).
- Harness presets, plan mode and coding tools live in `github.com/kart-io/goagent-harness`.

## Prerequisites

- Go version as declared in the root `go.mod`
- API keys only for the examples that call a real LLM
