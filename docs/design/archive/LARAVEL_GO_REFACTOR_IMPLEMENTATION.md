# GoAgent 架构优化实现改造技术文档

日期：2026-12-06。状态：Wave 1、Wave 2 及 Wave 3 非破坏性扩展项已实施并通过全量回归验证（剩余破坏性 API 清理项待独立 breaking PR 推进）。  
关联提案：[LARAVEL_GO_ARCHITECTURE_ADOPTION.md](LARAVEL_GO_ARCHITECTURE_ADOPTION.md) | 硬编码专项审计：[HARDCODING_AUDIT_AND_REFACTOR.md](HARDCODING_AUDIT_AND_REFACTOR.md)

---

## 0. 改造总览与工程约束

本文是 [LARAVEL_GO_ARCHITECTURE_ADOPTION.md](LARAVEL_GO_ARCHITECTURE_ADOPTION.md) 的**可施工级实现改造文档**，给出每个波次（Wave 1 / Wave 2 / Wave 3）的精确包路径、Go 接口与结构体定义、逐文件改动清单、改造前后代码对照、`scripts/apicheck` 规则扩展以及验收门禁。

### 0.1 必须遵守的硬性约束
1. **零兼容层（Clean Break）**：所有重命名、字段迁移或接口替换均一步到位，同步更新全仓调用方、测试、示例与文档，不保留过渡 wrapper、类型别名或双轨开关。
2. **宿主拥有资源**：任何改造不得引入隐式默认持久化存储、隐式环境变量读取或由框架关闭宿主资源的逻辑。
3. **8 层单向导入边界**（以 `scripts/apicheck/main.go` 为准）：
   - 第 0 层：`constants`、`errors`、`interfaces`、`codec`、`core/logging`
   - 第 1 层：`internal`、`utils`、`cache`、`parsers`、`skills`、`core/usage`、`core/state`、`core/internal`、`tools/toolargs`
   - 第 2 层：`llm`、`store`、`revision`、`harness`、`core/durable`、`core/middleware`、`core/session`、`core/budget`、`core/observe`
   - 第 3 层：`core`
   - 第 4 层：`tools`、`workflow`、`memory`、`observability`
   - 第 5 层：`builder`、`a2a`、`mcp`、`devtools`
   - 第 6 层：`execution`、`multiagent`、`plugin`、`evaluation`
   - 第 7 层：`management`、`testing`、`scripts`、`cmd`、`examples`
4. **编解码统一**：除 `codec/` 外禁止直接导入 `encoding/json*` 或 YAML 库，统一使用 `codec/json`、`codec/yaml`。

```mermaid
flowchart TD
    L0["Layer 0: interfaces / errors / constants / core/logging"]
    L1["Layer 1: internal/execscope (单载体 + Clock)"]
    L2["Layer 2: core/durable / core/budget / core/observe / core/session"]
    L4["Layer 4: tools / workflow"]
    L5["Layer 5: builder (薄壳) + builder/internal/* (执行引擎)"]
    L6["Layer 6: execution (Scope 写入单载体) / plugin"]
    L7["Layer 7: testing/agenttest + 契约测试套件"]

    L6 --> L5
    L6 --> L4
    L6 --> L2
    L6 --> L1
    L5 --> L4
    L5 --> L2
    L5 --> L1
    L4 --> L2
    L4 --> L1
    L2 --> L1
    L1 --> L0
```

---

## 1. Wave 1：确定性时钟底座、测试狗食化与 AI-First 导航

**目标**：在不破坏公开业务 API 的前提下，先铺好单载体底座（`internal/execscope`）、清零核心路径裸 `time.Now()`、让 `testing/agenttest` 成为一线测试默认入口并补齐契约测试、建立 AI-First 导航体系。

### 1.1 新增第 1 层单载体包 `internal/execscope`

新建包：`internal/execscope/scope.go` 与 `internal/execscope/scope_test.go`。  
导入约束：仅导入标准库（`context`、`time`）与第 0 层 `interfaces`、`core/logging`，**零依赖任何第 2–7 层业务包**。

```go
// Package execscope carries an immutable runtime view in context so lower
// layers can read host-supplied capabilities via minimal consumer interfaces
// without circular imports or context key proliferation.
package execscope

import (
	"context"
	"time"

	"github.com/kart-io/goagent/interfaces"
)

type key struct{}

// With binds an opaque scope value into ctx. Callers should pass an immutable
// runtime view implementing the capability methods expected by consumers.
func With(ctx context.Context, view any) context.Context {
	if ctx == nil || view == nil {
		return ctx
	}
	return context.WithValue(ctx, key{}, view)
}

// Find extracts the bound runtime view asserted to consumer interface T.
func Find[T any](ctx context.Context) (T, bool) {
	var zero T
	if ctx == nil {
		return zero, false
	}
	v, ok := ctx.Value(key{}).(T)
	return v, ok
}

// Clock returns the deterministic Clock from ctx, or interfaces.SystemClock()
// when no scope or clock is bound.
func Clock(ctx context.Context) interfaces.Clock {
	if c, ok := Find[interface{ Clock() interfaces.Clock }](ctx); ok {
		if clk := c.Clock(); clk != nil {
			return clk
		}
	}
	return interfaces.SystemClock()
}

// Now returns the current business/event time from ctx's deterministic clock.
// Do NOT use this for distributed lease expiration or monotonic wall deadlines.
func Now(ctx context.Context) time.Time {
	return Clock(ctx).Now()
}
```

