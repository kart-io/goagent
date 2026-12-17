# v1.0 稳定 API 收缩方案

- 基线：master 2e565b2c（v0.76.0）；分支 chore/quality-remediation
- 性质：只读分析产出，本文档之外未改动任何文件；所有引用以导出 API 为准（并行 agent 正在改 llm/providers、leasestore、tools/pipeline_grants、taskspace 等实现，不影响导出 API）
- 状态：Proposed，待 owner 决策（见第 9 节）

## 0. 结论摘要

| ID | 对象 | 一句话结论 |
|----|------|-----------|
| API-001 | `core.Runnable` 与全局 panic 注册表 | `Runnable` 收缩为 `Invoke`+`Stream`，删除 `Pipe/Batch/WithConfig` 及 `RunnablePipe/RunnableSequence/RunnableConfig/BaseRunnable`；全局 panic 注册表改为 ctx 携带的单一 hook |
| API-002 | `core/middleware` | 保留核心契约与 Logging/Timing，删除零引用的 4 个中间件，RateLimiter/Validation/Transform 随 `presets` 一并删除，限流统一走 `tools/middleware`；不降级整个包 |
| API-003 | `builder` presets/quick | 无任何非测试调用方，整体删除，文档改写为显式 `builder.Spec` 字面量；文档中的 `AnalysisAgent` 在代码中并不存在 |
| API-004 | 第三方类型暴露 | 保留 `trace.Tracer` 与 `mcp` 类型（OTel API 与 go-sdk 均为 v1 线），不包装；在 API_STABILITY 增加"第三方类型暴露"规则并登记 |
| API-005 | 双开关与 `Services any` | 不是重复声明：`DispatchConfig.ReturnArgumentErrors` 是宿主输入，`ToolMetadata.ReturnArgErrors` 是派生投影，保留并写明单一来源；`Services` 已有 `ServicesOf[T]` 类型化读取，建议保留 |
| API-006 | `interfaces` | 与任务书不同：`VectorStore` 有 contrib 实现方，不能删；`LongTermMemory` 仅有一个实现，owner 决定冻结或移出；`RequestRetriever` 构建期已校验，无需改 |
| API-010 | `core/state` | 过宽的判断只部分成立：包本身被 workflow/builder 广泛使用，保留稳定；仅删除零使用的 `SessionNarrative` |
| API-011 | 包边界 | `llm/common` 内部化并移出稳定清单；`llm/providers` 删除遗留构造器；`core/durable/migrate` 移出稳定清单（或删除）；`constants` 只冻结协议标识符 |
| API-007 | `interface{}`（P3） | 任务书中 `GetMetrics() map[string]interface{}` 在稳定包中不存在；仅作记录，不单独成批 |

## 1. 规则前提：统一 Clean Break

### 1.1 现状冲突

`docs/API_STABILITY.md` 现写"v1.0 前：先 Deprecated 并保留至少一个 minor，或打 breaking-change 标签；v1.0 后：仅在下一个 major 移除，Deprecated API 保留到下一个 major"。这与 CLAUDE.md 的"零兼容层"相冲突：Deprecated 标记本身就是过渡层。

### 1.2 建议规则

| 阶段 | 规则 |
|------|------|
| v1.0 之前 | 删除一步到位：同一提交更新全仓调用方与测试；不加 Deprecated；PR 打 `breaking-change` 标签；CHANGELOG 写"破坏性变更（稳定包 X）+ 迁移 + 原因"；被删名字登记到 `scripts/apicheck/retired_api.go` |
| v1.0 之后 | 稳定包内不得删除或改签名；确需破坏则发 `/v2` 新 major，不在 v1 内使用 Deprecated 标记；新增导出符号前须过"是否必须稳定"检查 |
| 第三方类型暴露 | 稳定包签名中出现第三方类型时，登记到 `scripts/api-exposure.txt` 的新增分区；该依赖的 major 升级视同 goagent major 决策 |
| 唯一实现的接口 | 稳定接口若只有一个实现方，需在文档标注；冻结后新增方法即破坏，因此冻结前必须确认方法集 |

取舍：放弃"缓冲期"意味着下游必须随版本同步升级，代价由 goagent-contrib/harness/examples 的锁步升级承担（第 7 节给出验证方法）；收益是不维护双轨。owner 已在 ADPS 重构中确认此取向（项目记忆 goagent-adps-refactor-no-compat），因此本方案按此执行。

## 2. 各 ID 分析

下游仓库说明：goagent-contrib（约 19 个子模块，均 pin v0.75.0，无根 go.mod）、goagent-harness（v0.76.0）、goagent-examples（v0.60.1）、oncall-agent（v0.68.0）。k8s-agent 与 easyai 不依赖 goagent（自带 core/builder），其 grep 命中均为噪声。下游计数基于各自 pin 的版本，升级后以实际编译为准。

### 2.1 API-001：Runnable 与全局 panic 注册表

**当前 API**

