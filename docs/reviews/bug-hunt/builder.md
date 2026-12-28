# builder Bug 审核

- 范围：`builder/*.go`（不含 `contextpolicy` 子目录），非测试文件 34/34，共 6877 行
- 审核时 HEAD：`80583171`
- 复现方式：`go test -overlay=<json> -run '^TestHunt' -v ./builder/`；完整草稿见文末附录

## 结论

P0 0、P1 0、P2 2、P3 5，全部已复现（builder-02 的崩溃变体与 builder-07 的端到端后果为读码确认）。

最重要的两条：

1. builder-01：并发工具批次进入等待时，`error` 事件把已成功的工具报成等待的工具。
2. builder-02：轮次已写 `turn/end` 而登记长期记忆任务失败，之后不会补登，该轮永远不被抽取。

未发现缓存键跨租户/跨会话串用、协程泄漏或重放重复执行副作用。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `agent_usage.go` | 151 | 是 | 未发现 |
| `builder.go` | 273 | 是 | builder-05 |
| `capabilities.go` | 18 | 是 | 未发现 |
| `config_options.go` | 298 | 是 | 未发现 |
| `config_snapshot.go` | 22 | 是 | builder-06 |
| `configurable_agent.go` | 285 | 是 | 未发现 |
| `doc.go` | 3 | 是 | 未发现 |
| `durable_turn.go` | 333 | 是 | builder-07 |
| `errors.go` | 14 | 是 | 未发现 |
| `events.go` | 252 | 是 | builder-01、builder-03 |
| `execution_gate.go` | 82 | 是 | 未发现 |
| `handle.go` | 567 | 是 | 未发现 |
| `hooks.go` | 276 | 是 | 未发现 |
| `image_resolver.go` | 257 | 是 | 未发现 |
| `logging.go` | 12 | 是 | 未发现 |
| `long_term_memory.go` | 79 | 是 | builder-02 |
| `loop_exhausted.go` | 111 | 是 | 未发现 |
| `loop_hooks.go` | 670 | 是 | 未发现 |
| `memory_recall.go` | 160 | 是 | 未发现 |
| `model_budget.go` | 49 | 是 | 未发现 |
| `model_cache.go` | 393 | 是 | builder-06 |
| `model_cache_key.go` | 187 | 是 | 未发现 |
| `model_call.go` | 453 | 是 | builder-07（比对处） |
| `offload.go` | 66 | 是 | builder-04、builder-05 |
| `output_validation.go` | 39 | 是 | 未发现 |
| `panic.go` | 15 | 是 | 未发现 |
| `request_manifest.go` | 74 | 是 | 未发现 |
| `retrieval.go` | 194 | 是 | 未发现 |
| `runnable.go` | 75 | 是 | 未发现 |
| `session_log.go` | 427 | 是 | builder-02 |
| `spec.go` | 180 | 是 | 未发现 |
| `tool_events.go` | 747 | 是 | builder-01、builder-04 |
| `user_input.go` | 31 | 是 | 未发现 |
| `waiting.go` | 84 | 是 | builder-01（触发条件） |

## 发现

### builder-01 并发批次等待时 error 事件指向已成功的工具

- 严重度：P2；证据级别：已复现
- 位置：`builder/tool_events.go:280-282`、`builder/events.go:157-163`
- 触发条件：`Loop.ParallelToolCalls >= 2`，同轮调用全部可并发，靠前的调用成功、靠后的调用进入持久等待。读码可知以下组合同样触发：前面是等待、后面是真正失败；前面成功、后面有两个以上 `ErrOperationAttention`。
- 预期：`events.go:23-25` 的 `AgentEvent` 契约写明 error 事件的 `Tool` 是失败工具的名字；`events.go:117` 的注释假设“最早未结束的即失败的那个”。
- 实际：`parallelFailure` 返回非 nil 时整批提前返回，已成功的调用也没有 `tool_end`，`running[0]` 就是第一个调用。按 `Tool` 展示“谁在等审批”的宿主会指错工具；顺序执行时结果正确。
- 复现：`TestHuntWaitEventTool`，`lookup` 成功、`approve` 经 `durable.Await` 等待。

```text
--- PASS: TestHuntWaitEventTool/顺序    tool_start lookup, tool_end lookup, tool_start approve, error tool="approve"
--- FAIL: TestHuntWaitEventTool/并发    tool_start lookup, tool_start approve, error tool="lookup"
    error=agent is waiting for host continuation: 1 pending wait(s)
    expected: "approve"
    actual  : "lookup"
```