> **设计要点**：`execution.Scope` 只需实现 `Clock() interfaces.Clock`（以及 Wave 2 中扩展的其他能力读取方法），在 `Scope.Bind(ctx)` 中调用一次 `execscope.With(ctx, s)`，所有第 2–5 层核心包即可零耦合读取时钟。

### 1.2 核心包裸 `time.Now()` 清零改造清单

#### 时钟分类红线
- **业务/事件时钟（改用 `execscope.Now(ctx)` 或实例注入 `interfaces.Clock`）**：事件时间戳、会话记录时间、模型/工具缓存 TTL、状态更新时间、默认 SessionID 生成、观测耗时统计。
- **租约/墙钟（显式保留系统时钟，并加 `// wallclock:` 注释声明）**：分布式租约过期检查（`core/durable/leasestore`）、底层单调耗时基准测量。

#### 逐包精确改动清单（非测试生产文件）

| 包路径 | 文件与现状命中数 | 改造方式 |
| --- | --- | --- |
| `core/observe/` | `event.go`(3)、`log.go`(1) | 将 `time.Now()` 替换为 `execscope.Now(ctx)`（事件时间戳与观测延迟受 `agenttest.Travel` 控制） |
| `core/session/` | `event.go`(1)、`store.go`(1) | `Append` / 事件构造接收 `ctx`，时间戳改用 `execscope.Now(ctx)` |
| `core/state/` | `planes.go`(2) | 状态更新时间戳改用 `execscope.Now(ctx)`（无 `ctx` 的纯构造辅助显式传入 `now time.Time`） |
| `core/middleware/` | `middleware.go`(3)、`advanced.go`(2) | 请求/响应时间戳与窗口统计改用 `execscope.Now(ctx)` |
| `core/logging/` | `logging.go`(1) | 若属第 0 层不可导 `internal/execscope`，则仅在日志字段无注入时间时保留系统时间并入白名单 |
| `core/budget/` | `controller.go`(2) | 已支持 `WithClock`，无显式 Clock 时在 `Bind`/`Reserve` 优先回退 `execscope.Clock(ctx)` |
| `core/durable/` | `file_store.go`(1)、`leasestore/store.go`(1) | `file_store.go` 操作记录时间使用注入 `Clock` / `execscope.Now(ctx)`；**`leasestore/store.go` 租约过期显式保留系统墙钟**，防止 `Travel` 误踢活跃租约 |
| `builder/` | `config_options.go`(1)、`configurable_agent.go`(2)、`presets.go`(1) | `configurable_agent.go` 与 `presets.go` 改用 `execscope.Now(ctx)`；`DefaultAgentConfig()` 移除 `time.Now().UnixNano()` 生成默认 `SessionID`（改在 `Build(ctx, spec)` 时通过 `execscope.Now(ctx)` 延迟生成） |
| `tools/` | `binding.go`(3)、`dispatcher.go`(2)、`function_tool.go`(1)、`pipeline.go`(6)、`writeback.go`(1)、`middleware/caching.go`(1)、`middleware/logging.go`(1)、`spill/spill.go`(1) | 执行记录与缓存过期时间统一改用 `execscope.Now(ctx)` |
| `cache/` | `simple_cache.go`(6) | 为 `SimpleCache` 增加可选 `clock interfaces.Clock` 字段（默认 `interfaces.SystemClock()`），Get/Set 含 `ctx` 时优先用 `execscope.Clock(ctx)` |
| `workflow/` | `refund/service.go`(1) | 改用 `execscope.Now(ctx)` |

#### `scripts/apicheck` 新增时钟守卫规则
在 `scripts/apicheck/main.go` 中新增 AST 检查函数 `checkWallClock(file string, fset *token.FileSet, f *ast.File) []finding`：
- **检查范围**：非测试代码，目录前缀属于 `core/`、`builder/`、`tools/`、`workflow/`、`cache/`。
- **拒绝模式**：调用 `time.Now()`（含别名导入）。
- **合法豁免**：
  1. 明确声明的墙钟白名单文件（`core/durable/leasestore/store.go`、`core/logging/logging.go`、`interfaces/clock.go`）；
  2. 或该行带有显式注释 `// wallclock: <reason>`（用于单调耗时统计或外部协议签名）。
