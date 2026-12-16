# 能力矩阵

本文是 Phase 0 审计的证据表：每项能力现在是什么状态，代码和测试在哪里。结论与差距分析见 [current-state.md](current-state.md)。

## 约定

- 审计基线：goagent `3a8a1aaa`、goagent-harness `450a4a9`、goagent-examples `a291e1a`、goagent-contrib `f428a59`。
- 路径默认相对 goagent 仓库根；`H:` 前缀表示 goagent-harness 仓库。
- “稳定/实验”按 `scripts/stable-packages.txt` 判断。goagent-harness 没有稳定包清单，标 `H`。
- 测试列只证明“有对应测试”。goagent 的测试在基线上全部通过；goagent-harness 只跑过 planning 的 6 个用例，其余只核实了测试存在。独立复审读过其中约 35 个 goagent 测试的内容，其余没有逐个审查断言，也没有测覆盖率。

| 状态 | 含义 |
|------|------|
| Implemented | 主流程已实现且有测试；“缺口”列记录仍有的限制 |
| Partial | 有实现，但缺少计划要求的一部分 |
| Missing | 没有实现 |
| Not Needed | 没有明确需求，不为架构完整而实现 |

计划中的 Experimental 单独放在“包级别”一列，因为一项能力可以同时“实现完整”和“API 未稳定”。

## 认知能力

