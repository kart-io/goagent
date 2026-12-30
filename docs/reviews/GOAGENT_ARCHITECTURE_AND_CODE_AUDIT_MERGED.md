# GoAgent v0.80.0 架构与代码审计

## 1. 执行摘要

架构分层成立，可以在现有结构上继续演进，不需要推倒重来。发布 v1.0.0 之前必须解决一类结构问题：部分治理与执行语义挂在某一条执行路径或某一种装配上（原生工具循环、单个 Agent 实例、`Dispatcher` 直接调用、`durable.Store` 原生锁），换一种组合就失效。

- 没有发现 P0。
- P1 共 8 项，都有复现测试，且都需要特定装配或组合才触发（其中 G-02 所需选项在 harness 接远端 MCP 时默认开启，触发还需远端返回带指令的错误文本，复现用桩工具；P2 的 K-02 在默认装配下即发生）：缓存中间件绕过授权（G-01）、远端错误文本不打污点（G-02）、图编排步骤间默认丢污点（G-03）、会话锁丢失不取消旧执行者（D-01）、持久图节点内的 Agent 因根 RunID 冲突失败（D-02）、子 Agent 工具结果持久重放后丢污点（G-15）、只靠会话日志重放历史时丢污点（G-22）、共享装配下工作区写丢失更新（H-01）。
- 现有测试全部通过（含 `-race`），上述问题都落在测试没有覆盖的组合上。
- `workflow` 与 `multiagent` 不重复：后者完全构建在 `workflow.Graph` 上。
- Kernel 与 Harness 的边界放得对，不需要搬包。

## 2. 审计范围和版本

| 项 | 值 |
|---|---|
| 审计日期 | 2026-12-23 |
| 工具链 | 系统 go1.27.4 linux/amd64；goagent 内按 `toolchain` 指令用 go1.27.5 |
| goagent | 分支 `master`，HEAD `1d4c0d178ef4a2b30d236b6918d837fc3fe59af3`，tag `v0.80.0` 指向同一提交 |
| 最新 Release | v0.80.0（2026-12-23T13:17:53Z） |
| 与 v0.80.0 的差异 | 本地无差异。远端 `master` 为 `a76d98ff`，多 1 个提交，只新增另一份审计报告 `docs/reviews/GOAGENT_ARCHITECTURE_AND_CODE_AUDIT.md`（已并入本报告并删除），代码相同。初稿与复审阶段未阅读；初稿定稿后读取，经核实的结论已写入正文 |
| 本版内容来源 | 本次审计、一轮外部复审、远端审计报告，以及 `docs/reviews/` 下此前的旧审计文档中仍然成立的条目 |
| 审计前工作区 | 3 个未跟踪的评审文档（`docs/reviews/` 下），审计阶段未阅读；合并本版时读取、并入后删除 |
| goagent-contrib | `6ceba25`（分支 `chore/goagent-v0.80.0`；工作区另有审计前已有的未提交 v0.80.0 迁移改动，未纳入审计） |
| goagent-harness | `388dce2`（PR #12 未合并；远端 main `35f8383` 仍用 goagent v0.79.1；远端无 tag） |
| goagent-examples | `12993b3`（goagent v0.79.2） |

各仓库以 `git archive` 导出的 HEAD 快照审计，不含未提交改动。测试与复现在仓库之外的临时目录执行，业务代码未改动。

规模（含 examples 目录，非测试行 / 测试行 / 模块数）：goagent 80420 / 117131 / 4；contrib 18798 / 27068 / 19；examples 39076 / 22952 / 4；harness 20796 / 20872 / 2。

v0.80.0 的主要变化（`CHANGELOG.md`）：无上限的工具回合须显式声明；按 Agent 分支限额（`LineageLimits`）；裸工具的只读与并发声明须经宿主确认；`durable.Store.Lock` 返回可取消的 ctx；`observe.Event.HostConfirmed`。

## 3. 当前整体架构

### 3.1 总体结构

```mermaid
flowchart TB
  EX[goagent-examples<br/>示例] --> K
  EX --> C
  C[goagent-contrib<br/>存储 检索 记忆 协议适配] --> K
  C -. management/harness .-> H
  H -. integration/postgres .-> C
  subgraph H[goagent-harness]
    PR[preset] --> PL[planning]
    PR --> BG[background] --> EF[effects]
    PR --> CO[tools/coding]
    PR --> PM[permissions sandbox]
  end
  H --> K
  subgraph K[goagent Kernel]
    B[builder] --> D[tools.Dispatcher]
    MA[multiagent] --> WF[workflow.Graph]
    MA --> B
    WF --> DU[core/durable]
    B --> DU
    B --> SE[core/session]
    D --> BU[core/budget]
    MCP[mcp a2a] --> D
    MG[management] --> B
    MG --> WF
  end
```

### 3.2 核心模块依赖

由 `go list` 的导入关系按顶层包归并。8 层单向边界由 `scripts/apicheck` 强制，当前 0 finding。

```mermaid
flowchart LR
  L0[L0 constants errors interfaces codec core/logging]
  L2[L2 llm store core/durable session budget observe taskspace harness/env]
  L3[L3 core]
  L4[L4 tools workflow memory observability]
  L5[L5 builder a2a mcp devtools]
  L6[L6 execution multiagent plugin evaluation]
  L7[L7 management testing cmd]
  L7 --> L6 --> L5 --> L4 --> L3 --> L2 --> L0
  memory[memory] --> llm & store & durable & session & budget
  tools --> durable & taskspace & observe
  tools --> env[harness/env]
  workflow --> durable & observe
  multiagent --> builder & workflow & tools
```

goagent 不导入另外三个仓库。

### 3.3 Agent 执行链路

```mermaid
flowchart TD
  H[宿主 ctx: 预算 权限 执行域] --> E{入口}
  E -->|Invoke/Stream| R[AsRunnable]
  E -->|Start| HD[Handle + Inbox]
  E -->|图| G[Graph.Compile / CompileDurable] --> N[节点 / AgentStep] --> R
  MA[multiagent] --> G
  R --> X[executeStream]
  HD --> X
  X --> Q{配置了工具?}
  Q -->|否| PC[纯对话: 无压缩 仅保留请求错误重试]
  Q -->|是| L[runToolEvents]
  L --> RC[记忆召回] --> PS[PreStep / 压缩] --> M[模型请求: 预算 缓存 durable.Do]
  M --> T[工具批次] --> DP[Dispatcher 或裸工具] --> PS
  M --> F[结束: 会话日志 记忆作业]
```

### 3.4 工具治理链路

```mermaid
flowchart LR
  REG[注册 + MetadataOverride] --> EXP[AuthorizeExposure]
  EXP --> INV[Dispatcher.Invoke]
  INV --> AZ[Authorization + AuthorityScope] --> AP[污点 审批 Guard] --> BG[ReserveTool] --> RUN[Tool.Invoke]
  WRAP[middleware.Wrap 缓存命中] -.绕过整条链 G-01.-> OUT[返回结果]
```

### 3.5 Kernel 的重量

编译依赖是轻的：`builder`、`tools`、`multiagent` 各引入 7 个外部模块（otel、jsonschema、uuid、flock、xxhash、x/sys），`core/durable` 只有 2 个。模块依赖是重的：同一个 `go.mod` 还带着三家 LLM SDK、MCP、A2A、Prometheus、gRPC 导出器，以及 `management`（7.6k 行）、`evaluation`、`devtools`（见 K-09）。

## 4. 四仓库职责与边界

| 仓库 | 层 | 职责 | 版本与发布 |
|---|---|---|---|
| goagent | Kernel（另含 `management`、`harness/env`） | 装配、工具治理、持久执行、会话、预算、观察、图编排 | v0.80.0；有 API 兼容检查与自动打 tag |
| goagent-harness | Harness | 规划、预设装配、后台任务、外部效果队列、权限、沙箱、编码工具 | 依赖 v0.80.0；无发布与兼容检查 |
| goagent-contrib | 生态适配 | 持久化后端、向量与检索、数据库等工具、ACP/HTTP 入口、桥接 | 多数模块 v0.79.1，`tools/search` 与 `integration/distributedmemory` 为 v0.75.0 |
| goagent-examples | 示例 | 基础与产品示例 | v0.79.2；不使用 harness |

- 通用可复用性：Kernel 没有业务实体，Harness 语义（规划、编码）没有进入 Kernel。
- 重叠：存在四套“任务”模型（management Task、background Task、planning TaskSpec、todo_write 清单），职责不同，不建议合并，建议补一张对照表。
- 跨仓依赖：contrib 依赖 harness（桥接模块），`harness/integration/postgres` 依赖 contrib `pgstore`。仓库级双向，模块级无环，限定在集成模块内可以接受。
- 命名：`goagent/harness/env` 是执行环境抽象，与仓库名 `goagent-harness` 容易混淆。
- 版本与 API 稳定性：稳定包清单、泄漏类型登记、退役名称登记都有脚本检查，这套机制是有效的。缺口在仓库之间（H-07、H-08）。

## 5. 认知 × 拓扑双轴

### 5.1 认知轴

| 能力 | 抽象 | 与拓扑独立 | 稳定性 | 结论 |
|---|---|---|---|---|
| Perception | `builder.UserInput`、`llm.ImagePart` | 是 | stable | 属输入层，不需要独立接口 |
| Memory | `interfaces.LongTermMemory`、`session.Store` | 随 Agent | 实现 experimental | K-06、K-07、K-10 |
| Reasoning | 原生工具循环 | 是 | stable | 循环策略不可替换，是未实现，不是缺陷 |
| Action | `interfaces.Tool`、`tools.Dispatcher`、`mcp`、`a2a` | 是 | stable（a2a 除外） | 治理集中；见 §10.2 及 G-15、G-16 |
| Reflection | 记忆反思、`TurnStopping` 钩子、图回环 | 部分 | 混合 | 运行内反思只能靠钩子或回环 |
| Collaboration | `multiagent` | 本身即拓扑层 | experimental | K-02、K-04 |
| Governance | `AuthorityScope`、预算、审批、污点 | 权限与预算是；污点否 | stable | G-03、G-11 |

没有发现第二套 Agent 循环或第二套编排运行时。主要分叉是纯对话与工具循环两条路径（K-01）。

Memory 单独回答：

- 与 runtime 解耦：是。`builder` 只依赖接口，召回引用写入日志以便回放。
- 存储依赖：记录层依赖 `durable.Store` + `durable.Scoped`；检索可替换 `memory.Index`（contrib 提供 pgvector、qdrant）。
- 能力：Namespace（读写分离）、Remember、Update（版本 CAS）、Forget、Rewound、Purge、Prune、双时间有效期、反思归并、图与社区检索。它不是普通 RAG，RAG 走独立的 `interfaces.VectorStore`。
- 更新、遗忘、反思不经 runtime 接口暴露，由宿主或记忆工具调用。
- 回滚：`session.Rewind` 之后须宿主调用 `memory.Rewound`，没有自动联动。
- 隔离：`IsolateMember` 不收窄 Namespace，子 Agent 默认与调用方共享记忆。需要隔离时宿主要在成员工厂里换 Namespace。
- 多种记忆架构：当前接口按单一实现定形（K-06）。

### 5.2 拓扑轴

| 拓扑 | 实现 | 动态性与失控防护 |
|---|---|---|
| Chain | `multiagent.Sequential`、图边 | MaxSteps 默认 100 |
| Router | `RouterSupervisor`、`AddBranch` | 只能路由到声明过的目标；2×MaxRounds+1 |
| Parallel | `ParallelStep`、图并行节点 | 等齐全部分支，panic 隔离；无单分支超时（已声明） |
| Loop | `multiagent.Loop` | 迭代数 × 步数硬上限 |
| Hierarchy | `HandoffTools`、Agent 作工具、`AsChildRunnable` | 单个交接集合内禁止重复成员；跨集合链重置（已声明） |
| Orchestration | `workflow.Graph`（固定图）+ harness `planning`（数据化计划） | 运行时不能增删节点 |

- 统一执行抽象：`core.Runnable`；一套图定义可 `Compile` 与 `CompileDurable`。
- 依赖具体实现：`AgentStep` 与 `HandoffTools` 成员要求输出 `*builder.AgentOutput`；异构节点走 `Step[T]`。
- 子图：`AsChildRunnable` 才有内部检查点；普通子图是一个不透明节点。
- `ParallelStep` 是占位 Step，`Run` 恒返回错误，类型上可误用但运行即失败。
- 计划摘要覆盖节点名、边、分支名、`StateVersion`、`Components`，不含节点实现；改实现须宿主改版本。
- 状态恢复：节点级与并行分支级检查点可用；与模型操作日志组合时见 K-03。

### 5.3 能力 × 拓扑矩阵

支 = 支持，部 = 部分支持，否 = 不支持。依据读代码和现有测试，未逐格跑测试。

| 能力＼入口 | Invoke | Stream | Handle | 顺序/Loop/Router | Parallel | HandoffTools | 持久图 |
|---|---|---|---|---|---|---|---|
| 工具授权 | 支 | 支 | 支 | 支 | 支 | 支 | 支（须 Dispatcher） |
| 权限与预算 | 支 | 支 | 支 | 支 | 支 | 支（收窄） | 部（`RootKey` 须等于图运行 ID，子图内 Agent 失败，D-02） |
| 污点传递 | 支 | 支 | 支 | 默认否 | 默认否 | 支（在外层 Agent 内） | 默认否（步骤间） |
| 记忆 | 支 | 支 | 支 | 支 | 支 | 部（命名空间共享） | 支 |
| 上下文压缩与循环扩展点 | 部（须有工具） | 部 | 部 | 部 | 部 | 部 | 部（超限后不恢复） |
| 步骤与 token 事件 | 否 | 支 | 支 | 支 | 否 | 否 | 部（预览可能重复） |
| 运行中纠偏 | 否 | 否 | 支 | 否 | 否 | 否 | 部 |
| 观测嵌套 | 支 | 支 | 支 | 支 | 支 | 支 | 持久子图内嵌 Agent 失败（D-02） |

### 5.4 正交性结论

结构上正交：新增认知能力不需要改 `workflow`，新增拓扑不需要改 runtime，同一 Agent 可经工厂放入不同拓扑。行为上不完全正交，实际耦合点有五处：

1. 上下文压缩与循环扩展点耦合到原生工具循环（K-01）。
2. 污点耦合到单个 Agent 调用栈与进程内状态（G-03、G-15、G-22）。
3. 协作输入耦合到默认序列化器（K-02），协作输出耦合到 `builder.AgentOutput`（K-05）。
4. 运行中控制耦合到直接运行的 `ConfigurableAgent`（K-04）。
5. 观测与预算的根 RunID 假设与图覆盖 RunID 冲突（D-02）。

## 6. Kernel 深度审计

**Agent Runtime。** 循环为选工具、PreStep、模型、工具批次，每步检查 ctx 与预算并同步会话日志（`builder/tool_events.go:358` 起）。工具结果错误分类清晰，并行工具事件顺序与执行时序无关。`Spec` 是六组声明式配置，一次性校验并聚合错误，没有分步 setter 链，复杂但不过度。隐式状态两处：`Build` 从 ctx 读 SessionLog 与 Logger；Agent 实例持有会话状态并串行执行，同一实例放进两个并行分支会串行化并共享状态（README 已说明）。持久模式缺前提时直接拒绝。

**Tool System。** `ReadOnly`、危险等级、并发安全由宿主确认：`governedMetadata`（`tools/dispatcher.go:306-321`）有宿主登记时全部取登记值；无登记时 `ReadOnly=ConcurrentSafe=false`，远端工具置为高危且不可信；MCP 的 `readOnlyHint` 等注解不读取。经 `Dispatcher.Invoke` 的链路闭环，持久重放前也重新授权。未发现授权范围扩大路径。

能到达 `Tool.Invoke` 的生产入口：

