# testing 测试工具库

本模块是 goagent 框架的测试支持库，提供 Mock 实现、测试工具和断言辅助函数，简化单元测试和集成测试编写。

## 目录

- [架构设计](#架构设计)
- [Mock 实现](#mock-实现)
- [断言与辅助](#断言与辅助)
- [使用方法](#使用方法)
- [API 参考](#api-参考)
- [代码结构](#代码结构)

## 架构设计

### 模块结构

```mermaid
graph TB
    subgraph "Mock 层"
        MockTool[MockTool<br/>工具 Mock]
        MockLLM[MockLLMClient<br/>LLM Mock]
        MockStore[MockStore<br/>存储 Mock]
    end

    subgraph "被测组件"
        Agent[Agent]
        Tools[Tools]
        Memory[Memory]
    end

    MockTool --> Agent
    MockLLM --> Agent
    MockStore --> Memory
    style MockLLM fill:#e8f5e9
```

### 测试流程

```mermaid
sequenceDiagram
    participant Test as 测试代码
    participant Mock as Mock 组件
    participant SUT as 被测系统

    Test->>Mock: 创建并配置响应/行为
    Test->>SUT: 执行测试
    SUT->>Mock: 调用依赖
    Mock-->>SUT: 返回 Mock 响应
    SUT-->>Test: 返回结果

    Test->>Mock: 验证调用
    Test->>Test: Assert 断言
```

## Mock 实现

### 1. MockTool 工具 Mock

实现 `interfaces.Tool`（`ArgsSchema` 返回 `{"type": "object"}`），可直接注册给 Builder 或 Dispatcher。

**核心功能**：

| 方法 | 说明 |
|------|------|
| `NewMockTool(name, desc)` | 创建 Mock 工具 |
| `SetInvokeFunc(fn)` | 设置自定义执行函数 |
| `SetError(should, msg)` | 配置错误返回 |
| `GetInvokeCount()` | 获取调用次数 |
| `GetLastInput()` | 获取最后输入 |
| `Reset()` | 重置状态，恢复默认执行函数 |

### 2. MockLLMClient LLM Mock

实现 `llm.ToolStreamClient`，可直接传给 Builder；`Complete` 是脚本化响应的来源，`CompleteStream` / `CompleteToolsStream` 把它的结果作为一个增量块返回，终止块保留结束原因、模型与用量明细，不发起工具调用；需要完整响应时用 `llm.Complete` 收集流。

**核心功能**：

| 方法 | 说明 |
|------|------|
| `NewMockLLMClient()` | 创建 Mock LLM |
| `SetResponses(responses...)` | 设置预定义响应序列 |
| `SetError(should, msg)` | 配置错误返回 |
| `SetFunctionCallMode(enabled)` | 启用函数调用模式 |
| `SetFunctionResponse(name, resp)` | 设置函数响应；函数调用模式下附在调用该函数的回复里（只会调用 `calculator` 与 `search`） |
| `GetRequestHistory()` | 获取请求历史的深拷贝 |
| `Reset()` | 重置状态 |

### 3. MockStreamingLLMClient 流式 Mock

**核心功能**：

| 方法 | 说明 |
|------|------|
| `NewMockStreamingLLMClient()` | 创建流式 Mock |
| `SetStreamChunks(chunks...)` | 设置流式分块 |
| `CompleteStream(ctx, req)` | 依次返回各分块增量，最后是终止块 |

### 4. MockStore 存储 Mock

**实现接口**：`store.Store`、`store.MetadataWriter`。数据存放在 `store/memory` 中，快照、命名空间、元数据过滤、not_found 错误与已取消写入的行为和真实存储一致。

**核心功能**：

| 方法 | 说明 |
|------|------|
| `Put/Get/Delete` | 基础存储操作 |
| `List(namespace)` | 列出键 |
| `PutWithMetadata(namespace, key, value, metadata)` | 写入并合并元数据 |
| `Search(namespace, filter)` | 按元数据过滤；保留键 `prefix`（键前缀）与 `limit`（条数上限）不参与元数据匹配 |
| `Clear(namespace)` | 清空命名空间 |
| `Size/Namespaces` | 统计信息 |
| `SetError(should, msg)` | 配置错误 |
| `GetStats()` | 获取统计 |

### 5. MockToolRegistry 工具注册表 Mock

**核心功能**：

| 方法 | 说明 |
|------|------|
| `Register(tool)` | 注册工具 |
| `Get(name)` | 获取工具 |
| `List()` | 列出所有工具 |
| `Clear()` | 清空注册表 |

### 6. MockToolExecutor 工具执行器 Mock

**核心功能**：

| 方法 | 说明 |
|------|------|
| `ExecuteParallel(ctx, tools, inputs)` | 并行执行 |
| `SetExecuteFunc(fn)` | 设置自定义执行函数 |
| `SetParallelResults(results...)` | 设置并行结果 |
| `SetError(should, msg)` | 配置错误返回 |
| `GetExecuteCalls()` | 获取执行次数 |
| `Reset()` | 重置状态，清除自定义执行函数 |

## 断言与辅助

断言使用 testify 的 `require`/`assert`；等待异步结果用 `require.Eventually` 或通道加超时，不用固定 `time.Sleep`；context 用 `t.Context()`，测试结束时自动取消。

## 使用方法

### 基础测试设置

```go
func TestMyAgent(t *testing.T) {
    // 创建测试上下文
    ctx := t.Context()
    mockLLM := mocks.NewMockLLMClient()

    // 配置 Mock LLM 响应
    mockLLM.SetResponses(
        llm.CompletionResponse{
            Content:    "这是 Mock 响应",
            Model:      "mock-model",
            TokensUsed: 10,
        },
    )

    // 添加 Mock 工具
    calcTool := mocks.NewMockTool("calculator", "计算器工具")
    calcTool.SetInvokeFunc(func(ctx context.Context, input *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
        return &interfaces.ToolOutput{
            Result:  "42",
            Success: true,
        }, nil
    })

    // 执行测试...
}
```

### Mock LLM 多轮对话

```go
func TestMultiTurnConversation(t *testing.T) {
    ctx := t.Context()
    mockLLM := mocks.NewMockLLMClient()

    // 设置多轮响应序列
    mockLLM.SetResponses(
        llm.CompletionResponse{Content: "第一轮响应"},
        llm.CompletionResponse{Content: "第二轮响应"},
        llm.CompletionResponse{Content: "Final Answer: 42"},
    )

    // 执行 Agent...

    // 验证请求历史
    history := mockLLM.GetRequestHistory()
    require.Equal(t, 3, len(history), "应该有 3 轮对话")
}
```

### Mock 函数调用

```go
func TestFunctionCalling(t *testing.T) {
    ctx := t.Context()
    mockLLM := mocks.NewMockLLMClient()

    // 启用函数调用模式
    mockLLM.SetFunctionCallMode(true)

    // 设置函数响应
    mockLLM.SetFunctionResponse("calculator", map[string]interface{}{
        "result": 42,
    })

    // 当消息包含 "calculate" 时，自动返回函数调用文本，并附上 {"result":42}
}
```

### 流式响应测试

```go
func TestStreamingResponse(t *testing.T) {
    streamClient := mocks.NewMockStreamingLLMClient()

    // 设置流式分块
    streamClient.SetStreamChunks(
        "这是",
        "流式",
        "响应",
    )

    // 获取流
    ch, err := streamClient.CompleteStream(ctx, req)
    require.NoError(t, err)

    // 消费流
    var content strings.Builder
    for chunk := range ch {
        content.WriteString(chunk.Delta)
    }

    require.Equal(t, "这是流式响应", content.String())
}
```

### Mock 存储测试

```go
func TestStoreOperations(t *testing.T) {
    store := mocks.NewMockStore()

    ctx := context.Background()
    namespace := []string{"test", "namespace"}

    // 存储
    err := store.Put(ctx, namespace, "key1", "value1")
    require.NoError(t, err)

    // 获取
    item, err := store.Get(ctx, namespace, "key1")
    require.NoError(t, err)
    require.Equal(t, "value1", item.Value)

    // 搜索
    results, err := store.Search(ctx, namespace, map[string]interface{}{
        "prefix": "key",
    })
    require.NoError(t, err)
    require.Equal(t, 1, len(results))

    // 统计
    putCount, getCount := store.GetStats()
    require.Equal(t, 1, putCount)
    require.Equal(t, 1, getCount)
}
```

### 错误注入测试

```go
func TestErrorHandling(t *testing.T) {
    ctx := t.Context()
    mockLLM := mocks.NewMockLLMClient()

    // 配置 LLM 返回错误
    mockLLM.SetError(true, "API 调用失败")

    // 执行并验证错误处理
    _, err := agent.AsRunnable().Invoke(ctx, input)
    require.Error(t, err)
    require.Contains(t, err.Error(), "API 调用失败")

    // 重置错误状态
    mockLLM.Reset()
}
```

### 异步条件等待

```go
func TestAsyncOperation(t *testing.T) {
    var completed atomic.Bool
    go func() {
        time.Sleep(100 * time.Millisecond)
        completed.Store(true)
    }()

    // 等待条件成立
    require.Eventually(t, completed.Load, time.Second, 10*time.Millisecond, "操作应该在 1 秒内完成")
}
```

### 并行测试

```go
func TestParallel(t *testing.T) {
    for _, name := range []string{"case1", "case2", "case3"} {
        t.Run(name, func(t *testing.T) {
            t.Parallel()
            // 测试用例
        })
    }
}
```

## API 参考

### mocks 包

```go
// 工具 Mock
NewMockTool(name, description string) *MockTool
NewMockToolRegistry() *MockToolRegistry
NewMockToolExecutor() *MockToolExecutor

// LLM Mock
NewMockLLMClient() *MockLLMClient
NewMockStreamingLLMClient() *MockStreamingLLMClient

// 脚本化 LLM：按顺序消费规则，规则用完或断言不成立时返回错误
NewScriptedClient(rules ...ScriptedRule) *ScriptedClient
TextReply(name, text string) ScriptedRule
ToolCallReply(name string, calls ...llm.ToolCall) ScriptedRule
ToolCall(id, tool, arguments string) llm.ToolCall
RequestContains(parts ...string) func(*llm.CompletionRequest) bool

// 存储 Mock
NewMockStore() *MockStore
```

## 代码结构

```text
testing/
├── agenttest/             # 一等测试 Harness（execution.Scope、可控时钟、事件与错误报告断言）
│   ├── clock.go
│   └── harness.go
├── mocks/
│   ├── mock_tools.go      # 工具相关 Mock
│   │   ├── MockTool
│   │   ├── MockToolRegistry
│   │   └── MockToolExecutor
│   ├── mock_llm.go        # LLM Mock
│   │   ├── MockLLMClient
│   │   └── MockStreamingLLMClient
│   ├── scripted_client.go # 按规则逐条回复的模型 Mock，可发起工具调用
│   │   └── ScriptedClient
│   └── mock_store.go      # 存储 Mock
│       └── MockStore
├── panictest/             # 在子进程中运行可能使进程退出的测试
└── replay/                # 会话日志回放
```

## 最佳实践

### 1. 验证 Mock 调用

```go
// 验证调用次数
count := mockTool.GetInvokeCount()
require.Equal(t, 3, count, "工具应该被调用 3 次")

// 验证调用参数
lastInput := mockTool.GetLastInput()
require.Equal(t, "expected_arg", lastInput.Args["arg1"])
```

### 2. 测试后重置

```go
// 重置以复用 Mock
mockLLM.Reset()
mockTool.Reset()
mockStore.SetError(false, "")
```

### 3. 使用 t.Context 与 t.Cleanup

```go
ctx := t.Context() // 测试结束时自动取消
t.Cleanup(func() {
    // 清理资源
})
```

## 一等 Agent 测试 Harness（testing/agenttest）

`testing/agenttest` 为 Agent 与工作流测试提供与生产等价的隔离执行环境：内置 `execution.Scope` 装配、可控时钟（`Clock` / `Travel` / `Freeze`）、内存会话存储、可选 `t.TempDir()` 持久日志、观测事件录制与错误报告捕获，并通过 `t.Cleanup` 自动清理。

```go
h := agenttest.New(t,
    agenttest.WithSessionID("s"),
    agenttest.WithDurable(),
    agenttest.WithBudget(budget.Config{MaxModelRequests: 4}),
)
spec := h.ConfigureSpec(builder.Spec{
    Loop:   builder.LoopConfig{MaxIterations: 10},
    Client: model,
    Tools:  tools,
}, "assistant") // 写入会话 ID、Agent ID 与 Harness 的会话存储
agent, err := builder.Build(h.Context(), spec)
require.NoError(t, err)

_, err = agent.AsRunnable().Invoke(h.Context(), "hello")
require.NoError(t, err)
h.AssertNothingReported()
h.AssertEventType("agent_end")
```

常用选项与断言方法：`WithRunID`、`WithSessionID`、`WithTimeout`、`WithBudget`、`WithDurable`、`WithPrincipal`；`Context()`、`Scope()`、`Clock()`、`Budget()`、`SessionStore()`、`Journal()`；`Events()`、`AssertEvent`、`AssertEventType`、`AssertNoEventType`；`Reported()`、`AssertNothingReported`、`AssertReported`。

## 回放会话日志（testing/replay）

把 [`core/session`](../core/session/README.md) 中记录的持久运行转为回归测试（cut-point replay）。重放一轮时，模型回合、工具调用、循环扩展点等持久操作按边界逐个决定：返回记录的结果，或用当前代码实跑。实跑结果与记录不同（分歧）之后的边界一律实跑，因为它们的输入已经改变。重放只读原日志，写入留在内存中。

```go
rp := &replay.Replayer{Source: store, SessionID: "s", Live: replay.Kind("tool")} // 工具用新代码实跑，其余回放
turns, _ := rp.Turns(ctx)                                                         // 日志中已结束的持久运行
ctx, log, report, _ := rp.Prepare(ctx, turns[0])
agent, _ := builder.Build(ctx, builder.Spec{
    Loop:   builder.LoopConfig{MaxIterations: 10},
    Client: model,
    Tools:  tools,
    Identity: builder.IdentityConfig{
        SessionID:    "s",
        DurableScope: scope,
    },
    Context: builder.ContextConfig{
        SessionLog: log,
    },
}) // 与记录时相同的会话 ID 与 DurableScope
out, _ := agent.AsRunnable().Invoke(ctx, builder.UserInput{Text: turns[0].Input, Images: turns[0].Images})
if res, ok := report.Diverged(); ok {
    t.Errorf("%s 的结果变了：记录 %s，现在 %s", res.ID, res.Recorded, res.Value)
}
```

- `Cut`：选中的第一个边界及其之后全部实跑，如 `replay.ModelTurn(1)` 用新模型或新提示词重跑第二次请求之后的部分。
- `Live`：选中的边界单独实跑，结果与记录一致时之后继续回放，如 `replay.Kind("tool")` 检查改过的工具是否仍给出相同结果。实跑先失败、重试后与记录一致的，也恢复回放。
- 记录为失败的操作回放时返回记录的失败，不按 `RetryFailed` 再次执行；实跑时以相同分类失败与记录一致，不算分歧。操作声明了 `Reconcile` 时，核对函数仍会在回放中调用。
- `Prepare` 返回的 `log` 是该轮开始前的会话副本，历史与记录时相同；重放产生的对话也记在其中，可与原日志比较。
- 改动影响到被回放的边界的输入时（如改了提示词而没有从那里切开），durable 报告 `operation intent or attempt policy changed`；顺序执行时 `report.Results()` 的最后一项就是出错的边界（同一回合并行的工具调用除外），应从那里切开。

## 子进程 panic 测试（testing/panictest）

`panictest.Run(t, fn)` 在子进程中重新执行当前顶层测试并运行 `fn`，父进程断言子进程正常退出且没有未恢复的 panic，用于回归时可能让进程崩溃的场景。`CombinedOutput(cmd, timeout)` 与 `ChildTimeout(t, limit)` 用于自行管理带时限的子进程。

```go
func TestNoCrash(t *testing.T) {
    panictest.Run(t, func(t *testing.T) {
        // 触发可能 panic 的代码；子进程崩溃时父测试失败
        _, err := core.CallSafely(context.Background(), "demo", "run", func() error { panic("boom") })
        if err == nil {
            t.Fatal("panic 未被恢复")
        }
    })
}
```

## 扩展阅读

- [core](../core/) - 核心执行引擎
- [llm](../llm/) - LLM 集成
- [interfaces](../interfaces/) - 接口定义
- [store](../store/) - 存储系统
