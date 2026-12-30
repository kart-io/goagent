# API 稳定性政策

[English](API_STABILITY.md) | [中文](API_STABILITY_CN.md)

GoAgent 正在走向 v1.0。本文说明哪些包有兼容承诺、v1.0 前后如何处理破坏性变更，以及如何强制执行。

## 稳定包

[`scripts/stable-packages.txt`](../scripts/stable-packages.txt) 所列的包为**稳定包**，以该文件为唯一来源。概括来说覆盖执行主路径：

- `builder`、`builder/contextpolicy`
- `core` 及其执行子包（`durable`、`budget`、`session`、`observe`、`logging`、`middleware`、`state`、`usage`）
- `workflow`
- `llm`、`llm/providers`
- `tools` 及其治理子包（`policy`、`spill`、`toolargs`、`middleware`）
- `interfaces`、`errors`、`execution`、`mcp/remote`、`constants`

清单按导入路径精确匹配，子包只有自己被列出时才算稳定。

## 实验性包

其余公开包均为**实验性**，包括 `memory`、`management`、`multiagent`、`a2a`、`harness/env`、`cache`、`codec`、`store`、`skills`、`plugin`、`revision`、`observability`、`utils`、`testing`、`core/flow`、`core/durable/migrate`（一次性迁移工具）以及 `tools/` 下的内置工具实现（`compute`、`http`、`search`、`shell`、`skill`）。

其中 `memory` 与 `management` 作为主仓孵化中的大型实验性模块，在 v1.0 周期明确保持实验性（不纳入 v1 兼容承诺），待 API 收敛后再决定升稳或独立分仓。

实验性包可在任意次版本中变化，破坏性变更仍须在 [CHANGELOG.md](../CHANGELOG.md) 中写明迁移步骤。

## 稳定包的规则

**v1.0 之前（Clean Break）**

1. 删除或不兼容修改一步到位：同一提交更新仓库内全部调用方、测试与文档。不加 `// Deprecated:` 标记、包装或别名，也没有缓冲期。
2. PR 加 `breaking-change` 标签，CHANGELOG 写“破坏性变更（稳定包 X）”，含迁移步骤与原因。带标签而未新增以“破坏性变更”或 `Breaking change` 开头的标题时 CI 失败。
3. 稳定包被删除的导出名登记到 `scripts/apicheck/retired_api.go`，防止回流。

**v1.0 起**