| 入口 | 经 Dispatcher | 仍生效的治理 |
|---|---|---|
| Dispatcher 执行 | 是 | 全部 |
| Builder 调 Dispatcher 工具 | 是 | 全部；经缓存包装时见 G-01 |
| Builder 调裸工具 | 否 | AuthorityScope、污点、预算；要求宿主确认只读 |
| `middleware.Wrap` | 取决于内层 | 内层为裸工具时无治理 |
| `tools.ValidateAndInvoke` | 否 | 只做 schema 校验 |
| 工具包内的便捷方法（shell、http） | 否 | 宿主直接调用即无治理 |
| 示例代码直接 `Invoke` | 否 | 无 |
| harness planning 成员执行器 | 是，但 `DispatchConfig{}` | 只有 ctx 上的 Scope 与预算；内层 Agent 另行装配 |

除上表外，三个仓库非测试代码中未发现其他直接调用。

## 7. Governance 与 Durable Execution

### 7.1 Governance

覆盖矩阵：

| 入口 | 工具授权 | 范围收窄与委派链 | 污点传递 | 深度与模型预算强制 |
|---|---|---|---|---|
| Builder + `d.Tools()` | 有 | 继承 ctx | 有（子 Agent 工具结果重放后丢失，G-15） | 有预算则计 |
| 嵌套 Agent | 取决于子装配 | 无自动收窄 | 有，双向 | 同上 |
| HandoffTools | 取决于 Factory | 有 | 有 | 强制 |
| IsolatedStep | 同上 | 有 | 顶层图中无 | 不强制 |
| AgentStep / Sequential / Parallel / Loop / Router | 同上 | 无 | 无 | 不强制 |
| workflow.Graph 节点 | 节点自理 | 无 | 无 | 无 |
| MCP 工具经 Dispatcher | 有 | 继承；Principal 外发 | 仅成功结果 | 计工具次数 |

- 子级超越父级：`IsolateMember` 只能收窄；不经它时子 Agent 原样继承父权限。子 Agent 的 Dispatcher 由工厂决定，父级的 Authorization 不会自动套过去，ctx 上的 AuthorityScope 仍生效。
- 链路预算：控制器随 ctx 继承并累计，换 AgentID 不影响根总量，只影响分支限额（G-12）。并行分支共享账本，账本记账原子；跨运行共享池在旧执行者迟到写入时会少算（D-09）。
- 撤销：Authorization 每次调用生效；缝隙见 G-01、G-04、G-09、G-16。
- 恢复后的审批：先重新授权，再读日志中的审批决定。

### 7.2 Durable Execution

语义分三类，框架不提供 exactly-once：

| 入口 | 崩溃恢复时 |
|---|---|
| `durable.Do` | 默认不重跑，返回结果未知；由 Reconcile、RetryInterrupted、Resumable 放行 |
| `Runner.Run`、`DurableGraph` | at-least-once，重跑当前步骤或节点，沿用同一执行键 |
| `management` | owner 槽不自动释放，须宿主确认旧 Worker 已停；证据不足停在 attention |

业务幂等靠 `ExecutionKey` / `DurableKey` 交给业务实现。

持久化：`FileStore` 用 flock、临时文件、fsync、rename、目录 fsync，`SaveAll` 走事务日志前滚；`session.FileStore` 截断撕裂尾部后追加；`pgstore` 事务内设置 `synchronous_commit=on`，`gormstore` 依赖数据库默认（已声明）。

写路径与 fencing：步骤快照、图检查点、副作用账本、Inbox、工具授权、预算、taskspace、上下文策略、记忆元数据、management outcome、会话边界事件都在锁内且按 token 校验（leasestore）。例外是会话对话事件只做序号 CAS（D-03），以及预算共享池写入不受运行租约 fencing 保护（D-09）。外部副作用不受 fencing 保护。记忆的向量索引写入未审。

```mermaid
sequenceDiagram
  participant A as 执行者A
  participant S as Store
  participant E as 外部系统
  participant B as 执行者B
  A->>S: Lock -> lockCtx, token n
  A->>S: Save 意图
  A->>E: 副作用(带 ExecutionKey)
  Note over A,S: 租约过期
  alt durable.Store 原生锁
    S-->>A: 取消 lockCtx
  else 会话锁(D-01)
    Note over A: ctx 不取消, 继续执行
  end
  B->>S: Lock -> token n+1, Load
  alt durable.Do 默认
    B-->>B: 结果未知, 走 Reconcile
  else Runner / 图节点
    B->>E: 同一 ExecutionKey 再执行
  end
  A->>S: Save 完成(token n)
  S-->>A: ErrLeaseLost
```

两个执行者可以同时执行同一任务的情形：D-01 路径，以及任何忽略 ctx 的执行体（`CHANGELOG.md:68` 已声明）。写入会被拒绝，副作用已经发生。

Store 一致性测试：`FileStore` 跑 `storetest`；会话视图跑 `sessiontest` 并带 `NoLossCancel`；contrib `pgstore` 跑 `storetest`、`sessiontest`，`gormstore` 跑 `backendtest`。没有独立的内存 `durable.Store`。

### 7.3 Observability

| 跳 | 进程内关联 | 跨进程与跨恢复 |
|---|---|---|
| 请求 → Agent | RunID、AgentID、TraceID | 恢复后是新 trace，靠 RunID 与执行键 |
| Agent → Workflow | 图把 run_id 覆盖为图 ID | 无 WorkflowID 字段 |
| Workflow → 子 Agent | 持久子图下启用观察者、用量钩子、根预算或父子均设 AgentID 时失败（D-02） | 无 |
| Agent → 子 Agent | AgentCallKey 父子链，良好 | 持久执行下可重现 |
| Agent → Tool | OperationKey；持久路径另有 IntentID | 无 CallID 字段 |
| Tool → MCP/A2A → 外部 | 只传 Principal | 无 traceparent |

事件不含原始入参与出参，observer panic 隔离，有异步 observer。缺口见 O-01 至 O-05。

## 8. Harness 与 Workspace

### 8.1 能力核对

| 能力 | 实现 | 结论 |
|---|---|---|
| Task Planning / Decomposition | 模型产出 `PlanDraft`，宿主校验 DAG、分配 ID | 支持；执行者不能再派生子任务 |
| Plan Mode | 单 Agent 只读模式，退出走审批 | 部分：与 planning 图不相通 |
| Dynamic Orchestration | 复审 replan、候选拒绝、终审触发重规划 | 部分：无外部运行时增删改（H-05） |
| Sub-Agent | 前台与后台，MaxDepth 默认 1 | 支持 |
| Context Compaction | 引擎在 Kernel，策略在 Harness | 支持，边界合理 |
| Skills Assembly | 发现后按需加载 | 支持；运行期不增删 |
| Coding Tools | 读写编辑、搜索、命令、git 只读与提交 | 部分：无 branch、worktree、push |
| Approval | permissions、计划写审批、延迟审批 | 支持 |
| Task Recovery | planning 走检查点；后台任务持久记录；效果未知不盲重放 | 部分（H-02、H-11） |

静态与动态编排：`workflow.Graph` 只用于预定义拓扑；`planning` 用固定图解释数据化计划（`planning/graph.go:104-131`），子任务是状态里的数据。没有发现动态编排错放进 Kernel。

```mermaid
flowchart TD
  R[请求/结构化目标] --> G[resolve_goal] <--> CL[clarify: 等待回答]
  G --> CF[confirm_goal: 等待确认]
  CF -->|拒绝| BL[blocked]
  CF --> P[plan] --> V[validate] --> S[select] --> E[execute 并行槽] --> RV{review}
  RV -->|accept / 只读 retry| S
  RV -->|replan| RP[AdoptPlan] --> S
  RV -->|block 或写任务被拒| BL
  S --> FR{final_review}
  FR -->|accept| F[finish]
  FR -->|不通过| RP
```

图中重规划回到 select 的连边是示意，精确连边以 `planning/graph.go` 为准。

### 8.2 Workspace

现状只有两样：`core/taskspace`（按任务划分的 KV 笔记本，带 CAS，视图只能收窄，宿主释放）和一个宿主工作目录。

| 需求 | 现状 |
|---|---|
| Project Workspace（项目上下文、规范、长期计划、共享状态） | 无抽象 |
| Task Workspace 的上下文、计划、记录、状态 | 笔记本与检查点覆盖 |
| 任务的修改文件与测试结果 | 只在内存，文件不隔离 |
| 一个项目多任务并行、跨仓库 | 不支持 |
| 共享只读上下文 | 无 |
| 中断恢复 | 笔记本可恢复，改动记录不可恢复 |
| 防并发改同一资源 | 进程内按路径锁 + 版本校验；`ResourceClaim` 只在单个 run 内 |

归属建议：

- Kernel：保留 `taskspace`、执行环境抽象、租约与写冻结。不引入 Project 概念。
- Harness：任务级工作目录提供者（每任务一个 worktree 或副本）与合并冲突回报，在出现真实的并行写需求时实现；项目只读上下文以装配输入提供。
- 宿主或 `management`：Project 实体、仓库清单、跨任务资源锁、跨仓交付与发布状态。

### 8.3 交付闭环

| 阶段 | 结论 | 缺口 |
|---|---|---|
| 需求 | 支持 | |
| 分析 | 部分 | 只做目标归一，无分析产物 |
| 澄清 | 支持 | 只有自然语言入口 |
| 方案设计 | 不支持 | 无阶段与产物类型，可由宿主定义为普通任务 |
| 计划确认 | 部分 | 只确认目标（H-03） |
| 开发 | 支持 | |
| 代码审查 | 支持 | 结论绑定产物摘要 |
| 测试 | 部分 | planning 无测试门（H-02） |
| 修复 | 部分 | 写任务被拒即整单终止（H-04） |
| 验收 | 支持 | |
| 发布 | 不支持 | 只有提交；效果队列可承载宿主的发布动作 |

阶段状态持久化（单个 JSON 检查点，上限 8MiB）、人工暂停恢复、任务依赖（DAG）支持；多角色是静态声明；失败不联动回滚文件。

## 9. Go 工程质量

| 项 | 结论 |
|---|---|
| 包结构与依赖 | 8 层单向边界由脚本强制，0 finding |
| 接口粒度 | 多数合适；`interfaces.LongTermMemory` 过宽（K-06），`session.Store.Lock` 表达力不足（D-05） |
| API 稳定性 | 有稳定清单、泄漏登记、第三方类型登记与兼容检查；见 E-01、E-02 |
| 错误语义 | 有分类错误与拒绝语义；拒绝文本的信任级别有缺口（G-02） |
| ctx 生命周期 | 持久写用 `WithoutCancel` 加超时；清理路径有界。会话锁不取消 ctx（D-01） |
| goroutine | 抽查了并行分支、审批等待、记忆访问写回：有等待与缓冲通道，`Close` 可等待。忽略 ctx 的审批器或分支会残留（已声明） |
| 数据竞争 | 全仓 `-race` 通过；复现出的并发问题主要是语义问题（D-01、H-01、G-05）；缓存 HTTP 客户端的共享修改是内存数据竞争（K-14） |
| 性能与分配 | 编码器池化并限制回收缓冲大小；本次没有跑基准 |
| 漏洞 | `govulncheck ./...`（goagent）未发现漏洞 |

**Go 1.27 与 encoding/json/v2。** 除 `codec` 外不直接导入 JSON 库。`codec/json` 用 `jsonv1.DefaultOptionsV1()` 调用 v2，编码字节与 v1 一致，因为意图指纹、幂等键、持久记录依赖字节稳定；有 `v1parity_test.go` 守护。配置解码另用 `Strict`。兼容风险两点：`codec/json.RawMessage`、`Number`、`Decoder` 是稳定包暴露的别名（已登记）；`json.Option` 即标准库 `jsonv2.Options`，跟随 Go 版本。`go.mod` 要求 go 1.27.0，下游必须跟进。没有发现不必要的序列化耦合。

## 10. 问题与风险清单

### 10.0 当前代码修复状态（2026-12-25 补注）

> **12-30-2026 独立复核更正**：并非全部解决。H-02、G-09、G-12、O-01、H-09、H-12、E-02 仍有残留，§14 的后台子 Agent 身份与污点丢失已确认成立。残留的修复状态以 [RECHECK_REPORT.md](RECHECK_REPORT.md) 开头为准。

本文是 v0.80.0 快照（goagent `1d4c0d17`）时点的审计结论，下文各条目的“实际实现”“风险矩阵”均描述快照时点。master 后续 15 个提交已处理其中 57 项，各条目“级别/状态/类别”行末追加了“当前代码状态”。未带该标注的条目在当前代码中仍未处理；2026-12-27 对其余 5 条（D-07、K-05、K-09、K-17、E-05）逐条核对代码，均无变化，已各自标注，均属带触发条件的有意推迟；其中 E-05 后来已处理，只剩会话日志压缩推迟。12-30-2026 现状：D-07、K-05、K-09、K-17 决定维持现状，其余（含 E-03、H-10，goagent-harness#22、goagent-examples#14 已合并）已修复、已处理、已缓解或写明边界。风险矩阵（10.1）保留快照时点的等级，不随修复改写。

### 10.1 风险矩阵

| 维度 | 当前设计 | 实现情况 | 主要问题 | 风险等级 |
|---|---|---|---|---|
| Agent Runtime | 声明式 Spec + 单一工具循环 | 稳定 | 纯对话路径缺扩展点 | P2 |
| Cognitive Capability | 能力挂在 builder 接口与钩子上 | 大部分可用 | 部分能力只在特定路径 | P2 |
| Execution Topology | 统一到 `workflow.Graph` | 稳定 | 交接输入、并行重试语义 | P2 |
| Tool System | 宿主确认元数据 + Dispatcher | 直接链路闭环 | 外层包装、远端错误文本 | P1 |
| Governance | ctx 下传权限与预算，Agent 状态持污点 | 部分入口覆盖 | 污点与隔离不跨拓扑、不随重放恢复 | P1 |
| Durable Execution | 意图账本 + 租约 + fencing | 原生 Store 可靠 | 会话锁不取消执行者 | P1 |
| Memory | 独立记录层 + 可换索引 | 功能完整，experimental | 接口按单一实现定形 | P3 |
| MultiAgent | 图构造器 + HandoffTools | 可用 | 治理与 HandoffTools 不一致 | P2 |
| Harness | 固定图解释动态计划 | 可用 | 工作区写丢失、无计划确认、写任务不可返工 | P1 |
| Workspace | 任务笔记本 + 单目录 | 部分 | 无文件隔离与项目层 | P2 |
| Observability | 事件 + otel span | 进程内可用 | 图内 Agent 失败、跨进程断链 | P1 |

分级依据：P0 为默认装配下即可发生的安全、数据损坏或核心正确性问题，本次没有。P1 是需要特定装配或组合触发的同类问题。G-02 的装配是 harness 的默认 MCP 接法，触发还要求远端服务返回带指令的错误文本，因此仍列 P1。K-02 虽在默认装配下发生，但成员仍收到内容、丢的是结构（读码），不按核心正确性问题处理。G-16 与 D-09 需要窄时序窗口（撤销与审批并发；旧执行者停在两次写之间），列 P2。

状态含义：**已确认** = 复现测试或直接代码证据；**疑点** = 读代码推断，未复现；**待验证** = 缺环境或压测；**演进建议** = 当前行为合理，扩展时有风险。

复现说明：标“复现”的项由在快照副本上新增的测试验证，测试不在本仓库内；每项给出了可据以重写的步骤。开发机 CPU 核 0、8 有故障，测试用 `taskset -c 2,3,6-27` 运行。

### 10.2 Governance 与 Tool System

