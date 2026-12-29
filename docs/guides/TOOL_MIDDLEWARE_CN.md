# 工具中间件

[English](TOOL_MIDDLEWARE.md) | [中文](TOOL_MIDDLEWARE_CN.md)

工具调用的横切逻辑有两层：

| 层 | 入口 | 适用 |
|---|---|---|
| 单个工具的包装 | `middleware.Wrap` + `tools/middleware` | 日志、结果缓存、限流等与调用方无关的逻辑 |
| Dispatcher 管线 | `tools.DispatchConfig.Pipeline`（`tools.Pipeline`） | 模型可见调用的准入、审批、硬性拒绝、执行包装与结果后处理；与调用日志、恢复、并发和超时一起工作 |

## middleware.Wrap

```go
import (
    "time"

    "github.com/kart-io/goagent/cache"
    "github.com/kart-io/goagent/interfaces"
    "github.com/kart-io/goagent/tools"
    "github.com/kart-io/goagent/tools/middleware"
)

ownedCache := cache.NewSimpleCache(10*time.Minute)
defer ownedCache.Close()
wrapped := middleware.Wrap(calculator,
    middleware.Logging(),                          // 最外层
    middleware.Caching(
        middleware.WithResultCache(ownedCache),
        middleware.WithTTL(10*time.Minute),
        middleware.WithReadOnlyTools(calculator.Name()),
    ),
    middleware.RateLimit(middleware.WithQPS(10), middleware.WithBurst(5)), // 最内层
)
output, err := wrapped.Invoke(ctx, &interfaces.ToolInput{Args: map[string]any{"a": 1, "b": 2}})
```

`middleware.Wrap(tool, middlewares ...middleware.ToolMiddlewareFunc)` 按洋葱模型包装，第一个函数在最外层。`Logging`、`Caching`、`RateLimit` 返回同一种强类型函数；需要保留对象以读取统计时显式传 `NewCachingMiddleware(...).Wrap` 或 `NewRateLimitMiddleware(...).Wrap`。对象或其他任意类型不能作为参数通过编译；中间件函数为 nil 或返回 nil 调用器时，`Wrap` 以 `errors.KindInvalidConfig` 错误 panic。
不传中间件时返回原工具。包装结果是 `*middleware.WrappedTool`，实现 `interfaces.Tool`、`Unwrap()` 与 `interfaces.DescribedTool`（`Descriptor()` 原样转发原工具的 `ToolMetadata`，含 `Timeout`、`ConcurrentSafe`、`ReturnArgErrors`、`Interruptible`、`IntentVersion`），自身不实现原工具的行为接口（`DurablePolicyProvider`、`DurableCallPolicyProvider`、`interfaces.ValidatableTool`、`tools.ReconcilableTool`）。Dispatcher 与 `InputValidator` 会沿 `Unwrap()` 找到这些接口并直接调用原工具：包装不会去掉这些行为，这些调用也不经过中间件。

### 内置中间件

**Logging**：`Logging(opts...)`（或 `NewLoggingMiddleware(opts...).Wrap`），默认经 `logging.Default()`（`core/logging`）输出，每次调用时解析为 `slog.Default()`，即输出到宿主配置的默认 slog logger，记录工具名、CallerID、TraceID 与耗时；参数与结果常含用户数据和凭证，默认不记录，分别用 `WithInputLogging`、`WithOutputLogging` 开启。其他选项：`WithContextLogger`、`WithMaxArgBytes`（默认 1024 字节，超出截断）。计时留在每次调用的局部变量，不修改业务输入；成功返回时写入 `Metadata["execution_time"]`。错误及部分结果原样传递（日志里的错误文本会去掉 URL 查询串与凭证），空输入和空输出也不会被日志包装改写。

**Caching**：`Caching(opts...)`（或 `NewCachingMiddleware(opts...).Wrap`，后者的 `GetStats()` 返回命中/未命中次数）。

- 默认缓存 `cache.NewSimpleCache(TTL, cache.WithoutBackgroundCleanup(), cache.WithMaxEntries(MaxEntries))`（无后台协程）。TTL 与容量属于调用方策略：0 表示不过期、不限条目；要保持 v0.60 之前的默认请传 `WithTTL(5*time.Minute)` 与 `WithCacheMaxEntries(constants.DefaultMiddlewareCacheCapacity)`；键按 `tools.WithSessionID` 的会话与 `ToolInput.CallerID` 隔离，`WithCacheKeyFunc` 只决定作用域内的键；选项 `WithResultCache(middleware.ResultCache)`、`WithTTL`、`WithCacheMaxEntries`、`WithCacheKeyFunc(func(toolName string, args map[string]any) string)`、`WithCacheContextLogger`。
- 默认键 `tool:<name>:<sha256(参数JSON) 的完整十六进制摘要>`，忽略 `__` 开头的参数；参数无法序列化或含非法 UTF-8 的调用不缓存；键前自动加会话与 CallerID 的哈希前缀。
- 只缓存宿主在 `WithReadOnlyTools` 中按名称列出的工具；工具自报的 `ReadOnly` 不采信，因为命中会跳过工具。其他工具的调用直接透传；既无会话 ID 也无 `CallerID` 的调用同样不走缓存。透传的调用不计入命中或未命中。
- 只缓存 `err == nil` 且 `Success=true` 的结果（不含 `__` 开头的元数据）。命中时不调用内层，返回副本并设置 `Metadata["cache_hit"]=true`、`Metadata["cached"]=true`；未命中且写入时设置 `cache_hit=false`、`cache_stored=true`。

