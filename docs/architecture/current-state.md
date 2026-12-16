# 现状与差距

Phase 0 代码审计的结论。审计日期 2026-12-16，基线 goagent `3a8a1aaa`（最近发布 v0.75.1）。逐项证据见 [capability-matrix.md](capability-matrix.md)，裁决结果见 [ADR 0001](adr/0001-agent-architecture-evolution.md)。`H:` 前缀表示 goagent-harness 仓库。`multiagent/` 下的行号对应隔离改动之后的代码，其余对应基线。

## 结论

1. 计划要求的能力大多已经存在。编排、持久执行、工具治理、HITL、记忆的主体都有实现和测试，后续工作以补缺口和合并重复为主，不需要新建一套运行时。
2. 最大的风险是治理覆盖不一致：同一个 Agent 走工具委派会收窄权限，放进图拓扑就不会；没有经过 Dispatcher 的工具在调用时不做检查。
3. 最大的浪费是重复：计划执行、窗口压缩、大结果落盘、权限收窄各有两套（窗口压缩已在审计后合并，见 [COMPACTION_MERGE](../design/COMPACTION_MERGE.md)）。其中 `workflow.PlanExecutor` 在四个仓库里没有生产调用方。
4. 计划里真正缺失、又有明确用途的是：任务级工作区、Skills 权限生效、工具决定的审计记录。
5. 没有包级循环依赖，导入分层检查 0 违规。

## 基线检查

在基线提交上执行，审计期间没有改代码。

| 检查 | 结果 |
|------|------|
| `bash scripts/verify_imports.sh` | 0 findings |
| `go vet ./...` | 通过 |
| `go test -race ./...` | 79 个包通过，部分命中缓存 |
| `bash scripts/check_api_compat.sh` | 相对 v0.75.1 没有不兼容变更 |
| goagent-contrib `durable/pgstore` 对当前 goagent `go vet` | 通过；没有跑它的测试 |

没有做的：goagent-harness、goagent-examples、goagent-contrib 的全量测试，覆盖率统计，性能测试。

## Agent 生命周期

```mermaid
flowchart TD
    Build["builder.Build<br/>spec.go:58"] --> Check["校验能力与钩子<br/>capabilities.go:20、hooks.go:74"]
    Check --> Init["Initialize<br/>configurable_agent.go:48"]
    Init --> Run["AsRunnable / ExecuteStream / Start"]
    Run --> Gate["beginExecution<br/>execution_gate.go:24"]
    Gate --> Exec["execute：超时、状态、污点、中间件<br/>configurable_agent.go:65"]
    Exec -->|有工具| Loop["runToolEvents 工具循环<br/>tool_events.go:359"]
    Exec -->|无工具| Plain["runEvents<br/>events.go:174"]
    Loop --> Out["校验输出"]
    Plain --> Out
    Out --> Down["Shutdown<br/>configurable_agent.go:274"]
```

两条分支使用不同的 durable 记录格式（无工具为 `model/answer/0`，有工具为 `model/turn/N`）。无工具的 Agent 在构建时会拒绝 PreStep、工具过滤、请求与响应钩子、Prompt 分段和压缩（`builder/capabilities.go:20`）。因此，一个只对话、不用工具的 Agent 目前不能使用窗口压缩。

## 治理覆盖

### 各执行路径的治理覆盖

| 执行路径 | 授权 | 预算 | 审批 | 污点 | 观察 |
|----------|------|------|------|------|------|
| Builder 循环 + Dispatcher 工具 | 是 | 是 | 是 | 是 | 是 |
| Builder 循环 + 裸工具 | 交给模型前和调用时检查 `AuthorityScope`（调用时检查为审计后新增） | 是 | 否 | 是（审计后新增） | 是 |
| `HandoffTools`，注册到 Dispatcher | 是，并收窄成员权限 | 是 | 是 | 是 | 是 |
| `HandoffTools`，直接交给 Agent | 同裸工具，但仍收窄成员权限 | 是 | 否 | 是（审计后新增） | 是 |
| Graph / DurableGraph 节点 | 看宿主 | 看宿主 | 仅 DurableGraph 的 `ApprovalNodes` | 看宿主 | 是 |
| `PlanExecutor` | 看步骤执行者 | 看步骤执行者 | 看步骤执行者 | 看步骤执行者 | 自身无事件 |
| `Sequential` / `Loop` / `RouterSupervisor` / `ParallelStep` | 不收窄 | 看成员 | 仅用 DurableGraph 运行时的 `ApprovalNodes` | 看成员 | 底层图有事件 |

“看宿主”表示框架不强制：节点里运行的如果是 builder 构建的 Agent，就带着它自己的治理；如果是普通函数，就没有。

