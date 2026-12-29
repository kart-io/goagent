# execution 宿主执行范围

[English](README.md) | [中文](README_CN.md)

`execution` 把宿主提供的会话、日志、预算、期限和观测配置组合为一个执行范围。宿主已经持有运行身份和资源（持久存储、预算控制器、观测器或 Tracer），并希望同一次运行中的每个 Agent 调用都看到同一套装配时使用它。它不创建运行引擎、默认存储或额度，只把宿主传入的内容绑定到 context，并用一致的身份配置 `builder.Spec`。`NewGovernedSpec` 进一步装配一个 `builder.Spec`，其工具调用经过显式授权、有界的 Dispatcher。

## 用法

### Scope、Bind、ConfigureSpec

```go
const runID = "order-123"
controller, err := budget.New(budget.Config{RootKey: runID, Version: "v1", MaxModelRequests: 4, MaxAgentCalls: constants.DefaultMaxAgentCalls})
if err != nil {
    return err
}
scope, err := execution.NewScope(execution.Config{
    RunID: runID, SessionID: "user-42", Budget: controller, Timeout: time.Minute,
    Principal: interfaces.Principal{Subject: "user-42", TenantID: "acme"},
    Authority: interfaces.AuthorityScope{AllowedTools: []string{"lookup"}},
})
if err != nil {
    return err
}
runCtx, cancel, err := scope.Bind(ctx)
if err != nil {
    return err
}
defer cancel()

spec, err := execution.ConfigureSpec(builder.Spec{Loop: builder.LoopConfig{MaxIterations: 10}, Client: client}, scope, "assistant")
if err != nil {
    return err
}
agent, err := builder.Build(runCtx, spec)
if err != nil {
    return err
}
out, err := agent.AsRunnable().Invoke(runCtx, "summarize the order")
```

可离线运行的版本见 [examples/execution-scope](../examples/execution-scope/main.go)。

### 治理工具流

```go
spec, report, err := execution.NewGovernedSpec(client, scope, "assistant", registry, tools.DispatchConfig{
    MaxConcurrency:          4,
    Timeout:                 30 * time.Second,
    MaxAdmissionConcurrency: 2,
    MaxQueued:               8,
    Authorization: interfaces.AuthorizationFunc(func(_ context.Context, req interfaces.AuthRequest) (interfaces.AuthResult, error) {
        if req.Tool != "lookup" {
            return interfaces.AuthResult{Decision: interfaces.AuthDeny, Reason: "工具未获授权"}, nil
        }
        return interfaces.AuthResult{Decision: interfaces.AuthAllow}, nil
    }),
})
if err != nil {
    return err
}
// 与上例一样在 scope.Bind 下运行；report 是静态快照。
fmt.Println(report.MaxToolCalls, report.Dispatch.ToolNames)
```

含重建与重放的完整示例见 [examples/execution-governed](../examples/execution-governed/main.go)。

## 主要 API

| 标识符 | 说明 |
|---|---|
| `Config` | 宿主提供的 `RunID`、`SessionID`、`Journal`（`durable.Store`）、`Budget`（`*budget.Controller`）、`Timeout`、`Observer`、`Tracer`，以及本次运行的 `Principal` 和 `Authority` |
| `NewScope(Config)` | 校验身份、预算和可选组件；不访问存储 |
| `Scope.Bind(ctx)` | 返回携带会话、执行键、日志、运行 ID、观测器、Tracer、超时、预算以及（设置了 `Principal` 时）身份与权限绑定的派生 context 及其 cancel 函数 |
| `Scope.RunID()` / `Scope.SessionID()` | 根运行身份（供图的 `RunRequest` 使用）与宿主会话身份 |
| `FromContext(ctx)` / `MustFromContext(ctx)` | 从 `ctx` 读回绑定的 `*Scope` |
| `Report(ctx, err)` | 把执行错误交给所绑定 Scope 的 `Config.Errors.Report`；未配置时不上报，`Observer` 也不会收到事件 |
| `ConfigureSpec(spec, scope, agentID)` | 在 `builder.Spec` 上设置 `Identity.SessionID`、`Identity.DurableScope`、`Identity.AgentID`；不执行构建 |
| `RewindSession(ctx, store, mem, sessionID, to, expected)` / `Scope.RewindSession` | 联动回退 `session.Store` 并同步通知可选的 `interfaces.RewindableMemory`，防止漏调导致已回退轮次的记忆继续被召回；仅通知失败时，用返回的序号重试 `mem.Rewound(ctx, sessionID, to, seq)` 直到成功；其间会话可以写入新轮次，它们的记忆不受影响，但成功之前被回退轮次的记忆仍会被召回 |
| `NewGovernedSpec(client, scope, agentID, registry, cfg)` | 返回接入 `tools.Dispatcher` 的 `builder.Spec` 和一份 `GovernanceReport` |
| `GovernanceReport` | 创建时的快照：运行/会话/Agent ID、日志与预算模式、模型/工具额度、根超时与期限、分发治理配置 |

