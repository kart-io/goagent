# GoAgent v0.80.0+ 独立架构与代码深度审计报告

> **审计性质**：独立第三方只读架构与源码级深度审计（不修改任何业务代码、接口、测试或 Git 状态）
> **审计对象**：`github.com/kart-io/goagent`（主分支 `master`，`v0.80.0`）及生态四仓边界（`goagent-contrib`、`goagent-harness`、`goagent-examples`）
> **审计角色视角**：AI Agent 架构师 / Go 资深架构师 / 分布式系统专家 / 安全与治理专家 / Harness 架构师 / 测试与质量专家

---

## 1. 执行摘要

GoAgent (`v0.80.0`) 已经不是一个“套壳 LLM 循环库”，而是当前 Go 生态中少数在**工程纪律、持久执行语义、声明式治理边界与确定性测试基础设施**上达到高水准的 Agent Execution Kernel：

- **真正成立的核心工程基础**：8 层静态导入边界（`scripts/apicheck` 零违规）、零兼容层 Clean Break 演进纪律、宿主拥有资源（Store/Budget/Scope/Clock）、统一编解码边界（`codec/json` 封装 Go 1.27 `encoding/json/v2` 且保持 v1 持久化字节兼容）、12 类正交错误内核、确定性时钟守卫（10 个核心根目录）、全仓 `-race` 零竞态通过（5m31s 全绿），以及面向真实故障模型的 `core/durable`（fail-closed `OperationPolicy`、`ReconcilableTool`、租约续期与 fencing）。
- **但距离“成熟的 v1.0.0 Agent Execution Kernel”仍存在若干必须提前闭合的结构性缺口与高危实现缺陷**：
  1. **P0 安全/治理绕过**：`tools/middleware.Wrap` 无条件声明 `execscope.TransparentWrapper`，导致 `middleware.Caching`（及任何短路 `next` 的中间件）在包装 `Dispatcher.Tools()` 后，于缓存命中时**完全绕过** `Dispatcher` 授权、`AuthorityScope`、污点审批、`Pipeline` 守卫、预算扣减、观测审计与结果打标（`tools/middleware/wrap.go:92-97`、`tools/middleware/caching.go:180-199`）。
  2. **P0/P1 持久恢复语义缺口（三连击）**：
     - `v0.80.0` 新增的租约丢失取消 `ctx` 机制在 `session.DurableStore` 与 `leasestore.SessionStore` 上**完全失效**，且 `leasestore.Store.renew()` 跳过 `h.cancel == nil` 的会话租约导致已丢失的租约永久滞留续租列表，直接波及始终使用 `session.DurableStore` 的 `management.Worker`（`core/durable/leasestore/store.go:601`、`management/worker.go:776`）。
     - `core/budget.Controller.transaction` 先提交共享租户池 `pool.settle()` 再写运行账本 `store.Save()`，持有过期租约的僵尸实例可在运行账本被 fencing 拒绝前，用过期/偏低的用量覆盖共享池记录（`core/budget/controller.go:305-321`）。
     - 父 `workflow.DurableGraph` 无法识别子 `DurableGraph.AsChildRunnable()` 在 `ApprovalNodes` 上的暂停信号，导致父图不进入 `Waiting` 而直接报错失败（`workflow/interrupt.go:25-49`、`workflow/durable_runnable.go:193-207`）。
  3. **P1 治理覆盖跨入口不一致与污点断裂**：
     - `NewRunnableToolFactory` / `HandoffTools` 在持久重放时丢失子 Agent 内部产生的所有污点（`tools/runnable_tool.go:227`）。
     - `workflow.Graph` / `multiagent`（`Sequential`/`RouterSupervisor`/`Loop`/`ParallelStep`）节点间**完全不传播污点**，且 `builder` 禁止宿主通过 `ctx` 共享 `UnifiedState`（`builder/configurable_agent.go:64-67`）。
     - `Pipeline.RevokeGrants` 使用精确 `DelegationChain` 匹配而非前缀匹配（父级撤销无法级联子委派），且 `GrantStore.Load` 位于 `Lock` 之外存在 TOCTOU 竞态（`tools/pipeline_grants.go:232,326-328`）。
     - `HandoffTools` 将子 Agent 的 `KindPermissionDenied` 和 `budget.ErrDeadlineReached`（`ctx.Err()==nil` 时，因 `IsBudgetStop` 遗漏 `ErrDeadlineReached`）吞没为 `ToolOutput{Success: true}` 交还模型（`core/budget/errors.go:32-34`、`multiagent/handoff_tools.go:147-160`）。
  4. **P1 认知能力 × 执行拓扑正交性尚未完全兑现**：无工具 Agent（0-tool 分类器/路由/审查器/纯对话）被硬性阻断于 `Compaction`、`PromptSections`、`PromptContexts`、`PreStep`、`RequestHooks`/`ResponseHooks`、`Handle.Start` 以及 `execution.NewGovernedSpec` 之外（`builder/capabilities.go:12-45`、`execution/governed.go:53-55,76-78`）。
  5. **P1 端到端可观测性断裂**：`observability/` 包在全仓非测试代码中**零引用**；跨 HTTP/MCP/A2A 入口、异步 `management` 命令队列、出站 `mcp/remote`/`a2a/remote`/`llm/providers`、以及持久暂停/恢复边界存在 4 处完整 Trace 断链；嵌套 `DurableGraph` 还会覆写业务 `RunID`（`workflow/durable.go:188`）。
  6. **生态多仓演进割裂**：`goagent` 主仓采用高速 Clean Break（已至 `v0.80.0`），但本地生态三仓（`goagent-contrib`、`goagent-harness`、`goagent-examples`）仍停留在 `goagent v0.72.0` 契约，且 `v0.80.0` 变更了 `leasestore.Backend.RenewLeases`、`Store.Lock`、`MetadataOverride`、`ToolOverrides` 等签名，跨仓版本协同治理显著滞后。

**总评结论**：GoAgent 的**核心架构方向正确、工程底座扎实、具备冲刺 v1.0.0 的基础**；但在打上 `v1.0.0` 标签之前，**必须解决上述 P0/P1 结构性与正确性缺陷**，并厘清 `goagent` 内核与 `goagent-harness`/`goagent-contrib` 的版本协同及实验模块毕业/外迁边界。

---

## 2. 审计范围和版本信息

### 2.1 主仓与远端状态核验

| 项目 | 实测结果 |
| --- | --- |
| **审计日期** | `2026-12-23`（本地时区 `+08:00`） |
| **主仓路径** | `/Users/costalong/code/go/src/github.com/kart/goagent` |
| **当前分支** | `master`（跟踪 `origin/master`） |
| **本地 HEAD SHA** | `1d4c0d178ef4a2b30d236b6918d837fc3fe59af3` |
| **远端 `origin/master` SHA** | `1d4c0d178ef4a2b30d236b6918d837fc3fe59af3`（与本地完全一致） |
| **最新 Release Tag** | `v0.80.0`（指向 `1d4c0d17`） |
| **工作区初始状态** | Clean（无未提交修改） |
| **Go 版本与工具链** | `go.mod`: `go 1.27.0` / `toolchain go1.27.5`；实测运行环境 `go1.27.5 darwin/arm64` |

### 2.2 相对于参考提交 `5ae050d8`（PR #70）与近期演进的变化

- 参考提交 `5ae050d8d79c33a2a71e7ced4a7e4f06dc517d7f` 是 `Merge pull request #70 from kart-io/feat/r2-r4-execution-governance`。
- `5ae050d8..1d4c0d17` 仅包含 1 个发布提交 `1d4c0d17 docs(changelog): 发布 v0.80.0`，两者代码完全一致；远端暂无高于 `v0.80.0` 的提交。
- **v0.77.0 → v0.80.0 核心演进脉络（经 `git log` 与 `CHANGELOG.md` 核实）**：
  - `v0.77.0`：v1 API 收缩——`core.Runnable` 缩减至 `Invoke`/`Stream`、全局 PanicRegistry 改为 `ctx` 钩子 `WithPanicHook`、`llm/common` 内化为 `llm/internal/common`、`core/durable/migrate` 降级实验包（稳定包从 26 收敛至 24）、删除场景预设与 `Initialize`/`Shutdown`。
  - `v0.78.0`：上下文信任治理——检索证据独立为请求期消息并记录 `retrieval/context` 持久操作、检索与长期记忆召回默认打污点、工具 `AdditionalContext` 并入 `tool` 消息并打污点。
  - `v0.79.0`–`v0.79.2`：消息带外 `llm.Kind` 区分锚点与摘要（防用户伪造前缀）、会话日志新增 `session/schema` 版本拒绝旧格式日志、删除内核中零调用方的 `workflow.PlanExecutor` / `multiagent.AdversarialReviewer` / `core/state.PlanWorkspace` / `interfaces.ExternalAcceptanceProbe`、`memory_search` 与 `recall_history` 补齐只读声明。
  - `v0.80.0`（PR #70）：执行治理与租约加固——工具自报 `ReadOnly`/`ConcurrentSafe`/`DangerLow` 须经宿主 `MetadataOverride` / `ToolOverrides` 确认；`tools/middleware.Caching` 仅缓存宿主白名单工具；`core/durable.Store.Lock` 改为返回 `(lockCtx, unlock, err)` 并在租约丢失时以 `ErrLeaseLost` 取消 `lockCtx`；`core/budget` 新增 `LineageLimits` 与 `ErrAgentCallLimit`；`builder` 无上限工具循环须显式声明 `Loop.Unbounded: true`；`core/observe.Event` 新增 `HostConfirmed`；`media/image` 新增文生图包。

### 2.3 生态关联仓库本地与远端基线（只读观测）

| 仓库 | 本地 HEAD SHA | 远端主分支 SHA | 本地 `go.mod` 锁定 GoAgent 版本 | 说明 |
| --- | --- | --- | --- | --- |
| `goagent` | `1d4c0d17` (`master`) | `1d4c0d17` (`master`) | 本仓 (`v0.80.0`) | 主审计对象 |
| `goagent-contrib` | `6d042168` (`master`) | `6ceba250` (`master`) | `v0.72.0`（全部 18 个子模块） | 远端有未拉取提交；本地源码仍为 v0.72 契约 |
| `goagent-harness` | `d310ae21` (`main`) | `35f83833` (`main`) | `v0.72.0` | 远端有未拉取提交；本地无 `core/taskspace` 集成 |
| `goagent-examples` | `c75de958` (`main`) | `12993b34` (`main`) | `v0.72.0`（4 个模块） | 远端有未拉取提交 |

> 注：遵守只读审计原则，未对任何仓库执行 `git pull`、`git fetch` 或分支切换。对生态三仓的代码分析均严格基于当前可读取的本地代码快照，并在第 14 节标明远端差异项。

---

## 3. 当前整体架构

### 3.1 8 层静态分层与模块全景

GoAgent 通过 `scripts/apicheck/main.go:27-36` 将全部非测试代码硬性划分为 8 个有向无环层级（0–7），只允许导入同层或低层包，并叠加了针对 `constants`、`interfaces`、`errors`、`codec`、`core`、`execution`、`plugin`、`multiagent` 与 `skills` 的专门禁令（`docs/architecture/IMPORT_LAYERING.md`）：

```mermaid
flowchart TB
    subgraph L7["Layer 7: Control Plane, Verification & Samples"]
        mgmt["management (httpapi, mcpserver, a2a, adapters)"]
        testing["testing (agenttest, llmtest, mocks, replay)"]
        examples["examples & scripts/apicheck"]
    end

    subgraph L6["Layer 6: Host Assembly, Multi-Agent & Plugins"]
        exec["execution (Scope, ConfigureSpec, NewGovernedSpec)"]
        multi["multiagent (Sequential, Loop, RouterSupervisor, HandoffTools, Isolation)"]
        plug["plugin (Host, Compose, Dispatch)"]
        eval["evaluation (agentbench, executionbench, hitlbench)"]
    end

    subgraph L5["Layer 5: Agent Runtime & Remote Protocols"]
        builder["builder (Spec, ConfigurableAgent, ToolLoop, Handle, contextpolicy)"]
        mcp["mcp/remote"]
        a2a["a2a/remote"]
        dev["devtools (Recorder, Report)"]
    end

    subgraph L4["Layer 4: Execution Engines & Capabilities"]
        tools["tools (Registry, Dispatcher, Pipeline, policy, spill, middleware, taskspace)"]
        wf["workflow (Graph, DurableGraph, Branch, Parallel, Interrupt)"]
        mem["memory (Temporal Graph, Worker, Derivation, Governance)"]
        obs["observability (OTel/Prometheus - UNWIRED)"]
    end

    subgraph L3["Layer 3: Core Execution Contract"]
        core["core (Runnable, StreamRunnable, WithPanicHook, flow)"]
    end

    subgraph L2["Layer 2: Durable, Governance & Model Primitives"]
        llm["llm & llm/providers (OpenAI, DeepSeek, Gemini, Anthropic)"]
        durable["core/durable & leasestore"]
        session["core/session"]
        budget["core/budget"]
        observe["core/observe"]
        ts["core/taskspace"]
        coremw["core/middleware"]
        henv["harness/env"]
        rev["revision & store & media/image"]
    end

    subgraph L1["Layer 1: Internal Infrastructure & Leaf Capabilities"]
        internal["internal (execscope, processgroup, snapshot)"]
        state["core/state (UnifiedState, MechanicalState, GoalAnchor)"]
        usage["core/usage & tools/toolargs"]
        skills["skills & cache & utils"]
    end

    subgraph L0["Layer 0: Zero-Dependency Kernel Foundation"]
        l0["constants | errors | interfaces | codec (json/v2, yaml) | core/logging"]
    end

    L7 --> L6
    L6 --> L5
    L5 --> L4
    L4 --> L3
    L3 --> L2
    L2 --> L1
    L1 --> L0
```

### 3.2 核心模块直接依赖图（非测试代码）

```mermaid
graph TD
    execution --> builder
    execution --> tools
    execution --> budget["core/budget"]
    execution --> durable["core/durable"]
    execution --> observe["core/observe"]
    execution --> session["core/session"]
    execution --> llm

    multiagent --> workflow
    multiagent --> builder
    multiagent --> tools
    multiagent --> core
    multiagent --> state["core/state"]

    plugin --> builder
    plugin --> tools
    plugin --> observe

    management --> execution
    management --> builder
    management --> workflow
    management --> tools
    management --> session
    management --> budget
    management --> observe
    management --> revision

    builder --> contextpolicy["builder/contextpolicy"]
    builder --> core
    builder --> tools
    builder --> llm
    builder --> session
    builder --> durable
    builder --> budget
    builder --> observe
    builder --> state
    builder --> coremw["core/middleware"]

    workflow --> core
    workflow --> durable
    workflow --> budget
    workflow --> observe

    tools --> core
    tools --> durable
    tools --> budget
    tools --> observe
    tools --> state
    tools --> taskspace["core/taskspace"]
    toolmw["tools/middleware"] --> cache
    spill["tools/spill"] --> henv["harness/env"]

    memory --> durable
    memory --> session
    memory --> llm
    memory --> budget

    mcpremote["mcp/remote"] --> tools
    mcpremote --> durable
    a2aremote["a2a/remote"] --> tools
    a2aremote --> durable
    observability --> observe
```

关键边界验证：
- `builder`（L5）不导入 `memory`（L4），完全经由 `interfaces.LongTermMemory` 交互。
- `workflow`（L4）不导入 `builder`（L5）或 `llm`（L2），真正做到了图执行引擎与 Agent 实现解耦。
- `execution`（L6）不导入根 `core`（L3），保持宿主装配薄层定位。
- `observability`（L4）依赖 `core/observe`，但在整个仓库中**没有任何生产包反向导入 `observability`**。

### 3.3 关键执行链路（一次受治理持久工具回合）

```mermaid
sequenceDiagram
    participant Host as Host Service
    participant Scope as execution.Scope
    participant Agent as builder.ConfigurableAgent
    participant Gate as executionGate / durable_turn
    participant Session as core/session.Recorder
    participant Budget as core/budget.Controller
    participant LLM as llm.ToolStreamClient
    participant Disp as tools.Dispatcher & Pipeline
    participant Store as core/durable.Store

    Host->>Scope: NewScope + Scope.Bind(ctx) + ConfigureSpec
    Host->>Agent: AsRunnable().Invoke / Stream(ctx, input)
    Agent->>Gate: validateModelBudget + beginExecution + checkBounded
    Agent->>Session: OpenRecorder + CheckSchema(v1) + openSessionTurn
    Agent->>Store: durable.Do("retrieval/context") / memory.SnapshotRecall
    loop Round 0 .. MaxIterations-1
        Agent->>Agent: PreStep hooks (Compaction/Offload) + AuthorizeExposure(Layer 1)
        Agent->>Budget: ReserveAttributed (ModelRequests + ReservedTokens + Lineage)
        Agent->>Store: durable.Do("model/turn/N")
        Store-->>LLM: CompleteToolsStream (on cache/journal miss)
        LLM-->>Agent: ToolCalls or FinalText
        alt ToolCalls returned
            Agent->>Disp: Invoke (or InvokeUngoverned for confirmed ReadOnly bare tools)
            Disp->>Disp: Schema -> Authorize(Layer 2 + AuthorityScope) -> Taint Check
            Disp->>Budget: ReserveTool
            Disp->>Disp: Pipeline (Pre -> journaledApprove -> Guards -> Around -> Post)
            Disp->>Store: durable.Do("tool/" + CallID)
            Disp-->>Agent: ToolOutput (+ absorbTaint + offload)
        else FinalText returned
            Agent->>Agent: TurnStoppingHooks -> OutputValidators -> commitSessionTurn
        end
    end
    Agent-->>Host: AgentOutput + Usage + Observe Events
```

### 3.4 稳定包与实验包分布（`scripts/stable-packages.txt`）

- **24 个 v1 稳定包**：`builder`、`builder/contextpolicy`、`constants`、`core`、`core/budget`、`core/durable`、`core/logging`、`core/middleware`、`core/observe`、`core/session`、`core/state`、`core/usage`、`errors`、`execution`、`interfaces`、`llm`、`llm/providers`、`mcp/remote`、`tools`、`tools/middleware`、`tools/policy`、`tools/spill`、`tools/toolargs`、`workflow`。
- **实验包**：`memory`、`management`（及子包）、`multiagent`、`plugin`、`core/taskspace`、`tools/taskspace`、`a2a/remote`、`skills`、`tools/skill`、`revision`、`cache`、`codec`、`store`、`harness/env`、`observability`、`devtools`、`media/image`、`core/flow`、`core/durable/migrate`、内置工具（`tools/{compute,http,search,shell}`）、`evaluation`、`testing`、`utils`。

---

## 4. 四仓库职责与边界

### 4.1 职责划分与代码实证

| 仓库 | 定位 | 实际包含的能力（代码证据） | 归属合理性评价 |
| --- | --- | --- | --- |
| **`goagent`** | Agent Execution Kernel | 声明式 `builder` 工具循环、类型化 `workflow.Graph`、统一 `tools.Dispatcher`/`Pipeline`、`core/durable` + `leasestore` 租约引擎、`core/session`、`core/budget`、`core/observe`、`core/taskspace`、`llm/providers`、`mcp/remote`、`a2a/remote`、`skills`；以及**仍在仓内孵化的** `memory`、`management`、`multiagent`、`plugin`、`harness/env`、`media/image` | 执行路径边界清晰；但孵化模块（尤其是 `memory`、`management`、`media/image`、`tools/{http,shell,search}`）使主仓体积膨胀，需在 v1 前明确毕业或外迁策略 |
| **`goagent-contrib`** | 外部基础设施与生态适配器（18 个独立 Go 子模块） | `durable/pgstore`、`durable/gormstore`、`management`（pgx 存储）、`cache/redis`、`memory/pgvector`、`memory/qdrant`、`retrieval`（BM25/混合/RRF/Qdrant/Cohere/VertexAI）、`document`（PDF/Web/切片）、`httpagent`、`acp`、`tools/{practical,database,search}` | **划分规则非常优秀**（以第三方驱动依赖划线：无外部驱动的并发/租约状态机留在 `goagent`，具体数据库/向量库/协议驱动在 `contrib`） |
| **`goagent-harness`** | 工程型 Agent 装配层与运行组件库 | `preset`（多层级信任合并配置、16 个内置组件、Claude Code 钩子）、`planning`（固定图持久规划循环）、`sandbox`（macOS Seatbelt / Linux Bubblewrap+Landlock / Docker / SSH 沙箱）、`permissions`（会话权限与单次提权）、`tools/coding`（文件/命令/Git/Linter 工作区）、`background`（持久后台子工作）、`effects`（持久外部副作用 outbox） | **边界极佳**：单向依赖 `goagent`，完全不复制 LLM 循环或持久图引擎，而是复用 `builder` 钩子与 `workflow.DurableGraph` 构建工程能力 |
| **`goagent-examples`** | 端到端业务场景与评测案例（4 个模块） | DevOps、内容审核、自动回复、退款恢复（`workflow/refund`）、`products/knowledge-assistant`（消费 pgstore+redis+pgvector+qdrant+management）、`orchestration/{protocol-agent,httpagent}`、`09-searxng-agent` | 合理：业务规则与多组件拼装完全移出内核 |

