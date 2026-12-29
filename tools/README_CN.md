# tools 工具系统

[English](README.md) | [中文](README_CN.md)

`interfaces.Tool` 是 Agent 可调用的工具接口；本包提供工具的创建方式、注册表、Dispatcher 执行路径（校验、管线、日志、并发与超时）以及工具结果缓存。内置工具位于子包。

## Tool 接口

```go
type Tool interface {
    Name() string
    Description() string
    Invoke(ctx context.Context, input *ToolInput) (*ToolOutput, error)
    ArgsSchema() string // 参数 JSON Schema
}
```

`interfaces.ToolInput` 的主要字段为 `Args map[string]interface{}`、`CallerID`、`TraceID`、`CallID`、`ExecutionKey`；`interfaces.ToolOutput` 为 `Result`、`Success`、`Error`、`Metadata`、`AdditionalContext`、`Labels`。工具不是 `core.Runnable`；需要把 Runnable 暴露为工具时用 `NewRunnableTool`。

## 子包

| 子包 | 内容 |
|---|---|
| `tools/compute` | `CalculatorTool`（参数 `expression`，支持 `+ - * / ^` 与括号）、`AdvancedCalculatorTool`（参数 `operation`、`operands`，由 `CalculatorOperations` 选择开放 add、subtract、multiply、divide、power、sqrt、abs 中的哪些；sin、cos、tan、log、ln 始终开放） |
| `tools/search` | `SearchTool` 与 `SearchEngine` 接口；引擎有 `MockSearchEngine` 与 `AggregatedSearchEngine`；真实搜索服务由调用方实现 `SearchEngine` |
| `tools/shell` | 命令白名单 Shell 工具，见 [tools/shell](shell/README.md) |
| `tools/http` | `APITool`：参数 `method`、`url`、`headers`、`body`、`timeout`（`headers` 的值须为字符串，`Host` 被拒绝）；另有 `Get`/`Post`/`Put`/`Delete`/`Patch` 便捷方法与 `NewAPIToolBuilder` |
| `tools/middleware` | 单个工具的包装中间件（日志、缓存、限流），见 [工具中间件](../docs/guides/TOOL_MIDDLEWARE_CN.md) |
| `tools/policy` | 按工具名与命令前缀裁决的权限规则，作为 `Pipeline` 的 PreHook |
| `tools/spill` | 把超长结果写入宿主目录并以 `read_spill` 工具分段读取，作为 `Pipeline` 的 PostHook |
| `tools/skill` | `skill.New(catalog)`：把只读的 `skills.Catalog` 适配为 `load_skill` 工具 |
| `tools/toolargs` | 解析模型给出的工具参数，float64 表示不了的数字保留为 `json.Number`，并按 Schema 校验 |

编码 Agent 的工作区工具在独立模块 `github.com/kart-io/goagent-harness/tools/coding`，见 [迁移指南](../docs/guides/HARNESS_MIGRATION_CN.md)。

## 创建工具

```go
// 任意函数：直接处理 ToolInput/ToolOutput
hello := tools.NewBaseTool("hello", "Says hello to a name",
    `{"type":"object","properties":{"name":{"type":"string"}}}`,
    func(ctx context.Context, input *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
        name, _ := input.Args["name"].(string)
        return &interfaces.ToolOutput{Result: "Hello, " + name, Success: true}, nil
    })

// 参数 map → 结果，自动包装为 ToolOutput
mul, err := tools.NewFunctionToolBuilder("multiplier").
    WithDescription("Multiplies two numbers").
    WithArgsSchema(`{"type":"object","properties":{"a":{"type":"number"},"b":{"type":"number"}},"required":["a","b"]}`).
    WithFunction(func(ctx context.Context, args map[string]interface{}) (interface{}, error) {
        return args["a"].(float64) * args["b"].(float64), nil
    }).
    Build()

// 无参数
now := tools.NewSimpleFunctionTool("get_time", "Gets current time",
    func(ctx context.Context) (interface{}, error) { return time.Now().String(), nil })

// 类型化参数：Args 经 JSON 解码为 I
type CalcInput struct {
    A float64 `json:"a"`
    B float64 `json:"b"`
}
add := tools.NewTypedFunctionTool("add", "Adds two numbers",
    `{"type":"object","properties":{"a":{"type":"number"},"b":{"type":"number"}}}`,
    func(ctx context.Context, in CalcInput) (float64, error) { return in.A + in.B, nil })
```

