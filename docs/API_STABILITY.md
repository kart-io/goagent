# API Stability Policy

[English](API_STABILITY.md) | [中文](API_STABILITY_CN.md)

GoAgent is heading to v1.0. This page states which packages carry a compatibility promise, how breaking changes are handled before and after v1.0, and how the promise is enforced.

## Stable packages

The packages listed in [`scripts/stable-packages.txt`](../scripts/stable-packages.txt) are **stable**. That file is the single source of truth; in short it covers the execution path:

- `builder`, `builder/contextpolicy`
- `core` and its execution subpackages (`durable`, `budget`, `session`, `observe`, `logging`, `middleware`, `state`, `usage`)
- `workflow`
- `llm`, `llm/common`, `llm/providers`
- `tools` and its governance subpackages (`policy`, `spill`, `toolargs`, `middleware`)
- `interfaces`, `errors`, `execution`, `mcp/remote`, `constants`

The list matches import paths exactly; a subpackage is stable only if it is listed itself.

## Experimental packages

Every other public package is **experimental**, including `memory`, `management`, `multiagent`, `a2a`, `harness/env`, `cache`, `codec`, `parsers`, `store`, `skills`, `plugin`, `revision`, `observability`, `utils`, `testing`, `core/flow`, and the built-in tool implementations under `tools/` (`compute`, `http`, `search`, `shell`, `skill`).

Large incubating modules—most notably `memory` and `management`—remain experimental through the v1.0 cycle and are intentionally excluded from the v1 stability promise until their APIs converge, at which point they will either graduate to stable or move to dedicated modules.

Experimental packages may change in any minor release. Breaking changes are still listed with migration steps in [CHANGELOG.md](../CHANGELOG.md).

## Rules for stable packages

**Before v1.0**

1. Exported API is not removed or changed incompatibly in a single step. Mark it `// Deprecated: use X instead.` and keep it for **at least one minor release** before removing it.
2. If a breaking change cannot go through deprecation (for example, a security fix), the PR carries the `breaking-change` label and the CHANGELOG entry under "Breaking changes" includes migration steps.

**From v1.0**

1. No incompatible change to the exported API of stable packages within v1. Removals happen only in a new major version (`/v2`).
2. Deprecated API stays until the next major version.

**Always**

- Adding methods to an exported interface is a breaking change for implementers and follows the same rules.
- Raising the minimum Go version in `go.mod` happens only in a minor release and is noted in the CHANGELOG.
- Unexported code, `internal/` packages, examples and tests are not covered.

## Transitive exposure

A stable package's exported API sometimes names a type from an experimental package, for example `builder.ContextConfig.LongTermMemory` (`*memory.Memory`) or `llm/common.BaseProvider.NewHTTPClient` (`*httpclient.Client`). Such a type is covered by the stable promise to the extent callers depend on it through the stable package, in one of three modes:

| Mode | Applies to | Frozen |
|---|---|---|
| `full` | Interfaces and function types that callers implement or assign; named types they construct | Underlying type and method set |
| `identity` | Opaque handles passed through unchanged, such as `*memory.Memory` from `memory.New` | Only that the type keeps its name and package; its methods follow the experimental package |
| `alias` | Type aliases, such as `codec/json.RawMessage` | The alias target; it never changes |

Every such exposure is listed in [`scripts/api-exposure.txt`](../scripts/api-exposure.txt). Adding a new exposure without listing it fails the check, and so does a listed entry that is no longer exposed.

## Enforcement

`scripts/check_api_compat.sh` compares the exported API of the working tree with the latest release tag using the Go team's [`apidiff`](https://pkg.go.dev/golang.org/x/exp/cmd/apidiff), and fails when a stable package has an incompatible change. It runs on every pull request; the `breaking-change` label turns the failure into a report.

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