`multiagent.HandoffTools` 返回的是普通工具，不会自动进入 Dispatcher，要由宿主注册。四个仓库里只有 `examples/multi-agent-patterns/main.go` 这样用，它做了注册。

`IsolateMember`（`multiagent/isolation.go:30`）负责收窄权限、写委托链和支持吊销，审计时只有 `multiagent/handoff_tools.go:178` 和 `multiagent/adversarial.go:137` 调用它，图拓扑的成员直接沿用调用方的全部权限。[能力模型与执行拓扑分离](CAPABILITY_TOPOLOGY_SEPARATION.md)已经把它列为 P0 并给出方案（`IsolatedStep`）。审计之后已新增 `multiagent.IsolatedStep`，图节点可以按需包装；没有包装的节点仍沿用调用方的全部权限。

### 裸工具

裸工具指没有注册到 `tools.Dispatcher`、直接交给 Agent 的工具。审计时，`builder/configurable_agent.go:220` 扣除工具预算后直接调用它。下面三条是审计时的状态，审计之后的变化见本节末段。

- **有的**：每轮把工具交给模型之前，`tools/exposure.go:43` 会按 `AuthorityScope` 过滤所有工具，裸工具也不例外；模型请求未提供的工具会被拒绝。持久执行时，没有声明 `DurableCalls` 的工具会在请求模型之前被拒绝（`builder/durable_turn.go:303`，测试 `builder/durable_turn_test.go:71`），所以下面的缺口主要出现在非持久执行中。
- **没有的**：依赖参数的授权、审批、写回核验，以及“给出工具之后、真正调用之前”权限过期或被吊销的复查。
- **污点不生效**：只有 Dispatcher 会记录污点，裸工具声明的 `UntrustedOutput` 会被忽略，后续高风险操作也就不会因为它的输出而要求审批。

审计之后，`callTool` 改为经 `tools.InvokeUngoverned` 调用裸工具，补上了调用时的 `AuthorityScope` 复查（含过期）和污点：不可信结果留下污点，有污点后非只读裸工具默认被拒，宿主可用 `Loop.AllowTaintedUngovernedCalls` 放行。吊销、依赖参数的授权、审批和写回核验仍只有 Dispatcher 提供。设计见 [BARE_TOOL_CALL_GUARD.md](../design/BARE_TOOL_CALL_GUARD.md)。

另外，交给模型之前的检查分两种：`AuthorityScope` 约束对所有工具生效；授权 Provider 只对 `Dispatcher.Tools()` 直接返回的工具生效，被 `middleware.Wrap` 包装过的会跳过，留到调用时再查。

需要强制治理的宿主可以用 `execution.NewGovernedSpec`（`execution/governed.go:32`），它拒绝混入裸工具。目前只有示例和稳定性脚本使用它。

### 审计记录

`management/service.go:179` 在同一事务里记录任务、审批、Agent 和会话的管理操作。工具方面，持久执行时，交给模型之前被过滤掉的工具会连同拒绝原因写进执行日志（`builder/hooks.go:179`），但调用时的授权结果没有审计记录。计划修订也没有。`devtools/recorder.go` 会丢事件，不能当审计用。

## 重复实现

| 内容 | 实现一 | 实现二 | 差别 |
|------|--------|--------|------|
| 计划 DAG 与执行 | `workflow/plan.go:195`、`core/state/planes.go:341` | `H:planning/` | harness 能生成计划、校验更多、有 Revision；`PlanExecutor` 有按步骤收窄工具和写回完整性检查，但没有生产调用方。两边互不衔接 |
| 窗口压缩 | `builder/contextpolicy/compaction.go:90` | `H:preset/compaction.go:74` | 审计时 harness 附带待办、已批准计划、停滞提示，且没有引用 `contextpolicy`。审计后已合并：harness 只经 `Keep` 与 `Annotate` 定制 `contextpolicy.Compaction` |
| 大结果落盘 | `builder/contextpolicy/offload.go:64` | `tools/spill/spill.go:38` | 存储位置、读取工具、恢复方式不同 |
| 子 Agent 权限收窄 | `interfaces/authority.go:44`、`multiagent/isolation.go:30` | `H:preset/build.go:80`、`H:preset/child.go:10` | harness 让子 Agent 的调用重新经过父级规则，另外收窄沙箱和网络，但不写委托链 |
| 钩子机制 | `core/middleware`、`tools/middleware` | Builder 循环钩子、`tools.Pipeline` | 共四套；只有后两套共用 `HookSpec` 和冲突校验 |
| 任务状态 | `management/types.go:21` | `H:background/background.go:50` | 前者是服务端任务，后者是进程内后台子 Agent |
| 失败退避 | `management/outbox.go:173` | `H:effects/effects.go:627` | 都是翻倍封顶，代码很短，合并收益低 |