另有 `NewFunctionTool(name, description, schema, fn)`，以及 `FunctionToolBuilder.WithArgsSchemaFromStruct`、`MustBuild`。

### 结果约定

- `tools.Rejected(message, data)`：目标系统给出的业务结论（不存在、无权限、状态不允许等）。作为工具结果交给模型，经 Dispatcher 时记为已完成，恢复时只回放不重试；`message` 原样交给模型。`RejectedResult(out)` 识别该结果。
- `*tools.ArgumentError`：模型生成的参数不合法，`Message` 原样交给模型改正，`Err` 只用于 `errors.Is/As`。`ArgumentErrorResult(out)` 识别交还模型的参数错误结果。
- `error`：调用没有完成（网络中断、服务不可用、超时）。

## 注册表

```go
registry := tools.NewRegistry()
if err := registry.Register(compute.NewCalculatorTool()); err != nil { // 同名重复注册返回错误
    return err
}
calc := registry.Get("calculator") // 不存在时返回 nil
all := registry.List()
```

另有 `Names`、`Size`、`Clear`。

## Dispatcher

`Dispatcher` 对注册表做快照，为 Builder 工具调用与图节点提供同一执行路径：参数校验、宿主授权、调用管线、持久日志、并发与超时。

```go
d, err := tools.NewDispatcher(registry, tools.DispatchConfig{
    MaxConcurrency:       4,                // 0 = 不限
    Timeout:              30 * time.Second, // 单次调用超时，0 = 不设截止时间
    ReturnArgumentErrors: true,             // 参数错误交还模型改正，而不是中止
    Pipeline: &tools.Pipeline{
        Pre:  []tools.PreRule{{Spec: tools.HookSpec{Name: "policy"}, Hook: (&policy.Policy{Default: policy.Allow}).Hook()}},
        Post: []tools.PostRule{{Spec: tools.HookSpec{Name: "spill"}, Hook: spillStore.Hook()}},
    },
})
if err != nil {
    return err
}

agent, err := builder.Build(ctx, builder.Spec{
    Loop:   builder.LoopConfig{MaxIterations: 10},
    Client: client,
    Tools:  append(d.Tools(), spillStore.ReadTool()),
    // ReadTool 是裸工具，由宿主确认只读
    ToolOverrides: map[string]tools.MetadataOverride{spillStore.ReadTool().Name(): {Danger: interfaces.DangerLow, ReadOnly: true, UntrustedOutput: true}},
})

// 宿主直接调用
out, err := d.Invoke(ctx, tools.ToolRequest{Name: "calculator", Input: &interfaces.ToolInput{
    Args: map[string]interface{}{"expression": "2 + 3 * 4"},
}})
```

- `Tools()` 返回供 `builder.Spec.Tools` 使用的包装工具；`AsRunnable()` 返回 `*core.StreamRunnable[ToolRequest, *interfaces.ToolOutput]`；单次 `Invoke` 内不重试。
- `DispatchConfig` 另有 `MaxAttempts`（持久日志中同一 CallID 的恢复尝试上限，默认 3）、`MaxAdmissionConcurrency`、`MaxQueued`（超出返回 `tools.ErrDispatcherBusy`）、`Authorization`（Layer 1 / Layer 2 宿主授权，拒绝即中止；未配置时由 `DefaultAuthorizationProvider()` 兜底，对 `DangerHigh`/`DangerCritical` 与未确认远程工具要求审批）、`MetadataOverrides`（含可选 `DurablePolicy` 覆盖第三方工具的重试与对账策略）、`Bindings`（从状态 Cell 填参数、把结果记为 Cell）、`Writeback`（见下文）、`OnResult`（每次得到结果后同步回调，回放也触发）。
- `Pipeline` 依次执行 `Pre`（`PreHook` 裁决 `PreAllow`、`PreDeny`、`PreAsk`、`PreStop` 或 `PreSubstitute`）→ `Approver` 审批 → `Guards` → `Around`（计入超时）→ 工具 → `Post`（替换结果或追加上下文）。准入阶段（Pre、审批、Guard）在操作日志之外，不计入 `Timeout`。并发审批合并仅作用于宿主确认 `ReadOnly` 的只读调用（非只读调用按 `CallID` 隔离，无 `CallID` 不合并）。会话级批准用 `tools.WithSessionID(ctx, id)` 区分会话，`Grants`/`RevokeGrants`/`PruneGrants` 管理已授予的批准（`RevokeGrants` 按委派链前缀级联撤销，并在配置 `GrantStore` 时递增持久撤销代际）。
- 工具在 `interfaces.ToolMetadata` 中声明 `Timeout`、`IntentVersion`、`ConcurrentSafe`、`Interruptible` 等能力（经 `BaseTool.WithMetadata` 或 `Descriptor()`），并可实现 `DurablePolicyProvider`（持久运行中的操作策略）或 `ReconcilableTool`（重试前核对外部回执）等行为接口。在持久运行中，非只读工具（含未在 `MetadataOverrides` 中由宿主确认 `ReadOnly: true` 的本地工具）默认按 fail-closed 处理（`RetryFailed: false`、`RetryInterrupted: false`），除非实现 `ReconcilableTool` 或 `DurablePolicyProvider`。经 `PreSubstitute` 替换的调用，持久策略、核对与执行超时都取自实际执行的替代工具及其参数，被替换工具的声明不转移。工具已成功而调用已被取消或超时时，结果仍经过 PostHook（可能负责脱敏）并保存，调用返回 context 错误；此时钩子使用脱离取消的 context，最长 5 秒。

