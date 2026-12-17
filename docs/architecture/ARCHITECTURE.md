# GoAgent 架构概述

## 定位

GoAgent（`github.com/kart-io/goagent`）是 Go 的 Agent 执行内核：Builder 装配的原生工具循环、统一的工具执行路径（`tools.Dispatcher`）、可恢复的持久执行（`core/durable`）、追加写会话日志（`core/session`）、根预算（`core/budget`）、可选观察（`core/observe`）和类型化图编排（`workflow`）。宿主装配入口是顶层 `execution`。

不在本仓库的内容：

- Preset 与编码工具（原 `harness/preset`、`tools/coding`）在独立仓库 `github.com/kart-io/goagent-harness`，它依赖 GoAgent，见 [Harness 迁移指南](../guides/HARNESS_MIGRATION_CN.md)。
- 大部分可运行的业务示例在 `github.com/kart-io/goagent-examples`；本仓库 `examples/` 只保留少量示例。

## 技术栈

- 最低 Go 1.27.0，开发工具链 Go 1.27.5（以 `go.mod` 声明为准）
- 模型：`github.com/sashabaranov/go-openai`（OpenAI 兼容协议）、`google.golang.org/genai`（Gemini）、`github.com/anthropics/anthropic-sdk-go/v2`（Anthropic）；Ollama、Kimi、SiliconFlow 是 OpenAI 兼容预设，见 `llm/providers`
- MCP：官方 `github.com/modelcontextprotocol/go-sdk`
- 观测：OpenTelemetry（trace/metric/OTLP gRPC 导出）、Prometheus client
- 日志：标准库 `log/slog`，经 `core/logging.Logger` 接口注入
- 数据格式：统一经 `codec/json`（基于标准库 `encoding/json/v2`）与 `codec/yaml`（基于 `go.yaml.in/yaml/v3` 并经 JSON 转换），格式运行时才确定时用 `codec`；`time.Duration` 为整数纳秒，配置文件经 `json.Strict` 还接受 `30s`，保留数字原文用 `json.UseNumber` 与 `json.Number`，JSON 原文用 `json.RawMessage`；除 `codec` 及其子包外不直接导入 JSON/YAML 库

## 包依赖

下图由 `go list -f '{{.ImportPath}} {{.Imports}}' ./...` 整理（不含 `examples/`、`cmd/`、测试；省略基础包 `constants`、`errors`、`interfaces`）。箭头表示“导入”。

```mermaid
graph TD
    execution --> builder
    execution --> tools
    execution --> budget[core/budget]
    execution --> durable[core/durable]
    execution --> observe[core/observe]
    execution --> session[core/session]
    execution --> llm

    builder --> contextpolicy[builder/contextpolicy]
    builder --> core
    builder --> session
    builder --> budget
    builder --> durable
    builder --> observe
    builder --> coremw[core/middleware]
    builder --> state[core/state]
    builder --> llm
    builder --> tools
    builder --> workflow

    contextpolicy --> durable
    contextpolicy --> llm
    contextpolicy --> tools
    contextpolicy --> state

    tools --> core
    tools --> budget
    tools --> durable
    tools --> observe
    tools --> state
    tools --> taskspace[core/taskspace]

    memory --> durable
    memory --> session
    memory --> llm
    memory --> budget

    management --> execution
    management --> session
    management --> budget
    management --> observe
    management --> revision
    management --> builder
    management --> tools
    management --> workflow
    management --> llm

    workflow --> core
    workflow --> durable
    workflow --> observe
    workflow --> state
    workflow --> budget

    multiagent --> workflow
    multiagent --> builder
    multiagent --> tools
    multiagent --> core
    multiagent --> state

    coremw --> state
    taskspace --> durable

    session --> durable
    session --> llm
    budget --> durable
    observe --> durable

    providers[llm/providers] --> llm
    providers --> common[llm/internal/common]
    mcpremote[mcp/remote] --> tools
    mcpremote --> durable
    a2aremote[a2a/remote] --> tools
    observability --> observe
    devtools --> workflow
    devtools --> observe
    replay[testing/replay] --> session
    spill[tools/spill] --> tools
    spill --> env[harness/env]
    tooltask[tools/taskspace] --> taskspace
    tooltask --> tools
    toolmw[tools/middleware] --> cache
```

