# GoAgent 代码设计与功能思维导读

本文档面向需要快速理解 **GoAgent (`github.com/kart-io/goagent`)** 架构设计、已实现功能与核心源码逻辑的开发者，提供从“全局分层 → 功能模块树 → 三条核心执行链路 → 源码阅读路线”的完整导览。

---

## 一、项目定位与核心设计哲学

GoAgent 是一个嵌入 Go 业务服务的 **生产级 Agent 执行内核**，把生产环境运行 Agent 必须解决的 **崩溃恢复、人工审批（HITL）、资源预算、工具治理、可观测性** 收敛到统一内核中。

### 4 条贯穿全仓的设计原则

1. **严格的 8 层单向导入边界**  
   非测试代码只允许高层导入同层或更低层的包，由 [scripts/apicheck/main.go](../../scripts/apicheck/main.go) 在 CI 中通过 AST 强制校验（完整规则见 [IMPORT_LAYERING.md](IMPORT_LAYERING.md)）。
2. **宿主拥有资源（Host Owns Resources）**  
   内核绝不隐式创建持久化文件或全局单例；`Store`、`Budget`、`Clock`、`Logger`、`Observer` 均由宿主通过 `execution.Scope` 创建、注入并负责生命周期关闭。
3. **单一执行源（Single Execution Path）**  
   - Agent 的 `Invoke` / `Stream` / `Batch` / `Pipe` 统一经 `AsRunnable()` → `ExecuteStream` 执行。
   - 所有工具调用（无论是 Agent 循环还是工作流节点）统一经 `tools.Dispatcher` → `tools.Pipeline` → `durable.Do` 执行。
4. **确定性与干净边界**  
   - 核心包（`core/`、`builder/`、`tools/`、`workflow/`、`cache/`）禁止裸调 `time.Now()`，统一经 `internal/execscope.Now(ctx)` 或注入 `Clock` 获取时间。
   - 除 `codec/` 外禁止直接导入标准库或第三方 JSON/YAML 库，统一使用 `codec/json` 与 `codec/yaml`。
   - 零兼容层（Clean Break）：废弃接口直接替换并全仓同步更新，不保留兼容转发层。

---

## 二、全局架构与 8 层依赖全景图

```mermaid
flowchart TD
    L7["L7 业务接入与测试<br/>management(HTTP/MCP/A2A) · testing · scripts · cmd · examples"]
    L6["L6 宿主装配与高层编排<br/>execution(Scope) · multiagent · plugin · evaluation"]
    L5["L5 Agent 内核与外部协议<br/>builder(ConfigurableAgent) · mcp/remote · a2a/remote · devtools"]
    L4["L4 能力执行与状态编排<br/>tools(Dispatcher/Pipeline) · workflow(Graph) · memory · observability"]
    L3["L3 执行抽象<br/>core(Runnable/StreamRunnable/Panic)"]
    L2["L2 核心基础设施<br/>llm(providers) · core/durable · core/session · core/budget · core/observe · core/middleware · store · revision · harness/env"]
    L1["L1 轻量工具与支撑<br/>internal/execscope · cache · parsers · skills · core/state · core/usage · utils · tools/toolargs"]
    L0["L0 零依赖基础契约<br/>constants · errors · interfaces · codec(json/yaml)"]

    L7 --> L6 --> L5 --> L4 --> L3 --> L2 --> L1 --> L0
```

> 详细包依赖关系另见 [ARCHITECTURE.md](ARCHITECTURE.md) 与 [COMPONENT_DIAGRAM.md](COMPONENT_DIAGRAM.md)。

---

## 三、功能思维导读（模块 → 职责 → 源码入口）