### 写回门禁

`DispatchConfig.Writeback` 按工具声明其调用会写入状态对象，须经写回门禁：

```go
d, err := tools.NewDispatcher(registry, tools.DispatchConfig{
    Writeback: map[string]tools.WritebackSpec{
        "update_ticket": {
            ScopeKey: "tenant", ScopePath: "tenant",           // 须等于 AuthorityScope.ResourceScopes["tenant"]
            TargetScope: "ticket", TargetKeyPath: "ticket_id", // 目标 Cell {ticket, <ticket_id>}
            PayloadPath: "patch", PayloadSchema: patchSchema,  // 待写入内容，执行前校验
            References:     []tools.WritebackReference{{Path: "related", Scope: "ticket"}},
            IdempotencyKey: []string{"ticket_id", "request_id"},
            UndoPath:       "undo", // 工具结果中的撤销句柄
        },
    },
})
```

- 执行前，作用域不符、Payload 缺失或不符 `PayloadSchema`、引用的 Cell 不存在、`AcceptedPaths` 的值不是由输入绑定从带 `Provenance.ReceiptRef` 的 Cell 注入、幂等键缺项、目标键为空或目标 Cell 不可变时，裁决为 `blocked`，模型收到列出违规项的 `Rejected` 结果。同一工具同一幂等键已有回执且 Payload 相同，或目标 Cell 由门禁写入且已是该 Payload 时，裁决为 `noop`；同一幂等键换了 Payload 则裁决为 `blocked`（按规范 JSON 文本比较，参数以 `json.Number` 保留数字原文时 `1` 与 `1.0` 视为不同）（没有 `PayloadDigest` 的旧回执，其幂等键的任何复用都判为 `blocked`）。两种情况工具都不执行。
- 成功的调用在结果所在的同一条日志记录中写入不可变回执 Cell（作用域 `state.WritebackScope`，值为 `state.WritebackReceipt`）与目标 Cell，目标 Cell 的 `Provenance.ReceiptRef` 指向回执。`UndoPath` 处没有撤销句柄时裁决为 `applied_with_warnings`。
- 裁决随记录持久化，回放原样返回；`DispatchResult.Writeback` 携带裁决，非回放调用发 `writeback_<verdict>` 事件。
- 受门禁约束的调用须带 CallID，ctx 须绑定 `MechanicalState`。同一 Dispatcher 内同幂等键或同目标的调用串行执行；跨进程去重由工具自身幂等或 harness `effects` 队列负责。

扩展点的错误与恢复语义见 [扩展契约](../docs/guides/EXTENSION_CONTRACT_CN.md)。

## 其他组件

- `NewRunnableTool` / `NewRunnableToolFactory`：把 `core.Runnable`（如子 Agent、workflow 图）适配为工具，`RunnableToolConfig` 声明编解码、版本、超时与是否可恢复。
- 单个工具的日志、缓存、限流包装用 `tools/middleware.Wrap(tool, middlewares...)`。
- `InputValidator`、`ValidateAndInvoke`：按 Schema 校验参数。


## 示例与测试

示例见 [goagent-examples/tools](https://github.com/kart-io/goagent-examples/tree/main/tools)：

```bash
go test ./tools/...
```