该图由 `go list` 在基线 `2e565b2c` 得到，仅列非测试代码的直接依赖，节点按 `scripts/apicheck` 的分层前缀合并，完整清单见 [依赖图](dependency-graph.md)。`builder` 不依赖 `memory`，`core` 根包不依赖 `core/state`（唯一来源是 `core/middleware`），`execution` 不导入根 `core`。

### 计划状态与任务工作区的边界

两处都叫“计划”，职责不同，不合并：

| | `core/state` 的 `PlanWorkspace` / `PlanStep` | `core/taskspace` 的 `ClassPlan` |
|---|---|---|
| 内容 | 带依赖的类型化步骤 DAG，含账本不变量（已完成或待评审的步骤不能被重规划重置或移除） | 模型或宿主写入的自由文本条目，如 `plan/todos`、`plan/approved` |
| 所有者 | `workflow.PlanExecutor`（`builder/plan_step.go` 适配） | 宿主持有的 `durable.Store` 命名空间，按任务划分 |
| 持久化 | 有持久日志时随 `planState` 快照落盘；步骤执行是持久操作 | 条目本身即存储，`Space.Release` 释放 |
| 读者 | 执行器按依赖调度 | 模型通过 `tools/taskspace` 读写，审批文本由 System 键保护 |

`core/taskspace` 与 `PlanWorkspace` 之间没有导入关系，也不共享状态。让执行器消费 taskspace 里的待办会引入第二份真相，因此 `planning.Plan` 不进 Space，见 [任务工作区设计](../design/TASK_WORKSPACE.md)。

`scripts/apicheck` 强制执行的导入边界见 [导入层级说明](IMPORT_LAYERING.md)。

## 包职责