## 行为说明

- `RunID` 必须非空且无首尾空白；`Timeout` 不能为负。`SessionID` 为空时取 `RunID`。
- `Journal`、`Observer`、`Tracer` 可以为 nil，但不能是带类型的 nil。设置 `Budget` 时其 `RootKey` 必须等于 `RunID`；同时设置 `Journal` 时预算必须是持久预算。
- Scope 不关闭日志、观测器或 Tracer。`Bind` 返回的 cancel 只取消派生 context。
- `Bind` 拒绝：nil 或已结束的 context；已绑定 Scope 或日志的 context；执行键、会话 ID、观测 RunID 或预算控制器与 Scope 冲突的 context。每次 `Bind` 使用新的宿主 context。
- `NewScope` 不要求 `Principal`，但设置了 `Authority` 或 `Principal` 的任一字段而 `Principal.Subject` 为空时报错。`Principal` 有效时，`Bind` 调用 `interfaces.BindAuthority`：宿主 context 尚无绑定时，它成为根绑定；context 已被绑定（例如宿主中间件）时，Scope 的身份和权限必须相同或更窄，否则 `Bind` 返回 `errors.KindPermissionDenied`，其中包装 `*interfaces.AuthorityBindingError`。“更窄”指：主体、租户、环境、Agent 版本不变；角色取子集；委托链只在末尾追加；允许列表不超出父列表；拒绝列表保留父列表全部项；风险上限、过期时间和父级非空的资源范围都不比父级宽。
- `Timeout > 0` 时追加 `context.WithTimeout`；预算通过 `budget.Bind` 绑定。
- `NewGovernedSpec` 要求：Scope 带预算、`MaxToolCalls >= 1`、有根期限（Scope 的 `Timeout` 或预算的 `DeadlineUnixMilli`）、`Config.Principal` 有效、`DispatchConfig.Authorization` 非 nil、`MaxAdmissionConcurrency >= 1`、`MaxQueued >= 1`、客户端实现 `llm.ToolStreamClient`、至少注册一个工具。context 不是来自同一 Scope 的 `Bind` 时，模型请求和工具授权都会失败，因此调用方无法在 `context.Background()` 上另建根绑定来替换身份。脱离这套装配单独使用的 `tools.Dispatcher` 识别不了这种新建的根绑定，宿主需要在自己的入口处完成绑定。因 `NewGovernedSpec` 会设置 `Spec.Dispatcher`，不得再对其返回的 `Spec` 用 `plugin.Compose` 追加带工具的插件（`Spec.Tools` 与 `Spec.Dispatcher` 不能混用）；应先把插件工具注册进宿主的 `tools.Registry` 并在 `DispatchConfig.MetadataOverrides` 确认元数据后再调用 `NewGovernedSpec`。
- 所有校验错误都是 `*errors.Error`，错误类别为 `errors.KindInvalidConfig` 或 `errors.KindInvalidInput`；`Bind` 中的身份与权限冲突使用 `errors.KindPermissionDenied`。

## 另见

- [标准宿主接入](../docs/guides/HOST_INTEGRATION_CN.md)
- [执行治理](../docs/guides/EXECUTION_GOVERNANCE_CN.md)
- [最终验收与治理装配](../docs/guides/EXECUTION_ACCEPTANCE_CN.md)
- [执行契约](../docs/guides/EXECUTION_CONTRACT_CN.md)
