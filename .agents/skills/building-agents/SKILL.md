---
name: building-agents
description: Builds and wires GoAgent ConfigurableAgents using declarative builder.Spec, execution.Scope, and plugin.Compose. Use when assembling agents, configuring prompts/hooks/budgets, or integrating GoAgent into a host service.
---

# Building Agents in GoAgent

## Locate Version-Matched Docs

Downstream hosts can locate the exact bundled docs for their installed version via:
```sh
.agents/skills/building-agents/scripts/docs-path.sh
```

## Core Assembly Pattern

1. Construct host-owned resources (`durable.Store`, `session.Store`, `budget.Controller`, `observe.Observer`, `interfaces.Clock`).
2. Create an `execution.Scope` with `execution.NewScope(execution.Config{...})` and bind it via `ctx, cancel, err := scope.Bind(ctx)`.
3. Snapshot tools through `tools.NewRegistry()` + `tools.NewDispatcher(reg, dispatchCfg)`.
4. Wire `builder.Spec` declaratively (`execution.ConfigureSpec(spec, scope, agentID)` or `plugin.Compose(ctx, host, spec)`), then call `builder.Build(ctx, spec)`.
5. Execute via `agent.AsRunnable().Invoke(ctx, input)` or `agent.Start(ctx, input)` (`Handle` for `Steer`/`Inject`/`Followup`/`Redirect`/`Interrupt`).

## Key Rules

- Never use legacy chained `With*` builders; `builder.Build(ctx, builder.Spec{...})` is the sole public entry point.
- Treat `builder.Spec` as reusable blueprint configuration, and `*builder.ConfigurableAgent` as a single-run/single-session execution instance (serialized by its execution gate).
- Always keep `execution.Scope` bound to `ctx` so `internal/execscope.Now(ctx)`, `durable`, `budget`, and `observe` receive consistent host wiring.