| 能力 | 状态 | 包级别 | 源码 | 测试 | 缺口 |
|------|------|--------|------|------|------|
| 感知：图像 | Implemented | 稳定 | `llm/client.go:42`、`builder/image_resolver.go` | `builder/user_input_test.go:46`、`builder/image_resolver_test.go:99` | — |
| 感知：音频、文件内容 | Missing | — | — | — | 定位文档把多模态列为不做 |
| 推理：工具循环 | Implemented | 稳定 | `builder/tool_events.go:359` | `builder/tool_events_test.go:70`、`builder/tool_events_test.go:123` | — |
| 推理：生成计划 | Implemented | H | `H:planning/agent_planner.go:11` | `H:planning/graph_test.go:68` | 内核不提供，属既有决定 |
| 行动：统一工具执行 | Implemented | 稳定 | `tools/dispatcher.go:337` | `tools/dispatcher_test.go:46`、`tools/dispatcher_test.go:100` | 裸工具不经过它，见 [current-state.md](current-state.md#裸工具) |
| 反思：在线（工具错误反馈、输出校验） | Implemented | 稳定 | `builder/output_validation.go:12` | `builder/tool_error_feedback_test.go:51`、`builder/output_validation_test.go:25` | — |
| 反思：对抗评审 | Implemented | 实验 | `multiagent/adversarial.go:84` | `multiagent/adversarial_test.go:165` | 手写循环，未用 `workflow.Graph` |
| 反思：离线记忆反思 | Implemented | 实验 | `memory/worker.go:908` | `memory/memory_test.go:538` | — |

### 记忆

`memory` 整包为实验包。

| 能力 | 状态 | 源码 | 测试 | 缺口 |
|------|------|------|------|------|
| 提取与取代旧记录 | Implemented | `memory/worker.go` | `memory/memory_test.go:395` | — |
| 存储 | Implemented | `memory/memory.go` | `memory/durable_state_test.go:164`、`memory/durable_state_test.go:191` | — |
| 检索与排序 | Implemented | `memory/memory.go:591`、`memory/rank.go` | `memory/memory_test.go:93`、`memory/memory_test.go:202` | — |
| 更新与冲突处理 | Implemented | `memory/memory.go:406` | `memory/lifecycle_test.go:46` | — |
| 整理 | Partial | `memory/community.go` | `memory/community_test.go:18` | 没有周期性的跨记录整合；`KindObservation` 只能由宿主写入 |
| 遗忘、回退、清理 | Implemented | `memory/memory.go:700`、`:777`、`:919` | `memory/lifecycle_test.go:94`、`memory/memory_test.go:571`、`memory/lifecycle_test.go:203` | — |
| 时间检索 | Implemented | `memory/record.go` | `memory/occurred_test.go:214` | — |
| 实体关系 | Implemented | `memory/graph.go` | `memory/graph_test.go:93`、`memory/graph_test.go:137` | — |
| 派生数据级联删除 | Implemented | `memory/memory.go:700` | `memory/cascade_test.go:165` | — |
| 命名空间隔离 | Partial | `memory/record.go:204`、`:216` | `memory/memory_test.go:93`、`memory/memory_test.go:128` | 未绑定即拒绝读写；没有“私有 + 共享”两层组合 |
| 可观察 | Missing | — | — | 包内非测试代码没有 observe 事件和日志 |

## Harness 能力

| 能力 | 状态 | 包级别 | 源码 | 测试 | 缺口 |
|------|------|--------|------|------|------|
| BeforeRun / AfterRun | Partial | 稳定 | `core/middleware`、`builder/configurable_agent.go:65` | `builder/panic_test.go:248`（前）、`builder/output_validation_test.go:25`（后） | 不受 HookSpec 冲突校验；durable 恢复时会重跑，没有测试断言这一点 |
| BeforeModel | Implemented | 稳定 | `builder/loop_hooks.go` | `builder/loop_hooks_test.go:322`、`builder/loop_hooks_test.go:345` | — |
| AfterModel | Implemented | 稳定 | `builder/loop_hooks.go` | `builder/response_hooks_test.go:256` | 只读 |
| BeforeTool | Implemented | 稳定 | `tools/pipeline.go`、`tools/hookspec.go:68` | `tools/pipeline_hookspec_test.go:43` | — |
| AfterTool | Implemented | 稳定 | `tools/pipeline.go` | `tools/pipeline_hookspec_test.go:166` | 不能 FailClosed |
| 按步骤过滤工具 | Implemented | 稳定 | `builder/hooks.go:179` | `builder/tool_filter_test.go:46`、`builder/tool_filter_test.go:122` | 零工具 Agent 不可用 |
| 窗口压缩 | Implemented | 稳定 / H | `builder/contextpolicy/compaction.go:90`、`H:preset/compaction.go:74` | `builder/compaction_test.go:27`、`H:preset/c_test.go:261` | harness 经 `Keep`、`Annotate` 定制同一实现（审计后合并）；零工具 Agent 不可用 |
| 按消息数裁剪历史 | Not Needed | — | — | — | 已由压缩覆盖 |
| 大结果落盘 | Implemented | 稳定 | `builder/contextpolicy/offload.go:64`、`tools/spill/spill.go:38` | `builder/offload_test.go:65`、`tools/spill/spill_test.go:78` | 两套实现 |
| 工具输出语义压缩 | Missing | — | — | — | 只有落盘和截断；没有已知需求 |
| 统一 token 预算 | Partial | 混合 | `builder/contextpolicy/compaction.go:26`、`builder/model_budget.go`、`memory/memory.go` | `builder/contextpolicy/compaction_test.go:235` | 压缩、记忆召回、模型预算各算各的 |
| 工作区：文件 | Implemented | H | `H:tools/coding/workspace.go:28` | `H:tools/coding/coding_test.go:112` | 面向编码场景 |
| 工作区：Plan / Notes / Findings / Logs / References | Partial | H | `H:tools/coding/workspace.go:28`、`H:planning/model.go:154` | — | todos 只在内存；没有任务级、可恢复的统一内容存储 |
| Skills：发现、按需加载 | Implemented | 实验 | `skills/catalog.go`、`tools/skill/tool.go` | `skills/catalog_test.go:43`、`tools/skill/tool_test.go:48` | — |
| Skills：版本 | Partial | 实验 | `skills/parse.go` | `skills/parse_test.go:16`、`revision/revision_test.go:290` | 记录版本与摘要，不能按版本选择 |
| Skills：权限 | Missing | 实验 | `skills/parse.go:29` | — | `allowed-tools` 只解析，没有代码使用 |
| Skills：组合 | Missing | — | — | — | 没有依赖字段；没有已知需求 |
| HITL | Implemented | 稳定 | `tools/pipeline_approval.go:210`、`core/durable/run.go:21` | `tools/approval_durable_test.go:69`、`builder/interrupt_tool_test.go:65` | 无 journal 或 CallID 时答案不落盘 |

## 编排与执行拓扑

| 能力 | 状态 | 包级别 | 源码 | 测试 | 缺口 |
|------|------|--------|------|------|------|
| Chain / Branch / Loop | Implemented | 稳定 | `workflow/graph.go` | `workflow/graph_test.go:27`、`workflow/graph_test.go:56` | — |
| Parallel | Implemented | 稳定 | `workflow/parallel.go:40` | `workflow/parallel_test.go:26` | — |
| 计划 DAG 与环检测 | Implemented | 稳定 / H | `core/state/planes.go:536`、`H:planning/validate.go:220` | `core/state/planes_test.go:107`、`H:planning/validate_test.go:15` | 两套实现 |
| 计划校验：能力、权限、预算、风险 | Partial | H | `H:planning/validate.go` | `H:planning/validate_test.go:15` | harness 校验成员、能力、输入引用、输出契约、验收覆盖；两套都没有风险等级和按步骤预算 |
| 就绪调度与并发上限 | Implemented | 稳定 / H | `workflow/plan.go:385`、`H:planning/ready.go:251` | `workflow/plan_test.go:436`、`H:planning/ready_test.go:92` | 两套实现 |
| 步骤自动重试与退避 | Partial | 稳定 / H | `builder/loop_hooks.go:158` | `H:planning/ready_test.go:92` | 模型请求能退避重试；计划步骤只有 harness 的尝试次数上限，没有退避 |
| 单步超时 | Partial | 稳定 | `builder/config_options.go:78`、`multiagent/handoff_tools.go:35` | `workflow/plan_test.go:608` | 计划执行器没有超时字段，由步骤自己的 Agent 配置 |
| 取消 | Implemented | 稳定 | `workflow/execute.go`、`workflow/plan.go:385` | `workflow/parallel_test.go:175`、`workflow/durable_test.go:378` | 只能取消整个 Run，没有单步取消 API |
| 重规划 | Implemented | 稳定 / H | `workflow/plan.go:559`、`H:planning/replan.go:16` | `core/state/planes_test.go:128`、`H:planning/replan_test.go:22` | 两套实现 |
| 计划 Revision | Partial | H | `H:planning/replan.go:16` | `H:planning/replan_test.go:22` | 旧版任务清单不留存；`PlanExecutor` 没有 Revision |
| 已完成步骤不重跑 | Implemented | 稳定 / H | `core/state/planes.go:417`、`H:planning/replan.go:198` | `core/state/planes_test.go:128`、`H:planning/replan_test.go:22` | — |
| 步后验收 | Implemented | 稳定 | `interfaces/probe.go:48`、`workflow/plan.go:507` | `workflow/plan_test.go:456` | 四个仓库都没有 Probe 的生产实现 |
| 任务实体与队列 | Partial | 实验 | `management/types.go:107`、`management/worker.go:185` | `management/worker_recovery_paging_test.go:84` | 没有计划执行时间；Worker 槽位不会自动过期；只接 DurableGraph |

## 多 Agent

`multiagent` 整包为实验包。

| 能力 | 状态 | 源码 | 测试 | 缺口 |
|------|------|------|------|------|
| 同步委派 | Implemented | `multiagent/handoff_tools.go:61` | `multiagent/handoff_test.go:117` | — |
| 后台委派 | Implemented（H） | `H:background/background.go:430` | `H:preset/background_test.go:139` | — |
| 顺序、循环、主管路由 | Implemented | `multiagent/sequential.go:36`、`multiagent/loop.go:23`、`multiagent/router.go:24` | `multiagent/loop_test.go:20`、`multiagent/router_test.go:29` | 默认不做成员隔离，可用审计后新增的 `IsolatedStep` 包装，见 [current-state.md](current-state.md#各执行路径的治理覆盖) |
| 防环与跳数上限 | Implemented | `multiagent/handoff.go:110` | `multiagent/handoff_test.go:62` | — |
| 成员失败传递与清理 | Implemented | `multiagent/handoff_tools.go:178` | `multiagent/handoff_test.go:412`、`multiagent/audit_regression_test.go:249` | — |
| 子 Agent 权限收窄 | Implemented | `multiagent/isolation.go:30`、`H:preset/child.go:10` | `multiagent/handoff_test.go:117`、`H:preset/b_test.go:238` | 两套机制；harness 一侧没有委托链记录 |
| 上下文隔离 | Partial | `multiagent/isolation.go:30` | `multiagent/step_test.go:42` | 每次执行新开会话，历史由此隔离；环境只有配置了 `IsolateEnv` 才隔离 |
| 注册与能力发现 | Partial | `management/agent.go:21`、`management/a2a/handler.go:121` | — | 按名字注册；AgentCard 只有一项 skill；不能按能力匹配 |
| 远程 Agent | Implemented（`a2a` 为实验包） | `a2a/remote/client.go:261` | `a2a/remote/client_test.go:59` | — |

## 运行时与基础设施

| 能力 | 状态 | 包级别 | 源码 | 测试 | 缺口 |
|------|------|--------|------|------|------|
| 持久操作（重放、对账） | Implemented | 稳定 | `core/durable/operation.go:335`、`tools/dispatcher_durable.go:48` | `core/durable/operation_test.go:229`、`tools/rejected_test.go:96` | — |
| 图的检查点、恢复、迁移 | Implemented | 稳定 | `workflow/durable.go:126`、`workflow/resume.go:53`、`workflow/migration.go:35` | `workflow/durable_test.go:38`、`workflow/resume_test.go:166`、`workflow/migration_test.go:17` | — |
| 并行节点的持久恢复 | Implemented | 稳定 | `workflow/durable_parallel.go` | `workflow/durable_parallel_test.go:176` | — |
| 计划的持久恢复 | Implemented | 稳定 | `workflow/plan.go:385` | `workflow/plan_test.go:514` | `PlanExecutor` 没有生产调用方 |
| 会话日志与回退 | Implemented | 稳定 | `core/session/recorder.go:22`、`core/session/recorder.go:309` | `core/session/session_test.go:349`、`builder/session_state_test.go:72` | — |
| 租约存储 | Implemented | 稳定 | `core/durable/leasestore` | `core/durable/leasestore/mem_test.go:247` | `management.Worker` 没有使用它 |
| LLM 接口 | Implemented | 稳定 | `llm/client.go:18`、`llm/stream_client.go:18` | `llm/complete_test.go:32`、`llm/complete_test.go:58` | — |
| MCP 客户端 | Implemented | 稳定 | `mcp/remote/client.go:79` | `mcp/remote/client_test.go:21` | — |
| MCP 服务端 | Implemented | 实验 | `management/mcpserver/server.go:58` | `management/protocol/regression_test.go:51`、`management/protocol/integration_test.go:181` | — |
| 可观测 | Implemented | 稳定 | `core/observe/event.go:43` | `core/observe/log_test.go:63` | `PlanExecutor` 自身不发事件 |

## 治理

| 能力 | 状态 | 包级别 | 源码 | 测试 | 缺口 |
|------|------|--------|------|------|------|
| Policy | Implemented | 稳定 / H | `tools/policy/policy.go:107`、`H:permissions/controller.go:160` | `tools/policy/policy_test.go:54`、`H:permissions/controller_test.go:30` | 按工具名和命令前缀匹配，不能当作安全边界 |
| Authority | Implemented | 稳定 | `interfaces/authority.go:44`、`tools/dispatcher_admission.go:171`、`tools/exposure.go:43` | `tools/authority_scope_test.go:26` | 审计时裸工具只在交给模型前检查 `AuthorityScope`；审计后 `tools.InvokeUngoverned` 补了调用时复查，吊销与依赖参数的授权仍只在 Dispatcher |
| 预算：token、请求、工具调用、期限 | Implemented | 稳定 | `core/budget/controller.go:35`、`core/budget/pool.go:27` | `core/budget/controller_test.go:69`、`core/budget/pool_test.go:218` | — |
| 预算：按子 Agent 归因 | Implemented | 稳定 | `core/budget/attribution.go:51` | `core/budget/attribution_test.go:17` | 只归因，不限额 |
| 预算：金额、按子 Agent 配额 | Missing | — | — | — | — |
| 审批 | Implemented | 稳定 | `tools/pipeline_approval.go:210`、`workflow/durable.go:32` | `tools/approval_durable_test.go:69`、`multiagent/router_test.go:105` | — |
| 审计 | Partial | 实验 | `management/service.go:179` | `management/offline_reconciliation_test.go:108` | 只覆盖管理操作；工具调用时的授权结果和计划修订没有审计记录 |
| 污点与写回核验 | Implemented | 稳定 | `tools/dispatcher_admission.go:261`、`tools/writeback.go:409` | `tools/taint_test.go:60`、`tools/writeback_test.go:129` | 只对 Dispatcher 工具生效 |
| 输入风险检测 | Missing | — | — | — | 没有内置实现；可由宿主通过钩子接入 |
| 强制治理装配 | Implemented | 稳定 | `execution/governed.go:32` | `execution/governed_test.go:146` | 只有示例和 `scripts/stabilitysoak` 使用 |