```text
GoAgent
├── 1. 宿主装配与能力组合（入口层）
│   ├── execution.Scope          ── 统一绑定 RunID/SessionID/Budget/Clock/Durable/Observer 到 ctx
│   │                               入口: execution/scope.go · execution/governed.go
│   └── plugin (Host/Compose)    ── 静态组合工具、提示词、循环钩子、中间件并确定性合成 builder.Spec
│                                   入口: plugin/plugin.go · plugin/host.go · plugin/install.go
│
├── 2. Agent 执行内核（原生工具循环）
│   ├── 声明式配置 Spec          ── 6 大语义分组: Identity / Loop / Model / Context / Hooks / Output
│   │                               入口: builder/spec.go · builder/builder.go
│   ├── 统一执行入口             ── ConfigurableAgent.AsRunnable() 统一 Invoke / Stream / Batch / Pipe
│   │                               入口: builder/runnable.go · builder/configurable_agent.go
│   ├── 原生工具循环 & 钩子      ── 流式模型回合 + 并发工具调用 + PreStep/Request/Error/Response/TurnStopping
│   │                               入口: builder/events.go · builder/loop_hooks.go · builder/durable_turn.go
│   ├── 交互式运行句柄 Handle    ── 后台运行，支持 Steer / Inject / Redirect / Followup / Interrupt / Wait
│   │                               入口: builder/handle.go
│   └── 上下文治理 ContextPolicy ── 对话压缩 Compaction + 超长工具结果卸载 Offload & 召回 Recall
│                                   入口: builder/contextpolicy/compaction.go · offload.go · recall.go
│
├── 3. 工具系统与执行治理
│   ├── 工具定义与注册           ── interfaces.Tool / tools.FunctionTool / Registry / 子 Agent 转工具
│   │                               入口: tools/function_tool.go · tools/binding.go
│   ├── 统一调度器 Dispatcher    ── Schema 校验 → 授权 → 准入 → 预算 → Durable 记录 → 结果处理
│   │                               入口: tools/dispatcher.go · tools/governance.go
│   ├── 治理管线 Pipeline        ── PreRule / 人工审批 Approver / Guard / Around / PostRule / SessionGrant
│   │                               入口: tools/pipeline.go · tools/policy/ · tools/spill/
│   └── 内置与外部协议工具       ── tools/{shell,http,compute,search,skill} · mcp/remote · a2a/remote
│
├── 4. 持久执行、会话日志与预算观测（核心底座）
│   ├── core/durable             ── 显式持久操作 Do / Await[T] 暂停等待 / 意图哈希校验 / FileStore / LeaseStore
│   │                               入口: core/durable/operation.go · run.go · resume.go · interrupt.go
│   ├── core/session             ── 追加写会话事件日志，DeriveMessages 推导历史，DurableStore 合一存储
│   │                               入口: core/session/event.go
│   ├── core/budget              ── 根预算控制器（模型次数/预留 Token/工具次数/子 Agent/截止时间）+ 归因账本
│   │                               入口: core/budget/controller.go · pool.go · attribution.go
│   └── core/observe             ── 只读执行事件总线 + observability (OpenTelemetry Trace/Metric)
│
├── 5. 类型化工作流图与多 Agent 编排
│   ├── workflow.Graph[T]        ── AddNode / AddRunnable / AddEdge / AddBranch / AddParallel 有界图
│   │                               入口: workflow/graph.go · execute.go · parallel.go
│   ├── workflow.DurableGraph[T] ── 节点级检查点、审批暂停（BeforeApprove/Await）、跨进程 Resume 恢复
│   │                               入口: workflow/durable.go · resume.go · interrupt.go
│   └── multiagent               ── 预置模式: Sequential / Loop / RouterSupervisor / ParallelStep /
│                                   结构化交接 HandoffPacket / 子代理隔离 / 对抗评审 AdversarialReview
│                                   入口: multiagent/sequential.go · router.go · handoff.go · adversarial.go
│
├── 6. 长期记忆与技能系统
│   ├── memory                   ── 长期记忆 CRUD、时序图谱、Bigram 召回索引、派生级联、后台预算与擦除
│   │                               入口: memory/memory.go · graph.go · recall.go · derivation.go
│   └── skills                   ── 零外部依赖的本地技能目录解析与受限资源读取（配合 tools/skill）
│
├── 7. 模型适配层（LLM）
│   └── llm & llm/providers      ── 统一 Client / ToolStreamClient 接口；原生支持 OpenAI/DeepSeek/
│                                   Gemini/Anthropic 及 Kimi/SiliconFlow/Ollama/MiniMax 预设
│
└── 8. 服务化管理与协议暴露
    └── management               ── Agent 注册/不可变版本归档(revision)/Session/Task/审批/观测，
                                    统一暴露为 HTTP API、MCP Server、A2A Handler
                                    入口: management/agent.go · httpapi/handler.go · mcpserver/server.go · a2a/handler.go
```

---

## 四、三条核心执行链路（代码逻辑导读）

掌握以下 3 条主链路，即可贯通 GoAgent 的核心运行时逻辑。

### 链路 A：单次 Agent 请求与原生工具循环

