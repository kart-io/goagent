# budget 根预算

[English](README.md) | [中文](README_CN.md)

`budget` 在一次由宿主掌握的执行范围内约束模型请求的准入。`Controller` 是一次逻辑运行（`Config.RootKey`）的根账本：按可选限额和截止时间准入模型请求与工具执行，逐次尝试登记 Token 用量证据，并把用量归属到发起调用的 Agent。预留是保守的：崩溃从不退还不确定的请求。当一次运行（含子 Agent 与工具）必须控制在请求数、Token、工具调用次数或时间预算之内，或需要按 Agent 统计 Token 时使用它。

## 用法

把预算绑定到一次运行；在该 context 下运行的 Builder 与工具 Dispatcher 共享它：

```go
controller, err := budget.NewDurable(budget.Config{
    RootKey: requestID, Version: "task-v1",
    MaxModelRequests:  20,
    MaxToolCalls:      30,
    DeadlineUnixMilli: time.Now().Add(5 * time.Minute).UnixMilli(),
}, journal) // 内存预算使用 budget.New(config)
if err != nil {
    return err
}
runCtx, cancel := budget.Bind(ctx, controller)
defer cancel()
```

直接准入与记账，以及用量钩子：

```go
c, err := budget.New(budget.Config{RootKey: "run", Version: "v1", MaxModelRequests: 2})
if err != nil {
    return err
}
if err := c.Reserve(ctx, "call-1"); errors.Is(err, budget.ErrModelBudgetExceeded) {
    return err // 超出限额：不要发送请求
} else if err != nil {
    return err
}
// ... 发送模型请求 ...
u := &interfaces.TokenUsage{PromptTokens: 2, CompletionTokens: 3, TotalTokens: 5}
if err := c.RecordUsage(ctx, "call-1", u); err != nil { // 传 nil 表示登记未知用量
    return err
}
snap, err := c.Snapshot(ctx)

ctx = budget.WithUsageHook(ctx, func(ctx context.Context, e budget.UsageEvent) {
    _ = e.Model.Tokens // 仅本次尝试
    if e.HasStatistics {
        _ = e.Statistics.Root.KnownTokens.TotalTokens // 时点累计；不要跨事件相加
    }
})
```

## 主要 API

| 标识符 | 说明 |
|---|---|
| `Config` | 宿主提供的策略：`RootKey`、`Version`、`MaxModelRequests`、`MaxReservedTokens`、`TokenPolicyVersion`、`MaxToolCalls`、`MaxAgentCalls`、`LineageLimits`、`DeadlineUnixMilli` |
| `New(Config, ...Option)` / `NewDurable(Config, durable.Store, ...Option)` | 内存控制器 / 持久化到稳定根记录的控制器 |
| `WithParent(*Pool)` | 把控制器挂到共享预算池 |
| `PoolConfig` / `NewPool` / `NewDurablePool` | 多次运行（如同一租户）共享的预算：`Key` 加累计的请求、Token、工具调用与 Agent 调用限额 |
| `Pool.Freeze(ctx, reason)` / `Unfreeze` / `Snapshot` | 冻结开关 / 解冻 / 所挂运行的合计用量 |
| `IsBudgetStop(err)` | 判断是否为 run、分支或共享池额度耗尽，或共享池被冻结 |
| `Bind(ctx, c)` | 绑定根预算及其绝对截止时间，并把截止时间传播到图节点和子任务 |
| `WithController(ctx, c)` / `FromContext(ctx)` | 与子模型调用、子工具调用共享控制器 / 读回控制器 |
| `Controller.Reserve`、`ReserveEstimated`、`ReserveAttributed` | 在网络调用前准入一次模型请求；带估算的形式同时预留宿主的 Token 估算值 |
| `Controller.ReserveTool(ctx, key)` | 准入一次实际工具执行 |
| `Controller.RecordUsage` / `RecordEvidence` | 为已预留的键登记基本 Token 用量 / 带字段位图的用量证据 |
| `Controller.Remaining(ctx)` | 仍可预留的模型请求数（时点值）；挂池时取运行与池的较小值，池冻结时为 0 |
| `Controller.Frozen(ctx)` | 父池是否冻结（时点值）；未挂池时为 false |
| `Controller.Snapshot(ctx)` / `Attribution(ctx)` | 根汇总 / 按调用和按 Agent 的 `Self` 与 `Inclusive` 用量 |
| `WithUsageHook(ctx, hook)` / `UsageHook` / `UsageEvent` | 只读的逐尝试用量通知，可附带累计快照 |
| `WithUsageHookTimeout(ctx, d)` | 限制一次统计查询加钩子调用的耗时 |

## 行为说明