- `core/runnable.go`：`Runnable[I,O]` 五方法（Invoke/Stream/Batch/Pipe/WithConfig）；`Pipe(next Runnable[O, any]) Runnable[I, any]` 抹平为 any。同文件导出 `StreamChunk`、`RunnableConfig{Tags,Metadata,MaxConcurrency}`、`BaseRunnable`、`RunnablePipe/NewRunnablePipe`、`RunnableFunc/NewRunnableFunc`、`RunnableSequence/NewRunnableSequence`。`panicToError`（约第 83 行）调用 `GlobalPanicHandlerRegistry().HandlePanic`。
- `core/stream_runnable.go`：`StreamRunnable` 内嵌 `*BaseRunnable`。
- `core/panic_handler.go`：`PanicHandler`、`PanicMetricsCollector`、`PanicLogger` 三接口；`PanicHandlerRegistry`（约 145-250 行）；`GlobalPanicHandlerRegistry()`（sync.Once 单例，约 329-336 行）；`SetGlobalPanicHandler/SetGlobalMetricsCollector/SetGlobalPanicLogger`（约 340-352 行）；`RecoverPanic/ReportPanic/CallSafely`。

**当前使用方**

- 本仓库生产代码把 `core.Runnable` 当输入类型：`workflow/graph.go:79`（AddRunnable）、`workflow/adapter.go`、`workflow/execute.go:87`、`tools/runnable_tool.go:74,83,96`、`multiagent/step.go:29`、`multiagent/isolated_step.go:56`。生产者：`Dispatcher.AsRunnable`、`ConfigurableAgent.AsRunnable`、`DurableGraph.AsRunnable`、`flow.AsRunnable`。
- `.Pipe(`、`.WithConfig(`、`NewRunnablePipe`、`NewRunnableSequence` 在 core 之外没有生产调用方。`NewRunnableFunc` 生产调用：`multiagent/handoff_tools.go:165`、`multiagent/parallel.go:48`、`workflow/durable_runnable.go:120`。
- 全局 panic 注册表：core 之外无非测试使用方（仅 `testing/panictest/panictest.go:89` 的注释）；测试使用方为 `core/panic_handler_test.go`、`stream_runnable_panic_test.go`、`panic_handler_nil_test.go`、`tools/search/panic_test.go`。文档 `docs/development/PANIC_HANDLING.md`。
- 下游：goagent-contrib 的 `tools/practical`（8 个文件）、`tools/database`、`retrieval/retriever.go`（内嵌 `*core.BaseRunnable`、调用 `NewRunnablePipe`）实现 `Pipe/WithConfig` 仅为空桩（例如 `tools/practical/file_read.go:174-181` 的 Pipe 返回 nil、WithConfig 返回自身）；`interfaces.Tool` 已不是 Runnable，这些桩是遗留物。harness：`NewRunnableFunc` 1 处、`core.Runnable[` 1 处；examples：`NewRunnableFunc` 5 处、`core.Runnable[` 2 处、`StreamRunnable` 4 处。全局 panic 注册表在三个下游均为零引用。

**外部兼容风险**：中。contrib 的 `retrieval`、`tools/practical`、`tools/database` 升级时必须同步删桩；harness/examples 影响小。

**保留 / 删除 / 合并拆分**

| 动作 | 对象 |
|------|------|
| 保留 | `Runnable`（收缩后）、`StreamChunk`、`RunnableFunc/NewRunnableFunc`、`StreamRunnable`（去掉对 BaseRunnable 的依赖） |
| 删除 | `Pipe`、`Batch`、`WithConfig` 方法；`RunnablePipe/NewRunnablePipe`、`RunnableSequence/NewRunnableSequence`、`RunnableConfig`、`BaseRunnable` |
| 合并 | `PanicHandler/PanicMetricsCollector/PanicLogger` 三接口合并为一个 hook；`SetGlobal*` 与 `GlobalPanicHandlerRegistry` 删除 |

**建议新 API（草案）**

```go
// core/runnable.go
type Runnable[I, O any] interface {
    Invoke(ctx context.Context, in I) (O, error)
    Stream(ctx context.Context, in I) (<-chan StreamChunk[O], error)
}

// core/panic_handler.go
type PanicReport struct {
    Component, Operation string
    Value                any
    Stack                []byte
}
type PanicHook func(ctx context.Context, r PanicReport)

func WithPanicHook(ctx context.Context, h PanicHook) context.Context
func RecoverPanic(ctx context.Context, component, operation string, errp *error)
func CallSafely[T any](ctx context.Context, component, operation string, fn func() (T, error)) (T, error)
```

固定语义：恢复后的 error 始终包装 `*agentErrors.PanicError`（保持 `errors.As` 可用，沿用现有 `withPanicCause` 行为）；hook 只做观测（指标、日志），不再能替换 error。批量并发由调用方自行处理（`Batch` 的唯一实现在 BaseRunnable，无生产使用方）。

取舍：ctx 携带 hook 符合"宿主拥有资源"，消除进程级可变状态，但调用方需要把 hook 注入 ctx（由 `execution.Scope` 统一注入可避免散落）。备选见第 9 节问题 1。

**迁移步骤（批次 B2，一个 PR）**

1. 先改 core：收缩接口、删除类型、重写 panic hook，同步改 `StreamRunnable`。
2. 同提交更新全仓调用方：workflow、tools、multiagent、builder 中所有实现 `Pipe/WithConfig/Batch` 的类型与测试。
3. 在 `retired_api.go` 登记被删名字；CHANGELOG 写迁移说明。
4. 范围：core、workflow、tools、multiagent、testing/panictest、docs（PANIC_HANDLING.md、core README）。
5. contrib 随后单独升级（第 8 节批次 C1）。

