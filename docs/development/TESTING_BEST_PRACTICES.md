# GoAgent 测试最佳实践

## 覆盖率与门禁

- `make coverage` 和 CI 执行相同门禁，门槛以 [`scripts/coverage-gates.txt`](../../scripts/coverage-gates.txt) 为唯一来源：整体（排除示例）一条，`scripts/stable-packages.txt` 中每个稳定包各一条（缺条目即失败），另有部分实验包与关键文件。包门槛针对精确包路径，不混入子包；全部按语句数加权，缺失数据会失败。已有 profile 时用 `make coverage-check PROFILE=文件` 只跑门禁。门槛随覆盖率提升上调；下调须在 PR 中说明理由。
- 新行为必须带测试，覆盖正常流程、边界与错误恢复；修 bug 先写能复现的测试。
- 默认测试不访问外部服务；真实模型测试见 [Provider 持续回归](../guides/PROVIDER_REGRESSION_CN.md)。

## 运行

```bash
make test                                   # go test -p 1 -timeout 10m -count=1 -v -race ./...
make test-short                             # -short
make test-docker                            # 需要 Docker，运行 harness/env 的 TestDockerExecutor
go test -race -run TestName ./builder/      # 单个包或用例
make coverage                               # 生成 coverage/coverage.out，执行门禁并生成 HTML
go test -p 1 -timeout 10m -count=1 -race -coverprofile=coverage.out ./... && bash scripts/check_coverage.sh coverage.out
bash scripts/provider_regression.sh         # 离线 Provider/Builder 契约与竞态回归
```

Makefile 默认逐包执行，每包超时 10 分钟；包内的 goroutine、性质测试和 `-race` 检查仍然运行，不跳过磁盘与跨进程用例。FileStore 的大量同步写入和资源预算测试会争用磁盘，完整验收时只运行一套测试。可用 `make test TEST_PARALLELISM=4 TEST_TIMEOUT=15m` 调整机器资源与包超时；`-timeout` 是每个测试包的上限，不是整个命令的总时长。

## 测试工具

| 位置 | 内容 |
|------|------|
| `testing/mocks` | `MockLLMClient`（实现 `llm.Client` 的离线客户端，`SetResponses`、`SetError`、`GetRequestHistory`）、`ScriptedClient`（按规则顺序回复文本或工具调用的 `llm.ToolStreamClient`）、`MockStreamingLLMClient`、`MockStore`、`MockTool` 等 |
| `testing/agenttest` | `Harness` 一次装配执行作用域、会话日志、预算与持久日志，供端到端 Agent 测试使用 |
| `testing/replay` | 把会话日志中的持久运行转为回归测试，按边界选择回放或实跑 |
| `testing/panictest` | 在子进程中运行可能让进程退出的测试 |
| `core/durable/storetest`、`core/session/sessiontest` | `durable.Store` / `session.Store` 实现的一致性测试，自定义存储后端须通过 |

## 原生工具循环的测试模型

Builder 的原生工具循环要求 `llm.ToolStreamClient`。用一个按顺序回放预设回合的模型即可离线测试工具调用、事件与持久恢复（`builder/tool_events_test.go` 中的 `nativeEventModel` 是同样的做法）：

```go
// scriptedModel 按顺序回放预设的回合，每次 CompleteToolsStream 消费一回合。
type scriptedModel struct {
	*mocks.MockLLMClient
	mu       sync.Mutex
	turns    [][]*llm.StreamChunk
	requests []*llm.CompletionRequest
}

func newScriptedModel(turns ...[]*llm.StreamChunk) *scriptedModel {
	return &scriptedModel{MockLLMClient: mocks.NewMockLLMClient(), turns: turns}
}

func (m *scriptedModel) CompleteToolsStream(ctx context.Context, req *llm.CompletionRequest, _ []interfaces.Tool) (<-chan *llm.StreamChunk, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.requests) >= len(m.turns) {
		return nil, errors.New("多余的模型请求")
	}
	m.requests = append(m.requests, req)
	turn := m.turns[len(m.requests)-1]
	ch := make(chan *llm.StreamChunk, len(turn))
	for _, c := range turn {
		ch <- c
	}
	close(ch)
	return ch, nil
}

func toolCallTurn(id, name, args string) []*llm.StreamChunk {
	call := llm.ToolCall{ID: id, Type: "function"}
	call.Function.Name, call.Function.Arguments = name, args
	return []*llm.StreamChunk{{Done: true, FinishReason: "tool_calls", ToolCalls: []llm.ToolCall{call}}}
}

func answerTurn(text string) []*llm.StreamChunk {
	return []*llm.StreamChunk{{Delta: text, Content: text}, {Done: true, FinishReason: "stop", Content: text}}
}

func newAgent(t *testing.T, model *scriptedModel, calls *atomic.Int32) *builder.ConfigurableAgent {
	t.Helper()
	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(tools.NewFunctionTool("lookup", "查询",
		`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`,
		func(ctx context.Context, args map[string]any) (any, error) {
			calls.Add(1)
			return "shipped", nil
		})))
	d, err := tools.NewDispatcher(reg, tools.DispatchConfig{})
	require.NoError(t, err)
	agent, err := builder.Build(context.Background(), builder.Spec{
		Loop:       builder.LoopConfig{MaxIterations: 10},
		Client:     model,
		Dispatcher: d,
		Identity:   builder.IdentityConfig{DurableScope: "test"},
	})
	require.NoError(t, err)
	return agent
}
```