#### G-01 Dispatcher 工具外层的缓存使授权、撤销、预算失效
- 级别/状态/类别：P1 · 已确认（复现）· 安全与治理缺陷；**当前代码状态：已修复（`06a4a78a`，见 CHANGELOG 对应条目）**
- 模块：`internal/execscope`、`tools/middleware`、`builder`
- 代码证据：`internal/execscope/scope.go:61-66`（`TransparentWrapper` 声明必调内层）；`tools/middleware/wrap.go:92-93`（无条件实现）；`caching.go:191-198`（命中不调内层）；`builder/configurable_agent.go:189,207`
- 设计预期：包装过的 Dispatcher 工具仍由 Dispatcher 对每次调用授权（`tools/exposure.go` 文档）
- 实际实现：`Wrap(d.Tools()[i], Caching(...))` 装配下，撤权并绑定 `DeniedTools` 后仍返回缓存数据
- 已有文档与前提：`tools/middleware/README.md:72` 已写明缓存包在 Dispatcher 工具外层会跳过授权、预算、污点与审计；缺陷在于它与 `TransparentWrapper` 契约和 `tools/exposure.go` 的授权承诺矛盾。触发还需工具列入 `WithReadOnlyTools`，且调用带会话 ID、`CallerID` 或 Principal（`caching.go:309-314`）
- 根因：透明性按包装类型声明，不看中间件是否短路；缓存键不含授权状态
- 影响范围：撤权、Scope 过期、污点审批、工具次数预算、审计事件对缓存命中无效。四个仓库中没有这种装配
- 复现/验证：读工具经 Dispatcher 后外包缓存；调用一次；改授权为 Deny；同参数再调用，得到 `cache_hit`，授权回调只被调用 1 次
- 推荐方向：`Caching` 拿到的 `tool` 就是被包装的原工具，用 `execscope.IsDispatched` 判断后在 `Wrap` 时 panic（中间件不返回 error，与 `middleware.Wrap` 对 nil 的处理一致），不需要新的声明协议。只把包装层改成不透明不够：缓存命中仍不经 `Dispatcher` 授权。`IsDispatched` 只能看穿 `middleware.Wrap`，宿主自写的短路中间件与非透明包装仍须靠文档约束
- 破坏性 API：签名不变；原来可装配的组合会在装配时被拒绝

#### G-02 远端工具的拒绝文本进入模型但不产生污点
- 级别/状态/类别：P1 · 已确认（桩工具复现，未经真实 MCP 客户端；依赖 `WithToolErrorsAsRejected`）· 安全与治理缺陷；**当前代码状态：已修复（`0732452c`，见 CHANGELOG 对应条目）**
- 模块：`tools`、`mcp/remote`、harness `preset`
- 代码证据：`tools/dispatcher_admission.go` `labelUntrusted`（对失败与 `RejectedResult` 直接返回）；`mcp/remote/client.go:375`；`harness/preset/mcp.go:158`（默认开启 `WithToolErrorsAsRejected`）
- 设计预期：未登记的远端工具按不可信处理
- 实际实现：成功结果打污点，写工具被拦；服务端返回 IsError 时任意文本进入模型，写工具无审批执行
- 根因：把业务拒绝文本当作框架可信文本
- 影响范围：被攻陷或被注入的 MCP 服务可绕过污点审批。不开该选项时走 Go error，对模型只给 `internal error`
- 复现/验证：远端桩返回拒绝结果，随后模型调用写工具，观察污点集合为空且写入发生
- 推荐方向：不可信工具的非成功结果同样打标签并吸收污点
- 破坏性 API：否（行为收紧）

#### G-03 图编排相邻步骤默认不传污点
- 级别/状态/类别：P1 · 已确认（复现）· 架构设计缺陷；**当前代码状态：已修复（`a43ff72e`，见 CHANGELOG 对应条目）**
- 模块：`builder`、`workflow`、`multiagent`
- 代码证据：`builder/configurable_agent.go:62-77`（污点只经外层 Agent 状态传递；宿主预绑定状态被拒）；`multiagent/step.go` 与 `workflow` 不持有污点
- 设计预期：读取不可信内容后，下游写操作需审批
- 实际实现：`Sequential(reader, writer)` 中 reader 读远端内容，writer 写工具执行，审批请求数为 0；同一 Agent 内同样两步会要求审批
- 规避方式：多个 Agent 共用同一个 `builder.Spec.State` 时污点可跨步骤传递（`builder/spec.go:47`，复现通过），代价是状态一并共享；并行拓扑下未验证
- 根因：污点挂在 Agent 实例状态上，图状态这一数据通道没有标签
- 影响范围：读取与执行分角色的编排；Parallel、Loop、Router、IsolatedStep 同理
- 复现/验证：两个 Agent 顺序组合，审批器计数
- 推荐方向：图运行级的污点集合，随 ctx 传递、随检查点持久化
- 破坏性 API：否（收紧后现有流程会新增审批）

#### G-04 AuthorityScope 过期在审批等待后不复查
- 级别/状态/类别：P2 · 已确认（复现）· 安全与治理缺陷；**当前代码状态：已修复（`522e088d`，见 CHANGELOG 对应条目）**
- 模块：`tools`
- 代码证据：`dispatcher_admission.go` `checkAuthorityScope` 只由授权阶段调用（`dispatcher.go:442`），之后才等待审批
- 设计预期：过期授权不能执行
- 实际实现：审批期间过期，工具照常执行
- 根因：授权与执行之间有可长达任意时间的等待点
- 影响范围：异步或长时间审批
- 复现/验证：Scope 设短过期时间，审批器睡眠超过它再放行
- 推荐方向：`ReserveTool` 处复查过期
- 破坏性 API：否

#### G-05 一次单次审批放行两次并发的相同写调用
- 级别/状态/类别：P2 · 已确认（复现）· 并发与一致性问题；**当前代码状态：已修复（`c2159785`，见 CHANGELOG 对应条目）**
- 模块：`tools/pipeline_approval.go:33-70`
- 代码证据：合并键含租户、主体、委派链、会话、工具、钩子、参数，不含 CallID
- 设计预期：`AllowedOnce` 放行一次执行
- 实际实现：两个不同 CallID，审批 1 次，执行 2 次。注释表明合并是有意的
- 根因：以参数等同性代替调用身份
- 影响范围：非幂等写工具；仅当 `SessionID` 非空时合并审批
- 复现/验证：并发发起两个同参数调用
- 推荐方向：非只读调用把 CallID 纳入合并键
- 破坏性 API：否

#### G-06 未登记危险等级的工具可通过 MaxRiskLevel=low
- 级别/状态/类别：P2 · 已确认（复现）· 安全与治理缺陷；**当前代码状态：已修复（`522e088d`，见 CHANGELOG 对应条目）**
- 模块：`tools`、`interfaces`
- 代码证据：`tools/dispatcher.go:306-321` 清空自报 low；`interfaces/authority.go:186-189` 把空值当 low
- 设计预期：风险上限对未知工具保守
- 实际实现：自报 critical 的工具被拒，没有任何元数据的 `delete_all` 执行成功
- 根因：空值与 low 同级
- 影响范围：使用 MaxRiskLevel 且漏登记的宿主
- 复现/验证：如上两个工具对比
- 推荐方向：设了上限时，未确认的非只读工具按 high
- 破坏性 API：否（行为收紧，需补登记）

#### G-07 工具自声明的持久重试与对账策略无需宿主确认
- 级别/状态/类别：P2 · 已确认（读码）· 接口设计问题；**当前代码状态：已修复（`c2159785`，见 CHANGELOG 对应条目）**
- 模块：`tools/dispatcher_durable.go:19-49`
- 代码证据：工具的 `DurablePolicyProvider`、`ReconcilableTool` 可覆盖默认策略
- 设计预期：影响治理的声明由宿主确认
- 实际实现：第三方工具可让自己的写操作在中断后重跑，并自行认定结果
- 根因：元数据与恢复策略两套信任模型
- 影响范围：引入第三方工具库的宿主
- 复现/验证：自定义写工具声明可重试，中断后恢复
- 推荐方向：`MetadataOverride` 可覆盖重试策略，或明确声明工具代码等同可信代码
- 破坏性 API：取决于方案

#### G-08 默认向 MCP 服务发送完整 Principal，接收辅助函数不验证来源
- 级别/状态/类别：P2 · 已确认（读码）· 安全与治理缺陷；**当前代码状态：已修复（`1c013419`，见 CHANGELOG 对应条目）**；`a2a/remote` 同类默认外发于 2026-12-28 另行收紧，见 CHANGELOG `a2a/remote` 条目
- 模块：`mcp/remote/client.go:20-25,55`
- 代码证据：`attachPrincipalMeta` 默认附带；过滤器可选；`PrincipalFromMeta` 解析未签名数据并称为可信调用方
- 设计预期：身份按需外发，接收端可验证
- 实际实现：租户、角色、委派链默认发给任意远端
- 根因：默认开启
- 影响范围：连接第三方 MCP 服务；服务端若据此鉴权可被伪造
- 复现/验证：桩服务端打印 `_meta`
- 推荐方向：默认不发送；文档写明仅在传输层已认证时可信
- 破坏性 API：是（默认值）

#### G-09 会话级授权撤销不完整
- 级别/状态/类别：P2 · 疑点 · 并发与一致性问题；**当前代码状态：已修复（`c2159785`，见 CHANGELOG 对应条目）**
- 模块：`tools/pipeline_grants.go:87-91,245-258`
- 代码证据：内存命中直接放行不查 `GrantStore`；撤销过滤要求委派链完全相等
- 设计预期：撤销后立即失效
- 实际实现：共享存储的另一实例可能仍放行；按父主体撤销不到子 Agent 名下的授权
- 根因：本地缓存无版本校验
- 影响范围：多实例或有委派的部署
- 复现/验证：两个 Pipeline 共享 Store，一方撤销后另一方调用
- 推荐方向：有 Store 时以 Store 为准或带版本号；撤销支持链前缀
- 破坏性 API：可能（`GrantStore` 契约）

#### G-10 自定义 Validate 在授权之前执行
- 级别/状态/类别：P3 · 已确认（读码）· 接口设计问题；**当前代码状态：已修复（`a87ee1ff`，见 CHANGELOG 对应条目）**
- 模块：`tools/dispatcher.go:541-560,442`
- 代码证据：`Validate` 持有入参指针，先于授权运行
- 设计预期：被拒调用不执行工具侧代码
- 实际实现：被拒调用也运行 Validate，且可改参数（随后按 schema 复验）
- 根因：校验阶段排在授权前
- 影响范围：Validate 内有 IO 或副作用的工具
- 复现/验证：Validate 计数，授权返回 Deny
- 推荐方向：文档要求 Validate 为纯函数
- 破坏性 API：否

#### G-11 AgentStep 与 HandoffTools 的成员治理不一致
- 级别/状态/类别：P2 · 已确认（读码）· 抽象边界不合理；**当前代码状态：已修复（`2a5ca431`，见 CHANGELOG 对应条目）**
- 模块：`multiagent`
- 代码证据：`handoff_tools.go` 对成员调用 `IsolateMember` 并注册 `ModelInvoking: true`；`step.go` 直接调用
- 设计预期：同属多 Agent 的两条路径治理一致或差异可见
- 实际实现：委派链一条路有一条路无；图路径可无预算运行
- 根因：隔离是 `IsolatedStep` 的可选能力
- 影响范围：审批、审计、分支限额
- 复现/验证：两条路径分别记录审批请求中的 DelegationChain
- 推荐方向：Step 构造要求显式给出隔离策略（可为空），文档给差异表
- 破坏性 API：是（若改构造参数）

#### G-12 LineageLimits 前缀不匹配时静默无限
- 级别/状态/类别：P3 · 已确认（读码）· 演进建议；**当前代码状态：已缓解（`e2d2043e`：新增 `Controller.UnmatchedLineage`，宿主在运行结束时查询；框架不自动告警，按分支的工具次数上限仍无）**
- 模块：`core/budget/lineage.go:56-58`
- 代码证据：按 AgentID 路径前缀匹配；无归属请求链为空
- 设计预期：文档已声明前缀无匹配即不限制
- 实际实现：拼写错误的前缀无任何提示；无按分支的工具次数上限
- 根因：字符串约定
- 影响范围：分支限额配置；根总量不受影响
- 复现/验证：配置不存在的前缀
- 推荐方向：运行结束时对从未匹配的前缀告警
- 破坏性 API：否

#### G-13 其他治理细节
- 级别/状态/类别：P3 · 已确认（复现或读码）· 接口与文档；**当前代码状态：已修复（`1c013419`，见 CHANGELOG 对应条目）**
- 模块：`tools`、`multiagent`、`interfaces`、`builder`
- 代码证据：`builder/config_snapshot.go` 未克隆 `TrustedSources`，构造后改原切片会改变 Agent 配置（复现）；`tools/validator.go:429`（公开的 `ValidateAndInvoke` 不经治理）；`multiagent/isolation.go:27-30`（注释称退出撤销授权，实际仅在宿主提供 `RevokeGrants` 时）；`AuthorityScope.ResourceScopes` 仅 writeback 与宿主 provider 消费
- 设计预期：名称与注释和行为一致
- 实际实现：如证据
- 根因：辅助函数与字段语义说明不足；`TrustedSources` 是构造时漏了复制
- 影响范围：使用者误判保护范围
- 复现/验证：阅读对应代码
- 推荐方向：`config_snapshot.go` 中 `slices.Clone(TrustedSources)`；其余改名或补文档
- 破坏性 API：改名则是

#### G-14 无 Principal 时成员委派链为空
- 级别/状态/类别：P3 · 已确认（读码）· 接口与文档；**当前代码状态：已修复（`a87ee1ff`，见 CHANGELOG 对应条目）**
- 模块：`multiagent`
- 代码证据：`multiagent/isolation.go:41-55`：ctx 无有效 Principal 时，收窄后的 Scope 非零则绑定只有 `Subject` 的主体，为零则什么都不绑定；两种情况 `DelegationChain` 都为空
- 设计预期：成员身份可从委派链区分
- 实际实现：如证据。审批授权按主体与委派链匹配（`tools/pipeline_grants.go:89`），零 Scope 分支下成员与父级身份相同
- 根因：没有父主体时无链可续
- 影响范围：未绑定 Principal 的宿主
- 复现/验证：阅读对应代码
- 推荐方向：文档写明需要委派链时宿主必须绑定 Principal
- 破坏性 API：否

#### G-17 未配置授权策略时没有兜底策略
- 级别/状态/类别：P2 · 已确认（读码）· 安全与治理缺陷；**当前代码状态：已修复（`c2159785`，见 CHANGELOG 对应条目）**
- 模块：`tools`
- 代码证据：`tools/dispatcher_admission.go:190-207`（`Authorization == nil` 时只剩 Scope 与污点询问）
- 设计预期：宿主未提供策略时仍有保守的默认裁决（2026-12-18 决定：默认策略只作兜底，宿主可整体替换）
- 实际实现：没有默认策略；未绑定 Scope 且无污点时，任何危险等级的工具直接执行
- 根因：授权提供方是纯可选依赖
- 影响范围：忘记装配授权的宿主
- 复现/验证：读代码核对，未写复现测试
- 推荐方向：提供默认兜底策略，宿主可整体替换；污点审批保持为内核不变量
- 破坏性 API：否（默认行为收紧）

#### G-18 检索租户过滤是可选项，没有强制断言
- 级别/状态/类别：P2 · 已确认（读码）· 安全与治理缺陷；**当前代码状态：已修复（`1c013419`，见 CHANGELOG 对应条目）**
- 模块：`builder`
- 代码证据：`builder/retrieval.go:26-30`（`RetrievalConfig.Filter` 可为 nil）
- 设计预期：多租户装配下缺少租户条件应当失败
- 实际实现：设了 `Filter` 时空条件报错；没设时检索不带任何租户条件，框架不会发现
- 根因：租户隔离完全交给检索器和宿主
- 影响范围：多租户且共用一个检索库的宿主
- 复现/验证：读代码核对，未写复现测试
- 推荐方向：增加要求租户条件的装配开关，缺 `Filter` 时 `Build` 报错
- 破坏性 API：否

#### G-19 单次授权结果不记策略 ID 与版本
- 级别/状态/类别：P2 · 已确认（读码）· 可观测性问题；**当前代码状态：已修复（`c2159785`，见 CHANGELOG 对应条目）**
- 模块：`tools`
- 代码证据：`tools/dispatcher_admission.go`（`authorize`）；授权提供方返回的策略 ID、版本只在 `tools/exposure.go:80` 保留
- 设计预期：事后能查出某次放行或拒绝依据哪个版本的策略
- 实际实现：调用级的放行与拒绝只带原因文本；事件里只有宿主提供的运行级 `PolicyVersion`
- 根因：策略版本只接到了暴露过滤
- 影响范围：需要审计回溯的部署
- 复现/验证：读代码核对，未写复现测试
- 推荐方向：把策略 ID 与版本带到调用事件和审批记录
- 破坏性 API：否（字段新增）