- 在 `scripts/apicheck/main_test.go` 补充正/反例回归测试。

---

### 1.3 `testing/agenttest` 增强、Dogfood 与契约测试套件

#### A. 增强 `testing/agenttest/harness.go`
当前 `Harness` 已提供 `WithRunID`、`WithSessionID`、`WithTimeout`、`WithBudget`、`WithDurable`、`WithPrincipal`、`Clock()`、`Travel()`、`Freeze()`。在此基础上补充 3 个高频测试入口，消灭单测装配样板：

```go
// testing/agenttest/harness.go 新增方法

// WithSessionLog attaches the harness's in-memory session.MemoryStore to the
// returned Spec so session replay tests need zero manual store wiring.
func (h *Harness) ConfigureSpec(spec builder.Spec, agentID string) builder.Spec

// BuildAgent configures and builds an agent wired to this harness's Scope,
// SessionLog, and Clock; fails the test immediately on build error.
func (h *Harness) BuildAgent(spec builder.Spec, agentID string) *builder.ConfigurableAgent

// NewDispatcher builds a tools.Dispatcher from the provided tools and fails t on error.
func (h *Harness) NewDispatcher(cfg tools.DispatchConfig, ts ...interfaces.Tool) *tools.Dispatcher
```

#### B. 首批 Dogfood 迁移清单（以真实测试验证 API 顺手度）
将以下 5 个高样板测试文件迁移到 `testing/agenttest` + `testing/mocks.ScriptedClient`：
1. `execution/integration_test.go`（原 ~85 行手动装配 → 预计缩减至 ~25 行）
2. `builder/durable_turn_test.go`
3. `builder/handle_durable_test.go`
4. `builder/session_log_test.go`
5. `builder/model_cache_run_test.go`（直接用 `h.Travel(...)` 确定性测试缓存 TTL 过期，消除 `time.Sleep`）

**改造前后对照示例**：
```go
// 改造前（builder/durable_turn_test.go 典型样板，~25 行）
store, err := durable.NewFileStore(t.TempDir())
require.NoError(t, err)
ctx := durable.WithJournal(durable.WithExecutionKey(t.Context(), "run-1"), store)
reg := tools.NewRegistry()
require.NoError(t, reg.Register(myTool))
disp, err := tools.NewDispatcher(reg, tools.DispatchConfig{})
require.NoError(t, err)
agent, err := builder.Build(ctx, builder.Spec{
    Client: client, Tools: disp.Tools(),
    Config: builder.AgentConfig{DurableScope: "a1", SessionID: "s1", SessionLog: memSession},
})
require.NoError(t, err)

// 改造后（agenttest，5 行）
h := agenttest.New(t, agenttest.WithDurable())
disp := h.NewDispatcher(tools.DispatchConfig{}, myTool)
agent := h.BuildAgent(builder.Spec{Client: client, Tools: disp.Tools()}, "a1")
out, err := agent.AsRunnable().Invoke(h.Context(), "hi")
```

#### C. 补齐公开契约测试套件
参考已有的 `core/durable/storetest/storetest.go` 和 `cache/cachetest/cachetest.go`，补齐另外两个核心抽象的契约套件：
1. `core/session/sessiontest/sessiontest.go`：`RunStoreContract(t *testing.T, newStore func(t *testing.T) session.Store)`
   - 覆盖：追加写顺序不变量、按 SessionID 隔离、`DeriveMessages` 确定性重放、`Fork` 独立性、`DurableStore` 联合写入、`Clock` 时间戳一致性、并发追加安全。
   - 在 `core/session/store_test.go` 中对 `MemoryStore` 和 `FileStore` 直接调用该契约套件。
2. `llm/llmtest/contract.go`：`RunToolStreamClientContract(t *testing.T, client llm.ToolStreamClient)`
   - 覆盖：文本增量流式输出、多工具调用参数流式拼接、上下文取消立即收敛、终态单次发出不变量。

---

### 1.4 AI-First 工程导航体系

1. **新增根目录 `AGENTS.md`**：
   - 与 `CLAUDE.md` 保持核心原则一致，补充“任务 → 包路径 → 核心文档”路由表、验证命令与 Skills 索引。
2. **新增 `.agents/skills/`（5 个领域 Skill + 1 个文档定位脚本）**：
   - `.agents/skills/building-agents/SKILL.md`
   - `.agents/skills/writing-tools-and-plugins/SKILL.md`
   - `.agents/skills/durable-execution-and-workflows/SKILL.md`
   - `.agents/skills/testing-goagent/SKILL.md`
   - `.agents/skills/goagent-architecture-guardrails/SKILL.md`
   - `.agents/skills/building-agents/scripts/docs-path.sh`（执行 `go list -m -f '{{.Dir}}/docs' github.com/kart-io/goagent`，供下游模块精准定位版本匹配文档）