### 4.2 边界重叠、跨仓依赖与内核轻量性审计

1. **反向依赖已被静态锁死（优秀）**：`scripts/apicheck/main.go` 显式禁止 `goagent` 任何代码（含 `examples/`）导入 `goagent-harness`、`goagent-contrib` 或 `github.com/jackc/pgx`。依赖拓扑严格单向：
   - `goagent-examples` → `goagent-contrib` / `goagent-harness` → `goagent`。
2. **存在的轻微职责重叠 / 滞留**：
   - **`harness/env` 留在 `goagent`**：被 `goagent/tools/spill`（使用 `LocalFS`）与 `goagent-harness`（`tools/coding`、`sandbox`）共同依赖，留在内核第 2 层是合理的共享抽象，但命名带 `harness/` 容易产生归属混淆。
   - **工作区抽象分处两仓**：`goagent` 在 `v0.76+` 引入了 `core/taskspace` + `tools/taskspace`（持久结构化任务工作区），而本地 `goagent-harness`（停在 `v0.72.0`）的 `coding.Workspace` 仍在内存中保存 `todos`（`goagent-harness/tools/coding/workspace.go:39`），尚未完成接入。
   - **子 Agent 委派存在三套并行机制**：内核 `tools.NewRunnableToolFactory`、内核 `multiagent.HandoffTools`、以及 Harness `preset.subagent`（前台+`background.Manager` 后台）。三者在权限交集、污点回传、审批等待透传、持久日志保留上行为不完全一致。
   - **`media/image`（v0.80.0 新增）与 `management/`、`memory/` 留在主仓**：`media/image` 是特定模态的文生图客户端，不属于 Agent 执行内核必需件；`management/` 是完整控制面服务（占测试耗时 80s+）；`memory/` 是庞大的时序知识图谱系统（占 `-race` 测试耗时 277s，约占全仓一半！）。虽然它们标为实验包，但留在主仓拉高了 CI 成本与概念复杂度。
3. **内核是否保持轻量、通用和可复用？**
   - **运行时依赖方面**：主仓 `go.mod` 直接依赖约 23 项，主要是三大 LLM SDK（`go-openai`、`anthropic-sdk-go/v2`、`genai`）、`modelcontextprotocol/go-sdk`、`a2a-go/v2`、`otel`、`prometheus`、`flock`、`yaml/v3`、`mapstructure/v2`（注：`mapstructure/v2` 仅被零生产调用方的 `codec.Convert` 使用）。无数据库驱动、无 Redis、无向量库、无 Web 框架，内核整体**较轻量且通用**。
   - **API 体积方面**：`builder/` 已有 38 个非测试文件（8,330 LOC），`builder.Spec` 超过 59 个配置字段，呈现“内核组装面持续膨胀”的趋势。
4. **跨仓库版本兼容与 API 稳定性管理（显著短板）**：
   - 主仓内部自动化防线极强（`scripts/check_api_compat.sh` + `exposurecheck` + `apicheck` + `retired_api.go` + `breaking-change` CI 标签校验）。
   - **但跨仓协同严重滞后**：`goagent` 从 `v0.72.0` 到 `v0.80.0` 连续 8 个次版本密集实施 Clean Break（如 `v0.80.0` 修改了 `leasestore.Backend.RenewLeases`、`Store.Lock`、`MetadataOverride`、`ToolOverrides`、`session/schema`），而 `goagent-contrib`（`pgstore`/`gormstore`）、`goagent-harness`、`goagent-examples` 本地仍全线锁定 `v0.72.0`。例如本地 `goagent-contrib/durable/pgstore/backend.go:107` 仍实现旧签名 `RenewLeases(...) error`，无法直接对接 `goagent v0.80.0` 编译；`goagent-harness/README.md:11` 甚至还写着过时的 `v0.60.2` 伪版本说明（与自身 `go.mod` 的 `v0.72.0` 不符）。

---

## 5. 认知能力 × 执行拓扑双轴审计

项目在 `docs/architecture/CAPABILITY_TOPOLOGY_SEPARATION.md` 中提出“认知能力轴（What & Why）× 执行拓扑轴（How）”双轴正交设计。以下通过源码逐项核验该设计是否真正成立。

### 5.1 认知能力轴逐项审计

| 认知能力 | 核心抽象与代码位置 | 是否独立于执行拓扑 | 耦合 / 重复 / 单模式局限（代码证据） | 成熟度 |
| --- | --- | --- | --- | --- |
| **1. 感知 Perception** | `builder.InputSerializer` (`builder/builder.go:21-31`)、`interfaces.DocumentRetriever` (`interfaces/retrieval.go:7-25`)、`builder.PromptSection`/`PromptContext` (`builder/loop_hooks.go:226-239`)、`skills.Catalog` (`skills/catalog.go`) | 基本独立于 `workflow`；但与 `builder` 内部模式耦合 | **单模式缺陷**：`PromptSections` 和 `PromptContexts` 在 `len(tools)==0` 或非 `ToolStreamClient` 时被 `validateLoopCapabilities` (`builder/capabilities.go:12-45`) 硬拒绝；而 `Retriever` 在纯对话和工具循环均可用 (`builder/events.go:222-240`)。检索默认打 `source:retrieval` 污点。 | `builder`/`interfaces` 稳定；`skills` 实验 |
| **2. 记忆 Memory** | 短期/工作记忆：`core/session.Store`、`core/state.UnifiedState`、`builder/contextpolicy` (`Compaction`/`Offload`/`RecallTool`)、`core/taskspace.Space`；长期记忆：`interfaces.LongTermMemory` (`interfaces/long_term_memory.go:33-60`)、`*memory.Memory` | 独立于 `workflow`；与 `builder` 有模式与会话耦合 | **单模式缺陷**：`Spec.Compaction` 向 `PreStep` 注入 `HookCompaction` (`builder/spec.go:103-129`)，导致 0-tool Agent 无法使用上下文压缩。**重复/重叠**：`memory.Index` (`memory/index.go:24-32`) 与 `interfaces.VectorStore` (`interfaces/store.go:21-56`) 形成两套向量接口；`MechanicalState`/`taskspace.Space`/`ResultStore` 三套工作状态语义独立但缺少统一导航。 | `session`/`state`/`contextpolicy` 稳定；`memory`/`taskspace`/`LongTermMemory` 实验 |
| **3. 推理 Reasoning** | `llm.Client` / `llm.ToolStreamClient`、`builder.ModelConfig` (`Reasoning`/`ModelCache`/`TokenEstimator`)、`runToolEvents` (`builder/tool_events.go:358-509`) | 高：通过 `AsRunnable()` 封装进 `StreamRunnable` | **单模式缺陷**：`RequestHooks`（动态模型路由）、`ResponseHooks`、`EmptyAnswerRetries` 仅在原生工具循环生效，0-tool 纯对话路径 (`builder/events.go:246-298`) 不触发。跨 Provider 不对称：Anthropic 拒绝 `WithReasoning` (`llm/providers/anthropic.go:75`)。 | 稳定 |
| **4. 行动 Action** | `interfaces.Tool`/`DescribedTool`/`ValidatableTool`、`tools.Dispatcher`/`Pipeline`/`Registry`、`tools.NewRunnableToolFactory`、`mcp/remote` | 高：`builder` 与 `workflow` 共享同一 `Dispatcher` | 存在 `middleware.Wrap` 破坏 `TransparentWrapper` 契约导致 `Caching` 绕过 `Dispatcher` 的严重缺陷（详见第 6.2 节）。 | 稳定 |
| **5. 反思 Reflection** | 在线：`TurnStoppingHook` (`builder/loop_hooks.go:196-204`)、`RequestErrorHook`、`ToolErrorFeedback`、`OutputValidator`；离线：`memory.Memory.reflect`/`planLesson` (`memory/worker.go:912-996`) | 在线反思强绑定工具循环；离线反思独立 | **单模式缺陷**：`TurnStoppingHook` 仅在原生工具循环且 `round+2 < MaxIterations` 时触发 (`builder/tool_events.go:163-164`)；0-tool Agent 仅有失败即终止的 `OutputValidator`。`RequestErrorHook` 的消息/客户端替换在持久运行中禁用 (`builder/spec.go:120`)。 | `builder` 钩子稳定；`memory` 反思实验 |
| **6. 协作 Collaboration** | `multiagent.HandoffPacket` (`multiagent/handoff.go:53-69`)、`multiagent.HandoffTools` (`multiagent/handoff_tools.go:61-110`)、`a2a/remote` (`a2a/remote/client.go`)、`core/taskspace.View` | `a2a/remote` 与 `taskspace` 独立；`HandoffTools` 与 `builder` 耦合 | **抽象边界耦合**：`HandoffTools` 与 `AgentStep` 绑定 `*builder.AgentOutput` (`multiagent/step.go:67`、`handoff_tools.go:25`)，无法直接面向通用 `core.Runnable[HandoffPacket, string]` 交接。 | 实验 |
| **7. 治理 Governance** | `interfaces.Principal`/`AuthorityScope`/`BindAuthority`、`execution.Scope`/`NewGovernedSpec`、`core/budget`、`core/durable`、`core/observe`、`core/state` 污点、`tools/policy`、`multiagent.IsolationPolicy` | **声称独立，实测存在跨拓扑断裂** | **两大结构性缺口**：(1) `execution.NewGovernedSpec` 硬性拒绝非 `ToolStreamClient` 及 0 工具 Agent (`execution/governed.go:53-55,76-78`)；(2) `UnifiedState.TaintedBy` 在 `workflow`/`multiagent` 图拓扑的节点间**完全丢失**。 | 除 `multiagent` 隔离外基本稳定 |

### 5.2 Memory 专项深度审计

1. **是否与 Agent Runtime 解耦？**
   - **导入层已彻底解耦**：`builder`（L5）不导入 `memory`（L4），完全通过 `interfaces.LongTermMemory` 的 9/10 个方法及不透明 JSON `[]byte` 交互（`builder/long_term_memory.go:35-79`、`memory/builder_contract.go:12`）。
   - **运行时仍有语义耦合**：配置 `LongTermMemory` 强制要求 `Spec.Context.SessionLog != nil`（`builder/long_term_memory.go:27-29`），因为提取异步消费 `session.Store` 序列号区间；`builder.ModelCache` 直接调用 `NamespaceCacheVersions`/`EraseWithin`/`ErasesOnDelete` 做物理擦除联动。
2. **是否被错误地当作普通 RAG？**
   - **明确不是普通 RAG**。`memory/` 是一套相当完备的**双时态认知记忆与派生治理引擎**：
     - 5 类认知记录（`fact`、`episode`、`reflection`、`skill`、`observation`，`memory/record.go:15-33`）；
     - 双时态建模（事件时间 `Occurred` + 有效时间 `ValidFrom`/`InvalidAt` + 摄入时间 `CreatedAt`）；
     - 实体关系时序图谱（`memory/graph.go`）+ 社区检测与摘要（`memory/community.go`）+ Personalized PageRank 多跳扩展（`memory/rank.go`）；
     - 混合评分（`α·Relevance + β·Recency + γ·Importance`，`Relevance = max(vector_cosine, char_bigram)`）、核心/常驻记忆槽位（`ContextLayout.CoreRunes`）与 MemGPT 风格主动管理工具有机结合（`memory/tools.go:19-124`）。
3. **更新、遗忘、回滚与隔离能力核验**：
   - **更新/替代**：支持 `Update` 与 `remember(..., replaces)` 乐观版本追踪。
   - **遗忘与物理擦除**：`Forget`（`memory/memory.go:689-754`）执行墓碑标记、敏感字段清零、级联吊销合并/反思/证据派生记录与图边（`cascadeTx`）、触发 `OnErase` 失效 `ModelCache`、压缩基础快照物理清除字节。
   - **租户级彻底清除（GDPR）**：`Purge`（`memory/scope.go:19-126`）通过 `SaveAll` 原子切换 `durable.Scoped` 命名空间并在 `RetireGrace` 后删除旧分区与向量索引。
   - **会话回滚（Rewind）**：`Rewound`（`memory/memory.go:762-867`）精确撤销被回退轮次产出的记录与派生，并恢复此前被其替代的旧记录/边（已被物理遗忘的除外）；支持基于 `RollbackWindow` + `DeletionLog` 在数据库 PITR 回档后重放遗忘记录。
4. **已确认的设计缺陷、未实现项与演进风险**：
   - **[实现缺口] 多命名空间读取半成品（`memory/recall.go:62,93,275-312,377`）**：`TurnMemory` 定义了 `Read [][]string` 且 `Hydrate` 按 `Read` 过滤，但 `Memory.Turn(ctx)` 硬编码 `Read: [][]string{ns}`，且 `Memory.snapshot()` 仅读取 `t.Write` 单命名空间，跨命名空间召回（如“组织规范 + 个人记忆”）实际不可用。
   - **[功能未实现] `KindObservation` 无自动产出链路（`memory/worker.go:420,973`）**：数据结构、证据极性（`supports`/`contradicts`）与级联删除均已实现，但 `extractKinds` 与 `reflect()` 均不生成 `KindObservation`，仅能手动调用 `Remember()` 写入。
   - **[扩展性风险 / 存储耦合] 单体 8 MiB 状态快照上限（`memory/durable_state.go:56-74`、`memory/memory.go:57-61`）**：`memory.Memory` 强绑定 `durable.Scoped`，将单个命名空间的全部 `Records`、`Entities`、`Edges`、`Communities`、`Jobs`、`Derivations` 序列化进单一 2-slot base+overlay 快照中，硬上限 `MaxStateBytes = 8 MiB`。高活跃租户/长期个人记忆将不可避免撞上 `errStateFull` 与写放大瓶颈；目前缺乏行级/图数据库存储适配缝隙。
   - **[抽象适配阻力] `interfaces.LongTermMemory` 难以无损容纳外部记忆架构**：接口的 `EnqueueTurn(MemoryTurnJob{Session, From, To})` 假设外部后端直接消费 GoAgent `session.Store` 序号，两阶段 `SnapshotRecall` + `HydrateRecall` 强绑定持久摘要重放，且内嵌 `ModelCache` 擦除方法。接入 Mem0、Zep 或纯向量后端需要大量胶水适配。

### 5.3 执行拓扑轴审计

| 拓扑类型 | 核心实现 | 统一抽象与边界保护 | 代码级审计结论 |
| --- | --- | --- | --- |
| **Chain** | `workflow.Graph.AddEdge`、`multiagent.Sequential` | `core.Runnable[I, O]`；`MaxSteps = len(steps)` | 清晰降维到 `workflow.Graph`，无重复引擎。 |
| **Router** | `workflow.Graph.AddBranch`、`multiagent.GuardRoute`、`RouterSupervisor` | 编译期+运行期目标白名单；`GuardRoute` 非法路由回退 `Fallback` | 路由器须纯函数；持久图中路由阶段单独设 `state.Routing = true` 检查点（`workflow/durable.go:303-318`），崩溃恢复时会重跑路由函数。 |
| **Parallel** | `workflow.Graph.AddParallel`、`multiagent.ParallelStep`、`ParallelToolCalls` | `MaxConcurrency` 工作池；先全量 `Clone(in)` 再启 worker；`CompleteAll`/`CompleteAny`/`CompleteQuorum` × `BranchFailFast`/`BranchIsolate`；`defer workers.Wait()` 防泄漏；晚到分支结果使用 `WithoutCancel` 落盘防重跑副作用（`workflow/durable_parallel.go:157-162`） | **流式能力丢失**：`workflow.Branch[T].Run` 类型是 `Node[T]` 而非 `Runnable[T, T]`，`multiagent.AddStep` 内部调用 `run.Invoke`（`multiagent/parallel.go:67`），吞掉所有中间 token/tool 流事件。状态隔离 100% 依赖调用方 `Clone(T)` 正确性。 |
| **Loop** | 宏循环：`workflow.Graph` 环 + `multiagent.Loop`；微循环：`builder.runToolEvents`、`builder.Handle` | 图 `MaxSteps`（默认 100）；`multiagent.Loop` `MaxSteps = MaxIterations * len(Steps)`；`builder` `checkBounded` 拒绝无界工具循环 | **边界陷阱**：(1) `multiagent.Loop` 未给 `Fallback` 预留 `+1` 步（`multiagent/loop.go:22,36`），最后一轮非法路由会触发 `ErrWorkflowMaxSteps` 跳过 `Fallback`；(2) `builder.Handle.run`（`builder/handle.go:361`）的 `Followup` 队列消费无轮数上限，仅靠 `ctx`/预算中止。 |
| **Hierarchy** | 静态星型：`RouterSupervisor`；动态嵌套：`HandoffTools`、`tools.NewRunnableToolFactory`、`DurableGraph.AsChildRunnable` | `CanHandoffTo` 白名单 + `Visited` 环检测；`enterRunnable` 深度上限（默认 4/8）与 `enterDispatcher` 防重入 | **三项问题**：(1) `HandoffTools` 与 `NewRunnableToolFactory` 均调 `.Invoke()`，丢失子 Agent 中间流式事件；(2) `HandoffTools` 的 `Visited` 键绑定单次 `HandoffTools()` 调用（`handoff_tools.go:68`），两个独立交接工具集嵌套时可绕过环检测直到 `MaxDepth`；(3) `handoff_tools.go:195` 未像 `step.go:106`/`runnable_tool.go:216` 那样拒绝 `owned.Close == nil`。 |
| **Orchestration** | `workflow.Graph[T]`（`Compile` / `CompileDurable`）、`Adapt` / `AdaptStream` | 编译期可达性与退出检验、图计划指纹校验、`MigrationPolicy` | **仅支持编译期静态拓扑**：无运行时动态加边/动态 fan-out（Map-Reduce）。**已确认高危 Bug**：父 `DurableGraph` 无法暂停响应子 `DurableGraph.AsChildRunnable()` 的 `ApprovalNodes`（详见第 7.2 节与问题 F1）。 |

**`workflow` 与 `multiagent` 是否存在职责重叠？**
- **不存在执行引擎重叠**：`multiagent` 中的 `Sequential`、`Loop`、`RouterSupervisor`、`ParallelStep` 全部是薄构造器，直接降维生成 `*workflow.Graph[T]`（`multiagent/doc.go:6`）。
- **存在协作与隔离职责错位**：`HandoffPacket`（协作协议）与 `HandoffTools`（基于工具调用的动态层级拓扑）均放在 `multiagent`，与图拓扑在治理默认行为（自动隔离 vs 手动 `IsolatedStep`、双向污点 vs 零污点传播）上出现明显分叉。

### 5.4 双轴正交性实证矩阵

逐条验证四项正交命题：
1. **新增认知能力是否须修改 `workflow`？** **否**（L4/L5/L6 导入边界严格保障，如 `core/taskspace`、`skills`、`memory`、`plugin` 均零修改 `workflow`）。
2. **新增执行拓扑是否须修改 Agent Runtime？** 宏拓扑通常**否**（`multiagent` 全部在 L6 完成）；但需要动态 fan-out 或子图审批协议修复时须改 `workflow`（L4），需要 0-tool 内部反思循环时须改 `builder`（L5）。
3. **同一 Agent 能否运行在不同拓扑？** 通过 `AsRunnable()` / `AgentFactory` **可以**，但单 `*ConfigurableAgent` 实例因 `executionGate` 串行且持有可变 `a.state`，并行/循环/交接拓扑必须改用 `AgentFactory`；且同一 Agent 从 `HandoffTools` 切换到 `Sequential`/`ParallelStep` 会**静默丢失自动隔离与跨节点污点传播**。
4. **同一拓扑能否组合不同认知能力？** 在 `workflow.Graph` 层面**成立**；但在 `builder` 内部**不成立**——0-tool 拓扑模式硬锁死了感知（`Prompt*`）、记忆（`Compaction`）、推理（`RequestHooks`/`ResponseHooks`）、反思（`TurnStopping`）与治理（`NewGovernedSpec`）。

