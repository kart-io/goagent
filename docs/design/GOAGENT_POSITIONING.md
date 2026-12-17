# GoAgent 定位与四仓库边界

状态：已定稿（作为 [ADPS 重构方案](archive/ADPS_REFACTOR_DESIGN.md) 的前置约束）　日期：2026-12-03

本文回答三个问题，并据此调整 ADPS 重构方案的任务归属：

1. `goagent` 是什么、不是什么；
2. `goagent`、`goagent-harness`、`goagent-contrib`、`goagent-examples` 各管什么；
3. ADPS 每个模式与四篇立场专文分别落在哪里。

依据：
- 本仓库 README（“a recoverable, budgeted and observable agent execution kernel for Go services”）与 [HARNESS_MIGRATION](../guides/HARNESS_MIGRATION.md)（“GoAgent 负责执行机制，Harness 负责可配置的 Agent 装配”）；
- 三个兄弟仓库的 README 与包注释（2026-12-03 读取）；
- ADPS 中文出版物：`patterns.md` 与 `positions/` 四篇。

## 1. 定位

**`goagent` 是 Go 服务里的 Agent 执行内核。** 它提供的是机制：

- 类型契约；
- 强制执行点；
- durable 恢复语义；
- 预算与授权的拒绝路径；
- 观测事实。

宿主拿这些机制组装自己的 Agent，不依赖 harness 也能完整使用。

### 1.1 目标

- **可恢复**：
  - 任何一步崩溃后，从 durable 日志恢复到同一状态；
  - 副作用不重复，审批不重复询问。
- **可约束**：
  - 工具准入、主体授权、预算、污点、审批这些硬约束由运行时执行，失败即关闭（fail-closed）；
  - 不依赖提示词。
- **可观测**：
  - 每次模型调用、工具调用、审批、状态写入都有结构化事件；
  - 事件带版本指纹与因果标识，能从事件重建一次运行。
- **可组合**：执行拓扑（Chain/Route/Parallel/Orchestrate/Loop/Hierarchy）由 `builder`、`workflow`、`multiagent` 的组合给出，不预设产品形态。

### 1.2 非目标

| 不做 | 归属 |
| --- | --- |
| 开箱即用的编码 Agent、角色模板、默认策略 | harness |
| 策略驱动的持久沙箱生命周期、Landlock/SSH/OpenSandbox 隔离与托管 | harness `sandbox`（基础单次执行环境抽象与实现 `FileSystem`/`LocalFS`、`Executor`/`LocalExecutor` 与一次性 `DockerExecutor` 留在内核 `harness/env`） |
| 第三方存储与协议后端（PG、Redis、Qdrant、ACP…） | contrib |
| 评测运行器、任务集、发布门 | harness `eval` + examples（见 4.1） |
| 提示词库与提示词版本管理 | 宿主；内核只在事件里记录 `PromptVersion` |
| 模型路由策略（R2、R5） | 宿主，经 `HookSpec` 的 `PreModel` 阶段（T2.2 新增）实现 |
| 多模态融合（P4） | 不在当前范围 |

### 1.3 判定规则

新能力按下面的顺序判断归属，命中即停：

1. **要依赖第三方库或外部服务** → contrib，一个后端一个模块，实现 `goagent` 的接口。
2. **是某个具体场景的演示或评测数据** → examples。
3. **是默认值、策略模板、产品组件，宿主可以换掉而不影响正确性** → harness。
4. **必须由运行时强制执行，或换一种产品形态（非编码 Agent）也同样需要** → goagent。

同一能力拆成“机制 + 策略”两半时：机制进 goagent，策略进 harness。例如：

- 循环检测：`LoopExhaustedError` 与停止信号进 goagent；“同参数同结果连续 K 次”这条规则进 harness。
- 子 Agent：权限只收窄的校验进 goagent；角色权限模板进 harness。

## 2. 四仓库边界

```mermaid
flowchart LR
    E["goagent-examples<br/>场景 · 实模评测脚本 · 基线数据"]
    H["goagent-harness<br/>preset 装配 · sandbox · permissions · effects · eval · 编码工具"]
    C["goagent-contrib<br/>第三方后端适配（每后端一模块）"]
    G["goagent<br/>执行内核：契约 · durable · 授权 · 预算 · 观测 · 编排"]
    E --> H
    E --> C
    E --> G
    H --> G
    C --> G
```

依赖只能沿箭头方向，goagent 不导入任何兄弟仓库。