---

## 2. Wave 2：单一运行态 Scope 与 `Spec`/`Scope` 配置归属重划

**目标**：消灭 `Scope.Bind` 的 8 层 `context.WithValue` 扇出与跨组件重复传参；修复 `durable` 静默降级；清晰划线“定义态 `Spec`”与“运行态 `Scope`”。

### 2.1 `execution.Scope` 单载体化改造

#### 改造 `execution/scope.go`
让 `*execution.Scope` 实现各子系统按最小接口断言的能力方法：

```go
// execution/scope.go 新增只读访问方法（满足各子系统消费端最小接口）
func (s *Scope) Clock() interfaces.Clock       { return s.config.Clock }
func (s *Scope) ExecutionKey() string          { return s.config.RunID }
func (s *Scope) JournalStore() durable.Store   { return s.config.Journal }
func (s *Scope) SessionLog() session.Store     { return s.config.SessionLog }
func (s *Scope) Logger() logging.Logger        { return s.config.Logger }
func (s *Scope) Budget() *budget.Controller    { return s.config.Budget }
func (s *Scope) Observer() observe.Observer    { return s.config.Observer }
func (s *Scope) Tracer() trace.Tracer          { return s.config.Tracer }
```

简化 `Scope.Bind(ctx)`：
- **改造前**：连续调用 8 次 `context.WithValue`（`scopeKey`、`tools.WithSessionID`、`durable.WithExecutionKey`、`durable.WithJournal`、`observe.WithRunID`、`observe.WithObserver`、`observe.WithTracer`、`budget.Bind`）。
- **改造后**：
  1. 冲突检查（检查 `execscope` 是否已绑定 Scope，或底层散装 key 是否与 `Scope` 冲突）；
  2. 绑定 `interfaces.BindAuthority`（若 `Principal.Valid()`）；
  3. **一次** `ctx = execscope.With(ctx, s)` 写入单载体；
  4. 应用 `Timeout`（若有）与 `budget` 取消钩子。

#### 各子系统消费端改造（保留单包独立嵌入回退）
以 `core/durable`、`core/observe`、`core/budget`、`tools` 为例，读取函数统一改为“优先 `execscope.Find` → 回退单包 key”：

| 包与函数 | 最小消费接口断言 | 改动文件 |
| --- | --- | --- |
| `durable.ExecutionKey(ctx)` | `interface{ ExecutionKey() string }` | `core/durable/context.go` |
| `durable.JournalStore(ctx)` | `interface{ JournalStore() durable.Store }` | `core/durable/operation.go` |
| `budget.FromContext(ctx)` | `interface{ Budget() *budget.Controller }` | `core/budget/controller.go` |
| `observe.RunIDFromContext(ctx)` | `interface{ RunID() string }` | `core/observe/event.go` |
| `observe.ObserverFromContext(ctx)` | `interface{ Observer() observe.Observer }` | `core/observe/event.go` |
| `observe.TracerFromContext(ctx)` | `interface{ Tracer() trace.Tracer }` | `core/observe/event.go` |
| `tools.SessionIDFrom(ctx)` | `interface{ SessionID() string }` | `tools/pipeline.go` |
| `builder` 读取 `SessionLog`/`Logger` | `interface{ SessionLog() session.Store }`、`interface{ Logger() logging.Logger }` | `builder/session_log.go`、`builder/logging.go` |

### 2.2 消除重复传参与 `durable` 静默降级

1. **修复 `durable.Do` 静默降级**（`core/durable/operation.go`）：
   ```go
   // 当 Journal 与 ExecutionKey 只绑定了其一时，显式报错而非静默跳过日志
   hasStore := JournalStore(ctx) != nil
   hasKey := ExecutionKey(ctx) != ""
   if hasStore != hasKey {
       return zero, agentErrors.New(agentErrors.KindInvalidConfig,
           "durable: Journal 与 ExecutionKey 必须同时绑定（推荐使用 execution.Scope.Bind）")
   }
   ```
2. **消除 `RunID` 与 `Journal` 重复传参**：
   - `execution.Config` 新增可选 `BudgetConfig *budget.Config`（或提供 `Scope.NewDurableBudget(cfg budget.Config)` 工厂）：自动填入 `RootKey = s.RunID()`、`Store = s.JournalStore()`、`Clock = s.Clock()`，不再要求宿主手动传三遍再互检。
   - `workflow.DurableGraph.Invoke(ctx, req)`：当 `req.RunID == ""` 时自动从 `durable.ExecutionKey(ctx)`（即 `Scope.RunID()`）继承；`workflow.DurableConfig.Store` 为空时在执行期允许从 `durable.JournalStore(ctx)` 继承（显式传入不同 Store 则报错防误用）。