#### G-20 压缩时对话记录不转义结束标记
- 级别/状态/类别：P3 · 已确认（读码）· 安全与治理缺陷；**当前代码状态：已修复（`1c013419`，见 CHANGELOG 对应条目）**
- 模块：`builder/contextpolicy`
- 代码证据：`compaction.go:122`（`transcriptClose`）与 `renderTranscript`（消息内容原样拼接）
- 设计预期：消息内容不能结束记录区段
- 实际实现：含 `</对话记录>` 的内容会让其后文字落在记录之外，摘要模型可能当作指令
- 根因：用文本标记分隔且不转义
- 影响范围：读取不可信内容又启用压缩的 Agent
- 复现/验证：读代码核对，未写复现测试
- 推荐方向：渲染时转义开闭标记（含自定义 `Prompts` 的标记）
- 破坏性 API：否

#### G-21 审批等待信息持久化完整工具参数
- 级别/状态/类别：P3 · 已确认（读码）· 安全与治理缺陷；**当前代码状态：已修复（`1c013419`，见 CHANGELOG 对应条目）**
- 模块：`management/adapters`
- 代码证据：`management/adapters/native.go:217`（`arguments` 写入 Await info）
- 设计预期：持久记录中的敏感内容默认脱敏（2026-12-18 决定：请求体默认只记 hash）
- 实际实现：完整参数随等待点落盘；同时已有 `intent_hash`
- 根因：审批界面需要展示参数，直接存了原值
- 影响范围：参数中带密钥或个人信息的工具
- 复现/验证：读代码核对，未写复现测试
- 推荐方向：默认只存 hash；宿主显式开启并提供脱敏函数时才存正文
- 破坏性 API：可能（审批读取方）

#### G-22 只靠会话日志重放历史时污点丢失
- 级别/状态/类别：P1 · 已确认（复现）· 安全与治理缺陷；**当前代码状态：已修复（`5ef2b891`，污点随会话日志持久化，见 `docs/design/SESSION_TAINT_G22.md`）**
- 修复状态（2026-12-24）：已在分支 `fix/g22-session-taint` 修复；下列证据描述的是 `v0.80.0`。设计见 `docs/design/SESSION_TAINT_G22.md`
- 模块：`core/session`、`builder`
- 代码证据：`builder/session_log.go:33` 在未开 `SessionState` 时不恢复状态；`builder/long_term_memory.go:49-55` 的 `deriveHistory` 只从日志还原消息和图片，不吸收污点
- 设计预期：不可信内容随历史重新进入上下文时，运行仍带污点
- 实际实现：宿主配了 `SessionLog`、未开 `Context.SessionState`（默认关闭）时，同一会话换一个新 Agent 实例，上一轮的不可信工具结果仍在请求里，污点为空，非只读工具不经审批执行
- 根因：污点记在 Agent 状态，不记在日志消息上
- 影响范围：按请求新建 Agent 或进程重启的上述装配。`docs/guides/EXECUTION_GOVERNANCE.md:84` 只说污点随 `Context.SessionState` 持久化，没有说明不开启时历史重放不带污点；第 79 行不给 `recall_history` 声明不可信输出的理由在这种装配下不成立
- 复现/验证：脚本化模型，第一轮调用返回不可信结果的工具，第二轮调用非只读工具。同一实例、新实例开启 `SessionState` 两组都发起污点审批且写工具未执行；新实例只配 `SessionLog` 时污点为空、写工具执行 1 次、没有审批
- 推荐方向：污点随日志消息持久化并在重放时吸收；改好前在指南写明多实例或重启场景须开启 `SessionState`
- 破坏性 API：待定

#### G-23 AuthorityBindingError 被归类为系统故障
- 级别/状态/类别：P3 · 已确认（复现） · 实现错误；**当前代码状态：已修复（`459dfb1e`，见 CHANGELOG 对应条目）**
- 模块：`interfaces`、`errors`
- 代码证据：`interfaces/authority.go:251-261` 只实现 `Error()`
- 设计预期：身份绑定不符归为调用方错误
- 实际实现：`errors.KindOf` 得 `internal`，`IsFault` 为 true
- 根因：错误类型没有实现分类接口
- 影响范围：直接调用 `BindAuthority` 与 `multiagent/isolation.go:41-52` 原样返回的路径会记入故障指标与告警；经 `Scope.Bind` 的已在 `execution/scope.go:301-303` 归为权限拒绝
- 复现/验证：以该错误调用 `errors.KindOf`、`IsFault`
- 推荐方向：实现分类接口，注意 `interfaces` 的导入分层
- 破坏性 API：否（分类结果改变）

#### G-24 CallID 为空时同一节点内的多次写调用共用幂等键
- 级别/状态/类别：P3 · 已确认（读码） · 并发与一致性问题；**当前代码状态：已修复（`459dfb1e`，见 CHANGELOG 对应条目）**
- 模块：`tools`
- 代码证据：`tools/dispatcher.go:491-494` 在无 CallID 时不记日志，`ExecutionKey` 保持父键
- 设计预期：每次写调用有各自的幂等键
- 实际实现：直接调用 Dispatcher 且不传 CallID 时，下游收到相同的键；`Builder` 路径总是传 `call.ID`，不受影响
- 根因：幂等键派生依赖 CallID
- 影响范围：直接使用 Dispatcher 的宿主：下游按键去重会吞掉后续写入
- 复现/验证：读代码核对，未写复现测试
- 推荐方向：持久上下文中非只读工具缺 CallID 时拒绝
- 破坏性 API：行为性破坏

### 10.3 Durable Execution

#### G-15 子 Agent 工具结果持久重放后丢污点
- 级别/状态/类别：P1 · 已确认（复现）· 安全与治理缺陷；**当前代码状态：已修复（`0732452c`，见 CHANGELOG 对应条目）**
- 模块：`tools/runnable_tool.go:227`、`builder/configurable_agent.go:73-74`、`tools/dispatcher_admission.go:269`
- 代码证据：返回值不带 `Labels`；子污点只经内存中的外层状态传给父级；`absorbTaint` 在首次执行与日志回放时只认结果上的不可信标签
- 设计预期：恢复后污点与中断前一致（`absorbTaint` 注释）
- 实际实现：子 Agent 读过不可信内容后父运行中断，换 Agent 实例恢复：父污点为空，原需审批的写操作直接执行（`writes=1 asks=0`）；不中断或同实例恢复时要求审批（`asks=1`）
- 根因：子级污点没有写入工具结果，日志里没有可回放的依据
- 影响范围：子 Agent 作工具、启用持久执行且靠污点拦截写操作的装配。`HandoffTools` 路径仅读码
- 复现/验证：父持久运行在子 Agent 工具之后因审批暂停，换实例恢复后调用非只读工具
- 推荐方向：子 Agent 工具结果携带子级的全部污点来源并随结果记入日志。现有 `absorbTaint` 只读一个 `source` 标签，需改为支持集合；子 Agent 失败时 `labelUntrusted` 跳过失败结果，也要覆盖（读码）。缓解：对该工具设 `MetadataOverride.UntrustedOutput`
- 破坏性 API：否

#### G-16 撤销授权与并发新增授权竞态
- 级别/状态/类别：P2 · 已确认（复现）· 并发与一致性问题；**当前代码状态：已修复（`c2159785`，见 CHANGELOG 对应条目）**
- 模块：`tools/pipeline_grants.go`（`RevokeGrants` 在锁外调用 `GrantStore.Load`）
- 代码证据：`Load` 返回不存在即直接返回；写存储路径 `updateGrants` 不检查撤销代际（读码）
- 设计预期：撤销返回成功后授权不再生效
- 实际实现：撤销返回 nil 后，并发中的授权仍写入存储，可再次匹配
- 根因：读存储与写存储之间没有互斥或版本校验
- 影响范围：启用 `GrantStore` 且撤销与审批并发的部署
- 复现/验证：让新增授权停在写存储处，期间调用 `RevokeGrants`，放行后查 `Grants`
- 推荐方向：授权存储记录带撤销代际，在存储锁内校验后写入；只把 `Load` 移进锁内不够。记录格式变化需升 `grantStoreVersion` 并处理旧记录（现版本不匹配即读取失败）
- 破坏性 API：可能（`GrantStore` 契约）

#### D-01 会话锁实现的 durable.Store 丢租约不取消旧执行者
- 级别/状态/类别：P1 · 已确认（复现）· 并发与一致性问题；**当前代码状态：已修复（`86013763`，见 CHANGELOG 对应条目）**
- 模块：`core/session`、`core/durable/leasestore`、`management`
- 代码证据：`core/session/durable.go:41-43`（原样返回 ctx，注释已说明）；`leasestore/session.go:51-55`；`leasestore/store.go:610`（无 cancel 的持有者忽略丢失）；`management/worker.go:775`
- 设计预期：`durable.Store.Lock` 返回可取消 ctx；`session/store.go:39-42` 称语义相同
- 实际实现：复现中两个执行者同时在临界区（`maxInside=2`），旧步骤 `ctx.Err()` 为 nil
- 根因：`session.Store.Lock` 签名不返回 ctx（D-05）
- 补充复现：旧持有者用新操作键仍可执行副作用且该操作返回成功，只有它对已丢失锁名的快照写入被拒；同键操作返回结果未知，未重复执行。后端不会延长已丢失的租约，只是解锁前反复发续租请求
- 影响范围：用会话支撑持久执行的长步骤。`management` 有单 owner 槽与人工确认，受缓解。`CHANGELOG.md:68` 已声明会话锁不在 v0.80.0 范围；若生产不用会话支撑的 durable，可降为 P2
- 复现/验证：两个 `leasestore` 实例共享内存后端，使一方租约过期，观察旧执行体
- 推荐方向：锁返回可取消 ctx，登记本地期限；测试套件删除 `NoLossCancel`
- 破坏性 API：是

#### D-02 持久图节点内的 Agent 因根 RunID 冲突失败
- 级别/状态/类别：P1 · 已确认（端到端复现）· 实现错误；**当前代码状态：已修复（`06a4a78a`，见 CHANGELOG 对应条目）**
- 模块：`workflow`、`builder`
- 代码证据：`workflow/durable.go:199`（`observe.WithRunID` 无条件覆盖）；`durable_runnable.go:122` 读取执行键，子图 ID 由 `core/durable/operation.go` 的 `ChildKey` 派生；`builder/agent_usage.go:34-46`
- 设计预期：`AsChildRunnable` 支持嵌套组合
- 实际实现（均已复现）：父 Agent 经图工具进入持久子图时，只要启用观察者、绑定用量钩子或绑定根预算，子 Agent 就返回 `agent observation root conflict`，与 AgentID 无关；三者都没有时，父子都设 AgentID 才失败。顶层持久图在绑定根预算且 `RootKey` 与图 RunID 不同时返回 `agent budget root conflict`，同名通过
- 已有文档与前提：`docs/guides/MULTI_AGENT_PATTERNS_CN.md:49` 写明根预算 `RootKey` 须与持久图运行 ID 一致，顶层不同名是文档化的约束；缺陷主要在子图与父 Agent 场景，子图 ID 是派生值，宿主实际难以令 `RootKey` 与之一致
- 根因：图用自己的 ID 覆盖根 RunID，Agent 要求与父调用的根一致
- 影响范围：多 Agent 与 Workflow 组合加可观测或预算。失败即拒绝，不损坏数据
- 复现/验证：Agent 挂图工具，图节点内调用另一个 Agent，分别设置两者 AgentID、观察者、用量钩子、根预算；顶层持久图以与 `RootKey` 不同的 RunID 运行
- 推荐方向：阶段一只改根 RunID 的取值顺序，图 ID 拆成独立字段随 O-02。根 RunID 依次取 ctx 的观测 RunID、`usage.FromContext(ctx).RunID`、预算 `RootKey`、图 ID。没开观察者时父级 RunID 只在用量上下文里，缺这一级仍会冲突
- 破坏性 API：否（子图事件的 run_id 值会变）

#### D-03 旧持有者仍能追加会话事件
- 级别/状态/类别：P2 · 已确认（复现）· 并发与一致性问题；**当前代码状态：已修复（`86013763`，见 CHANGELOG 对应条目）**
- 模块：`core/session/recorder.go:100`
- 代码证据：追加只做预期序号 CAS，不带持有者 token
- 设计预期：fencing 覆盖所有写
- 实际实现：接管后旧 Recorder 先写即成功，新持有者得到 `ErrSessionConflict`
- 根因：同 D-05
- 影响范围：会话历史混入过期内容，合法执行者中断
- 复现/验证：旧新两个 Recorder 依次追加
- 推荐方向：对话事件携带 token，与 D-01 一起改
- 破坏性 API：是

#### D-04 写工具返回普通错误后重跑不经 Reconcile
- 级别/状态/类别：P2 · 已确认（复现到 `durable.Do` 层，未经 Dispatcher）· 实现错误；**当前代码状态：已修复（`3f5d4d45`，见 CHANGELOG 对应条目）**
- 模块：`tools/dispatcher_durable.go:20-26`、`core/durable/operation.go:451`
- 代码证据：默认 `RetryFailed: true`、最多 3 次；Reconcile 只用于中断记录
- 设计预期：注释称写工具默认 fail-closed
- 实际实现：连接重置类错误（服务端可能已生效）下次直接重跑
- 根因：普通错误被当作确定未生效
- 影响范围：自定义写工具。内置 shell、非 GET/HEAD 的 api、MCP、A2A 工具 `MaxAttempts=1`，不受影响。重跑需要对同一 CallID 再次调用
- 复现/验证：有副作用后返回网络错误，重复调用同键，效果执行 3 次、对账 0 次
- 推荐方向：非只读工具默认 `RetryFailed=false`，或失败记录也先对账
- 破坏性 API：否（行为变更）

#### D-05 session.Store.Lock 无法表达锁丢失
- 级别/状态/类别：P2 · 已确认 · 接口设计问题；**当前代码状态：已修复（`86013763`，见 CHANGELOG 对应条目）**
- 模块：`core/session/store.go:39-49`
- 代码证据：签名为 `(unlock func() error, err error)`
- 设计预期：与 `durable.Store.Lock` 语义一致
- 实际实现：自定义实现者无处上报丢失
- 根因：v0.80.0 只改了 `durable.Store`
- 影响范围：D-01、D-03 的根因；`core/session` 是稳定包
- 复现/验证：接口定义
- 推荐方向：在 v1.0.0 前改签名
- 破坏性 API：是

#### D-06 图节点与 Runner 步骤崩溃后无限次重跑
- 级别/状态/类别：P3 · 已确认（读码）· 演进建议；**当前代码状态：已修复（`1c013419`，见 CHANGELOG 对应条目）**
- 模块：`core/durable/runner.go:236-266`、`workflow`
- 代码证据：恢复时无尝试上限与对账
- 设计预期：at-least-once（已声明）
- 实际实现：让进程崩溃的节点每次恢复都重放副作用
- 根因：快照不记尝试次数
- 影响范围：毒消息
- 复现/验证：节点内 `os.Exit` 后反复恢复
- 推荐方向：记录次数，超限停在需人工状态
- 破坏性 API：否

#### D-07 management 单活动 Worker
- 级别/状态/类别：P3 · 已确认（读码）· 演进建议；**当前代码状态：仍未处理（2026-12-27 核对：`management/worker.go:45,148` 仍固定 `default` owner 槽；触发条件是出现水平扩展需求，现无；12-30-2026 实测复核见 `docs/design/P2_P3_FIX.md` 4.6：宿主可用 `RecoverWorkerSlot` 自建主备接管，说明与用例见 goagent #97；多槽不做）**
- 模块：`management`
- 代码证据：固定使用 `default` owner 槽
- 设计预期：单写者
- 实际实现：第二实例无法认领，接管靠宿主确认
- 根因：安全优先的取舍
- 影响范围：无水平扩展与自动故障转移
- 复现/验证：启动两个 Worker
- 推荐方向：有真实扩展需求时按分区划分 owner 槽
- 破坏性 API：视方案

#### D-08 持久化边角
- 级别/状态/类别：P3 · 疑点 · 实现错误；**当前代码状态：已修复（`459dfb1e`，见 CHANGELOG 对应条目）**
- 模块：`core/durable/file_store.go:49,365,458`、`core/session/file.go:81`
- 代码证据：`MkdirAll` 后未 fsync 父目录；会话无锁读
- 设计预期：掉电后记录可恢复
- 实际实现：新建目录项可能丢失；可能读到未落盘尾行
- 根因：目录持久化只做了文件所在目录
- 影响范围：掉电场景
- 复现/验证：需掉电或故障注入测试
- 推荐方向：补父目录 fsync
- 破坏性 API：否

