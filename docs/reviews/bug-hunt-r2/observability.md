# observability Bug 审核（第二轮）

## 结论

- 盲审：18 条（P0×0、P1×0、P2×7、P3×11），全部已复现或由代码直接可证；r2-18 为文档漂移，证据级别为已确认，其余均已复现。
- 对比后：16 条成立（P0×0、P1×0、P2×6、P3×10）。盲审 18 条中，r2-05、r2-09、r2-16 已有记录，改列已排除；补入第一轮独有的 observability-08（P3）。第一轮 11 条全部成立。第二轮新增 3 条：r2-04（P2）、r2-15（P3）、r2-18（P3，文档）。
- 最重要的 3 条：
  1. r2-01：按 README 写法从默认配置只改 `Environment`，上报的环境仍是 `development`。
  2. r2-02：token 数与内存大小被当作指标标签，约 2000 次调用后同一指标的其他 Agent 数据并入 overflow，丢失名字。
  3. r2-03：两处并发 `Shutdown` 时，后到的调用关闭连接，正在导出的最后一批 span 丢失，两次调用都返回 nil。
- 范围说明：`observability` 是实验性包，内核不直接调用它；全仓只有 `codec/tags_test.go` 引用它，触发者都是宿主。因此没有定为 P1 的条目。
- 盲审说明：阶段一没有查看第一轮结果。审核规程 README 的进度表含其他目录的计数，不含本目录的结论；为参考报告格式检索过第二轮的 `store.md`，看到几行 store 的内容；执行过一次只取提交哈希的 `git log -1`。盲审报告落盘后，会话压缩的钩子注入过 claude-mem 历史标题，其中没有 observability 的具体发现，未使用。

复现测试：`/private/tmp/claude-501/s/907756126884/scratchpad/r2/observability/r2_observability_test.go`；输出：同目录 `out.txt`、`out-shutdown.txt`。在仓库根目录执行：

```bash
O=/private/tmp/claude-501/s/907756126884/scratchpad/r2/observability/overlay.json
GOWORK=off go test -overlay=$O -count=1 -v -run '^TestR2' -skip 'Poisoned|StuckOnFirst|AliasingConcurrent' ./observability/
# 以下依赖进程级全局状态，须各自单独运行
GOWORK=off go test -overlay=$O -count=1 -v -run '^TestR2GetMetricsPoisonedOnce$' ./observability/
GOWORK=off go test -overlay=$O -count=1 -v -run '^TestR2PackageTracerStuckOnFirstProvider$' ./observability/
GOWORK=off go test -race -overlay=$O -count=1 -v -run '^TestR2AttrsAliasingConcurrent$' ./observability/
```

除对照用例 `TestR2SingleShutdownControl` 通过外，其余按预期失败。基线 `GOWORK=off go test -count=1 ./observability/` 通过。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `telemetry.go` | 268 | 是 | r2-01、r2-03、r2-04、r2-07 |
| `observer_metrics.go` | 241 | 是 | r2-05、r2-08、r2-09 |
| `metrics.go` | 202 | 是 | r2-10、r2-11 |
| `tracing_distributed.go` | 177 | 是 | r2-14、r2-15 |
| `agent_metrics.go` | 171 | 是 | r2-02、r2-06、r2-12 |
| `tracer.go` | 148 | 是 | r2-06、r2-13 |
| `tracing.go` | 52 | 是 | r2-06、r2-16 |
| `attributes.go` | 29 | 是 | 无 |
| `execution.go` | 13 | 是 | 无 |
| `README.md` | — | 是 | r2-17、r2-18 |

测试文件按需读：`observer_metrics_test.go` 全读，`telemetry_shutdown_test.go`、`telemetry_transport_test.go`、`tracing_propagation_test.go`、`tracing_test.go` 部分读，其余只检索。目录没有子目录。

## 发现

### observability-r2-01 默认配置的资源属性覆盖宿主设置的 Environment

- 严重度 P2；已复现（`TestR2EnvironmentOverridden`）。
- 位置：`telemetry.go:67-69`、`telemetry.go:108-119`。
- 触发：`cfg := DefaultTelemetryConfig(); cfg.Environment = "production"`，即 README 推荐的“取默认值再改字段”写法。
- 实际：`DefaultTelemetryConfig` 在 `ResourceAttributes` 里预置 `deployment.environment=development`；`createResource` 先写 `Environment`，再写自定义属性，同键后者生效，生产环境的链路全部标成 `development`。
- 预期：README 写明 `Environment` 写入 resource，应为 `production`。

