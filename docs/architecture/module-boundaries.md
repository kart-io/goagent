# 模块边界

本文说明新能力该放在哪里，以及哪些概念不能混在一起。导入规则以 [IMPORT_LAYERING.md](IMPORT_LAYERING.md) 为准，仓库分工以[定位与四仓库边界](../design/GOAGENT_POSITIONING.md)为准。

## 放在哪个仓库

按顺序判断，命中即停：

| 问题 | 归属 |
|------|------|
| 依赖第三方后端（PostgreSQL、GORM、Redis、向量库）？ | goagent-contrib |
| 只是场景演示或评测数据？ | goagent-examples |
| 是宿主可以替换的默认值、提示词或策略？ | goagent-harness |
| 必须由运行时强制执行，否则会失效或不安全？ | goagent |

计划中的主要条目按此归属：

| 条目 | 归属 | 理由 |
|------|------|------|
| 钩子节点、权限收窄、预算 | goagent | 必须由运行时强制 |
| 工作区的存储接口与恢复 | goagent | 依赖 durable 语义 |
| 工作区的内容约定（Notes、Findings 等） | goagent-harness | 宿主可替换 |
| 生成计划的提示词与校验规则 | goagent-harness | 已在 goagent-harness 的 `planning/` |
| Skills 解析与加载 | goagent | 已在 `skills/`、`tools/skill` |
| Skills 的目录与启用策略 | goagent-harness | 已在 goagent-harness 的 `preset/skills.go` |
| GORM 持久化 | goagent-contrib | 第三方依赖 |

## 不能混淆的概念

| 概念 | 负责 | 不负责 |
|------|------|--------|
| Planning | 决定做哪些步骤 | 推进执行 |
| Workflow | 按给定的图推进执行 | 决定步骤内容 |
| Scheduler | 选出可以运行的步骤 | 修改计划 |
| Harness | 装配、默认值、策略 | 持久化、重放、授权判定 |
| Runtime | 执行、恢复、取消、强制治理 | 场景策略 |
| Memory | 跨任务的长期知识，按命名空间隔离 | 单个任务的中间产物 |
| Workspace | 单个任务的计划、笔记、产物 | 跨任务沉淀 |
| Session 日志 | 恢复对话与执行的依据 | 观察和统计 |
| Observe 事件 | 只读观察 | 恢复依据、审计记录 |

## 必须保持的约束

- 模型输出不能直接修改执行状态。计划变更要先通过校验，再写入状态。
- 已完成的步骤不能被重规划改写（`core/state/planes.go:417`）。
- 存储、预算和权限范围由宿主创建和关闭，框架不隐式创建。
- goagent 不能导入 goagent-harness 和 goagent-contrib，由 `scripts/apicheck` 检查。
- 新增顶层目录前，先在 `scripts/apicheck/main.go` 的 `layers` 中声明所在层。

## 目前越界的地方

- 图拓扑的成员默认不收窄权限；需要时用 `multiagent.IsolatedStep` 包装（审计之后新增）。
- 裸工具绕过 Dispatcher 的审批、吊销和依赖参数的授权（调用时的作用域复查和污点检查已在审计后补上）。
- 计划执行同时存在于 goagent 与 goagent-harness，没有说明何时用哪一套（压缩已在审计后合并到 `contextpolicy`）。

详情见 [current-state.md](current-state.md)。