#### D-09 旧执行者迟到写入使预算共享池少算
- 级别/状态/类别：P2 · 已确认（复现，需特定时序）· 并发与一致性问题；**当前代码状态：已修复（`3f5d4d45`，见 CHANGELOG 对应条目）**
- 模块：`core/budget/controller.go:305-321`、`core/budget/pool.go:232`
- 代码证据：`transaction` 先 `pool.settle` 再 `store.Save`；`settle` 按运行写绝对值，账本写入被拒时池已更新
- 设计预期：注释声明两次写之间失败只会让池多算
- 实际实现：会话存储作账本时，接管后旧执行者的写入把池从 3 覆盖为 1；原生 `leasestore.Store` 在后端误删租约时同样少算
- 根因：池写入不受运行租约 fencing 保护
- 影响范围：启用共享池且运行被接管；旧执行者须停在 ctx 检查与池写入之间。新持有者下次写账本会纠正，不再写则一直少算
- 复现/验证：两个控制器共享池，旧持有者租约过期后由新持有者推进，再放行旧写入
- 推荐方向：池记录带持久化的接管代次，拒绝旧代次写入。`durable.Store` 目前不暴露 fencing token。只比账本版本不够：池已写、账本未存时崩溃，拒绝同版本会卡住重试，接受同版本又挡不住同版本的旧写入。直接取较大值会妨碍合法下调
- 破坏性 API：可能（取得接管代次或需改接口；池记录格式须升版本）

#### D-10 嵌套子图 ApprovalNodes 审批时父快照不记录等待
- 级别/状态/类别：P3 · 已确认（复现）· 接口设计问题；**当前代码状态：已文档化边界（`e2d2043e`：人工介入指南写明以 `WaitError` 为准）**
- 模块：`workflow/durable_runnable.go:126`、`workflow/durable.go:425`、`workflow/interrupt.go:28`
- 代码证据：子图须在 Resumable 操作内运行；父图只把中断类等待记入快照
- 设计预期：父快照能反映子图在等审批
- 实际实现：子图直接作父节点时审批与 Await 都报错。包在 Resumable `durable.Do` 中时，`ApprovalNodes` 审批返回等待错误而父快照 `waiting=false`，用 `Run` 加 `WithResume` 可恢复；`durable.Await` 则记入父快照（`waiting=true`），`Resume` 可续跑。两者副作用都只执行一次
- 根因：审批续接走 `WaitError`，没有进入图快照
- 影响范围：靠父快照判断待办的宿主
- 复现/验证：嵌套图子节点分别用 `ApprovalNodes` 与 `durable.Await`，检查父快照
- 推荐方向：父快照记录子图审批等待，或在文档写明以返回的 `WaitError` 为准
- 破坏性 API：否

#### D-11 内存 Store 写入忽略 ctx
- 级别/状态/类别：P3 · 已确认（读码）· 实现错误；**当前代码状态：已修复（`1c013419`，见 CHANGELOG 对应条目）**
- 模块：`store/memory`
- 代码证据：`store/memory/memory.go:73`（`PutWithMetadata` 接收 ctx 但不检查）
- 设计预期：已取消的 ctx 不再产生写入
- 实际实现：取消或超时后仍写入
- 根因：内存实现没有阻塞操作，省略了检查
- 影响范围：用内存 Store 测试取消语义的调用方会得到与持久后端不同的结果
- 复现/验证：读代码核对，未写复现测试
- 推荐方向：写入前检查 `ctx.Err()`
- 破坏性 API：否

#### D-12 taskspace 提交用无超时的 WithoutCancel
- 级别/状态/类别：P3 · 已确认（读码） · 错误处理；**当前代码状态：已修复（`459dfb1e`，见 CHANGELOG 对应条目）**
- 模块：`core/taskspace`、`core/durable/leasestore`
- 代码证据：`core/taskspace/store.go:301,304`；leasestore `saveAll` 把 ctx 直接传给 `Backend.SaveSnapshots`
- 设计预期：脱离取消后仍有超时上限，同 `core/durable/runner.go:258`
- 实际实现：后端挂起时提交不返回
- 根因：漏套 `WithTimeout`
- 影响范围：任务工作区提交
- 复现/验证：读代码核对
- 推荐方向：套超时
- 破坏性 API：否

#### D-13 删除会话后命名锁文件残留
- 级别/状态/类别：P3 · 已确认（复现） · 资源清理；**当前代码状态：已修复（`459dfb1e`，见 CHANGELOG 对应条目）**
- 模块：`core/session`
- 代码证据：`core/session/file.go:141` 创建 `<会话>.<名称>.lock`，`Delete`（420 起）只删数据文件与 `<会话>.lock`
- 设计预期：删会话清掉其锁文件
- 实际实现：目录残留命名锁文件
- 根因：删除路径未枚举命名锁
- 影响范围：文件存储的长期运行部署
- 复现/验证：创建命名锁后删会话，列目录
- 推荐方向：删除时清理同前缀锁文件，逐个加锁后删
- 破坏性 API：否

### 10.4 Observability

#### O-01 MCP 与 A2A 不传 trace 上下文，检查点也不保存
- 级别/状态/类别：P2 · 已确认 · 功能尚未实现；**当前代码状态：已修复（`1c013419`，见 CHANGELOG 对应条目）**
- 模块：`mcp/remote`、`a2a/remote`、`core/durable`
- 代码证据：`mcp/remote/client.go:22,55` 的 `_meta` 只有 Principal；`a2a/remote/client.go:93-102` 只加主体头；`management/types.go:140` 只存 TraceID
- 设计预期：请求到外部服务可串起一条链
- 实际实现：链路在进程边界与每次恢复处断开
- 根因：框架自身未调用传播器
- 影响范围：分布式追踪。HTTP 出入站可由宿主接入 otelhttp（`a2a/remote`、`mcp/remote` 接收宿主 Transport，`management` 是普通 `http.Handler`），stdio MCP 没有入口；缺的是跨异步边界的持久化
- 复现/验证：桩服务端检查请求头与 `_meta`
- 推荐方向：出站写 `traceparent`；快照记录 SpanContext，恢复时建 link
- 破坏性 API：否

#### O-02 事件与 span 缺关联字段
- 级别/状态/类别：P2 · 已确认（复现子图 RunID）· 架构设计缺陷；**当前代码状态：已修复（`1c013419`，见 CHANGELOG 对应条目）**
- 模块：`core/observe`、`workflow`
- 代码证据：`core/observe/event.go:43` 无 SessionID、WorkflowID、工具 CallID，CallID 只折进 OperationKey 哈希；span 只有 `goagent.run_id`、`goagent.path`
- 设计预期：可从会话或模型 tool_call 反查执行
- 实际实现：子图 run_id 是派生哈希且无父 RunID
- 根因：RunID 一个字段承担两种身份
- 影响范围：排障与审计
- 复现/验证：记录嵌套图事件的 run_id
- 推荐方向：增加字段并写入 span
- 破坏性 API：否

#### O-03 TelemetryProvider 与 DistributedTracer 接不起来
- 级别/状态/类别：P3 · 已确认（读码；复现用的是原生 SDK provider）· 接口设计问题；**当前代码状态：已修复（`459dfb1e`，见 CHANGELOG 对应条目）**
- 模块：`observability`
- 代码证据：`telemetry.go:198` 只暴露 Tracer；`tracing_distributed.go:23-34` 只用全局对象且不装传播器
- 设计预期：全局 provider 由宿主决定（有测试的有意设计）
- 实际实现：宿主拿不到 TracerProvider 装为全局，默认注入出空 header
- 根因：缺访问器
- 影响范围：用内置遥测组件的宿主
- 复现/验证：不装全局传播器时调用 `InjectContext`，header 为空
- 推荐方向：暴露 `TracerProvider()` 或让 helper 接收注入
- 破坏性 API：否

#### O-04 内置指标未接入执行路径
- 级别/状态/类别：P3 · 疑点（按引用搜索）· 功能尚未实现；**当前代码状态：已修复（新增 `observability.ObserverMetrics`，基于 `observe.Observer` 汇总执行事件；旧的手动记录函数 `GetMetrics` 等保留且仍无内核调用方）**
- 模块：`observability/metrics.go`
- 代码证据：包外没有调用方；非测试代码没有导入 `observability/`，全仓只有 `codec/tags_test.go` 导入，内核不导出指标（`telemetry.go:205-209` 已声明）
- 设计预期：执行指标可直接采集
- 实际实现：宿主需用 `observe.Observer` 自行汇总
- 根因：指标组件未与事件流连接
- 影响范围：指标
- 复现/验证：引用搜索
- 推荐方向：提供一个基于 Observer 的指标实现，或删除未接入部分
- 破坏性 API：删除则是

#### O-05 工具 panic 不触发 `WithPanicHook`
- 级别/状态/类别：P2 · 已确认（Dispatcher 路径复现，其余 recover 处仅读码）· 实现错误；**当前代码状态：已修复（`522e088d`，见 CHANGELOG 对应条目）**
- 模块：`core/panic_handler.go:28-39`、`tools/dispatcher_execute.go:131` 等 recover 处
- 代码证据：hook 只在 `core` 的 `panicToError` 中调用
- 设计预期：宿主挂接的 panic 上报覆盖工具执行
- 实际实现：Dispatcher 内工具 panic 返回错误，hook 调用 0 次
- 根因：各包自行 recover，没有经过统一出口
- 影响范围：依赖 hook 做告警的宿主
- 复现/验证：ctx 绑定 `WithPanicHook` 后经 Dispatcher 调用会 panic 的工具
- 推荐方向：各 recover 处统一经带 hook 的转换函数
- 破坏性 API：否

### 10.5 Runtime、认知与拓扑

#### K-01 上下文压缩与循环扩展点只对带工具的循环有效
- 级别/状态/类别：P2 · 已确认（复现）· 架构设计缺陷；**当前代码状态：已修复（`21e95e73`，见 CHANGELOG 对应条目）**
- 模块：`builder`
- 代码证据：`builder/spec.go:99-125`、`loop_hooks.go:20`、`builder.go:199-202`
- 设计预期：扩展点限定工具流是声明过的；但压缩与是否有工具无关
- 实际实现：零工具 Agent 配 `Spec.Compaction`，Build 报错要求至少一个工具
- 根因：纯对话与工具循环两条路径
- 影响范围：压缩、PreStep、TurnStopping、请求与响应钩子、Offload、Handle；`RequestError` 原样重试对无工具流式回答仍生效（`builder/loop_hooks.go:18-23`）
- 复现/验证：无工具 Spec 配置 Compaction 后 Build
- 推荐方向：纯对话作为工具集为空的单轮循环走同一路径
- 破坏性 API：否

#### K-02 HandoffTools 交给成员的输入是结构体打印结果
- 级别/状态/类别：P2 · 已确认（复现）· 实现错误；**当前代码状态：已修复（`0732452c`，见 CHANGELOG 对应条目）**
- 模块：`multiagent`、`builder`
- 代码证据：`handoff_tools.go:200` 直接传 `HandoffPacket`；`builder.go:28-30` 默认序列化是 `fmt.Sprintf("%v")`
- 设计预期：类型化交接契约
- 实际实现：成员模型收到 `{h1 {  [] [] [] 0 0001-01-01 ...}  refund [] ...}`，字段名全部丢失
- 根因：协作契约依赖默认序列化器
- 影响范围：所有使用默认序列化的交接成员
- 复现/验证：记录成员收到的 user 消息
- 推荐方向：交接前用 `codec/json` 编码
- 破坏性 API：否

#### K-03 持久并行中 Agent 分支无法靠重跑恢复
- 级别/状态/类别：P2 · 已确认（复现）· 抽象边界不合理；**当前代码状态：已文档化边界（行为未改）（`2a5ca431`，见 CHANGELOG 对应条目）**
- 模块：`workflow`、`builder`
- 代码证据：`workflow/durable_parallel.go:103-111,151`（重跑时分支执行键不变）；`builder/model_call.go:295-301`
- 设计预期：保留成功分支、重跑失败分支；单节点模型失败不续跑是声明过的
- 实际实现：一次模型 503 后，同一 run ID 之后恒返回 `needs host attention`，成功分支结果一起作废
- 根因：并行重试语义与操作日志策略未对齐，且没有裁决操作记录的公开接口
- 影响范围：持久并行里的 Agent 分支。回合内重试钩子可缓解
- 复现/验证：分支模型首次返回 503，同一 run ID 再运行两次
- 推荐方向：文档写明，或提供宿主显式裁决接口。不建议默认自动重发模型请求
- 破坏性 API：否

#### K-04 运行中控制只支持直接运行的 Agent
- 级别/状态/类别：P2 · 已确认（读码）· 抽象边界不合理；**当前代码状态：已文档化边界（行为未改）（`2a5ca431`，见 CHANGELOG 对应条目）**
- 模块：`builder`、`multiagent`
- 代码证据：`builder/handle.go:266`、`runnable.go:18`、`multiagent/step.go:73`
- 设计预期：控制能力与拓扑无关
- 实际实现：Steer、Inject、Followup、Redirect 与 Handle 事件经任何拓扑后不可用
- 根因：控制入口挂在具体类型上
- 影响范围：多 Agent 场景的人工干预
- 复现/验证：接口签名
- 推荐方向：按步骤名投递 inbox，或文档写明不支持
- 破坏性 API：否

#### K-05 multiagent 绑定具体 Agent 输出类型
- 级别/状态/类别：P3 · 已确认 · 演进建议；**当前代码状态：仍未处理（2026-12-27 核对：`multiagent/step.go:69,78,95`、`handoff_tools.go:134` 仍绑定 `*builder.AgentOutput`；触发条件是出现第二种 Agent 实现，现无；12-30-2026 实测复核见 `docs/design/P2_P3_FIX.md` 4.6：非 `builder` 构造的 Agent 返回该类型即可接入，示例与用例见 goagent #97，不抽接口）**
- 模块：`multiagent`
- 代码证据：`step.go:73-75`、`handoff_tools.go`、`handoff.go`
- 设计预期：当前只有一种 Agent 实现
- 实际实现：成员须产出 `*builder.AgentOutput`；`Step[T]` 是异构出口
- 根因：直接引用
- 影响范围：第二种 Agent 实现接入
- 复现/验证：类型签名
- 推荐方向：出现第二种实现时提取最小结果接口
- 破坏性 API：是（届时）

#### K-06 LongTermMemory 接口按单一实现定形
- 级别/状态/类别：P3 · 已确认 · 演进建议；**当前代码状态：已修复（`05d918a0`，见 CHANGELOG 对应条目）**
- 模块：`interfaces/long_term_memory.go:29-55`、`memory/record.go:19-33,178`
- 代码证据：含快照与回填、缓存版本、擦除时限；记录种类是封闭集合
- 设计预期：接口标明 experimental，第二实现后冻结
- 实际实现：它位于稳定包 `interfaces`；召回固定在首步、写入固定为整轮抽取
- 根因：单一实现反推接口
- 影响范围：图记忆、工作记忆等只能走工具旁路
- 复现/验证：尝试写第二实现
- 推荐方向：v1.0.0 前移出稳定承诺或把缓存与擦除拆为可选接口。另外 `docs/API_STABILITY.md` 没有符号级实验豁免，稳定包内的实验接口改方法集仍会被兼容检查拦下，需补规则或按破坏性变更处理
- 破坏性 API：是

#### K-07 记忆按命名空间单一状态块存储
- 级别/状态/类别：P3 · 待验证 · 演进建议；**当前代码状态：已文档化边界（容量/语义已写明，行为未改）（`05d918a0`，见 CHANGELOG 对应条目）**
- 模块：`memory/memory.go:52-60,619`
- 代码证据：`MaxStateBytes` 默认 8MiB（宿主可改），状态按块增量提交，读取后整体解压缓存并在进程内排序
- 设计预期：长期记忆容量可预期
- 实际实现：容量与写放大有硬上限；外部索引不替换记录存储
- 根因：记录层复用 `durable.Store` 快照
- 影响范围：大量记录的命名空间
- 复现/验证：按目标记录量压测
- 推荐方向：文档写明容量约束，压测后决定
- 破坏性 API：否

