# GoAgent 能力模型与执行拓扑分离架构设计

> 适用版本：GoAgent v0.75.0 及后续演进
> 相关文档：[架构概述](ARCHITECTURE.md) · [导入层级说明](IMPORT_LAYERING.md) · [组件关系图](COMPONENT_DIAGRAM.md) · [内核定位](../design/GOAGENT_POSITIONING.md) · [API 稳定性策略](../API_STABILITY_CN.md)

> **计划执行以 [ADR 0001](adr/0001-agent-architecture-evolution.md) 为准**：owner 已裁决 2D，`workflow.PlanExecutor` 的三项独有能力拆成独立接口并由 harness 接入后，`PlanExecutor` 会被移除。下文关于它的描述是移除前的现状，不再是长期设计。

## 1. 背景与核心原则

在构建复杂 AI Agent 系统时，最常见的架构退化是将**认知能力（What & Why）**、**执行拓扑（How）**与**组织治理边界（Boundaries）**耦合在同一抽象中——例如在业务 Agent 内硬编码状态机循环、或让某种工作流拓扑隐式决定权限隔离是否生效。

GoAgent 遵循**双轴正交 + 横切治理**的设计原则：

1. **能力轴（Capability Model — What & Why）**：描述 Agent 具备哪些认知功能——**感知、记忆、推理、行动、反思、协作、治理**。
2. **拓扑轴（Execution Model — How）**：描述任务如何流转与调度——**链式、路由、并行、循环、层级、编排**。
3. **正交组合契约**：
   - 拓扑引擎（`core.Runnable` / `workflow.Graph` / `workflow.PlanExecutor`）只编排状态与控制流，**不感知**节点内部是 LLM Agent、纯函数还是子图（由 `scripts/apicheck` 强制执行第 4 层 `workflow` 不得导入第 5 层 `builder`）。
   - 认知能力（`memory` / `tools` / `plugin` / `skills`）通过声明式配置与接口注入，**不感知**外部运行在链式、并行还是循环拓扑中。
   - 治理与组织隔离（`execution.Scope` / `core/budget` / `core/durable` / `tools/policy` / `multiagent.IsolateMember`）作为横切面随 `context.Context` 传播，**不随执行拓扑切换而失效**。
   - **机制与策略边界**：内核只提供可验证、可恢复的执行机制与数据结构，不设立无内核调用方的策略空壳接口（见 [GOAGENT_POSITIONING.md](../design/GOAGENT_POSITIONING.md)）。

```mermaid
flowchart TB
    subgraph Cap["能力轴（What & Why：认知能力）"]
        direction LR
        P["感知\nInput / Retriever / Skills"]
        M["记忆\nsession / state / memory"]
        R["推理\nllm / ModelConfig"]
        A["行动\ntools.Dispatcher / MCP"]
        Rf["反思\nCritique / Memory Reflection"]
        C["协作\nHandoffPacket / A2A"]
    end

    subgraph Topo["拓扑轴（How：执行模型）"]
        direction LR
        Seq["链式\nRunnablePipe / Sequential"]
        Rt["路由\nGraph.AddBranch"]
        Par["并行\nGraph.AddParallel"]
        Lp["循环\nBounded Graph / Loop"]
        Hr["层级\nRouterSupervisor / HandoffTools"]
        Orch["编排\nGraph / PlanExecutor"]
    end

    subgraph Gov["横切治理与组织面（Boundaries）"]
        direction LR
        Scope["execution.Scope\nPrincipal / AuthorityScope"]
        Bud["core/budget\n根预算与配额"]
        Dur["core/durable\n显式持久与审批等待"]
        Obs["core/observe\n只读观测与追踪"]
        Iso["multiagent 隔离原语\nAuthorityScope 收窄与清理"]
    end

    Cap -- "收敛为 core.Runnable[I, O]" --> Topo
    Gov -. "经 context.Context 横切约束" .-> Cap
    Gov -. "经 context.Context 横切约束" .-> Topo
```

---

## 2. 三面边界映射表（当前基线）

### 2.1 能力轴（7 项认知功能）

