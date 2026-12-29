# GoAgent 开发指南

## 环境

```bash
go version            # go.mod 最低 Go 1.27.0，开发工具链 Go 1.27.5
git clone https://github.com/kart-io/goagent.git && cd goagent
go mod download
go build ./...
```

`make lint` 需要 golangci-lint v2（`.golangci.yml` 为 `version: "2"`），`$(go env GOPATH)/bin` 下没有或版本不是 v2.15.0（与 CI 一致）时会自动安装并替换，可用 `GOLANGCI_LINT_VERSION` 指定其他版本；`make fmt` 只需要 Go 自带的 `gofmt`。

Makefile 从 `go.mod` 的 `toolchain` 声明选择开发工具链，并清除传给子命令的 `GOROOT`，避免 Homebrew 的 `go` 与旧 GVM 标准库混用。首次运行可能下载工具链；不改 shell 配置。直接运行 Go 命令时，若遇到 `compile: version ... does not match go tool version ...`，使用 `env -u GOROOT GOTOOLCHAIN=go1.27.5 go ...`，或修正自己的 Go 环境。可通过显式设置 `GOTOOLCHAIN` 验证其他受支持版本。

## 常用命令

| 命令 | 作用 |
|------|------|
| `make build` | 编译检查主模块全部库和示例包，不生成统一应用二进制 |
| `make build-all` | 关闭 CGO，检查 Linux amd64/arm64、Windows amd64、macOS amd64/arm64 的编译；不代表目标平台运行验证 |
| `make run` | 运行无需密钥的 `examples/execution-scope` 离线宿主示例 |
| `make run EXAMPLE=./examples/workflow` | 运行指定示例；需要模型的示例须另行配置密钥 |
| `make test` | `go test -p 1 -timeout 10m -count=1 -v -race ./...` |
| `make test-short` | 带 `-short` 的测试 |
| `make test-frameworkbench` | 使用只读依赖运行独立性能评测模块的竞态契约测试；不执行计时基准 |
| `make test-contracts` | 执行、模型流、持久恢复、审批、预算与工具的完整竞态契约测试 |
| `make compatibility` | 用当前源码验证相邻关联仓库；可设置 `COMPAT_ROOT` 与新的 `COMPAT_OUT` |
| `make test-docker` | 拉取 `alpine:3.21` 并运行 `harness/env` 的 `TestDockerExecutor`（需要本机 Docker；夜间流水线也会运行）。仓库没有 `integration` 构建标签的测试 |
| `make coverage` | 生成 `coverage/coverage.out`、执行覆盖率门禁并生成 `coverage/coverage.html` |
| `make bench` | `go test -bench=. -benchmem ./...` |
| `make fmt` | `gofmt -w .`，与 CI 的 `gofmt -l .` 同一标准 |
| `make fmt-check` | `gofmt -l .`，有未格式化文件即失败，不改文件 |
| `make check` | `fmt-check` + `vet` + `lint`，只读，任一失败即非零退出 |
| `make vet` / `make lint` | `go vet ./...` / `golangci-lint run ./...` |
| `bash scripts/verify_imports.sh` | 导入层级检查，见 [导入层级说明](../architecture/IMPORT_LAYERING.md) |
| `./scripts/check_coverage.sh` | 默认读取 `coverage/coverage.out`，可传入文件路径；按语句数检查整体、执行核心模块及关键文件，详见[测试规范](TESTING_BEST_PRACTICES.md) |
| `bash scripts/provider_regression.sh [REPORT.jsonl]` | 离线 Provider/Builder 契约与竞态回归，见 [持续回归](../guides/PROVIDER_REGRESSION_CN.md) |

CI（`.github/workflows/`）运行带 `-race` 的全量测试、导入检查与 golangci-lint；PR 流程另跑覆盖率门禁。发布由 CI 通过后的 `workflow_run` 触发，门禁与必选检查名见 [.github/workflows/README.md](../../.github/workflows/README.md) 的 “Release gating”。

公共契约改动还须执行 `make test-frameworkbench` 与 `make compatibility`。后者要求三个关联仓库位于同一个父目录，自动包含嵌套模块；使用临时 modfile，不修改关联仓库的 `go.mod`、`go.sum` 或 `go.work`。报告中必须核对 `core_directory` 指向本次源码，并逐项检查 `skipped_tests`：没有配置 Postgres 等测试服务时，编译和离线测试通过不能代替实库验收。报告目录必须新建，避免覆盖历史证据。