#### K-08 同一节点内两次使用同一 DurableScope
- 级别/状态/类别：P3 · 部分复现 · 接口设计问题；**当前代码状态：已修复（`a87ee1ff`，见 CHANGELOG 对应条目）**
- 模块：`builder/durable_turn.go:322`、`config_options.go:57-59`
- 代码证据：键由父键与 scope 组成
- 设计预期：同级唯一（注释要求）
- 实际实现：输入不同时拒绝回放（已复现）；输入相同时静默回放第一次结果（读码推断）
- 根因：唯一性靠约定
- 影响范围：循环内复用同一 scope
- 复现/验证：节点内调用两次
- 推荐方向：注释写明须换 scope
- 破坏性 API：否

#### K-09 单一模块承载超出 Kernel 的内容
- 级别/状态/类别：P3 · 已确认 · 演进建议；**当前代码状态：仍未处理（2026-12-27 核对：`go.mod` 仍同模块含三家 LLM SDK、MCP、A2A、gRPC；按推荐方向现在不拆，触发条件是出现实际依赖冲突；12-30-2026 实测复核见 `docs/design/P2_P3_FIX.md` 4.6：只用内核的宿主不会编译进 LLM SDK 与 gRPC，不拆）**
- 模块：goagent `go.mod`
- 代码证据：三家 LLM SDK、MCP、A2A、gRPC 导出器与 `management`、`evaluation`、`devtools` 同模块；`builder` 实际只编译进 7 个外部模块
- 设计预期：Kernel 轻量
- 实际实现：编译轻，模块图重，下游版本选择受这些依赖影响
- 根因：单模块
- 影响范围：依赖冲突与升级面
- 复现/验证：`go list -deps` 对比 `go.mod`
- 推荐方向：现在不拆；`management` 保持 experimental；出现实际依赖冲突时按提供方与协议拆模块
- 破坏性 API：是（模块路径，届时）

#### K-10 会话回退与记忆无联动
- 级别/状态/类别：P3 · 已确认 · 演进建议；**当前代码状态：已修复（`05d918a0`，见 CHANGELOG 对应条目）**
- 模块：`core/session`、`memory`
- 代码证据：`memory/README.md:76` 要求宿主调用 `Rewound`
- 设计预期：已声明由宿主负责
- 实际实现：漏调则被回退轮次的记忆仍可召回
- 根因：两个子系统独立
- 影响范围：使用回退的应用
- 复现/验证：回退后召回
- 推荐方向：在装配层提供一个同时回退两者的调用
- 破坏性 API：否

#### K-11 持久运行不做超限后的压缩恢复
- 级别/状态/类别：P3 · 已确认（读码）· 功能尚未实现；**当前代码状态：已文档化边界（容量/语义已写明，行为未改）（`05d918a0`，见 CHANGELOG 对应条目）**
- 模块：`builder/spec.go:116`
- 代码证据：有日志时放弃替换消息
- 设计预期：持久模式不允许替换消息（README 已说明）
- 实际实现：超限只能靠 PreStep 预防
- 根因：替换后的消息未进日志
- 影响范围：持久长任务
- 复现/验证：持久运行触发上下文超限
- 推荐方向：文档在 Compaction 处写明；需要时把替换消息记为新意图
- 破坏性 API：否

#### K-12 经 `plugin.Dispatch` 构建时漏检钩子名冲突
- 级别/状态/类别：P2 · 已确认（复现）· 实现错误；**当前代码状态：已修复（`522e088d`，见 CHANGELOG 对应条目）**
- 模块：`plugin/install.go`、`builder/hooks.go:92-96`
- 代码证据：`plugin.Dispatch` 把工具换成 Dispatcher 工具但不设 `Spec.Dispatcher`；`validateHooks` 只在后者非空时并入管道钩子
- 设计预期：循环钩子与管道钩子合成一张图，名字唯一、写入不冲突
- 实际实现：同名钩子经 `plugin.Dispatch` 构建无错误，经 `Spec.Dispatcher` 报重名
- 根因：两条装配路径的校验入口不同
- 影响范围：同时使用插件派发与循环钩子的宿主
- 复现/验证：两种装配各注册同名的管道钩子与请求钩子后 `Build`
- 推荐方向：`plugin` 装配时合并校验管道钩子声明
- 破坏性 API：否

#### K-13 插件工具与 `NewGovernedSpec` 不能组合
- 级别/状态/类别：P3 · 已确认（复现）· 接口设计问题；**当前代码状态：已文档化边界（容量/语义已写明，行为未改）（`05d918a0`，见 CHANGELOG 对应条目）**
- 模块：`plugin/install.go`、`execution/governed.go`
- 代码证据：`Compose` 把插件工具写进 `Spec.Tools`，治理装配使用 `Spec.Dispatcher`
- 设计预期：插件可装进治理装配
- 实际实现：`Build` 报 Dispatcher 与 Tools 混用；失败即拒绝，不会降级
- 根因：插件装配没有向已有 Dispatcher 注册工具的路径
- 影响范围：想在治理装配上使用插件工具的宿主
- 复现/验证：对 `NewGovernedSpec` 的结果 `Compose` 带工具的插件后 `Build`
- 推荐方向：插件工具注册进宿主的 Registry，或文档写明不支持
- 破坏性 API：可能

#### K-14 缓存的 HTTP 客户端可被共享修改
- 级别/状态/类别：P3 · 已确认（`-race` 复现）· 并发与一致性问题；**当前代码状态：已修复（`05d918a0`，见 CHANGELOG 对应条目）**
- 模块：`utils/httpclient`（`GetOrCreateClient`）
- 代码证据：相同配置返回同一指针，客户端带 `SetHeader` 等修改方法；FIFO 淘汰时不关闭空闲连接（读码）
- 设计预期：缓存对象不被调用方互相影响
- 实际实现：两个调用方并发 `SetHeader` 报数据竞争。未见生产代码修改缓存客户端；空闲连接 90 秒超时回收
- 根因：复用的是可变对象
- 影响范围：修改返回客户端的调用方
- 复现/验证：并发对两次获取的结果 `SetHeader`，带 `-race`
- 推荐方向：返回副本，或文档禁止修改
- 破坏性 API：否

#### K-15 Agent 实例可以切换会话
- 级别/状态/类别：P2 · 已确认（读码）· 接口设计问题；**当前代码状态：已修复（`e6664c03`，见 CHANGELOG 对应条目）**
- 模块：`builder`
- 代码证据：`builder/session_log.go:32` 起（`restoreSessionState` 换会话时载入另一份状态）
- 设计预期：一个 `ConfigurableAgent` 实例终身绑定一个会话，换会话报错，忙时直接报错（2026-12-18 决定）；`QUICKSTART_CN.md:90` 要求跨会话并发时另建 Builder
- 实际实现：换会话不报错，同会话并发排队并计入 `Timeout`（该文档写明的现行行为）。未启用 `SessionState` 时，实例状态与污点跨会话保留
- 根因：约定只写在文档里，没有用结构强制
- 影响范围：复用实例处理多个会话的宿主
- 复现/验证：读代码核对，未写复现测试
- 推荐方向：实例记录首次绑定的会话，之后不同即报错；忙时直接报错，不排队
- 破坏性 API：是（行为，`QUICKSTART_CN.md:90` 及英文版同步改）

#### K-16 没有请求级上下文预算
- 级别/状态/类别：P2 · 已确认（读码）· 架构设计缺陷；**当前代码状态：已修复（`05d918a0`，见 CHANGELOG 对应条目）**
- 模块：`builder/contextpolicy`
- 代码证据：`offload.go:308-320`（恢复上限按 `len/3` 估算，只管卸载内容）；`EstimateTokens` 同一算法
- 设计预期：提示段、记忆、检索、历史与工具结果在同一请求预算内分配
- 实际实现：各来源各自限额，没有总额裁决；Token 用字节数估算
- 根因：上下文策略逐个叠加，没有汇总点
- 影响范围：长会话或多来源注入时超出模型窗口，靠超限后的压缩恢复
- 复现/验证：读代码核对，未写复现测试
- 推荐方向：请求组装处按段记录清单并统一裁剪
- 破坏性 API：否

#### K-17 记忆作业与无 ID 写入的重试会重复
- 级别/状态/类别：P3 · 已确认（读码与注释声明）· 并发与一致性问题；**当前代码状态：仍未处理（2026-12-27 核对：无 ID 的 `Remember` 仍每次生成新 ID，`memory/README.md:87` 已写明“用同一个 ID 重试才是幂等的”；`TestReplayAfterDoneJobsPruned`（`memory/job_test.go:483`）仍固定完成记录过保留期后的重跑行为，水位判重未做；作业重跑语义已写入 `memory/README.md` 的 `Enqueue` 行，行为未改；2026-12-29 决定维持现状，水位判重会静默丢失记忆或误判已完成，理由见 `docs/design/P2_P3_FIX.md` 4.5）**
- 模块：`memory`
- 代码证据：`memory/memory.go:311`（ID 留空时重试写出两条，注释已声明）；`:967`（完成记录过保留期删除）；`memory/job_test.go:483-542`
- 设计预期：重试同一请求最终状态一致
- 实际实现：无 ID 的 `Remember` 不幂等；`DoneJobs` 删除后同键作业在期间没有遗忘时会重跑，有遗忘则丢弃。两者都是声明或测试固定的行为
- 根因：幂等依赖调用方给 ID，判重记录有保留期
- 影响范围：超时重试写记忆的调用方
- 复现/验证：现有测试 `TestReplayAfterDoneJobsPruned`
- 推荐方向：文档保持声明；需要幂等的调用方指定 ID；作业判重按单调水位而非键集合
- 破坏性 API：否

#### K-18 Gemini 断流与空流不重试
- 级别/状态/类别：P2 · 已确认（分类差异复现，触发路径读码） · 实现错误；**当前代码状态：已修复（`522e088d`，见 CHANGELOG 对应条目）**
- 模块：`llm/providers/gemini.go`
- 代码证据：`:155,251,347` 返回裸 `io.ErrUnexpectedEOF`
- 设计预期：与 `openai_stream.go` 一致，归为可重试的网络错误
- 实际实现：`ClassifyError` 给出 `unknown`、不可重试；包成 `ProviderError` 后才是 `network`、可重试
- 根因：三处未经 `geminiProviderError` 包装
- 影响范围：Gemini 调用的瞬时故障直接失败
- 复现/验证：对比两种错误的 `ClassifyError` 结果
- 推荐方向：三处改用 `geminiProviderError`
- 破坏性 API：否

#### K-19 零值 ProviderError 调用 Error 会 panic
- 级别/状态/类别：P3 · 已确认（复现） · 实现错误；**当前代码状态：已修复（`a87ee1ff`，见 CHANGELOG 对应条目）**
- 模块：`llm/provider_error.go`
- 代码证据：`:37`
- 设计预期：导出类型的零值可安全使用
- 实际实现：`(&llm.ProviderError{}).Error()` panic；内置 Provider 构造时都带 `Err`
- 根因：未判 nil
- 影响范围：第三方 Provider
- 复现/验证：直接调用零值的 `Error`
- 推荐方向：判 nil
- 破坏性 API：否

### 10.6 Harness 与 Workspace

#### H-01 同一装配内多会话共享观察状态，整文件写丢失更新
- 级别/状态/类别：P1 · 已确认（复现）· 并发与一致性问题；**当前代码状态：已修复（`06a4a78a`，见 CHANGELOG 对应条目）**
- 模块：goagent `harness/env`、harness `tools/coding`
- 代码证据：`harness/env/observed.go:13-16,54-60`（按路径记录版本，不分会话）；`tools/coding/workspace.go:96-100`；`file_tools.go:133`
- 设计预期：`tools/coding/README.md:69` 读后被外部改动则拒绝写
- 实际实现：A 读、B 读、B 写、A 写全部成功，B 的内容消失；`Changes`、`Revert` 也跨会话混杂
- 根因：先读后改的主体应是会话，实现按 Workspace
- 影响范围：一个装配服务多个会话且写同一目录（`preset/plan.go:35` 表明单装配多会话受支持）。一会话一装配不受本条影响，linter 撤销另见 H-13
- 复现/验证：两会话对同一 Workspace，两个会话经 `tools.WithSessionID` 绑定，按上述顺序调用 `write_file`
- 推荐方向：按会话键保存观察状态与原始内容；同一目录的各会话仍共用 `editMu`，否则 linter 撤销会覆盖其他会话的写入（H-13）
- 破坏性 API：否

#### H-02 结束前验证依赖内存改动记录
- 级别/状态/类别：P2 · 已确认（读码）· 实现错误；**当前代码状态：已修复（goagent-harness `0ef5e79c`，PR #16：`ChangeJournal` 持久化改动记录；重启前的改动不可 `Revert`，已声明）**
- 模块：harness `preset/verifystop.go:52`、goagent `harness/env/checkpoint.go:26,30`
- 代码证据：无改动记录即放行。命令改动不记录、次数用尽后按模型答复结束是类型注释与 README 已声明的限制
- 设计预期：任务的改动在结束前经过验证
- 实际实现：重启后续跑时门禁跳过；放行结果无“未验证”标记
- 根因：门禁条件取自进程内记录
- 影响范围：编码场景质量门
- 复现/验证：写文件后重建 Workspace 再触发结束
- 推荐方向：持久记录写类调用或以 git 状态判定
- 破坏性 API：否

#### H-03 planning 没有计划确认门
- 级别/状态/类别：P2 · 已确认 · 功能尚未实现；**当前代码状态：已修复（goagent-harness `37a5d70c`，PR #18：可选的 `ConfirmPlan` 确认门，默认关闭）**
- 模块：harness `planning`
- 代码证据：`graph.go:118-131` validate 后进入 select；等待点只有目标问题与目标确认
- 设计预期：交付流程需要计划确认（文档未声称已有）
- 实际实现：只有逐个写动作审批，人看不到整体计划；重规划同样无人确认
- 根因：固定图无该节点
- 影响范围：需要先确认再开发的产品流程
- 复现/验证：检查等待类型
- 推荐方向：可选节点，审批绑定计划修订与摘要
- 破坏性 API：否（状态版本须升）

#### H-04 写任务复审不通过整单终止，重试不带复审意见
- 级别/状态/类别：P2 · 已确认 · 接口设计问题；**当前代码状态：已修复（goagent-harness `37a5d70c`，PR #18：`Member.Reworkable` 写任务返工一次并带限长审查意见；未声明的成员行为不变）**
- 模块：harness `planning`
- 代码证据：`slots.go:156`、`ready.go:190-194,313`、`repair.go:33`
- 设计预期：效果已发生时不得换 ID 绕过（已声明，对外部效果正确）
- 实际实现：开发、审查、修改、再审的回路对写任务不成立；只读重试是同样输入
- 根因：未区分工作区内可覆盖的写与外部效果
- 影响范围：编码返工
- 复现/验证：复审返回不通过
- 推荐方向：Assignment 带限长复审意见；成员显式声明可返工后以新尝试执行
- 破坏性 API：否（语义变化须升状态版本）

#### H-05 运行中不能外部增删改子任务
- 级别/状态/类别：P3 · 已确认 · 功能尚未实现；**当前代码状态：已修复（goagent-harness `37a5d70c`，PR #18：确认点接受宿主修订稿；运行中任意时刻的修改不支持）**
- 模块：harness `planning`
- 代码证据：计划只经 `replan.go:16` 由图内节点采纳
- 设计预期：文档未承诺
- 实际实现：宿主无法提交修订
- 根因：无对应等待点
- 影响范围：人工调整计划
- 复现/验证：公开 API
- 推荐方向：在 H-03 的确认点接受修订稿
- 破坏性 API：否

