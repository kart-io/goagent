# observability Bug 审核

- 范围：`observability/` 全部 9 个非测试文件（1301 行，没有子目录）；`core/observe`、`core/durable`、`builder` 只读，不定级
- 代码版本：审核期间 HEAD 从 `374d2cf3` 前进到 `7f37d620`，两者之间 `observability/` 无差异
- 复现草稿：`/private/tmp/claude-501/s/187260844782/scratchpad/observability/`（`zz_hunt_test.go`、注入表 `o.json`），可能被清理，关键代码摘录在下文
- 运行方式：`go test -overlay=<草稿目录>/o.json -count=1 -v -run '^TestHunt...$' ./observability/`，每个用例单独一个进程
- 包内现有测试：`go test -race -count=1 ./observability/` 通过

## 结论

> 主会话复核（12-28-2026 22:41:49）：11 条均已重跑复现并对照源码，成立；定级不变。

P0×0、P1×0、P2×5、P3×6，存疑 0。11 条均已复现。

非测试代码没有导入本包（已知事项 O-04），所以这些问题只影响直接使用本包的宿主，不影响内核主流程。

1. observability-02：并发调用 `Shutdown` 时，后到的一次会关掉连接，前一次尚未导出的 span 丢失，而两次都返回 nil。
2. observability-04：`RecordLLMCall` 把 token 数当标签，序列数随调用增长；到 SDK 上限后，其他 agent 的指标也失去标签。
3. observability-01：在默认配置上把 `Environment` 改成 `production`，导出的仍是 `development`。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `observability/telemetry.go` | 268 | 是 | observability-01、02、03 |
| `observability/tracer.go` | 148 | 是 | observability-05、06 |
| `observability/tracing.go` | 52 | 是 | observability-05 |
| `observability/tracing_distributed.go` | 177 | 是 | observability-07 |
| `observability/execution.go` | 13 | 是 | 无 |
| `observability/attributes.go` | 29 | 是 | 无 |
| `observability/metrics.go` | 202 | 是 | observability-09 |
| `observability/agent_metrics.go` | 171 | 是 | observability-04、05、08 |
| `observability/observer_metrics.go` | 241 | 是 | observability-10 |

`observability/README.md` 也已通读，对应 observability-11。测试文件用于了解约定，不计入上表：4 个逐行读过，其余只浏览。

## 发现

### observability-01 默认配置改 `Environment` 不生效，导出的环境仍是 development

- 严重度：P2
- 证据级别：已复现
- 位置：`observability/telemetry.go:67-69`（默认自定义属性）、`:103-120`（后写的自定义属性覆盖前者）
- 触发条件：按 README 的用法取 `DefaultTelemetryConfig()` 再改字段，只改 `Environment`。
- 预期：README 写明 `Environment` 写入 resource，应导出 `production`。
- 实际：默认的 `ResourceAttributes["deployment.environment"]="development"` 覆盖了它，且没有任何报错。生产 span 被归到开发环境。
- 复现：

```go
cfg := DefaultTelemetryConfig()
cfg.TraceExporter = "noop"
cfg.Environment = "production"
p, _ := NewTelemetryProvider(cfg)
v, _ := p.resource.Set().Value("deployment.environment")
assert.Equal(t, "production", v.AsString())
```

```text
expected: "production"
actual  : "development"
--- FAIL: TestHuntEnvironmentOverridden
```

- 修复方向：从默认 `ResourceAttributes` 中去掉这一项，由 `Environment` 单独决定。

### observability-02 并发 `Shutdown` 会丢失未导出的 span，且两次都返回 nil

- 严重度：P2（需要两次关闭重叠，例如信号处理与 `defer` 同时触发）
- 证据级别：已复现
- 位置：`observability/telemetry.go:223-244`
- 触发条件：第一次 `Shutdown` 正在导出剩余 span 时，另一个协程再次调用 `Shutdown`。
- 预期：代码注释写明“连接最后关闭：tracer provider 关闭时还要经它导出剩余的 span”。后一次调用应等待前一次完成，或至少不关闭连接。
- 实际：SDK 的 `TracerProvider.Shutdown` 在冲刷前就置位关闭标记，第二次调用立即返回 nil，随后本包取走并关闭 gRPC 连接，第一次的导出全部失败。`connMu` 只保护字段，不保证先后。第一次也返回 nil，宿主无从得知丢失。
- 复现：本机 gRPC 假 collector 的首个 `Export` 阻塞；结束 1500 个 span 后关闭，放行后统计收到的数量。对照组只关闭一次，收到全部 1500 个，用例通过。