本仓库作为 Go 库交付，应用通过 `go get github.com/kart-io/goagent@<version>` 引入。旧 Makefile 中假设统一应用二进制的 `install`、`uninstall`、`docker-*`、`init` 目标已移除；`make version` 使用 `git describe --tags --always --dirty` 显示库版本。需要分发某个示例时，显式指定包与产物路径，例如 `go build -o /tmp/execution-scope ./examples/execution-scope`。

## 项目结构

包职责与依赖图见 [架构概述](../architecture/ARCHITECTURE.md)。Preset 与编码工具在 `github.com/kart-io/goagent-harness`，大部分业务示例在 `github.com/kart-io/goagent-examples`，不要在本仓库重新引入。

## 代码约定

- 注释、错误信息与文档使用简体中文，标识符用英文。
- 错误使用 `github.com/kart-io/goagent/errors`：

```go
import agentErrors "github.com/kart-io/goagent/errors"

func validate(input map[string]any) error {
	if input == nil {
		return agentErrors.New(agentErrors.KindInvalidInput, "input cannot be nil")
	}
	return nil
}

func wrap(err error) error {
	if err != nil {
		return agentErrors.Wrap(err, agentErrors.KindInternal, "failed to do something")
	}
	return nil
}

func isInput(err error) bool { return agentErrors.IsKind(err, agentErrors.KindInvalidInput) }
```

- 会调用宿主代码的同步入口用 `core.CallSafely` / `core.RecoverPanic` 把 panic 转为错误，见 [Panic 处理](PANIC_HANDLING.md)。
- 所有阻塞操作接受并遵守 `context.Context`；工具须遵守 `Invoke` 传入 ctx 的期限。
- 不做向后兼容层：删除的 API 直接删除，迁移写进 CHANGELOG。

## 扩展开发

### 新工具

实现 `interfaces.Tool`，或用 `tools.NewFunctionTool` / `NewTypedFunctionTool`。工具注册到 `tools.Registry`，经 `tools.NewDispatcher` 交给 Builder（`Spec.Dispatcher`）；Dispatcher 负责 Schema 校验、授权、管线与持久记录，工具本身不必处理这些。

```go
type WeatherArgs struct {
	City string `json:"city"`
}

type Weather struct {
	City  string  `json:"city"`
	TempC float64 `json:"temp_c"`
}

func weatherDispatcher() (*tools.Dispatcher, error) {
	weather := tools.NewTypedFunctionTool("get_weather", "查询城市天气",
		`{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}`,
		func(ctx context.Context, in WeatherArgs) (Weather, error) {
			return Weather{City: in.City, TempC: 21}, nil
		})
	reg := tools.NewRegistry()
	if err := reg.Register(weather); err != nil {
		return nil, err
	}
	return tools.NewDispatcher(reg, tools.DispatchConfig{ReturnArgumentErrors: true})
}
```

能力声明经 `interfaces.DescribedTool.Descriptor()` 返回 `interfaces.ToolMetadata`（并发、超时、意图版本、可中断等），基于 `tools.BaseTool` 的工具用 `WithMetadata`。行为接口：`interfaces.ValidatableTool`（自定义校验）、`tools.ReconcilableTool`（崩溃后查询效果是否已生效）、`tools.DurablePolicyProvider`（持久策略）。工具的契约见 [工具 API](../api/TOOL_API.md)。

### 新 LLM Provider

在 `llm/providers` 中实现 `llm.Client`（`CompleteStream` 与 `Provider`）；要用于原生工具循环还须实现 `llm.ToolStreamClient`（参考 `openai_stream.go`、`deepseek_stream.go`、`gemini_native.go`）。构造函数沿用 `NewXxxWithOptions(opts ...llm.ClientOption)`，配置与能力集放进包内的 `providerCore`（`llm/internal/common` 的 `BaseProvider` 与 `ProviderCapabilities` 以具名字段持有）。不要直接嵌入这两个内部类型，否则它们的方法会提升为稳定包的导出 API：