1. v1 内稳定包的导出 API 不得删除或改签名。确需破坏时发布新主版本（`/v2`），v1 内不使用 `Deprecated` 标记。
2. 新导出符号进入稳定包前须通过[v1 后新增导出符号](#v1-后新增导出符号)的检查。

**始终适用**

- 给导出接口新增方法会破坏实现方，按同样规则处理。
- 提高 `go.mod` 的最低 Go 版本只在次版本中进行，并写入 CHANGELOG。
- 未导出代码、`internal/` 包、示例与测试不在承诺范围内。

## 传递暴露

稳定包的导出 API 有时会用到实验包的类型，例如 `codec/json.RawMessage`（`builder.ContextConfig.LongTermMemory` 已通过稳定接口 `interfaces.LongTermMemory` 解耦）。调用方经稳定包依赖到的部分同样受稳定承诺约束，分三种模式：

| 模式 | 适用 | 冻结内容 |
|---|---|---|
| `full` | 调用方实现或赋值的接口、函数类型，以及调用方构造的具名类型 | 底层类型与方法集 |
| `identity` | 原样透传的不透明句柄，如 `internal/execscope.DispatchedToken` | 只保证类型名与所在包不变，方法集随实验包演进 |
| `alias` | 类型别名，如 `codec/json.RawMessage` | 别名指向，永不改变 |

所有此类暴露都登记在 [`scripts/api-exposure.txt`](../scripts/api-exposure.txt)。新增暴露未登记、或已登记条目不再被暴露，检查都会失败。

## 第三方类型暴露

部分稳定签名直接使用第三方模块的类型。这些类型原样保留，不做 goagent 包装，调用方可直接传入。goagent 跟随上游主版本：下表依赖的 major 升级视同 goagent 的 major 决策。`scripts/exposurecheck` 与 `scripts/api-exposure.txt` 只覆盖 goagent 自身模块内的类型，因此本表是第三方暴露的登记处。

| 包 | 符号 | 第三方类型 | 模块（go.mod） |
|---|---|---|---|
| `mcp/remote` | `Connect`、`ConnectWithOptions`、`Tools`、`PrincipalFromMeta`、`ExtractTraceContext`、`InputHandler`、`InputRequiredError.Continue` | `mcp.Transport`、`*mcp.ClientSession`、`*mcp.ClientOptions`、`mcp.Meta`、`mcp.InputResponseMap` | `github.com/modelcontextprotocol/go-sdk` v1.8.0 |
| `execution` | `Config.Tracer`、`Scope.Tracer` | `trace.Tracer` | `go.opentelemetry.io/otel/trace` v1.47.0 |
| `core/observe` | `WithTracer`、`TracerFromContext` | `trace.Tracer` | `go.opentelemetry.io/otel/trace` v1.47.0 |

稳定签名新增第三方类型，或所列类型的模块变化时，须在同一 PR 更新本表。

## v1 后新增导出符号

新导出符号默认放入实验性包，只有存在下游使用方或本仓库生产使用方时才进入稳定包。给稳定接口加方法属于破坏性变更，因此只有一个实现方的接口，须在冻结前确认方法集。

## 强制执行

`scripts/check_api_compat.sh` 用 Go 团队的 [`apidiff`](https://pkg.go.dev/golang.org/x/exp/cmd/apidiff) 比较工作区与指定版本（默认最近发布 tag）的导出 API，稳定包出现不兼容变更即失败。每个 PR 都会运行，与目标分支比较，只检查该 PR 引入的变更；PR 带 `breaking-change` 标签时只报告不失败。任一版本清单列出的包都按稳定包检查，从 `stable-packages.txt` 删行本身也报为不兼容。

```bash
bash scripts/check_api_compat.sh            # 与最近的 tag 比较
bash scripts/check_api_compat.sh v0.55.0    # 与指定版本比较
```

`apidiff` 逐包比较，看不到稳定签名所引用的实验接口新增方法、实验函数类型改签名、别名改指向，以及标准库类型之间的互换。因此同一脚本还会运行 `scripts/exposurecheck`，按上述模式比较两个版本，把这些变化报为不兼容。

## v1.0 路线

同时满足以下条件时发布 v1.0：

- [x] 连续两个次版本对稳定包没有不兼容变更（`v0.70.0` → `v0.71.0` → `v0.72.0` 已通过 `scripts/check_api_compat.sh` 校验）。
- [x] 稳定包的包注释与导出标识符有英文 godoc。
- [x] 面向用户的指南有英文版。
- [x] 稳定包覆盖率持续满足 `scripts/check_coverage.sh` 的门槛。
- [x] 第三方类型暴露已登记（见上表）。
- [x] `interfaces.VectorStore` 的 godoc 已列出其实现（两个，均在 goagent-contrib）；`interfaces.LongTermMemory` 已收敛为核心召回/轮次契约并拆出可选接口 `interfaces.MemoryCacheErasure` 与 `interfaces.RewindableMemory`，且由第二个最小实现验证。注：稳定包内不设符号级实验豁免，稳定包内接口的方法集变更统一按上述破坏性变更流程处理。
- [x] [v1.0 收缩方案](design/V1_API_CONTRACTION_PLAN.md)中的稳定包清单变化已落地（`llm/common` 移入 `llm/internal/common`，`core/durable/migrate` 降为实验性；共 24 个稳定包）。