- 修复方向：提前返回前确定出错/等待的调用下标，让 error 事件使用它；不要靠 `running` 的顺序推断。是否为已成功的调用补发 `tool_end` 需一并决定（恢复后会重放并再次发出）。

### builder-02 长期记忆任务登记失败或中途崩溃后不补登

- 严重度：P2；证据级别：登记失败已复现；进程崩溃为已确认（读码）
- 位置：`builder/session_log.go:406-413`（正常结束）、`237-245`（中止轮次）；登记回调 `builder/long_term_memory.go:65-77`
- 触发条件：配置 `Context.SessionLog` 与 `Context.LongTermMemory`，非持久运行。`turn/end` 追加成功后，`EnqueueTurn` 返回错误（如任务库短暂不可用），或进程在两步之间退出。
- 预期：`memory/README.md:139`“轮次结束（含中止）后 Builder 登记任务”。
- 实际：两处都先写 `turn/end` 再登记。下一轮只处理没有 `turn/end` 的未结束轮次，已结束但未登记的轮次不再被看到。登记失败时调用方收到错误，但回答已写入日志；重新调用会开新轮次，任务键不同，补不回原轮次。崩溃时没有任何提示。
- 复现：`TestHuntEnqueueLost`，首次登记失败，第二轮正常。

```text
第一轮 err=会话日志: 登记长期记忆任务: 任务库暂时不可用
已登记任务=[{Key:s/6 Session:s From:6 To:9 Aborted:false ...}]
should have 2 item(s), but has 1
```

- 修复方向：开始新轮次时对账最近已结束的轮次并按原 `Job.Key` 重登（该键的重复登记本来就幂等），或在日志中记录“已登记”标记后据此补登。注意完成记录过保留期后重登会重抽。

### builder-03 收到 done 后立即再次执行可能得到 KindConflict

- 严重度：P3；证据级别：已复现（竞态，非每次发生）
- 位置：`builder/events.go:103-104,167`
- 触发条件：调用方在 `done` 事件处停止读取，随即在同一实例上再次执行。
- 预期：`done` 表示一次 `ExecuteStream` 调用已完成（`docs/guides/AGENT_COMPOSITION.md:74`），此后实例应可用；`events.go:152` 的注释也考虑了调用方收到终态即返回的用法。
- 实际：执行权在 `done` 投递之后才由 `defer release()` 释放，窗口内返回“Agent 实例正在执行中”。
- 复现：`TestHuntDoneThenExecute`，300 次中 4 次冲突（`Should be zero, but was 4`）。读到通道关闭再执行不受影响：`release` 先于 `close(events)` 运行。
- 修复方向：投递终态事件前释放执行权，或在文档中写明须读到通道关闭。

### builder-04 Offload 临时作用域清理失败会丢弃已完成的回答

- 严重度：P3；证据级别：已复现
- 位置：`builder/tool_events.go:372-378`、`builder/offload.go:42-51`
- 触发条件：非持久运行、配置 `Context.Offloads`、宿主未提供结果作用域，且 `ResultStore.Release` 返回错误。
- 预期：清理失败不改变已完成的结果，或至少与会话日志一致。文档（`docs/guides/CONTEXT_POLICY_CN.md:44`）只说执行结束时释放，没有声明失败会使运行失败。
- 实际：`response` 被置为 nil 并返回清理错误，而会话日志已写成功的 `turn/end`。调用方按错误重试会重复执行工具副作用。
- 复现：`TestHuntOffloadReleaseSession`

```text
assistant/message {"message":{"role":"assistant","content":"答案"}}
turn/end {"answer":"答案","usage":{...}}
out=<nil> err=清理失败
```

- 修复方向：运行成功时保留 `response`，清理错误改走日志或观测。

### builder-05 工具为带类型的 nil 时 Build 崩溃而不是返回配置错误

- 严重度：P3；证据级别：已复现
- 位置：`builder/builder.go:193`；`builder/offload.go:31` 同样写法（读码）
- 触发条件：`Spec.Tools` 含带类型的 nil 指针，且设置了 `Loop.ReturnDirectTools`（或 `Context.Offloads`）。
- 预期：返回“第 0 个工具不能为 nil”；不设 `ReturnDirectTools` 时确实如此。
- 实际：校验错误只被收集，后续仍以 `tool != nil` 判断后调用 `tool.Name()`，空指针崩溃。
- 复现：`TestHuntTypedNil`

