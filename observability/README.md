# observability 可观测性

基于 OpenTelemetry 的追踪与指标，以及基于 Prometheus 客户端的指标。包含四组相互独立的能力：

| 能力 | 入口 | Tracer / 注册表 |
|---|---|---|
| Provider 追踪与 OTel 指标 | `TelemetryProvider`、`AgentTracer`、`AgentMetrics` | 追踪用 Provider 自有的 TracerProvider；指标用宿主安装的全局 MeterProvider |
| 包级追踪函数与分布式传播 | `StartAgentSpan` 等函数、`DistributedTracer`、`CrossServiceTracer` | OTel 全局 TracerProvider 与 propagator |
| Prometheus 指标（手动记录） | `GetMetrics`、`RecordAgentExecution` 等函数 | Prometheus 默认注册表（`promauto`）；内核不调用，由宿主自行记录 |
| Prometheus 指标（来自执行事件） | `NewObserverMetrics` | 宿主传入的 `prometheus.Registerer` |

`NewTelemetryProvider` 不会设置 OTel 全局 TracerProvider 与 MeterProvider；需要包级函数的 span 也导出时，由宿主调用 `otel.SetTracerProvider`。

## TelemetryProvider

```go
cfg := observability.DefaultTelemetryConfig()
cfg.ServiceName = "my-agent-service"
cfg.TraceEndpoint = "localhost:4317"

provider, err := observability.NewTelemetryProvider(cfg) // cfg 为 nil 时使用默认配置
if err != nil {
    return err
}
defer provider.Shutdown(context.Background())

tracer := observability.NewAgentTracer(provider, "my-agent")
metrics, err := observability.NewAgentMetrics(provider, "my-agent")
```

`DefaultTelemetryConfig()` 的主要取值：

| 字段 | 默认值 | 说明 |
|------|--------|------|
| `ServiceName` / `ServiceVersion` / `Environment` | `agent-service` / goagent 模块的版本（取不到时为 `dev`） / `development` | 写入 resource；`ServiceVersion` 应设为宿主服务自己的版本。`ResourceAttributes` 中的同名键优先于这三项 |
| `TraceEnabled` | true | |
| `TraceExporter` | `otlp` | `otlp` 为 OTLP gRPC 导出，`noop` 不导出；其他取值（含 `stdout`）返回 `KindInvalidConfig` 错误 |
| `TraceEndpoint` | `localhost:4317` | |
| `TraceSampleRate` | 1.0 | 只决定根 span；有父 span（含上游服务传入的）时沿用父级的采样决定 |
| `TraceInsecure` | true | 为 true 时 OTLP 走明文 gRPC；为 false 时走 TLS，按系统证书池校验。自行构造配置或从配置文件加载时未写该字段即为 TLS，连明文 collector 须写 `trace_insecure: true` |

方法：`GetTracer(name)`、`GetMeter(name)`、`ForceFlush(ctx)`、`Shutdown(ctx)`。`Shutdown` 只在首次调用时执行；重复或并发的调用等它完成（或自己的 ctx 到期）并返回同一结果。

导出前，span 文本中的非法 UTF-8 替换为 `?`，避免一个坏值让整批 span 导出失败。宿主自行安装的 TracerProvider 不经过这一步。

`TelemetryProvider` 只导出追踪，不创建 MeterProvider：`GetMeter` 取全局 MeterProvider 的 Meter。宿主用 `otel.SetMeterProvider` 安装自己的 MeterProvider 后，`AgentMetrics` 的数据由它导出；未安装时为 no-op。

## AgentTracer

```go
ctx, span := tracer.StartAgentSpan(ctx, "recommendation-engine", attribute.String("user_id", "123"))
defer span.End()

tracer.AddEvent(ctx, "search_started", attribute.String("algorithm", "cf"))
tracer.SetAttributes(ctx, attribute.Int("items_returned", 10))
if err != nil {
    tracer.RecordError(ctx, err)
}

// 在 span 中执行，fn 的错误自动记入 span
err = tracer.WithSpanContext(ctx, "find_recommendations", func(ctx context.Context) error {
    return findRecommendations(ctx)
})
```

领域 span：`StartAgentSpan`、`StartToolSpan`、`StartLLMSpan`、`StartMemorySpan`、`StartChainSpan`，通用的 `StartSpan`；另有 `SetStatus`、`SpanFromContext`、`ExecutionContext`、`GetTracer`。

## AgentMetrics（OTel）

```go
metrics.RecordRequest(ctx, 0.25, true, attribute.String("agent.name", "analyst"))
metrics.RecordLLMCall(ctx, "gpt-4", "openai", 500, 2.5, true)
metrics.RecordMemoryOperation(ctx, "store", "vector", 1024, 0.05, true)
metrics.IncrementActiveAgents(ctx, 1)
```

另有 `RecordAgentExecution`、`RecordToolCall`、`RecordChainExecution`、`RecordError`。

Agent 执行、模型、记忆和链调用共用 `agent.requests.total` 与 `agent.request.duration`，用标签 `operation.type`（`agent`、`llm`、`memory`、`chain`）区分；直接调用 `RecordRequest` 时不带该标签。

`RecordLLMCall` 的 token 数累加到计数器 `agent.llm.tokens.total`（标签 `llm.model`、`llm.provider`、`success`；不大于 0 时不记）。token 数、记忆大小与链步数不作标签，否则每个不同的数值都会新增一条时间序列；后两者不进入指标，需要时记在 `StartMemorySpan`、`StartChainSpan` 的 span 上。