```text
expected: "production"
actual  : "development"
```

- 修复方向：默认 `ResourceAttributes` 不再预置该键。

### observability-r2-02 token 数、内存大小作为指标标签，耗尽序列上限后其他数据丢失维度

- 严重度 P2；已复现（`TestR2TokenLabelCardinality`）。
- 位置：`agent_metrics.go:144-152`（`llm.tokens`）、`:155-162`（`memory.size`）、`:165-171`（`chain.steps`，取值通常较少）；汇入 `RecordRequest`（`:98-107`）。
- 触发：宿主安装 SDK MeterProvider，按 README 调用 `RecordLLMCall`，每次 token 数不同。
- 实际：每个不同的 token 数在计数器和直方图上各建一条序列。达到 OTel SDK v1.47.0 的默认上限 2000（`sdk/metric/config.go:28`）后，新的属性组合全部并入 `otel.metric.overflow`。LLM、记忆与 Agent 执行共用 `agent.requests.total`，所以之后首次出现的 Agent 也丢失名字。token 总量也无法从这些标签直接求和。
- 预期：标签取值有界；token 用量记为数值。

```text
序列数=2000 overflow=102 客服=0
expected: 1（客服）  actual: 0
```

- 修复方向：从标签中去掉这三项数值，token 另用计数器累加。

### observability-r2-03 并发 Shutdown 时后到者关闭连接，正在导出的 span 丢失且都返回 nil

- 严重度 P2；已复现（`TestR2ConcurrentShutdownLosesSpans`，对照 `TestR2SingleShutdownControl` 通过）。
- 位置：`telemetry.go:223-244`。
- 触发：信号处理与 `defer` 各调用一次 `Shutdown`，第一次仍在导出时第二次进入。
- 路径：第一次在 `telemetry.go:227` 内导出；SDK `TracerProvider.Shutdown` 已置 `isShutdown`，第二次在 `:227` 立即得到 nil；第二次在 `:233-238` 取走并关闭 `grpcConn`；第一次的导出因连接关闭而失败。`connMu` 只保护字段交换，没有保证“连接最后关闭”（`:232` 注释）。
- 实际：span 没有送达；第一次调用多等 10 秒（SDK 导出超时）后仍返回 nil。

```text
第二次 Shutdown 用时 0s err=<nil>
traces export: exporter export timeout: rpc error: code = Canceled desc = grpc: the client connection is closing
第一次 Shutdown err=<nil>
expected: []string{"最后一个span"}  actual: []string(nil)
```

- 修复方向：整个 `Shutdown` 串行执行。已在草稿副本中改为全程持 `connMu` 验证（`overlay-fixed.json`），两个 Shutdown 用例与 `TestTelemetryProvider*` 通过；代价是第二个调用者的 ctx 在等锁期间不生效，正式修复应让它同时等待完成信号与自己的 ctx。

### observability-r2-04 一个 span 含非法 UTF-8，整批 span 丢失

- 严重度 P2；已复现（`TestR2InvalidUTF8DropsBatch`）。
- 位置：`tracer.go:46-50`、`tracing.go:37-42` 把 `err.Error()` 原样写入 span；导出器在 `telemetry.go:139-161` 装配，途中没有清洗。
- 触发：错误文本含非法 UTF-8，例如按字节截断的供应方响应；工具名等字符串属性同理。
- 实际：OTLP 的 protobuf 序列化失败，同一批的正常 span 一起丢失。后台批量导出时宿主只能从 OTel 全局 ErrorHandler 得知。

```text
flush err=... rpc error: code = Internal desc = grpc: error while marshaling: string field contains invalid UTF-8 收到=[]
[]string(nil) does not contain "tool.call"
```

- 预期：坏数据只影响自身。同包 `ObserverMetrics` 已专门处理非法 UTF-8（`observer_metrics.go:228-230`）。
- 修复方向：写入错误文本与字符串属性前用 `strings.ToValidUTF8`，或在导出器外层统一清洗。