| 认知能力 | 当前包与核心抽象 | 所属导入层 | 当前解耦程度 |
| --- | --- | --- | --- |
| **感知（Perception）** | `builder.Spec`（`InputSerializer`、`Images`、`Retriever`、`Context.PromptContexts`）、`skills/`、`tools/skill` | L1 / L4 / L5 | 中：声明式配置已成形，但 `PromptContexts` 被绑定在原生工具循环路径上 |
| **记忆（Memory）** | 短期：`core/session`、`core/state`、`builder/contextpolicy`；长期：`memory/`（`fact`/`episode`/`reflection`/`skill`/`observation`、双时间轴、时序图谱） | L1 / L2 / L4 | **高**：`memory/` 经 `interfaces.LongTermMemory` 注入，与拓扑完全无关（但 `Spec.Compaction` 在 0 工具纯聊天路径被 `PreStep` 校验连坐拦截） |
| **推理（Reasoning）** | `llm/`（`Client`、`ToolStreamClient`）、`builder.ModelConfig`（`Reasoning`、`ModelCache`）、`builder` 原生工具循环 | L2 / L5 | **高**：单 Agent 推理闭环完善；高层目标拆解（初始计划生成）属业务策略，归宿主或 `goagent-harness` |
| **行动（Action）** | `interfaces.Tool`、`tools.Registry`、`tools.Dispatcher`、`tools/{compute,http,search,shell}`、`mcp/remote`、`harness/env` | L0 / L2 / L4 / L5 | **高**：`builder` 与 `workflow` 共享同一 `tools.Dispatcher` 执行路径 |
| **反思（Reflection）** | 离线：`memory/` 异步反思与中止轮次教训；在线：`multiagent.AdversarialReviewer`；自愈：`RequestErrorHooks` / `ToolErrorFeedback` | L4 / L5 / L6 | **低（存在耦合）**：在线对抗反思硬编码了循环控制流与手动持久键 |
| **协作（Collaboration）** | `multiagent.HandoffPacket`、`RolePolicy`、`RouteHandoff`、`HandoffTools`、`a2a/remote` | L5 / L6 | 中：交接契约清晰，但与拓扑构造器混居在 `multiagent` 包内 |
| **治理（Governance）** | `execution.Scope`、`core/budget`、`core/durable`、`core/observe`、`core/state`（污点与写回门控）、`tools/policy`、`tools.Pipeline`、`multiagent.IsolateMember` | L1 / L2 / L4 / L6 | **高**：横切注入，但图拓扑节点尚未提供与 `HandoffTools` 对等的上下文权限隔离原语 |

### 2.2 拓扑轴（6 类执行拓扑）

| 执行拓扑 | 当前包与核心抽象 | 边界约束机制 |
| --- | --- | --- |
| **链式（Chain）** | `core.RunnablePipe`、`workflow.Graph.AddEdge`、`multiagent.Sequential` | `MaxSteps = len(steps)` |
| **路由（Routing）** | `workflow.Graph.AddBranch`（`Router[T]`）、`multiagent.GuardRoute`、`multiagent.RouterSupervisor` | 目标白名单 + `Fallback` 兜底 |
| **并行（Parallel）** | `workflow.Graph.AddParallel`、`multiagent.ParallelStep`、`builder.LoopConfig.ParallelToolCalls` | 显式 `Clone`/`Merge` + `MaxConcurrency` |
| **循环（Loop）** | 宏观：`workflow.Graph` 有界环、`multiagent.Loop`；微观：`builder` 原生工具循环 | `MaxSteps` / `MaxIterations` 硬上限 |
| **层级（Hierarchical）** | 静态星型：`multiagent.RouterSupervisor`；动态嵌套：`multiagent.HandoffTools` | `MaxRounds` 步数上限 / `DelegationChain` 委托链与嵌套防环 |
| **编排（Orchestration）** | 编译期固定有界图：`workflow.Graph[T]`（`Compile`/`CompileDurable`）；运行期可变计划 DAG：`workflow.PlanExecutor` | `PlanWorkspace` 结构校验 + `MaxReplans` + `ExternalAcceptanceProbe` + `RequiredWrites` |

### 2.3 能力组合入口

- `plugin.Plugin` / `plugin.Contribution`（L6）：将工具、提示词片段、循环钩子、上下文卸载与中间件打包为可复用能力单元，经 `plugin.Compose` 静态合成为 `builder.Spec`，完全不涉及外部执行拓扑。