```go
// constants 指 github.com/kart-io/goagent/constants；正式接入时在该包维护提供商与环境变量。
const ProviderMy constants.Provider = "myprovider"

type MyClient struct {
	providerCore
}

func NewMyWithOptions(opts ...llm.ClientOption) (*MyClient, error) {
	base := common.NewBaseProvider(opts...)
	base.ApplyProviderDefaults(ProviderMy, "https://api.example.com/v1", "my-model", "MY_BASE_URL", "MY_MODEL")
	if err := base.EnsureAPIKey("MY_API_KEY", ProviderMy); err != nil {
		return nil, err
	}
	return &MyClient{providerCore: providerCore{
		base: base,
		caps: common.NewProviderCapabilities(llm.CapabilityCompletion, llm.CapabilityChat),
	}}, nil
}

func (c *MyClient) CompleteStream(ctx context.Context, req *llm.CompletionRequest) (<-chan *llm.StreamChunk, error) {
	// 用标准库 net/http 或自定义客户端发请求，模型、温度等取 c.base.GetModel(req.Model)、c.base.ResolveTemperature(req)
	// 只有同步接口时，把完整结果作为一个终止块返回。
	content := "..."
	out := make(chan *llm.StreamChunk, 1)
	out <- &llm.StreamChunk{Delta: content, Content: content, FinishReason: "stop", Done: true}
	close(out)
	return out, nil
}

func (c *MyClient) Provider() constants.Provider { return ProviderMy }
```

调用方用 `llm.Complete(ctx, client, req)` / `llm.Chat(ctx, client, messages)` 获取完整响应。

能力声明与契约测试见 [Provider 能力](../guides/PROVIDER_CAPABILITIES.md) 和 `llm/providers/capability_contract_test.go`。

### 新 Agent 中间件

实现 `core/middleware.Middleware`（`Name`/`OnBefore`/`OnAfter`/`OnError`），通常嵌入 `BaseMiddleware` 只覆盖需要的方法，再列入 `Spec.Middleware`：

```go
type TenantMiddleware struct {
	*middleware.BaseMiddleware
	tenant string
}

func NewTenantMiddleware(tenant string) *TenantMiddleware {
	return &TenantMiddleware{BaseMiddleware: middleware.NewBaseMiddleware("tenant"), tenant: tenant}
}

func (m *TenantMiddleware) OnBefore(ctx context.Context, req *middleware.MiddlewareRequest) (*middleware.MiddlewareRequest, error) {
	req.Metadata["tenant"] = m.tenant
	return req, nil
}

func useMiddleware(ctx context.Context, client llm.Client) (*builder.ConfigurableAgent, error) {
	return builder.Build(ctx, builder.Spec{
		Loop:       builder.LoopConfig{MaxIterations: 10},
		Client:     client,
		Middleware: []middleware.Middleware{NewTenantMiddleware("acme")},
	})
}
```

这里的 `middleware` 是 `github.com/kart-io/goagent/core/middleware`。改变模型请求、历史或工具调用的行为优先用循环钩子（`Spec.Hooks` 的 `PreStep`、`RequestHooks`、`RequestErrorHooks`、`ResponseHooks`、`TurnStopping`）或 `tools.Pipeline`，它们的持久与恢复语义见 [扩展契约](../guides/EXTENSION_CONTRACT_CN.md)。

## 调试

- `Spec.Identity.Verbose: true` 打开 Builder 的详细输出。
- 用 `core/observe.WithObserver` 接收 agent/model/tool 事件；`devtools.NewRecorder` 记录事件，`devtools.WriteReport` 生成图报告。
- 持久运行可用 `durable.InspectOperation`、`durable.DiagnoseOperations`、`Runner.Diagnose` / `DurableGraph.Diagnose` 只读诊断；会话日志可用 `testing/replay` 回放。

## 提交

- 提交信息使用约定式格式（`feat`、`fix`、`docs`、`refactor`、`test`、`chore` 等），正文用中文说明原因。
- 提交前运行 `make fmt`、`make check`（含 vet 与 lint）、`bash scripts/verify_imports.sh`、`make test`；破坏性变更在 CHANGELOG 中写明迁移方式。

## 相关文档

- [测试最佳实践](TESTING_BEST_PRACTICES.md)
- [Panic 处理指南](PANIC_HANDLING.md)
- [架构概述](../architecture/ARCHITECTURE.md)
- [API 参考](../api/CORE_API.md)