### observability-r2-05 AsyncObserver 丢弃事件后 goagent_inflight 永久偏离

- 严重度 P2；已复现（`TestR2InflightDriftsAfterDrop`）。
- 位置：`observer_metrics.go:144-149`；丢弃点 `core/observe/async.go` 的 `Observe` 队列满分支。
- 触发：README 与 godoc（`observer_metrics.go:50-52`）允许把它放在 `AsyncObserver` 之后；队列溢出时丢掉 `_end` 或 `_start`。
- 实际：丢 `_end` 使仪表永久偏高，丢 `_start` 使其偏低甚至为负，进程存续期间不会恢复。`events_dropped` 只报数量，不带类型，无法据此校正。
- 预期：README 定义为“已开始未结束的生命周期”。

```text
dropped=2
Should be zero, but was 2   （两个调用都已结束）
```

- 修复方向：在丢弃之前的同步路径上维护 inflight；或在文档中写明丢弃后该仪表不可信，并提供重置手段。

### observability-r2-06 向调用方切片的空余容量追加属性，造成数据竞争与属性串位

- 严重度 P2；已复现（`TestR2AttrsAliasing`、`TestR2AttrsAliasingConcurrent -race`）。
- 位置：`tracing.go:16,22,28`，`tracer.go:60,66,72,78,84`，`agent_metrics.go:100,111`。
- 触发：宿主以 `base...` 传入长度小于容量的公共属性切片，并在多个 goroutine 中复用。
- 实际：Go 变参直接共享底层数组，`append` 写进调用方内存。并发时两个 span 互相覆盖 `agent.name`；单协程时覆盖调用方切片之后的元素。

```text
WARNING: DATA RACE ... (*AgentTracer).StartAgentSpan()
expected: map[string]int{"写作":5000, "客服":5000}
actual  : map[string]int{"写作":4980, "客服":5020}
```

- 修复方向：追加前用 `slices.Clip(attrs)`，或把固定属性作为另一个 `trace.WithAttributes` 传入。

### observability-r2-07 采样器忽略上游的采样决定，跨服务链路残缺

- 严重度 P2；已复现（`TestR2SamplerIgnoresParent`）。
- 位置：`telemetry.go:151-161`。
- 触发：用 `NewDistributedTracerWith(provider.TracerProvider(), ...)`（godoc 推荐的组合）接收带 `traceparent` 的请求，且上下游采样率不同。
- 实际：直接使用 `AlwaysSample` / `TraceIDRatioBased`。上游未采样时本地仍导出，得到没有父节点的片段；上游已采样时本地按比例丢弃，链路中断。采样率相同的服务因按 TraceID 判定而一致，不受影响。
- 预期：SDK 文档要求用 `ParentBased` 包装 `TraceIDRatioBased` 以遵守父级标志。

```text
上游未采样→本地采样=true；上游已采样→本地采样=false
```

- 修复方向：`sdktrace.WithSampler(sdktrace.ParentBased(sampler))`。

### observability-r2-08 重放且带错误的生命周期按新失败计数并计时

- 严重度 P3；已复现（`TestR2ReplayedErrorTimed`）。
- 位置：`observer_metrics.go:149-155,175-189`。
- 路径：工具从日志重放（`tools/dispatcher_durable.go` 返回 `record.Replayed`）→ 结果回调失败 → `tools/dispatcher_execute.go:119-122` 调用 `endTool(e, true)`；非推迟路径为 `tools/dispatcher.go:396` → `observe.Start` 的结束函数在 `err != nil` 时把类型改为 `tool_error`，同时保留 `Replayed=true` → `outcomeOf` 只看类型后缀，不看 `e.Replayed`。
- 实际：结果为 `error`，直方图多一个接近 0 的样本。README 写明“重放的生命周期不计时”。

```text
Should be zero, but was 1   （重放的生命周期不计时）
```

- 复现直接调用 `observe.Start` 的结束函数；上面的 Dispatcher 路径由代码追踪得出，未做端到端复现。
- 修复方向：计时条件改用 `!e.Replayed`。

### observability-r2-09 provider 与 model 共用一份 128 个值的配额