```text
无 ReturnDirect: 第 0 个工具不能为 nil
Panic value: runtime error: invalid memory address or nil pointer dereference
  tools.(*BaseTool).Name  tools/tool.go:49
  builder.(*specBuilder).build  builder/builder.go:193
```

- 修复方向：工具集校验失败时跳过依赖工具名的后续校验，或复用同一个 nil 判断。

### builder-06 Build 后修改 ModelCache 会影响已有 Agent

- 严重度：P3；证据级别：已复现（`ModelCache`）；`TurnMigration` 同为未复制的指针，仅读码
- 位置：`builder/config_snapshot.go:6-22`、`builder/model_cache.go:199-209`
- 触发条件：宿主复用同一个 `*ModelCache`，在构建第一个 Agent 后改字段再构建第二个。
- 预期：`builder/README_CN.md:59`“后续修改 `Spec` 的字段……不会追溯修改已有 Agent”；列出的按引用共享对象不含缓存配置，同为指针的 `Reasoning` 已复制。
- 实际：每次运行从共享指针读取配置，已有 Agent 改用新的 `Scope`，且不再经过 `Validate`。`Scope` 是隔离身份，改错会让第一个 Agent 使用另一个身份；与运行并发修改还构成数据竞争（未用 `-race` 验证）。
- 复现：`TestHuntCacheConfigMutable`，构建后把 `mc.Scope` 改为租户乙，已有 Agent 的调用记录为 `[]string{"租户乙"}`。
- 查重：合并审计第 573 行报过同文件漏克隆 `TrustedSources`，已修；本条是未覆盖的另外两个字段。
- 修复方向：`snapshotAgentConfig` 浅拷贝 `ModelCache` 与 `TurnMigration`，并克隆后者的切片。

### builder-07 轮次迁移指纹遗漏 TemperatureSet

- 严重度：P3；证据级别：指纹相同已复现；被错误接受为已确认（读码）
- 位置：`builder/durable_turn.go:128-134`、`builder/model_call.go:340-362`
- 触发条件：持久运行配置了 `TurnMigration`，只开 `AllowPromptWording` 或 `AllowToolDescription`；新旧版本之间温度在“未设置”与“显式 0”之间切换。
- 预期：`durable_turn.go:50-52` 规定 Temperature 变化须 `AllowThresholdRelaxation` 才接受；`llm/temperature.go:35-45` 的序列化区分这两种状态。
- 实际：阈值哈希只含数值 `Temperature`，两者相同，于是旧轮次被当作无阈值变化而重放。
- 复现：`TestHuntTemperatureFingerprint`，两个 `ThresholdHash` 均为 `5a691c98a7f2…`。
- 修复方向：阈值结构加入 `TemperatureSet`。改动会改变已存指纹，需兼容旧记录。

## 存疑

无。

## 已排除

- 图片不可用的占位回答进入模型缓存：`ErrImageUnavailable` 的契约是“该引用永远解析不了”（`docs/guides/BUILDER_API_REFERENCE_CN.md:164`），暂时性错误会使请求失败，不写缓存。
- 缓存键跨租户、跨会话或跨授权：键含隔离身份、会话 ID、请求、工具定义、记忆版本与图片策略身份；显式零温由 `MarshalJSON` 区分并有测试。未声明 `CacheIdentity` 的客户端退回 provider+model，是 godoc 声明的行为。
- 记忆删除与缓存写入竞态：写入前后都复查版本。
- 输出验收晚于会话日志写入：`docs/guides/EXECUTION_CONTRACT.md:192` 声明已发生的效果不回滚。
- 失败的工具没有 `tool_end`：`events.go:23-25,116` 已声明。
- 工具直接返回或 PreStep 终止时不处理剩余 Steer，最后一轮 Redirect 的文本不再送出：`docs/guides/AGENT_COMPOSITION.md:49,51` 声明为剩余或丢失的情形。
- `Handle.Wait` 在运行成功但等待 ctx 已取消时同时返回输出与错误：输出未丢，未找到相反契约。
- `Handle` 无锁领取 Followup 与置完成之间丢输入：`handle.go:406-413` 会复查。
- `readToolTurn` 提前返回使流协程泄漏：`requestTurn` 随后取消 ctx；前提是提供方遵守 ctx。
- `AsRunnable` 提前返回泄漏事件协程：会取消并排空通道。
- Followup 与日志历史重复：`events.go:200` 起的 `runEvents` 用日志历史覆盖。
- `ToolOverrides` 共享：`spec.go:163` 已克隆。
- 并发读取 `GetMetrics`：状态指针构建后不再替换。
- PreStep 日志丢失消息 `Kind`：单独保存并还原。