#### H-06 并行写成员与并发 run 共享一个目录
- 级别/状态/类别：P2 · 已确认（读码）· 演进建议；**当前代码状态：已文档化边界（goagent-harness `40f6940c`，PR #17：`planning` README 写明单仓单写 run；任务级 worktree 未实现）**
- 模块：harness `preset`、`planning`
- 代码证据：`preset/planning.go:158,208` 要求 Root 相同；`ready.go:205` 资源声明只在本波次比较
- 设计预期：声明不冲突即可并行
- 实际实现：声明不全或两个 run 之间无任何占用登记
- 根因：隔离依赖静态声明
- 影响范围：一项目多任务
- 复现/验证：两个成员声明不同资源，经 `run_command` 写同一文件
- 推荐方向：文档写明单仓单写 run；需要并行时提供任务级 worktree
- 破坏性 API：视方案

#### H-07 harness 无兼容检查与发布
- 级别/状态/类别：P2 · 已确认 · 测试覆盖不足；**当前代码状态：已修复（goagent-harness `b5a8edf0`，PR #13：`scripts/check_api_compat.sh` 与 CI 作业；已发布 v0.1.0、v0.1.1，CI 日志确认检查已实际比较基线，不再跳过）**
- 模块：harness CI
- 代码证据：`ci.yml` 无兼容与发布步骤；远端无 tag；contrib 钉伪版本
- 设计预期：可被下游稳定依赖
- 实际实现：下游只能钉提交
- 根因：尚未建立发布流程
- 影响范围：contrib 与产品方
- 复现/验证：`git ls-remote --tags`
- 推荐方向：打 tag，复用 goagent 兼容脚本
- 破坏性 API：否

#### H-08 contrib CI 以 go.work 覆盖版本，发布组合未测试
- 级别/状态/类别：P2 · 已确认（含本地实跑）· 测试覆盖不足；**当前代码状态：已修复（goagent-contrib `8255c466`，PR #38：`go mod tidy` 与 `GOWORK=off` 独立编译作业；另发现 `management` 同样受影响，一并修复）**
- 模块：contrib CI、`integration/distributedmemory`
- 代码证据：`ci.yml:78-99` 检出固定 core 提交并 `go work use` 全部模块
- 设计预期：使用者按各模块 `go.mod` 能编译
- 实际实现：`GOWORK=off` 下 `integration/distributedmemory` 报 `updates to go.mod needed`
- 根因：CI 只测组合后的版本
- 影响范围：模块使用者
- 复现/验证：各模块 `GOWORK=off go vet ./...`
- 推荐方向：增加 `GOWORK=off` 作业并修 `go.mod`
- 破坏性 API：否

#### H-09 版本漂移
- 级别/状态/类别：P3 · 已确认 · 演进建议；**当前代码状态：已修复（goagent-contrib `67677dd1`，PR #39：全部 18 个模块升到 goagent v0.82.1，联调作业同步；examples 与 harness 的版本组合未涉及）**
- 模块：contrib、examples、harness `integration/postgres`
- 代码证据：goagent 版本分别为 v0.79.1、v0.75.0、v0.79.2
- 设计预期：随核心发版升级
- 实际实现：v0.80.0 有破坏性变更，未升级模块无法直接组合（如 `RenewLeases` 签名）
- 根因：升级未完成
- 影响范围：组合使用者
- 复现/验证：读各 `go.mod`
- 推荐方向：发版后分层升级
- 破坏性 API：否

#### H-10 examples 不覆盖 harness
- 级别/状态/类别：P3 · 已确认 · 测试覆盖不足；**当前代码状态：已修复（examples#11 `bfccf682`：examples 依赖 harness v0.1.0，新增离线示例 orchestration/harness-planning 覆盖 planning；preset 外部消费方示例已补：examples#12 `4259467`：`orchestration/harness-preset`，离线脚本模型 + 只读沙箱，覆盖宿主层/项目层合并、收紧免授权、扩权须授权；`workspace-write` 命令沙箱与 `run_command`/`git_commit` 审批已合并（examples#14 `a63d6604`，native 后端，CI 强制执行；断网、读取限制、Docker 后端与 linter 不在示例范围）；examples#13 把依赖升到 goagent v0.89.0、harness v0.1.1，已合并 `7aa26964`）**
- 模块：examples
- 代码证据：各 `go.mod` 无 goagent-harness
- 设计预期：示例是公共 API 的消费方验证
- 实际实现：harness 只有仓内示例
- 根因：未接入
- 影响范围：harness API 变化无外部信号
- 复现/验证：检查 `go.mod`
- 推荐方向：至少一个产品示例走 preset + planning
- 破坏性 API：否

#### H-11 前台子 Agent 中断后不可续跑
- 级别/状态/类别：P3 · 已确认（读码）· 演进建议；**当前代码状态：已文档化边界（goagent-harness `17411c75`，PR #19：README 写明前台委派中断后整体重跑，长任务用后台）**
- 模块：harness `preset/subagent.go:214-218`
- 代码证据：只有后台链路声明持久策略
- 设计预期：失败即拒绝
- 实际实现：委派中崩溃后须宿主处置，子级已完成步骤不复用
- 根因：前台子级不带日志
- 影响范围：长委派
- 复现/验证：委派中断后恢复
- 推荐方向：文档写明，长任务用后台
- 破坏性 API：否

#### H-12 后台审批只展示截断参数
- 级别/状态/类别：P3 · 疑点 · 安全与治理缺陷；**当前代码状态：已缓解（goagent-harness `17411c75`，PR #19：`Approval` 附 `ArgsBytes`、`ArgsDigest`，README 要求未见全文不批准大参数写操作；goagent-harness#24 新增 `Approval.FullArgs` 携带全文，已合并 `bcfa79f5`）**
- 模块：harness `preset/subagent.go` `deferredApprover`
- 代码证据：参数截到 4KB，只置截断标记
- 设计预期：审批人看到被批准的全部内容
- 实际实现：可能只看到前缀；未发现参数可被替换的路径
- 根因：展示与绑定未附摘要
- 影响范围：大参数写操作
- 复现/验证：超过 4KB 参数的审批
- 推荐方向：附摘要与取全文途径
- 破坏性 API：否

#### H-13 linter 撤销无条件覆盖不经 editMu 的写入
- 级别/状态/类别：P2 · 已确认（复现）· 并发与一致性问题；**当前代码状态：已修复（goagent-harness `7847f5e8`，PR #14：条件撤销，`WithLinterRewrites` 保留旧行为；新建文件的核对到删除之间仍有极小窗口）**
- 模块：harness `tools/coding`
- 代码证据：`tools/coding/file_tools.go` 的 `write`：linter 失败后经底层 `w.cp` 写回旧内容或删除新建文件，不带版本条件；`workspace.go:39` 的 `editMu` 只覆盖写文件类工具与 `Revert`
- 设计预期：撤销只撤本次写入与 linter 的改动
- 实际实现：linter 运行期间，外部进程写入同一文件后被旧内容覆盖（已复现）。同一 Workspace 的另一会话经 `write_file` 写入会排在撤销之后，不丢失（已复现）
- 根因：为容纳 linter 自身的改动而放弃版本条件
- 影响范围：`run_command`、另一个 Workspace 或进程与 `write_file` 写同一目录，且落在 linter 执行窗口内（后两类写入者中只实测了进程外写入，其余为读码）
- 复现/验证：配置一个先等待再失败的 linter，等待期间直接写同一文件，撤销后内容为写入前的旧值
- 推荐方向：保留本次写入返回的版本；linter 失败时若版本已变，不自动撤销，返回冲突并说明文件已被改动（新建文件的删除同样先比对版本，比对与删除之间仍有窗口）。代价是会改写文件的 linter 失败后不再自动撤销，因为版本分不清 linter 改动与外部写入
- 破坏性 API：否

### 10.7 工程与文档

#### E-01 兼容检查脚本的提示与稳定性政策矛盾
- 级别/状态/类别：P3 · 已确认 · 文档与实现不一致；**当前代码状态：已修复（`a87ee1ff`，见 CHANGELOG 对应条目）**
- 模块：`scripts/check_api_compat.sh`、`scripts/stable-packages.txt`
- 代码证据：失败信息要求“须先弃用”，清单注释要求弃用期
- 设计预期：`docs/API_STABILITY.md` 规定 v1.0 前直接删除
- 实际实现：两套说法
- 根因：政策改后脚本未改
- 影响范围：贡献者误加弃用层
- 复现/验证：`bash scripts/check_api_compat.sh v0.79.2`
- 推荐方向：改提示与注释
- 破坏性 API：否

#### E-02 文档与代码不一致
- 级别/状态/类别：P3 · 已确认 · 文档与实现不一致；**当前代码状态：已修复（`a87ee1ff`，见 CHANGELOG 对应条目）**
- 模块：goagent、harness 文档
- 代码证据：`API_STABILITY.md:49` 称类型为 `*memory.Memory`，代码是 `interfaces.LongTermMemory`（`builder/config_options.go:143`）；`multiagent/handoff.go:21-30` 描述 MaxHops 升级，`handoff_tools.go:168` 置 0 且无强制点；harness `README.md:11` 写 v0.60.2 伪版本，`go.mod` 为 v0.80.0；`BUILDER_API_REFERENCE.md:133` 及中文版同样写成 `*memory.Memory`；`NATIVE_ORCHESTRATION.md:66` 及中文版引用不存在的 `WithModelMessage`（实为 `errors.MarkModelArgument`）；`API_STABILITY.md:91-95` 勾选了稳定包英文 godoc，`interfaces/tool.go` 仍有中文注释；清单称 `VectorStore` 已标单实现，`interfaces/store.go:10-20` 无标注且列了两个实现；`ARCHITECTURE.md:108` 基线停在 `2e565b2c`，包表缺 `agenttest`、`llmtest`、`hitlbench`、`frameworkbench`；`AGENTS.md:20` 时钟守卫列 5 个目录，`scripts/apicheck/clock_guard.go` 为 10 个
- 设计预期：文档描述现状
- 实际实现：过期
- 根因：随代码修改未同步
- 影响范围：使用者
- 复现/验证：对照阅读
- 推荐方向：修正
- 破坏性 API：否

#### E-03 局部测试覆盖低
- 级别/状态/类别：P3 · 已确认 · 测试覆盖不足；**当前代码状态：已修复（`e2d2043e`：`internal/execscope` 31.1%→96.7% 并加门禁（`ce87eb90` 新增 `InputOrigin` 未补测试一度回落到 91.6% 使 CI 门禁失败，已补测试恢复到 96.8%）；harness 部分已合并（goagent-harness#22 `28e5da91`）：“CI 起 SSH 容器跑契约测试”早已存在于 `integration`，11.5% 只统计了包内单测，合并集成用例的实际覆盖率为 82.3%，补测后 87.7%；`eval/swebench` 19.3%→64.1%，`solve` 需要真实模型与沙箱，未覆盖。补测时发现并修复 3 个缺陷：取消后才打开的 SSH 会话泄漏、中文名未跟踪文件混入评测补丁、检查脚本在 bash 3.2 上语法错误）**
- 模块：harness `sshsandbox`（11.5%）、`eval/swebench`（19.9%）、goagent `internal/execscope`（40.0%）
- 代码证据：`go test -cover` 输出
- 设计预期：安全边界代码有直接测试
- 实际实现：`sshsandbox` 是执行隔离实现，覆盖很低（依赖 SSH 环境）
- 根因：需要外部环境
- 影响范围：沙箱回归
- 复现/验证：覆盖率报告
- 推荐方向：CI 起 SSH 容器跑契约测试
- 破坏性 API：否

#### E-04 主分支没有保护规则，安全扫描不阻断
- 级别/状态/类别：P2 · 已确认（`gh api` 查询与 CI 配置）· 工程流程问题；**当前代码状态：已处理（gosec 去掉 `-no-fail` 并清零既有告警；`master` 分支保护已于 2026-12-28 配置：必过检查 Lint/Test/Build、须经 PR 合入、禁强推与删除、审批人数 0、不强制管理员；经 `gh api` 核对）**
- 模块：仓库设置、CI
- 代码证据：`master` 的分支保护接口返回 404、Ruleset 为空；`.github/workflows/pr.yml:68` 的 gosec 带 `-no-fail`
- 设计预期：检查未通过的提交进不了主分支
- 实际实现：可直接推送；gosec 告警只上传不阻断
- 根因：既有告警尚未清零，保护规则未配置
- 影响范围：goagent 发布质量（CI 通过后自动打 tag，分支本身无保护）
- 复现/验证：`gh api repos/kart-io/goagent/branches/master/protection`
- 推荐方向：清掉既有告警后去掉 `-no-fail`，给主分支加必过检查
- 破坏性 API：否

#### E-05 几项可诊断性与测试设施尚未实现
- 级别/状态/类别：P3 · 演进建议 · 功能尚未实现；**当前代码状态：已处理（请求段清单已做：`ContextConfig.RecordRequestManifest`，默认关闭；goroutine 泄漏检测已做：`workflow`、`core/durable`、`management`、`builder`、`tools` 五个包用 `goleak.VerifyTestMain`，见 `docs/development/TESTING_BEST_PRACTICES.md`；会话日志压缩按决定推迟，触发条件是会话日志体积成为运维问题，且须先定回放与 Rewind 的边界。2026-12-27 原核对：记忆信任来源未另做，goroutine 泄漏仍只靠 `tools/audit_regression_test.go` 的 `runtime.NumGoroutine`，会话日志仍不压缩；随 K-16 已修复，段清单可排期；12-30-2026 实测复核见 `docs/design/P2_P3_FIX.md` 4.6：只有状态持续变大的图写入会话日志时体积按平方增长，改用独立 `durable.Store` 可避免，不做压缩）**
- 模块：`builder`、`memory`、测试
- 代码证据：请求组装不记录段清单；goroutine 泄漏没有专用检测依赖（`tools/audit_regression_test.go:300-307` 用 `runtime.NumGoroutine` 检查）；会话快照不压缩、持续增长（`core/session/durable.go:20-21` 已声明）
- 设计预期：出问题时能还原请求由哪些段组成
- 实际实现：请求段清单、记忆信任来源未做，goroutine 泄漏只在个别测试里检查
- 根因：尚未排期
- 影响范围：排障与回归发现能力
- 复现/验证：读代码核对
- 推荐方向：段清单与 K-16 一起做；泄漏检测先加在并行与审批等待的测试上
- 破坏性 API：否

#### E-06 MarkModelArgument 原地修改错误值
- 级别/状态/类别：P3 · 已确认（读码） · 接口设计问题；**当前代码状态：已修复（`a87ee1ff`，见 CHANGELOG 对应条目）**
- 模块：`errors`
- 代码证据：`errors/error.go:89-110`，godoc 写明标记传入的 `e`
- 设计预期：标记不影响共享的哨兵错误
- 实际实现：对导出哨兵（如 `tools.ErrDispatcherBusy`、`workflow.ErrApprovalMismatch`）调用会全局生效并有数据竞争；生产代码唯一调用点作用于新建错误
- 根因：原地写字段
- 影响范围：误用的调用方
- 复现/验证：读代码核对
- 推荐方向：godoc 写明不得对哨兵调用，或返回副本
- 破坏性 API：返回副本是行为性破坏

### 10.8 按声明行为处理、未列为问题

下列行为在代码、godoc、测试或文档中有明确声明，本版不按缺陷计。改变它们属于设计决定。

| 行为 | 依据 | 相关风险 |
|---|---|---|
| `ErrDeadlineReached` 不算预算停止；`HandoffTools` 把成员的权限拒绝作为结构化失败交给父模型 | `core/budget` 测试断言前者；后者见 `multiagent/handoff_tools.go` 的 godoc 与实现 | 父模型会在硬拒绝之后继续推理；要求拒绝即终止的宿主需自行处理 |
| 无工具的 Agent 配置循环扩展点时 `Build` 报错 | `builder/capabilities.go` | 能力缺口见 K-01 |
| 未启用 `SessionState` 时，实例状态与污点随实例保留 | `docs/guides/QUICKSTART_CN.md:90` 要求跨会话并发时另建 Builder | 约定未强制，见 K-15 |
| 暴露过滤不对包装过的 Dispatcher 工具咨询授权方，逐次调用时再授权 | `tools/exposure.go` godoc | 缓存命中时没有逐次授权，见 G-01 |
| 撤销授权不级联到子委派链 | `Pipeline.RevokeGrants` godoc | 部署影响见 G-09 |
| `RecallTool` 不声明不可信输出，按宿主绑定的会话 ID 读取 | `docs/guides/EXECUTION_GOVERNANCE.md:79` | 仅开启 `SessionState` 时历史重放仍带污点，见 G-22 |
| 无 CallID 的工具调用不记日志 | `tools.Dispatcher` godoc 与 `tools/dispatcher_result_test.go` | 幂等键见 G-24 |
| leasestore 进程内令牌不绑定加锁时的 ctx | `core/durable/runner.go:57` 规定仅持锁者调用 `Save`，且可用脱离取消的 ctx | 依赖调用方纪律 |