**核心文件**：[builder/spec.go](../../builder/spec.go) → [builder/builder.go](../../builder/builder.go) → [builder/runnable.go](../../builder/runnable.go) → [builder/events.go](../../builder/events.go) → [builder/durable_turn.go](../../builder/durable_turn.go)

```mermaid
sequenceDiagram
    participant Host as 宿主 (execution.Scope)
    participant Agent as ConfigurableAgent
    participant Hooks as Loop Hooks / ContextPolicy
    participant LLM as ToolStreamClient
    participant Disp as tools.Dispatcher
    participant Durable as core/durable & session

    Host->>Agent: Build(ctx, Spec) 一次性校验全部配置
    Host->>Agent: AsRunnable().Invoke / Stream(ctx, input)
    Agent->>Agent: ExecuteStream() 启动事件生产者
    loop 每轮工具循环 (<= Loop.MaxIterations)
        Agent->>Hooks: PreStep (Compaction 压缩 / Offload 卸载) + ToolFilters
        Agent->>Hooks: RequestHooks (改写请求)
        Agent->>Durable: readJournaledTurn (key: model/turn/N, 校验 TurnIntent 指纹)
        alt 未命中回放
            Durable->>LLM: CompleteToolsStream(req, tools)
            LLM-->>Agent: 流式输出 text / tool_call / usage
            Note over Agent,Hooks: 失败时触发 RequestErrorHooks (如 RetryTransient / CompactionRecover)
        end
        Agent->>Hooks: ResponseHooks
        alt 模型返回 ToolCalls
            Agent->>Disp: 并发或串行调用 invokeToolCall
            Disp-->>Agent: tool 结果消息 (追加到对话)
        else 模型直接回答
            Agent->>Hooks: TurnStopping 钩子 (可决定继续或结束)
            Agent-->>Host: 输出最终 AgentOutput (done 事件)
        end
    end
```

**关键实现要点**：
- **声明式装配**：`builder.Spec` 将配置分组为 `Identity`、`Loop`、`Model`、`Context`、`Hooks`、`Output` 六个子结构体；`builder.Build()` 在构建阶段一次性收集并返回全部配置错误（见 [builder/spec.go](../../builder/spec.go) 与 [builder/builder.go](../../builder/builder.go)）。
- **流式与同步合一**：`AsRunnable()` 将 `ExecuteStream` 包装为 `*core.StreamRunnable[any, *AgentOutput]`，并在消费端提前取消时负责取消并 join 生产者，确保证据落盘与资源清理完成（见 [builder/runnable.go](../../builder/runnable.go)）。
- **持久回合指纹**：在持久模式下，每轮模型调用通过 `computeTurnFingerprint` 计算 `TurnIntent` 摘要（见 [builder/durable_turn.go](../../builder/durable_turn.go)），重启回放时校验工具集与配置意图是否一致，防止静默漂移。

---

### 链路 B：统一工具治理与审批暂停

**核心文件**：[tools/dispatcher.go](../../tools/dispatcher.go) → [tools/pipeline.go](../../tools/pipeline.go) → [core/durable/operation.go](../../core/durable/operation.go)

```mermaid
flowchart LR
    Call["Dispatcher.Invoke(ctx, ToolRequest)"] --> Prep["1. 输入准备与 Schema 校验<br/>prepareCallInput / validateAndBindInputs"]
    Prep --> Admit["2. 准入与预算扣减<br/>admitCall / acquireExecutionResources"]
    Admit --> Pre["3. Pipeline PreRule<br/>参数改写 / 替换 / 拒绝"]
    Pre --> Approve["4. Approver 审批检查<br/>命中 SessionGrant 或触发 durable.Await 暂停"]
    Approve --> Exec["5. Guard / Around + durable.Do<br/>以 tool/<CallID> 持久执行或回放"]
    Exec --> Post["6. PostRule & OnResult<br/>脱敏 / 超长落盘 (tools/spill) / 证据记录"]
```

**关键实现要点**：
- **参数错误回流模型**：开启 `DispatchConfig.ReturnArgumentErrors` 时，JSON Schema 校验失败不会直接中止整个 Agent，而是作为结构化工具结果返回模型让其自纠。
- **审批是一等暂停**：需要人工审批时，在持久上下文中可触发 `durable.Await` 返回 `*durable.WaitError` 挂起执行；批准后可生成 `SessionGrant` 在当前会话/作用域内免重复审批。
- **幂等回放**：所有副作用工具通过 `durable.Do` 记录结果，进程崩溃重启后直接回放历史结果，避免重复扣款、重复发请求等副作用。