**测试策略**：以行为测试为主——panic 被恢复后 `errors.As(err, &*PanicError)` 成立；hook 收到一次且仅一次报告；ctx 无 hook 时不崩溃；并发场景（`-race`）下无进程级共享状态；`StreamRunnable` 的 panic 路径沿用 `stream_runnable_panic_test.go` 改写。删除 `Batch/Pipe` 相关测试，不迁移。

**预期 apidiff 不兼容项**：`Runnable` 接口删除 3 个方法；删除类型 `RunnablePipe/RunnableSequence/RunnableConfig/BaseRunnable` 与对应构造函数；删除 `PanicHandler/PanicMetricsCollector/PanicLogger/PanicHandlerRegistry/GlobalPanicHandlerRegistry/SetGlobal*`；`RecoverPanic/ReportPanic/CallSafely` 签名变化。均属稳定包 `core` 破坏，需 `ALLOW_BREAKING=1`。

### 2.2 API-002：core/middleware

**当前 API**：`core/middleware/middleware.go` 含 `Middleware`（Name/OnBefore/OnAfter/OnError）、`MiddlewareRequest/MiddlewareResponse`、`Handler`、`MiddlewareChain`（NewMiddlewareChain/Use/Execute/WithHandler/Size）、`RequestFromContext`、`BaseMiddleware`、`MiddlewareFunc`、`LoggingMiddleware`（含 `NewStructuredLoggingMiddleware`）、`TimingMiddleware`。`advanced.go`（417 行）含 `DynamicPrompt`、`RateLimiter`、`Authentication`、`Validation`、`Transform`、`CircuitBreaker`、`RandomDelay`。

**当前使用方**

- 包被 `builder`（configurable_agent、tool_events、presets、builder、spec、events）与 `plugin/plugin.go:58`、`plugin/install.go` 导入；`builder/spec.go:41` 的 `Middleware []middleware.Middleware` 是公共字段。
- 生产构造器使用：`builder/builder.go:207,211,212`（NewMiddlewareChain、NewStructuredLoggingMiddleware、NewTimingMiddleware）；`builder/presets.go:17,27,28,45,46`（RateLimiter、Validation、Transform、Timing）。
- `DynamicPrompt`、`Authentication`、`CircuitBreaker`、`RandomDelay` 全仓零引用。`NewLoggingMiddleware`、`NewMiddlewareFunc`、`RequestFromContext` 无生产使用方；`NewBaseMiddleware` 8 处仅测试。
- 下游：goagent-examples `orchestration/plugin/hooks/main.go` 使用 `middleware.BaseMiddleware` 与 `[]middleware.Middleware`。contrib、harness 无引用。
- 重复实现：`tools/middleware/rate_limit.go` 的 `RateLimitMiddleware`（x/time/rate 令牌桶，支持 QPS/Burst/PerTool/WaitTimeout/key）。

**外部兼容风险**：低。删除项均无下游使用。

**动作**

| 动作 | 对象 |
|------|------|
| 保留 | Middleware、Request/Response、Handler、Chain、BaseMiddleware、MiddlewareFunc、LoggingMiddleware、TimingMiddleware、`RequestFromContext` |
| 删除 | DynamicPrompt、Authentication、CircuitBreaker、RandomDelay；RateLimiter、Validation、Transform（随 presets 删除） |
| 不做 | 不降级整个包：`Spec.Middleware` 与 `plugin.Contribution` 在稳定签名中依赖它 |

**建议新 API**：无新增；`doc.go` 与两份 README、`docs/guides/USER_GUIDE.md:228-235`（用到 `NewRateLimiterMiddleware`）、`BUILDER_API_REFERENCE.md:198`、`EXTENSION_CONTRACT.md:27` 同步改写，限流示例改指向 `tools/middleware.RateLimitMiddleware`。

**迁移（批次 B1）**：删除 advanced.go 中上述类型及其测试；`builder/presets.go` 随 API-003 一并删除（因此 B1 同时覆盖 002 与 003，避免先后引用悬空）；登记 retired_api。

**测试策略**：保留项现有测试不动；新增断言 `builder.Build` 在无 presets 时 Chain 装配顺序不变（Logging、Timing 仍按原顺序）。删除项测试随源码删除。

**预期 apidiff**：`core/middleware` 报告 7 个类型及构造器、方法被删（Incompatible changes）；无签名变化。

### 2.3 API-003：builder presets 与 quick builders

**当前 API**：`builder/presets.go` 的 `ConfigureForRAG/ConfigureForChatbot/ConfigureForAnalysis`（第 16/25/43 行，入参出参均为 `Spec`）；`builder/quick_builders.go` 的 `QuickAgent`、`RAGAgent`、`ChatAgent`（未导出 `quickSpec`）。

**当前使用方**：本仓库、contrib、harness、examples 的非测试代码均零引用；仅测试（`builder/retrieval_test.go`、`builder_test.go`、`simplified_api_example_test.go`）与文档引用：`README(_CN).md`、`builder/README(_CN).md`、`BUILDER_API_REFERENCE(.md/_CN.md)`、`GROUNDED_RAG_AND_STREAMING(.md/_CN.md)`、`CACHING_GUIDE(.md/_CN.md)`、`docs/api/CORE_API.md`、`COMPATIBILITY_CLEANUP(.md/_CN.md)`。文档列出的 `AnalysisAgent(client, dataSource)` 在代码中不存在，属文档与实现不符。