| 包 | 职责 |
|----|------|
| `constants` | 共享协议值、字段、状态、默认参数及 Provider 类型的唯一公开入口；只依赖标准库，不保留旧包转发 |
| `interfaces` | 共享接口：`Tool`、`ToolInput/ToolOutput`、`DocumentRetriever` 等 |
| `errors` | 统一错误码、不可变固定哨兵、文案、上下文字段及业务错误构造函数（含 panic 错误） |
| `core` | `Runnable[I,O]`、`StreamRunnable`、`RunnableFunc`、ctx 上的 panic 钩子（`WithPanicHook`） |
| `core/state` | 共享状态类型与 `PlanWorkspace` / `PlanStep`（由 `workflow` 的计划执行器使用） |
| `core/taskspace`、`tools/taskspace` | 按任务隔离的工作区（plan、notes 等分类），由宿主的 `durable.Store` 承载，`tools/taskspace` 提供模型侧工具 |
| `core/durable` | 显式、带版本的持久操作：`Do`、`Runner`、`Store`（`FileStore`）、等待与审批 |
| `core/session` | 追加写会话事件日志：`Store`（`MemoryStore`/`FileStore`）、`DeriveMessages`、`DurableStore` |
| `core/budget` | 根执行的模型请求、预留 Token、工具次数与期限预算，`New` 与 `NewDurable` |
| `core/observe` | 只读执行事件与 OTel 上下文传递，`Observer`、`AsyncObserver`、`NewLogObserver`、`AddLogObserver` |
| `core/logging` | 第 0 层结构化日志接口 `logging.Logger`（与 `*slog.Logger` / `*slogx.Logger` 直接兼容）、`Default`、`OrDefault`、`Discard` |
| `core/middleware` | Agent 级请求/响应中间件链（`Middleware`、`MiddlewareChain`） |
| `core/flow` | 实验性的同步只读增量管道 |
| `builder` | `Build(ctx, Spec)` / `ConfigurableAgent`：原生工具循环、循环钩子、会话日志、持久回合、`Handle` |
| `plugin` | Agent 能力包：Host 启停、共享资源、Compose 合成 builder.Spec |
| `builder/contextpolicy` | 超长工具结果卸载（`Offload`）与证据存储（`ResultStore`） |
| `tools` | `Registry`、`Dispatcher`、`Pipeline`（Pre/审批/Guard/Around/Post）、`FunctionTool`、`NewRunnableTool` |
| `tools/compute`、`tools/http`、`tools/search`、`tools/shell` | 内置工具 |
| `tools/middleware` | 工具级中间件（日志、缓存、限流） |
| `tools/policy`、`tools/spill` | 按工具名/命令前缀的权限规则；超长结果落盘与 `read_spill` |
| `llm`、`llm/providers` | 模型客户端接口与能力接口（`Client`、`ToolStreamClient` 等）、各提供方实现；`llm/internal/common` 是仅供 `llm/...` 使用的内部共享实现 |
| `workflow` | 类型化有界控制流图 `Graph[T]`，`Compile` / `CompileDurable` |
| `multiagent` | 多 Agent 预置模式与隔离契约：`Sequential`、`Loop`、`RouterSupervisor` 构造器，`ParallelStep`、`AddStep`、`GuardRoute`，结构化交接（`HandoffPacket` / `RouteHandoff`）、子代理隔离与 `HandoffTools`，以及独立对抗评审 `AdversarialReview` |
| `execution` | 宿主装配：`Scope` 组合 RunID、会话、日志、预算、期限与观察者 |
| `management`（含 `httpapi`、`mcpserver`、`a2a`、`protocol`） | 可嵌入宿主的管理服务：Agent 注册与配置发布、Session/Fork、Task、审批与运行观测，及 HTTP/MCP/A2A 接入 |
| `a2a/remote` | 远程 A2A Agent 客户端适配 |
| `memory`、`store`、`cache` | 长期记忆、时序图谱与派生级联；键值存储（`store/memory`）、通用缓存 |
| `mcp/remote` | 基于官方 SDK 的 MCP 客户端适配 |
| `revision`、`management/adapters` | 宿主层不可变配置与工件归档、精确程序加载；management 的 Version、Session、Task 固定归档身份，不向执行内核引入版本发布逻辑 |
| `skills`、`tools/skill` | 与内核无关的本地技能目录、格式解析和受限资源读取；可选 `load_skill` 工具。Harness 保留来源配置、授权、提示词与 Manifest 装配 |
| `observability` | OTel 遥测提供者、指标与跨服务追踪 |
| `codec` | 统一的数据格式编解码入口，与 Kubernetes 一样一种格式一个子包：`codec/json`（`Marshal`、`Unmarshal`、`Encode`、`Strict` 等）、`codec/yaml`（经 JSON 转换，结构体只需 json 标签）；`codec` 提供按名称或扩展名选择的 `Codec` 接口、`ReadFile` 读取配置文件、`Convert` 按 json 标签转换通用值；其余代码不直接使用 JSON/YAML/TOML/XML 库与 mapstructure |
| `utils`（含 `utils/httpclient`） | 第 1 层通用辅助包：`utils/httpclient` 封装带连接池缓存、幂等重试与 URL/Header 脱敏（经 `slog.Default()`）的 HTTP 客户端 |
| `internal`（`execscope`、`processgroup`、`snapshot`） | 仅模块内部使用的第 1 层基础设施：低层只读运行视图与确定性时钟（`execscope`）、Unix 进程组隔离清理（`processgroup`）、状态快照辅助（`snapshot`） |
| `harness/env` | 文件系统与命令执行的环境接口（本地、Docker、只读、检查点包装）。`LocalExecutor` / `DockerExecutor` 被 goagent-harness 与 goagent-contrib 使用，`tools/spill` 依赖 `LocalFS`；导入 `internal/processgroup` |
| `devtools` | 观察事件记录与图报告 |
| `evaluation/...` | 离线评测：`agentbench`、`executionbench` |
| `testing/...` | `mocks`、`replay`（会话日志回放回归）、`panictest` |

## 核心概念

### Agent 与 Runnable

`builder.Build(ctx, builder.Spec{...})` 一次性校验声明式配置，得到 `*ConfigurableAgent`。推荐入口 `agent.AsRunnable()` 返回 `*core.StreamRunnable[any, *builder.AgentOutput]`，`Invoke` 与 `Stream` 共享 `ExecuteStream` 同一执行源。完整契约见 [执行契约](../guides/EXECUTION_CONTRACT.md) 与 [扩展契约](../guides/EXTENSION_CONTRACT_CN.md)。

客户端实现 `llm.ToolStreamClient` 且配置了工具时，走原生工具循环：每轮一次 `CompleteToolsStream`，模型返回工具调用则执行并追加 `tool` 消息，返回文本则结束；`Spec.Loop.MaxIterations` 限制模型请求次数。

### 工具执行