---

### 链路 C：工作流图、人工介入（HITL）与跨进程恢复

**核心文件**：[workflow/graph.go](../../workflow/graph.go) → [workflow/durable.go](../../workflow/durable.go) → [workflow/resume.go](../../workflow/resume.go) → [core/durable/run.go](../../core/durable/run.go)

```mermaid
flowchart LR
    Def["workflow.NewGraph[T]()<br/>AddNode / AddRunnable / AddEdge / AddBranch / AddParallel"] --> Comp["CompileDurable()<br/>生成拓扑摘要 graphDigest"]
    Comp --> Run["DurableGraph.Run(ctx, key, input)<br/>逐节点落盘 graphState[T]"]
    Run --> Wait["节点 / 子Agent / 工具触发<br/>BeforeApprove 或 durable.Await[T]"]
    Wait --> Exit["返回 WaitError(WaitToken)<br/>进程可直接退出"]
    Exit -. 另一个进程 .-> Resume["DurableGraph.Resume(ctx, key, approval/input)<br/>加载检查点，跳过已完成节点继续执行"]
```

**关键实现要点**：
- **强类型有界图**：`Graph[T]` 支持条件分支（`AddBranch`）、并行汇合（`AddParallel`）与有界循环；编译期校验拓扑合法性。
- **嵌套暂停透传**：通过 `tools.NewRunnableToolFactory` 将子 Agent 或 `DurableGraph` 包装为工具时，若子流程等待审批，父流程会以 `builder.ErrAgentWaiting` 挂起并在恢复时逐层续接。
- **多 Agent 预置模式**：`multiagent` 在 `workflow` 与 `builder` 之上封装了 `Sequential`、`Loop`、`RouterSupervisor`、`ParallelStep`、`HandoffPacket` 隔离交接与 `AdversarialReview` 对抗评审，天然继承持久检查点与审批恢复能力。

---

## 五、易混淆概念边界对照

在阅读或接入源码时，以下两组名称或功能相近的模块最容易混淆，可直接按场景对照选型：

### 1. 超长工具结果处理：`builder/contextpolicy.Offload` vs `tools/spill`

| 维度 | `builder/contextpolicy`（`Offload` / `Recall`） | `tools/spill`（`Store` / `read_spill`） |
| :--- | :--- | :--- |
| **所在层级** | L5（`builder/contextpolicy`） | L4（`tools/spill`） |
| **触发时机** | Agent 循环的 `PreStep` 阶段（发模型请求前） | 工具执行完成、返回结果阶段（`Dispatcher` / `Pipeline`） |
| **核心策略** | 按 `KeepRecentToolRounds` 保留最近几轮，卸载较早轮次的超长消息；最终轮无法再调工具时按 `MaxFinalRestoreTokens` 自动恢复 | 单次工具输出超过 `MaxBytes` 立即落盘到宿主独立目录，返回截断预览 + 文件名，模型按需调 `read_spill` 分段读取 |
| **存储后端** | `ResultStore`（可绑定 `core/durable.Store`，支持持久回放） | 宿主本地文件系统目录（`harness/env.LocalFS`，位于 workspace 外） |
| **适用场景** | 多轮工具循环下的**上下文窗口治理**与可恢复对话 | 单次命令/查询输出极大的**即时防爆**（如大日志、长文件内容） |

### 2. 仓库内各类 `Store` 选型边界

| 包 / 接口 | 存储内容 | 典型用途 |
| :--- | :--- | :--- |
| `core/durable.Store`（`FileStore` / `LeaseStore` / contrib Postgres） | 持久操作记录（模型回合、工具调用）与工作流检查点 | 崩溃恢复、幂等回放、跨进程 HITL 审批恢复 |
| `core/session.Store`（`MemoryStore` / `FileStore`） | 追加写会话事件流（消息、分叉、轨迹） | 对话历史重建（`DeriveMessages`）；可通过 `session.DurableStore` 与 durable 合一存储 |
| `memory`（`Memory` + 索引/图谱） | 长期事实记忆、时序关系图、派生摘要 | 跨会话长期记忆检索、召回与可审计擦除 |
| `store`（`store/memory`、`langgraph_store.go`） | 通用键值 / 命名空间数据 | 宿主或组件级轻量 KV 状态持久化 |
| `management/memstore` | Agent 注册信息、发布版本、Session/Task/Approval 记录 | 嵌入宿主的管理面控制平面状态存储 |