**外部兼容风险**：低（仅外部未知用户）。已用 `gh search code`（KART_GH_TOKEN）对 `QuickAgent` 等 5 个符号检索，仅命中 kart-io/goagent 本仓库；其余符号检索触发 `HTTP 403 API rate limit exceeded`（2026-12-17），未能完成公开代码检索，该部分证据以本地 grep 为准，属已知局限。

**动作**：全部删除。取舍：删除后"一行起步"的体验变成需要写 Spec 字面量，但 Spec 本身已是声明式结构，且 presets 内的魔法值（限流、校验）并不是用户可见的契约。

**建议新 API**：无。文档示例改为

```go
agent, err := builder.New().WithSpec(builder.Spec{
    LLM: client, Retriever: retriever, // 其余字段按需
}).Build()
```

（具体字段名以 `builder/spec.go` 现状为准，改文档时逐个核对。）

**迁移（批次 B1）**：删除两个源文件及测试；重写 7 份文档中的示例；`COMPATIBILITY_CLEANUP.md` 保留历史条目并追加一条；登记 retired_api。

**测试策略**：保留 `retrieval_test.go` 中依赖 Spec 的用例，把调用 `RAGAgent` 的部分改写为 Spec 字面量，确认行为等价；文档示例通过 `go vet` 的 example 测试覆盖。

**预期 apidiff**：`builder` 报告 6 个函数被删除。

### 2.4 API-004：第三方类型暴露

**当前 API**

- `mcp/remote/client.go`：`Connect(ctx, transport mcp.Transport) (*mcp.ClientSession, error)`（79）、`ConnectWithOptions(ctx, transport, *mcp.ClientOptions)`（87）、`Tools(ctx, *mcp.ClientSession, ...Option) ([]interfaces.Tool, error)`（179）、`PrincipalFromMeta(mcp.Meta)`（25）；`input.go` 的 `InputHandler` 与 `InputRequiredError.Continue` 使用 `mcp.InputResponseMap`、`*mcp.ClientSession`。
- `execution/scope.go`：`Config.Tracer trace.Tracer`（40）、`Scope.Tracer()`（220）；`core/observe/event.go`：`WithTracer`（106）、`TracerFromContext`（137）。
- go.mod：`modelcontextprotocol/go-sdk v1.8.0`、`go.opentelemetry.io/otel v1.47.0`、`otel/trace v1.47.0`。
- `scripts/exposurecheck` 只覆盖 goagent 自身模块内的类型；`api-exposure.txt` 目前只有 codec/json 条目，第三方暴露未登记。

**当前使用方**：harness `preset/mcp.go:138,147-159`；examples `orchestration/protocol-agent/client.go:220,233,400`（构造 `&mcp.StreamableClientTransport{...}`、`WithInputHandler`）。

**外部兼容风险**：go-sdk 与 OTel API 均为 v1 线，v1 内部兼容由上游承诺；风险在其 major 升级时，goagent 无法单方面保持。

**选项**

| 选项 | 内容 | 优点 | 缺点 |
|------|------|------|------|
| A（推荐） | 保留类型，加规则并登记 | 无新抽象；下游已直接构造 mcp transport，包装只会增加转换 | 上游 major 升级时 goagent 必须同步 major |
| B | 包装为 goagent 自有 transport/session 类型 | 隔离上游 | 违反"不造抽象"；下游 harness 与 examples 要重写；包装需覆盖 `mcp.Transport` 全部形态 |
| C | `mcp/remote` 移出稳定清单 | 最省事 | harness 把它作为生产路径，稳定性承诺落空 |

推荐 A：`trace.Tracer` 同样保留（OTel 是事实标准，包装属于 abstraction astronautics）。

**建议新增内容**：API_STABILITY.md 新增"第三方类型暴露"表（包、符号、第三方模块、跟随策略）；`scripts/api-exposure.txt` 增加 `external` 分区（`exposurecheck` 是否扩展校验该分区见问题 4）。

**迁移（批次 B0 随规则一起）**：仅文档与登记文件，无代码变更。

**测试策略**：若扩展 exposurecheck，则为其加表驱动用例（登记缺失时失败）；否则只在文档层。

**预期 apidiff**：无。

### 2.5 API-005：重复开关与 Services

**当前 API**

- `tools/dispatcher.go:113`：`DispatchConfig.ReturnArgumentErrors bool`；`interfaces/tool.go:55`：`ToolMetadata.ReturnArgErrors bool`；`tools/dispatcher.go:646` 的 `describe()` 把前者赋给后者。
- 读取方：`tools/dispatcher_execute.go:97` 读配置；`builder/durable_turn.go:282` 通过 `interfaces.DescribeTool(...).ReturnArgErrors` 读元数据（builder 位于 interfaces 之上，只能经元数据得知）。
- `execution/scope.go`：`Config.Services any`（46）、`Scope.Services()`、`ServicesOf[T any](ctx) (T, bool)`（236）。

**使用方**：harness `preset/build.go:502` 设置 `cfg.ReturnArgumentErrors = true`；contrib acp 测试及部分 harness/examples 测试使用 `DispatchConfig`；无下游设置 `ToolMetadata.ReturnArgErrors`。`Services` 仅被 `execution/scope_test.go`、`scope_wave2_test.go` 使用，下游零使用。

**判断（与任务书不同）**：二者不是"重复声明"，而是输入与派生输出，删除任一会破坏 builder 的读取路径或 Dispatcher 的配置入口。真正的缺陷是文档未写明单一来源。

**动作**