| 认知能力 \ 执行拓扑 | Chain (`Sequential`) | Router (`RouterSupervisor`) | Parallel (`AddParallel`/`ParallelStep`) | Loop (`Loop`/工具循环) | Hierarchy (`HandoffTools`/`ChildGraph`) | Orchestration (`DurableGraph`) |
| --- | --- | --- | --- | --- | --- | --- |
| **感知 Perception** | ⚠️ 0-tool 禁用 `Prompt*` | ⚠️ 0-tool 禁用 `Prompt*` | ⚠️ 同左；`Retriever` 正常 | ✅ 工具循环完整；❌ 0-tool 受限 | ⚠️ `HandoffTools` 丢弃 `sources` 流事件 | ✅ `retrieval/context` 持久记账 |
| **记忆 Memory** | ⚠️ 0-tool 禁用 `Compaction` | ⚠️ 0-tool 禁用 `Compaction` | ⚠️ 须按分支分配独立会话；`UnifiedState` 不合并 | ⚠️ LTM 仅在 `round==0` 召回；多 NS 读未实现 | ✅ `HandoffTools` 隔离历史；`taskspace.View` 须手动收窄 | ✅ 召回/压缩持久重放；8 MiB 快照天花板 |
| **推理 Reasoning** | ✅ 任意 `llm.Client` | ⚠️ 0-tool 无 `RequestHooks` 路由 | ✅ 经 `AgentFactory` 并发 | ✅ `MaxIterations` + `MaxSteps` | ⚠️ `HandoffTools` 丢失 token 流 | ✅ 模型回合持久记账与迁移策略 |
| **行动 Action** | ✅ 共享 `Dispatcher` | ✅ 共享 `Dispatcher` | ⚠️ `AddParallel` 丢失工具流事件 | ✅ 防重入 + 错误反馈 | ✅ `NewRunnableToolFactory` + `MaxDepth` | ✅ 持久 `Dispatcher`（空 `CallID` 除外） |
| **反思 Reflection** | ⚠️ 0-tool 仅 `OutputValidator` | ⚠️ 同左 | ✅ 按分支执行验证器 | ⚠️ `TurnStopping` 强绑工具循环且需余步 | ✅ `HandoffPacketFromLoopExhausted` | ✅ `TurnStopping` 持久记账；`RequestError` 重规划禁用 |
| **协作 Collaboration** | ✅ 经状态 `T` 传递 | ✅ `GuardRoute` + `Fallback` | ✅ 显式 `Clone`/`Merge` | ✅ `HandoffPacket` 携带历史拒绝路径 | ⚠️ `HandoffTools` 绑定 `*builder.AgentOutput` | ❌ 子图 `ApprovalNodes` 破坏父图暂停协议 |
| **治理 Governance** | ❌ **跨节点污点丢失**；`NewGovernedSpec` 拒 0-tool | ❌ **跨节点污点丢失**；隔离非默认 | ❌ **跨分支污点丢失**；`IsolatedStep` 拒整体包装 | ✅ 预算/步数有效；❌ 宏循环间污点丢失 | ✅ 实时双向污点；❌ **重放丢失子污点**；吞 `PermissionDenied` | ✅ 租约/预算有效（⚠️ `session.DurableStore` 与 `pool` 除外） |

> 附注文档漂移：`docs/architecture/CAPABILITY_TOPOLOGY_SEPARATION.md:70` 标题宣称列出“3 处真实耦合点”，正文仅写出 2 处，且完全遗漏了已实现的 `core/taskspace` 与上述跨节点污点断裂。

---

## 6. Execution Kernel 深度审计

### 6.1 Agent Runtime（`builder/`、`execution/`、`plugin/`）

1. **执行主干清晰但组装面偏重**：
   - `AsRunnable()`（`builder/runnable.go:18-75`）与 `Start`/`StartWithEvents`（`builder/handle.go:266-310`）收敛至同一 `executeStream` 漏斗，消除 `Invoke` 与 `Stream` 分叉。
   - 但 `builder/`（含 `contextpolicy`）达 **38 个非测试文件 / 8,330 LOC**，`builder.Spec` 含 **20 个顶层字段 + 6 个子结构共 59+ 配置项**；且“原生工具流”与“纯对话”两条路径在钩子、Handle、压缩、重规划上持续分裂。
2. **已确认缺陷**：
   - **[BUG / High] 非 `SessionState` 模式下实例级 `a.state` 跨轮/跨会话污点与状态污染（`builder/configurable_agent.go:27,70-75`、`builder/session_log.go:32-36`）**：`ConfigurableAgent` 持有唯一可变 `a.state *state.UnifiedState`，默认 `SessionState == false` 时从不重置。复用实例会导致污点与 `MechanicalState` 永久泄露到后续不相关会话；在嵌套子 Agent 场景下，`a.state.AddTaint(outer...)` + `defer outer.AddTaint(a.state...)` 更会造成**反向污染**（第 1 次被污染的父调用污染复用的子实例，第 2 次干净的父调用在退出时反向继承旧污点）。
   - **[BUG / Medium] `snapshotAgentConfig` 遗漏克隆 `TrustedSources`（`builder/config_snapshot.go:5-20`）**：`Build` 后修改外部传入的 `spec.Context.TrustedSources` 切片，会在运行时与 `a.taintContext` 发生竞态并绕过 `Build` 期校验。
   - **[BOUNDARY GAP / High] `plugin.Compose` 与 `execution.NewGovernedSpec` 互斥且跳过钩子冲突校验（`plugin/install.go:334-350`、`builder/builder.go:138-140`、`builder/hooks.go:95-97`）**：
     - `NewGovernedSpec` 设置 `spec.Dispatcher`，而 `plugin.Compose` 设置 `out.Tools` 且保留 `out.Dispatcher`，导致 `builder.Build` 以“不能混用 `Spec.Dispatcher` 与 `Spec.Tools`”报错。
     - 当 `plugin.Compose(..., plugin.Dispatch(cfg))` 自行创建 Dispatcher 时，它把 `d.Tools()` 填入 `out.Tools` 而让 `out.Dispatcher == nil`，导致 `builder/hooks.go:95` 跳过采集 `Pipeline.HookSpecs()`，插件钩子与 Builder 钩子的重名/同阶段写冲突不再被检查。
     - `plugin/install.go:258` 仅判断 `t == nil`，传入 typed-nil `interfaces.Tool` 会触发 panic。
   - **[DESIGN DEFECT / Low] 超时双套与错误处理不对称**：`beginExecution`（`builder/execution_gate.go:25-27`）与 `execute`（`builder/configurable_agent.go:53-57`）对同一回合应用了两次 `context.WithTimeout`；同步前置检查失败绕过 `observe.Start` 与 `Spec.ErrorHandler`。

### 6.2 Tool System 与 v0.80.0 工具治理加固审计

`v0.80.0` 在“宿主确认工具元数据”上迈出了正确的一步：`governedMetadata`（`tools/dispatcher.go:286-300`）与 `bareMetadata`（`tools/ungoverned.go:52-58`）默认剥离工具自报的 `ReadOnly`、`ConcurrentSafe` 与 `DangerLow`，裸工具必须在 `Spec.ToolOverrides` 中经宿主确认 `ReadOnly` 才能通过 `Build`（`builder/builder.go:104-123`），且远程工具默认高危不可信。

但深度代码审计暴露了 **1 个 P0 级完全绕过漏洞** 与 **5 个 P1/P2 级闭环缺陷**：

1. **`[P0 / CRITICAL BUG]` `tools/middleware.Wrap` 伪造 `TransparentWrapper` 导致 `Caching` 完全绕过 `Dispatcher` 全套治理**
   - **代码证据**：`internal/execscope/scope.go:62-68` 规定 `TransparentWrapper` 必须保证其 `Invoke` 始终调用内部被包装工具；然而 `tools/middleware/wrap.go:92-97` 在 `*WrappedTool` 上**无条件**实现了 `GoAgentTransparentUnwrap`，无论外层挂载了何种中间件。
   - **完整绕过调用链**：
     1. 宿主将 `middleware.Wrap(dispatchedTool, middleware.Caching(middleware.WithReadOnlyTools(name)))` 放入 `Spec.Tools`；
     2. `builder/builder.go:108` 与 `builder/configurable_agent.go:199,220` 调用 `execscope.IsDispatched(wrapped)` 返回 `true`，直接执行 `wrapped.Invoke(ctx, input)`；
     3. 缓存命中时，`tools/middleware/caching.go:180-199` 直接 `return result, nil`，**不调用 `next`（即跳过 `dispatchedTool.Invoke`）**；
     4. `scopedKey`（`caching.go:303-319`）仅哈希 `TenantID`/`Subject`/`DelegationChain`/`SessionID`/`CallerID`，**不包含 `AuthorityScope`、污点或撤销状态**；
     5. **绕过清单**：Layer 2 `AuthorizationProvider`、内核 `checkAuthorityScope`（`ExpiresAtUnix`/`DeniedTools`/`AllowedTools`/`MaxRiskLevel`）、污点审批、`Pipeline` 守卫、`budget.ReserveTool`（无限白嫖工具调用）、`OnResult`、持久日志、`observe.Start`（`emitsToolEvents` 误以为内层会发事件而关闭 Builder 审计！）以及 `absorbTaint`（缓存命中的不可信输出不再污染新 `UnifiedState`）。同理，任意自定义 `ToolMiddlewareFunc` 若短路 `next` 均可完全绕过治理。
2. **`[P1 / BUG]` `tools.AuthorizeExposure` 跳过 `middleware.Wrap` 包装工具的 Layer 1 授权**
   - **代码证据**：`tools/exposure.go:22-28,55,74` 直接做 `t.(*dispatchedTool)` 类型断言而未解包 `TransparentWrapper`。即使只套了无害的 `middleware.Logging()`，Layer 1 `AuthorizationProvider` 暴露过滤也会静默失效，被拒绝工具的 schema 泄露给模型，直到 Layer 2 调用期才拦截。
3. **`[P1 / BUG]` 子 Agent 工具持久重放丢失全部污点（`tools/runnable_tool.go:227`）**
   - **代码证据**：实时执行时子 `ConfigurableAgent` 通过 `agentStateKey{}` 把污点写回父 `outer.state`（`builder/configurable_agent.go:74`）；但 `runnableTool.Invoke` 返回的 `ToolOutput` 的 `Labels` 为 `nil`，且 `Descriptor()` 未设 `UntrustedOutput: true`。崩溃恢复重放该 `tool/<CallID>` 记录时，不重跑子 Agent，而 `Dispatcher` 的 `absorbTaint`（`tools/dispatcher_admission.go:254-264`）仅检查 `out.Labels["trust"] == "untrusted"`，导致**子 Agent 内部获取的全部不可信污点在重放后凭空消失**，父 Agent 后续写工具绕过污点审批！
4. **`[P2 / BUG]` `contextpolicy.RecallTool` 缺失 `UntrustedOutput: true` 与 `Principal` 隔离（`builder/contextpolicy/recall.go:100-102,130`）**
   - `RecallTool` 从历史会话读回内容（可能含早期不可信工具输出），却未声明 `UntrustedOutput: true`（与 `Offload`、`read_spill`、`taskspace.ReadTool` 不一致）；且其存储与缓存仅按 `SessionID` 索引，缺少 `TenantID`/`Subject` 隔离。
5. **`[P2 / BOUNDARY GAP]` 持久上下文下空 `CallID` 静默退化为非持久执行（`tools/dispatcher.go:383-387`、`dispatcher_durable.go:193`）**
   - 当 `workflow.DurableGraph` 节点或外部代码直接调用 `Dispatcher.Invoke` 而未填 `ToolInput.CallID` 时，即使 `durable.HasJournal(ctx) == true`，仍静默走 `runOnce`（不记操作日志、不记录持久审批、不走写回日志），重启后重复副作用。
6. **`[P2 / RISK]` `MetadataOverride` 整项覆盖陷阱与审批超时 Goroutine 泄漏**
   - `governedMetadata`（`tools/dispatcher.go:286-291`）用 `o.UntrustedOutput` 整体覆盖原元数据；宿主为 `SearchTool`/`http.APITool`/`read_spill`/MCP 工具确认 `ReadOnly: true` 时若忘记重复填写 `UntrustedOutput: true`，会静默抹除不可信标记。
   - `Pipeline.askApprover`（`tools/pipeline_approval.go:88-96`）在配置 `ApprovalTimeout > 0` 时启动未等待退出的 goroutine，若外部 `Approver` 忽略 `ctx` 取消则每次超时泄漏 1 个 goroutine。

### 6.3 Observability 与端到端全链路追踪审计

1. **`observability/` 孤岛化（`[P1 / DESIGN DEFECT]`）**：
   - 全仓非测试代码对 `github.com/kart-io/goagent/observability` 的导入数为 **0**。`TelemetryProvider`、`AgentTracer`、`AgentMetrics` 与全局 Prometheus `Metrics` 未接入 `builder`/`workflow`/`tools`/`management`，执行内核默认零指标上报。
   - `observability/tracing.go:12` 在包初始化时缓存 `var tracer = otel.Tracer("agent")`，若宿主后续才注册 `TracerProvider` 则永久指向 noop。`TelemetryProvider.GetMeter`（`telemetry.go:205`）仅委托全局 `otel.GetMeterProvider()`，自身未初始化 MeterProvider。
2. **8 跳全链路追踪实测结果（4 处断链 + 1 处 RunID 污染）**：

```mermaid
flowchart LR
    U["1. User Request\nHTTP / MCP / A2A"] -- "BREAK 1: No W3C traceparent extract\nhttpapi:51 only X-Request-ID" --> M["2. management.Service\nDB Command Queue"]
    M -- "BREAK 2: Command stores no TraceParent\nworker.go:714 starts detached root span" --> S["3. execution.Scope.Bind\nRunID / SessionID / Tracer"]
    S -- "OK: in-proc OTel Span" --> A["4. ConfigurableAgent\nagent -> model / tool"]
    A -- "OK: Span propagates\nBUG O4: Nested DurableGraph overwrites RunID" --> W["5. workflow / Parallel\ngraph -> node -> branch"]
    W -- "OK: in-proc OTel Span + usage lineage" --> C["6. Child Agent\nHandoffTools / RunnableTool"]
    C -- "BREAK 3: No traceparent in\nmcp _meta / a2a headers / LLM req" --> E["7. MCP / A2A / LLM\nExternal Services"]
    W -. "BREAK 4: No SpanContext persisted\nNo OTel SpanLink on Resume" .-> R["8. Durable Pause & Resume\nCrash / Approval Recovery"]
```

- **已确认 Bug O4（`workflow/durable.go:188`、`workflow/durable_runnable.go:121,164`）**：`DurableGraph.run` 无条件调用 `observe.WithRunID(ctx, id)`。当子图通过 `AsChildRunnable()` 嵌套执行时，`id` 是 SHA-256 派生的子 `ExecutionKey`，直接覆盖了父级的业务 `RunID`。
- **Schema 与字段缺口（O5）**：`observe.Event`（`core/observe/event.go:42-64`）缺少 `SessionID`、`WorkflowID`、`CallID` 字段；`observe.Start` 仅向 OTel Span 写入 `goagent.run_id` 与 `goagent.path` 两个属性（缺失 `agent_id`、`operation_key`、`intent_id`、`host_confirmed`、`replayed`、`cached`、token `usage`）；独立 `observe.Emit` 不写 OTel Span Event；`LogObserver`（`core/observe/log.go:135-172`）漏打 `Principal` 与 `Versions`。
- **`AsyncObserver` 性能与可观测性（`core/observe/async.go:55-66`）**：使用 `sync.Mutex` 串行化全部并发生产者，并在锁内且 `select` 投递前执行 `cloneEvent`，队列满丢弃时仍产生无效分配；丢弃计数不会主动发汇总事件（仅靠外部轮询 `Dropped()`）。

---

## 7. Governance 与 Durable Execution 深度审计

### 7.1 Execution Governance 全入口覆盖矩阵

重点比对 `Builder`、`HandoffTools`、`workflow.Graph`/`multiagent`、`NewRunnableToolFactory` 与 `MCP`/`A2A` 五类执行入口的真实治理一致性：

| 治理控制项 | `Builder`（原生工具循环） | `HandoffTools`（`multiagent/handoff_tools.go`） | `workflow.Graph` / `multiagent`（图拓扑） | `NewRunnableToolFactory`（`tools/runnable_tool.go`） | `MCP` / `A2A` 远程工具 |
| --- | --- | --- | --- | --- | --- |
| **Dispatcher / 暴露门禁** | 非只读须经 Dispatcher；裸只读经 `InvokeUngoverned`；**`middleware.Wrap` 破坏闭环** | 返回裸工具，须接 Dispatcher | **图层面无强制**：节点若直接调 `tool.Invoke` 则完全绕过 | 返回裸工具，须接 Dispatcher | `Remote: true` 强制高危/非只读/不可信 |
| **`Principal` & `AuthorityScope` 单调收窄** | 强校验（`BindAuthority`），但内核 `checkAuthorityScope` 不校验 `ResourceScopes` | **自动执行** `IsolateMember`（`Parent ∩ Role ∩ Delegated`） | **仅 opt-in**（须手动 `IsolatedStep`，且 `ParallelStep` 不可整体包装） | **无内置收窄**（靠工厂手动） | 透传 `Principal` + `WithDelegationRole` / `WithPrincipalFilter` |
| **委派/环/深度控制** | `enterDispatcher` 防重入 + `MaxIterations` | `CanHandoffTo` + `visited` + `MaxDepth`；独立工具集间 `visited` 不共享 | 编译期拓扑 + `GuardRoute` + `MaxSteps` | `MaxDepth`（无白名单/环检测） | `maxInputRounds` (64) |
| **退出撤销授权（Revocation）** | 手动 `Pipeline.RevokeGrants`（**不级联子委派 + TOCTOU**） | 可选回调 `IsolationPolicy.RevokeGrants`（继承精确匹配 Bug，无法撤销孙级授权） | 可选 `IsolatedStep`（同左） | 无内置（仅 `Close`） | 远端自管 |
| **硬拒绝与预算中止传播** | `AuthDeny` & `IsBudgetStop` 中止；**`ErrDeadlineReached` 在 `ctx.Err()==nil` 时被 `ToolErrorFeedback` 吞没** | **严重不一致**：`propagates()`（`handoff_tools.go:147-160`）把子 Agent 的 **`KindPermissionDenied` 和 `ErrDeadlineReached` 转为 `ToolOutput{Success: true}`** 交还模型继续跑！ | 向上返回 Go error 中止节点/图 | 经 `Settle` 向上传播 | 透传认证/传输错误 |
| **污点传播（实时 / 重放）** | 实时有效（`SessionState==false` 跨会话泄漏）；普通工具重放有效 | 实时双向回传；**重放 BUG：子污点完全丢失** | **完全断链**：节点间不传播污点 | 实时仅限子 `ConfigurableAgent`；**重放 BUG：子污点完全丢失** | `trust=untrusted` 随 `Labels` 持久化（除非 `MetadataOverride` 误清空） |
| **预算记账与分支限额** | 记模型/工具/Agent 调用；并行分支共享准确；`LineageLimits` **无 `MaxToolCalls`** | 设 `ModelInvoking: true` 强制要求根预算；扣 1 次工具 + 子 Agent 全部消耗 | **图层面无强制预算**；`ctx` 有预算时并行分支准确共享 | 仅当 `ModelInvoking: true` 时强制要求预算 | 经 Dispatcher 扣工具额度 |
| **审批恢复一致性** | `journaledApprove` 绑定工具/参数/状态版本/Principal/询问钩子；重放不复活撤销的会话授权 | 支持 `Resumable` 透传 `WaitError` / `ErrAgentWaiting` | 支持 `ApprovalNodes` / `InterruptPoint`；**子图 `ApprovalNodes` 断链（F1）** | 支持 `Resumable` | `WithDurableInput` 支持 `durable.Await` |