`session.Event` 与 `observe.Event` 看起来相似，但前者是恢复依据，后者是只读观察，不算重复。

## 职责与命名问题

- `state.PlanWorkspace`（`core/state/planes.go:341`）只保存计划步骤，不是计划文档所说的任务工作区。新增工作区时需要避开这个名字。
- `management.Worker` 的槽位不会自动过期，要靠宿主确认旧 Worker 已停止再回收。`core/durable/leasestore` 已有带续租的实现，两者没有关联。
- `multiagent/adversarial.go:119` 手写循环和 durable 键，与同包其他拓扑基于 `workflow.Graph` 的做法不一致。

没有生产调用方的导出 API：`workflow.NewPlanExecutor`、`multiagent.RouteHandoff`、`multiagent.HandoffPacketFromLoopExhausted`、`multiagent.NewAdversarialReview`。只有示例使用：`HandoffTools`、`Sequential`、`Loop`、`RouterSupervisor`。这只说明四个仓库内没有调用，不代表外部没有用户；`workflow` 是稳定包，删除前需要走 API 稳定性流程。

## 可直接复用的模块

| 后续需要 | 复用 |
|----------|------|
| Middleware 六个节点 | 现有四套钩子已覆盖全部节点，只需统一说明，并补 BeforeRun/AfterRun 的测试 |
| Context Manager | `builder/contextpolicy` |
| Workspace 的存储与恢复 | `core/durable`、`builder/contextpolicy/store.go` |
| 动态规划 | `H:planning`，运行在 `workflow.DurableGraph` 上 |
| 定时重扫与任务认领 | `core/durable/leasestore`、`management/outbox.go` |
| 子 Agent 隔离 | `multiagent/isolation.go:30` |
| 记忆 | `memory` 现有实现，缺整理和可观察 |

## 差距分析

| 计划阶段 | 已有 | 需要补 | 建议不做 |
|----------|------|--------|----------|
| P1 Harness | 钩子节点、压缩、落盘、HITL、Skills 加载 | 任务级工作区；Skills 权限生效；零工具 Agent 支持压缩；压缩实现合并 | 新的 Middleware 框架；Skills 组合 |
| P2 Cognitive | 提取、检索、更新、遗忘、时间、关系、反思 | 可观察；跨记录整理；私有 + 共享命名空间 | 把各认知能力做成 Engine |
| P3 Orchestration | 生成、校验、调度、重规划、恢复 | 先决定两套计划实现的取舍；再补风险等级、步骤预算、退避、旧版计划留存 | 在内核新增 Planner / Scheduler 接口；第二套 Graph |
| P4 Multi-Agent | 委派、主管、防环、后台任务 | 图拓扑成员隔离；按能力发现；子 Agent 配额 | 多模态 |
| Governance | Policy、Authority、预算、审批 | 工具决定与计划修订的审计；裸工具的调用时检查（审计后已补作用域复查与污点，审批与吊销仍缺） | — |

### 建议顺序

1. 图拓扑成员隔离（`IsolatedStep` 已实现，见 `CHANGELOG.md`）。这是权限问题，已有设计，改动局限在实验包 `multiagent`。
2. 裸工具。先用测试固定当前行为（调用时不查权限、污点声明被忽略），再决定补检查还是在文档中要求使用 Dispatcher。审计之后已补调用时的作用域复查和污点检查（`tools.InvokeUngoverned`）；禁止裸工具登记为后续破坏性变更。
3. 决定计划执行和压缩各保留哪一套，之后再加新功能。
4. 任务级工作区，先写设计文档。

## 文档与代码不符

以下只记录，本次没有修改原文档。

| 文档 | 写法 | 实际 |
|------|------|------|
| `ARCHITECTURE.md` 依赖图 | `builder → memory`、`core → core/state` | 非测试代码没有这两条依赖 |
| `ARCHITECTURE.md` 依赖图 | 未画 `builder → workflow` 等多条边 | 见 [dependency-graph.md](dependency-graph.md) |
| `CAPABILITY_TOPOLOGY_SEPARATION.md` 治理原则 | 治理“不随执行拓扑切换而失效” | 同一文档的问题 1 说明图拓扑不做成员隔离；这句话是目标，不是现状 |
| `CAPABILITY_TOPOLOGY_SEPARATION.md` | `builder` 与 `workflow` 共享同一 Dispatcher 执行路径 | `workflow` 的代码不引用 Dispatcher；宿主用 `Dispatcher.AsRunnable()` 包装成节点时才成立 |
| `docs/README.md`、`docs/README_CN.md` | — | 原先没有收录 `CAPABILITY_TOPOLOGY_SEPARATION.md`，本次已补 |
