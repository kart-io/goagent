# GoAgent - Go 语言 AI Agent 框架

[![Go Reference](https://pkg.go.dev/badge/github.com/kart-io/goagent.svg)](https://pkg.go.dev/github.com/kart-io/goagent)
[![Latest Release](https://img.shields.io/github/v/release/kart-io/goagent?style=flat-square&logo=github)](https://github.com/kart-io/goagent/releases/latest)
[![Build](https://img.shields.io/github/actions/workflow/status/kart-io/goagent/ci.yml?branch=master&style=flat-square&logo=github)](https://github.com/kart-io/goagent/actions/workflows/ci.yml)
[![Go Version](https://img.shields.io/github/go-mod/go-version/kart-io/goagent?style=flat-square&logo=go)](go.mod)
[![License](https://img.shields.io/github/license/kart-io/goagent?style=flat-square)](LICENSE)
[![DeepWiki](https://img.shields.io/badge/deepwiki-view-blueviolet?style=flat-square)](https://deepwiki.com/kart-io/goagent)

[English](README.md) | [中文](README_CN.md)

[快速开始](docs/guides/QUICKSTART_CN.md) · [API 文档](https://pkg.go.dev/github.com/kart-io/goagent) · [示例](examples/README.md) · [更新日志](CHANGELOG.md)

[架构概述](docs/architecture/ARCHITECTURE.md) · [开发指南](docs/development/DEVELOPMENT_GUIDE.md) · [测试指南](docs/development/TESTING_BEST_PRACTICES.md) · [提供商能力](docs/guides/PROVIDER_CAPABILITIES_CN.md)

GoAgent 是嵌入 Go 业务服务的可恢复、可计量、可观测 Agent 执行内核：原生工具循环、带持久检查点与审批的类型化工作流图、请求预算、会话日志、OpenTelemetry 事件与 MCP。

相关仓库：

- [goagent-contrib](https://github.com/kart-io/goagent-contrib)：检索器（BM25、混合、重排序、Qdrant）、文档加载、实用工具与多实例 Postgres `durable.Store`。
- [goagent-examples](https://github.com/kart-io/goagent-examples)：业务案例（DevOps、文章审核、自动回复、退款恢复、真实模型编排）。
- [goagent-harness](https://github.com/kart-io/goagent-harness)：Preset、计划模式、压缩、技能装配、子 Agent 组件与编码工具，见 [Harness 迁移指南](docs/guides/HARNESS_MIGRATION_CN.md)。

| 仓库 | 定位 | 兼容说明 |
| --- | --- | --- |
| `goagent`（`v0.72+`） | 执行内核（24 个[稳定包](docs/API_STABILITY_CN.md)） | 正向 `v1.0.0` 收敛；`memory`、`management`、`harness/env` 仍属实验面 |
| `goagent-contrib` | 外部存储与后端适配（Postgres `durable.Store`、Redis、Qdrant、检索器） | 升级时与 `goagent` 对应次版本对齐 |
| `goagent-harness` | Preset 装配、沙箱策略、权限模板与编码工具 | 固定至已验证的 `goagent` 版本；本地联调用 `go.work` |
| `goagent-examples` | 端到端业务场景与实模评测 | 消费上述仓库的独立业务示范 |

## 为什么选 GoAgent

在生产服务里跑 Agent，每次执行都需要**能扛住重启、能等人审批、不超预算**。GoAgent 把这些放进执行内核，而不是留给宿主自己拼：

- **可恢复**：`core/durable` 记录 Agent 循环中的每个模型回合与工具调用，持久图逐步保存检查点；进程重启后回放已完成的操作并继续。内置文件存储，多实例 Postgres 存储在 goagent-contrib。
- **人工审批是一等暂停**：图节点、并行分支或工具可以暂停等待校验后的人工输入，再由另一个进程恢复。
- **执行治理**：每次运行一个根预算，同时限制模型请求数、预留 token、工具调用数、子 Agent 调用数与截止时间，可随运行持久化（`core/budget`）；工具准入、审批与守卫都在唯一的工具执行路径上（`tools.Dispatcher`/`Pipeline`）。
- **可观测**：只读执行事件（`core/observe`）与可选的 OpenTelemetry 追踪和指标。

```mermaid
flowchart LR
    host["你的 Go 服务"] --> scope["execution.Scope<br/>运行/会话 ID、预算、期限"]
    scope --> agent["builder agent<br/>原生工具循环"]
    scope --> wf["workflow.DurableGraph<br/>分支、并行、审批"]
    agent --> llm["llm/providers<br/>OpenAI, DeepSeek, Gemini, Anthropic, ..."]
    agent --> disp["tools.Dispatcher<br/>校验、授权、准入"]
    wf --> disp
    disp --> tools["函数工具、MCP、A2A"]
    agent -. journal .-> durable[("core/durable<br/>文件或 Postgres 存储")]
    wf -. checkpoint .-> durable
    disp -. tool calls .-> durable
    agent -. events .-> observe["core/observe -> OpenTelemetry"]
```

三条命令离线体验（不需要 API Key；第一个进程在等待审批时就退出）：

```bash
DIR=$(mktemp -d)
go run ./examples/human-in-the-loop -dir "$DIR" -text '待审查的草稿'
# -> "Node": "review", "Waiting": true, "Key": "189efb28..."   （进程退出）

go run ./examples/human-in-the-loop -dir "$DIR" -action resume -key '<Key>' \
  -reviewer demo-reviewer -decision approve -text '人工修订后的草稿'
# -> "Node": "__end__", "Done": true, "status": "accepted", "text": "人工修订后的草稿"
```

> **项目状态**：GoAgent 正在向 `v1.0.0` 收敛。24 个执行路径稳定包遵循 [API 稳定性策略](docs/API_STABILITY_CN.md)，破坏性变更与迁移说明见 [CHANGELOG.md](CHANGELOG.md)。

## 渐进式接入路径

复杂度按需引入——每一层都是可选的，在你主动接入前不强制依赖任何外部服务：

| 阶段 | 目标 | 最小引入包 | 离线示例 / 指南 |
| --- | --- | --- | --- |
| **L1 · 原生工具循环** | 15 行代码跑通带上限的工具循环（无需存储、工作流或 OTel） | `builder` + `llm/providers`（按需加 `tools`） | [快速开始](docs/guides/QUICKSTART_CN.md) |
| **L2 · 持久化与人工审批** | 进程重启不重放副作用、支持跨进程审批暂停 | + `core/durable`（内置 `FileStore`）+ `workflow` | [human-in-the-loop](examples/human-in-the-loop/) · [HITL 指南](docs/guides/HUMAN_IN_THE_LOOP_CN.md) |
| **L3 · 生产级受控运行** | 根预算、工具准入审批、主体收窄、结构化日志与 OTel | + `execution` + `tools.Dispatcher`/`Pipeline` + `core/budget` + `core/observe`（多实例配 `goagent-contrib` PG 存储） | [execution-governed](examples/execution-governed/) · [宿主接入](docs/guides/HOST_INTEGRATION_CN.md) |

## 特性

- **Skills 加载**：独立的只读 `skills.Catalog` 提供元数据、正文和附属资源读取，可选 `load_skill` 工具适配。见 [Skills 指南](docs/guides/SKILLS_CN.md)。
- **统一执行入口**：`agent.AsRunnable()` 的 `Invoke`、`Stream` 共用同一执行源，工具、检索、中间件与钩子走同一路径。
- **原生工具循环**：模型在一次流式请求中选择工具或直接回答（OpenAI、DeepSeek、Gemini、Anthropic Provider 及 Kimi、SiliconFlow、Ollama 预设）；可选并发工具调用与直接返回工具。
- **循环扩展点**：PreStep、Request、RequestError、Response、TurnStopping 钩子，提示词段落与上下文，以及接受 Steer/Inject/Redirect/Followup 的运行句柄 `Handle`。
- **持久执行**：`core/durable` 记录模型回合与工具调用；`workflow.Graph` 编译带分支、并行汇合、有界循环与审批恢复的类型化图。
- **人工介入**：审批暂停处经 `DurableGraph.Resume` 接收校验后的人工输入；节点、并行分支、可中断工具与嵌套子图可用 `durable.Await[T]`（配合类型化 `durable.WaitToken[T]`）在执行中途暂停，从检查点恢复。见 [HITL 指南](docs/guides/HUMAN_IN_THE_LOOP_CN.md)。
- **执行治理**：根预算（`core/budget`）、带审批、守卫与准入限制的 `tools.Dispatcher`/`Pipeline`、工具结果卸载、会话日志（`core/session`）。
- **LLM 提供商**：OpenAI（及兼容端点）、DeepSeek、Gemini 支持 `AsRunnable` 与原生工具循环；Kimi、SiliconFlow、Ollama 是 OpenAI 兼容预设，Anthropic 基于官方 SDK，支持相同。见[提供商对照](docs/README_CN.md#llm-提供商)。
- **可观测性**：只读执行事件（`core/observe`）与 OpenTelemetry 集成（`observability`）。
- **A2A / MCP**：连接外部 Agent 与 MCP 工具，并通过 A2A/MCP 发布 GoAgent；与 HTTP 共用任务服务，支持输入、审批、状态查询和取消。见[协议接入](docs/guides/PROTOCOL_ADAPTERS_CN.md)。

## 快速开始

```bash
go get github.com/kart-io/goagent
export OPENAI_API_KEY=...
export OPENAI_MODEL=...   # 可选：OPENAI_BASE_URL 指向 OpenAI 兼容端点
```

```go
package main

import (
    "context"
    "fmt"
    "log"
    "time"

    "github.com/kart-io/goagent/builder"
    "github.com/kart-io/goagent/llm/providers"
)

func main() {
    // 未通过 llm.With* 选项显式设置时，读取 OPENAI_API_KEY / OPENAI_MODEL / OPENAI_BASE_URL。
    client, err := providers.NewOpenAIWithOptions()
    if err != nil {
        log.Fatal(err)
    }

    agent, err := builder.Build(context.Background(), builder.Spec{
        Client:       client,
        SystemPrompt: "你是一个有帮助的助手。",
        Loop: builder.LoopConfig{
            MaxIterations: 6,
            Timeout:       30 * time.Second,
        },
    })
    if err != nil {
        log.Fatal(err)
    }

    out, err := agent.AsRunnable().Invoke(context.Background(), "用一句话介绍你自己。")
    if err != nil {
        log.Fatal(err)
    }
    fmt.Println(out.Result)
}
```

### 工具

工具实现 `interfaces.Tool`（`Name`、`Description`、`ArgsSchema`、`Invoke`）。`tools.NewFunctionTool` 把函数包装为工具：

```go
weather := tools.NewFunctionTool(
    "get_weather",
    "查询城市当前天气",
    `{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}`,
    func(ctx context.Context, args map[string]interface{}) (interface{}, error) {
        city, _ := args["city"].(string)
        return map[string]string{"city": city, "weather": "晴"}, nil
    },
)

agent, err := builder.Build(ctx, builder.Spec{
    Client:       client,
    SystemPrompt: "你可以查询天气。",
    Tools:        []interfaces.Tool{weather},
    // 宿主确认只读；有副作用的工具改经 Dispatcher 接入
    ToolOverrides: map[string]tools.MetadataOverride{weather.Name(): {Danger: interfaces.DangerSafe, ReadOnly: true}},
    Loop: builder.LoopConfig{
        MaxIterations:        6, // 包含最终回答
        MaxRequestRecoveries: 3,
    },
    Hooks: builder.HooksConfig{
        RequestErrorHooks: []builder.HookRule[builder.RequestErrorHook]{
            {
                Spec: tools.HookSpec{Name: "retry-transient"},
                Hook: builder.RetryTransient(3, func(retry int) time.Duration {
                    return time.Duration(retry) * 200 * time.Millisecond
                }),
            },
        },
    },
})
if err != nil {
    return err
}
out, err := agent.AsRunnable().Invoke(ctx, "巴黎天气怎么样？")
```

### 流式调用

```go
ctx, cancel := context.WithCancel(ctx)
defer cancel() // 提前停止消费时必须取消

chunks, err := agent.AsRunnable().Stream(ctx, question)
if err != nil {
    return err
}
for chunk := range chunks {
    if chunk.Error != nil {
        return chunk.Error
    }
    if chunk.Event != nil && chunk.Event.Type == "text" {
        fmt.Print(chunk.Event.Delta) // 暂态文本，可能出现在工具调用之前
    }
    if chunk.Done {
        fmt.Println(chunk.Data.Result) // 经过中间件后的最终结果
    }
}
return ctx.Err()
```

其他事件类型有 `sources`、`step`（如 `tool_start`/`tool_end`）与 `usage`；`usage` 是累计快照。参见[快速入门](docs/guides/QUICKSTART_CN.md)与[执行契约](docs/guides/EXECUTION_CONTRACT_CN.md)。

### 常用配置

所有 Agent 都是显式的 `builder.Spec`，没有预设或快捷构造函数。

```go
agent, err := builder.Build(ctx, builder.Spec{
    Client:       client,
    SystemPrompt: "你是一个有帮助的助手。",
    Loop:         builder.LoopConfig{MaxIterations: 10, Timeout: 5 * time.Minute},
})
rag, err := builder.Build(ctx, builder.Spec{
    Loop:      builder.LoopConfig{MaxIterations: 10},
    Client:    client,
    Retriever: retriever, // interfaces.DocumentRetriever
    Retrieval: builder.RetrievalConfig{MaxDocuments: 4, MaxContextRunes: 12000},
})
```

### 基于证据的 RAG

设置 `Spec.Retriever` 与 `Spec.Retrieval`（`builder.RetrievalConfig{MaxDocuments: 4, MaxContextRunes: 12000}`）在每次请求时检索证据，并在输出元数据 `retrieval_sources` 中返回来源。检索器实现 `interfaces.DocumentRetriever`，现成实现位于 [goagent-contrib/retrieval](https://github.com/kart-io/goagent-contrib/tree/master/retrieval)。参见 [RAG 与流式指南](docs/guides/GROUNDED_RAG_AND_STREAMING_CN.md)。

### 运行句柄与循环钩子

客户端实现 `llm.ToolStreamClient` 且配置了工具时，`agent.Start(ctx, input)` 在后台运行并返回 `*builder.Handle`（`Steer`、`Inject`、`Redirect`、`Followup`、`Interrupt`、`Wait`、`PendingInputs`）。`PendingInputs` 是排队中、尚未领取的输入快照，不是持久投递回执。钩子（`Hooks.PreStep`、`Hooks.ToolFilters`、`Hooks.RequestHooks`、`Hooks.RequestErrorHooks`、`Hooks.ResponseHooks`、`Hooks.TurnStopping`、`Context.PromptSections`、`Context.PromptContexts`）、工具结果卸载（`Context.Offloads`）与会话日志（`Context.SessionLog`）见 [builder README](builder/README_CN.md)、[上下文治理指南](docs/guides/CONTEXT_POLICY_CN.md) 与 [core/session](core/session/README_CN.md)。

### 持久执行与编排

- [人工介入](docs/guides/HUMAN_IN_THE_LOOP_CN.md)：审批时接收人工输入、执行中途中断、检查点与故障语义；离线示例：`examples/human-in-the-loop`、`examples/human-in-the-loop-interrupt`。
- [原生编排](docs/guides/NATIVE_ORCHESTRATION_CN.md)：`workflow.Graph`、持久图 `AsRunnable`、分支级恢复与 `tools.Dispatcher`。
- [工作流](workflow/README_CN.md)：类型化图、分支、并行汇合与有界循环。
- [多 Agent 用量统计](docs/guides/MULTI_AGENT_USAGE_CN.md)：`Identity.UsageHook` 按次接收 token 并累计统计，Agent 身份与统一计费；示例：[goagent-examples/agent-usage](https://github.com/kart-io/goagent-examples/tree/main/agent-usage)。
- [多 Agent 预置模式](docs/guides/MULTI_AGENT_PATTERNS_CN.md)：`multiagent` 包在 `workflow` 之上提供 Sequential、Loop、RouterSupervisor、`ParallelStep`、结构化交接与隔离（`HandoffPacket` / `HandoffTools`）；离线示例：`go run ./examples/multi-agent-patterns`。
- [可组合编排](docs/guides/COMPOSABLE_ORCHESTRATION_CN.md)：用 `tools.NewRunnableToolFactory` 把子 Agent 或 `workflow.DurableGraph` 包装为工具；子流程等待审批时，父流程以 `builder.ErrAgentWaiting` 挂起。
- [宿主接入](docs/guides/HOST_INTEGRATION_CN.md)：`execution.NewScope` + `execution.ConfigureSpec` + `builder.Build`；离线示例：`go run ./examples/execution-scope`。
- [扩展契约](docs/guides/EXTENSION_CONTRACT_CN.md)与[执行治理](docs/guides/EXECUTION_GOVERNANCE_CN.md)：预算、诊断与资源限制。

## 包一览

按接入阶段按需引入——大多数业务服务只需引入下方“核心执行路径”中的稳定包，其余扩展与实验模块在需要时再接入。24 个稳定包的精确清单见 [API 稳定性策略](docs/API_STABILITY_CN.md)。

### 核心执行路径（稳定包）

| 阶段 | 包 | 说明 |
|------|----|------|
| **L1** | [builder](builder/) | 声明式 `Spec` 构建 Agent、原生工具循环、钩子、`Handle` |
| **L1** | [llm](llm/) | 客户端接口与选项；`llm/providers` 为各提供商实现 |
| **L1** | [tools](tools/) | 工具注册表、函数工具、`Dispatcher`、`Pipeline`；`tools/policy`、`tools/spill`、`tools/toolargs` |
| **L2** | [core](core/) | `Runnable`/`StreamRunnable`、panic 处理、状态；子包 `durable`、`budget`、`session`、`observe`、`logging`、`middleware` |
| **L2** | [workflow](workflow/) | 类型化图编译与持久图 |
| **L3** | [execution](execution/) | 宿主作用域：运行与会话身份、日志、预算、期限、观察者 |
| **L3** | [builder/contextpolicy](builder/contextpolicy/) | 工具结果卸载（`Offload`）与上下文压缩 |
| **L3** | [mcp](mcp/) | 基于官方 SDK 的 MCP 客户端适配（`mcp/remote`） |

基础契约包：`interfaces`、`errors`、`constants`。

### 按需引入的扩展与实验模块

| 包 | 说明 |
|----|------|
| [multiagent](multiagent/) | 多 Agent 预置模式（`Sequential`、`Loop`、`RouterSupervisor`、`HandoffTools`） |
| [memory](memory/) | 长期记忆、时序图谱、派生级联与索引；[能力与迁移边界](docs/guides/RUNTIME_READINESS_CN.md)、[运行与恢复](docs/guides/MEMORY_RUNTIME_CN.md) |
| [management](management/README.md) | 可嵌入宿主的 Agent、Session、Task、Approval 与运行观测服务（HTTP / MCP / A2A） |
| [harness/env](harness/env/) | 文件系统与命令执行基础接口与实现（`LocalFS`、`LocalExecutor`、一次性 `DockerExecutor`） |
| [observability](observability/) | OpenTelemetry 追踪与指标 |
| [evaluation/agentbench](evaluation/agentbench/README.md) | 可复现的内核回归评测 |
| [testing](testing/) | Mock（`ScriptedClient`）、测试工具（`agenttest`）与会话日志回放 |

其他可选辅助包：`a2a/remote`、`cache`、`codec`、`devtools`、`plugin`、`revision`、`skills`、`store`、`utils`。

## 文档

- [快速入门](docs/guides/QUICKSTART_CN.md)
- [使用指南](docs/guides/USER_GUIDE_CN.md)
- [Builder API 参考](docs/guides/BUILDER_API_REFERENCE_CN.md)
- [HTTP/SSE/WebSocket、双向Webhook与Hooks](docs/guides/HTTP_AGENT_CN.md) · [设计](docs/design/HTTP_AGENT_DESIGN.md)
- [LLM 提供商](docs/guides/LLM_PROVIDERS_CN.md)

完整索引见 [docs/README.md](docs/README_CN.md)，破坏性变更见 [CHANGELOG.md](CHANGELOG.md)。

## 示例

可运行示例位于 [`examples/`](examples/README.md)；业务案例位于 [goagent-examples](https://github.com/kart-io/goagent-examples)。

```bash
go run ./examples/workflow
```

## 开发

```bash
git clone https://github.com/kart-io/goagent.git
cd goagent
go test ./...
golangci-lint run
bash scripts/verify_imports.sh   # 导入分层检查
bash scripts/check_coverage.sh   # 覆盖率门槛
```

## 参与贡献

欢迎提交问题、提问与 PR。开发流程、提交规范与提 PR 前需要跑的检查见 [CONTRIBUTING.md](CONTRIBUTING.md)。

## 许可证

Apache License 2.0，见 [LICENSE](LICENSE)。

## 支持

- **问题反馈**：[GitHub Issues](https://github.com/kart-io/goagent/issues)

## 致谢

GoAgent 受 [LangChain](https://github.com/langchain-ai/langchain)、[LangGraph](https://github.com/langchain-ai/langgraph) 与 [AutoGen](https://github.com/microsoft/autogen) 启发。

统一运行管理入口见 [management](management/README.md)，支持 Agent、Session、Task、Approval 与运行观测；数据库和 Harness 适配保留在扩展项目。