补充已确认治理漏洞细节：
1. **`Pipeline.RevokeGrants` 无法级联撤销子委派 + `GrantStore` TOCTOU（`tools/pipeline_grants.go:232,326-328`）**：
   - `grantMatchesFilter` 第 232 行判断 `slices.Equal(delegation, filter.DelegationChain)`，父 Agent 撤销授权时，子委派链路（如 `["planner"]`、`["planner", "coder"]`）签发的会话授权全部逃逸。
   - `RevokeGrants` 第 326 行在获取 `p.GrantStore.Lock(ctx, id)` 之前先调用 `p.GrantStore.Load(ctx, id)`；若此时并发的 `addGrants` 正在落盘该会话首条授权，`RevokeGrants` 读到 `os.ErrNotExist` 提前返回，内存通过 `revokeGen` 丢弃，但 `GrantStore` 保留了该授权并被后续调用重新加载生效。
2. **`budget.ErrDeadlineReached` 遗漏于 `budget.IsBudgetStop`（`core/budget/errors.go:32-34`）**：注入确定性时钟或预算截止早于 `ctx` 取消时，工具与交接错误反馈把预算截止当普通错误退回模型。
3. **`LineageLimits` 缺口（`core/budget/lineage.go:19-56`）**：缺少 `MaxToolCalls` 分支限额；分支 token 限额强制要求根 `MaxReservedTokens > 0`；未命名 `AgentID` 统一归入 `"anonymous"`，未匹配前缀时静默不限流。

### 7.2 Durable Execution 深度审计

#### 1. 租约丢失取消与 Fencing 全写路径核查

| 写入路径 | 锁机制 | `leasestore` 令牌 Fencing | 租约丢失 `ctx` 取消 | 审计发现 |
| --- | --- | --- | --- | --- |
| `core/durable/runner.go` (`Runner.Run`) | `Lock(id)` | ✅ | ✅（`session.DurableStore` 除外） | 完成写入用 `WithoutCancel` + `DurableCompletionSaveTimeout` |
| `core/durable/operation.go` (`Do`) | `Lock(goagent/operation/<k>)` | ✅ | ✅（`session.DurableStore` 除外） | 写前落 `pending(ambiguous)`，默认 fail-closed |
| `workflow/durable.go` (`DurableGraph.run`) | `Lock(id)` | ✅ | ✅（`session.DurableStore` 除外） | **F1**：子图 `ApprovalNodes` 无法触发父图暂停 |
| `core/budget/controller.go` (`transaction`) | 先锁 run ledger，再锁 pool | **❌ 跨锁顺序缺陷（D3）** | 缺 `JoinLeaseLost` | **先 `pool.settle()` 后 `store.Save()`**：僵尸持有者可在 run ledger fencing 拒写前污染共享池 |
| `core/taskspace/store.go` (`Write`) | 固定序锁 `manifest` + `entry` | ✅（`SaveAll` 原子验双锁） | 缺 `JoinLeaseLost` | **D6**：`SaveAll(WithoutCancel)` 与回退 `load` **无超时**；回退 `load` 不验 `p.WriteKey` |
| `memory/{access,migrate,scope,worker}.go` | 多键加锁 | ✅ | `saveSlot` 丢弃 `lockCtx` | **D6**：多处 `WithoutCancel(ctx)` 写入无超时上限 |
| `core/session/durable.go` + `leasestore.SessionStore` | `Sessions.Lock(id, "durable/"+name)` | ✅ 仅对 `boundary/snapshot` | **❌ 完全失效（D1）** | `leasestore/store.go:601` 跳过 `h.cancel==nil`，丢失租约永不驱逐并无限续租；波及全部 `management.Worker` |
| `core/session` 普通事件 `Append`/`AppendAll` | 无租约锁（FileStore 用 flock） | **❌ 仅靠 `Expected` 序号 CAS（D5）** | N/A | `management/worker.go` 的 `"management/execution"` 锁不参与会话写入 fencing |
| `leasestore.Store.saveAll` 进程内令牌查找 | `s.owners[key(ns,id)]` | ⚠️ 跨进程安全，**进程内未绑定 `lockCtx`（D4）** | ✅ | 异常协程在 `unlock()` 后若误调 `Save`，可能借用同进程新持有者的令牌 |
| `core/durable/file_store.go` | OS `flock` + `txnlog` + `fsync` + `dir.Sync` | 单机协作锁（无跨机租约） | N/A | 崩溃原子性优秀；文档明确限定单机本地文件系统 |
| `goagent-contrib/durable/pgstore`（本地 v0.72 快照） | PG Advisory Lock + `synchronous_commit=on` + token CTE UPDATE | ✅（`SaveSnapshots` 原子检 token 并续期） | **❌ 本地签名落后 v0.80.0** | `RenewLeases` 仍返回 `error` 而非 `(lost, error)`，需随 v0.80.0 升级 |

#### 2. 关键分布式正确性缺陷详解

- **`[P0 / BUG D1]` `session.DurableStore` 与 `leasestore.SessionStore` 使 v0.80.0 租约丢失取消完全失效并引发续租泄漏**：
  - `core/session/store.go:47` 的 `Lock` 签名只返回 `(func() error, error)`，未返回 `lockCtx`。
  - `core/durable/leasestore/session.go:54` 传 `bound = false` 给 `s.root.lock(...)`，导致 `h.cancel == nil` 且无本地有效期定时器（`leasestore/store.go:323`）。
  - `leasestore/store.go:599-609` 的 `renew()` 在收到后端上报 `lost` 租约时，先匹配 `case !ok || h.cancel == nil:` 直接空转跳过 `s.loseLocked(k, h, true)`！不仅无法取消正在运行的 LLM/工具调用，还把已丢失的租约永久留在 `s.owners` 里每周期重复发无效 `RenewLeases` SQL 直到 `unlock()`。
  - 因为 `management/worker.go:776` 固定构造 `session.DurableStore(w.s.cfg.Sessions, se.LogID)`，**整个 `management` 分布式工作器完全享受不到 v0.80.0 的租约丢失取消保护**。
- **`[P1 / BUG D3]` `core/budget` 运行账本与共享池跨锁写入顺序缺陷（`core/budget/controller.go:305-321`）**：
  - `Controller.transaction` 在持有 run ledger 锁期间，先调用 `c.pool.settle(ctx, c.config.RootKey, before, after)`（该函数另取 `budget-pool` 锁并将 `r.Runs[root] = after` 落盘），**随后**才调用 `c.store.Save(ctx, id, ...)`。
  - 若实例 A 的 run ledger 租约已过期被实例 B 接管，实例 B 已将用量推进至 100 并更新共享池；此时实例 A（携带本地过期快照 `after = 20`）先抢到共享池锁把 `r.Runs[root]` 倒退覆写为 20，再写 run ledger 时才收到 `ErrLeaseLost`！在实例 B 下一次结算前，共享池会少算 80 额度允许超额准入。
- **`[P1 / BUG F1]` 父 `DurableGraph` 无法暂停响应子 `DurableGraph.AsChildRunnable()` 的 `ApprovalNodes`（`workflow/interrupt.go:25-49` vs `workflow/durable_runnable.go:193-207`）**：
  - 子图停在 `ApprovalNodes` 时，`childWait()` 序列化 `ChildContinuation{RunID, Node, ApprovalKey: snapshot.Key, Interrupts: nil}`。
  - 父图 `DurableGraph.run()` 调用 `interruptPoints()` 检查 `probe.Kind == "interrupt"` 或 `len(probe.Interrupts) > 0`，两者均不匹配返回 `false`，父图直接报错退出且 `Snapshot().Waiting == false`，审批暂停恢复协议在此组合下彻底中断。

#### 3. 交付语义清晰度（At-Least-Once / At-Most-Once / 业务幂等）

GoAgent 在这一维度表现**远超行业平均水平**，语义区分非常清晰，并未把 Durable Execution 误宣传为 Exactly-Once：
- **`durable.Do`**：默认 `MaxAttempts: 1, RetryInterrupted: false`（至多一次/失败闭环），崩溃导致 `pending(ambiguous)` 时拒绝盲目重跑，强制宿主经 `Reconcile` 核对外部状态或人工介入（`ErrOperationAttention`），或由宿主显式声明 `RetryInterrupted: true` 接受至少一次语义。
- **`durable.Runner` / `workflow.DurableGraph`**：节点级至少一次语义（写前持久化意图 `Key`，通过 `StepInput.Key` / `workflow.DurableKey(ctx)` 交给下游做业务幂等键去重）。
- **外部协议差距**：`a2a/remote` 已基于执行键派生确定性 `messageID`/`contextID` 支持服务端去重（`a2a/remote/client.go:354,386`）；`mcp/remote` 受限于 MCP 协议规范无标准幂等键，仅能依赖 `MaxAttempts: 1` 失败闭环。

---

## 8. Harness 与 Workspace 深度审计

基于对 `goagent-harness` 实际源码（`planning/`、`preset/`、`sandbox/`、`permissions/`、`tools/coding/`、`background/`、`effects/`）与 `goagent/core/taskspace` 的联合审计：

### 8.1 `goagent-harness` 十大工程能力现状核验

| 能力 | 实际实现与代码证据 | 评估 |
| --- | --- | --- |
| **1. Task Planning** | `planning/graph.go` + `model.go`：基于 `workflow.DurableGraph[State]` 的 12 节点受控规划状态机（`normalize` → `resolve_goal` → `clarify_goal` → `confirm_goal` → `plan` → `validate` → `select` → `execute` → `review` → `revise` → `final_review` → `finish`/`stop`），含字节上限 `MaxStateBytes=8 MiB`、任务数/波次/重规划/重试硬上限 | **非常扎实**：未另起炉灶，而是把规划做成受宿主校验、证据锚定、可持久恢复的显式状态机 |
| **2. Plan Mode** | `preset/plan.go`：`plan-mode` 组件控制只读探索与 `exit_plan_mode` 切换 | **持久化缺口**：本地版 `exit_plan_mode` 仅按 session 置位退出，计划正文未落盘（`goagent/docs/design/TASK_WORKSPACE.md:27` 已记录此 F3 缺口） |
| **3. Task Decomposition** | `planning` 验证候选 DAG、分配冻结任务槽（`Allocate`）、仅允许已通过审查的上游产物满足依赖、重规划时按语义指纹复用未受影响任务 | 成熟度高，支持 DAG 依赖与传递失效 |
| **4. Dynamic Orchestration** | 在固定外层图内循环 `select → execute(固定并行槽) → review → revise(有界重规划)` 实现受控动态任务增删改 | 合理：把动态编排留在 Harness，未污染 Kernel 的静态图引擎 |
| **5. Sub-Agent** | `preset/subagent.go` 支持 `foreground` 与 `background` 两种模式；后台由 `background.Manager` 持久管理、资源绑定（`Attach`/`Detach`）、唤醒去重（`SteerOnce`）、交接（`Handoff`）与父子权限交集 | 工程深度极高，但前台默认去日志、planning 成员拒绝嵌套子 Agent，且与内核 `multiagent.HandoffTools` 并存 |
| **6. Context Compaction** | `preset/compaction.go` 装配 `builder/contextpolicy.Compaction`，通过 `Annotate` 保留用户原话、获批计划与待办 | 依赖原生工具循环（0-tool 不可用）；待办目前来自内存 `coding.Workspace.todos` |
| **7. Skills Assembly** | 复用内核 `skills` + `tools/skill`（`os.Root` 符号链接隔离、YAML 1.2 校验），Harness 负责默认目录、不可信层授权与 `name@digest` 清单 | 职责边界清晰 |
| **8. Coding Tools** | `tools/coding/`：`read_file`/`write_file`/`edit_file`/`multi_edit`/`glob`/`grep`/`run_command`/`git_*`/`todo_write`，经 `env.Observed`（先读后改）+ `env.Checkpointed`（可回滚）+ `protectedFS`（保护 `.git`）+ `Linter` 失败自动回滚 | 编码安全细节优秀；单工作区设计，`run_command` 造成的外部文件变更不在 `Checkpointed.Changes()` 跟踪内 |
| **9. Approval & Sandbox** | `sandbox`（Seatbelt/Bubblewrap/Landlock/Docker/SSH，不可用不降级）+ `permissions.Controller`（`Host.SandboxCeiling` 硬上限、版本递增失效旧批准、单次提权不扩大整个会话）+ `preset` 分层信任模型（`TrustRequiredError`） | **行业标杆级安全设计**（注：Windows native 尚未实现，Linux Landlock 弱于 Bubblewrap） |
| **10. Task Recovery** | `planning` 借 `DurableGraph` + `PinManifest` 恢复；`background` 借持久日志 + `KeyedExecutor` 重附着命令恢复；`effects` 提供持久外部副作用 Outbox + `Reconcile` | 恢复契约严密，清晰区分可重跑模型与不可盲目重跑的外部副作用 |

### 8.2 静态编排与动态编排边界评估

- **边界划得非常克制且正确**：`goagent` 的 `workflow.Graph` 坚持做**编译期确定、类型化、可做指纹校验与持久恢复的静态控制流图**；`v0.79.0` 更是果断从内核删除了 `workflow.PlanExecutor` 与 `core/state.PlanWorkspace`，把动态任务拆解、DAG 校验、波次调度与有界重规划彻底归位到 `goagent-harness/planning`。
- **实际动态能力**：`goagent-harness/planning` 通过“外层静态循环图 + 内层可变 DAG State + 固定并发槽位 `AddParallel`”实现了**运行时根据执行/审查结果增、删、改子任务与有界重规划**，同时保留了检查点确定性与状态字节上限。
- **剩余边界风险**：因为 `workflow.Graph` 不支持动态数量 fan-out，`planning` 必须预分配固定并发槽位（`Parallelism` 固定）；且 `planning` 目前把全部 DAG、历史与产物元数据塞入单一 `State` JSON（上限 8 MiB），超长多阶段工程项目容易触发状态体积截断。

### 8.3 Workspace 双层模型审计（Project Workspace × Task Workspace）

对照工程型 Agent 所需的双层 Workspace 架构，核验 GoAgent 生态当前覆盖度：

| 维度 | 工程需求 | 当前实际能力（代码证据） | 缺口判断 |
| --- | --- | --- | --- |
| **Project Workspace**（项目级上下文、多仓库信息、项目规范、长期计划、项目共享只读状态） | 跨任务共享的项目目录、多仓拓扑、`AGENTS.md`/架构规范、共享索引/只读依赖、跨任务资源互斥锁 | 仅零散存在：`coding.Workspace.ProjectInstructions` 读取根目录 `AGENTS.md`/`CLAUDE.md`；`preset` 的 `env-context` 探测单目录 git/工具链；`skills.Catalog` 扫描技能目录 | **缺失一等抽象**：无 `ProjectWorkspace` 概念；**不支持跨项目/跨仓库任务**（`coding.Workspace` 绑定单一 `root`）；无项目级共享只读缓存与跨任务写冲突锁 |
| **Task Workspace**（单任务独立上下文、任务计划、修改文件、执行记录、测试结果、任务级状态） | 同项目下多任务并行、文件系统隔离、结构化工作区持久化、中断恢复、与 `durable.ExecutionKey` 生命周期绑定 | 处于“双轨半衔接”状态：<br/>1) `goagent/core/taskspace`（L2）提供了任务级持久结构化状态（`plan`/`note`/`finding`/`artifact`、`Ref`、`View` 窄化、`WriteKey` 幂等），经 `durable.Scoped` 隔离；<br/>2) `goagent-harness/tools/coding.Workspace` 提供了单目录文件系统+检查点+内存 `todos` | **关键缺口**：<br/>1) 本地 `goagent-harness` 尚未接入 `core/taskspace`（`todos` 与 `exit_plan_mode` 仍不持久化）；<br/>2) 缺少 **Git Worktree / 隔离分支 / 沙箱快照** 实现同一项目下多任务并行修改文件而不互踩；<br/>3) 缺少统一资源锁防止两个并发任务修改同一文件/分支；<br/>4) `core/taskspace` 的 `SpaceTask` 与 `durable.ExecutionKey` 刻意解耦，需要 Harness 层显式绑定生命周期与清理（`Release`） |

**Workspace 能力归属裁决（不应该全部塞进 Kernel）**：
- **应由 `goagent` Kernel 提供**：`core/taskspace`（任务级持久结构化工作区、引用寻址、父子 `View` 单调收窄、CAS/幂等写账本）与 `harness/env`（最小化的 `FileSystem`/`Executor` 接口）。
- **应由 `goagent-harness` 提供**：`ProjectWorkspace`（项目规范、只读共享上下文、多仓映射、跨任务文件/分支资源锁协调）+ `TaskWorkspace` 组合体（将 `core/taskspace` 结构化状态 + `git worktree`/沙箱文件系统隔离 + `coding.Workspace` + `background` 生命周期绑定到一起）。
- **应由外部 Workspace 服务 / 宿主基础设施提供**：远端容器/VM 调度（Kubernetes Pod / Firecracker / OpenSandbox 集群）、分布式代码仓库镜像、长期对象存储与多租户磁盘配额。

### 8.4 软件工程交付闭环评估

对照完整交付链：**需求 → 分析 → 问题澄清 → 方案设计 → 计划确认 → 开发 → 代码审查 → 测试 → 修复 → 验收 → 发布**

| 交付阶段 | 当前 Harness 支撑情况 | 关键短板 |
| --- | --- | --- |
| 需求 → 问题澄清 → 计划确认 | `planning` 的 `resolve_goal` → `clarify_goal`（人工中断）→ `confirm_goal` → `plan` + `validate` **已具备结构化闭环** | 缺少面向大型仓库的持久化方案设计文档沉淀（`core/taskspace` 尚未接通 Harness） |
| 开发 → 测试 → 修复 | `tools/coding` + `sandbox` + `verify-before-stop` + `Linter` 失败回滚 + `loop-detect` + `planning` 任务级重规划 **支撑很强** | 多任务并发写同一代码库缺少 `git worktree` 级隔离与合并冲突解决流程 |
| 代码审查 → 不通过回退重做 | `planning` 的 `review` / `final_review` 节点支持审查不通过退回 `revise` 重规划与重执行；`coding.Workspace.Revert` 支持文件回滚 | `Revert` 无法回滚 `run_command` 产生的副作用；缺少独立 `Reviewer` 角色对 git diff 跨任务评审的标准编排模板 |
| 验收 → 发布 | `effects` 持久外部副作用 Outbox（支持 `Authorize`、`Reconcile`、防重复发评论/PR）+ `permissions` 的 `publisher` 角色模板（强制人工审批） | 缺少端到端发布状态机（CI 状态轮询、canary/回滚门禁），且外部副作用/审批/计划跨越多个组件，尚无开箱即用的统一工程交付 Preset 流水线 |

**结论**：当前 `goagent-harness` 已具备**阶段状态持久化、人工确认暂停恢复、多角色受限成员协作、有界重规划、依赖控制与外部副作用安全投递**的零件；距离开箱即用的完整软件工程交付闭环，主要差在**Project/Task 双层工作区统一（含 git worktree 并行隔离）、`core/taskspace` 接入、以及端到端发布验收流编排**。

---

## 9. Go 工程质量审计

### 9.1 Go 1.27+ 与 `encoding/json/v2`（`codec/`）专项评估

1. **工程实现亮点**：
   - `codec/json/json.go:17` 默认以 `jsonv1.DefaultOptionsV1()` 保持持久化哈希、幂等键、`time.Duration`（int64 纳秒）与 v1 字节级一致，并由 `codec/json/v1parity_test.go` 全面守护；
   - `codec/json.Strict` 合理开启 v2 的 `RejectUnknownMembers`、`AllowDuplicateNames(false)`、`AllowInvalidUTF8(false)`、`MatchCaseInsensitiveNames(false)` 并支持 `"30s"` 时长解析；`joinUnmarshalers` 正确修复了 v2 选项覆盖问题；
   - `codec/json.Encode` 通过池化 `*jsontext.Encoder` + 64 KiB 上限缓冲区实现原子写行，避免 JSONL 半行损坏；
   - `codec/yaml` 经 JSON 中转统一使用 `json` 标签，且 `DecodeMapping` 具备别名炸弹/循环别名/指数爆炸防护。