- 严重度 P3；已复现（`TestR2ProviderModelShareQuota`）。
- 位置：`observer_metrics.go:85,196`。
- 实际：两个标签共用 `m.models`。1 个 provider 加 127 个模型后，第 2 个 provider 也变成 `other`。
- 预期：godoc 与 README 都写“每个标签最多 128 个不同的值”。

```text
tokens{provider="qwen",...} expected: 1  actual: 0
```

- 修复方向：provider 单独使用一个 `labelSet`。

### observability-r2-10 GetMetrics 首次注册冲突后永久返回 nil

- 严重度 P3；已复现（`TestR2GetMetricsPoisonedOnce`，单独进程）。
- 位置：`metrics.go:42-144`。
- 触发：宿主在默认注册表上已有同名指标；这里的名字很通用，如 `tool_calls_total`。
- 实际：第一次 `promauto` panic 指明冲突；若它被宿主的 recover 中间件拦下，`sync.Once` 已完成而 `metricsInstance` 仍为 nil，以后每次 `RecordXxx` 都是空指针 panic，且已注册的部分指标残留。
- 修复方向：注册失败时返回可用的未注册实例，或每次重抛原始冲突错误。

### observability-r2-11 手动 Prometheus 函数遇非法 UTF-8 标签时 panic

- 严重度 P3；已复现（`TestR2PromInvalidUTF8`）。
- 位置：`metrics.go:147-190` 的各个 `WithLabelValues`。
- 触发：工具名、服务名或错误类型含非法 UTF-8。
- 实际：`label value "查询\xff" is not valid UTF-8`，记录指标时使业务 goroutine panic。
- 修复方向：复用 `labelSet.value` 的清洗逻辑。

### observability-r2-12 模型、记忆和链调用都计入 agent.requests.total

- 严重度 P3；已复现（`TestR2RequestsTotalMixesOperations`）。
- 位置：`agent_metrics.go:144-171`。
- 实际：1 次 Agent 执行内含 1 次模型、1 次记忆、1 次链调用时，计数为 4；`agent.request.duration` 也混入四类耗时。
- 预期：指标描述是“Total number of agent requests”。没有操作类型标签，只能靠某个属性是否存在来区分。

```text
expected: 1  actual: 4   （1 次 Agent 请求）
```

- 修复方向：各类操作使用独立指标，或增加有界的操作类型标签。

### observability-r2-13 AgentTracer.RecordError 对 nil 错误 panic

- 严重度 P3；已复现（`TestR2RecordErrorNil`）。
- 位置：`tracer.go:46-50`。
- 实际：SDK 的 `span.RecordError(nil)` 不做任何事，随后 `err.Error()` 空指针 panic；未启用追踪时同样 panic。同包函数 `RecordError`（`tracing.go:37-42`）允许 nil，并有测试写明“nil error should be handled gracefully”。
- 修复方向：开头加 `if err == nil { return }`。

### observability-r2-14 TraceHTTPRequest 对 Header 为 nil 的请求 panic

- 严重度 P3；已复现（`TestR2NilRequestHeader`）。
- 位置：`tracing_distributed.go:85-87,150-157`。
- 触发：以 `&http.Request{...}` 构造请求；`http.Client` 接受这种请求。
- 实际：`assignment to entry in nil map`，此时已创建的 span 也没有结束。
- 修复方向：注入前补 `req.Header = make(http.Header)`。

### observability-r2-15 HTTPCarrier 只读取第一个 baggage 头

- 严重度 P3；已复现（`TestR2HTTPCarrierMultiBaggage`）。
- 位置：`tracing_distributed.go:69-96`。
- 触发：宿主的 propagator 含 `propagation.Baggage{}`，请求带多个 `baggage` 头。
- 实际：没有实现 `propagation.ValuesGetter`，其余头的条目丢失；OTel 自带的 `HeaderCarrier` 能全部读取。

```text
HeaderCarrier="region=b,tenant=a" HTTPCarrier="tenant=a"
```

- 修复方向：增加 `Values(key string) []string`。

### observability-r2-16 包级追踪函数固定在第一次安装的 TracerProvider