**RateLimit**：`RateLimit(opts...)`，基于 `golang.org/x/time/rate` 令牌桶。默认 10 QPS、突发 20、全局共享、不等待；选项 `WithQPS`、`WithBurst`、`WithPerToolRateLimit()`（按工具名独立限流）、`WithWaitTimeout`（大于 0 时最多等待这么久取令牌）、`WithRateLimitContextLogger`。拒绝时返回类型为 `errors.KindRateLimited` 的可重试错误，可用 `errors.IsKind(err, errors.KindRateLimited)` 判断；等待令牌期间调用方 context 结束时返回该 context 的错误，不计入拒绝数。

缓存放在限流外层时，命中不消耗限流额度。

### 自定义

```go
func Audit(log func(string, ...any)) middleware.ToolMiddlewareFunc {
    return func(tool interfaces.Tool, next middleware.ToolInvoker) middleware.ToolInvoker {
        return func(ctx context.Context, input *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
            log("tool start", "tool", tool.Name())
            output, err := next(ctx, input)
            log("tool end", "tool", tool.Name(), "error", err)
            return output, err
        }
    }
}
```

## Dispatcher 管线

经 `Dispatcher.Tools()` 交给模型的调用与 `Dispatcher.Invoke`/`AsRunnable` 的宿主调用都按 PreHook → 审批 → Guard → Around（含超时）→ 工具 → PostHook 执行；参数不合法的调用不进入管线。

```go
dispatcher, err := tools.NewDispatcher(registry, tools.DispatchConfig{
    Pipeline: &tools.Pipeline{
        Guards: []tools.Guard{func(ctx context.Context, call *tools.Call) string {
            if call.Tool == "delete_order" && call.CallerID == "" {
                return "缺少调用身份"
            }
            return ""
        }},
        Around: []tools.Around{func(ctx context.Context, call *tools.Call, next func(context.Context) (*interfaces.ToolOutput, error)) (*interfaces.ToolOutput, error) {
            start := time.Now()
            out, err := next(ctx)
            log.Printf("%s %s", call.Tool, time.Since(start))
            return out, err
        }},
    },
})
```

| 阶段 | 类型 | 作用 |
|---|---|---|
| `Pre` | `PreHook` → `PreDecision` | `PreAllow`/`PreDeny`（交还模型修订）/`PreAsk`（交给 `Approver`）/`PreStop`（终止运行）/`PreSubstitute`（改调另一个工具，持久重试策略按替代工具判定）；全部执行后按 Stop > Deny > Substitute > Ask > Allow 聚合 |
| `Approver` | `Approver`/`ApproverFunc` | 宿主实现的人工审批；`ApprovalTimeout` 为 0（默认）表示不超时，只受调用 ctx 约束，`GrantTTL` 限制会话级授权有效期 |
| `Guards` | `Guard` | 只能拒绝，返回非空原因即以 `tools.Rejected` 交给模型；审批也无法越过 |
| `Around` | `Around` | 洋葱式包住工具执行，计入单次超时 |
| `Post` | `PostHook` → `PostDecision` | 替换结果（`Replace`）或追加上下文（`AdditionalContext`）；也处理被拒绝的结果 |

`Call.Args` 只读。准入阶段（Pre、审批、Guard）在操作日志之外执行，拒绝结果与执行结果一样写入日志；持久运行回放已完成的调用时直接返回日志中的结果，不再经过准入、Around 或包在 Dispatcher 内部的工具包装（含 `middleware.Wrap`）。授权（`DispatchConfig.Authorize`）、并发、排队与超时见[执行治理](EXECUTION_GOVERNANCE_CN.md#dispatcher-的两阶段准入)，日志与恢复见[原生编排](NATIVE_ORCHESTRATION_CN.md#工具调用级日志与恢复)。

## 参考

- 源码：`tools/middleware/`（`Wrap` 在 `wrap.go`）、`tools/pipeline.go`、`tools/dispatcher.go`
- [缓存指南](CACHING_GUIDE_CN.md)

具有 `Wrap(interfaces.Tool, ToolInvoker) ToolInvoker` 方法的中间件对象须显式传入其 `Wrap`，如 `middleware.Wrap(tool, logging.Wrap)`。装配入口只接受 `ToolMiddlewareFunc`，其它类型由编译器拒绝；函数为 nil 或返回 nil 调用器时，`Wrap` 以 `errors.KindInvalidConfig` 错误 panic。原工具可选能力仍须按前述约束显式装配。