---

## 3. 现状诊断：3 处真实耦合点与 1 处边界澄清

经对照实际源码核查，当前实现存在 **3 处真实的跨轴耦合**，以及 **1 处需明确记录的机制/策略边界**：

### 问题 1：`multiagent` 图拓扑与 `HandoffTools` 存在上下文治理能力漂移
- **代码位置**：`multiagent/step.go`（`AgentStep`）、`multiagent/isolation.go`（`IsolateMember`）、`multiagent/handoff_tools.go`（`HandoffTools`）、`multiagent/router.go`（`RouterSupervisor`）
- **表现**：
  - `AgentStep` 通过 `sessionRunnable` 为每次节点执行新建会话并用纯函数 `in(T)` 做显式输入投影，**对话历史本身是隔离的**；
  - 真正随拓扑漂移的是**上下文治理层**：使用 `HandoffTools`（工具嵌套）时自动获得 `AuthorityScope` 交集收窄（`ParentScope ∩ RoleScope ∩ DelegatedScope`）、`Principal.DelegationChain` 委托链、`IsolateEnv` 隔离环境与退出吊销（`RevokeGrants`）；而 `RouterSupervisor` / `Sequential` / `Loop` / `ParallelStep` 等图节点默认完全不经过 `IsolateMember`。
- **注意边界**：`HandoffTools` 的 `Visited` 防环禁止同一嵌套调用链重入同一成员，但 `RouterSupervisor`（如 `sup → a → sup → a`）和 `Loop` 天然需要多轮重访同一成员，其防失控机制是 `MaxRounds` / `MaxIterations` 计算出的 `MaxSteps` 硬上限，不可把 `Visited` 防环照搬到图拓扑中。

### 问题 2：`multiagent.AdversarialReviewer` 将反思能力与手写循环拓扑焊死
- **代码位置**：`multiagent/adversarial.go`（`AdversarialReviewer.Run`）
- **表现**：`AdversarialReviewer` 未基于 `workflow.Graph` 构建，而是在 `Run()` 中手写 `for round := 1; round <= r.cfg.MaxRounds; round++` 循环并手动拼接 `durable.ChildKey`（`round/%d/generator|critic`），无法复用 `workflow.Describe`、`devtools.WriteReport` 与图级暂停/审批恢复契约，也未将 `parseIssues` / `classifyVerdict` 暴露为独立评审组件。
- **迁移约束（不可忽略）**：
  1. **达上限退出语义**：`AdversarialReviewer.Run` 在 `MaxRounds` 用尽且仍为 `VerdictBlocked` 时正常返回 `&ReviewResult{Verdict: VerdictBlocked, ...}, nil`；而 `multiagent.Loop` 超限时返回 `workflow.ErrWorkflowMaxSteps` 错误，不能直接套用 `multiagent.Loop`。
  2. **状态 JSON 往返约束**：当前 `ReviewResult.Output` 为 `*builder.AgentOutput` 且标注 `json:"-"`，而 `workflow.Graph` 持久模式每步都对状态 `T` 做 JSON 往返序列化，必须改为纯可序列化状态结构。
  3. **独立性与隔离保留**：拆出评审组件时不得弱化 C3 构造期独立性门禁（不同模型客户端或独立数据源/规则集），且 Critic 侧仍须保留 `CriticScope` 隔离与 `observe.Emit("adversarial_review", ...)`。

### 问题 3：`builder` 中认知/上下文能力被“原生工具循环”路径拦截，且受稳定包与 Durable Replay 协议约束
- **代码位置**：`builder/capabilities.go`（`validateLoopCapabilities`）、`builder/spec.go`、`builder/handle.go`（`Handle.Start`）、`builder/events.go`、`builder/tool_events.go`、`builder/hooks.go`
- **表现**：
  - `validateLoopCapabilities` 与 `Handle.Start` 均以 `nativeToolLoop(client, len(tools)) != nil` 一刀切拒绝 0 工具场景下的 `PreStep`、`PromptSections`、`PromptContexts`、`RequestHook`、`ResponseHook`、`TurnStopping`。
  - 更隐蔽的连坐影响：`Spec.Compaction` 在 `builder.Build` 中自动向 `cfg.PreStep` 注入 `HookCompaction`，导致 **0 工具纯多轮对话 Agent 连 `Spec.Compaction` 都无法通过 `Build`**。