## 移交

无。

## 附录：复现代码

作为 `builder/zz_hunt_test.go` 覆盖进包内，依赖包内已有测试辅助函数。

```go
package builder

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder/contextpolicy"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/testing/mocks"
	"github.com/kart-io/goagent/tools"
)

type resumableBase struct{ *tools.BaseTool }

func (c resumableBase) Descriptor() interfaces.ToolMetadata {
	meta := c.BaseTool.Descriptor()
	meta.ConcurrentSafe, meta.Interruptible, meta.IntentVersion = true, true, "v1"
	return meta
}

func huntTools(t *testing.T) []interfaces.Tool {
	t.Helper()
	const schema = `{"type":"object"}`
	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(concurrentBase{tools.NewBaseTool("lookup", "查询订单", schema, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		return &interfaces.ToolOutput{Success: true, Result: "订单已签收"}, nil
	})}))
	require.NoError(t, reg.Register(resumableBase{tools.NewBaseTool("approve", "等待人工审批", schema, func(ctx context.Context, _ *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		ok, err := durable.Await[bool](ctx, "manager", "退款 88 元", nil)
		if err != nil {
			return nil, err
		}
		return &interfaces.ToolOutput{Success: true, Result: ok}, nil
	})}))
	o := tools.MetadataOverride{ReadOnly: true, Danger: interfaces.DangerLow, ConcurrentSafe: true}
	d, err := tools.NewDispatcher(reg, tools.DispatchConfig{MaxConcurrency: 4, MetadataOverrides: map[string]tools.MetadataOverride{"lookup": o, "approve": func() tools.MetadataOverride { r := o; r.ReadOnly = false; return r }()}})
	require.NoError(t, err)
	return d.Tools()
}

func TestHuntWaitEventTool(t *testing.T) {
	for _, limit := range []int{1, 4} {
		t.Run(map[int]string{1: "顺序", 4: "并发"}[limit], func(t *testing.T) {
			store, err := durable.NewFileStore(t.TempDir())
			require.NoError(t, err)
			model := nativeModel(toolCalls(nativeCall("c1", "lookup", "{}"), nativeCall("c2", "approve", "{}")))
			a, err := Build(context.Background(), Spec{Client: model, Tools: huntTools(t), Identity: IdentityConfig{DurableScope: "support"}, Loop: LoopConfig{ParallelToolCalls: limit, MaxIterations: 3}})
			require.NoError(t, err)
			ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "ticket-1"), store)
			events, err := a.ExecuteStream(ctx, "给订单退款")
			require.NoError(t, err)
			var last AgentEvent
			for e := range events {
				if e.Step != "" {
					t.Logf("%s %s", e.Step, e.Tool)
				} else {
					t.Logf("%s tool=%q", e.Type, e.Tool)
				}
				last = e
			}
			t.Logf("error=%v", last.Error)
			require.ErrorIs(t, last.Error, ErrAgentWaiting)
			require.Equal(t, "approve", last.Tool)
		})
	}
}

type flakyLTM struct {
	*minimalLTM
	fail bool
}

func (m *flakyLTM) EnqueueTurn(ctx context.Context, job interfaces.MemoryTurnJob) error {
	if m.fail {
		m.fail = false
		return errors.New("任务库暂时不可用")
	}
	return m.minimalLTM.EnqueueTurn(ctx, job)
}

func TestHuntEnqueueLost(t *testing.T) {
	ltm := &flakyLTM{minimalLTM: newMinimalLTM("tenant-1", "alice"), fail: true}
	a, err := Build(context.Background(), Spec{Client: mocks.NewScriptedClient(mocks.TextReply("记住", "好的，已记住"), mocks.TextReply("你好", "你好")), Identity: IdentityConfig{SessionID: "s"}, Context: ContextConfig{SessionLog: session.NewMemoryStore(), LongTermMemory: ltm}})
	require.NoError(t, err)
	_, err = a.AsRunnable().Invoke(context.Background(), "记住：我对花生过敏")
	t.Logf("第一轮 err=%v", err)
	_, err = a.AsRunnable().Invoke(context.Background(), "你好")
	require.NoError(t, err)
	t.Logf("已登记任务=%+v", ltm.enqueued)
	require.Len(t, ltm.enqueued, 2)
}


func TestHuntDoneThenExecute(t *testing.T) {
	conflicts := 0
	for range 300 {
		a, err := Build(context.Background(), Spec{Client: mocks.NewScriptedClient(mocks.TextReply("你好", "你好"), mocks.TextReply("再见", "再见"))})
		require.NoError(t, err)
		events, err := a.ExecuteStream(context.Background(), "你好")
		require.NoError(t, err)
		for e := range events {
			if e.Type == "done" {
				break
			}
		}
		next, err := a.ExecuteStream(context.Background(), "再见")
		if err != nil {
			conflicts++
			continue
		}
		for range next {
		}
	}
	require.Zero(t, conflicts)
}

type badRelease struct{ contextpolicy.ResultStore }

func (badRelease) Release(context.Context, string) error { return errors.New("清理失败") }

func TestHuntOffloadRelease(t *testing.T) {
	offload := newOffload(t, contextpolicy.OffloadConfig{Store: badRelease{contextpolicy.NewMemoryStore()}, MaxToolResultRunes: 3})
	a, err := Build(context.Background(), allowBare(Spec{Client: nativeModel(finalAnswer("答案")), Tools: []interfaces.Tool{offload}, Loop: LoopConfig{MaxIterations: 2}, Context: ContextConfig{Offloads: []*contextpolicy.Offload{offload}}}))
	require.NoError(t, err)
	out, err := a.AsRunnable().Invoke(context.Background(), "问题")
	t.Logf("out=%v", out)
	require.NoError(t, err)
}

func TestHuntTypedNil(t *testing.T) {
	var nilTool *tools.BaseTool
	var client llm.Client = nativeModel(finalAnswer("答"))
	_, err := Build(context.Background(), Spec{Client: client, Tools: []interfaces.Tool{nilTool}, Loop: LoopConfig{MaxIterations: 2}})
	t.Logf("无 ReturnDirect: %v", err)
	require.NotPanics(t, func() {
		_, err = Build(context.Background(), Spec{Client: client, Tools: []interfaces.Tool{nilTool}, Loop: LoopConfig{MaxIterations: 2, ReturnDirectTools: []string{"x"}}})
	})
}

func TestHuntOffloadReleaseSession(t *testing.T) {
	store := session.NewMemoryStore()
	offload := newOffload(t, contextpolicy.OffloadConfig{Store: badRelease{contextpolicy.NewMemoryStore()}, MaxToolResultRunes: 3})
	a, err := Build(context.Background(), allowBare(Spec{Client: nativeModel(finalAnswer("答案")), Tools: []interfaces.Tool{offload}, Identity: IdentityConfig{SessionID: "s"}, Loop: LoopConfig{MaxIterations: 2}, Context: ContextConfig{SessionLog: store, Offloads: []*contextpolicy.Offload{offload}}}))
	require.NoError(t, err)
	out, err := a.AsRunnable().Invoke(context.Background(), "问题")
	evs, e := store.Read(context.Background(), "s", 0)
	require.NoError(t, e)
	for _, ev := range evs {
		t.Logf("%s %s", ev.Type, ev.Data)
	}
	t.Logf("out=%v err=%v", out, err)
	require.NoError(t, err)
}

func TestHuntCacheConfigMutable(t *testing.T) {
	var used []string
	scope := func(name string) func(context.Context) (string, bool) {
		return func(ctx context.Context) (string, bool) { used = append(used, name); return scopeOf(name)(ctx) }
	}
	mc := &ModelCache{Cache: newCountingCache(), TTL: time.Hour, Scope: scope("租户甲"), TagKey: testTagKey}
	a, err := Build(context.Background(), Spec{Client: mocks.NewScriptedClient(mocks.TextReply("你好", "你好")), Identity: IdentityConfig{SessionID: "s"}, Model: ModelConfig{ModelCache: mc}})
	require.NoError(t, err)
	mc.Scope = scope("租户乙")
	used = nil
	_, err = a.AsRunnable().Invoke(context.Background(), "你好")
	require.NoError(t, err)
	require.NotContains(t, used, "租户乙")
}

func TestHuntTemperatureFingerprint(t *testing.T) {
	req := func(set bool) TurnIntent {
		return TurnIntent{Request: &llm.CompletionRequest{Model: "m1", TemperatureSet: set, Messages: []llm.Message{{Role: "user", Content: "查订单"}}}}
	}
	a, err := computeTurnFingerprint(req(false), nil, nil)
	require.NoError(t, err)
	b, err := computeTurnFingerprint(req(true), nil, nil)
	require.NoError(t, err)
	require.NotEqual(t, a.ThresholdHash, b.ThresholdHash)
}
```
