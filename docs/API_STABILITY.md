# API Stability Policy

[English](API_STABILITY.md) | [中文](API_STABILITY_CN.md)

GoAgent is heading to v1.0. This page states which packages carry a compatibility promise, how breaking changes are handled before and after v1.0, and how the promise is enforced.

## Stable packages

The packages listed in [`scripts/stable-packages.txt`](../scripts/stable-packages.txt) are **stable**. That file is the single source of truth; in short it covers the execution path:

- `builder`, `builder/contextpolicy`
- `core` and its execution subpackages (`durable`, `budget`, `session`, `observe`, `logging`, `middleware`, `state`, `usage`)
- `workflow`
- `llm`, `llm/providers`
- `tools` and its governance subpackages (`policy`, `spill`, `toolargs`, `middleware`)
- `interfaces`, `errors`, `execution`, `mcp/remote`, `constants`

The list matches import paths exactly; a subpackage is stable only if it is listed itself.

## Experimental packages

Every other public package is **experimental**, including `memory`, `management`, `multiagent`, `a2a`, `harness/env`, `cache`, `codec`, `store`, `skills`, `plugin`, `revision`, `observability`, `utils`, `testing`, `core/flow`, `core/durable/migrate` (a one-off migration tool), and the built-in tool implementations under `tools/` (`compute`, `http`, `search`, `shell`, `skill`).

Large incubating modules—most notably `memory` and `management`—remain experimental through the v1.0 cycle and are intentionally excluded from the v1 stability promise until their APIs converge, at which point they will either graduate to stable or move to dedicated modules.

Experimental packages may change in any minor release. Breaking changes are still listed with migration steps in [CHANGELOG.md](../CHANGELOG.md).

## Rules for stable packages

**Before v1.0 (Clean Break)**

1. A removal or incompatible change lands in one step: the same commit updates every caller, test and doc in the repository. There is no `// Deprecated:` marker, wrapper or alias, and no grace period.
2. The PR carries the `breaking-change` label, and the CHANGELOG entry reads "Breaking change (stable package X)" with the migration and the reason. CI fails a labeled PR that adds no heading starting with `Breaking change` or `破坏性变更`.
3. Every removed exported name of a stable package is registered in `scripts/apicheck/retired_api.go` so it cannot return.

**From v1.0**

1. No removal or signature change in the exported API of stable packages within v1. A required break ships as a new major version (`/v2`); `Deprecated` markers are not used inside v1.
2. Before a new exported symbol enters a stable package it must pass the check in [New exported symbols after v1](#new-exported-symbols-after-v1).

**Always**

- Adding methods to an exported interface is a breaking change for implementers and follows the same rules.
- Raising the minimum Go version in `go.mod` happens only in a minor release and is noted in the CHANGELOG.
- Unexported code, `internal/` packages, examples and tests are not covered.

## Transitive exposure

A stable package's exported API sometimes names a type from an experimental package, for example `codec/json.RawMessage` (while `builder.ContextConfig.LongTermMemory` uses the stable `interfaces.LongTermMemory` contract). Such a type is covered by the stable promise to the extent callers depend on it through the stable package, in one of three modes:

| Mode | Applies to | Frozen |
|---|---|---|
| `full` | Interfaces and function types that callers implement or assign; named types they construct | Underlying type and method set |
| `identity` | Opaque handles passed through unchanged, such as `internal/execscope.DispatchedToken` | Only that the type keeps its name and package; its methods follow the experimental package |
| `alias` | Type aliases, such as `codec/json.RawMessage` | The alias target; it never changes |

Every such exposure is listed in [`scripts/api-exposure.txt`](../scripts/api-exposure.txt). Adding a new exposure without listing it fails the check, and so does a listed entry that is no longer exposed.

## Third-party type exposure

Some stable signatures name a type from a third-party module. These types are kept as they are, without goagent wrappers, so callers can pass them straight through. goagent follows the upstream major version: a major upgrade of the dependency below is treated as a goagent major decision. `scripts/exposurecheck` and `scripts/api-exposure.txt` only cover types inside the goagent module, so this table is the registry for third-party exposure.

| Package | Symbols | Third-party type | Module (go.mod) |
|---|---|---|---|
| `mcp/remote` | `Connect`, `ConnectWithOptions`, `Tools`, `PrincipalFromMeta`, `ExtractTraceContext`, `InputHandler`, `InputRequiredError.Continue` | `mcp.Transport`, `*mcp.ClientSession`, `*mcp.ClientOptions`, `mcp.Meta`, `mcp.InputResponseMap` | `github.com/modelcontextprotocol/go-sdk` v1.8.0 |
| `execution` | `Config.Tracer`, `Scope.Tracer` | `trace.Tracer` | `go.opentelemetry.io/otel/trace` v1.47.0 |
| `core/observe` | `WithTracer`, `TracerFromContext` | `trace.Tracer` | `go.opentelemetry.io/otel/trace` v1.47.0 |

Adding a third-party type to a stable signature, or changing the module of a listed one, updates this table in the same pull request.

## New exported symbols after v1

A new exported symbol is added to an experimental package by default. It enters a stable package only when it has a downstream user or a production user in this repository. Adding a method to a stable interface is a breaking change, so the method set of an interface with a single implementation is confirmed before it is frozen.

## Enforcement

`scripts/check_api_compat.sh` compares the exported API of the working tree with a given version (the latest release tag by default) using the Go team's [`apidiff`](https://pkg.go.dev/golang.org/x/exp/cmd/apidiff), and fails when a stable package has an incompatible change. It runs on every pull request against the target branch, so only changes made by that pull request count; the `breaking-change` label turns the failure into a report. A package counts as stable when it is listed in either version, so removing it from `stable-packages.txt` is itself reported as incompatible.

```bash
bash scripts/check_api_compat.sh            # compare with the latest tag
bash scripts/check_api_compat.sh v0.55.0    # compare with a given version
```

`apidiff` compares packages one at a time, so it misses a new method on an experimental interface that a stable signature names, a changed experimental function type, a changed alias target, and a swap between standard-library types. The same script therefore runs `scripts/exposurecheck`, which applies the modes above to both versions and reports these changes as incompatible.

## Road to v1.0

v1.0 is tagged when all of the following hold:

- [x] Two consecutive minor releases ship with no incompatible change to stable packages (`v0.70.0` → `v0.71.0` → `v0.72.0` verified via `scripts/check_api_compat.sh`).
- [x] Package docs and exported identifiers of stable packages have English godoc.
- [x] User-facing guides have English versions.
- [x] Stable package coverage stays at or above the thresholds enforced by `scripts/check_coverage.sh`.
- [x] Third-party type exposure is registered (see above).
- [x] The godoc of `interfaces.VectorStore` lists its implementations, both in goagent-contrib; `interfaces.LongTermMemory` has been narrowed to core recall/turn methods with optional `interfaces.MemoryCacheErasure` and `interfaces.RewindableMemory` validated by a second minimal implementation. Note that there is no symbol-level exemption from `scripts/check_api_compat.sh` inside stable packages: any method-set change on an interface inside a stable package follows the breaking-change rule above.
- [x] The stable package list changes in the [v1.0 contraction plan](design/V1_API_CONTRACTION_PLAN.md) have landed (`llm/common` moved to `llm/internal/common`, `core/durable/migrate` made experimental; 24 stable packages).