```text
第二次 Shutdown: err=<nil> 用时=0s 此时收到 span=0
traces export: exporter export timeout: rpc error: code = Canceled desc = grpc: the client connection is closing   （共 3 次）
第一次 Shutdown: err=<nil>
expected: int(1500)
actual  : int64(512)
    --- PASS: 对照：只关闭一次 (0.21s)
    --- FAIL: 首个关闭导出期间再次关闭 (30.00s)
```

  第一次关闭还因此多等了约 30 秒（每批一次 10 秒导出超时）。

- 修复方向：把整个关闭过程串行化，后到的调用等待首次完成并得到同一结果，等待期间仍响应自己的 `ctx`。

### observability-03 采样器忽略上游的采样决定，跨服务链路残缺

- 严重度：P2
- 证据级别：已复现
- 位置：`observability/telemetry.go:151-155`
- 触发条件：经 `NewDistributedTracerWith(provider.TracerProvider(), ...)`，或把该 Provider 设为全局后，用 `StartRemoteSpan` 接续上游链路，且上游的采样决定与本地按比率算出的不同。
- 预期：沿用 `traceparent` 中的采样标记。SDK 默认采样器是 `ParentBased(AlwaysSample)`，`TraceIDRatioBased` 的 godoc 也说明要尊重父级标记须作为 `ParentBased` 的委托。
- 实际：直接使用 `AlwaysSample` 或 `TraceIDRatioBased`。上游未采样时仍导出，得到没有父节点的 span；上游已采样时可能丢弃，链路中断。
- 复现（节选）：

```go
dt := NewDistributedTracerWith(p.TracerProvider(), nil)
_ = dt.InjectContext(trace.ContextWithSpanContext(ctx, parent), carrier)
_, s := dt.StartRemoteSpan(context.Background(), "处理消息", carrier)
assert.Equal(t, parent.IsSampled(), s.SpanContext().IsSampled())
```

```text
上游未采样_本地率1.0：expected: false  actual: true   traceparent=00-ff01...0e0f-0100000000000000-00
上游已采样_本地率0.1：expected: true   actual: false  traceparent=00-ff01...0e0f-0100000000000000-01
```

- 证伪尝试：各服务使用相同比率且都按 TraceID 判定时结果一致，不会出错；比率不同或上游用其他策略时出错。
- 修复方向：用 `sdktrace.ParentBased(...)` 包住现有采样器。

### observability-04 token 数、字节数作为标签，序列数随调用增长并挤掉其他指标

- 严重度：P2
- 证据级别：已复现
- 位置：`observability/agent_metrics.go:144-152`（`llm.tokens`）、`:155-162`（`memory.size`）；经 `RecordRequest`（`:98-107`）写入 `agent.requests.total` 与请求时长直方图
- 触发条件：正常使用 `RecordLLMCall`，每次 token 数不同。
- 预期：标签取值有界；一个指标的写入不影响其他 agent 的统计。
- 实际：每个不同的 token 数产生一个新序列。达到 SDK 默认上限 2000 后，新的标签组合全部并入 `otel.metric.overflow`，包括之后首次出现的 agent。token 总量也无法由指标求和得到。
- 复现：`ManualReader` 下调用 3000 次 `RecordLLMCall`（token 数各不相同），再调用一次 `RecordAgentExecution("客服", ...)`：

```text
序列数=2000 overflow=1002 客服=0
Error: "2000" is not less than or equal to "2"
expected: int(1)   actual: int64(0)      （agent.name=客服 的请求数）
```

- 附带影响：LLM、内存和链操作都计入描述为 "Total number of agent requests" 的 `agent.requests.total`，不按标签过滤时总数偏大。
- 修复方向：token 数与字节数改用独立的计数器或直方图记录数值，不作标签；LLM、内存操作使用各自的计数指标。

### observability-05 直接向调用方的变参切片追加，并发时 span 带上别人的名字

- 严重度：P2（需要多协程共用一个有剩余容量的属性切片）
- 证据级别：已复现（含 `-race`）
- 位置：`observability/tracer.go:60,66,72,78,84`、`observability/tracing.go:16,22,28`、`observability/agent_metrics.go:100,111`
- 触发条件：宿主构造公共属性切片，多个协程以 `shared...` 传入 `StartAgentSpan` 等函数，且切片容量大于长度。
- 预期：不修改调用方的底层数组。
- 实际：`attrs = append(attrs, ...)` 写进共享的底层数组，各协程互相覆盖名字。
- 复现（4 个协程各开 20000 个 span）：