### 10.9 核实后不成立

下列说法来自另一份审计，核实后不成立。

| 说法 | 核实结果 |
|---|---|
| `observability` 包级缓存的 tracer 收不到后设置的 provider | 复现中首次设置的 provider 能收到 span；之后再次更换不跟随，属 otel 的通用行为 |
| `TurnMemory.Read` 未被消费 | `Hydrate` 与 `builder/model_cache.go:203` 使用它 |
| `FailureArtifact` 缺 v1 `UnmarshalJSON`，反序列化不脱敏 | Go 1.27 的 `encoding/json.Unmarshal` 调用 `UnmarshalJSONFrom`，复现中已脱敏 |
| taskspace 回退读取未检查 `WriteKey` 会返回错误结果 | 读码未见可触发的路径（后来已复现并修复，见 core-taskspace-01） |

## 11. 目标架构

以下三项是 2026-12-18 已定、目前仍成立的决定，目标架构以它们为前提：默认授权策略只作兜底，宿主可整体替换，污点审批是内核不变量（G-17）；一个 `ConfigurableAgent` 实例终身绑定一个会话，换会话报错，忙时直接报错不排队（K-15）；请求体默认只记 hash，正文仅在宿主显式开启并提供脱敏函数时记录（G-21）。

保持现有分层与仓库划分，做四处结构调整。

```mermaid
flowchart TB
  subgraph RunContext[运行级上下文, 随 ctx 与检查点传递]
    ID[身份: RootRunID / WorkflowID / SessionID / CallID]
    SEC[权限范围 + 污点集合 + 委派链]
    BUD[预算]
    LK[锁: 可取消 ctx + fencing token]
  end
  AG[Agent 循环: 纯对话与工具同一路径] --> RunContext
  WF[workflow.Graph] --> RunContext
  MA[multiagent] --> WF
  AG --> DP[Dispatcher: 唯一可信执行点<br/>缓存只在内侧]
  HS[Harness: planning / workspace 提供者] --> AG
  HS --> WF
```

1. **治理与身份归属运行，不归属 Agent 实例。** 污点、根 RunID、委派链在图步骤之间传递并随检查点保存。
2. **Dispatcher 是唯一可信执行点。** 任何可短路的包装不得位于其外。
3. **锁丢失是统一契约。** 所有存储接口返回可取消 ctx，所有写带 token。
4. **工作区隔离归 Harness。** Kernel 只提供执行环境抽象与任务笔记本。

不做：第二套运行时；把动态编排、Project 概念放进 Kernel；为单一实现提前抽象。

## 12. 分阶段路线图

### 阶段一：基础架构与正确性

| 项 | 内容 |
|---|---|
| 目标 | 消除改动面小的 P1（G-01、G-02、G-15、G-22、D-02、H-01）与默认行为缺陷；G-03、D-01 需改契约，排在阶段二、三 |
| 问题 | G-01、G-02、G-04、G-06、G-15、G-22、D-02、H-01、H-13、K-02、K-12、K-18、O-05、E-04、H-07、H-08 |
| 模块与归属 | goagent：tools、mcp、workflow、builder、multiagent、plugin、core、harness/env、llm/providers；harness：tools/coding、兼容检查与打 tag；contrib：CI；仓库设置与 CI |
| 设计调整 | `Caching` 拒绝包装已治理工具；不可信失败结果打污点；执行前复查过期；未知风险按高；图不覆盖父调用的根 RunID，无父时沿用预算 `RootKey`；观察状态按会话并共用写锁；linter 期间文件版本变化时不覆盖；交接用 JSON；子 Agent 工具结果携带污点来源；会话日志消息携带污点来源，重放历史时吸收；插件装配校验钩子冲突；recover 处统一通知 panic hook；Gemini 三处错误走 `geminiProviderError`；主分支加必过检查；harness 加兼容检查并开始打 tag；contrib CI 增加不带 go.work 的发布组合测试 |
| 兼容性 | 行为收紧；G-01 使原有缓存组合在装配时被拒；进 CHANGELOG |
| 顺序 | G-02、K-02、G-15（小）→ G-22 → G-01、H-01、H-13 → D-02 → G-04、G-06 → K-12、K-18、O-05 → E-04 → H-07、H-08 |
| 验收 | 每项有先失败后通过的测试 |
| 测试要求 | 组合矩阵用例：包装 × 授权，图 × Agent × 观测 × 预算，双会话 × 同目录，linter 失败 × 外部写入，用量钩子 × 父子 AgentID，子 Agent 污点 × 持久重放，不可信历史 × 新实例 × 是否开启 SessionState |

### 阶段二：认知与拓扑解耦

| 项 | 内容 |
|---|---|
| 目标 | 能力在所有拓扑下行为一致 |
| 问题 | G-03、G-11、K-01、K-03、K-04、K-15 |
| 模块与归属 | goagent：builder、workflow、multiagent |
| 设计调整 | 运行级污点；Agent 实例与会话一对一；纯对话并入循环；成员隔离策略显式；并行模型失败的裁决接口或声明 |
| 兼容性 | G-11 改构造参数为破坏性 |
| 顺序 | G-03 先出设计文档 → K-01 → G-11 → K-03、K-04 |
| 验收 | 5.3 矩阵中污点与压缩两行全部为“支” |
| 测试要求 | 表驱动：拓扑 × 能力，逐格断言 |

### 阶段三：Durable 与治理增强

| 项 | 内容 |
|---|---|
| 目标 | 多实例下锁、写、撤销语义成立 |
| 问题 | D-01、D-03、D-04、D-05、D-06、D-09、G-05、G-07、G-08、G-09、G-16、G-17、G-18、G-19、G-21、O-01、O-02 |
| 模块与归属 | goagent：core/session、core/durable、tools、mcp、a2a、observe、builder、management/adapters；contrib：pgstore、gormstore |
| 设计调整 | 会话锁返回 ctx 与 token；失败记录先对账；授权缓存与存储记录带撤销代际；内置兜底授权策略并记录策略版本；检索租户过滤可强制；预算池写入做 fencing；事件补字段；传 traceparent |
| 兼容性 | `session.Store` 签名破坏性，须在 v1.0.0 前完成；contrib 同步 |
| 顺序 | D-05 → D-01、D-03 → D-04 → 其余 |
| 验收 | 会话套件删除 `NoLossCancel`；双执行者用例通过 |
| 测试要求 | 在真实 PostgreSQL 与 MySQL 上跑租约过期与接管 |

### 阶段四：Memory 与 Context

| 项 | 内容 |
|---|---|
| 目标 | v1.0.0 不把单一实现的形状冻结进稳定包 |
| 问题 | K-06、K-07、K-10、K-11、K-16 |
| 模块与归属 | goagent：interfaces、memory、builder；contrib：memory 适配 |
| 设计调整 | 缓存与擦除拆为可选接口，或整组移出稳定承诺；装配层提供回退联动；请求级上下文预算；记忆容量压测 |
| 兼容性 | 接口拆分破坏性 |
| 顺序 | 压测 → 接口决定 → 联动 |
| 验收 | 写出第二个最小实现能通过 `memorytest` 核心用例 |
| 测试要求 | 容量与写放大基准，用中文与 UUID 混合的真实分布数据 |

### 阶段五：Harness 与 Workspace

| 项 | 内容 |
|---|---|
| 目标 | 支撑计划确认、返工与并行写任务 |
| 问题 | H-02 至 H-06、H-10、H-11 |
| 模块与归属 | harness：planning、preset、tools/coding；examples：产品示例；宿主与外部基础设施：Project 实体、仓库清单、跨任务锁、发布状态 |
| 设计调整 | 计划确认节点；写任务可返工声明；任务级 worktree 提供者；持久化改动记录；记录发布状态 |
| 兼容性 | planning 状态版本升级，在途运行需跑完再升 |
| 顺序 | H-02、H-03 → H-04 → H-06（有需求时） |
| 验收 | 一个示例跑通需求到验收，中途重启可续 |
| 测试要求 | 中断恢复、复审不通过返工、并行写冲突用例 |

H-09、E-01 至 E-03、其余 P3 随各阶段顺手处理；仓库归属见各项。

## 13. 测试与验证结果

goagent `1d4c0d17`：

| 命令 | 结果 |
|---|---|
| `go build ./...`、`go vet ./...` | 通过 |
| `go test -count=1 -cover ./...` | 通过 |
| `go test -race -count=1 ./...` | 通过 |
| `bash scripts/verify_imports.sh` | 通过，0 finding |
| `gofmt -l .`、`golangci-lint run ./...` | 通过 |
| `govulncheck ./...` | 未发现漏洞 |
| `bash scripts/check_api_compat.sh v0.79.2` | 退出码 1，列出的是 v0.80.0 已声明的破坏性变更 |

主要覆盖率：builder 92.5，core 85.6，budget 89.3，durable 83.2，leasestore 92.5，session 87.0，execution 94.3，llm 86.4，management 85.4，memstore 55.4，memory 91.4，multiagent 91.2。

其他仓库：

| 仓库 | 结果 |
|---|---|
| harness | `go vet`、`go test -race -cover` 通过 |
| contrib | 逐模块 `GOWORK=off` 的 vet 与 race 测试，除 `integration/distributedmemory`（`go.mod` 过期）外通过 |
| examples | 根模块与 3 个子模块的 vet、test 通过 |

并入项的复现（快照副本，`GOWORK=off`，`taskset -c 2,3,6-27`）：G-15、G-16、D-09、D-10、O-05、K-12、K-13、K-14 及 G-13 的 `TrustedSources` 均重跑通过；K-14 加 `-race` 按预期失败并报数据竞争。G-22 在 `git archive HEAD` 导出的副本里另写测试复现：两组对照通过，只配 `SessionLog` 的新实例一组失败。

### 13.1 当前代码复核（2026-12-25，master `d45b91bb`）

| 命令 | 结果 |
|---|---|
| `bash scripts/verify_imports.sh` | 0 findings |
| `go vet ./...`、`gofmt -l .` | 通过 |
| `go test -race -count=1 ./...` | 82 个包全部通过，无 FAIL、panic、DATA RACE |
| `bash scripts/check_api_compat.sh` | 报告 6 项不兼容变更，均为 CHANGELOG 已声明项：`session.Store.Lock` 签名（D-05，`Store`/`FileStore`/`MemoryStore`）、`LongTermMemory` 移除 `EraseWithin`/`ErasesOnDelete`/`NamespaceCacheVersions`（K-06）；无未声明变更 |

此前一次全量运行中 `core/session` 的 `TestLockFileWaiterOnRemovedFileRetries` 曾超时 10 分钟，单测与整包重跑均不能复现。推断原因是测试用 `time.Sleep(50ms)` 假设 B 已打开旧锁文件，高负载下 B 晚于 `os.Remove` 才打开时会在新文件上先拿到锁，C 无超时地永久等待。该测试已改为带 10 秒超时的 ctx，使该时序以失败而非挂起暴露；竞态本身未消除。

## 14. 尚未验证的风险

- 没有设置 PostgreSQL、MySQL、Redis、Qdrant 的连接串，依赖它们的集成测试没有实际验证；D-01、D-03 只在内存测试后端复现。
- 没有用真实模型与真实 MCP 服务跑端到端。
- 没有跑性能基准与长稳测试；记忆容量（K-07）未压测。
- 掉电持久性（D-08）未做故障注入。
- 并发工具调用下污点检查与吸收的先后顺序未审。
- harness 后台子 Agent 重启后 Scope 与污点是否完整恢复未审。
- contrib 的 ACP、httpagent、management 入口如何绑定 Principal 与 Scope 未审，只确认它们没有直接调用工具。
- harness 的 hooks、trust、managed sandbox、循环检测、sandbox 实现内部未审。
- 记忆向量索引写入的 fencing 未审。
- govulncheck 只跑了 goagent。
- contrib 迁移分支上的未提交改动不在审计范围。

## 15. 最终成熟度评价

| 维度 | 评价 |
|---|---|
| 单进程受治理 Agent 执行 | 成熟 |
| 类型化图编排与恢复 | 基本成熟 |
| 多 Agent 治理一致性 | 未成熟 |
| 多实例持久执行 | 原生 Store 基本成熟，会话支撑路径未成熟 |
| 可观测性 | 进程内可用，跨进程未成熟 |
| 记忆 | 功能完整，接口未定型 |
| Harness | 可用，交付闭环不完整 |
| 版本与发布管理 | 核心仓库成熟，跨仓库未成熟 |

### 15.1 对审计问题的回答

1. **是否已是成熟的 Execution Kernel 基础？** 是基础，但还不能按 v1.0.0 承诺。单进程、单 Agent、经 Dispatcher 的路径可以依赖；组合与多实例路径有 8 个 P1。
2. **最大的问题？** 治理与执行语义绑定在某一条路径或某一种装配上，没有成为运行级契约（G-01、G-03、G-15、G-22、D-01、D-02）。
3. **是否真正正交？** 结构上是，行为上不是。耦合点见 5.4。
4. **Workflow 与 MultiAgent 是否重复？** 不重复。MultiAgent 是图构造器与交接工具。
5. **Governance 是否覆盖所有入口？** 没有。裸工具、外层缓存、图步骤间污点、持久重放污点、会话历史重放污点、AgentStep 的隔离都有缺口。
6. **Durable 能否处理多实例、崩溃、租约争抢？** 原生 `durable.Store` 可以；会话支撑路径不能取消旧执行者，会话事件没有 token fencing。任何情况下都不是 exactly-once。
7. **Memory 抽象长期是否够用？** 现有实现够用；作为多架构抽象不够（K-06）。
8. **Harness 是否支持动态规划与执行？** 支持固定图内的动态计划与重规划；不支持运行时外部增删改子任务。
9. **Project + Task Workspace 是否应由 Harness 提供？** Task Workspace 的文件隔离应由 Harness 提供。Project 实体、仓库清单、跨任务锁应在宿主或 `management`，Harness 只接收项目只读上下文。
10. **哪些保留、调整、停止扩展？**
    - 保留：宿主确认工具元数据与远端默认高危；`AuthorityScope` 单调收窄；意图先行账本与默认不重跑；租约 token fencing；multiagent 全部下沉到 Graph；固定图解释动态计划；8 层导入边界与 API 登记检查；`codec` 统一入口。
    - 调整：污点归属、外层中间件透明性、会话锁接口、RunID 语义、纯对话路径、观察状态作用域。
    - 停止扩展：`interfaces.LongTermMemory` 不再加方法；不再新增第五套“任务”模型；不再给 multiagent 加绑定 `builder` 具体类型的能力；`management` 在定位明确前不进稳定清单。
11. **v1.0.0 前优先级最高的 5 项：**
    1. 污点与身份成为运行级上下文，并随持久日志恢复（G-03、G-15、G-22、D-02、O-02）。
    2. 封住 Dispatcher 外层与远端错误文本两个绕过口（G-01、G-02）。
    3. 改 `session.Store.Lock` 契约，会话事件带 token（D-05、D-01、D-03）。
    4. 修默认行为缺陷：共享装配写丢失、交接序列化、未知风险放行（H-01、K-02、G-06）。
    5. 建立组合矩阵测试与跨仓版本验证，harness 开始打 tag（H-07、H-08）。

### 15.2 结论

- **架构是否合理：** 合理。
- **是否有继续演进的基础：** 有，在现有结构上演进。
- **v1.0.0 前必须解决的结构问题：** 运行级治理与身份传递（G-03、G-15、G-22、D-02）、Dispatcher 外层边界（G-01）、存储锁丢失契约（D-05/D-01）。
- **是否需要调整 Kernel / Harness / Contrib 边界：** 不需要搬移现有包。只明确两条归属：工作区隔离进 Harness，Project 概念留在宿主。