| 动作 | 对象 |
|------|------|
| 保留 | 两个字段 |
| 文档 | 在 `ToolMetadata.ReturnArgErrors` 与 `DispatchConfig.ReturnArgumentErrors` 的 godoc 中写明：来源为 DispatchConfig，metadata 为只读投影，实现方不应单独设置 |
| 可选 | `Config.Services`：保留（已有类型化读取）；或在 v1 前删除，属 owner 决策（问题 7） |

**迁移**：仅注释与文档；批次 B0。

**测试策略**：新增一条表驱动测试：Dispatcher 配置 true/false 时，`DescribeTool` 返回的投影值与之一致（若现有测试已覆盖则不加）。

**预期 apidiff**：无（若删除 `Services`，则 `execution` 报告字段与方法删除）。

### 2.6 API-006：interfaces

**当前 API 与使用方**

- `interfaces/long_term_memory.go`：`LongTermMemory` 9 个方法（RecallPrefix、NamespaceFrom、BindTurn、EnqueueTurn、SnapshotRecall、HydrateRecall、NamespaceCacheVersions、EraseWithin、ErasesOnDelete），状态以不透明 `[]byte` JSON 跨边界；类型 `MemoryNamespaceVersion`、`MemoryTurnJob`。唯一实现是实验包 `memory.Memory`（`memory/builder_contract.go:12`）。使用方：`builder/config_options.go:140` 及 builder 内 memory_recall、model_cache、events、session_log 等。下游零使用。
- `interfaces/store.go:20`：`VectorStore` 与 `Document`。**修正**：goagent 内无非测试引用，但 goagent-contrib 的 `retrieval/vector_store.go:21,45`、`rag.go:18,38`、`retrieval/qdrant/vector_store_qdrant.go` 实现并使用它，godoc 也写明"实现见 goagent-contrib/retrieval"；examples `knowledge-assistant/internal/docs/index_test.go:264` 提及。不能按"无引用无实现"删除。
- `interfaces/retrieval.go`：`DocumentRetriever`、`RetrievalRequest`、`RequestRetriever`。contrib 实现 `RequestRetriever`（`retrieval_memory_store.go:138`、`qdrant/vector_store_qdrant.go:277` 等）。goagent 内仅 `builder/retrieval.go:108` 做类型断言，而 `builder/builder.go:144` 在构建期已校验"设置了 Filter 则 retriever 必须实现 RequestRetriever"，因此该断言不会 panic。

**选项（LongTermMemory）**

| 选项 | 内容 | 优点 | 缺点 |
|------|------|------|------|
| A | 冻结现状，标注"当前仅 `memory.Memory` 实现" | 零改动 | v1 后新增方法即破坏，9 个方法的集合是否最终未验证 |
| B（推荐） | v1.0 前不把 `LongTermMemory` 纳入承诺：保留在 interfaces 但在 API_STABILITY 的例外表中标注"experimental interface"，待出现第二个实现后再冻结 | 不阻塞 v1，也不造新位置 | 稳定包里出现一个不稳定接口，需 apidiff 过滤规则 |
| C | 移到 builder | 与唯一使用方同包 | 不可行：`memory`（第 4 层）不能导入 builder（第 5 层） |

**动作**

| 对象 | 动作 |
|------|------|
| `VectorStore`/`Document` | 保留；在 godoc 标注实现方位于 contrib；是否迁到 contrib 见问题 3 |
| `RequestRetriever` | 保留，无需改；仅在 `builder/retrieval.go` 的断言处加注释指向 builder.go 的构建期校验（可选） |
| `LongTermMemory` | 按问题 2 的决定处理 |

**测试策略**：若选 B，增加 apidiff 过滤的单元测试（脚本层）；若 A，无新增。

**预期 apidiff**：选 A/B 均无；若迁出 `VectorStore`，则 `interfaces` 报告删除。

### 2.7 API-010：core/state

**当前 API**：21 个导出：`CellRef`、`GoalAnchor`、`MechanicalState`（含 `NewMechanicalState/WithMechanicalState/MechanicalStateFrom`）、`PlanStep`、`PlanWorkspace`（含 `NewPlanWorkspace`）、`Provenance`、`ReviewRecord`、`SessionNarrative`、`StateCell`、`StepStatus`（及 Step* 常量）、`UnifiedState`（含 `NewUnifiedState/WithUnifiedState/UnifiedStateFrom`）、`WritebackReceipt`、`WritebackScope`。

**使用方**：builder（5 处）、tools（6 处）、workflow（`workflow/plan.go` 大量使用 `PlanStep/PlanWorkspace/ReviewRecord/Replan`）、multiagent、core/middleware、builder/contextpolicy；`builder/plan_step.go:40` 使用 `PlanStep`。下游只有 `GoalAnchor/NewUnifiedState/WithUnifiedState` 出现在 harness 与 contrib 各一个测试文件。**`SessionNarrative` 全仓零非测试使用，只有 `planes_test.go:245` 的 `TestSessionNarrativeWire`**；`NewMechanicalState` 无非测试调用方；`WritebackReceipt`、`ReviewRecord` 各 1-2 处使用。

**判断**：包因 workflow/builder 的计划编排而合理稳定，"整体过宽"不成立；零使用的类型才是需要收缩的部分。

**动作**：删除 `SessionNarrative` 及其测试；`NewMechanicalState`、`WritebackReceipt` 是否保留视问题 8（保守：保留，仅登记为后续观察项，因它们有使用方或构造语义）。