```go
shared := append(make([]attribute.KeyValue, 0, 4), attribute.String("tenant", "华东"))
_, s := tr.StartAgentSpan(ctx, name, shared...) // 随后检查 agent.name == name
```

```text
Should be zero, but was 15454      （agent.name 错误的 span 数，共 80000）
-race：WARNING: DATA RACE ... observability/tracer.go:60   （共报告 2 处）
```

- 证伪尝试：单协程依次调用不出错，因为 SDK 会在返回前复制属性。`agent_metrics.go` 的两处写法相同，但只读了代码，没有单独复现。
- 修复方向：追加前复制，例如 `append(slices.Clip(attrs), ...)`。

### observability-06 `AgentTracer.RecordError(ctx, nil)` 空指针 panic

- 严重度：P3
- 证据级别：已复现
- 位置：`observability/tracer.go:46-50`
- 触发条件：错误为 nil 时调用，ctx 中没有 span 也会触发。
- 预期：与包级 `RecordError`（`observability/tracing.go:37-42`，判 nil 且有测试）一致，不做任何事。
- 实际：`err.Error()` 触发 panic。
- 复现：包级函数通过，方法失败：

```text
Panic value: runtime error: invalid memory address or nil pointer dereference
    observability/tracer.go:49
```

- 修复方向：开头判 nil 返回。

### observability-07 `TraceHTTPRequest` 遇到 `Header` 为 nil 的请求会 panic，并留下未结束的 span

- 严重度：P3
- 证据级别：已复现
- 位置：`observability/tracing_distributed.go:152-155`
- 触发条件：请求用 `&http.Request{Method:..., URL:...}` 字面量构造，并且宿主已安装全局 TracerProvider 与 propagator。
- 预期：标准库客户端接受这种请求（同一用例中 `http.DefaultClient.Do` 成功），追踪函数不应让它崩溃。
- 实际：span 开启后向 nil map 写入而 panic，span 没有返回给调用方，无法结束。

```text
Panic value: assignment to entry in nil map
started=1 ended=0
```

- 修复方向：注入前若 `req.Header == nil` 则初始化，与 `NewMessageCarrier(nil)` 的处理一致。

### observability-08 以秒计的时长直方图使用毫秒量级的默认桶

- 严重度：P3（宿主可用 View 覆盖）
- 证据级别：已复现
- 位置：`observability/agent_metrics.go:66-79`
- 触发条件：宿主安装默认配置的 MeterProvider，使用 `AgentMetrics`。
- 预期：直方图能区分常见的调用时长。
- 实际：单位声明为 `s`，但没有设置桶边界，SDK 默认桶第一个正边界就是 5。5 秒以内的调用都在同一个桶，分位数没有意义。
- 复现（记录 0.01、0.1、0.5、1、2、4.9 秒）：

```text
bounds=[0 5 10 25 50 75 100 250 500 750 1000 2500 5000 7500 10000]
counts=[0 6 0 0 0 0 0 0 0 0 0 0 0 0 0 0]
```

- 修复方向：用 `metric.WithExplicitBucketBoundaries` 设置秒级边界。

### observability-09 手动记录函数会在业务路径上 panic

- 严重度：P3
- 证据级别：已复现
- 位置：`observability/metrics.go:42-143`（注册）、`:147-201`（各 `Record*` 函数）
- 触发条件（两种，互相独立）：
  1. 宿主已在 Prometheus 默认注册表中注册了同名指标。本包的名字很通用，如 `tool_calls_total`、`concurrent_executions`。
  2. 标签值不是合法 UTF-8，例如按字节截断的中文名。
- 预期：记录指标不应使业务调用崩溃。`ObserverMetrics` 已处理非法 UTF-8，注册冲突则以错误返回。
- 实际：
  1. 首次 `GetMetrics` 在 `sync.Once` 内 panic。即使被上层恢复，`Once` 也已完成而 `metricsInstance` 仍为 nil，之后每次记录都空指针 panic。
  2. `WithLabelValues` 直接 panic。