### 3. 4 套扩展 / 拦截机制怎么选

| 扩展机制 | 作用粒度 | 是否影响持久恢复语义 | 推荐用途 |
| :--- | :--- | :--- | :--- |
| **`builder.HooksConfig`**（`PreStep` / `ToolFilters` / `RequestHooks` / `RequestErrorHooks` / `ResponseHooks` / `TurnStopping`） | Agent 原生工具循环的每一轮 | `PreStep` 与 `ToolFilters` 的 `Name@Version` 进入 `TurnIntent` 指纹，其余钩子不进入 | **首选**：对话压缩/卸载、动态过滤工具、改写模型请求、瞬时错误重试（`RetryTransient`）、控制循环终止条件 |
| **`tools.Pipeline`**（`PreRule` / `Approver` / `Guard` / `Around` / `PostRule`） | 经 `Dispatcher` 调度的单次工具调用 | 审批节点可经 `durable.Await` 暂停并在另一进程恢复，执行结果经 `durable.Do` 记录 | **首选（工具治理）**：参数校验与改写、人工审批（HITL）、会话授权缓存（`SessionGrant`）、安全守卫、结果脱敏/落盘 |
| **`core/middleware`**（`Spec.Middleware`） | 整个 Agent 请求/响应外层边界 | 位于工具循环外围，不介入单轮工具循环细节 | Agent 入口/出口统一横切逻辑（如整体输入预处理、最终输出包装、外层审计） |
| **`tools/middleware`**（`middleware.Wrap`） | 单个 `interfaces.Tool` 装饰器 | 无持久状态，仅包装工具自身的 `Invoke` | 单工具级通用装饰：限流（`rate_limit`）、结果缓存（`caching`）、工具独立日志（`logging`） |

> 选型口诀：**改模型轮次走 `HooksConfig`，管工具安全/审批走 `tools.Pipeline`，包单个工具（缓存/限流）走 `tools/middleware.Wrap`，包整次 Agent 调用才用 `core/middleware`。**

---

## 六、推荐源码阅读路线（按角色切入）

| 阅读目标 | 推荐阅读顺序 |
| :--- | :--- |
| **1. 快速上手使用（30 分钟）** | 1. [README_CN.md](../../README_CN.md) → 2. [execution/scope.go](../../execution/scope.go) → 3. [builder/spec.go](../../builder/spec.go) → 4. 运行 `examples/human-in-the-loop` |
| **2. 深入 Agent 内核与工具治理** | 1. [builder/runnable.go](../../builder/runnable.go) → 2. [builder/events.go](../../builder/events.go) → 3. [builder/durable_turn.go](../../builder/durable_turn.go) → 4. [tools/dispatcher.go](../../tools/dispatcher.go) → 5. [tools/pipeline.go](../../tools/pipeline.go) |
| **3. 研究持久恢复、工作流与多 Agent** | 1. [core/durable/operation.go](../../core/durable/operation.go) & [core/durable/run.go](../../core/durable/run.go) → 2. [workflow/durable.go](../../workflow/durable.go) → 3. [multiagent/router.go](../../multiagent/router.go) & [multiagent/handoff.go](../../multiagent/handoff.go) |
| **4. 研究长期记忆子系统** | 1. [MEMORY_DESIGN.md](../design/MEMORY_DESIGN.md) → 2. [memory/memory.go](../../memory/memory.go) → 3. [memory/graph.go](../../memory/graph.go) & [memory/recall.go](../../memory/recall.go) & [memory/derivation.go](../../memory/derivation.go) |
| **5. 研究服务化接入（HTTP/MCP/A2A）** | 1. [management/agent.go](../../management/agent.go) → 2. [management/httpapi/handler.go](../../management/httpapi/handler.go) → 3. [management/mcpserver/server.go](../../management/mcpserver/server.go) & [management/a2a/handler.go](../../management/a2a/handler.go) |

---

## 相关文档

- [架构概述](ARCHITECTURE.md)
- [组件关系图](COMPONENT_DIAGRAM.md)
- [导入层级与检查范围](IMPORT_LAYERING.md)
- [设计概述](../design/DESIGN_OVERVIEW.md)
- [文档总索引](../README_CN.md)
