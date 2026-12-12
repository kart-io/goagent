# 宿主标准接入

[English](HOST_INTEGRATION.md) | [中文](HOST_INTEGRATION_CN.md)

`execution.Scope` 组合宿主已有的执行身份、会话、日志、预算、期限与观察者，不创建新的运行引擎，只负责装配。

## 构建与运行

完整可运行代码见 [离线示例](../../examples/execution-scope/main.go)，不需要模型密钥：

```bash
go run ./examples/execution-scope
```

典型顺序是 `execution.NewScope(config)` → `scope.Bind(requestCtx)` → `spec, err := execution.ConfigureSpec(spec, scope, agentID)` → `agent, err := builder.Build(runCtx, spec)` → `agent.AsRunnable().Invoke/Stream(runCtx, input)`。每一步都检查错误，并对 Bind 返回的取消函数使用 defer。在处理器或钩子内部，可通过 `execution.FromContext(ctx)` / `execution.MustFromContext(ctx)` 读取已绑定的 Scope，并通过 `execution.Report(ctx, err)` 上报边界错误。

`builder.Build(ctx, spec)` 一次性校验完整 `builder.Spec`，拒绝 nil、已取消和已超时上下文，并在返回前再次检查取消。框架不能强制中断忽略上下文的同步实现；宿主应使用支持上下文的存储。

## 身份与恢复

- `Config.RunID` 必填且无首尾空白；Budget 的 RootKey 必须与 RunID 一致。恢复时保留 RunID、agentID、预算版本和配置。
- SessionID 为空时使用 RunID；显式 SessionID 作为宿主会话身份保留。多个运行可以共享会话，宿主仍须协调不同 Agent 实例对同一会话的并发写入。
- `execution.ConfigureSpec` 在返回的 `builder.Spec` 上设置会话与持久作用域，之后不要另行覆盖这些身份。工作流的 `RunRequest.RunID` 使用 `scope.RunID()`；节点执行键继续由图派生，不能全部替换成根 RunID。
- `observe.RunIDFromContext(ctx)` 可以读取观察身份。Bind 检查已有执行键、会话、观察身份和预算冲突。

每次 Bind 使用新的宿主请求上下文；不要重用上次已绑定的上下文。任何预绑定 Journal 都会被拒绝，包括没有执行键的 Journal；这防止宿主请求误继承其他运行的日志。已有匹配的裸身份及同一预算控制器可接受。

## 资源与期限

`Config` 可选 Journal、Budget、Timeout、Observer、Tracer。绑定 Journal 时如同时使用预算，预算必须持久化；仅使用 Journal 不强制创建预算。Scope 不关闭 Store、Observer 或 Tracer，宿主负责这些资源的共享与关闭。未显式配置 Observer/Tracer 时继承父上下文。Scope 只取消派生上下文，实际期限取父上下文、Scope Timeout 与预算期限中最早者。

Scope 不提供跨进程调度、分布式会话互斥或自动副作用补偿；多实例共享持久运行需要支持租约的 Store（如 goagent-contrib 的 `durable/pgstore`）。持久审批与恢复由现有 Runner、工作流和 Dispatcher 负责；其行为见 [执行治理](EXECUTION_GOVERNANCE_CN.md)。恢复集成测试见 [execution/integration_test.go](../../execution/integration_test.go)，覆盖审批暂停、执行后检查点失败、重建恢复与完成回放，并验证副作用和预算不重复。

## 持久化分工

Builder 的持久化入口各管一件事，不能相互替代：

| 关注点 | 入口 | 行为 |
|---|---|---|
| 运行中途崩溃恢复 | Scope 的 Journal 与 `Identity.DurableScope` | 记录模型与工具调用，以同一执行键恢复时回放已完成操作 |
| 对话历史 | `Context.SessionLog` | 历史从会话日志推导；SessionLog 可同时作为 durable 日志（`session.DurableStore`） |
| 轮次之间的业务状态 | `Spec.State` | 默认只在进程内保留；`Context.SessionState` 让状态随会话日志跨进程恢复，否则由宿主持久化，或作为经 `workflow.Graph[T].CompileDurable` 编译的图的状态 |

持久日志只回放操作结果，不保存 `Spec.State` 的状态。

## 开销与验收

实测报告 保存三种预算模式、10/100/1000 操作矩阵、固定账本微基准与原始数据。探针可独立运行：

```bash
go run ./evaluation/executionbench/cmd/run -operations=10,100,1000 -modes=none,memory,file -timeout=10m
```

这是本机合成负载，文件模式只包含预算持久化，没有真实模型、工具日志或业务服务。接入真实服务后仍须验证典型任务的延迟、取消、恢复、预算和资源生命周期。

## 受治理工具流

需要显式授权和有限根预算、准入与排队时，使用 `execution.NewGovernedSpec`，并在同一个 `scope.Bind` 下构建并执行；工具通过 `Spec.Dispatcher` 统一提供，禁止混入 `Spec.Tools`。它返回 `builder.Spec` 和静态治理报告，不建立新运行引擎或接管资源。见[完整指南](EXECUTION_ACCEPTANCE_CN.md#标准治理装配)与[离线示例](../../examples/execution-governed/main.go)。

## 日志

goagent 通过 `logging.Logger`（`core/logging`）写日志，方法与 `*slog.Logger` 的带 ctx 方法一致。`*slog.Logger` 以及内嵌它的日志器（如 [kart-io/slogx](https://github.com/kart-io/slogx) 的 `*slogx.Logger`）都可以直接传入。库本身不依赖 slogx，由宿主在入口处初始化：

```go
logger, cleanup, err := slogx.Init(os.Stdout, slogx.Config{ /* 级别、格式、OTLP 地址 */ })
if err != nil {
	return err
}
defer cleanup()

spec.Identity.Logger = logger
agent, err := builder.Build(runCtx, spec)
```

可运行的完整示例见 [examples/logging/slogx](../../examples/logging/slogx/)。建议使用 slogx v0.2.2 及以上：v0.2.0 固定的 OpenTelemetry 日志 SDK 与 goagent 无法一起编译，v0.2.1 仍会给运行事件的 ERROR 记录附加 goagent 内部调用栈。

- `Identity.Logger` 把一次执行的每个 observe 事件（Agent、模型调用、重试、工具调用、缓存、用量）写成一条结构化日志，`execution.Scope` 已绑定的观察者照常收到事件。日志只含身份、耗时和错误类别，不含输入、输出和提供方错误原文。执行失败记为 Error，取消和重试记为 Warn，生命周期结束记为 Info，开始、用量和缓存命中记为 Debug。嵌套 Agent 由最外层带 Logger 的 Agent 记录整次执行。
- 没拿到日志器的代码写入 `logging.Default()`，它每次调用时读取 `slog.Default()`；`slogx.Init` 会设置它，因此 Builder 的告警，以及 `core/middleware.NewLoggingMiddleware(nil)` 与 `tools/middleware.NewLoggingMiddleware()` 的默认输出都跟随宿主配置。
- `execution.Config.Logger` 在 `Scope.Bind(ctx)` 时自动通过 `observe.AddLogObserver` 挂载日志观察者，直接覆盖工作流等非 Builder 事件来源，并与 `builder.IdentityConfig.Logger` 自动去重。未绑定 Scope 时可手动调用 `observe.AddLogObserver(ctx, logger)`（或 `observe.AddObserver(ctx, observe.NewLogObserver(logger))`）。工具中间件使用 `WithContextLogger`、`WithCacheContextLogger`、`WithRateLimitContextLogger`。