- 所有限额由调用方决定：0 表示不限制。`New` 拒绝空的 `RootKey` 或 `Version`、负数限额，以及设置了 `MaxReservedTokens > 0` 却没有 `TokenPolicyVersion` 的配置。
- 分支限额在同一本根账本内约束多 Agent 运行的某一条分支。`Config.LineageLimits` 是 `budget.LineageLimit` 列表：`Prefix` 是从根开始的 AgentID 路径，与 `usage.Lineage(ctx)` 比对；`MaxModelRequests`、`MaxReservedTokens`、`MaxAgentCalls` 约束该前缀下的全部调用（0 表示不限）。`MaxAgentCalls` 按子树内的 Agent 节点计数，包含前缀节点本身。兄弟分支互不影响，但根限额仍约束所有分支。超过分支限额返回 `budget.ErrLineageBudgetExceeded`，且不入账。分支设置 `MaxReservedTokens` 时，根必须同时设置 `MaxReservedTokens`。工具调用没有分支限额，不带 lineage 的调用不受分支限额约束，`Controller.Remaining` 也不计入分支限额。未设置 `IdentityConfig.AgentID` 的 Agent 在路径中记为 `anonymous`；匹配不到任何调用的前缀不起限制作用，运行结束时可调用 `Controller.UnmatchedLineage` 列出配置了但没有任何已登记调用匹配的前缀（通常是 AgentID 拼写错误）。
- 配置随持久账本保存，在 `RootKey` 的整个生命周期内不得改变。
- 超出请求数或工具调用次数限额时准入返回 `budget.ErrModelBudgetExceeded`；重复使用键返回 `budget.ErrReservationExists`。超过 `DeadlineUnixMilli` 后准入返回包装了 `context.DeadlineExceeded` 的错误。
- 设置了 `MaxReservedTokens` 时，`Reserve` 返回 `budget.ErrTokenEstimateRequired`，应改用 `ReserveEstimated`。预留从不退还，无论实际用量更少、调用被取消还是进程崩溃。
- `RecordUsage` 要求该键已预留；传 `nil` 登记未知用量。重复登记相同证据是幂等的；改变已知字段会报错。
- 持久预算的 `RootKey`、池键、预留键、工具键与 Agent 归属须为合法 UTF-8，否则构造返回 `KindInvalidConfig`、准入返回 `KindInvalidInput`；内存预算不作此要求。
- journal 回放时不应调用 `ReserveTool`；重试是新的执行，应使用新键。在持久 journal 下它要求持久控制器。
- 挂了 `WithParent` 时，运行与池都有余量才准入。超出池限额返回 `budget.ErrPoolBudgetExceeded`；`Pool.Freeze` 之后，凡有消耗的预留都返回 `budget.ErrBudgetFrozen`，已在跑的运行在下一次预留时停止；为已有预留登记用量不受影响。
- 池限额是累计额度，从不退还；需要按时间窗口计额时轮换 `PoolConfig.Key`（如租户加日期）。限额不持久化：每个进程按自己打开池时的限额检查，宿主可随时调高或调低；调低只拦截增长的维度。
- 内存控制器须挂 `NewPool` 的池，持久控制器须挂 `NewDurablePool` 的池。同一个池上的内存运行须用不同的 `RootKey`；持久运行 `RootKey` 相同即共用一份账本。持久运行恢复时须挂同一个池键，池键轮换后该运行不能续跑。池限 Token 时，运行须设 `MaxReservedTokens` 且 `TokenPolicyVersion` 与池相同；池的 `TokenPolicyVersion` 与限额一样不持久化，各进程须用同一版本打开持久池。
- 池记录每次运行的用量快照及单调递增的账本修订号。持久控制器与父池共用同一个 `durable.Store` 时，两者经 `SaveAll` 在同一后端事务内原子提交（同时校验双边租约）；分属不同 `Store` 时，单调修订号会以 `durable.ErrLeaseLost` 拒绝旧持有者的过期写入，并对同修订号并发写入保守取各维度最大值，防止池用量少计；池写入之后崩溃或运行写入失败只会多算：该运行随后第一次成功写入与它修订号相同，仍取最大值，第二次成功写入才纠正；期间多算的部分照样占用池额度，不再写入时一直保留到池键轮换。重放同一预留键返回 `budget.ErrReservationExists`，不扣池额度。挂池运行的每次写入都要拿池锁，持久池还要读写一条装着全部运行快照的记录，所以同一池的准入是串行的，开销随运行数增长；轮换池键可让这条记录保持小。
- `Controller` 可并发使用；持久控制器通过 Store 锁协调。`Remaining` 只是快照，准入由 `Reserve` 决定。
- 用量钩子在记账之后、账本锁之外同步执行，所用 context 脱离执行取消信号并受 `WithUsageHookTimeout` 约束（0 取 `constants.DefaultUsageHookTimeout`，负值被拒绝）。钩子必须支持并发调用并及时返回；其失败和 panic 不改变业务结果。钩子不是持久投递：应以 `Attribution` 为准核对。

## 另见

- [根预算、资源治理与运行诊断](../../docs/guides/EXECUTION_GOVERNANCE_CN.md#根预算)
- [可组合编排：根预算和用量](../../docs/guides/COMPOSABLE_ORCHESTRATION_CN.md#根预算和用量)
- [多 Agent 钩子与 Token 统计](../../docs/guides/MULTI_AGENT_USAGE_CN.md)