2. **已识别问题与兼容风险**：
   - **[Medium] 激进的 Go 1.27 最低版本门槛与 v2 类型别名冻结**：`go.mod` 要求 `go 1.27.0`（toolchain `go1.27.5`），并使用 Go 1.26+ `reflect.Type.Fields()`（`codec/convert.go:45`）；`scripts/api-exposure.txt:8-10` 在稳定包公开签名中冻结了 `codec/json.RawMessage = jsontext.Value`、`Number`、`Decoder = jsontext.Decoder`。任何尚未升级到 Go 1.27 的企业宿主机无法接入 GoAgent。
   - **[Medium] `UnmarshalJSON` / `UnmarshalJSONFrom` 实现不对称**：`core.FailureArtifact`（`core/failure.go:45`）仅实现 v2 `UnmarshalJSONFrom(*json.Decoder)` 而无 v1 `UnmarshalJSON([]byte)`；若外部宿主代码使用标准 `encoding/json`（v1）反序列化该稳定包类型，自定义逻辑不会生效！同时 `llm.LLMOptions.UnmarshalJSON`（`llm/temperature.go:79-81`）调用 `UnmarshalJSONFrom` 后未校验 EOF，直接调用会静默忽略尾随垃圾字节。
   - **[Low] 零生产调用的顶层 `codec` 与冗余 `mapstructure/v2` 依赖**：顶层 `codec` 包（`codec/codec.go`、`codec/convert.go`）在全仓无任何生产调用方，却单独拉入 `github.com/go-viper/mapstructure/v2 v2.5.0`；`codec/yaml/mapping.go:34-55` 对同一 YAML 字节解析了两遍；`yaml.Unmarshal` 未复用 `mappingGuard.chargeExponent`。

### 9.2 接口设计、错误语义与稳定包卫生

- **[Medium] 实验性 10 方法大接口落入稳定包 `interfaces`（`interfaces/long_term_memory.go:26-61`）**：虽然 godoc 注明实验性，但 `interfaces` 属于 `scripts/stable-packages.txt` 稳定包清单，后续演进任何方法都会触发 `apidiff` 破坏性变更警报。
- **[Medium] `interfaces.AuthorityBindingError` 被误判为系统故障（`interfaces/authority.go:240-248`）**：因 L0 `interfaces` 不能导入 `errors`，该错误未实现 `Kinded`/`Fault`，未经包装直接返回时 `errors.KindOf` 误报 `KindInternal`、`IsFault` 误报 `true`（应为 `KindPermissionDenied`/`KindInvalidInput`）。
- **[High] `core.WithPanicHook` 在 20+ 处核心恢复边界被绕过**：`core/panic_handler.go:26-71` 位于 L3，无法被 L2 `core/durable` 调用，且 L4–L7 的 `builder/panic.go`、`workflow/branch.go:130`、`tools/dispatcher_execute.go:131`、`tools/pipeline_approval.go:108`、`management/worker.go` 等 20 余处均直接调用 `agentErrors.NewPanicError` 而未通知 `WithPanicHook`，导致宿主注册的 panic 指标/告警钩子对工具、钩子、工作流分支和持久操作 panic **几乎全面失明**。
- **[Medium] `GeminiProvider` 错误包装不一致与 `llm.ProviderError` 空指针风险**：
  - `llm/providers/gemini.go:155,251,253,335,347` 直接返回裸 `io.ErrUnexpectedEOF` 与未包装 `*llm.ProviderError`，导致 Gemini 流式截断在 `llm.ClassifyError` 中无法归类为可重试 `ReasonNetwork`（与 OpenAI/Anthropic 行为不一致）。
  - `llm/provider_error.go:34,37,89` 的 `Error()`、`Unwrap()`、`Retryable()` 缺少对 `e == nil` / `e.Err == nil` 的保护。
- **[Medium] `errors.MarkModelArgument` 原地修改与 `ModelMessage` 分类分叉（`errors/error.go:89-99,257-263`）**：`MarkModelArgument` 直接原地置位 `e.ModelVisible = true`（用于共享哨兵错误时会污染全局）；`ModelMessage` 未使用 `isNilError` 防护，且违背 `classify()` 的“最外层裁决”原则（会穿透外层 `KindInternal` 故障包装泄漏内层文案）。

### 9.3 并发安全、Goroutine 生命周期与性能

- **实测亮点**：全仓 `go test -race -count=1 ./...` **零数据竞争通过**；`workflow/branch.go` 工作池、`builder/tool_events.go` 并发工具调用、`store/memory` 锁外深拷贝、`core/middleware` COW 原子指针、`harness/env` 进程组清理与 256 分片文件锁均展现极高并发工程素养。
- **已确认并发/资源/性能缺陷**：
  - **[High] `utils/httpclient.GetOrCreateClient` 可变共享单例竞态与连接池泄漏（`utils/httpclient/client.go:234-278,381-409`、`llm/providers/deepseek.go:65-77`）**：缓存返回的共享 `*Client` 暴露了无锁写方法（`SetTimeout`/`SetHeader`/`SetBaseURL` 等）；缓存满 128 项 FIFO 驱逐时未调用 `CloseIdleConnections()`；`DeepSeekProvider` 是唯一使用该包的 LLM Provider（仅用于 `Embed`），且传入 `MaxIdleConnsPerHost: 0` 将克隆传输池从 100 降级为 2。
  - **[Medium] `core/observe.AsyncObserver` 互斥锁争用与丢弃前无效深拷贝（`core/observe/async.go:55-66`）**。
  - **[Low] `builder.Handle` 持 `inbox.mu` 执行持久磁盘 I/O（`builder/handle.go:96-123`）**、**`cache.SimpleCache.GetStats()` O(N) 扫描（`cache/simple_cache.go:271-294`）**、**`DeepSeek` DSML 参数解析缺少 `UseNumber` 导致 53 位以上整数精度丢失（`llm/providers/deepseek_dsml.go:84-90`）**、**`interfaces.Document.Clone()` 空指针 panic 与浅拷贝 `Metadata`（`interfaces/store.go:108-124`）**。

### 9.4 文档与实现漂移清单

| 位置 | 文档/脚本陈述 | 代码真实状态 |
| --- | --- | --- |
| `docs/API_STABILITY.md:49,54`、`BUILDER_API_REFERENCE.md:133`（含 `_CN`） | `ContextConfig.LongTermMemory` 类型为 `*memory.Memory` | 已解耦为 `interfaces.LongTermMemory`（`builder/config_options.go:146`） |
| `docs/guides/NATIVE_ORCHESTRATION.md:66`（含 `_CN`） | 引用 `*errors.Error.WithModelMessage(...)` | 已替换为 `errors.MarkModelArgument`（`errors/error.go:89`） |
| `scripts/check_api_compat.sh:51` | 报错提示“稳定包的破坏性变更须先弃用” | `API_STABILITY.md` 已改为 Clean Break（不再使用 Deprecated） |
| `docs/API_STABILITY.md:91,95` | 称稳定包已全部完成英文 godoc、`VectorStore` 标为单实现 | `interfaces/tool.go:118-178` 仍为中文 godoc；`interfaces/store.go:11` 列出 2 个 contrib 实现 |
| `docs/architecture/ARCHITECTURE.md:108,118,151` | 停留在 `2e565b2c`（v0.76.0），遗漏 `agenttest`/`llmtest`/`hitlbench` | HEAD 已至 `1d4c0d17`（v0.80.0） |
| `AGENTS.md:20` | 仅列 5 个时钟守卫根目录与 `time.Now()` | `clock_guard.go:18-29` 实际守卫 10 个根目录并检查 `Since`/`Until` |
| `goagent-harness/README.md:11` | 声称固定 GoAgent `v0.60.2` 伪版本 | 同仓 `go.mod` 实际为 `v0.72.0` |

---

## 10. 问题与风险清单

### 10.1 十一维架构风险矩阵

| 维度 | 当前设计 | 实现情况 | 主要问题 | 风险等级 |
| --- | --- | --- | --- | --- |
| **Agent Runtime** | 声明式 `builder.Spec` + 统一 `AsRunnable()` 流式执行源 + `Handle` + `executionGate` | 成熟度高，但 `builder/` 膨胀至 8.3k LOC / 59+ 字段；存在工具流与纯对话双路径分叉 | 非 `SessionState` 下 `a.state` 跨轮/跨会话污点污染；`snapshotAgentConfig` 漏克隆 `TrustedSources`；`plugin.Compose` 与 `NewGovernedSpec` 冲突且跳过钩子校验；`WithPanicHook` 被 20+ 边界绕过 | **P1** |
| **Cognitive Capability** | 7 大认知能力解耦设计，文档宣称与执行拓扑正交 | `Retriever`/`skills`/`taskspace`/`LTM` 均已落位，但 0-tool 能力未解耦 | 0-tool Agent 被阻断于 `Compaction`/`PromptSections`/`PromptContexts`/`PreStep`/`RequestHooks`/`TurnStopping`/`Handle`/`NewGovernedSpec` 之外 | **P1** |
| **Execution Topology** | `core.Runnable` + 静态类型化 `workflow.Graph` / `DurableGraph` + `multiagent` 降维构造器 | 引擎扎实、无重复实现；并行取消/超时/晚到保护完善 | 父 `DurableGraph` 无法暂停响应子图 `ApprovalNodes`（F1）；`AddParallel`/`HandoffTools` 丢失流式事件；不支持运行时动态 fan-out；`multiagent.Loop` `Fallback` 步数陷阱 | **P1** |
| **Tool System** | `Registry` → `Dispatcher` → `Pipeline` 统一路径；v0.80.0 新增宿主 `MetadataOverride` / `ToolOverrides` 确认 | v0.80.0 加固方向正确，但包装器边界存在致命漏口 | **`middleware.Wrap` 伪造 `TransparentWrapper` 使 `Caching` 完全绕过 `Dispatcher` 治理（P0）**；`AuthorizeExposure` 跳过包装工具 Layer 1 授权；`RecallTool` 缺 `UntrustedOutput`；空 `CallID` 退化非持久 | **P0** |
| **Governance** | `Principal` + `AuthorityScope` 单调收窄 + `core/budget` 根账本/池/分支限额 + `Pipeline` 审批与污点门控 | 机制覆盖面广，但多入口一致性未收口 | 子 Agent 重放丢失污点；图拓扑跨节点污点完全断链；`RevokeGrants` 不级联子委派 + `GrantStore` TOCTOU；`ErrDeadlineReached` 漏出 `IsBudgetStop`；`HandoffTools` 吞没 `KindPermissionDenied`；`LineageLimits` 无 `MaxToolCalls` | **P0 / P1** |
| **Durable Execution** | `core/durable` (`Do`/`Runner`/`Await`) + `leasestore` + `FileStore` + `session.DurableStore` | 单机 `FileStore` 原子性优秀；v0.80.0 补齐租约丢失取消 `lockCtx` | **`session.DurableStore` / `leasestore.SessionStore` 完全绕过租约丢失取消且丢锁后无限续租（P0）**；`budget.Controller` 先写共享池再写运行账本破坏 fencing（P1）；进程内 `saveAll` 未绑定 `lockCtx`；`taskspace`/`memory` 无超时 `WithoutCancel` | **P0 / P1** |
| **Memory** | 双时态知识图谱 + 5 类认知记录 + 遗忘级联擦除 + 回滚恢复 + 独立后台预算 | 能力深度远超普通 RAG，且与 `builder` 导入解耦 | 单体 8 MiB `durable.Scoped` 快照天花板；多命名空间读 `TurnMemory.Read` 未落地；`KindObservation` 无自动提取；`interfaces.LongTermMemory` 耦合 GoAgent 内部机制且落入稳定包 `interfaces` | **P2** |
| **MultiAgent** | `multiagent` 提供图降维模式（`Sequential`/`Loop`/`RouterSupervisor`/`ParallelStep`）与工具交接（`HandoffTools`） | 无重复引擎，`IsolationPolicy` + `IsolatedStep` 已落地 | `HandoffTools` 与图模式治理默认行为不一致；耦合 `*builder.AgentOutput`；`Visited` 跨工具集重置；`HandoffTools` 允许 `owned.Close == nil` | **P1 / P2** |
| **Harness** | `goagent-harness` 独立仓库承接 `planning`/`preset`/`sandbox`/`permissions`/`tools/coding`/`background`/`effects` | 安全沙箱与受控规划循环设计极佳 | 本地仍停留在 `goagent v0.72.0`，与 `v0.80.0` 断档 8 个次版本；未接入 `core/taskspace`；`planning` 单状态 8 MiB 上限与固定并发槽 | **P1 / P2** |
| **Workspace** | 内核 `core/taskspace`（结构化任务状态）+ Harness `coding.Workspace`（单目录文件/命令/内存 todos） | 两个局部组件均已实现，但未打通也无双层抽象 | 缺失 `ProjectWorkspace`（多仓/共享只读上下文/跨任务锁）与 `TaskWorkspace`（git worktree 并行文件隔离 + `core/taskspace` + durable 生命周期绑定） | **P2** |
| **Observability** | `core/observe` 只读事件 + `observability/` OTel/Prometheus + `devtools` | 隐私边界与结构化日志规范良好 | `observability/` 全仓零生产引用；端到端 Trace 存在 4 处断链（入口/命令队列/出站协议/持久恢复）；嵌套 `DurableGraph` 污染 `RunID`；`Event` 与 Span 缺少核心关联字段 | **P1** |

---

### 10.2 结构化缺陷与问题详细清单（含全部 12 项必选字段）

#### [ISSUE-01] `tools/middleware.Wrap` 伪造 `TransparentWrapper` 导致 `Caching` 及短路中间件完全绕过 `Dispatcher` 治理
1. **问题编号**：`ISSUE-01`（已确认问题）
2. **问题标题**：`tools/middleware.Wrap` 无条件声明 `execscope.TransparentWrapper`，导致 `middleware.Caching` 命中时绕过全部 `Dispatcher` 治理、预算与审计
3. **风险等级**：**P0**（严重安全与核心治理绕过）
4. **涉及模块**：`tools/middleware`、`internal/execscope`、`builder`、`tools`
5. **代码证据**：
   - `tools/middleware/wrap.go:92-97`（`*WrappedTool.GoAgentTransparentUnwrap` 无条件返回 `w.tool`）
   - `tools/middleware/caching.go:165-199`（缓存命中直接 `return result, nil`，跳过 `next`）
   - `tools/middleware/caching.go:303-319`（`scopedKey` 未包含 `AuthorityScope`、污点或撤销状态）
   - `builder/builder.go:108`、`builder/configurable_agent.go:191-194,199,220,228`（信任 `execscope.IsDispatched(wrapped)` 并关闭 Builder 侧工具事件）
6. **设计预期**：任何经过 `Dispatcher` 的工具调用必须始终经过授权、`AuthorityScope`、污点审批、`Pipeline` 守卫、预算扣减、持久日志与观测事件；`execscope.TransparentWrapper` 契约明确要求 `Invoke` 必须始终调用内层工具（`internal/execscope/scope.go:62-68`）。
7. **实际实现**：`middleware.Wrap(dispatchedTool, middleware.Caching(...))` 或任何自定义短路中间件都被识别为 `DispatchedTool`，缓存命中时跳过 `dispatchedTool.Invoke`，同步绕过授权、有效期、拒绝列表、污点审批、预算扣减、持久日志、观测审计与 `absorbTaint`。
8. **根因分析**：将“结构上包着一个 `dispatchedTool`”错误等价为“行为上不短路内层 `Invoke` 的透明包装器”，且把结果缓存放在了 `Dispatcher` 治理链外部。
9. **影响范围**：所有在 `Dispatcher.Tools()` 外层使用 `tools/middleware.Wrap` 挂载 `Caching`、`RateLimit` 或自定义中间件的宿主与 Agent。
10. **复现条件或验证方法**：将 `Dispatcher.Tools()` 用 `middleware.Wrap(t, middleware.Caching(middleware.WithReadOnlyTools(t.Name())))` 包装后传入 `Spec.Tools`；第 1 次正常调用后，收窄 `AuthorityScope.DeniedTools` 或将 `ExpiresAtUnix` 设为过期，或给运行打污点并撤掉预算，第 2 次用相同参数调用——缓存直接命中返回成功，且无任何 `tool_start`/`tool_end` 观测事件。
11. **推荐解决方向**：(a) 移除 `*WrappedTool` 对任意中间件的无条件 `TransparentWrapper` 实现，仅对可证明纯旁路/透传的包装器（如日志）开放；(b) 将工具结果缓存下沉到 `Dispatcher` 内部（位于 `authorize` + `AuthorityScope` + `taint` + `budget` + `observe` 之后、实际 `tool.Invoke` 之前），并在命中时继续执行 `absorbTaint` 与事件上报。
12. **是否需要破坏性 API 变更**：**否**（或仅内部契约收紧；若改变 `middleware.Caching` 与 `Dispatcher` 的装配方式则涉及稳定包 `tools/middleware` 文档与行为变更）。

---

#### [ISSUE-02] `session.DurableStore` 与 `leasestore.SessionStore` 完全绕过 v0.80.0 租约丢失取消并造成丢失租约永久续租
1. **问题编号**：`ISSUE-02`（已确认问题）
2. **问题标题**：会话承载的持久存储不绑定租约取消 `ctx`，且 `leasestore.Store.renew()` 跳过丢失的会话租约导致僵尸运行与无限续租
3. **风险等级**：**P0**（分布式一致性与多实例核心执行正确性问题）
4. **涉及模块**：`core/session`、`core/durable/leasestore`、`management`
5. **代码证据**：
   - `core/session/store.go:47`（`Store.Lock(ctx, id, name) (func() error, error)` 无 `lockCtx` 返回值）
   - `core/session/durable.go:40-46`（原样透传调用方 `ctx`）
   - `core/durable/leasestore/session.go:54`（传 `bound = false` 调用 `s.root.lock`）
   - `core/durable/leasestore/store.go:323,599-609`（`h.cancel == nil` 既不设本地过期定时器，又在 `renew()` 的 `case !ok || h.cancel == nil:` 直接忽略 `lost` 租约）
   - `management/worker.go:776,804`（`management.Worker` 始终使用 `session.DurableStore`）
6. **设计预期**：v0.80.0 引入的租约丢失取消机制应在分布式租约被接管或本地有效期耗尽时，及时以 `ErrLeaseLost` 取消持锁执行体 `ctx`，并停止续租已丢失的租约。
7. **实际实现**：所有基于 `session.DurableStore`（含全部 `management.Worker` 分布式任务）的持久运行完全收不到租约丢失取消信号，长耗时 LLM/工具调用会继续空跑并制造外部副作用直到最终写入失败；同时已丢失的租约滞留在 `s.owners` 中每轮持续发送无效 `RenewLeases` 直到 `unlock()`。
8. **根因分析**：v0.80.0 升级了 `durable.Store.Lock` 签名，但刻意跳过了 `core/session.Store.Lock`（`CHANGELOG.md` 注明“不在本次范围”），并在 `leasestore.Store.renew()` 中用 `h.cancel == nil` 粗粒度跳过了整个丢失处理分支。
9. **影响范围**：所有在多实例部署下使用 `session.DurableStore`（含 `pgstore.NewSessionStore`/`gormstore.NewSessionStore`）或 `management` 控制面的生产服务。
10. **复现条件或验证方法**：在 `leasestore.SessionStore` 上获取会话持久锁，模拟后端返回该租约进入 `lost` 切片——持锁方 `ctx.Err()` 保持为 `nil`，且后续每个 `RenewInterval` 周期 `RenewBackend.RenewLeases` 仍持续收到该已丢失的租约。
11. **推荐解决方向**：(a) 在 `leasestore.Store.renew()` 中把 `slices.Contains(lost, l)` 判断提到 `h.cancel == nil` 之前，立即驱逐已丢失租约；(b) 为 `core/session.Store.Lock`（在 v1.0 前 Clean Break）改为返回 `(context.Context, func() error, error)`，并在 `leasestore.SessionStore.Lock` 传 `bound = true`，补全 `SessionStore.Append`/`AppendAll` 遇到 `ErrLeaseLost` 时的租约驱逐与本地续期。
12. **是否需要破坏性 API 变更**：**是**（修改稳定包 `core/session.Store.Lock` 签名，应在 v1.0.0 前通过 Clean Break 完成）。

---

#### [ISSUE-03] `core/budget` 跨锁结算顺序缺陷导致僵尸实例污染共享预算池
1. **问题编号**：`ISSUE-03`（已确认问题）
2. **问题标题**：`budget.Controller.transaction` 在运行账本 `Save` 之前先结算共享池 `pool.settle()`，允许失锁僵尸回退覆盖租户池用量
3. **风险等级**：**P1**（分布式一致性与预算治理绕过）
4. **涉及模块**：`core/budget`
5. **代码证据**：
   - `core/budget/controller.go:305-321`（先 `c.pool.settle(ctx, c.config.RootKey, before, after)`，再 `c.store.Save(ctx, id, ...)`）
   - `core/budget/pool.go:167-199,232-264`（独立锁住 `goagent/budget-pool/<hash>` 并直接用 `after` 覆写 `r.Runs[root]`）