- **深层约束（禁止直接合并进 `runToolEvents` 的原因）**：
  1. **稳定包 API 冻结**：`builder` 位于 `scripts/stable-packages.txt`；`ModelRequest.Client` 与 `RequestErrorDecision.Client` 的导出字段类型为 `llm.ToolStreamClient`（非 `llm.Client`），直接修改类型会被 `scripts/check_api_compat.sh`（`apidiff`）判定为破坏性变更。
  2. **两条互不兼容的 Durable Replay 协议**：纯聊天路径固定使用操作键 `model/answer/0`（意图不含 `Tools`），配合 `TurnStart.RecallMode` 与 `plainRecallSlot`，且 `restoreTurnMemory` 显式禁止纯聊天轮次切换为原生工具循环；原生工具循环路径使用 `model/turn/%d`（意图含 `Tools`）并写入 `loop/*` 子操作。若强行把 0 工具塞进 `runToolEvents`，会破坏存量纯聊天持久检查点的回放兼容性。
  3. **`RequestErrorHooks` 与 `TurnStopping` 语义差异**：纯聊天路径当前仅支持原样重试（`RetryTransient`），不支持消息/客户端替换（含 `HookCompactionRecover`）；而 `TurnStopping` 要求“续跑后至少还剩一步带工具”，与 `MaxIterations = 1` 存在语义冲突。

### 边界澄清：`workflow.PlanExecutor` 与 `workflow.Graph` 的职责划分（非缺陷）
- **为何并存**：`workflow.Graph[T]` 是**编译期固定拓扑**的有界状态机（拓扑散列进入持久计划）；`workflow.PlanExecutor` 调度的是**运行期可变、支持局部替换的 `core/state.PlanWorkspace` 任务 DAG**，两者底层已共享 `workflow/branch.go` 的并发协调底座，并非架构割裂。
- **为何不在内核新增 `Planner` / `PlanValidator` 接口**：
  - 计划的结构合法性、依赖存在性、环路检测、不可变步保护与重规划范围边界，已由 `core/state.PlanWorkspace`（`SetSteps` / `Replan` / `ReplanScope`）与 `workflow.NewPlanExecutor` 完整校验；步后验收由 `interfaces.ExternalAcceptanceProbe` 承担。
  - 初始 `[]state.PlanStep` 如何从目标与业务上下文中拆解属于**业务策略**，归宿主或 `goagent-harness` 实现；内核通过纯数据 `[]state.PlanStep` 与 `workflow.Replanner` 回调解耦即可，不新增无内核调用方的空壳接口。

---

## 4. 演进设计与改造方案

所有改造均须严格遵守 GoAgent 硬性约束：**8 层静态导入边界不变**、**宿主拥有资源**、**实验包遵循 Clean Break**、**稳定包严守 API 兼容与存量 Durable Replay 契约**。

### 方案 1（P0）：为 `multiagent` 提供正交隔离原语 `IsolationPolicy` + `IsolatedStep`

> 状态：已实现。第 2 项在 `multiagent/isolated_step.go`；第 1 项经 owner 批准后按破坏性变更实施，`IsolationPolicy` 定义在 `multiagent/isolation.go`，见 `CHANGELOG.md`。

