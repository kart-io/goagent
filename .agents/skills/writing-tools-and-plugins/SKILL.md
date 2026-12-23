---
name: writing-tools-and-plugins
description: Implements interfaces.Tool, tools.Dispatcher, tools.Pipeline governance hooks, and plugin.Plugin capability packages. Use when adding tools, permission policies, approval gates, or reusable plugins.
---

# Writing Tools & Plugins

## Tool Path

All tools execute through one governed path:
`tools.Registry` -> `tools.NewDispatcher` -> Schema validation -> `Authorization` -> `tools.Pipeline` (Pre/Approval/Guard) -> `durable.Do` -> `OnResult`.

- Prefer `tools.NewFunctionTool` or implementing `interfaces.Tool`.
- Set `ToolMetadata.ConcurrentSafe = true` only when the tool is genuinely safe for concurrent calls under `ParallelToolCalls`. The host must confirm it (and `ReadOnly`, or a `Danger` below high) in `DispatchConfig.MetadataOverrides`; self-reported values are ignored.
- Use `constants.ShellMetachars` for command-injection checks; never duplicate shell metacharacter lists.
- Never import `tools/middleware` from the root `tools` package.

## Plugin Composition

- Implement `plugin.Plugin` (`Name`, `Version`, `Contribute`), plus optional `plugin.Starter` and `plugin.Dependent`.
- Compose via `plugin.Compose(ctx, host, hostSpec, opts...)`. Precedence is deterministic: plugins in dependency order first, then `hostSpec` always wins.
- Remember that `Name@Version` enters durable intent signatures; bump `Version` only when behavior changes and drain in-flight durable runs first.