6. **设计预期**：当运行账本租约已丢失（fenced）时，该旧执行者的任何预算变更不得影响共享租户预算池，共享池用量必须单调一致。
7. **实际实现**：实例 A 持过期运行租约进入 `transaction`，抢到独立共享池锁将 `r.Runs[root]` 从实例 B 写入的较高值覆盖回本地过期低值，随后写运行账本时才因 `ErrLeaseLost` 失败；在实例 B 下次结算前共享池少计用量，允许同租户其他运行超额准入。此外 `Controller.transaction` 也未调用 `durable.JoinLeaseLost`。
8. **根因分析**：运行账本与共享池分属两把独立锁、两次独立 `Save`，且共享池结算未校验运行账本的租约令牌或单调版本号。
9. **影响范围**：所有在多实例分布式环境下启用共享租户预算池（`budget.Pool`）的部署。
10. **复现条件或验证方法**：两实例共享同一 `leasestore` 与 `budget.Pool`，暂停实例 A 在 `pool.settle` 前直到实例 B 接管 run ledger 并推进多轮预算消耗，再恢复实例 A——`r.Runs[root]` 被回退为实例 A 的低值，即使 A 的 run ledger `Save` 最终返回 `ErrLeaseLost`。
11. **推荐解决方向**：当 `Controller` 与 `Pool` 共享同一 `durable.Store` 时按固定锁序使用 `SaveAll` 原子验证两把锁的租约；跨 Store 时在 `poolRecord.Runs[root]` 记录单调 `Revision`/字段取 `max`（单调不回退）或先提交运行账本再幂等同步共享池；并补齐 `durable.JoinLeaseLost`。
12. **是否需要破坏性 API 变更**：**否**（池快照内部 schema 可向前兼容或随 v1 前 Clean Break 升级版本）。

---

#### [ISSUE-04] 父 `workflow.DurableGraph` 无法暂停响应子 `DurableGraph.AsChildRunnable()` 的 `ApprovalNodes`
1. **问题编号**：`ISSUE-04`（已确认问题）
2. **问题标题**：嵌套 `DurableGraph` 在子图 `ApprovalNodes` 暂停时，父 `DurableGraph` 无法识别等待协议而直接失败退出
3. **风险等级**：**P1**（核心执行正确性与组合编排缺陷）
4. **涉及模块**：`workflow`
5. **代码证据**：
   - `workflow/durable_runnable.go:193-207`（子图停在 `ApprovalNodes` 时生成 `ChildContinuation{RunID, Node, ApprovalKey: snapshot.Key, Interrupts: nil}`）
   - `workflow/interrupt.go:25-49`（`interruptPoints` 仅匹配 `probe.Kind == "interrupt"` 与 `len(probe.Interrupts) > 0`，遇到仅带 `ApprovalKey` 的 `ChildContinuation` 返回 `(nil, false)`）
   - `workflow/durable.go:400-420`（`interruptPoints` 返回 `false` 后跳过 `Waiting = true` 持久化，直接以节点错误返回）
6. **设计预期**：子 `DurableGraph` 经 `AsChildRunnable()` 嵌入父 `DurableGraph` 时，无论子图因 `durable.Await` 中断还是因 `ApprovalNodes` 审批暂停，父图都应进入 `Waiting` 状态并支持按子审批键恢复。
7. **实际实现**：仅 `durable.Await` 路径能暂停父图；子图命中 `ApprovalNodes` 时父图报错中止，`parent.Snapshot().Waiting == false`。
8. **根因分析**：`interruptPoints` 将 `ChildContinuation` 简化探测为 `len(probe.Interrupts) > 0`，遗漏了 `ApprovalKey != ""` 的图级审批暂停形态；现有测试仅在裸 `durable.Do` 中测试了 `ApprovalNodes` 子图，未覆盖父子 `DurableGraph` 嵌套。
9. **影响范围**：所有在父 `workflow.DurableGraph` 中组合带 `ApprovalNodes` 的子 `DurableGraph` 的复杂审批编排场景。
10. **复现条件或验证方法**：构造含 `ApprovalNodes: ["review"]` 的子 `DurableGraph`，通过 `AsChildRunnable()` 包装为父 `DurableGraph` 节点并运行——父图直接返回包装错误而非暂停，`parent.Snapshot()` 显示 `Waiting: false`。
11. **推荐解决方向**：扩展 `interruptPoints`（及 `InterruptPoint` / `prepareInterruptResume`）以识别 `ChildContinuation.ApprovalKey != ""`，将子图审批键纳入父图暂停清单并在恢复时透传或路由至子图 `Resume`。
12. **是否需要破坏性 API 变更**：**否**（兼容扩展 `InterruptPoint` 或内部暂停协议）。

---

#### [ISSUE-05] 子 Agent 工具持久重放丢失全部污点 + 图拓扑跨节点污点完全断裂
1. **问题编号**：`ISSUE-05`（已确认问题）
2. **问题标题**：`NewRunnableToolFactory` / `HandoffTools` 持久重放抹除子 Agent 污点，且 `workflow`/`multiagent` 图拓扑节点间完全不传播污点
3. **风险等级**：**P1**（安全与污点治理断链）
4. **涉及模块**：`tools`、`builder`、`workflow`、`multiagent`、`core/state`
5. **代码证据**：
   - `tools/runnable_tool.go:154-160,227`（`Descriptor()` 未设 `UntrustedOutput: true`，`Invoke` 返回 `ToolOutput{Success: true, Result: encoded}` 含 `Labels: nil`）
   - `builder/configurable_agent.go:64-75`（仅在实时执行期经 `agentStateKey{}` 传递污点，并显式禁止宿主在 `ctx` 中绑定共享 `UnifiedState`）
   - `tools/dispatcher_admission.go:254-264`（持久重放仅凭 `out.Labels["trust"] == "untrusted"` 重新打污点）
   - `multiagent/step.go:70-128`（每个 `AgentStep` 通过 `AgentFactory` 创建带干净 `UnifiedState` 的新实例，`workflow/` 零处读取或传递污点）
6. **设计预期**：不可信内容一旦进入执行链路，无论跨越子 Agent 委派、崩溃重放还是多 Agent 工作流节点，下游非只读工具调用均应继续受污点审批门控约束。
7. **实际实现**：(a) 子 Agent 读入不可信内容后父 Agent 崩溃重启，重放该工具调用不会重跑子 Agent 且 `ToolOutput.Labels` 为空，父 Agent 污点清零，后续写工具免审批直接执行；(b) `Sequential`/`RouterSupervisor`/`Loop`/`ParallelStep` 中节点 1 读入的不可信内容经状态 `T` 传给节点 2 后，节点 2 拥有全新的无污点 `UnifiedState`。
8. **根因分析**：污点被绑定在单个 `ConfigurableAgent` 内存实例的 `a.state` 上，既未序列化进子 Agent `ToolOutput.Labels`，也没有跨 `workflow.Graph` 节点的传播载体。
9. **影响范围**：所有包含不可信输入（检索/网页/MCP/记忆）+ 写工具的多 Agent 编排与持久子 Agent 委派系统。
10. **复现条件或验证方法**：(a) 父 Agent 调用经 `HandoffTools` 委派的子 Agent（内部触发检索或不可信工具），在父 Agent 调用写工具前模拟重启重放——重放后父 Agent 调用写工具未触发污点审批；(b) `multiagent.Sequential` 中步骤 1 读取不可信工具，步骤 2 调用非只读工具——步骤 2 未触发污点审批。
11. **推荐解决方向**：(a) 子 Agent 工具返回时若子运行已带污点，将污点来源与 `trust=untrusted` 写入 `ToolOutput.Labels` 随持久记录落盘；(b) 在 `core/state` 或 `workflow`/`multiagent` 引入可持久化的运行级污点传播机制（如在 `workflow` 检查点状态或 `execution.Scope` 持久污点槽中传播）。
12. **是否需要破坏性 API 变更**：**否**（`ToolOutput.Labels` 已有字段；跨节点污点可经 `execution.Scope`/可选接口接入）。

---

#### [ISSUE-06] `Pipeline.RevokeGrants` 不级联撤销子委派授权且存在 `GrantStore` TOCTOU 竞态
1. **问题编号**：`ISSUE-06`（已确认问题）
2. **问题标题**：`Pipeline.RevokeGrants` 按精确 `DelegationChain` 匹配导致父级撤销遗漏子委派授权，且锁外 `Load` 存在与 `addGrants` 的持久化竞态
3. **风险等级**：**P1**（安全与权限撤销不及时缺陷）
4. **涉及模块**：`tools`、`multiagent`
5. **代码证据**：
   - `tools/pipeline_grants.go:225-239`（第 232 行 `slices.Equal(delegation, filter.DelegationChain)` 要求精确相等而非前缀匹配）
   - `tools/pipeline_grants.go:326-328`（在 `p.GrantStore.Lock` 之外先调 `p.GrantStore.Load`，看到 `os.ErrNotExist` 直接提前返回）
6. **设计预期**：父 Principal 撤销某会话授权时，其自身及经其委派派生的所有子 `DelegationChain` 授权必须同步失效；且撤销与并发签发之间不得出现“内存已删但存储残留复活”的竞态窗口。
7. **实际实现**：父级（`DelegationChain: ["root"]` 或 `nil`）撤销授权后，子 Agent（`["root", "worker"]`）的会话级授权全部保留；并发首条授权写入与撤销交替时，`GrantStore` 残留该授权并在下次调用时重新加载生效。
8. **根因分析**：将委派链当作普通等值标签而非层级前缀树处理；`RevokeGrants` 为避免创建空锁文件做了不安全的无锁预读优化。
9. **影响范围**：所有启用会话级授权（`ApprovalAllowedSession`）且存在多层 Agent 委派或持久 `GrantStore` 的生产环境。
10. **复现条件或验证方法**：以父 `Principal{TenantID:"t", Subject:"u"}` 委派子链 `["coder"]` 获批会话授权，随后用父 `Principal` 调用 `Pipeline.RevokeGrants(parentCtx, sid)`——`Pipeline.Grants(childCtx, sid)` 仍返回有效授权。
11. **推荐解决方向**：将 `grantMatchesFilter` 的 `DelegationChain` 比较改为前缀匹配（`len(delegation) >= len(filter.DelegationChain) && slices.Equal(delegation[:n], filter.DelegationChain)`）；将 `GrantStore.Load` 移入 `GrantStore.Lock` 临界区内（或结合持久撤销代际号）。
12. **是否需要破坏性 API 变更**：**否**（严格安全语义修复）。

---

#### [ISSUE-07] `HandoffTools` 与 `ToolErrorFeedback` 错误传播治理缺口（`ErrDeadlineReached` 与 `KindPermissionDenied`）
1. **问题编号**：`ISSUE-07`（已确认问题）
2. **问题标题**：`budget.ErrDeadlineReached` 遗漏于 `IsBudgetStop`，且 `HandoffTools` 将子 Agent `KindPermissionDenied` 吞没为 `Success: true` 返回给模型
3. **风险等级**：**P1**（治理入口不一致与预算/安全边界退化）
4. **涉及模块**：`core/budget`、`builder`、`multiagent`
5. **代码证据**：
   - `core/budget/errors.go:32-34`（`IsBudgetStop` 未包含 `ErrDeadlineReached`）
   - `builder/tool_events.go:580-586`（`errorFeedback` 仅检查 `ctx.Err() != nil || budget.IsBudgetStop(err)`）
   - `multiagent/handoff_tools.go:147-160`（`propagates()` 未包含 `KindPermissionDenied` 与 `ErrDeadlineReached`，将二者包装成 `ToolOutput{Success: true, Result: {"output": null, "failure": ...}}`）
6. **设计预期**：预算截止与硬拒绝（`AuthDeny` / `AuthorityScope` 违规）应作为不可由模型绕过的强治理中止信号向上传播，且 `HandoffTools` 应与 `workflow.Graph`/`NewRunnableToolFactory` 保持一致的治理语义。
7. **实际实现**：在注入确定性时钟或预算截止早于 `ctx` 取消时，`ErrDeadlineReached` 被当作普通工具失败交还模型；子 Agent 触发权限硬拒绝时，`HandoffTools` 向 `Dispatcher` 报告调用成功并把拒绝信息交回父模型继续推理循环。
8. **根因分析**：`v0.80.0` 将 `ErrAgentCallLimit` 和 `ErrLineageBudgetExceeded` 加入 `IsBudgetStop` 时遗漏了 `ErrDeadlineReached`；`HandoffTools` 过度追求把成员失败结构化为 `FailureArtifact` 交给父模型重规划，未区分“可重规划业务失败”与“安全权限硬拒绝”。
9. **影响范围**：使用 `budget.Controller` 截止时间、确定性时钟测试、或 `multiagent.HandoffTools` 的全部场景。
10. **复现条件或验证方法**：构造带 `FakeClock` 且预算 `Deadline` 已过但 `ctx` 未取消的环境触发工具调用——`ToolErrorFeedback` 吞掉 `ErrDeadlineReached`；在 `HandoffTools` 子成员触发 `AuthorityScope` 拒绝——外层工具返回 `Success: true`。
11. **推荐解决方向**：将 `ErrDeadlineReached` 加入 `budget.IsBudgetStop`；明确 `HandoffTools` 中授权硬拒绝的传播策略（至少默认将 `KindPermissionDenied` 列入 `propagates()` 或由宿主显式 opt-in 才允许降级为模型可见失败）。
12. **是否需要破坏性 API 变更**：**否**（行为加固，需更新 `CHANGELOG` 与对应测试）。

---

#### [ISSUE-08] 0-Tool Agent 能力锁死与 `execution.NewGovernedSpec` 耦合（双轴正交性核心缺口）
1. **问题编号**：`ISSUE-08`（已确认问题）
2. **问题标题**：无工具 Agent 无法使用 `Compaction`、`PromptSections`、`PromptContexts`、`PreStep`、`RequestHooks`/`ResponseHooks`、`Handle` 及 `execution.NewGovernedSpec`
3. **风险等级**：**P1**（核心架构与双轴正交性缺陷）
4. **涉及模块**：`builder`、`execution`
5. **代码证据**：
   - `builder/capabilities.go:12-45`（`validateLoopCapabilities` 在 `len(tools)==0` 时拒绝 `PreStep`/`PromptSections`/`PromptContexts`/`RequestHooks`/`ResponseHooks`/`TurnStopping`）
   - `builder/spec.go:103-129`（`Spec.Compaction` 经 `PreStep` 挂载，连带阻断 0-tool 压缩）
   - `builder/handle.go:284-286`（`Handle` 拒绝 0-tool Agent）
   - `execution/governed.go:53-55,76-78`（`NewGovernedSpec` 硬性要求 `ToolStreamClient` 且至少注册 1 个工具）
6. **设计预期**：感知（提示词段/上下文）、记忆（对话压缩）、推理（动态模型路由）、治理（受控装配）作为认知与治理能力，不应绑定到“是否注册工具”这一执行模式细节。
7. **实际实现**：纯对话助手、无工具路由器（`RouterSupervisor`）、分类器、文本审查员无法使用上下文压缩、动态提示词组装、模型路由钩子或 `execution.NewGovernedSpec`。
8. **根因分析**：`builder` 历史演进保留了两条分离执行路径（`runToolEvents` vs `events.go` 纯对话路径），且大量钩子仅挂在原生工具循环里。
9. **影响范围**：所有多 Agent 系统中承担规划、路由、审查、摘要职责的 0-tool Agent。
10. **复现条件或验证方法**：以 `Tools: nil` + `Compaction: &contextpolicy.CompactionConfig{...}` 或空 `Registry` 调用 `builder.Build` / `execution.NewGovernedSpec`——均在构造期直接报错失败。
11. **推荐解决方向**：将单轮推理统一收敛到原生事件管线（当 `len(tools)==0` 时等价于 `MaxIterations=1` 的无工具回合，天然支持 `PreStep`/`Compaction`/`PromptSections`/`PromptContexts`/`RequestHooks`/`ResponseHooks`），并让 `execution.NewGovernedSpec` 允许无工具受治理 Agent。
12. **是否需要破坏性 API 变更**：**否**（纯粹放宽限制、统一内部执行路径；需注意纯对话持久化意图键与旧日志的兼容策略）。

---

#### [ISSUE-09] 端到端 Observability 断链、`observability/` 孤岛化与嵌套 `DurableGraph` RunID 污染
1. **问题编号**：`ISSUE-09`（已确认问题）
2. **问题标题**：`observability/` 零生产集成，跨入口/队列/远端协议/持久恢复存在 4 处 Trace 断链，且嵌套 `DurableGraph` 覆盖父 `RunID`
3. **风险等级**：**P1**（生产可观测性结构性缺陷）
4. **涉及模块**：`core/observe`、`observability`、`workflow`、`management`、`mcp/remote`、`a2a/remote`、`core/durable`
5. **代码证据**：
   - 全仓扫描：`github.com/kart-io/goagent/observability` 非测试导入数为 `0`；`observability/tracing.go:12` 包级初始化缓存 `otel.Tracer`
   - `workflow/durable.go:188`、`workflow/durable_runnable.go:121,164`（无条件 `observe.WithRunID(ctx, id)` 用子 SHA-256 键覆盖业务 `RunID`）
   - `management/httpapi/handler.go:50`、`management/worker.go:714-725`、`mcp/remote/client.go:52-74`、`a2a/remote/client.go:92-112`、`core/durable/runner.go:33-42`（均无 W3C `traceparent` 提取/注入/持久化与 SpanLink）
   - `core/observe/event.go:42-64,209-243,336`（缺少 `SessionID`/`WorkflowID`/`CallID` 与丰富 OTel Span 属性）
6. **设计预期**：生产服务可基于同一套 TraceID/RunID/SessionID 端到端串联“用户请求 → Agent → Workflow → 子 Agent → Tool → MCP/A2A → 崩溃恢复”。
7. **实际实现**：仅单个进程内同步链路有基础 OTel Span，跨 HTTP/队列/远程工具/重启恢复全部断裂；嵌套工作流事件丢失业务 `RunID`；内核零指标输出。
8. **根因分析**：`core/observe` 被刻意最小化以防耦合，`observability/` 演进后未回接内核；持久快照与管理命令队列设计时未预留 `TraceParent` 载体。
9. **影响范围**：所有在生产集群部署 GoAgent、依赖 OTel 排障与 Prometheus 监控的团队。
10. **复现条件或验证方法**：在带 `RunID="biz-1"` 的上下文中运行嵌套 `DurableGraph.AsChildRunnable()`，观察 `observe.Event.RunID` 变为 64 位十六进制哈希；对 `mcp/remote` 或暂停恢复的图抓包/看 OTel Span，可见 TraceID 彻底断开。
11. **推荐解决方向**：(a) 修复 `workflow/durable.go:188`（仅当 `observe.RunIDFromContext(ctx) == ""` 时设置）；(b) 在 `management` 入口、`mcp/remote`（`_meta`）、`a2a/remote`（HTTP header/metadata）与 `durable` 等待快照接入标准 W3C `TraceContext` 传播与 OTel `SpanLink`；(c) 补全 `core/observe.Event` 关联字段与 OTel Span 属性，并决定将 `observability/` 的指标桥梁接入 `core/observe.Observer` 或移出核心。
12. **是否需要破坏性 API 变更**：**否**（字段新增与 propagator 接入均向后兼容）。

---

#### [ISSUE-10] `ConfigurableAgent` 默认复用导致跨会话污点污染 + `TrustedSources` 漏克隆 + `plugin.Compose` 冲突
1. **问题编号**：`ISSUE-10`（已确认问题）
2. **问题标题**：非 `SessionState` 下实例级 `a.state` 双向跨会话污点污染；`snapshotAgentConfig` 漏克隆 `TrustedSources`；`plugin.Compose` 与 `NewGovernedSpec` 及钩子校验脱节
3. **风险等级**：**P1**（运行时隔离缺陷与装配边界错误）
4. **涉及模块**：`builder`、`plugin`、`execution`
5. **代码证据**：
   - `builder/configurable_agent.go:27,70-75`、`builder/session_log.go:32-36`
   - `builder/config_snapshot.go:5-20`
   - `plugin/install.go:258,334-350`、`builder/builder.go:138-140`、`builder/hooks.go:95-97`