```text
第一次: a previously registered descriptor with the same fully-qualified name as Desc{fqName: "concurrent_executions", ...
第二次: runtime error: invalid memory address or nil pointer dereference

RecordToolCall("查询订单"[:4], ...)：Panic value: label value "查\xe8" is not valid UTF-8
```

- 修复方向：注册冲突时保留可用的（未注册的）指标实例并报告错误；标签值先用 `strings.ToValidUTF8` 处理。

### observability-10 重放的失败模型调用仍计入时长直方图

- 严重度：P3
- 证据级别：已复现
- 位置：`observability/observer_metrics.go:153`（只排除 `outcome == "replayed"`）、`:175-189`（`outcomeOf` 不看 `e.Replayed`）
- 触发条件：开启持久日志，某次模型调用失败后，宿主用同一执行键重新进入。
- 预期：README 写明 `goagent_call_duration_seconds` 中“重放的生命周期不计时”。
- 实际：失败的重放发出 `model_error` 且 `Replayed=true`，时长约为 0，被当作正常样本计入，拉低平均值与分位数。
- 路径：`core/durable/operation.go:454` 置 `Replayed` 并返回错误 → `builder/model_call.go:96` `endModel(resultErr, replayed)` → `ObserverMetrics.lifecycle`。
- 复现：经 `builder.Build` 构建 agent，模型客户端约 300ms 后返回错误，同一执行键调用 4 次：

```text
model_error Replayed=false ErrorKind=execution Duration=328ms
model_error Replayed=true  ErrorKind=attention Duration=0s     （共 3 次）
model 直方图 count=4 sum=0.328 实际请求=1
expected: int(1)   actual: uint64(0x4)
```

- 修复方向：计时条件改为 `!e.Replayed && outcome != "replayed"`。

### observability-11 README 的分布式示例不结束 span，照抄则这些 span 不会导出

- 严重度：P3（文档示例）
- 证据级别：已复现
- 位置：`observability/README.md` “包级追踪与分布式传播”一节的示例；`TraceHTTPRequest`、`TraceMessage` 见 `observability/tracing_distributed.go:151-177`
- 触发条件：照抄示例。
- 预期：示例产生的 span 都能导出。
- 实际：`defer span.End()` 在执行时已绑定第一个 span，之后 `ctx, span = cst.TraceHTTPRequest(...)` 重新赋值，新 span 没有结束；`msgSpan` 也没有结束。
- 复现：用 `SpanRecorder` 运行示例代码，开启 3 个、结束 1 个：

```text
ended: agent.execute
"[...]" should have 3 item(s), but has 1
```

- 修复方向：示例中为 HTTP 与消息 span 使用独立变量，并各自 `defer End()`。

## 存疑

无。

## 已排除

- **`NewTelemetryProvider` 替换全局 Provider**：不会设置全局 TracerProvider 或 MeterProvider，已有测试。
- **按顺序重复 `Shutdown`**：安全，已有测试；只有并发时出错（observability-02）。
- **包级 tracer 不跟随再次更换的全局 Provider**：审核文档 §10 已判为 OTel 的通用行为。
- **`goagent_events_dropped_total` 恒为 0**：已在 PR #74 修复，`core/observe/async.go` 会上报丢弃数。
- **丢事件时 `goagent_inflight` 漂移、工具名取路径末段导致合并、provider 与 model 共用 128 个标签预算**：纪要 12-28-2026 14:35:48 已记录，不重复上报。
- **模型编造的工具名占满标签预算，真实工具归入 `other`**：README 已声明的取舍。
- **工具事件在 builder 与 Dispatcher 间重复计数**：`emitsToolEvents` 已区分，不重复。
- **token 重复计数**：重放、缓存和无效证据不计，重试按各自的尝试计一次。
- **敏感内容默认导出**：`ObserverMetrics` 只读有界字段；`ExecutionContext` 不采集正文；错误原文只在宿主显式调用 `RecordError` 或 `WithSpanContext` 时写入 span。
- **默认明文连接 collector**：README 已声明，默认地址是本机。
- **未知导出器被静默忽略**：返回 `KindInvalidConfig` 错误。
- **`WithSpanContext` 中 `fn` panic 时 span 泄漏**：`defer` 会结束 span。
- **`TraceHTTPResponse` 不把 4xx/5xx 标为错误状态**：文档没有承诺，不算 bug。
- **README 写 `ServiceVersion` 默认 `1.0.0`，代码取 `execscope.BuildVersion()`**：仅文档过时，没有错误行为，不单列。

## 移交

无。