- 严重度 P3；已复现（`TestR2PackageTracerStuckOnFirstProvider`，单独进程）。
- 位置：`tracing.go:12`。
- 触发：宿主先后两次调用 `otel.SetTracerProvider`，例如先装 noop 再装真实实现，或热重载。
- 实际：包变量 `tracer` 在初始化时取得，只委托一次；之后 `StartAgentSpan` 仍写入第一个 provider，而 `DistributedTracer` 写入第二个，同一链路分裂。`tracing_distributed.go:32` 的注释说明已知此机制并在那里改为每次调用时取，此处遗漏。

```text
first=1 second=1   （两个 span 都应进入 second）
```

- 修复方向：改为每次调用 `otel.Tracer("agent")`。

### observability-r2-17 README 分布式示例中的 HTTP 与消息 span 从不结束

- 严重度 P3；已复现（`TestR2ReadmeExampleSpansNeverEnd`，按示例的语句顺序）。
- 位置：`README.md`“包级追踪与分布式传播”。
- 实际：`defer span.End()` 在注册时已绑定第一个 span；之后 `ctx, span = cst.TraceHTTPRequest(...)` 换了 span，`msgSpan` 也没有结束。`TraceHTTPResponse` 只写状态码，不结束 span。照抄后两个 span 永远不导出，下游 span 指向不存在的父节点。

```text
Started=3 Ended=1
```

- 修复方向：示例中为两个 span 各自结束，并在 `TraceHTTPResponse` 的 godoc 写明不结束 span。

### observability-r2-18 README 的 ServiceVersion 默认值与代码不符

- 严重度 P3；已确认。
- 位置：`README.md` 默认值表写 `1.0.0`；`telemetry.go:60` 实际为 `execscope.BuildVersion()`，即 goagent 模块的版本，取不到时为 `dev`（`internal/execscope/version.go:12-16`）。
- 实际：宿主不填时，`service.version` 上报的是 goagent 的版本而不是文档所写的值。
- 修复方向：更正 README，并说明该值不是宿主服务的版本。

## 存疑

无。

## 已排除

- **错误原文写入 span**（`tracer.go:46-50,93-96`、`tracing.go:37-42`）：README 写明“fn 的错误自动记入 span”，是宿主主动调用的接口；内核自己的 span 只写错误类别（`core/observe/event.go` 的 `ErrorKind`）。
- **`WithSpanContext` 中 fn panic 时 span 泄漏**：`defer span.End()` 会执行，SDK 还会记录异常事件。
- **工具调用被 Builder 与 Dispatcher 各计一次**：`builder/configurable_agent.go` 的 `invokeToolCall` 对 Dispatcher 工具直接返回，不重复发事件。
- **缓存命中或重放重复累计 token**：命中缓存时没有真实尝试，`builder/model_call.go` 的 `recordUsage` 不发用量事件；重放带 `Replayed=true`，被 `observer_metrics.go:192` 排除。
- **tool_use_prompt token 没有计入**：README 列出的 `type` 只有四种，属于写明的范围。
- **工具名含 `/` 时只取最后一段**：README 写明取事件路径的最后一段。
- **模型编造的工具名占满配额**：README 写明超出合并为 `other`。
- **标签截断后仍含非法 UTF-8 或超长**：先截断再替换，替换不会变长。
- **`TraceSampleRate` 漏填为 0 而不采样、负数或大于 1**：字段注释写明 0.0 到 1.0；边界由 SDK 处理。
- **连接在配置错误时泄漏**：`otlptrace.New` 失败时已关闭连接；之后没有其他失败点。
- **重复顺序调用 Shutdown 报错**：已有测试覆盖，第二次返回 nil。
- **collector 不可达时 Shutdown 返回 nil**：SDK 批处理器把排空阶段的导出错误交给全局 ErrorHandler，不是本包行为；r2-03 只指本包主动关闭连接造成的丢失。
- **`GetMeter` 默认无数据**：README 写明由宿主安装 MeterProvider。
- **`NewObserverMetrics` 注册一半失败留下残余**：`observer_metrics.go:93-97` 逐个注销。

## 移交

- 无。

## 与第一轮对比

第一轮 11 条，逐条回源码核实；严重度两轮均一致，无需取舍。阶段二复现测试：同一草稿目录的 `r2_phase2_test.go`，输出 `out-phase2.txt`：

```bash
GOWORK=off go test -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/observability/overlay-phase2.json -count=1 -v -run '^TestR2Phase2DefaultBuckets$' ./observability/
```