6. **设计预期**：声明式构造的 Agent 应不可变（外部切片修改不影响运行时），复用实例不跨无关会话泄漏状态，`plugin.Compose` 应与宿主受治理装配无缝组合。
7. **实际实现**：无 `SessionState` 时实例复用永久保留前序污点并在嵌套调用中反向污染新调用方；修改 `spec.Context.TrustedSources` 在运行时生效且存在竞态；`plugin.Compose` 叠加在 `NewGovernedSpec` 上直接 `Build` 失败，经 `plugin.Dispatch` 构造的 Dispatcher 绕过 `validateHooks()` 冲突校验。
8. **根因分析**：`a.state` 作为可变字段直接挂在 `ConfigurableAgent` 结构体上而非按次执行派生；`snapshotAgentConfig` 漏同步新增字段；`plugin.Compose` 与 `builder` 间未通过 `Spec.Dispatcher` 对齐。
9. **影响范围**：所有复用 `*ConfigurableAgent` 或组合 `plugin` + `execution.NewGovernedSpec` 的宿主服务。
10. **复现条件或验证方法**：对未开 `SessionState` 的复用子 Agent 先用受污点父运行调用一次，再用干净父运行调用一次——干净父运行被反向打上污点；把 `execution.NewGovernedSpec` 的结果传给 `plugin.Compose` 再 `builder.Build`——直接返回混用错误。
11. **推荐解决方向**：默认非 `SessionState` 每次顶层执行使用全新 `UnifiedState`（或明确禁止跨会话复用）；在 `snapshotAgentConfig` 补齐 `slices.Clone(TrustedSources)` 与 `TurnMigration` 深拷贝；在 `plugin.Compose` 中统一走 `Spec.Dispatcher` 或向 `builder` 传递内部 `Pipeline.HookSpecs()`，并补 typed-nil 检查。
12. **是否需要破坏性 API 变更**：**否**。

---

#### [ISSUE-11] `tools.AuthorizeExposure` 跳过包装工具 + `core.WithPanicHook` 20+ 边界失明 + `utils/httpclient` 共享单例竞态
1. **问题编号**：`ISSUE-11`（已确认问题，合并三项高影响 Go 工程与接口实现问题）
2. **问题标题**：`AuthorizeExposure` 遗漏解包 `TransparentWrapper`；`core.WithPanicHook` 在工具/工作流/持久边界全面失明；`utils/httpclient` 缓存返回可变共享单例且驱逐不关连接池
3. **风险等级**：**P1**（高影响工程与安全边界缺陷）
4. **涉及模块**：`tools`、`core`、`builder`、`workflow`、`core/durable`、`utils/httpclient`、`llm/providers`
5. **代码证据**：
   - `tools/exposure.go:22-28,55,74`（直接 `t.(*dispatchedTool)` 断言）
   - `core/panic_handler.go:26-71` vs `builder/panic.go:5-11`、`workflow/branch.go:130`、`tools/dispatcher_execute.go:131`、`core/durable/operation.go:585`、`devtools/recorder.go:102`
   - `utils/httpclient/client.go:234-278,381-409`、`llm/providers/deepseek.go:65-77`
6. **设计预期**：暴露过滤与执行期授权语义一致；宿主通过 `core.WithPanicHook` 能统一捕获全部执行期 panic；共享 HTTP 客户端并发安全且不泄漏空闲连接池。
7. **实际实现**：包装后的工具跳过 Layer 1 暴露过滤；除 `core` 顶层外 20+ 处边界捕获 panic 后直接返回 `*errors.PanicError`，`WithPanicHook` 从未触发；`httpclient.GetOrCreateClient` 返回可被无锁修改的共享 `*Client` 且 FIFO 驱逐不关闭旧 `Transport` 空闲连接。
8. **根因分析**：`core/panic_handler.go` 放在 L3 使 L2 无法调用，各层各自重写 `recover()`；`httpclient` 混用了“只读连接池缓存”与“可变 fluent setter”。
9. **影响范围**：使用 `middleware.Wrap` 的暴露层安全、全仓 panic 告警监控、以及使用 `utils/httpclient` 或 `DeepSeekProvider.Embed` 的服务。
10. **复现条件或验证方法**：注册 `core.WithPanicHook` 并在 tool `Invoke` 内 `panic("boom")`——hook 调用次数为 0；并发对 `GetOrCreateClient` 返回值调用 `SetHeader` 触发 `-race` 报错。
11. **推荐解决方向**：将 `WithPanicHook` 通知机制下沉到 L0 `errors` 或 L1 `internal/execscope` 并在所有 `NewPanicError` 路径统一调用；冻结 `httpclient` 缓存客户端的 setter（或改为拷贝返回）并在驱逐时调用 `CloseIdleConnections()`；修复 `AuthorizeExposure` 与 `middleware.Wrap` 协同。
12. **是否需要破坏性 API 变更**：**否**（`WithPanicHook` 内部通知下沉与 `AuthorizeExposure` 修复无 API 破坏；冻结 `httpclient` 仅影响实验包 `utils`）。

---

#### [ISSUE-12] 生态四仓版本严重脱节 + `memory/` 扩展性瓶颈与功能半成品 + 若干 P2/P3 工程细节
1. **问题编号**：`ISSUE-12`（已确认问题 + 演进风险汇总）
2. **问题标题**：生态三仓落后主仓 8 个次版本（`v0.72` vs `v0.80`）；`memory` 8 MiB 单快照上限与多命名空间读/Observation 缺口；若干 P2 持久/编解码/工具边界问题
3. **风险等级**：**P2**（显著设计与生态协同缺陷，需规划解决）
4. **涉及模块**：跨四仓、`memory`、`core/taskspace`、`core/durable/leasestore`、`builder/contextpolicy`、`codec`、`llm/providers`、`interfaces`
5. **代码证据**：
   - `goagent-contrib/durable/pgstore/backend.go:107`（旧 `RenewLeases` 签名）、三仓 `go.mod`（均锁 `v0.72.0`）
   - `memory/durable_state.go:56-74`（8 MiB 单体快照）、`memory/recall.go:62,93,275-312`（`TurnMemory.Read` 未消费）、`memory/worker.go:420,973`（无 `KindObservation` 提取）
   - `core/durable/leasestore/store.go:440-450,473-482`（D4 进程内令牌未绑 `lockCtx`）、`core/taskspace/store.go:301-308`（D6 无超时 `WithoutCancel` 与回退 `load` 未检 `WriteKey`）
   - `builder/contextpolicy/recall.go:100-102,130`（缺 `UntrustedOutput: true` 与 `Principal` 隔离）、`tools/dispatcher.go:383-387`（空 `CallID` 退化非持久）、`core/budget/lineage.go:19-28`（无 `MaxToolCalls`）
   - `core/failure.go:45`（缺 v1 `UnmarshalJSON`）、`llm/providers/gemini.go:155,251,347`（裸 `io.ErrUnexpectedEOF`）、`llm/provider_error.go:34,37,89`（nil 解引用）、`interfaces/authority.go:240-248`（误判系统故障）、`interfaces/long_term_memory.go:26-61`（实验大接口在稳定包内）、`errors/error.go:89-99,257-263`（`MarkModelArgument` 原地修改）、`core/session/durable.go:17-20`（无压缩快照膨胀）、`core/session/file.go:401-425`（删会话漏删命名锁文件）
6. **设计预期**：生态仓库与内核主仓同步可构建；长期记忆可横向扩展并完整兑现设计模型；所有稳定包与持久边界无静默退化与隐式陷阱。
7. **实际实现**：上述多处存在跨仓版本断裂、容量上限、半成品特性或局部健壮性瑕疵。
8. **根因分析**：v0.73–v0.80 高速收敛期间优先加固内核主仓，生态仓升级滞后；部分新特性（`LineageLimits`、`TurnMemory.Read`、`RecallTool`、`FailureArtifact`）缺少边缘防御测试。
9. **影响范围**：从 `v0.72` 升级到 `v0.80+` 的多仓用户、大规模长期记忆用户、以及外部非 Go 1.27 / v1 JSON 调用方。
10. **复现条件或验证方法**：用 `go.work` 联合编译 `goagent v0.80.0` + 本地 `goagent-contrib/durable/pgstore` 立即出现 `RenewLeases` 签名编译失败；其余项均可按上述代码行号构造单测复现。
11. **推荐解决方向**：建立四仓联动 CI 与发布矩阵；按第 12 节分阶段路线图逐一闭环。
12. **是否需要破坏性 API 变更**：**部分需要**（如 `interfaces.LongTermMemory` 移出稳定包或定型、空 `CallID` 在持久上下文下的显式拒绝策略，应在 v1.0.0 前完成）。

---

### 10.3 问题性质四分类总表

| 分类 | 具体条目 |
| --- | --- |
| **一、已经确认的问题**（100% 源码实证） | `ISSUE-01`（`middleware.Wrap`/`Caching` 治理绕过）、`ISSUE-02`（`session.DurableStore` 租约失效与无限续租）、`ISSUE-03`（`budget` 跨锁池覆盖）、`ISSUE-04`（父子 `DurableGraph` `ApprovalNodes` 断链）、`ISSUE-05`（子 Agent 重放丢污点 + 图节点丢污点）、`ISSUE-06`（`RevokeGrants` 不级联 + TOCTOU）、`ISSUE-07`（`ErrDeadlineReached` & `HandoffTools` 吞 `PermissionDenied`）、`ISSUE-08`（0-tool 能力与治理锁死）、`ISSUE-09`（Observability 孤岛/4 处断链/RunID 污染）、`ISSUE-10`（复用污点污染/`TrustedSources` 漏克隆/`plugin.Compose` 冲突）、`ISSUE-11`（`AuthorizeExposure` 跳过包装/`WithPanicHook` 失明/`httpclient` 竞态）、`D2/D4/D5/D6/S1/S2`、`RecallTool` 污点/隔离缺口、`GeminiProvider` EOF 包装、`FailureArtifact` 缺 v1 `UnmarshalJSON`、`AuthorityBindingError` 误分类、`MarkModelArgument` 原地修改、文档漂移清单 |
| **二、高风险疑点**（需架构决策或压测确认） | (1) `MetadataOverride` 整项覆写易导致宿主误清 `UntrustedOutput` 的人为配置风险；(2) `leasestore.Store` 下长耗时不可中断工具/LLM 超过 `LeaseTTL` 后的外部副作用并发窗口（Go 无法抢占不响应 `ctx` 的协程）；(3) `core/durable/migrate` 及 `session/schema` 拒绝旧日志在生产灰度滚动升级期间的兼容性与双写窗口；(4) `builder.Handle.run` `Followup` 队列无显式轮次上限导致的消息风暴风险 |
| **三、需要进一步验证的问题**（本次只读环境未覆盖） | (1) `goagent-contrib` / `goagent-harness` / `goagent-examples` 远端最新提交（`6ceba250`/`35f83833`/`12993b34`）是否已适配部分 v0.73–v0.80 变更；(2) `pgstore`/`gormstore`/`redis`/`pgvector` 在真实多节点数据库故障切换（failover）与网络分区下的 fencing 表现；(3) `scripts/check_api_compat.sh` 完整 `apidiff` 报告（本次因 `sum.golang.org` 网络 EOF 未拉到 `apidiff` 二进制）；(4) 高并发下 `session.DurableStore` 千万级事件日志回放与 `memory` 接近 8 MiB 上限时的内存/GC 性能表现 |
| **四、未来演进建议**（当前合理但存在扩展风险） | (1) `memory/` 抽离行级/图存储适配层突破 8 MiB 单快照天花板；(2) 将 `memory/`、`management/`、`media/image` 从主仓或稳定面进一步清晰解耦（独立模块或明确孵化仓）；(3) `workflow.Graph` 支持受控动态 fan-out（Map-Reduce）与流式并行透传；(4) 在 `goagent-harness` 补齐 `ProjectWorkspace` + `TaskWorkspace`（含 `git worktree` 并行隔离与 `core/taskspace` 接入）；(5) 评估 `codec` 顶层包与 `mapstructure/v2` 去冗余 |

---

## 11. 目标架构建议

**核心原则：不推倒重来，保留 GoAgent 极佳的 8 层依赖边界、声明式 `Spec`、统一 `Dispatcher`/`Pipeline`、fail-closed `core/durable` 与 `goagent-harness` 安全沙箱底座，聚焦“闭合治理绕过、统一执行/恢复语义、贯通双轴正交、补齐双层 Workspace 与可观测性”。**

```mermaid
flowchart TB
    subgraph Host["Host Application & Infrastructure (External)"]
        Ingress["HTTP / gRPC / MCP / A2A Gateway\n(W3C TraceContext Extract/Inject)"]
        ExtStore["Postgres / MySQL / Redis / Qdrant / ObjectStore"]
        RemoteBox["K8s / Firecracker / OpenSandbox Cluster"]
    end

    subgraph Harness["goagent-harness (Engineering Assembly & Dynamic Orchestration)"]
        ProjWS["ProjectWorkspace\n(Multi-Repo, Shared Read-Only Context, Resource Locks)"]
        TaskWS["TaskWorkspace\n(git worktree + Sandbox + coding.Workspace + core/taskspace Binding)"]
        PlanLoop["planning (Durable Dynamic DAG + Bounded Replan)"]
        Presets["preset + permissions + sandbox + background + effects"]
    end

    subgraph Kernel["goagent (v1.0.0 Execution Kernel - Lean & Stable)"]
        Scope["execution.Scope\n(RunID, SessionID, Principal, Authority, Trace, Root Budget, RunTaint)"]
        Runtime["builder.ConfigurableAgent\n(Unified Event Pipeline: 0-tool & N-tool Parity, Per-Run State)"]
        Topology["workflow.Graph / DurableGraph\n(Unified Child Approval/Interrupt Protocol, Streaming Parallel)"]
        ToolGov["tools.Dispatcher + Pipeline\n(In-Dispatcher Caching, Prefix Grant Revocation, Mandatory CallID in Durable)"]
        Durable["core/durable + leasestore + core/session\n(Unified Lease-Bound lockCtx, Atomic Budget+Pool Fencing, SpanLink)"]
        Obs["core/observe + OTel Bridge\n(Full Event Attrs, SpanLink, Unified PanicHook, Metrics Adapter)"]
        TS["core/taskspace (Structured Durable Task State + View Narrowing)"]
    end

    subgraph Ecosystem["goagent-contrib & Incubating Modules"]
        Adapters["pgstore / gormstore / redis / retrieval / document / acp"]
        Incubating["memory (Pluggable Storage Backend) | management | multiagent"]
    end

    Ingress --> Scope
    Harness --> Scope
    ProjWS --> TaskWS
    TaskWS --> TS
    TaskWS --> RemoteBox
    PlanLoop --> Topology
    Presets --> Runtime
    Scope --> Runtime
    Scope --> Topology
    Runtime --> ToolGov
    Topology --> ToolGov
    Runtime --> Durable
    Topology --> Durable
    ToolGov --> Durable
    Scope --> Obs
    Durable --> Adapters
    Adapters --> ExtStore
    Incubating --> Kernel
```

关键目标调整点：
1. **治理内聚到不可绕过的单一事实源**：将缓存迁入 `Dispatcher` 内部治理链；`TransparentWrapper` 仅授予不可短路的纯观测包装；`HandoffTools`/`workflow`/`NewRunnableToolFactory` 共享一致的污点传播、授权硬拒绝与前缀级联撤销契约。
2. **执行管道收敛**：消除 `builder` 内部 0-tool 与 N-tool 的能力割裂，使感知/压缩/钩子/治理真正与工具数量正交。
3. **租约与预算一致性闭环**：把 lease-bound `lockCtx` 覆盖到 `core/session.Store.Lock`、`leasestore.SessionStore` 与 `management.Worker`；原子化或单调化 `budget.Controller` + `budget.Pool` 结算；闭合父子 `DurableGraph` 的 `ApprovalNodes` 协议。
4. **端到端可观测性贯通**：建立 W3C `TraceContext` + 持久 `SpanLink` 贯通协议，将 `WithPanicHook` 通知机制下沉到 L0/L1 消除 20+ 盲区。
5. **双层 Workspace 分层落地**：内核守住 `core/taskspace` + `harness/env` 最小原语，由 `goagent-harness` 组装 `ProjectWorkspace` + `TaskWorkspace`（git worktree + 沙箱 + 结构化状态 + 持久任务生命周期）。

---

## 12. 分阶段改进路线图

### Phase 1：基础架构与正确性（v1.0.0 强阻塞项 / P0 + 核心 P1）
- **目标**：消除全部 P0 安全绕过与 P0/P1 分布式执行正确性缺陷。
- **需要解决的问题**：`ISSUE-01`（`middleware.Wrap`/`Caching` 治理绕过）、`ISSUE-02`（`session.DurableStore` 租约失效与续租泄漏）、`ISSUE-03`（`budget` 跨锁池覆盖）、`ISSUE-04`（父子 `DurableGraph` `ApprovalNodes` 断链）、`ISSUE-06`（`RevokeGrants` 级联与 TOCTOU）、`ISSUE-07`（`ErrDeadlineReached` & `HandoffTools` 吞 `PermissionDenied`）、`ISSUE-11`（`AuthorizeExposure` 解包 & `WithPanicHook` 下沉 & `httpclient` 竞态）。
- **涉及模块**：`tools/middleware`、`tools`、`internal/execscope`、`core/session`、`core/durable/leasestore`、`core/budget`、`workflow`、`multiagent`、`errors`、`core`、`utils/httpclient`。
- **设计调整**：移除 `WrappedTool` 泛化 `TransparentWrapper` 并把缓存移入 `Dispatcher` 治理链内；`session.Store.Lock` 返回 `lockCtx` 且 `leasestore.renew` 优先驱逐 `lost` 租约；`budget` 同库 `SaveAll` 或单调版本结算；`workflow.interruptPoints` 识别 `ChildContinuation.ApprovalKey`；`grantMatchesFilter` 改为前缀匹配且 `Load` 进锁；`ErrDeadlineReached` 入 `IsBudgetStop`。
- **兼容性影响**：**含 Clean Break 变更**（`core/session.Store.Lock` 签名变更；`tools/middleware.Caching` 装配方式调整），必须集中在 v1.0.0 冻结前完成。
- **实施顺序**：`ISSUE-01` → `ISSUE-02` → `ISSUE-03` → `ISSUE-04` → `ISSUE-06/07` → `ISSUE-11`。
- **验收标准 & 测试要求**：新增回归测试验证“缓存命中仍受 `AuthorityScope`/污点/预算/观测约束”、“`session.DurableStore` 失锁立即取消 `ctx` 且停止续租”、“僵尸预算实例无法回退共享池”、“父图对子图 `ApprovalNodes` 正确暂停与恢复”、“父级 `RevokeGrants` 级联清理孙级授权”、“工具/工作流 panic 触发 `WithPanicHook`”。全仓 `go test -race ./...` + `verify_imports.sh` + `apicheck` 全绿。

### Phase 2：认知能力与拓扑解耦
- **目标**：真正兑现“认知能力 × 执行拓扑”双轴正交，消除多入口污点与装配割裂。
- **需要解决的问题**：`ISSUE-08`（0-tool 能力与 `NewGovernedSpec` 锁死）、`ISSUE-05`（子 Agent 重放丢污点 + 图节点跨步丢污点）、`ISSUE-10`（复用污点污染、`TrustedSources` 漏克隆、`plugin.Compose` 冲突）、`multiagent` 耦合 `*builder.AgentOutput` 与 `Loop` `Fallback` 步数陷阱。
- **涉及模块**：`builder`、`execution`、`plugin`、`workflow`、`multiagent`、`tools`、`core/state`。
- **设计调整**：统一 `builder` 0-tool 与 N-tool 单轮事件管线；允许 `NewGovernedSpec` 支持无工具受控 Agent；子 Agent `ToolOutput.Labels` 持久化污点来源；提供跨 `workflow.Graph` 节点的污点传播契约；非 `SessionState` 按次派生 `UnifiedState`；修复 `plugin.Compose` 与 `Spec.Dispatcher` 及 `validateHooks()` 协同。
- **兼容性影响**：低（主要为放宽约束与内部状态修复；若调整 `multiagent.AgentFactory` 泛型签名则仅影响实验包 `multiagent`）。
- **验收标准 & 测试要求**：0-tool Agent 通过 `Compaction` + `PromptSections` + `NewGovernedSpec` 端到端测试；`HandoffTools` 崩溃重放后父 Agent 仍对写工具触发污点审批；`Sequential`/`ParallelStep` 跨节点污点传播测试通过；`plugin.Compose` + `NewGovernedSpec` 组合测试通过。

