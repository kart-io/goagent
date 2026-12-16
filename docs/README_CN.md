# GoAgent 文档

[English](README.md) | [中文](README_CN.md)

GoAgent 是嵌入 Go 服务的 Agent 执行内核：原生工具循环、类型化工作流图、持久执行与审批恢复、请求预算、会话日志、只读观察与 MCP。Preset、编码工具等装配能力位于独立项目 goagent-harness（见[迁移指南](guides/HARNESS_MIGRATION_CN.md)），检索器与多实例持久存储位于 [goagent-contrib](https://github.com/kart-io/goagent-contrib)，业务案例位于 [goagent-examples](https://github.com/kart-io/goagent-examples)。两个仓库按第三方依赖划分：接口、不带第三方依赖的通用逻辑、内存实现与一致性测试套件留在本仓库，goagent-contrib 只放绑定具体驱动或服务的实现（判断规则见其 README 的"模块边界"）。

## 按阶段阅读（L1 → L2 → L3）

按当前接入深度按需阅读，不必一次了解全部模块：

| 阶段 | 目标 | 推荐入口 |
| --- | --- | --- |
| **L1 · 原生工具循环** | 15 行代码跑通带上限的原生工具循环 | [快速入门](guides/QUICKSTART_CN.md) · [Builder API 参考](guides/BUILDER_API_REFERENCE_CN.md) · [执行契约](guides/EXECUTION_CONTRACT_CN.md) |
| **L2 · 持久化与人工审批** | 崩溃恢复、断点续跑与跨进程审批 | [人工介入](guides/HUMAN_IN_THE_LOOP_CN.md) · [原生编排与工具体系](guides/NATIVE_ORCHESTRATION_CN.md) · [通用流程编排](../workflow/README_CN.md) |
| **L3 · 生产级受控运行** | 根预算、工具准入、主体收窄与可观测 | [宿主标准接入](guides/HOST_INTEGRATION_CN.md) · [执行治理](guides/EXECUTION_GOVERNANCE_CN.md) · [API 稳定性政策](API_STABILITY_CN.md) |

## 入门

- [快速入门](guides/QUICKSTART_CN.md)：`AsRunnable` 入口、工具、RAG、流式调用与旧接口迁移
- [使用指南](guides/USER_GUIDE_CN.md)：工具、记忆、中间件、错误处理
- [Builder API 参考](guides/BUILDER_API_REFERENCE_CN.md)：Builder 方法、默认值与循环扩展点
- [执行契约](guides/EXECUTION_CONTRACT_CN.md)：各执行入口的能力与边界

## 编排与持久执行

- [人工介入：暂停、恢复与检查点](guides/HUMAN_IN_THE_LOOP_CN.md)：人工输入、状态修改、审批分支与跨进程恢复

- [原生编排与工具体系](guides/NATIVE_ORCHESTRATION_CN.md)：`workflow.Graph`、持久图、Dispatcher 与审批恢复
- [通用流程编排](../workflow/README_CN.md)：图编译、分支、并行汇合、有界循环与 Agent 适配
- [可组合编排](guides/COMPOSABLE_ORCHESTRATION_CN.md)：根预算、子 Agent 工具、持久上下文引用与只读观察
- [会话日志](../core/session/README_CN.md)：事件日志、分叉、轨迹导出
- [上下文治理](guides/CONTEXT_POLICY_CN.md)：工具结果卸载与自定义 PreStep
- [基于证据的 RAG 与流式](guides/GROUNDED_RAG_AND_STREAMING_CN.md)

## 宿主接入与治理

- [AgentRevision 与会话绑定](guides/AGENT_REVISIONS_CN.md)：不可变配置与工件归档、旧程序加载、新旧会话版本隔离

- [Skills 加载](guides/SKILLS_CN.md)：可复用 Catalog、按需正文与资源读取、可选工具适配及宿主边界
- [宿主标准接入](guides/HOST_INTEGRATION_CN.md)：Scope、BuildContext、恢复身份与资源生命周期
- [统一运行管理](../management/README.md)（实验性）：Agent、Session、Task、Approval、Worker 与只读运行观测；[迁移指南](guides/MANAGEMENT_MIGRATION_CN.md)
- [HTTP/SSE/WebSocket、Webhook与Hooks](guides/HTTP_AGENT_CN.md)：安装、页面/客户端案例、宿主装配、可替换连接接口与正式文档入口
- [扩展契约](guides/EXTENSION_CONTRACT_CN.md)
- [执行治理](guides/EXECUTION_GOVERNANCE_CN.md)：预算、诊断与资源治理
- [MCP 与可恢复步骤](guides/PRIORITY_CAPABILITIES_CN.md)
- [工具中间件](guides/TOOL_MIDDLEWARE_CN.md)、[缓存](guides/CACHING_GUIDE_CN.md)、[插件：Agent 能力包](guides/PLUGIN_SYSTEM_GUIDE_CN.md)
- [Option 模式](guides/OPTION_PATTERN_BEST_PRACTICES_CN.md)

## LLM 提供商

- [LLM 提供商指南](guides/LLM_PROVIDERS_CN.md)、[能力对照](guides/PROVIDER_CAPABILITIES_CN.md)、[最佳实践](guides/PROVIDER_BEST_PRACTICES_CN.md)、[持续回归](guides/PROVIDER_REGRESSION_CN.md)
- [MiniMax Anthropic 协议接入](guides/MINIMAX_ANTHROPIC_CN.md)：国内端点、显式凭据配置、原生工具续接与真实验证边界
- [Embedder 提供商](https://github.com/kart-io/goagent-contrib/blob/master/retrieval/EMBEDDER_PROVIDERS.md)（goagent-contrib）

| 提供商 | 构造函数（`llm/providers`） | `AsRunnable` 与原生工具流 |
|---|---|---|
| OpenAI 及兼容端点 | `NewOpenAIWithOptions` | 支持 |
| DeepSeek | `NewDeepSeekWithOptions` | 支持 |
| Gemini | `NewGeminiWithOptions` | 支持 |
| Anthropic | `NewAnthropicWithOptions` | 支持（官方 SDK） |
| Kimi | `NewKimiWithOptions` | 支持（OpenAI 兼容预设） |
| SiliconFlow | `NewSiliconFlowWithOptions` | 支持（OpenAI 兼容预设） |
| Ollama | `NewOllamaWithOptions` | 支持（OpenAI 兼容预设） |
| MiniMax | `NewMiniMaxWithOptions` | 支持（OpenAI 兼容预设） |

`AsRunnable`、`ExecuteStream` 接受任意 `llm.Client`；原生工具循环、`Start` 句柄与循环扩展点需要 `llm.ToolStreamClient`。表中“支持”的 Provider 同时实现两者。

## 架构与设计

- [定位与四仓库边界](design/GOAGENT_POSITIONING.md)：执行内核范围、主仓双轨实验模块与仓库职责划分
- [代码设计与功能思维导读](architecture/CODE_READING_GUIDE_CN.md)：全局 8 层分层、功能模块树、3 条核心执行链路与源码阅读路线
- [架构概述](architecture/ARCHITECTURE.md)、[组件关系图](architecture/COMPONENT_DIAGRAM.md)、[导入层级](architecture/IMPORT_LAYERING.md)
- [能力模型与执行拓扑分离](architecture/CAPABILITY_TOPOLOGY_SEPARATION.md)
- 架构演进 Phase 0 审计：[总览](architecture/overview.md)、[现状与差距](architecture/current-state.md)、[能力矩阵](architecture/capability-matrix.md)、[模块边界](architecture/module-boundaries.md)、[依赖图](architecture/dependency-graph.md)、[ADR 0001](architecture/adr/0001-agent-architecture-evolution.md)
- [设计概述](design/DESIGN_OVERVIEW.md)、[时序图](design/SEQUENCE_DIAGRAMS.md)、[流程图](design/FLOW_DIAGRAMS.md)
- [Harness 核心设计](design/HARNESS_CORE_DESIGN.md)
- [错误语义](design/ERROR_SEMANTICS.md)：故障、Kind 与可重试的唯一分类器，公开文本边界，失败工件往返
- [运行能力与后续验收](guides/RUNTIME_READINESS_CN.md)：已实现能力、部署限制、记忆迁移与后续评测清单
- [记忆系统设计](design/MEMORY_DESIGN.md)、[长期记忆的删除优先](design/MEMORY_GOVERNANCE.md)：G0/G1/G2 已合并，包含召回块不进日志、durable.Store 存储与派生数据级联失效；[管理功能](design/MEMORY_ADMIN.md)中的分页列表与共享命名空间仍待实施
- [HTTP Agent设计](design/HTTP_AGENT_DESIGN.md)：内核与网络模块边界、执行与接纳/通知的资源责任

## API 参考

- [核心 API](api/CORE_API.md)、[Tool API](api/TOOL_API.md)、[LLM API](api/LLM_API.md)、[Middleware API](api/MIDDLEWARE_API.md)
- 完整签名以 [pkg.go.dev](https://pkg.go.dev/github.com/kart-io/goagent) 或 `go doc` 为准
- [API 稳定性政策](API_STABILITY_CN.md)（[English](API_STABILITY.md)）：哪些包承诺兼容、弃用流程与 v1.0 路线

## 评测

- [GoAgent 评测](../evaluation/agentbench/README.md)

## 开发

- [开发指南](development/DEVELOPMENT_GUIDE.md)、[测试最佳实践](development/TESTING_BEST_PRACTICES.md)、[Panic 处理](development/PANIC_HANDLING.md)
- [业务接入与故障恢复验收](development/BUSINESS_ACCEPTANCE.md)：授权、业务幂等、崩溃恢复、数据库接管与验收证据

## 相关链接

- [项目 README](../README_CN.md)
- [更新日志](../CHANGELOG.md)
- [示例代码](../examples/README.md)
