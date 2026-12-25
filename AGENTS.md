# GoAgent Agent Development Guide

`github.com/kart-io/goagent` is a Go Agent execution kernel featuring declarative assembly (`builder.Spec`), unified tool governance (`tools.Dispatcher` & `tools.Pipeline`), explicit durable execution (`core/durable`), append-only session journals (`core/session`), root budgets (`core/budget`), read-only observation (`core/observe`), and typed graph orchestration (`workflow`).

## Task Routing Map

| Task | Primary Packages | Docs / Skills |
| --- | --- | --- |
| Build & wire Agents with Host Scope | `builder/`, `execution/`, `plugin/` | `.agents/skills/building-agents/SKILL.md`, `docs/guides/HOST_INTEGRATION.md` |
| Write Tools, Dispatcher & Governance | `interfaces/`, `tools/`, `tools/policy/`, `tools/spill/` | `.agents/skills/writing-tools-and-plugins/SKILL.md`, `docs/guides/EXECUTION_GOVERNANCE.md` |
| Durable Runs, Session Logs & Workflows | `core/durable/`, `core/session/`, `workflow/`, `multiagent/` | `.agents/skills/durable-execution-and-workflows/SKILL.md`, `docs/guides/NATIVE_ORCHESTRATION.md` |
| Write Deterministic Tests & Contracts | `testing/agenttest/`, `testing/mocks/`, `testing/llmtest/` | `.agents/skills/testing-goagent/SKILL.md`, `docs/development/TESTING_BEST_PRACTICES.md` |
| Enforce Import Layers, Clock & Clean Break | `scripts/apicheck/`, `codec/`, `errors/`, `constants/` | `.agents/skills/goagent-architecture-guardrails/SKILL.md`, `docs/architecture/IMPORT_LAYERING.md` |

## Non-Negotiable Engineering Rules

1. **Zero Compatibility Layers (Clean Break)**: Replace old APIs directly and update all callers, tests, examples, and docs in the same change.
2. **Host Owns Resources**: `Store`, `Budget`, `Scope`, and `Clock` are created and closed by the host; the kernel never creates implicit persistent storage.
3. **Strict 8-Layer Import Boundaries**: Non-test code must pass `bash scripts/verify_imports.sh` (`0 findings`). Use `codec/json` and `codec/yaml` everywhere outside `codec/`.
4. **Deterministic Clocks in Core Packages**: Never call bare `time.Now()` / `time.Since()` / `time.Until()` in `core/`, `builder/`, `tools/`, `workflow/`, `cache/`, `llm/`, `store/`, `memory/`, `execution/`, or `mcp/` (enforced by `scripts/apicheck/clock_guard.go`). Use `internal/execscope.Now(ctx)` (or injected `Clock`); annotate genuine wall-clock sites with `// wallclock: <reason>`.
5. **No Placeholder Delivery**: Never ship stub/MVP implementations in production packages.

## Verification Gates

Run locally before committing:

```bash
bash scripts/verify_imports.sh
go test ./scripts/apicheck/
go vet ./...
go test -race ./...
make fmt
bash scripts/check_api_compat.sh
```

## Skills

Load the matching skill under `.agents/skills/` for focused guidance:
- `building-agents`
- `writing-tools-and-plugins`
- `durable-execution-and-workflows`
- `testing-goagent`
- `goagent-architecture-guardrails`