### 事件顺序

```go
func TestToolEvents(t *testing.T) {
	var calls atomic.Int32
	model := newScriptedModel(toolCallTurn("c1", "lookup", `{"id":"A-1"}`), answerTurn("已发货"))
	agent := newAgent(t, model, &calls)

	events, err := agent.ExecuteStream(context.Background(), "A-1 到哪了")
	require.NoError(t, err)
	var steps []string
	for e := range events {
		require.NoError(t, e.Error)
		if e.Type == "step" {
			steps = append(steps, e.Step)
		}
	}
	require.Equal(t, []string{"model_start", "tool_start", "tool_end", "model_start"}, steps)
	require.Len(t, model.requests, 2)
}
```

### 持久恢复与回放

```go
func TestDurableRunReplays(t *testing.T) {
	store := session.NewMemoryStore()
	ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "run-1"), session.DurableStore(store, "s1"))
	var calls atomic.Int32

	first := newScriptedModel(toolCallTurn("c1", "lookup", `{"id":"A-1"}`), answerTurn("已发货"))
	out, err := newAgent(t, first, &calls).AsRunnable().Invoke(ctx, "A-1 到哪了")
	require.NoError(t, err)
	require.Equal(t, "已发货", out.Result)

	// 同一执行键重新执行：模型回合与工具调用全部回放，模型与工具都不再被调用。
	replay := newScriptedModel()
	out, err = newAgent(t, replay, &calls).AsRunnable().Invoke(ctx, "A-1 到哪了")
	require.NoError(t, err)
	require.Equal(t, "已发货", out.Result)
	require.Empty(t, replay.requests)
	require.Equal(t, int32(1), calls.Load())
}
```

以上三段代码在本仓库当前 API 下编译并通过。崩溃恢复类测试的常见做法：在工具或模型中途取消 ctx，再用新建的 Agent 与存储实例以同一执行键恢复，断言副作用与预算不重复（参考 `builder/durable_entry_test.go`、`execution/integration_test.go`）。

## 约定

- 表驱动测试 + `t.Run` 子测试；断言用 `testify` 的 `require`（失败即停）与 `assert`。
- 修改进程级全局状态后用 `t.Cleanup` 恢复；panic 观察用 `core.WithPanicHook` 挂在测试自己的 ctx 上，不需要全局状态。
- 等待异步结果用通道或 `require.Eventually` 加超时，不用固定 `time.Sleep`。
- 只验证取消、截止时间或恢复协议时，优先在 `testing/synctest.Test` 中使用现有 `session.DurableStore(session.NewMemoryStore(), id)`；虚拟时间推进前要确认目标操作已启动，等待同时检查调用提前结束。泡内的 `time.Sleep` 用于推进虚拟时间，不等待真实磁盘或网络。磁盘原子提交与进程恢复继续由 FileStore/后端一致性测试覆盖。
- 并发相关改动必须在 `-race` 下通过；取消与超时路径要单独覆盖。
- goroutine 泄漏用 `go.uber.org/goleak` 检测：`workflow`、`core/durable`、`management`、`builder`、`tools` 在各自的 `goleak_test.go` 里用 `goleak.VerifyTestMain`，包内测试全部结束后不允许残留 goroutine。测试里创建的带后台协程的资源（如 `cache.NewSimpleCache`）要在 `t.Cleanup` 中关闭（`builder` 用 `testSimpleCache`）；确属包外原因的残留用 `goleak.IgnoreAnyFunction` 单独忽略并写明理由；测试不要访问外网，用 `httptest` 本地桩服务。新增会起后台协程的包建议照此加 `goleak_test.go`。
- 自定义 `durable.Store` / `session.Store` 后端在自己的测试中调用 `storetest.Run` / `sessiontest.Run`。
- 真实模型或外部服务的测试用环境变量控制（如 `GOAGENT_ENV_DOCKER_IMAGE`），缺少条件时 `t.Skip`；仓库没有 `integration` 构建标签。夜间流水线用 `gotestsum --rerun-fails` 重跑失败用例并在摘要与 `rerun-report.txt` 中列出，被重跑才通过的用例按 flaky 处理，不视为稳定。

## 相关文档

- [开发指南](DEVELOPMENT_GUIDE.md)
- [Panic 处理指南](PANIC_HANDLING.md)
- [架构概述](../architecture/ARCHITECTURE.md)

测试依赖默认配置时，使用 `t.Setenv` 隔离相应环境变量；配置透传测试则显式设置变量。Unix 测试须同时兼容 Linux 和 macOS，不假定系统提供 `setsid` 等外部工具。覆盖率检查器的输入与失败语义回归运行 `go test ./scripts/coveragecheck`。