| 仓库 | 负责 | 不负责 |
| --- | --- | --- |
| goagent | 第 1 节所列机制：24 个稳定执行内核包（`interfaces`、`core/*`、`builder`、`tools`、`workflow`、`llm/*`、`execution`、`mcp/remote`、`errors`、`constants`）以及仍在主仓孵化的实验性模块（`memory`、`management`、`multiagent`、`harness/env`、`a2a`、`skills`、`plugin` 等） | 默认策略、产品装配、第三方后端、业务示范包（如 `workflow/refund`） |
| goagent-harness | `preset` 组件化装配（plan-mode、subagent、loop-detect、verify-before-stop、compaction、skills、MCP）、`sandbox`、`permissions`（会话策略与单次提权）、`effects`（持久外部副作用队列）、`eval/swebench`、`tools/coding`、`TrustStore` | 内核语义；不另起与内核并行的状态、审批或预算机制 |
| goagent-contrib | management/pg、durable/pgstore 与 gormstore、memory/pgvector 与 qdrant、cache/redis、httpagent、acp、retrieval、document、tools/practical 与 database | 业务逻辑与策略 |
| goagent-examples | 业务场景（refund-recovery、customer-service、flight-booking…）、业务示范保护组件（`workflow/refund`）、实模评测脚本、评测基线记录 | 通用执行内核机制 |

### 2.1 主仓双轨边界与当前偏差

- **主仓双轨边界（稳定执行内核 + 实验孵化区）**：
  - `goagent` 的 24 个稳定包（见 `scripts/stable-packages.txt`）构成 v1.0 兼容承诺的执行内核；
  - `memory` 与 `management` 是仍在主仓孵化的大型实验性模块，在 v1.0 周期明确保持 `experimental`（不仓促纳入稳定承诺），待 API 收敛后再决定在主仓升稳或拆分为独立模块/仓库；
  - `harness/env` 留在主仓为内核及下游提供基础单次执行环境抽象与实现（`LocalFS`、`LocalExecutor`、一次性 `DockerExecutor`），与 `goagent-harness/sandbox` 的持久托管沙箱、策略和远程/Landlock 隔离分层解耦。
- **harness 落后内核**：harness 的 `go.mod` 升级单独排期，每个破坏性 PR 用临时 `go.work` 编译验证并列出下游受影响符号，不阻塞内核合入。
- **harness 与 ADPS 方案的重叠**，处理见第 4 节。

## 3. ADPS 模式归属

“状态”列含义：

- **既有**：代码已具备；
- **Tx.y**：由 [ADPS 方案](archive/ADPS_REFACTOR_DESIGN.md)第 5 节对应任务交付；
- **另立**：另行立项；
- **不做**：见 1.2 或 ADPS 方案 6.1。