### 2.3 `builder.Spec` 与 `execution.Config` 归属重划（Clean Break）

#### 配置归属完整映射表（原 47 字段收敛）

**1. 迁入 `execution.Config`（运行态 / 宿主环境）**：

| 原位置 | 新位置 | 说明 |
| --- | --- | --- |
| `AgentConfig.SessionLog` | `execution.Config.SessionLog`（优先）+ `Spec.Context.SessionLog`（轻量场景可选兜底） | 服务端宿主随 `Scope` 注入；轻量 CLI/单测无 `Scope` 时仍可直接通过 `Spec.Context.SessionLog` 传入（若两边同时提供且非同一实例则报错，杜绝静默覆盖） |
| `AgentConfig.Logger` | `execution.Config.Logger` | 宿主日志实例，通过 `execscope` 透传全核（无 Scope 时回退 `slog.Default`） |
| `AgentConfig.UsageHook` | `execution.Config.UsageHook` | 根执行用量钩子，与 `Budget` 同属运行态计量 |
| `AgentConfig.SessionID` | 统一由 `execution.Config.SessionID`（或 `tools.WithSessionID`）提供 | 删除 `AgentConfig.SessionID`，消灭两边冲突与优先级歧义 |

**2. 收敛后的 `builder.Spec`（定义态，按 5 个语义子结构体分组）**：

```go
// builder/spec.go（Wave 2 目标形态）
type Spec struct {
	Client          llm.Client
	SystemPrompt    string
	Tools           []interfaces.Tool
	Dispatcher      *tools.Dispatcher
	State           *state.UnifiedState
	Middleware      []middleware.Middleware // Wave 3 进一步收敛
	Retriever       interfaces.DocumentRetriever
	Retrieval       RetrievalConfig
	Compaction      *contextpolicy.Compaction
	Images          *ImageConfig
	ErrorHandler    func(error) error
	InputSerializer InputSerializer
	Metadata        map[string]any

	Identity IdentityConfig // AgentID, DurableScope, TurnMigration
	Loop     LoopConfig     // MaxIterations, Timeout, PersistTimeout, ParallelToolCalls, ReturnDirectTools, EmptyAnswerRetries, ToolErrorFeedback, ReplayablePartialOutput, InterruptedModelResends, MaxRequestRecoveries
	Model    ModelConfig    // MaxTokens, Temperature, TemperatureSet, Reasoning, ModelCache, TokenEstimator
	Context  ContextConfig  // SessionLog (轻量无 Scope 兜底), Offloads, LongTermMemory, SessionState, PromptSections, PromptContexts
	Hooks    HooksConfig    // PreStep, ToolFilters, RequestHooks, RequestErrorHooks, TurnStopping
	Output   OutputConfig   // OutputFormat, CustomOutputPrompt, OutputValidators
}
```

#### 宿主完整接入代码改造前后对照

```go
// 改造前：Store、RunID、SessionID、SessionLog、Clock 分散在 4 处
store, _ := durable.NewFileStore(dir)
ctrl, _ := budget.NewDurable(budget.Config{RootKey: runID, MaxModelCalls: 10}, store, budget.WithClock(clk))
scope, _ := execution.NewScope(execution.Config{
    RunID: runID, SessionID: sessID, Journal: store, Budget: ctrl, Observer: obs, Clock: clk,
})
ctx, cancel, _ := scope.Bind(ctx)
defer cancel()
spec, _ := execution.ConfigureSpec(builder.Spec{
    Client: client, Dispatcher: disp,
    Config: builder.AgentConfig{SessionLog: sessStore, Logger: logger, MaxIterations: 5},
}, scope, "order-agent")
agent, _ := builder.Build(ctx, spec)

// 改造后：运行态全归 Scope，定义态全归 Spec，零重复传参
scope, _ := execution.NewScope(execution.Config{
    RunID: runID, SessionID: sessID, Journal: store, SessionLog: sessStore,
    BudgetConfig: &budget.Config{MaxModelCalls: 10}, Observer: obs, Logger: logger, Clock: clk,
})
ctx, cancel, _ := scope.Bind(ctx)
defer cancel()
agent, _ := builder.Build(ctx, builder.Spec{
    Client: client, Dispatcher: disp,
    Identity: builder.IdentityConfig{AgentID: "order-agent", DurableScope: "order-agent"},
    Loop:     builder.LoopConfig{MaxIterations: 5},
})
```

---

## 3. Wave 3：扩展范式收敛与 `builder` 包拆瘦

**目标**：从 5 套并行扩展机制做减法；将 `builder` 根包拆瘦为薄壳 + `builder/internal/*`，把公共导出类型从 46 个收敛至 ≤20 个。

### 3.1 只读观察收口：退役 `core.Callback`