| 第一轮编号 | 第二轮编号 | 归类 | 核实依据 |
|---|---|---|---|
| observability-01（P2） | r2-01（P2） | 两轮一致 | `telemetry.go:67-69` 的默认属性后写覆盖；本轮独立复现 |
| observability-02（P2） | r2-03（P2） | 两轮一致 | `telemetry.go:223-244`；本轮独立复现，并验证串行化后通过 |
| observability-03（P2） | r2-07（P2） | 两轮一致 | `telemetry.go:151-161` 没有 `ParentBased`；两个方向均复现 |
| observability-04（P2） | r2-02（P2）、r2-12（P3） | 两轮一致 | `agent_metrics.go:144-162`；r2-12 即第一轮写在“附带影响”中的内容，两者原因与修法不同，本轮单列 |
| observability-05（P2） | r2-06（P2） | 两轮一致 | 三个文件的 `append(attrs, ...)`；`-race` 复现。第一轮称单协程不出错，仅就 span 属性而言成立；调用方切片之后的元素仍会被改写（`TestR2AttrsAliasing`） |
| observability-06（P3） | r2-13（P3） | 两轮一致 | `tracer.go:46-50` 未判 nil |
| observability-07（P3） | r2-14（P3） | 两轮一致 | `tracing_distributed.go:150-157` |
| observability-08（P3） | 无 | 第一轮独有·成立 | `agent_metrics.go:66-83` 单位为 `s`，没有桶边界；本轮复现：0.01 到 4.9 秒的 6 个样本得 `counts=[0 6 0 ...]`。盲审漏报 |
| observability-09（P3） | r2-10、r2-11（均 P3） | 两轮一致 | 第一轮合为一条的两个独立触发条件，本轮分列，均复现 |
| observability-10（P3） | r2-08（P3） | 两轮一致 | 根因同为 `observer_metrics.go:149-155` 不看 `e.Replayed`。第一轮的模型路径核实成立：`core/durable/operation.go` 置 `Replayed` 并返回错误，`builder/model_call.go:96` 传给 `endModel`；本轮另指出工具路径 |
| observability-11（P3） | r2-17（P3） | 两轮一致 | README 示例的 `defer` 只绑定第一个 span |
| 无 | r2-04（P2） | 第二轮新增 | 三份文档均无记录；第一轮只在 Prometheus 标签上发现非法 UTF-8，未涉及 span 导出 |
| 无 | r2-15（P3） | 第二轮新增 | 三份文档均无记录 |
| 无 | r2-18（P3） | 第二轮新增（两轮判断不同） | 第一轮列入已排除，理由是“仅文档过时”。README 属于契约，宿主照表会误判上报的版本，故保留为 P3 文档问题；不涉及代码修复 |
| 已排除项 | r2-05（盲审 P2） | 改列已排除 | `doc/项目纪要-costa.md` 12-28-2026 14:35:48 已记为 nit“inflight 仪表在丢事件时漂移”，14:54:30 记为未处理。现象属实且已复现，是已知未修项，不是新发现 |
| 已排除项 | r2-09（盲审 P3） | 改列已排除 | 同上两条记录：“provider 与 model 共用 128 标签预算”。现象属实，文档仍写“每个标签 128” |
| 已排除项 | r2-16（盲审 P3） | 改列已排除 | `GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md:1420`（§10.9）已判为 OTel 的通用行为 |

第一轮存疑项：第一轮没有存疑项。

第一轮独有·不成立：0 条；第一轮独有·未定：0 条。

## 主会话复核

- 按报告的四条盲审命令与一条阶段二命令全部重跑，结果与报告一致；对照用例 `TestR2SingleShutdownControl` 通过。r2-18 为文档核对，没有测试。
- 已对读 `telemetry.go:60-72`、`:104-122`、`:223-250`，r2-01 与 r2-03 的路径与描述相符。
- 同意 r2-05、r2-09、r2-16 不计入：前两条在纪要中已是已知未修项，后一条已判为 OTel 通用行为。
- 统一口径：成立 16 条（P2×6、P3×10）。两轮一致 10（对应本轮 12 条，第一轮 04、09 各拆成两条），第一轮独有成立 1，否定 0，新增 3。