两个耗时直方图以秒为单位，桶边界为 0.01 到 120 秒，宿主可用 MeterProvider 的 View 覆盖。

## 包级追踪与分布式传播

```go
ctx, span := observability.StartAgentSpan(ctx, "search-agent")
defer span.End()
observability.AddEvent(span, "cache_miss")
observability.RecordError(span, err)

// 跨服务：HTTP 头与消息元数据
cst := observability.NewCrossServiceTracer("api-gateway")
httpCtx, httpSpan := cst.TraceHTTPRequest(ctx, req) // 把追踪上下文注入 req.Header
resp, err := http.DefaultClient.Do(req)
if err == nil {
    _ = cst.TraceHTTPResponse(httpCtx, resp) // 只记录状态码
}
httpSpan.End()

_, msgSpan, carrier := cst.TraceMessage(ctx, "orders.created", payload)
headers := carrier.GetMetadata() // 随消息发送
msgSpan.End()
```

`TraceHTTPRequest` 与 `TraceMessage` 返回的 span 由调用方结束，未结束的 span 不会导出。

其余函数：`StartToolSpan`、`StartRemoteAgentSpan`、`AddAttributes`。`DistributedTracer`（`NewDistributedTracer()`）提供 `InjectContext`、`ExtractContext`、`StartRemoteSpan`，载体可用 `NewHTTPCarrier(http.Header)` 或 `NewMessageCarrier(map[string]string)`。

属性构造：`AgentAttributes`、`ToolAttributes`、`LLMAttributes`、`MemoryAttributes`、`ErrorAttributes`。

## 来自执行事件的 Prometheus 指标

`ObserverMetrics` 是 `observe.Observer`：把内核已经发出的执行事件汇总成 Prometheus 指标，不需要在业务代码里手动记录。注册表由宿主提供，不使用默认注册表。

```go
reg := prometheus.NewRegistry()
metrics, err := observability.NewObserverMetrics(reg)
if err != nil { /* 同一注册表上重复创建等 */ }
ctx = observe.WithObserver(ctx, metrics) // 或放在 observe.AsyncObserver 之后（它会把丢弃数作为 events_dropped 事件上报，驱动 goagent_events_dropped_total）
http.Handle("/metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
```

| 指标 | 标签 | 含义 |
|---|---|---|
| `goagent_calls_total` | `kind`（agent、tool、model）、`name`、`outcome` | 已结束的生命周期；`outcome` 为 ok、replayed、waiting、canceled、deadline、attention、panic、error |
| `goagent_call_duration_seconds` | `kind`、`name` | 耗时直方图；重放的生命周期不计时 |
| `goagent_inflight` | `kind` | 已开始未结束的生命周期；上游丢弃事件后重新计数，只含之后开始的，丢弃时仍在执行的不计入 |
| `goagent_model_tokens_total` | `provider`、`model`、`type`（prompt、completion、cached、reasoning） | 提供方报告的 token；重放、无效证据和提供方没报告的字段不计 |
| `goagent_events_total` | `type` | 其余事件（缓存命中、工具被过滤、钩子失败放行等）按类型计数 |
| `goagent_events_dropped_total` | 无 | 上游异步观察者报告丢失的事件数 |

`name` 对 agent 是 `AgentID`（未设置为 `anonymous`），对 tool 是事件路径的最后一段，model 没有稳定名字用 `-`。运行、会话和调用的标识永远不作标签。每个标签最多 128 个不同的值、每个值最多 128 字节，超出的值合并为 `other`，错误或模型返回的名字不会让序列数无限增长。只读事件的有界字段，不含输入、输出和供应方错误原文。

## Prometheus 指标（手动记录）

```go
observability.RecordAgentExecution("search-agent", "search-service", "success", time.Since(start))
observability.RecordToolCall("web-search", "search-agent", "success", duration)
observability.UpdateServiceInstances("payment-service", 5, 5)

observability.IncrementConcurrentExecutions()
defer observability.DecrementConcurrentExecutions()
```

指标在首次 `GetMetrics()` 时注册到 Prometheus 默认注册表，由宿主通过 `promhttp` 暴露：`agent_executions_total`、`agent_execution_duration_seconds`、`agent_errors_total`、`tool_calls_total`、`tool_call_duration_seconds`、`tool_errors_total`、`remote_agent_calls_total`、`remote_agent_call_duration_seconds`、`remote_agent_errors_total`、`service_instances_total`、`healthy_instances_total`、`concurrent_executions`。宿主已在默认注册表上占用其中某个名字时，每次调用都以注册错误 panic；应在启动时先调用一次 `GetMetrics()`，尽早暴露冲突。标签值中的非法 UTF-8 替换为 `?`。其余函数：`RecordAgentError`、`RecordToolError`、`RecordRemoteAgentCall`、`RecordRemoteAgentError`。

## 代码结构

```text
observability/
├── telemetry.go            # TelemetryProvider
├── utf8_exporter.go        # 导出前替换非法 UTF-8
├── tracer.go               # AgentTracer
├── agent_metrics.go        # AgentMetrics（OTel）
├── tracing.go              # 包级追踪函数
├── tracing_distributed.go  # DistributedTracer、CrossServiceTracer、载体
├── metrics.go              # Prometheus 指标（手动记录）
├── observer_metrics.go     # ObserverMetrics：来自执行事件的 Prometheus 指标
```

## 扩展阅读

- [core](../core/README.md) - Agent 接口