**迁移（批次 B1）**；**测试**：删除测试，确认 `go build ./...` 与 `go vet ./...` 通过。**预期 apidiff**：`core/state` 报告 `SessionNarrative` 删除。

### 2.8 API-011：包边界

**逐包判断**

| 包 | 现状证据 | 动作 |
|----|---------|------|
| `llm/common` | 22 个导出；仅 `llm/providers` 的 5 个文件与 `memory/memeval/run.go:185,189`（仅 `common.IsRetryable`）导入；下游零使用 | 移为 `internal/llmcommon`，移出稳定清单，删除其 coverage gate（`llm/common 83`、`llm/common/base.go 83`）；`memeval` 改为依赖 `llm` 或 `errors` 中的等价判断（实施时确认 `IsRetryable` 的所在） |
| `llm/providers` | 21 个导出；下游只用 `NewDeepSeekWithOptions`（10 处）、`NewGeminiWithOptions`（9）、`NewOpenAIWithOptions`（7），以及类型 `OpenAIProvider`、`GeminiProvider`（出现在签名中）；`StreamEvent` 仅 `examples/llm/gemini-verify/main.go:179` 使用 | 删除遗留配置结构构造器 `NewDeepSeekStreaming(config *LLMOptions)`、`NewGeminiStreaming(config)`、`NewOllamaClientSimple(model)`，保留 `*WithOptions` 族；`StreamEvent`、`TokenWithMetadata` 评估后决定 |
| `core/durable/migrate` | 4 个导出（`OperationOptions/OperationRef/OperationReport/OperationsV1`）；仅示例测试使用；下游零使用；源自 e5af700e；coverage gate 85 | 一次性迁移工具，不应承诺 v1 稳定：移出稳定清单（或删除），见问题 5 |
| `constants` | 230 个导出常量 / 19 个文件（llm.go 66、memory.go 33、tools.go 32、http.go 15 等）；下游只用 24 个（约 10%）；本仓库内约 254 处导入；apicheck 规定 constants 只能导入标准库 | 只冻结协议标识符：Role*、SessionEvent*、Workflow*、Multiagent*、Provider*/`Provider` 类型、Env*、Tool* 名称、FinishReason*；调优类 Default*/Max* 移入各使用包内部。改动面大（约 254 处导入），放最后一批，且需问题 6 确认 |
| `llm/providers`、`llm/common` 并行改动 | 另一 agent 正在改 `llm/providers` 实现与 `llm/common` | B3 必须在这些改动合入后再开，避免文件冲突 |

下游使用的 24 个 constants 为：DefaultMemoryJobAttempts、ToolMemorySave、DefaultImageTokens、SessionEventTurnStart/TurnEnd/UserMessage/BoundarySnapshot、ToolLoadSkill、SkillMaxEntries、SkillMaxResourceDepth、ToolReadSpill、ToolWorkspaceList/Read/Write、ProviderOpenAI/Gemini/Custom（及 `Provider` 类型）、EnvDeepSeekAPIKey、EnvDeepSeekBaseURL、EnvGeminiAPIKey、DeepSeekBaseURL、WorkflowStart、WorkflowEnd、MultiagentFinish。其中 `DefaultMemoryJobAttempts`、`DefaultImageTokens`、`SkillMax*`、`DeepSeekBaseURL` 属调优类，是"只冻结协议标识符"的反例，实施时需决定保留还是让下游改自有常量（见问题 6）。

**测试策略**：`go build ./...` 与 `scripts/verify_imports.sh` 为主；`llm/providers` 删除构造器后，retry、stream、tool schema 现有测试须全绿；`internal/llmcommon` 迁移保持原测试与覆盖率（移动文件，不降门槛）。

**预期 apidiff**：`llm/common` 整包消失（stable 过滤后体现为 package removed）；`llm/providers` 删除 3 个构造器；`core/durable/migrate` 视选项；`constants` 大量符号删除。

### 2.9 API-007（P3）

稳定包非测试文件中 `interface{}` 文本计数（粗略 grep）：tools 35、builder 24、core/middleware 16、tools/middleware 12、interfaces 11、core 11、core/state 6、llm/providers 5，合计约 120。任务书所述 `GetMetrics() map[string]interface{}` 未在稳定包中核实：唯一的 `GetMetrics()` 在 `observability/metrics.go:42`，返回 `*Metrics`，且 observability 为实验包。建议不单独成批，在对应批次顺手把触及文件中的 `interface{}` 换成 `any`，不做专项重构。

## 3. 推荐 v1.0 稳定包清单（相对现有 26 项的差异）

| 包 | 变化 | 理由 |
|----|------|------|
| `llm/common` | 移出（内部化） | 仅内部使用，下游零引用 |
| `core/durable/migrate` | 移出（或删除） | 一次性迁移工具 |
| `core/middleware` | 保留，但内容收缩 | `Spec.Middleware`、`plugin.Contribution` 依赖 |
| `core/state` | 保留 | workflow/builder 的计划编排依赖 |
| `mcp/remote` | 保留，登记第三方暴露 | harness 生产路径 |
| `interfaces` | 保留；`LongTermMemory` 按问题 2 标注 | 见 2.6 |
| `constants` | 保留，但内容收缩为协议标识符 | 见 2.8 |