### Phase 3：Durable Execution、治理与可观测性增强
- **目标**：补齐分布式全路径 fencing、预算细粒度治理与 8 跳全链路可观测性。
- **需要解决的问题**：`ISSUE-09`（Observability 孤岛/4 处断链/RunID 污染）、`D2/D4/D5/D6`（全路径 `JoinLeaseLost`、`lockCtx` 绑定令牌、`taskspace`/`memory` 有界 `WithoutCancel` 超时）、`LineageLimits.MaxToolCalls`、持久上下文空 `CallID` 拒绝、`RecallTool` 污点与 `Principal` 隔离、`GeminiProvider` EOF 包装、`FailureArtifact` v1 `UnmarshalJSON`。
- **涉及模块**：`core/durable/leasestore`、`core/taskspace`、`core/budget`、`core/observe`、`observability`、`workflow`、`management`、`mcp/remote`、`a2a/remote`、`builder/contextpolicy`、`llm/providers`、`core`。
- **设计调整**：`leasestore` 将 `*hold` 存入 `lockCtx`；补齐所有写路径 `JoinLeaseLost` 与提交超时；为 `management`/MCP/A2A 接入 W3C `TraceContext` 与持久 `SpanLink`；修复 `workflow/durable.go:188` `RunID` 覆写；将 `observability/` 指标通过 `core/observe.Observer` 适配接通内核或清理死代码；为 `core.FailureArtifact` 补齐 `UnmarshalJSON([]byte)`。
- **兼容性影响**：低至中（若在持久上下文中禁止空 `CallID` 属于显式 fail-closed 行为变更）。
- **验收标准 & 测试要求**：端到端 OTel 集成测试验证“HTTP → management Worker → Agent → Nested DurableGraph → Child Agent → MCP/A2A → Pause/Resume（SpanLink）”全链路 `TraceID`/`RunID` 一致；`core/taskspace` 模拟后端挂起在超时内返回并验 `WriteKey`。

### Phase 4：Memory 与 Context 演进
- **目标**：解决长期记忆容量天花板、补齐未完特性并理顺外部记忆生态接口。
- **需要解决的问题**：`memory/` 8 MiB 单体快照限制、`TurnMemory.Read` 多命名空间读、`KindObservation` 自动提取、`interfaces.LongTermMemory` 稳定包定位争议、`core/session` 持久快照日志膨胀与锁文件清理（`S1`/`S2`）。
- **涉及模块**：`memory`、`interfaces`、`core/session`、`builder/contextpolicy`、`goagent-contrib/memory/*`。
- **设计调整**：评估在 v1.0.0 前将 `interfaces.LongTermMemory` 移出稳定包或拆分为最小稳定核心（`Recall`/`Retain`）+ 可选扩展接口（`Erasable`/`DurableReplay`）；在 `memory/` 内引入行级/图记录存储抽象层（解耦 8 MiB 单快照）；实现 `TurnMemory.Read` 多命名空间聚合召回；补齐 `session.DurableStore` 已完成快照定期裁剪（compaction）与 `FileStore.Delete` 命名锁清理。
- **兼容性影响**：中（若调整 `interfaces.LongTermMemory`，必须在 v1.0.0 之前落地）。
- **验收标准 & 测试要求**：10 万级记忆条目压测不触发 8 MiB 上限；跨 `org` + `user` 双命名空间召回与 `Forget` 级联擦除集成测试通过；长会话 1,000 轮持久运行日志体积受控。

### Phase 5：Harness、Workspace 与多仓生态协同
- **目标**：拉齐四仓版本至 `v0.80+`/`v1.0.0`，落地双层 Workspace 与完整软件工程交付闭环。
- **需要解决的问题**：三仓 `v0.72.0` 滞后断档、`pgstore`/`gormstore` 适配 `v0.80.0` `RenewLeases` 与 `session.Store.Lock`、`goagent-harness` 接入 `core/taskspace`、缺失 `ProjectWorkspace` + `TaskWorkspace`（含 `git worktree` 并行隔离）与端到端工程交付流水线。
- **涉及模块**：`goagent-contrib`、`goagent-harness`、`goagent-examples`、`goagent`（CI 联动）。
- **设计调整**：建立四仓联动 `go.work` 每日/发版冒烟矩阵；升级 `pgstore`/`gormstore` 实现新租约接口并跑通分布式 Postgres/MySQL 一致性测试；在 `goagent-harness` 落地 `ProjectWorkspace`（多仓映射、只读共享上下文、跨任务资源锁）与 `TaskWorkspace`（绑定 `core/taskspace` + `git worktree` 隔离 + `coding.Workspace` + `durable.ExecutionKey` 清理），把 `todo_write`/`exit_plan_mode` 切至 `core/taskspace`；提供标准工程交付 Preset（需求澄清 → 规划 → 多角色开发/审查 → 测试修复 → `effects` 安全发布）。
- **兼容性影响**：下游三仓随 `goagent v1.0.0` 同步发布匹配版本，从此进入 v1 兼容承诺期。
- **验收标准 & 测试要求**：四仓使用同一 `goagent` 版本全量通过 `go test -race ./...`；`goagent-contrib` 通过 Postgres/MySQL/Redis/Qdrant 真实容器分布式套件；`goagent-harness` 通过“同项目双任务并行 `git worktree` 修改 + 中断恢复 + 审查回退 + 发布审批”端到端集成测试。

### 跨仓库工作归属矩阵

| 归属方 | 负责的改造工作 |
| --- | --- |
| **`goagent`（Kernel）** | Phase 1 全部核心修复（`Dispatcher` 缓存内聚、`session.Store.Lock` 租约取消、`budget` 池 fencing、`workflow` 子图审批、前缀撤销、`IsBudgetStop`、`WithPanicHook` 下沉）；Phase 2 0-tool 管线统一、跨节点污点、`plugin.Compose` 修复；Phase 3 `leasestore` 令牌绑定、`core/observe` 补全与 W3C/SpanLink、持久 `CallID` 门禁；Phase 4 `interfaces.LongTermMemory` 定型与 `session` 裁剪；`media/image` 与 `management`/`memory` 毕业或外迁决策 |
| **`goagent-contrib`** | `durable/pgstore`、`durable/gormstore` 升级适配 `RenewLeases` `(lost, error)` 与 `session.Store.Lock` `lockCtx`；`management` pgx 适配；未来 `memory` 行级/图数据库后端实现；全部 18 子模块跟进 `goagent` 版本 |
| **`goagent-harness`** | 升级至 `goagent v0.80+`/`v1.0.0`；接入 `core/taskspace` 持久化 `todos` 与获批计划；构建 `ProjectWorkspace` + `TaskWorkspace`（`git worktree` 并行隔离、资源锁、与 `background`/`planning` 生命周期绑定）；补齐软件工程交付闭环 Preset；修复 README 过时依赖声明 |
| **`goagent-examples`** | 升级全部 4 模块至最新 `goagent`；新增“0-tool 治理 Agent”、“多任务并行 Workspace 工程交付”、“端到端 OTel + 持久恢复 SpanLink”参考案例 |
| **外部基础设施 / 宿主服务** | 数据库高可用同步复制与主备切换隔离（fencing 依赖）；远端容器/VM 沙箱调度集群（K8s/Firecracker/OpenSandbox）；OTel Collector / Prometheus / Jaeger 后端；分布式对象存储与租户级数据留存/合规清理调度 |

---

## 13. 测试与验证结果

所有验证均在只读模式下于 `/Users/costalong/code/go/src/github.com/kart/goagent`（`master` @ `1d4c0d17`，`go1.27.5 darwin/arm64`）真实执行：

| 检查项 | 执行命令 | 结果 | 耗时 / 关键输出 |
| --- | --- | --- | --- |
| **8 层导入与边界检查** | `bash scripts/verify_imports.sh` | **PASS** (exit 0) | `imports: 0 findings` |
| **规则检查器自测** | `go test ./scripts/apicheck/` | **PASS** (exit 0) | `ok github.com/kart-io/goagent/scripts/apicheck 0.525s` |
| **静态分析** | `go vet ./...` | **PASS** (exit 0) | 无告警输出（19.0s） |
| **全仓竞态测试** | `go test -race -count=1 ./...` | **PASS** (exit 0) | **全部 80+ 含测试包 100% 通过，零数据竞争**（总计 `5m31s`；最耗时包：`memory` 277.2s、`builder/contextpolicy` 102.0s、`scripts/compatcheck` 85.9s、`management` 80.6s、`skills` 68.0s、`builder` 54.1s、`multiagent` 49.0s、`core/durable` 40.4s、`workflow` 35.7s） |
| **传递暴露离线校验** | `(cd scripts/exposurecheck && GOWORK=off go run . -head "$PWD" -base "$PWD" -stable "$PWD/scripts/stable-packages.txt" -registry "$PWD/scripts/api-exposure.txt")` | **PASS** (exit 0) | 无违规输出（登记表与 HEAD 一致） |
| **API 兼容基线对比** | `bash scripts/check_api_compat.sh` | **ENV BLOCKED** (exit 1) | 尝试拉取 `golang.org/x/exp/cmd/apidiff` 时遭遇网络校验失败：`Get "https://sum.golang.org/lookup/golang.org/x/exp@v0.0.0-20261221221335-b60be12c2001": EOF`（未伪造结果） |

---

## 14. 尚未验证的风险

为保证审计诚实度，明确列出本次因只读约束或环境边界**未能直接实测**的项目：

1. **生态三仓远端最新提交未拉取验证**：本地只读检测到 `goagent-contrib`（远端 `6ceba250` vs 本地 `6d042168`）、`goagent-harness`（远端 `35f83833` vs 本地 `d310ae21`）、`goagent-examples`（远端 `12993b34` vs 本地 `c75de958`）存在远端新提交；本报告对三仓的源码结论仅严格代表本地快照，远端是否已跟进 `v0.73–v0.80` 变更须在拉取后复核。
2. **`apidiff` 跨版本自动比对**：因 `sum.golang.org` 网络 EOF 未能下载 `golang.org/x/exp/cmd/apidiff`，无法运行 `check_api_compat.sh` 对 `v0.79.2..v0.80.0` 的全量符号 diff（但离线 `exposurecheck` 与 `scripts/compatcheck` 单测均已通过）。
3. **真实多实例外部存储故障切换测试**：未启动 Docker Postgres / MySQL / Redis / Qdrant 容器执行 `goagent-contrib` 的 `test-pgstore.sh`、`test-gormstore.sh`、`test-redis.sh`、`test-distributed.sh`，真实主备切换与网络分区下的时钟漂移及租约抖动尚待压测验证。
4. **跨平台沙箱内核能力**：`goagent-harness/sandbox` 的 Linux Bubblewrap / Landlock / seccomp 及 Windows（尚未实现）未在目标 OS 实机验证。
5. **真实模型提供商流式与故障注入测试**：本次测试基于离线 `ScriptedClient`/合同测试，未对 OpenAI / Anthropic / Gemini / DeepSeek 真实公网 API 做高并发弱网流中断与工具参数畸形压测。

---

## 15. 最终架构成熟度评价与核心评审问答

### 15.1 十一个关键问题明确回答

1. **GoAgent 当前是否真正具备成熟 Agent Execution Kernel 的架构基础？**
   - **具备坚实的架构基础，但尚未达到“无瑕疵生产就绪”的 v1.0.0 门槛。** 它的 8 层导入纪律、宿主资源所有权模型、`core/durable` fail-closed 语义、`tools.Dispatcher`/`Pipeline` 主干、`core/budget` 根预算与确定性测试套件已经是行业一线水准；但仍需闭合 `ISSUE-01`–`ISSUE-07` 的治理与分布式租约漏洞，才真正配得上“成熟执行内核”。
2. **当前架构最大的问题是什么？**
   - **治理与一致性防线的“局部强、接缝漏”**：内核在单点模块上设计极深，但在模块接缝处出现致命漏口——`middleware.Wrap` 接缝击穿 `Dispatcher` 治理（P0）、`session.DurableStore` 接缝击穿 `leasestore` 租约取消（P0）、`budget.Controller↔Pool` 接缝击穿 fencing（P1）、父子 `DurableGraph` 接缝击穿 `ApprovalNodes`（P1）、跨图节点与重放接缝击穿污点传播（P1）、四仓版本接缝出现 8 个次版本断档（P1）。
3. **认知能力与执行拓扑是否真正实现正交？**
   - **部分实现，尚未真正正交。** `workflow`（L4）与 `builder`（L5）之间在编译期确实实现了干净分层；但 `builder` 内部“0-tool vs N-tool”双路径硬锁死了感知/压缩/反思/受控装配，且治理轴（污点、默认隔离）在 `HandoffTools` 与 `workflow`/`multiagent` 图拓扑间发生明显漂移。
4. **Workflow 和 MultiAgent 是否存在重复或边界不清？**
   - **没有执行引擎重复，但存在治理与协作边界漂移。** `multiagent` 的图模式全部薄封装并降维到 `workflow.Graph`，非常克制；问题在于 `HandoffTools`（工具嵌套）与图模式在隔离默认行为、错误传播（吞 `KindPermissionDenied`）与污点回传上分裂成两套治理契约，且 `multiagent` 耦合了 `*builder.AgentOutput`。
5. **Governance 是否真正覆盖所有执行入口？**
   - **否。** 存在四处实证缺口：(1) `middleware.Wrap` + `Caching` 绕过全套 `Dispatcher`；(2) `workflow.Graph` 原生节点可绕过 `Dispatcher`/预算且无跨节点污点；(3) `HandoffTools` 吞没子级 `KindPermissionDenied` 且持久重放丢失子污点；(4) `execution.NewGovernedSpec` 拒收 0-tool Agent，`Pipeline.RevokeGrants` 不级联子委派。
6. **Durable Execution 是否能够应对多实例、崩溃恢复和租约竞争？**
   - **在纯 `leasestore.Store` 单快照路径下已接近成熟，但在 `session.DurableStore`（含 `management.Worker`）与共享 `budget.Pool` 场景下存在明确缺陷。** `ISSUE-02`（`session.DurableStore` 租约取消失效与无限续租）和 `ISSUE-03`（`budget` 跨锁池覆写）在多实例租约竞争下会直接破坏一致性；叠加 `ISSUE-04`（父子图 `ApprovalNodes` 断链），必须在多实例上线前修复。
7. **Memory 的抽象是否足够支撑长期演进？**
   - **认知模型设计优秀（双时态图谱+派生级联+遗忘擦除+回滚），但存储层与外部接口抽象不足以支撑超大规模或异构后端长期演进。** 8 MiB 单体快照天花板制约横向扩展，`interfaces.LongTermMemory` 过深耦合 GoAgent 内部会话序号与重放细节且错放于稳定包 `interfaces` 中，同时 `TurnMemory.Read` 与 `KindObservation` 仍未闭环。
8. **Harness 是否具备动态任务规划与执行能力？**
   - **具备。** `goagent-harness/planning` 用“外层固定 `DurableGraph` + 内层受校验可变 DAG State + 固定并发槽 + 有界重规划”实现了安全、可恢复的动态任务拆解、依赖执行、审查回退与动态调整计划，且正确避免了污染 Kernel。主要限制是 8 MiB 状态上限与固定并发槽数。
9. **Project Workspace + Task Workspace 是否需要由 Harness 提供？**
   - **是，应采用“内核提供最小持久原语，Harness 提供双层 Workspace 装配，外部服务提供远端算力”的分层架构。** `goagent` 只应保留 `core/taskspace`（结构化任务状态与 `View` 窄化）和 `harness/env`（最小 FS/Exec 接口）；`ProjectWorkspace`（多仓、规范、只读共享上下文、跨任务资源锁）与 `TaskWorkspace`（`git worktree` 文件隔离 + 沙箱 + `core/taskspace` + durable 生命周期绑定）必须由 `goagent-harness` 负责，绝不应把完整工作区管理系统塞进 Kernel。
10. **哪些设计值得保留，哪些必须调整，哪些不应该继续扩展？**
    - **坚决保留**：8 层 `apicheck` 静态守卫、宿主拥有资源原则、Clean Break + `exposurecheck`、fail-closed `durable.Do` + `ReconcilableTool`、v0.80.0 宿主确认 `MetadataOverride` 方向、`workflow.Graph` 静态类型化内核、`goagent-harness` 分层信任 `preset` + 不降级 `sandbox` + 单次提权 `permissions` + `effects` Outbox。
    - **必须调整**：`middleware.Wrap` 透明包装与缓存位置、`session.Store.Lock` 租约取消与 `leasestore.renew`、`budget` 跨锁结算、`workflow` 子图 `ApprovalNodes` 暂停协议、0-tool 与 N-tool 执行管线统一、跨节点与重放污点传播、`RevokeGrants` 前缀级联、`WithPanicHook` 通知层级、端到端 W3C Trace + SpanLink。
    - **不应该继续在内核扩展**：不要继续往 `goagent` 主仓塞入业务模态包（如 `media/image`）或更多内置应用工具；不要把动态任务调度/多仓工作区塞进 `workflow`；不要继续扩大 `builder.Spec` 的 59+ 配置面（应通过组合原语与 Harness Preset 吸收产品复杂度）；不要把高变动的 `memory`/`management` 强行拉入 v1 稳定承诺。
11. **如果以 v1.0.0 为目标，最应该优先解决的 5 个问题是什么？**
    1. **修复 `ISSUE-01`**：终结 `middleware.Wrap` 伪造 `TransparentWrapper` 与 `Caching` 绕过 `Dispatcher` 治理的 P0 漏洞（连带修复 `AuthorizeExposure`）。
    2. **修复 `ISSUE-02`**：在 v1.0.0 锁定稳定签名之前升级 `core/session.Store.Lock` 支持租约取消 `lockCtx`，并修复 `leasestore.Store.renew()` 对丢失会话租约的驱逐漏洞。
    3. **修复 `ISSUE-03` & `ISSUE-04`**：闭合 `core/budget` 运行账本与共享池跨锁 fencing 漏洞，以及父子 `DurableGraph` 的 `ApprovalNodes` 暂停恢复协议漏洞。
    4. **修复 `ISSUE-05` & `ISSUE-06` & `ISSUE-07`**：补全子 Agent 重放污点保留、跨图节点污点传播、`Pipeline.RevokeGrants` 前缀级联与 TOCTOU、以及 `ErrDeadlineReached` / `HandoffTools` 错误传播一致性。
    5. **落地 `ISSUE-08` & `ISSUE-09` & 四仓版本对齐**：统一 0-tool 与 N-tool 能力/治理管线，贯通 W3C Trace + 持久 `SpanLink` 与 `WithPanicHook`，并定型 `interfaces.LongTermMemory` 稳定边界与完成四仓联动升级验证。

---

### 15.2 最终明确结论

1. **当前架构是否合理？**
   - **总体架构方向高度合理，但局部边界实现存在 P0/P1 级断裂，当前版本（`v0.80.0`）尚不可直接标记为 `v1.0.0`。**
2. **是否具备继续演进的基础？**
   - **完全具备，且工程底座处于同类 Go Agent 框架的第一梯队。** 无需推倒重来，所有 P0/P1 问题均可在现有分层架构与核心契约内通过定向演进彻底修复。
3. **是否存在需要在 v1.0.0 前解决的结构性问题？**
   - **存在，且包含必须在 v1 冻结前落地的破坏性签名/契约决策**：(a) `core/session.Store.Lock` 增加 `lockCtx` 返回值以闭合分布式租约取消；(b) `tools/middleware.Caching` 与 `Dispatcher` 的治理内外边界重构；(c) `interfaces.LongTermMemory` 是否移出稳定包 `interfaces` 或拆分冻结；(d) 0-tool 管线与跨节点污点契约补全。
4. **是否需要调整 Kernel / Harness / Contrib 的职责边界？**
   - **宏观四仓划分原则（Kernel / Contrib / Harness / Examples）正确，不需要大拆大建，但需要做“微调收口”与“建立跨仓同步纪律”**：
     - 停止在 `goagent` 主仓新增应用/模态扩展（如 `media/image`），并为长期实验的 `memory/`、`management/` 设定清晰的毕业或独立模块路线；
     - 明确 `ProjectWorkspace` + `TaskWorkspace`（`git worktree` + 沙箱 + `core/taskspace` 绑定）归属 `goagent-harness`，内核仅保持 `core/taskspace` 与 `harness/env` 最小原语；
     - 立即建立四仓联动 CI 与同步发版机制，终止主仓与 `contrib`/`harness`/`examples` 之间长期脱节 8 个次版本的生态割裂状态。