- **目标**：让权限收窄、委托链、环境隔离与退出清理不再绑定在 `HandoffTools` 上，而是可正交组合到任意图节点。
- **设计**：
  1. **提取窄隔离策略结构体**：从 `Member` 中拆出 `IsolationPolicy`（仅含 `RoleScope interfaces.AuthorityScope`、`IsolateEnv`、`RevokeGrants`），避免把 `HandoffTools` 专属的 `Factory`、`Description`、`Version`、`CanHandoffTo`、`Timeout` 等字段泄漏给图节点。`Member` 内嵌或复用 `IsolationPolicy`，`IsolateMember` 同步收敛为接收 `(ctx, name string, policy IsolationPolicy, delegated interfaces.AuthorityScope)`。
  2. **新增 `IsolatedStep` 包装器**（`multiagent/isolated_step.go`）：
     ```go
     // IsolatedStep 为单个图节点叠加与 HandoffTools 等价的权限收窄、
     // Principal.DelegationChain、隔离环境与退出清理契约。
     // scopeOf 可为 nil（仅按 ParentScope ∩ policy.RoleScope 收窄）。
     func IsolatedStep[T any](
         step Step[T],
         policy IsolationPolicy,
         scopeOf func(T) (interfaces.AuthorityScope, error),
     ) (Step[T], error)
     ```
  3. **关键实现约束**：
     - **显式拒绝 `ParallelStep`**：因 `AddStep` 对 `s.parallel != nil` 走分支注册旁路而忽略 `s.Run`，`IsolatedStep` 遇到 `step.parallel != nil` 须直接返回 `KindInvalidConfig` 错误；并行场景应先分别包装各分支 `Step` 再传入 `ParallelStep`。
     - **透传 `Step.Meta`**：保留原 `step.Meta`，确保 `TopologyMetadata` 不丢失。
     - **流式安全清理**：使用 `core.NewStreamRunnable` 包装 `step.Run.Stream(childCtx, in)` 时，必须等下游流完全排空/关闭后再执行 `defer cleanup(...)`（且清理使用 `context.WithoutCancel(childCtx)`），防止并发读写竞态。
     - **明确持久暂停语义**：文档与注释须明确，节点遇 `durable.Await` 暂停时会退出并触发 `cleanup`，恢复（`Resume`）时重新调用 `IsolateEnv`；宿主提供的 `IsolateEnv` 须按 `workflow.DurableKey(ctx)` 保持幂等。隔离覆盖 `AuthorityScope`/`Principal`/`IsolateEnv`，不自动克隆 `UnifiedState`。

### 方案 2（P1）：将 `AdversarialReview` 迁移至显式 `workflow.Graph`

- **目标**：消除 `multiagent/adversarial.go` 的手写 `for` 循环与手动 `durable.ChildKey` 编排，并复用方案 1 的隔离原语。
- **设计**：
  1. **沉淀强类型评审能力组件**：提供 `ReviewPolicy`（构造期继续强制校验 C3 独立性：`GeneratorClientID != CriticClientID` 或独立数据源/规则集，防止绕过独立性门禁）与纯函数 `EvaluateCritique`，使独立评审能力可嵌入任意自定义图。
  2. **显式图构造 `AdversarialReviewGraph`**（不直接套用 `multiagent.Loop`）：
     - 节点：`generator` → `critic`（通过方案 1 的 `IsolatedStep` 绑定 `CriticScope`）→ 条件分支；
     - 退出条件：`state.Rounds >= maxRounds || state.Verdict != VerdictBlocked` 时正常走向 `END`，完整保留达上限返回 `VerdictBlocked` / `VerdictSuspicious` 的业务语义，不抛出 `workflow.ErrWorkflowMaxSteps`；
     - 保留 `observe.Emit("adversarial_review", ...)` 观测事件。
  3. **纯可序列化状态 `ReviewState`**：图状态移除带 `json:"-"` 的 `*builder.AgentOutput`，仅保存可 JSON 往返的 `Packet`、`CandidateOutput`、`Issues`、`Verdict`、`Rounds` 等结构化字段，确保 `CompileDurable` 跨节点恢复无字段丢失。
  4. **Clean Break**：`multiagent` 为实验包，直接移除旧 `AdversarialReviewer` 并同步更新全仓测试与文档。

### 方案 3（P1，须先出技术 RFC）：解耦 `builder` 0 工具认知钩子与工具循环路径

