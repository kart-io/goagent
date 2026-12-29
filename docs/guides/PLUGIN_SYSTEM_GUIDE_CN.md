# 插件

[English](PLUGIN_SYSTEM_GUIDE.md) | [中文](PLUGIN_SYSTEM_GUIDE_CN.md)

Agent 能力包见第一节；接入 MCP 服务器见最后一节。

## Agent 能力包

插件把工具、提示词片段、循环钩子、中间件与进程级资源打包，经 `plugin.Compose` 按“插件默认 → 宿主 Spec 覆盖”合成 `builder.Spec`（各类贡献的先后见下方规则）。`builder` 不依赖 `plugin`；goagent-harness 的 preset 组件可以直接包装插件。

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

插件贡献的裸工具不能自行授权：宿主在 `hostSpec.ToolOverrides` 中按工具名确认只读（例如 `lookup_order`），有副作用的工具改用 `plugin.Dispatch` 经 Dispatcher 接入。

规则（以代码为准）：

- 插件名在 Host 内唯一：非空、无首尾空白、不含 `/`、`@` 与 `.`（`.` 是资源命名空间的分隔符，含点号会使前缀保护可被绕过）；版本非空、无首尾空白、不含 `/`。`NewHost` 一次报告名称、版本、重名与依赖未注册的全部问题；这些都通过后再检查循环依赖。
- `Host.Start` 按依赖拓扑顺序（同层保持注册顺序）调用 `Starter.Start`；任一失败或 ctx 结束时逆序停止已启动的插件，失败的插件自身不调用 `Stop`。Host 不可重启，`Stop` 逆序停止并合并错误，重复调用返回 nil。
- 资源只能在本插件 `Start` 中经 `env.Provide("<插件名>.<名称>", v)` 发布；其他插件用 `plugin.Lookup[T]` 取出。Host 停止后资源清空，须先停用 Agent 再停止 Host。
- `Compose` 要求 Host 已启动；先调用所选插件的 `Contribute` 并校验（工具、提示词片段、提示词上下文、中间件重名，提示词片段或上下文缺少 Name，循环钩子缺少 `Spec.Name`，nil 工具、中间件或钩子，含带类型的 nil 指针），全部通过后才返回合成的 `builder.Spec`，不修改 `hostSpec`。`Only(names...)` 选择插件；`Dispatch(cfg)` 把插件工具统一经一个 Dispatcher 包装，持久运行必须使用。`ExcludeTools`、`RemoveHook`（完整名 `plugin/<插件名>/<钩子名>`）与 `RemoveMiddleware` 从合成结果中去掉所选插件的个别贡献，任一名字未命中（包括空串）都返回 `KindNotFound`。
- 插件循环钩子改名为 `plugin/<名称>/<Spec.Name>`，版本为 `<插件版本>[/<Spec.Version>]`。PreStep 与 ToolFilter 的日志按执行顺序记录该阶段全部钩子的 `Name@Version`，因此增删或调整含这类钩子的插件、改变 `Only` 选择或注册顺序、升级任一这类插件的版本（含补丁版本）、宿主增删这类钩子，都会使在途持久运行以 `operation intent or attempt policy changed` 失败；须先排空在途运行再做这些变更。
- 插件与宿主同时提供同一阶段的钩子时：`RequestHooks`、`ResponseHooks` 中插件钩子全部先于宿主钩子，由宿主最后改写；`RequestErrors`、`TurnStopping` 取第一个决定，宿主钩子全部先被询问。这四个阶段里插件钩子的 `Spec.Priority` 只决定插件之间的先后。`PreSteps`、`ToolFilters` 仍按 `Priority` 与宿主混排（相同时插件在前），因为其顺序写入持久意图；宿主钩子须最后执行时要设最大的 `Priority`。宿主中间件排在插件之后：`OnBefore` 最后执行，而 `OnAfter` 逆序，宿主先执行、插件最后处理输出。
- 宿主的提示词片段或提示词上下文与插件的同名时，宿主的取代插件的；插件之间同名仍报错。
- 所有插件的 `RequestErrors` 合并后注册一次，恢复次数取各插件 `MaxRecoveries` 的最大值，没有 `RequestErrors` 或已被 `RemoveHook` 全部去掉的插件不参与；仅当 `hostSpec.Loop.MaxRequestRecoveries` 为 0 且所选插件提供了 `RequestErrors` 时生效（全为 0 时不恢复）；宿主设置的正值始终优先。
- `Host` 不可重入：插件不得在 `Start`/`Stop` 中调用同一 Host 的 `Start`/`Stop`（会死锁）。多个 goroutine 可同时对同一 Host 调用 `Compose`，插件的 `Contribute` 须并发安全；`Compose` 不得与 `Host.Stop` 并发。

案例见 goagent-examples 的 `orchestration/plugin/`。

## 接入 MCP 服务器

MCP 服务器的工具不需要包装为插件。`mcp/remote` 基于官方 SDK 建立会话，`remote.Tools` 返回的 `interfaces.Tool` 可直接传给 Builder：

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
// 远端工具的副作用未知，经 Dispatcher 接入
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

HTTP 传输与行为说明见[官方 MCP 客户端适配](PRIORITY_CAPABILITIES_CN.md#官方-mcp-客户端适配)。