工具实现 `interfaces.Tool`（`Name`/`Description`/`ArgsSchema`/`Invoke`）。注册到 `tools.Registry` 后由 `tools.NewDispatcher` 快照，`Dispatcher` 交给 `Spec.Dispatcher`，Builder 与 `workflow` 节点共用这一条路径：Schema 校验 → `Authorization` 授权 → `Pipeline` 准入 → 执行（`durable.Do` 记录）→ `OnResult`。持久运行要求每个工具都支持持久调用（如 `Dispatcher.Tools()`）。

### 持久执行与会话日志

宿主在 ctx 上绑定执行键与日志：`durable.WithJournal(durable.WithExecutionKey(ctx, key), store)`，并用 `Spec.Identity.DurableScope` 给 Agent 稳定作用域。模型回合（`model/turn/N`）、工具调用（`tool/<CallID>`）和循环扩展点（`loop/pre/N`、`loop/stopping/N` 等）各为一条持久操作，相同执行键重新执行时回放已完成的操作。`session.DurableStore` 让这些快照与对话写进同一份会话日志，`Spec.Context.SessionLog` 从日志推导历史。见 [core/session](../../core/session/README.md)。

### 预算、观察与宿主装配

`core/budget.Controller` 在根执行上限制模型请求与期限，经 ctx 传递；绑定日志时须用 `NewDurable`。`core/observe.Observer` 只读接收 agent/model/tool 事件。`execution.NewScope` → `Scope.Bind` → `execution.ConfigureSpec` 把这些身份与资源一次装配进 `Spec`，见 [宿主接入](../guides/HOST_INTEGRATION.md)。

### 编排

`workflow.NewGraph[T]` 用 `AddNode`/`AddRunnable`/`AddEdge`/`AddBranch`/`AddParallel` 定义有界图，`Compile` 得到 `*core.StreamRunnable[T, T]`，`CompileDurable` 得到可暂停、审批与恢复的 `DurableGraph`。见 [原生编排](../guides/NATIVE_ORCHESTRATION.md)。

## 示例

以下代码以本仓库当前 API 编译通过：注册工具、经 Dispatcher 交给 Builder，并以持久模式运行。

```go
func run(ctx context.Context, client llm.Client, store session.Store, sessionID, runKey string) (*builder.AgentOutput, error) {
	reg := tools.NewRegistry()
	if err := reg.Register(tools.NewFunctionTool("lookup_order", "按订单号查询订单",
		`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`,
		func(ctx context.Context, args map[string]any) (any, error) {
			return map[string]any{"id": args["id"], "status": "shipped"}, nil
		})); err != nil {
		return nil, err
	}
	dispatcher, err := tools.NewDispatcher(reg, tools.DispatchConfig{ReturnArgumentErrors: true})
	if err != nil {
		return nil, err
	}
	// 持久运行：模型回合与工具调用记入会话日志，同一 runKey 重新执行时回放已完成的操作。
	ctx = durable.WithJournal(durable.WithExecutionKey(ctx, runKey), session.DurableStore(store, sessionID))
	agent, err := builder.Build(ctx, builder.Spec{
		Client:       client,
		SystemPrompt: "你是订单助手",
		Dispatcher:   dispatcher,
		Identity:     builder.IdentityConfig{SessionID: sessionID, DurableScope: "order-assistant"},
		Loop:         builder.LoopConfig{MaxIterations: 5},
		Context:      builder.ContextConfig{SessionLog: store},
	})
	if err != nil {
		return nil, err
	}
	return agent.AsRunnable().Invoke(ctx, "订单 A-1 到哪了？")
}
```

`client` 须实现 `llm.ToolStreamClient`；`llm/providers` 中 `OpenAIProvider`、`DeepSeekProvider`、`GeminiProvider`、`AnthropicProvider` 实现了它。

## 相关文档

- [导入层级说明](IMPORT_LAYERING.md)
- [能力模型与执行拓扑分离架构设计](CAPABILITY_TOPOLOGY_SEPARATION.md)
- [组件关系图](COMPONENT_DIAGRAM.md)
- [设计概述](../design/DESIGN_OVERVIEW.md)
- [快速入门](../guides/QUICKSTART.md)
- [LLM 提供商指南](../guides/LLM_PROVIDERS.md)
- [测试最佳实践](../development/TESTING_BEST_PRACTICES.md)