当前全仓非测试生产代码仅 **5 个非示例文件**直接引用 `core.Callback`：`builder/builder.go`、`builder/configurable_agent.go`、`builder/spec.go`、`plugin/install.go`、`plugin/plugin.go`（外加 5 个 `examples/` 文件）。

**改造步骤**：
1. 核对 `core.Callback` 生命周期事件（Start/End/Error/ToolStart/ToolEnd/LLMStart/LLMEnd）在 `core/observe.Event` 中是否全部存在；若有缺失字段，在 `core/observe.Event` 补齐。
2. 从 `builder.Spec`、`plugin.Contribution` 与 `builder` 运行时移除 `Callbacks []core.Callback` 字段与广播代码，所有只读观察统一经 `execution.Scope.Observer`（或 `observe.WithObserver`）消费。
3. 移除 `core/callback.go` 及其测试，更新 `examples/` 与 `docs/guides/EXTENSION_CONTRACT*.md`。
4. 在 `scripts/apicheck` 的退役检查中禁止重新引入 `Callbacks` 字段。

### 3.2 拦截范式收敛：`core/middleware` 审计精简 + 按身份覆写

在 Agent 执行内核中，95% 的真实扩展发生在**模型回合内（Loop Hooks）**与**工具调用内（`tools.Pipeline`）**，而非多轮 Turn 最外层。因此 Wave 3 对 `core/middleware` 采用**“先做减法、不盲目重造大框架”**的克制策略：

1. **审计现有调用方**：排查全仓 27 处 `middleware.Middleware` 引用，将属于“提示词/请求改写”的中间件下沉为标准 `PreStep` / `RequestHook`，将属于“纯观测/计时”的中间件收口到 `observe.Observer`。
2. **精简外层拦截契约**：若仍需保留极少量 Turn 级外层横切能力，移除 `sync.Pool` 池化的 `MiddlewareRequest`/`MiddlewareResponse`（消除 `any` 装箱与池化生命周期风险），收敛为极简函数钩子：

```go
// core/middleware/middleware.go（Wave 3 精简形态）
package middleware

import "context"

// Handler executes one agent invocation turn.
type Handler[I, O any] func(ctx context.Context, input I) (O, error)

// Middleware wraps an invocation handler with a stable identity.
type Middleware[I, O any] struct {
	Name string
	Wrap func(next Handler[I, O]) Handler[I, O]
}

// Chain composes middlewares in outer-to-inner order.
func Chain[I, O any](base Handler[I, O], mws ...Middleware[I, O]) Handler[I, O]
```

3. **在 `plugin.Compose` 中支持按身份增量覆写**：详见第 4.2 节。

### 3.3 `builder` 根包拆瘦（36 生产文件 → 壳层 + 4 个内部子包）

`builder/internal/*` 仍归属第 5 层 `builder` 前缀，无需修改 `scripts/apicheck` 分层表。

#### 文件归属拆分计划

| 目标包 | 迁入文件 | 职责边界 |
| --- | --- | --- |
| `builder/`（公共薄壳） | `spec.go`, `builder.go`, `config_options.go`, `configurable_agent.go`, `handle.go`, `events.go`, `loop_hooks.go`, `errors.go`, `presets.go`, `quick_builders.go`, `runnable.go`, `capabilities.go`, `doc.go` | 仅暴露稳定构造契约、`Spec`、运行时门面（`ConfigurableAgent` / `Handle` / `AsRunnable`）与公开 Hook 类型 |
| `builder/internal/loop` | `tool_events.go`, `durable_turn.go`, `loop_exhausted.go`, `plan_step.go`, `execution_gate.go`, `panic.go` | 原生工具循环状态机、持久回合回放、执行门控、panic 边界 |
| `builder/internal/modelcall` | `model_call.go`, `model_cache.go`, `model_cache_key.go`, `model_budget.go`, `agent_usage.go`, `output_validation.go`, `image_resolver.go` | 模型请求组装、重试与错误恢复、响应缓存、用量归属、输出校验与图片解析 |
| `builder/internal/sessionsync` | `session_log.go`, `long_term_memory.go`, `memory_recall.go`, `retrieval.go`, `offload.go` | 会话日志读写推导、长时记忆召回、RAG 检索与结果卸载适配 |
| `builder/internal/logging`（或直接内聚到 `builder/logging.go`） | `logging.go` | 内部结构化日志辅助 |

#### 导出符号面收敛目标
- **改造前**：46 个导出类型 + 43 个导出函数。
- **改造后**：根包导出类型收敛至 **≤20 个**（保留 `Spec`、`IdentityConfig`/`LoopConfig`/`ModelConfig`/`ContextConfig`/`HooksConfig`/`OutputConfig`、`ConfigurableAgent`、`Handle`、`PendingInput`、`AgentOutput`、`AgentEvent`、`HookRule`、5 类 Hook 签名、`PromptSection`/`PromptContext`、`ModelCache`、`ImageConfig`、`RetrievalConfig`），其余内部快照、缓存键、事件分发器、门控与辅助类型全部私有化或下沉 `builder/internal/*`。