结果：26 项 -> 24 项（若 migrate 删除而非降级，coverage-gates.txt 中对应条目一并删除）。其余 22 项不变。`scripts/stable-packages.txt` 与 `scripts/coverage-gates.txt` 必须同批修改（每个稳定包须有 gate，移出后要删对应行，否则检查会报多余条目）。

## 4. 破坏性变更清单

1. `core`：`Runnable` 删 `Pipe/Batch/WithConfig`；删 `RunnablePipe/NewRunnablePipe`、`RunnableSequence/NewRunnableSequence`、`RunnableConfig`、`BaseRunnable`；`PanicHandler/PanicMetricsCollector/PanicLogger/PanicHandlerRegistry/GlobalPanicHandlerRegistry/SetGlobal*` 删除；`RecoverPanic/ReportPanic/CallSafely` 签名变化，新增 `WithPanicHook/PanicHook/PanicReport`。
2. `core/middleware`：删 `DynamicPrompt`、`Authentication`、`CircuitBreaker`、`RandomDelay`、`RateLimiter`、`Validation`、`Transform` 及其构造器与方法。
3. `builder`：删 `ConfigureForRAG/ConfigureForChatbot/ConfigureForAnalysis`、`QuickAgent`、`RAGAgent`、`ChatAgent`。
4. `core/state`：删 `SessionNarrative`。
5. `llm/common`：整包移入 internal。
6. `llm/providers`：删 `NewDeepSeekStreaming(config)`、`NewGeminiStreaming(config)`、`NewOllamaClientSimple`（`StreamEvent`、`TokenWithMetadata` 待定）。
7. `core/durable/migrate`：移出稳定清单（或删除）。
8. `constants`：调优类常量移出（范围依问题 6）。
9. 可选：`execution.Config.Services` 及 `Services()`（问题 7）。
10. 规则变更：移除 API_STABILITY 的"先 Deprecated 再删"。

## 5. 批次顺序与依赖

```mermaid
flowchart TD
    B0["B0 规则与登记<br/>API_STABILITY / api-exposure / godoc 注释"] --> B1
    B1["B1 删除死代码<br/>middleware 7 项 / builder presets+quick / SessionNarrative"] --> B2
    B2["B2 Runnable 收缩 + panic hook<br/>core / workflow / tools / multiagent"] --> B3
    P["并行 agent 合入<br/>llm/providers, llm/common 实现改动"] --> B3
    B3["B3 llm/common 内部化 + providers 遗留构造器"] --> B4
    B4["B4 稳定清单与 coverage-gates 调整<br/>llm/common / migrate"] --> B5
    B5["B5 constants 拆分"] --> R["goagent 发布（auto-tag）"]
    B2 --> C1
    B3 --> C1
    C1["C1 contrib 升级<br/>删 Pipe/WithConfig 桩 / BaseRunnable"] --> C2
    C2["C2 harness / examples / oncall-agent 升级"]
    R --> C1
```

