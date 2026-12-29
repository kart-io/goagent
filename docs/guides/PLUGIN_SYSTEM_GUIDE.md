# Plugins

[English](PLUGIN_SYSTEM_GUIDE.md) | [中文](PLUGIN_SYSTEM_GUIDE_CN.md)

Agent capability packs are covered in the first section; connecting MCP servers is covered in the last section.

## Agent Capability Packs

A plugin bundles tools, prompt sections, loop hooks, middleware, and process-level resources, and is composed into a `builder.Spec` via `plugin.Compose` as plugin defaults overridden by the host Spec (the rules below give the order for each kind of contribution). `builder` does not depend on `plugin`; goagent-harness preset components can wrap plugins directly.

```go
type Orders struct{ cfg OrdersConfig }

func (*Orders) Name() string    { return "orders" }
func (*Orders) Version() string { return "1.0.0" }
func (o *Orders) Contribute(ctx context.Context, env *plugin.Env) (plugin.Contribution, error) {
    db, err := plugin.Lookup[*sql.DB](env.Resources(), "database.primary")
    if err != nil { return plugin.Contribution{}, err }
    return plugin.Contribution{
        Tools:          []interfaces.Tool{newLookupOrder(db)},
        PromptSections: []builder.PromptSection{{Name: "orders", Text: func(builder.PromptScope) string { return "退款前先查询订单" }}},
    }, nil
}
func (*Orders) Requires() []string { return []string{"database"} }

host, err := plugin.NewHost(database, &Orders{cfg: cfg}, redact)
if err != nil { return err }
if err := host.Start(ctx); err != nil { return err }
defer host.Stop(context.Background())

hostSpec := builder.Spec{
    Loop:   builder.LoopConfig{MaxIterations: 10},
    Client: client,
    Identity: builder.IdentityConfig{DurableScope: "support"},
}
spec, err := plugin.Compose(ctx, host, hostSpec, plugin.Dispatch(tools.DispatchConfig{MaxConcurrency: 4}))
if err != nil { return err }
agent, err := builder.Build(ctx, spec)
```

Bare tools contributed by a plugin cannot authorize themselves: the host confirms read-only ones by name in `hostSpec.ToolOverrides` (for example `lookup_order`), and tools with side effects go through a Dispatcher with `plugin.Dispatch`.

Rules (the code is authoritative):

- Plugin names are unique within a Host: non-empty, no leading or trailing whitespace, and no `/`, `@`, or `.` (`.` is the resource namespace separator, and a dot in the name would let the prefix protection be bypassed); versions are non-empty, have no leading or trailing whitespace, and contain no `/`. `NewHost` reports all name, version, duplicate-name, and unregistered-dependency problems at once; only after these pass does it check for dependency cycles.
- `Host.Start` calls `Starter.Start` in dependency topological order (keeping registration order within the same level); if any start fails or the ctx ends, already-started plugins are stopped in reverse order, and `Stop` is not called on the failed plugin itself. A Host cannot be restarted; `Stop` stops plugins in reverse order and merges errors, and repeated calls return nil.
- Resources can only be published by a plugin in its own `Start` via `env.Provide("<plugin name>.<name>", v)`; other plugins retrieve them with `plugin.Lookup[T]`. Resources are cleared after the Host stops, so deactivate the Agent before stopping the Host.
- `Compose` requires the Host to be started; it first calls `Contribute` on the selected plugins and validates the results (duplicate tool, prompt section, prompt context, or middleware names; prompt sections or contexts missing a Name; loop hooks missing `Spec.Name`; nil tools, middleware, or hooks, including typed nil pointers), and returns the merged `builder.Spec` only after all checks pass, leaving `hostSpec` unchanged. `Only(names...)` selects plugins; `Dispatch(cfg)` wraps all plugin tools through a single Dispatcher and is required for durable runs. `ExcludeTools`, `RemoveHook` (full name `plugin/<plugin>/<hook>`), and `RemoveMiddleware` drop individual contributions of the selected plugins; any name that matches nothing, including an empty string, returns `KindNotFound`.
- Plugin loop hooks are renamed to `plugin/<name>/<Spec.Name>` with version `<plugin version>[/<Spec.Version>]`. PreStep and ToolFilter journals record the `Name@Version` of all hooks of that stage in execution order, so adding, removing, or adjusting plugins with such hooks, changing the `Only` selection or the registration order, upgrading the version of any such plugin (including patch versions), or the host adding or removing those hooks makes in-flight durable runs fail with `operation intent or attempt policy changed`; drain in-flight runs before making these changes.
- When plugins and the host both provide hooks for a stage: in `RequestHooks` and `ResponseHooks` every plugin hook runs before every host hook, so the host rewrites last; in `RequestErrors` and `TurnStopping`, where the first decision wins, every host hook is asked first. In these four stages a plugin hook's `Spec.Priority` only orders plugin hooks among themselves. `PreSteps` and `ToolFilters` still interleave with host hooks by `Priority` (ties run plugins first), because their order is part of the durable intent; a host hook that must run last there needs the highest `Priority`. Host middleware comes after plugin middleware: its `OnBefore` runs last, while `OnAfter` runs in reverse, so the host runs first and plugins process the output last.
- A host prompt section or prompt context replaces the plugin one of the same name; the same name in two plugins is still an error.
- The `RequestErrors` of all plugins are merged and registered once, and the recovery count is the maximum of the plugins' `MaxRecoveries`, ignoring plugins without `RequestErrors` or whose `RequestErrors` were all dropped by `RemoveHook`; it applies only when `hostSpec.Loop.MaxRequestRecoveries` is 0 and some selected plugin contributes `RequestErrors` (when all of them have 0, no recovery is performed); a positive host value always takes precedence.
- `Host` is not reentrant: plugins must not call `Start`/`Stop` of the same Host from within `Start`/`Stop` (this deadlocks). Multiple goroutines can `Compose` from the same Host concurrently, so plugins' `Contribute` must be concurrency-safe; `Compose` must not run concurrently with `Host.Stop`.

See `orchestration/plugin/` in goagent-examples for an example.

## Connecting MCP Servers

Tools from MCP servers do not need to be wrapped as plugins. `mcp/remote` establishes sessions on top of the official SDK, and the `interfaces.Tool` values returned by `remote.Tools` can be passed directly to the Builder:

```go
import (
    "github.com/kart-io/goagent/mcp/remote"
    "github.com/modelcontextprotocol/go-sdk/mcp"
)

session, err := remote.Connect(ctx, &mcp.CommandTransport{Command: exec.Command("./my-mcp-server")})
if err != nil {
    return err
}
defer session.Close()

mcpTools, err := remote.Tools(ctx, session)
if err != nil {
    return err
}
// remote tools have unknown side effects, so they go through a Dispatcher
registry := tools.NewRegistry()
for _, t := range mcpTools {
    if err := registry.Register(t); err != nil {
        return err
    }
}
d, err := tools.NewDispatcher(registry, tools.DispatchConfig{})
if err != nil {
    return err
}
agent, err := builder.Build(ctx, builder.Spec{Loop: builder.LoopConfig{MaxIterations: 10}, Client: client, Tools: d.Tools()})
```

For the HTTP transport and behavior notes, see [Official MCP client adapter](PRIORITY_CAPABILITIES.md#official-mcp-client-adapter).