- **目标**：在不破坏稳定包 API 与存量 `model/answer/0` Durable Replay 协议的前提下，让 0 工具纯对话/评审/路由 Agent 能够使用提示词组装、压缩与上下文钩子。
- **设计原则（先 RFC 评审后施工）**：
  1. **保留纯聊天主路径与存量检查点兼容**：不将 0 工具直接合并进 `runToolEvents`。继续保留纯聊天路径的操作键 `model/answer/0` 与无工具意图格式；当未配置新增钩子时，持久日志与存量检查点保持字节级兼容。
  2. **分批放开不破坏稳定包签名的能力**：
     - 优先在 `events.go` 中抽取公共钩子执行管线，为 0 工具路径放开 `PromptSections`、`PromptContexts`、`PreStep`（同时解封 0 工具多轮对话的 `Spec.Compaction`）与 `ResponseHooks`；
     - 仅当实际配置了这些能力时才写入对应的 `loop/*` 持久记录，并明确 `plainRecallSlot` 与 `PromptContexts` 的拼接与剥离顺序。
  3. **显式界定稳定包受限能力**：
     - **`RequestHooks` / `RequestErrorHooks`**：因 `ModelRequest.Client` 与 `RequestErrorDecision.Client` 类型为 `llm.ToolStreamClient`，在 v1.0 稳定窗口内不修改导出字段类型——仅对实现 `ToolStreamClient` 的 0 工具客户端放开 `RequestHooks` 与消息替换型 `RequestErrorHooks`（含 `HookCompactionRecover`）；若需放宽为 `llm.Client`，须走独立大版本 `breaking-change` 评审。
     - **`TurnStopping`**：明确其归属——保持为原生工具循环专属（0 工具纯文本验收使用 `OutputValidators`），或另行在 RFC 中定义 `MaxIterations > 1` 的无工具多轮反思模式，不强塞进 `MaxIterations = 1`。

### 明确不做项

- **不在内核新增 `Planner` / `PlanValidator` 接口**：计划执行按 ADR 0001 裁决 2D 处理，初始计划生成与提示词策略归宿主或 `goagent-harness`。

---

## 5. 实施路线与验收门禁

### 5.1 修正后的实施优先级

| 优先级 | 改造项 | 涉及包 | 包稳定性 | 核心前置与收益 |
| --- | --- | --- | --- | --- |
| **P0** | `multiagent` 正交隔离原语：`IsolationPolicy` + `IsolatedStep`（方案 1） | `multiagent/` | 实验包 | 无稳定包冻结负担；消除图拓扑与 `HandoffTools` 的权限/环境隔离漂移，为 P1 奠基 |
| **P1** | `AdversarialReview` 迁移至显式 `workflow.Graph`（方案 2） | `multiagent/` | 实验包 | 复用 P0 隔离原语；消除手写循环，统一持久恢复、图诊断与评审组件复用 |
| **P1（先出 RFC）** | `builder` 0 工具能力解耦（方案 3） | `builder/` | **稳定包** | 须先完成 Durable Replay 兼容与 `ModelRequest.Client` 边界 RFC 评审，再解锁 0 工具 `Compaction`/`PromptSections`/`PreStep` |
| **取消改造（仅文档）** | `PlanExecutor` 与规划职责边界 | 文档 | — | 已被 ADR 0001 裁决 2D 取代：拆出三个接口后移除 `PlanExecutor` |

### 5.2 架构验收门禁

所有代码改造均须通过仓库全量门禁：

```bash
bash scripts/verify_imports.sh      # 0 findings：确保 8 层单向导入边界不被破坏
go test ./scripts/apicheck/         # 静态检查规则回归
go vet ./...
go test -race ./...                 # 全量并发与竞态测试
make fmt
bash scripts/check_api_compat.sh    # 稳定包（含 builder）API 兼容性检查
```

### 5.3 日常评审自检清单（PR Review Checklist）

新增或修改 Agent 相关设计时，按以下 4 问自检：

1. **能力是否独立于拓扑？** —— 如果把该能力从单 Agent 循环移到 `workflow.Graph` 的某个节点，是否无需改写核心逻辑？
2. **拓扑是否独立于模型？** —— 如果把图中的 LLM 节点替换成纯函数或 Mock `Runnable`，拓扑与恢复语义是否完全不变？
3. **治理是否独立于拓扑？** —— 从 `HandoffTools` 切换到 `RouterSupervisor`、`Sequential` 或 `ParallelStep` 时，权限收窄、预算与持久日志是否可通过正交包装保持一致？
4. **是否引入了新的隐式循环或空壳策略接口？** —— 除 `builder` 原生工具循环外，多步迭代控制流是否统一收口在 `workflow.Graph`（`PlanExecutor` 移除前也算）？是否遵守内核只供机制、不设策略空壳的原则？
