# ADR 0001：Agent 架构演进

- 状态：Accepted（2026-12-16，owner 裁决 1A 2D 3A 4A 5A）
- 日期：2026-12-16
- 更新（2026-12-18）：裁决 2D 不再执行。`PlanExecutor` 及其适配器、`PlanWorkspace`、`ExternalAcceptanceProbe`、`GoalAnchor.RequiredWrites` 因无调用方直接删除，三个独立接口不提供；动态规划以 harness `planning` 为唯一入口，见 `CHANGELOG.md` 破坏性变更条目。
- 依据：《GoAgent 架构演进与能力建设计划 v1.0》、[现状与差距](../current-state.md)、[能力矩阵](../capability-matrix.md)

## 背景

计划希望把 GoAgent 演进为可组合的 Agent 运行时，分 Harness、Cognitive、Orchestration、Multi-Agent 四个阶段推进，治理贯穿始终。Phase 0 审计发现大部分能力已经实现，同时计划中有几处与仓库现有规则或既定决定冲突。这些冲突不解决，后续阶段的范围无法确定。

## 决定

1. 以现有模块为基础增量演进，不新建 Graph 运行时，不做一次性目录重构。
2. 认知能力与执行拓扑保持独立，不建立固定对应，不为每种认知能力建 Engine。
3. 先修治理缺口和重复实现，再加新能力。
4. owner 对下面五项的裁决：

| 项 | 裁决 |
|------|------|
| 1 | 1A：破坏性变更逐项经 owner 批准，批准后直接替换，不留兼容层 |
| 2 | 2D：把按步骤收窄工具、写回完整性检查、外部验收探针拆成内核里的独立接口，供 harness 复用，再移除 `PlanExecutor` |
| 3 | 3A：Planner、PlanValidator、Scheduler 接口留在 harness |
| 4 | 4A：目录不动，名称只作逻辑分层 |
| 5 | 5A：依次做图拓扑成员隔离、裸工具的调用时检查、压缩实现合并、任务级工作区设计 |

## 裁决时的选项

下面保留裁决前的对比，“推荐”是审计方当时的建议；第 2 项 owner 选了 2D，没有采用推荐的 2A。

### 1. API 变更方式

计划要求保持兼容；项目 `CLAUDE.md` 要求直接替换、不留兼容层。

| 选项 | 优点 | 缺点 |
|------|------|------|
| **1A（推荐）** 破坏性变更逐项经 owner 批准，批准后直接替换，不留兼容层 | 同时满足“未经批准不破坏”和“零兼容层” | 每项都要审批 |
| 1B 稳定包一律保持兼容，只加不改 | 下游不用改代码 | 重复实现无法真正删除，与项目规则冲突 |

### 2. 两套计划实现

`workflow.PlanExecutor` 与 goagent-harness 的 `planning` 功能重叠、互不衔接，前者在四个仓库中没有生产调用方。两边都有依赖调度、重规划、验收和崩溃恢复，各自独有的是：

| 只有 `PlanExecutor` 有 | 只有 harness `planning` 有 |
|------|------|
| 按步骤收窄工具（`PlanStep.AllowedTools`，由 `builder/plan_step.go` 执行） | 由模型生成计划 |
| 写回完整性检查：全部步骤完成后，核对 `RequiredWrites` 都有写回回执 | 校验成员、能力、输入引用、输出契约和验收覆盖 |
| 外部验收探针 `ExternalAcceptanceProbe`（harness 由评审者对照证据验收） | 计划 Revision |

| 选项 | 优点 | 缺点 |
|------|------|------|
| **2A（推荐）** 以 harness `planning` 为动态规划的唯一入口，移除 `PlanExecutor` 及其适配器 | 只维护一套；harness 已有生成、校验和 Revision；`builder` 不再依赖 `workflow` | 破坏稳定包，移除前要确认外部用户；上表左列三项能力会消失，需要的要先迁到 harness；`ExternalAcceptanceProbe` 会失去唯一的使用者，`state.PlanWorkspace` 只剩 `state.UnifiedState.Workspace` 这个字段在引用，要一并处理 |
| 2B harness `planning` 改为在 `PlanExecutor` 上执行 | 执行机制留在内核 | harness 现在运行在 `DurableGraph` 上，依赖波次、Revision、验收和已有检查点都要重新适配 |
| 2C 两套保留，写清各自用途 | 没有代码改动 | 重复继续存在，后续功能要做两遍 |
| 2D 把左列三项拆成内核里的独立接口，供 harness 复用，再移除 `PlanExecutor` | 能力不丢，执行只剩一套 | 要新增内核 API，而目前没有使用方提出需要 |

推荐 2A 的前提是左列三项没有人在用。如果其中任何一项是你需要的，应选 2D。

### 3. Planner、PlanValidator、Scheduler 接口

计划给出了这三个接口的示例；[能力模型与执行拓扑分离](../CAPABILITY_TOPOLOGY_SEPARATION.md)已决定不在内核新增它们。

| 选项 | 优点 | 缺点 |
|------|------|------|
| **3A（推荐）** 维持既有决定，接口留在 harness | 内核不承担场景策略 | 直接使用内核的宿主要自己接规划 |
| 3B 在内核新增接口 | 宿主有统一扩展点 | 目前只有一个实现，抽象没有依据 |

### 4. 目录结构

计划建议新增 `cognitive/`、`orchestration/`、`governance/` 等目录，与四仓库边界和 8 层导入规则不一致。

| 选项 | 优点 | 缺点 |
|------|------|------|
| **4A（推荐）** 这些名称只作为逻辑分层，目录不动 | 不影响导入路径 | 分层与目录的对应要靠文档，见[架构总览](../overview.md) |
| 4B 按计划移动目录 | 目录与分层一致 | 所有下游都要改导入路径，收益只有命名 |

### 5. Phase 1 的范围

计划建议先做 Middleware、Context Manager、Workspace。审计显示前两项大体已有。

| 选项 | 优点 | 缺点 |
|------|------|------|
| **5A（推荐）** 依次做：图拓扑成员隔离；裸工具的调用时检查；压缩实现合并；任务级工作区设计 | 先堵权限缺口，再加新能力 | 新功能出现得晚 |
| 5B 直接做工作区 | 最快看到新能力 | 权限缺口继续存在 |

## 已有结论，不需要裁决

- GORM 持久化放在 goagent-contrib。
- 多模态在定位文档中列为不做，计划把它放在 P4；除非 owner 改变定位，否则不做。
- 计划第 14 节的暂缓项全部维持暂缓。

## 影响

- `PlanExecutor` 在 2D 的三个接口落地并由 harness 接入之后才移除；移除用单独的 PR，附 `CHANGELOG.md` 记录和破坏性变更标记。
- 裁决同意了方向，具体的破坏性改动仍按 1A 逐项报批。
- 每个阶段开始前先写设计文档，独立提交。