---

## 4. 宿主扩展与后续模块扩展支持方案

为确保改造不仅服务内核整洁，更直接提升**宿主应用自定义扩展**与**后续独立模块（`goagent-harness`、`goagent-contrib`、业务领域 Plugin）**的接入能力，补充以下 4 项扩展机制设计：

### 4.1 宿主强类型服务透传（Wave 2 纳入）
- **痛点**：宿主应用通常拥有自定义业务依赖（数据库连接、租户配置、内部 RPC 客户端、审批回调服务），需要在自定义 `Tool`、`Loop Hook` 或 `Workflow` 节点中使用。当前 `execution.Scope` 只有固定内核字段，宿主被迫自行维护另一套零散的 `context.WithValue` key。
- **方案**：借鉴 `laravel.ServicesOf[T](ctx)`，在 `execution.Config` 中增加可选字段 `Services any`（由宿主拥有并管理生命周期，框架不感知具体类型也不关闭），随单载体 `execscope` 透传：
  ```go
  // execution/scope.go
  type Config struct {
      // ... 原有内核运行态字段
      Services any // 宿主自定义强类型服务容器（只读透传，框架不解析、不关闭）
  }

  // ServicesOf extracts the host-supplied services value bound to ctx.
  func ServicesOf[T any](ctx context.Context) (T, bool) {
      var zero T
      s, ok := FromContext(ctx)
      if !ok || s.config.Services == nil {
          return zero, false
      }
      v, ok := s.config.Services.(T)
      return v, ok
  }
  ```
- **收益**：宿主只需在业务侧写一行薄封装 `func Services(ctx context.Context) *MyServices`，即可在任意 Tool、Hook、Workflow 节点中类型安全地读取宿主依赖，内核保持 0 业务耦合。

### 4.2 后续模块/插件能力边界补全（Wave 2–3 纳入）
当前 `plugin.Plugin` 已支持进程级启停（`Starter`）、依赖拓扑（`Dependent`）、命名空间隔离（`plugin/<name>/<hook>`）与持久意图版本签名（`Name@Version`），但后续独立模块（如安全治理模块、审计模块、长上下文模块）还存在两处扩展缺口：

1. **补齐 `plugin.Contribution` 治理与上下文扩展点**：
   - 新增 `ToolPreHooks`、`ToolGuards`、`ToolAround`、`ToolPostHooks`（接入 `tools.Pipeline`），让独立安全/审计模块可以作为标准 Plugin 注入工具准入与审批规则，而无需宿主手工拼装 `DispatchConfig`。
   - 新增 `Offloads []*contextpolicy.Offload`，允许独立上下文治理模块贡献结果卸载策略。
2. **赋予宿主对插件的细粒度覆写/屏蔽能力（`plugin.ComposeOption`）**：
   ```go
   // plugin/install.go 新增选项：确保“宿主恒定拥有最终控制权”
   plugin.ExcludeTools("shell_exec")                        // 屏蔽第三方插件中的个别高危工具
   plugin.RemoveHook("plugin/default-retry/on-error")       // 移除插件贡献的特定 Hook
   plugin.ReplaceHook("plugin/default-retry/on-error", rule) // 原地替换为宿主自定义实现
   ```
   - 所有排除/替换结果同样进入持久运行的 `Name@Version` 意图指纹，保证恢复确定性。

### 4.3 外部存储/Provider 模块的“契约自证”（Wave 1 纳入）
后续 `goagent-contrib` 或宿主自研模块（如 Postgres/Redis `durable.Store`、`session.Store`、自定义 `llm.ToolStreamClient`、`cache.Cache`）接入时，统一通过四套公开契约测试自证兼容性：

| 扩展点 | 契约测试套件 | 状态 |
| --- | --- | --- |
| `durable.Store` | `core/durable/storetest` | 已有，Wave 1 补充“缺 key 报错”与时钟边界用例 |
| `cache.Cache` | `cache/cachetest` | 已有，Wave 1 补充 `Clock` 确定性 TTL 用例 |
| `session.Store` | `core/session/sessiontest` | **Wave 1 新增** |
| `llm.ToolStreamClient` | `llm/llmtest` | **Wave 1 新增** |

### 4.4 `ConfigurableAgent` 并发复用契约澄清（文档与设计对齐）
- 明确标注：`builder.Spec` 是**无状态、可并发复用的定义态蓝图**；而 `builder.Build` 产出的 `*ConfigurableAgent` 因持有进程内 `UnifiedState` 与串行 `execution_gate`，属于**单会话/单运行执行体**。
- 多租户高并发宿主应缓存/复用 `builder.Spec`（或经 `plugin.Compose` 合成的 `Spec`），按请求/会话经 `execution.Scope.Bind(ctx)` + `builder.Build(ctx, spec)` 构造轻量实例，避免多请求共享同一 `*ConfigurableAgent` 触发隐式串行排队。