| 模式 | goagent | harness / contrib / examples | 状态 |
| --- | --- | --- | --- |
| P1 上下文分诊 | `builder/contextpolicy` | — | 既有；T2.5 修 final 轮 |
| P2 语义压缩 | `contextpolicy` Compaction 机制 | harness `compaction` 组件（策略） | 既有；T2.5 保护 `GoalAnchor` |
| P3 渐进发现 | `skills` 目录按需加载；工具侧由 `ToolFilterHook` 逐步放开 | harness `skills` 配置 | 技能既有；工具侧 T2.2 |
| P4 多模态融合 | — | — | 不做 |
| M1 分层保留 | `memory` | contrib pgvector/qdrant | 另立 |
| M2 检索与证据链 | `retrieval` 接口 | contrib retrieval/document | 另立 |
| M3 进度追踪 | `core/state` 台账（T1.3/T1.5） | — | T1.5 |
| M4 失败日记 | `memory` | — | 另立 |
| M5 程序性记忆 | `skills` | — | 另立（候选） |
| R1/R3/R4 推理 | 不内置，属模型与提示词层；R3 的执行面由 `workflow` 并行承担 | — | 不做 / T2.9 |
| R2/R5 路由 | `HookSpec` `PreModel` 阶段（T2.2） | 宿主 | 不做 |
| A1 工具调度 | `tools` Dispatcher、`ToolMetadata` | — | 既有；T1.6 完成、T2.3 |
| A2 规划执行 | `workflow` PlanDAG | harness plan-mode（只读阶段门，正交） | T3.1 |
| A3 提示链 | `builder`/`workflow` 链式组合 | — | 既有 |
| A4 护栏三明治 | `HookSpec` 前后置 | — | T2.2 |
| A5 最小工具集 | `ToolFilterHook` | — | T2.2 |
| F1 生成评审 | `multiagent` C3 | — | T3.3 |
| F2 技能包 | `skills` | harness `skills` | 既有；固化另立 |
| F3 经验回放 | `memory` | — | 另立 |
| F4 自愈循环 | `LoopExhaustedError`、停止信号 | harness `loop-detect`、`verify-before-stop` | T2.10（见 4.2） |
| C1 层级委派 | `RunnableTool` + 主体收窄 | harness `subagent` 组件 | 既有；T2.6、T3.3 |
| C2 扇出聚合 | `workflow`/`multiagent` 并行 | — | T2.9 |
| C3 对抗评审 | `multiagent` | — | T3.3 |
| C4 交接链 | `HandoffPacket` | — | T3.3 |
| C5 子 Agent 隔离 | 主体只收窄（T2.6）、上下文/工具隔离（T3.3） | harness `permissions` 父子交集改用内核规则 | T2.6、T3.3 |
| C6 编舞 | — | — | 不做（候选） |
| G1 审批门 | `tools` PreAsk 持久化 | harness `permissions` 单次提权 | T2.4 |
| G2 爆炸半径 | `core/budget` 单次 + `Parent` 池 | harness `sandbox` | 既有；T2.11 |
| G3 渐进承诺 | `AuthorizationProvider` 判定点 | 档位记录与晋级策略 → harness；存储 → contrib | 另立 |
| G4 钩子管线 | 统一 `HookSpec` | harness Claude Code 钩子适配 | T2.2 |
| X1 可观测 | `core/observe` | — | T1.4、T1.7 |
| X2 评测验证 | `ExternalAcceptanceProbe` 接口与调用点 | 评测运行器 → harness `eval`；任务集与基线 → examples | 见 4.1 |
| X3 安全身份 | `Principal`、`AuthorityScope`、污点 | harness `TrustStore`、`sandbox` | T2.6、T2.8；短时凭证另立 |

## 4. 与 harness 重叠项的裁定

| 方案条目 | harness 现状 | 裁定 |
| --- | --- | --- |
| 3.7 第 2 点 `EvalContract` 运行器（原计划放 `goagent/evaluation`） | `eval/swebench` 已是独立评测运行器 | 见 4.1 |
| T2.10 重复调用停止 Hook | `preset/loopdetect.go`：同工具、同参数、同结果时干预 | 见 4.2 |
| T3.3 C5 子 Agent 隔离 | `preset/subagent.go` 以工具形式委派、`MaxDepth` 默认 1；`permissions` 做父子权限交集 | 见 4.3 |
| T3.1 `StructuralWritebackGate` 回执与撤销句柄 | `effects` 持久副作用队列：决定与待办同提交、`Reconcile`、attention 状态 | 见 4.4 |
| T3.1 PlanDAG | `preset/plan.go` 计划模式：只读工具 + `exit_plan_mode` 审批 | 不重叠，见 4.5 |

### 4.1 评测：运行器出内核，内核只给事实与探针

依据 evaluation-as-engineering：

- 评测器与发布门必须在 Agent 运行时之外，运行时不能改写评测规则；
- 证据优先级：外部回执 > 确定性规则 > 沙箱 > 人工 > 模型评审。

裁定：

- **goagent** 提供 X1 观测事实（T1.4/T1.7），以及 `ExternalAcceptanceProbe` 接口和它在 `Builder` 终态、`Workflow` 提交门上的调用点。
  - goagent 不实现 `EvalContract` 运行器；
  - 既有 `evaluation/`（agentbench、executionbench 等）只做内核自身的回归基准。
- **harness** 把 `eval/` 从 swebench 推广为通用 `EvalContract` 运行器（trials 分布、forbidden outcomes、发布门）。
  - `verify-before-stop` 改为实现 `ExternalAcceptanceProbe`，成为该接口的第一个真实调用方。
  - 这也解决了 ADPS 方案 Phase 1 中 Probe 只有测试调用的发版风险。
- **examples** 存放任务集与基线结果（第 3 步建立）。

### 4.2 循环停止：机制与规则拆开

- **goagent T2.10 收窄为三件事**：
  - `LoopExhaustedError`（带 `Attempts`）；
  - 轮次耗尽时的结构化返回；
  - `HookSpec` 上的停止信号。