| 批次 | 内容 | 范围 | 依赖 |
|------|------|------|------|
| B0 | 改写 API_STABILITY(.md/_CN.md)；新增第三方暴露登记；`ReturnArgErrors` godoc；`LongTermMemory` 标注 | 仅文档与脚本表 | 无 |
| B1 | API-002 删除项、API-003、`SessionNarrative`、7 份文档改写 | core/middleware、builder、core/state、docs | B0 |
| B2 | API-001 | core、workflow、tools、multiagent、testing/panictest、docs | B1（避免 presets 引用悬空） |
| B3 | API-011 的 llm/common 与 providers | llm/*、memory/memeval、scripts | 并行 agent 的 llm/providers、llm/common 改动已合入 |
| B4 | stable-packages.txt、coverage-gates.txt、migrate 处置 | scripts、core/durable/migrate | B3 |
| B5 | constants 拆分 | 全仓 import | B4，且问题 6 已决 |
| C1/C2 | 下游升级 | 各下游仓库 | 对应 goagent 批次发布后；contrib 按依赖分层打 tag，须 `GOWORK=off` |

每批一个 PR，带 `breaking-change` 标签，CHANGELOG 用现有"破坏性变更（稳定包 X）/ 迁移 / 原因"格式写入 `## [Unreleased]`。发版依赖 auto-tag，不手动打 tag。

## 6. 对 API_STABILITY.md 的修订建议

1. 删除"先 Deprecated 并保留一个 minor"表述，改为第 1.2 节规则（EN 与 `_CN` 同步）。
2. "Road to v1.0"清单增加：第三方类型暴露已登记；稳定接口的实现方数量已标注；第 3 节的清单变化已落地。
3. 新增"第三方类型暴露"表（mcp/remote、execution、core/observe）。
4. 新增"v1 后新增导出符号"检查：新符号默认放实验包，满足"有下游使用方或本仓库生产使用方"才进稳定包。
5. 保留现有"传递性暴露"表（full/identity/alias）不变。

## 7. 测试与验证策略

**每批通用验收**（均使用 `taskset -c 2,3,6-27`，开发机核 0/8 有故障；GOTMPDIR 不指向机械盘）

```bash
bash scripts/verify_imports.sh          # 须 0 findings
go vet ./...                             # 结论看退出码，不看 rtk 输出
taskset -c 2,3,6-27 go test -race ./...
make fmt
ALLOW_BREAKING=1 bash scripts/check_api_compat.sh   # 输出核对 apidiff 报告与本文第 4 节一致
```

此外：新增或删除稳定包时核对 `coverage-gates.txt`；删除的名字确认已写入 `scripts/apicheck/retired_api.go`。

**下游影响对比（临时 go.work）**

1. 用 `git worktree add` 取一份 master 副本（用 `git -C <绝对路径>`，不靠 cd）。
2. 对每个下游模块（contrib 的约 19 个子模块、harness、examples、oncall-agent）各写一个临时 go.work，内容为 `use` 下游模块与 goagent 副本（先指向 master 副本，再指向工作区）。
3. 各自执行 `GOWORK=<该文件> go vet ./...`，只比较两次输出的差异，差异即本批改动造成的新增编译错误；不加 `GOFLAGS=-mod=mod`，不跑会改写 go.mod/go.sum 的 `GOWORK=off` 基线。
4. contrib 在 master 上本就有缺包失败，用 grep 对 `core.Runnable`、`core.RunnableConfig`、`NewRunnablePipe`、`BaseRunnable`、`SetGlobal*` 等被删符号做补充核对。
5. 涉及运行时语义的批次（B2 的 panic 行为）须在两侧各跑下游测试再对比；已知基线失败：contrib integration 有 3 项在 master 上即失败，harness `TestCompactionInLoop` 已失败，对比时排除。
6. 迁移说明验证：把下游复制到 scratchpad，使用绝对路径的 replace，按 CHANGELOG 的迁移步骤逐条改写并编译。

**证据局限**：公开代码检索（`gh search code`）仅对 5 个符号完成，其余因 `HTTP 403` 速率限制中断，故"外部未知用户"的风险只能由 owner 判断；下游计数基于各仓库当前 pin 的 goagent 版本。

## 8. 下游升级要点（C1/C2）

- contrib：`tools/practical`、`tools/database` 删除 `Pipe/WithConfig` 桩；`retrieval/retriever.go` 去掉对 `core.BaseRunnable` 与 `NewRunnablePipe` 的依赖；按依赖分层打 tag，tag 时 `GOWORK=off`，CI 的 go.work 会掩盖模块间旧伪版本。
- harness：`core.Runnable[` 与 `NewRunnableFunc` 各 1 处，验证即可。
- examples：`StreamRunnable`、`NewRunnableFunc` 使用处核对；`plugin/hooks` 的 middleware 用法不受影响。

## 9. 需要 owner 决策的问题

1. 全局 panic 注册表如何处理？
   1. 改为 ctx 携带的单一 hook（本方案，推荐）。
   2. 保留注册表，只删除 `SetGlobal*` 全局 setter，注册表由 `execution.Scope` 持有。
   3. 完全不改。
   推荐 1：零下游使用，符合"宿主拥有资源"，消除进程级可变状态。
2. `LongTermMemory`（9 方法、唯一实现）如何处理？
   1. 冻结现状。
   2. 保留位置，标注"实验性接口"，出现第二个实现后再冻结（推荐）。
   3. 移出 interfaces（不可行，见 2.6）。
3. `VectorStore`/`Document` 是否迁往 goagent-contrib？
   1. 保留在 interfaces，标注实现方（推荐）。
   2. 迁至 contrib（goagent 内无引用，但会多一次 contrib 间破坏）。
4. 第三方类型暴露规则是否采用，是否扩展 `exposurecheck` 校验？
   1. 保留类型 + 文档登记，不扩展脚本（推荐，成本最低）。
   2. 保留类型 + 扩展脚本校验。
   3. 包装 mcp 类型（不推荐）。
5. `core/durable/migrate` 如何处置？
   1. 移出稳定清单，保留为实验包（推荐）。
   2. 直接删除（零下游，但丢失一次性迁移能力）。
   3. 保持稳定。
6. `constants` 拆分范围？
   1. 本次不拆，v1.0 后只作增量冻结。
   2. 拆分：只冻结协议标识符，调优类移入内部（改动约 254 处导入；下游用到的 `DefaultMemoryJobAttempts`、`DefaultImageTokens`、`SkillMax*`、`DeepSeekBaseURL` 需另行处理）。
   3. 先只删除零引用常量，不移动。
   推荐 3 作为起步，再决定是否做 2。
7. `execution.Config.Services any` 是否删除？
   1. 保留（已有 `ServicesOf[T]`，推荐）。
   2. 删除（下游与生产代码零使用，测试需改写）。
8. `NewMechanicalState`、`WritebackReceipt`、`ReviewRecord` 等低使用符号是否一并收缩？
   1. 本次只删除 `SessionNarrative`（推荐）。
   2. 一并删除无非测试调用方的符号。
9. 下游是否与 goagent 锁步升级？
   1. 每个 goagent 破坏批发布后立即升级 contrib，再升级 harness/examples（推荐，与 Clean Break 一致）。
   2. 累积到 B5 之后一次升级（下游长期停留在旧版本，且 contrib 已有基线失败，风险更大）。
10. API_STABILITY 采用第 1.2 节的统一 Clean Break 规则？
    1. 采用（推荐）。
    2. 保留"先 Deprecated"，仅在 v1.0 之前豁免。

## 10. 本方案未覆盖与风险

- 未执行任何构建与测试，所有"零引用"结论来自 grep 与 `go doc`，实施每批前需重跑。
- 公开代码检索受限（第 7 节）。
- 并行 agent 的实现改动可能引入新的导出符号，B3 开始前应重新比对 `go doc -short`。
- 删除项合计较多，建议严格按批次，一个 PR 不跨批；B2 与 B5 影响面最大，建议各自在独立会话中复审。