---

## 5. 跨波次同步与 Clean-Break 检查清单

每个波次在合入前必须完成以下同步工作：

1. **文档同步**（遵循双语规范）：
   - `CHANGELOG.md`：记录所有破坏性变更与迁移指引（Wave 2、Wave 3 必须记录）。
   - `docs/architecture/ARCHITECTURE.md`、`docs/architecture/IMPORT_LAYERING.md`：更新 `internal/execscope`、`builder/internal/*` 与 `apicheck` 时钟守卫说明。
   - `README.md` / `README_CN.md`、稳定包 `README*.md`、`docs/guides/BUILDER_API_REFERENCE*.md`、`docs/guides/HOST_INTEGRATION*.md`、`docs/guides/EXTENSION_CONTRACT*.md`。
2. **零残留扫描**：
   - 使用全局正则检索已移除/重命名的旧字段与符号（如 `AgentConfig.SessionLog`、`AgentConfig.SessionID`、`Spec.Callbacks`、`core.Callback`），确认生产代码、测试、示例与非迁移章节文档均为 0 残留。

---

## 6. 分波次验证命令矩阵

每个波次交付前在仓库根目录依次执行以下门禁，全部通过后方可提交：

```bash
# 1. 导入分层、codec 约束、常量归属与时钟守卫（必须 0 findings）
bash scripts/verify_imports.sh

# 2. apicheck 自身回归测试
go test ./scripts/apicheck/

# 3. 静态分析
go vet ./...

# 4. 全仓并发竞态与回归测试（含新增契约测试）
go test -race ./...

# 5. 代码格式化与导入分组排序
make fmt

# 6. API 兼容性检查
#    Wave 1（无破坏性 API 变更）：
bash scripts/check_api_compat.sh
#    Wave 2 / Wave 3（Clean-Break 破坏性重构）：
ALLOW_BREAKING_API=1 bash scripts/check_api_compat.sh
```

### 各波次量化验收标准

| 波次 | 必须满足的量化验收条件 |
| --- | --- |
| **Wave 1** | 1. `core/*`、`builder/*`、`tools/*`、`workflow/*`、`cache/*` 非测试代码裸 `time.Now()` 除白名单墙钟外为 **0 处**；<br>2. `agenttest.Travel` 能确定性控制会话/观测/缓存/预算时间戳，无 `time.Sleep`；<br>3. 至少 5 个核心高样板测试完成 `agenttest` 迁移；<br>4. `sessiontest.RunStoreContract` 与 `llmtest.RunToolStreamClientContract` 全部通过；<br>5. `AGENTS.md` 与 5 个 `.agents/skills/` 上线并通过脚本验证；<br>6. 完成 [HARDCODING_AUDIT_AND_REFACTOR.md](HARDCODING_AUDIT_AND_REFACTOR.md) Wave 1 项（统一 Shell 元字符、清理生产包假引擎/死代码、导出 `FinishReason`/`durable` 状态/`usage.Source` 常量）。 |
| **Wave 2** | 1. `execution.Scope.Bind` 仅写入 1 个 `execscope` 单载体；<br>2. `durable.Do` 缺失 `ExecutionKey` 或 `Journal` 其一时显式返回 `KindInvalidConfig`；<br>3. `AgentConfig` 平铺大结构体彻底移除，`builder.Spec` 仅含定义态分组配置；<br>4. 宿主接入完整 Agent 的装配代码不再重复传递 `RunID`/`SessionID`/`Journal`；<br>5. 完成 [HARDCODING_AUDIT_AND_REFACTOR.md](HARDCODING_AUDIT_AND_REFACTOR.md) Wave 2 项（`llm.ErrorClassifier`/`ModelProfile` 剥离 MiniMax 耦合、`builder`/`memory` 提示词模板化、解耦 `compaction` 中文前缀解析）。 |
| **Wave 3** | 1. `core.Callback` 彻底移除，观察链路 100% 统一至 `observe.Observer`；<br>2. `core/middleware` 完成精简收敛且 `plugin.Compose` 支持按身份 `Replace`/`Remove`；<br>3. `builder` 根包导出类型数量 ≤20 个；<br>4. 完成 [HARDCODING_AUDIT_AND_REFACTOR.md](HARDCODING_AUDIT_AND_REFACTOR.md) Wave 3 项（`management` 枚举常量化、`observability` 统一属性键、`parsers`/`evaluation` 模板化）；<br>5. 全仓 `go test -race ./...`、`verify_imports.sh` 全绿且无旧符号残留。 |
