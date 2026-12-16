# 架构总览

本文给出 GoAgent 的全貌，并把演进计划的目标分层对应到现有代码。包级细节见[架构概述](ARCHITECTURE.md)与[组件关系图](COMPONENT_DIAGRAM.md)，审计结论见 [current-state.md](current-state.md)。

## 两条轴

- **认知能力**：感知、记忆、推理、行动、反思。描述 Agent 会做什么。
- **执行拓扑**：顺序、分支、并行、循环，以及单 Agent、委派、主管。描述执行怎么推进。

两条轴可以自由组合，不建立固定对应。例如反思可以是一次输出校验，也可以是一张循环图。协作是跨 Agent 的组织方式，治理横跨两条轴。设计理由见[能力模型与执行拓扑分离](CAPABILITY_TOPOLOGY_SEPARATION.md)。

## 目标分层与现有代码

计划中的分层是逻辑分层。它描述职责，不等于目录，也不等于 [8 层导入规则](IMPORT_LAYERING.md)。

```mermaid
flowchart TD
    H["Harness<br/>goagent-harness、builder 钩子、contextpolicy、skills"]
    C["Cognitive<br/>builder 循环、memory"]
    O["Orchestration<br/>workflow、goagent-harness/planning"]
    M["Multi-Agent<br/>multiagent、a2a、goagent-harness/background"]
    R["Runtime<br/>core/durable、core/session、execution、management"]
    I["Infrastructure<br/>llm、mcp、store、goagent-contrib"]
    G["Governance<br/>tools.Dispatcher、tools/policy、core/budget、core/observe"]
    H --> C --> O --> M --> R --> I
    G -.-> H
    G -.-> C
    G -.-> O
    G -.-> M
    G -.-> R
```

实线表示逻辑上的上下层，不是导入方向；实际依赖见 [dependency-graph.md](dependency-graph.md)。

## 一次请求怎么走

1. 宿主用 `builder.Build` 声明 Agent，并提供存储、预算和权限范围。
2. Agent 进入循环：准备上下文，过滤本轮可用工具，请求模型。
3. 模型请求的工具交给 `tools.Dispatcher`，依次经过校验、授权、钩子、审批和执行。
4. 绑定了 durable journal 时，模型回答和工具结果写入日志；崩溃后从日志继续，已完成的操作不会重复执行。
5. 多步骤任务由 `workflow.Graph` 或 harness 的 planning 推进，每一步可以是一个 Agent。`workflow.PlanExecutor` 也能做这件事，但已决定移除，见 [ADR 0001](adr/0001-agent-architecture-evolution.md) 的裁决 2D。

第 3 步只对注册到 Dispatcher 的工具成立，例外见 [current-state.md](current-state.md#裸工具)。