- **“同签名第 K 次拒绝”“N 轮无进展”的判定规则不进内核**。harness `loop-detect` 在 T2.2 之后改用停止信号，并以 `LoopExhaustedError` 结束。
- **T2.10 验收相应改为**：
  - 耗尽时 `errors.As` 取到 `Attempts`，且数量与实际调用一致；
  - Hook 发出停止信号后本轮不再调用模型；
  - 未启用时行为不变。

### 4.3 子 Agent：隔离校验在内核，装配在 harness

- **goagent 负责**：
  - T2.6 的主体只收窄规则：子主体权限 ⊆ 父主体，扩大即报错；
  - T3.3 的 `HandoffPacket`、上下文与工具隔离、回收。
- **harness 负责**：`subagent` 组件与 `permissions` 的父子交集改为调用内核规则，删除自己的交集实现。这是 harness 跟进项，不阻塞内核。
- **前置条件**：依据 when-to-use-multi-agent，“缺少单 Agent 基线”时不应采用多 Agent，T3.3 动工前须有第 3 步的单 Agent 基线。

### 4.4 写回回执：类型定义一次

- `StructuralWritebackGate` 的回执与撤销句柄类型在 goagent 定义，harness `effects` 的 `Reconcile` 结果映射到同一类型，不各自定义。
- `effects` 的“决定与待办同提交、提交后执行”与内核 durable 意图日志语义是否重复，T3.1 动工前核对，列入 ADPS 方案 6.2。

### 4.5 计划模式与 PlanDAG 正交

- harness 计划模式是“只读探索 → 人工批准计划”的阶段门，不调度步骤。
- PlanDAG 负责批准后计划的执行、局部 Replan 与写回门禁。
- 两者可以串联（计划模式产出交给 PlanDAG 执行），但串联不在本方案范围。

## 5. ADPS 立场专文的采纳

| 立场专文 | 核心主张 | 采纳方式 |
| --- | --- | --- |
| evaluation-as-engineering | Test/Eval/Monitoring/Acceptance 四项分开；Eval 在设计时以 Eval Contract 进入；证据按外部回执优先 | 采纳。评测运行器出内核（4.1）；每项任务的“失败场景 + 验收”即该任务的最小 Eval；“Eval 通过即扩权”列为 G3 晋级的禁止条件——晋级需外部验收证据 |
| governance-and-safety | 五项运行时控制：工具准入、高风险动作门（审批与执行共用同一动作 ID）、爆炸半径、审计、渐进自治与降级 | 采纳，逐项对应：T2.2/T2.3；T2.4 + T1.4 的 `IntentID`/`ApprovalID`；T2.11 + harness sandbox；T1.4/T1.7；G3 另立 |
| when-to-use-multi-agent | 多 Agent 需结构性理由（真并行、隔离、独立失败域、独立评审）并对照单 Agent 基线；交接传结构化工件而非整段对话 | 采纳。T3.3 以单 Agent 基线为前置（4.3）；`HandoffPacket` 只携带工件、证据与状态；隔离合同字段（scope/context/tools/budget/handoff/failure）作为 T3.3 的类型设计输入 |
| where-prompt-engineering-fits | 提示词承担语义、示例、输出形状和软约束；状态、工具准入、停止重试、验证与发布交给 Harness | 采纳。硬约束一律由运行时执行；工具说明从 `ToolMetadata` 生成，不在提示词中维护副本；内核只记录 `PromptVersion`，提示词版本化与评测由宿主或 harness 负责 |

## 6. 与既有设计文档的关系

- [ADPS_REFACTOR_DESIGN.md](archive/ADPS_REFACTOR_DESIGN.md)：
  - 任务归属以本文第 3、4 节为准；
  - 该方案第 5 节已按本文调整 T2.10、T3.3 与“另行立项”中的评测和 G3。
- [MEMORY_GOVERNANCE.md](MEMORY_GOVERNANCE.md)：
  - 已定义记忆失效生命周期（Incarnation/Revision/ContentRev 与 superseded/rewound/expired/forgotten/underived）；
  - ADPS 方案的记忆准入状态（candidate → accepted）是它缺少的另一半，二者互补；
  - 另立项时在该文档上扩展，不另起文档。
- [HARNESS_CORE_DESIGN.md](HARNESS_CORE_DESIGN.md)、[HARNESS_MIGRATION](../guides/HARNESS_MIGRATION.md)：本文第 2 节的边界与之一致，冲突时以本文为准。
