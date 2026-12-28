# workflow Bug 审核

## 结论

> 主会话复核（12-28-2026 22:25:16）：7 条均已重跑复现并对照源码，成立。02、03 已证明写工具绕过审批，按规程由 P1 上调为 P0。移交项记为 core-durable-04。

共 7 条，全部已复现：P0 2 条，P1 1 条，P2 2 条，P3 2 条。15 个非测试 `.go` 文件（2909 行）全部通读。

最重要的三条：

1. **workflow-01**：持久并行用 `CompleteQuorum` 时，因失败过多而取消会丢掉已成功的分支，重跑时副作用重复。
2. **workflow-02**：并行分支等待人工时污点丢失，恢复后写工具可以不经审批执行。
3. **workflow-03**：嵌套子图后序节点失败时，前序节点读到的不可信来源不上报外层，下游写工具不经审批执行。

02、03 都让污点审批失效，按规程“安全绕过即 P0”定级；两者都需要特定的图结构，普通串行路径正确。

审核时 HEAD 为 `80583171`。复现测试以 overlay 注入，`go test -race -count=5` 五次结果一致，无 DATA RACE。完整测试代码见文末附录。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `adapter.go` | 101 | 是 | 无 |
| `branch.go` | 267 | 是 | 无 |
| `describe.go` | 58 | 是 | 无 |
| `diagnostics.go` | 112 | 是 | 无 |
| `durable.go` | 711 | 是 | workflow-03、04、05、06、07 |
| `durable_parallel.go` | 285 | 是 | workflow-01、02 |
| `durable_runnable.go` | 207 | 是 | 无 |
| `errors.go` | 14 | 是 | 无 |
| `execute.go` | 151 | 是 | workflow-03、05 |
| `graph.go` | 261 | 是 | 无 |
| `interrupt.go` | 121 | 是 | workflow-04 |
| `migration.go` | 282 | 是 | 无 |
| `parallel.go` | 165 | 是 | workflow-02 |
| `recovery_manifest.go` | 68 | 是 | 无 |
| `resume.go` | 106 | 是 | 无 |

## 发现

### workflow-01 失败过多触发的取消丢弃已成功分支，重跑时重复副作用

- 严重度：P1
- 证据级别：已复现
- 位置：`workflow/durable_parallel.go:186`、`:227-228`
- 触发条件：持久图的并行节点用 `CompleteQuorum` 与 `BranchFailFast`（默认策略），失败数已使目标不可达（`CompleteAny` 全部失败才不可达，不受影响），协调者取消其余分支；此时某分支的副作用已生效并返回成功。
- 实际：第 186 行只在调用方取消或 `CompleteAll` 时用 `returned` 找回结果。`CompleteQuorum` 下，流式层丢弃成功值，分支被判为中止且不落盘。下次 `Run` 会重跑它。
- 预期：成功结果写入 `Outputs`，重跑时跳过。`docs/design/CHECKPOINT_DESIGN.md:67` 声明的例外只有“已够数引起的取消”；这里是不够数，并且后面一定会有新一轮尝试。
- 证据：3 个分支、`N=2`，两个失败，第三个（扣款）在取消后返回成功。`CompleteAll` 对照通过。

```text
首次: node "fork": parallel branch "f1": 服务不可用 / parallel branch "f2": 服务不可用
Error: map[string]jsontext.Value{} does not contain "pay"
Error: Not equal: expected: int(1)  actual: int32(2)   已成功的分支不得重跑
--- PASS: TestBugHuntQuorumUnreachableDropsSuccess/CompleteAll
--- FAIL: TestBugHuntQuorumUnreachableDropsSuccess/CompleteQuorum
```

- 修复方向：区分取消原因，只有“已够数”引起的取消才按中止处理，目标不可达引起的取消也找回 `returned`。

### workflow-02 并行分支等待人工时污点丢失，恢复后写工具绕过审批

- 严重度：P0（安全相关）
- 证据级别：已复现（持久图）；内存图 `parallel.go:125-129` 有同样的遗漏，只看了代码，未单独复现
- 位置：`workflow/durable_parallel.go:223-226`、`:274-276`
- 触发条件：分支先读不可信来源，再 `durable.Await` 等待人工。读取包在 `durable.Do` 里时后果最重。
- 实际：等待分支的 `out.taint` 既不落盘也不上报，第 275 行上报的 `collected` 不含它。
  - 暂停快照的 `Taint` 为空，审批界面看不到不可信来源。
  - 恢复时 `durable.Do` 直接回放记录，不再产生污点，后续写工具不触发审批，直接执行。
- 预期：与串行节点一致。`docs/design/GRAPH_TAINT_G03.md:134` 要求中断暂停时污点随检查点落盘，“恢复重入时即使前置操作走日志回放或跨进程，污点也已就位”。
- 证据：同一段节点代码，四种组合。

| 场景 | 暂停时污点 | 完成时污点 | 写工具执行 | 审批次数 |
|---|---|---|---|---|
| 串行，直接调用 | 有 | 有 | 0 | 1 |
| 串行，`Do` 包裹 | 有 | 有 | 0 | 1 |
| 并行，直接调用 | **空** | 有 | 0 | 1 |
| 并行，`Do` 包裹 | **空** | **空** | **1** | **0** |

- 修复方向：`branchWaiting` 时把 `out.taint` 计入上报；同时按分支保存，重入该分支时作为继承污点还原。只并入节点级 `paused.Taint` 也能防绕过，但会把污点带给兄弟分支。

### workflow-03 嵌套子图后序节点失败或暂停时，前序节点的污点不上报

- 严重度：P0（安全相关）
- 证据级别：失败、暂停两条路径已复现；其余返回点已确认
- 位置：
  - 内存图 `workflow/execute.go:74`：只上报当前节点的 `rec.Labels()`，不含累计的 `taint`；`:80`、`:86`、`:89`、`:98` 完全不上报。
  - 持久图 `workflow/durable.go:518`：同样只上报当前节点；路由失败 `:381`、步数上限 `:392`、中断暂停 `:516` 返回前不上报。
- 触发条件：子图节点 1 读不可信来源并成功，节点 2 失败；外层容忍该失败并继续，例如子图是 `BranchIsolate` 分支。
- 实际：外层拿不到节点 1 的来源。`Merge` 把失败内容并入状态后，下游写工具不经审批执行。
- 预期：`GRAPH_TAINT_G03.md:17` 规定污点在全部节点和并行汇聚路径中单调传递；`:142` 规定落定失败分支的污点保守并入。
- 设计文档的矛盾：同一文档 `:123`、`:135` 字面写的是“把 `rec.Labels()` 上报”，代码与这两行一致，但达不到 `:17`、`:142` 的目标。修复时须一并改这两行。
- 证据：

```text
单节点内失败： 写执行=0 审批=1   （PASS）
后序节点失败： 写执行=1 审批=0   （FAIL，写工具应先审批）

嵌套持久子图在节点内读取后等待人工：
父暂停污点=[] 完成污点=[source:web tool:fetch]   （FAIL，父快照应带污点）
```

- 修复方向：所有返回路径统一上报“累计污点 ∪ 当前节点污点”，例如在函数出口用 `defer` 处理。

### workflow-04 通过 ctx 输入续跑中断会消耗 `MaxNodeAttempts`

- 严重度：P2
- 证据级别：已复现
- 位置：`workflow/interrupt.go:58-66`、`workflow/durable.go:417-425`
- 触发条件：设置了 `MaxNodeAttempts`，且中断输入经 `durable.WithResume` 带入、`Run` 的键为空。父图 `Resume` 子图的叶子中断键时，子图就走这条路径。
- 实际：该路径返回的 `answered` 为空，第 417 行把续跑计为一次新尝试。`MaxNodeAttempts=1` 时首次续跑即报 `ErrOperationAttention`。嵌套场景下再次 `Resume` 父图仍是同样错误，人工输入始终送不进去。
- 预期：`durable.go:38-39` 的 godoc 写明“Resuming an active interrupt does not consume an attempt”，`CHANGELOG.md:127` 同。
- 证据：

```text
--- PASS: .../Resume对照
--- FAIL: .../单图WithResume
    node "effect" exceeded max attempts (1): durable operation needs host attention
--- FAIL: .../父图Resume叶子键
    第二次: node "effect": node "effect" exceeded max attempts (1): durable operation needs host attention
```

- 影响范围：上限大于 1 时，每次这样续跑都少一次真实尝试，多轮人工交互的节点会提前停住。单图可改用 `Resume(key, input)` 绕过。
- 修复方向：把“本次由有效中断输入触发”与 `answered` 分开表示，计数只看前者。

### workflow-05 `AddRunnable` 节点成功后调用方取消，结果丢失并重跑

- 严重度：P2
- 证据级别：已复现
- 位置：`workflow/durable.go:475-478`、`:493`；`workflow/execute.go:121-133`
- 触发条件：持久图节点用 `AddRunnable` 注册，副作用生效并返回成功时调用方 ctx 已取消。
- 实际：流式层或 `consumeNode` 把结果换成 `ctx.Err()`，`returned` 未赋值，第 493 行的找回不生效，恢复时重跑节点。
- 预期：与 `AddNode` 一致。`docs/design/CHECKPOINT_DESIGN.md:45` 写明“步骤已返回后调用方取消，结果也必须记下，否则恢复时重复执行已生效的副作用”。
- 证据：同一函数分别用两种方式注册，第二次 `Run` 后统计副作用次数。

```text
--- PASS: TestBugHuntRunnableLateCancel/AddNode
--- FAIL: TestBugHuntRunnableLateCancel/AddRunnable
    expected: int(1)  actual: int32(2)   已成功的节点不得重跑
```

- 说明：持久图总体是至少一次语义，节点内用 `durable.Do` 包住副作用不受影响，故不定 P1。
- 修复方向：`consumeNode` 收到合法的 `Done` 后不因取消丢弃结果；`core.StreamRunnable` 在 source 已成功后丢结果的行为也要一并考虑，只改 `consumeNode` 不够。

### workflow-06 持久图的路由函数看不到运行级污点

- 严重度：P3
- 证据级别：已复现
- 位置：`workflow/durable.go:379`（对照 `workflow/execute.go:84`）
- 触发条件：`AddBranch` 的路由函数内经 Dispatcher 调用工具。
- 实际：内存图把累计污点注入路由 ctx，持久图直接传原 ctx。同一张图，内存图中写工具触发审批，持久图中直接执行。
- 预期：`GRAPH_TAINT_G03.md:17` 的覆盖范围包括 `DurableGraph` 的路由。
- 证据：

```text
内存图：路由内写工具执行=0 审批=1   （PASS）
持久图：路由内写工具执行=1 审批=0   （FAIL）
```

- 说明：godoc 要求路由函数是纯函数，在其中调写工具本身违约，所以定 P3。
- 修复方向：第 379 行改传 `execscope.WithInheritedTaint(ctx, …)`，污点取 `state.Taint` 与入口污点的并集。

### workflow-07 nil `*DurableGraph` 的检查不可达，直接 panic

- 严重度：P3
- 证据级别：已复现
- 位置：`workflow/durable.go:220`、`:255`
- 触发条件：忽略 `CompileDurable` 的错误后，对返回的 nil 图调用 `Run`。
- 实际：第 220 行先读 `d.store`，空指针 panic；第 255 行的 `d == nil` 永远不会命中。
- 预期：返回 “compiled durable graph and run ID are required”。

```text
panic: runtime error: invalid memory address or nil pointer dereference
workflow.(*DurableGraph[...]).Run(...)  workflow/durable.go:220
```

- 修复方向：在读取 `d.store` 前检查 nil。

## 存疑

无。

## 已排除

- 租约丢失后仍用 `WithoutCancel` 保存：Store 有 fencing，旧持有者的写入会被拒绝，`EXECUTION_CONTRACT_CN.md` 已声明。
- `errors.Is` 会不会把同 Kind 的错误误判为同一个：按标识比较，不会。
- 编译期漏掉非法图：起止节点、不可达节点、无出口循环的校验都正确。
- `MaxSteps` 差一：边界正确，恢复后沿用已走步数。
- `Merge` 失败后重试会重跑已取消分支：不会，已达标时只重做 `Merge`。
- `FailFast` 下保存失败再崩溃，恢复后误判成功：仍判失败。
- 协调者 panic 或事件发送失败导致协程泄漏：退出前会等待全部 worker。
- 流式消费者提前退出泄漏：README 声明提前停止消费必须取消 ctx，取消后能正常收尾。
- 已够数引起的取消丢弃分支结果：设计文档声明的取舍（workflow-01 是另一种取消原因）。
- 审批通过后节点失败，重跑不再审批：同一次访问内沿用批准，属设计。
- 子图 `ApprovalNodes` 审批不进父快照：审计 D-10 已记录。
- 持久并行中 Agent 分支重跑：审计 K-03 已记录。
- 同一 `durable.Do` 内两次调用同一子图会撞 run ID：godoc 已声明边界；放在不同 `Do` 中键不同。
- 迁移后审批键变化：旧 `KeyPlan` 随状态保留，键不变。
- `graphDigest` 忽略序列化错误：入参只有字符串和整数，不会报错；含非法 UTF-8 的不同 run ID 理论上可能同摘要，无实际场景。

## 移交

- **`core/durable`：`Do` 回放已完成记录时不还原污点**（已复现，见 core-durable-04，P0）。普通串行节点中，用 `durable.Do` 包住不可信读取后节点失败；重跑时 `Do` 直接回放，写工具不经审批执行。`EXECUTION_GOVERNANCE_CN.md:80` 声明“崩溃后回放已完成的调用即恢复污点”，但还原逻辑在 Dispatcher 内，外层 `Do` 命中记录时不会进入 Dispatcher。若在 `Do` 的记录里保存污点并在回放时还原，可同时消除 workflow-02 的绕过（暂停快照缺污点仍需单独修）。

```text
--- FAIL: TestBugHuntDoReplayTaint
    expected: int(0)  actual: int32(1)   写工具应先审批
```

## 附录：复现测试

放入草稿目录，以 overlay 映射到 `workflow/zz_bughunt_test.go`，在仓库根运行 `go test -count=1 -overlay=<json> -run '^TestBugHunt' -v ./workflow/`。辅助函数来自该包现有测试。

<details><summary>完整代码</summary>

```go
package workflow_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
	"github.com/kart-io/goagent/tools"
	"github.com/kart-io/goagent/workflow"
)

func bhCall(d *tools.Dispatcher, ctx context.Context, name string) error {
	_, err := d.Invoke(ctx, tools.ToolRequest{Name: name, Input: &interfaces.ToolInput{CallID: "c-" + name, Args: map[string]any{}}})
	return err
}

// A：Quorum 因失败过多而取消时，已成功的分支结果丢失，下次重跑。
func TestBugHuntQuorumUnreachableDropsSuccess(t *testing.T) {
	for _, tc := range []struct {
		name string
		c    workflow.Completion
	}{{"CompleteAll", workflow.Completion{}}, {"CompleteQuorum", workflow.Completion{Mode: workflow.CompleteQuorum, N: 2}}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			started := make(chan struct{})
			var paid, runs atomic.Int32
			fail := func(ctx context.Context, n int) (int, error) {
				if runs.Load() > 0 {
					return n + 1, nil
				}
				<-started
				return n, errors.New("服务不可用")
			}
			g := workflow.NewGraph[int](workflow.Config{MaxConcurrency: 3})
			require.NoError(t, g.AddParallel("fork", workflow.ParallelConfig[int]{
				Branches: []workflow.Branch[int]{{Name: "f1", Run: fail}, {Name: "f2", Run: fail}, {Name: "pay", Run: func(ctx context.Context, n int) (int, error) {
					if paid.Add(1) == 1 {
						close(started)
						<-ctx.Done()
					}
					return n + 10, nil // 扣款已生效
				}}},
				Clone: func(n int) int { return n }, Merge: sumBranches, Completion: tc.c,
			}))
			require.NoError(t, g.AddEdge(constants.WorkflowStart, "fork"))
			require.NoError(t, g.AddEdge("fork", constants.WorkflowEnd))
			store := newStore(t)
			d, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: store, Version: "v1"})
			require.NoError(t, err)
			_, err = d.Run(ctx, "r", 1, "")
			t.Logf("首次: %v", err)
			require.Error(t, err)
			assert.Contains(t, loadParallel(t, store, "r").Outputs, "pay")
			runs.Add(1)
			_, err = d.Run(ctx, "r", 1, "")
			require.NoError(t, err)
			require.EqualValues(t, 1, paid.Load(), "已成功的分支不得重跑")
		})
	}
}

// B：以 ctx 输入续跑中断时消耗 MaxNodeAttempts。
func TestBugHuntInterruptResumeConsumesAttempt(t *testing.T) {
	ask := func(ctx context.Context, n int) (int, error) {
		raw, err := durable.Await(ctx, durable.WaitToken[json.RawMessage]("amount"), json.RawMessage(`{}`), nil)
		if err != nil {
			return 0, err
		}
		var a int
		err = json.Unmarshal(raw, &a)
		return n + a, err
	}
	t.Run("Resume对照", func(t *testing.T) {
		ctx := context.Background()
		d, err := oneNode(t, ask).CompileDurable(ctx, workflow.DurableConfig{Store: newStore(t), Version: "v1", MaxNodeAttempts: 1})
		require.NoError(t, err)
		s, err := d.Run(ctx, "r", 1, "")
		require.ErrorIs(t, err, durable.ErrApprovalRequired)
		_, err = d.Resume(ctx, "r", workflow.ResumeRequest{Key: s.Interrupts[0].Key, Input: json.RawMessage(`5`)})
		require.NoError(t, err)
	})
	t.Run("单图WithResume", func(t *testing.T) {
		ctx := context.Background()
		d, err := oneNode(t, ask).CompileDurable(ctx, workflow.DurableConfig{Store: newStore(t), Version: "v1", MaxNodeAttempts: 1})
		require.NoError(t, err)
		s, err := d.Run(ctx, "r", 1, "")
		require.ErrorIs(t, err, durable.ErrApprovalRequired)
		_, err = d.Run(durable.WithResume(ctx, s.Interrupts[0].Key, `5`), "r", 0, "")
		require.NoError(t, err)
	})
	t.Run("父图Resume叶子键", func(t *testing.T) {
		ctx := context.Background()
		store := newStore(t)
		inner, err := oneNode(t, ask).CompileDurable(ctx, workflow.DurableConfig{Store: store, Version: "v1", MaxNodeAttempts: 1})
		require.NoError(t, err)
		outer, err := oneNode(t, func(ctx context.Context, n int) (int, error) {
			rec, err := durable.Do(ctx, "inner", json.RawMessage(`{}`), durable.OperationPolicy{MaxAttempts: 3, Resumable: true}, func(ctx context.Context) (json.RawMessage, error) {
				out, err := inner.AsChildRunnable().Invoke(ctx, n)
				if err != nil {
					return nil, err
				}
				return json.Marshal(out)
			})
			if err != nil {
				return 0, err
			}
			var out int
			err = json.Unmarshal(rec.Value, &out)
			return out, err
		}).CompileDurable(ctx, workflow.DurableConfig{Store: store, Version: "o1"})
		require.NoError(t, err)
		s, err := outer.Run(ctx, "o", 1, "")
		require.ErrorIs(t, err, durable.ErrApprovalRequired)
		req := workflow.ResumeRequest{Key: s.Interrupts[0].Key, Input: json.RawMessage(`5`)}
		_, err = outer.Resume(ctx, "o", req)
		_, err2 := outer.Resume(ctx, "o", req)
		t.Logf("第二次: %v", err2)
		require.NoError(t, err)
	})
}

// C：路由器看不到污点（持久图），内存图为对照。
func TestBugHuntRouterTaint(t *testing.T) {
	build := func(seen *[]string) *workflow.Graph[string] {
		var w, a atomic.Int32
		d := newWorkflowTaintDispatcher(t, &w, &a)
		g := workflow.NewGraph[string]()
		require.NoError(t, g.AddNode("read", func(ctx context.Context, s string) (string, error) { return s, bhCall(d, ctx, "fetch") }))
		require.NoError(t, g.AddEdge(constants.WorkflowStart, "read"))
		require.NoError(t, g.AddBranch("read", func(ctx context.Context, s string) (string, error) {
			*seen = execscope.CurrentTaint(ctx)
			err := bhCall(d, ctx, "write")
			t.Logf("路由内写工具执行=%d 审批=%d", w.Load(), a.Load())
			return constants.WorkflowEnd, err
		}, constants.WorkflowEnd))
		return g
	}
	t.Run("内存图", func(t *testing.T) {
		var seen []string
		r, err := build(&seen).Compile(context.Background())
		require.NoError(t, err)
		_, err = r.Invoke(context.Background(), "x")
		require.NoError(t, err)
		require.NotEmpty(t, seen)
	})
	t.Run("持久图", func(t *testing.T) {
		var seen []string
		r, err := build(&seen).CompileDurable(context.Background(), workflow.DurableConfig{Store: newStore(t), Version: "v1"})
		require.NoError(t, err)
		_, err = r.Run(context.Background(), "r", "x", "")
		require.NoError(t, err)
		require.NotEmpty(t, seen)
	})
}

// D：并行分支内读不可信来源（在 durable.Do 内）后等待人工，恢复后污点丢失；串行节点为对照。
func TestBugHuntParallelWaitTaint(t *testing.T) {
	for _, parallel := range []bool{false, true} {
		for _, wrap := range []bool{false, true} {
			name := map[bool]string{false: "串行", true: "并行"}[parallel] + map[bool]string{false: "/直接调用", true: "/Do包裹"}[wrap]
			t.Run(name, func(t *testing.T) {
				ctx := context.Background()
				var writes, asks atomic.Int32
				d := newWorkflowTaintDispatcher(t, &writes, &asks)
				body := func(ctx context.Context, s string) (string, error) {
					if wrap {
						if _, err := durable.Do(ctx, "load", json.RawMessage(`{}`), durable.OperationPolicy{}, func(ctx context.Context) (json.RawMessage, error) {
							return json.RawMessage(`true`), bhCall(d, ctx, "fetch")
						}); err != nil {
							return s, err
						}
					} else if err := bhCall(d, ctx, "fetch"); err != nil {
						return s, err
					}
					if _, err := durable.Await(ctx, durable.WaitToken[json.RawMessage]("confirm"), json.RawMessage(`{}`), nil); err != nil {
						return s, err
					}
					return s, bhCall(d, ctx, "write")
				}
				g := workflow.NewGraph[string]()
				if parallel {
					require.NoError(t, g.AddParallel("n", workflow.ParallelConfig[string]{Branches: []workflow.Branch[string]{{Name: "a", Run: body}},
						Clone: func(s string) string { return s }, Merge: func(_ context.Context, s string, _ []workflow.BranchResult[string]) (string, error) { return s, nil }}))
				} else {
					require.NoError(t, g.AddNode("n", body))
				}
				require.NoError(t, g.AddEdge(constants.WorkflowStart, "n"))
				require.NoError(t, g.AddEdge("n", constants.WorkflowEnd))
				r, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: newStore(t), Version: "v1"})
				require.NoError(t, err)
				p, err := r.Run(ctx, "r", "x", "")
				require.ErrorIs(t, err, durable.ErrApprovalRequired)
				done, err := r.Resume(ctx, "r", workflow.ResumeRequest{Key: p.Interrupts[0].Key, Input: json.RawMessage(`1`)})
				require.NoError(t, err)
				t.Logf("暂停污点=%v 完成污点=%v 写执行=%d 审批=%d", p.Taint, done.Taint, writes.Load(), asks.Load())
				assert.NotEmpty(t, p.Taint, "暂停快照应带污点")
				assert.NotEmpty(t, done.Taint)
				assert.EqualValues(t, 0, writes.Load(), "写工具应先审批")
			})
		}
	}
}

// E：嵌套图前序节点读了不可信来源、后序节点失败时，污点未上报外层。
func TestBugHuntNestedFailureTaint(t *testing.T) {
	for _, tc := range []string{"单节点内失败", "后序节点失败"} {
		t.Run(tc, func(t *testing.T) {
			ctx := context.Background()
			var writes, asks atomic.Int32
			d := newWorkflowTaintDispatcher(t, &writes, &asks)
			sub := workflow.NewGraph[string]()
			boom := errors.New("解析失败")
			require.NoError(t, sub.AddNode("read", func(ctx context.Context, s string) (string, error) {
				if err := bhCall(d, ctx, "fetch"); err != nil {
					return s, err
				}
				if tc == "单节点内失败" {
					return s, boom
				}
				return s, nil
			}))
			require.NoError(t, sub.AddNode("parse", func(context.Context, string) (string, error) { return "", boom }))
			require.NoError(t, sub.AddEdge(constants.WorkflowStart, "read"))
			require.NoError(t, sub.AddEdge("read", "parse"))
			require.NoError(t, sub.AddEdge("parse", constants.WorkflowEnd))
			child, err := sub.Compile(ctx)
			require.NoError(t, err)
			g := workflow.NewGraph[string]()
			require.NoError(t, g.AddParallel("fork", workflow.ParallelConfig[string]{
				Branches: []workflow.Branch[string]{
					{Name: "sub", Run: func(ctx context.Context, s string) (string, error) { return child.Invoke(ctx, s) }},
					{Name: "ok", Run: func(_ context.Context, s string) (string, error) { time.Sleep(200 * time.Millisecond); return s, nil }},
				},
				Clone: func(s string) string { return s },
				Merge: func(_ context.Context, s string, out []workflow.BranchResult[string]) (string, error) {
					return s + out[0].Err.Error(), nil
				},
				Completion: workflow.Completion{Mode: workflow.CompleteQuorum, N: 1, OnBranchError: workflow.BranchIsolate},
			}))
			require.NoError(t, g.AddNode("write", func(ctx context.Context, s string) (string, error) { return s, bhCall(d, ctx, "write") }))
			require.NoError(t, g.AddEdge(constants.WorkflowStart, "fork"))
			require.NoError(t, g.AddEdge("fork", "write"))
			require.NoError(t, g.AddEdge("write", constants.WorkflowEnd))
			r, err := g.Compile(ctx)
			require.NoError(t, err)
			out, err := r.Invoke(ctx, "x")
			require.NoError(t, err)
			t.Logf("输出=%q 写执行=%d 审批=%d", out, writes.Load(), asks.Load())
			require.EqualValues(t, 0, writes.Load(), "写工具应先审批")
		})
	}
}

// F：节点已成功返回后 ctx 被取消，AddNode 记账、AddRunnable 丢弃并重跑。
func TestBugHuntRunnableLateCancel(t *testing.T) {
	for _, kind := range []string{"AddNode", "AddRunnable"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var effects atomic.Int32
			fn := func(_ context.Context, n int) (int, error) { effects.Add(1); cancel(); return n + 1, nil }
			g := workflow.NewGraph[int]()
			if kind == "AddNode" {
				require.NoError(t, g.AddNode("n", fn))
			} else {
				require.NoError(t, g.AddRunnable("n", core.NewRunnableFunc(fn)))
			}
			require.NoError(t, g.AddEdge(constants.WorkflowStart, "n"))
			require.NoError(t, g.AddEdge("n", constants.WorkflowEnd))
			d, err := g.CompileDurable(context.Background(), workflow.DurableConfig{Store: newStore(t), Version: "v1"})
			require.NoError(t, err)
			_, err = d.Run(ctx, "r", 1, "")
			require.ErrorIs(t, err, context.Canceled)
			_, err = d.Run(context.Background(), "r", 1, "")
			require.NoError(t, err)
			require.EqualValues(t, 1, effects.Load(), "已成功的节点不得重跑")
		})
	}
}

// E2：嵌套持久子图中断暂停时，父快照不带子图已读来源。
func TestBugHuntNestedPauseTaint(t *testing.T) {
	ctx := context.Background()
	var writes, asks atomic.Int32
	d := newWorkflowTaintDispatcher(t, &writes, &asks)
	store := newStore(t)
	inner, err := oneNode(t, func(ctx context.Context, n int) (int, error) {
		if err := bhCall(d, ctx, "fetch"); err != nil {
			return n, err
		}
		_, err := durable.Await(ctx, durable.WaitToken[json.RawMessage]("ok"), json.RawMessage(`{}`), nil)
		return n, err
	}).CompileDurable(ctx, workflow.DurableConfig{Store: store, Version: "v1"})
	require.NoError(t, err)
	outer, err := oneNode(t, func(ctx context.Context, n int) (int, error) {
		_, err := durable.Do(ctx, "inner", json.RawMessage(`{}`), durable.OperationPolicy{MaxAttempts: 3, Resumable: true}, func(ctx context.Context) (json.RawMessage, error) {
			_, err := inner.AsChildRunnable().Invoke(ctx, n)
			return json.RawMessage(`1`), err
		})
		return n, err
	}).CompileDurable(ctx, workflow.DurableConfig{Store: store, Version: "o1"})
	require.NoError(t, err)
	s, err := outer.Run(ctx, "o", 1, "")
	require.ErrorIs(t, err, durable.ErrApprovalRequired)
	done, err := outer.Resume(ctx, "o", workflow.ResumeRequest{Key: s.Interrupts[0].Key, Input: json.RawMessage(`5`)})
	require.NoError(t, err)
	t.Logf("父暂停污点=%v 完成污点=%v", s.Taint, done.Taint)
	require.NotEmpty(t, s.Taint)
}

// 移交：普通节点 Do 完成后节点失败，重跑时 Do 回放不还原污点。
func TestBugHuntDoReplayTaint(t *testing.T) {
	ctx := context.Background()
	var writes, asks, runs atomic.Int32
	d := newWorkflowTaintDispatcher(t, &writes, &asks)
	r, err := oneNode(t, func(ctx context.Context, n int) (int, error) {
		if _, err := durable.Do(ctx, "load", json.RawMessage(`{}`), durable.OperationPolicy{}, func(ctx context.Context) (json.RawMessage, error) {
			return json.RawMessage(`1`), bhCall(d, ctx, "fetch")
		}); err != nil {
			return n, err
		}
		if runs.Add(1) == 1 {
			return n, errors.New("临时失败")
		}
		return n, bhCall(d, ctx, "write")
	}).CompileDurable(ctx, workflow.DurableConfig{Store: newStore(t), Version: "v1"})
	require.NoError(t, err)
	_, err = r.Run(ctx, "r", 1, "")
	require.Error(t, err)
	_, err = r.Run(ctx, "r", 1, "")
	require.NoError(t, err)
	require.EqualValues(t, 0, writes.Load(), "写工具应先审批")
}

// workflow-07
func TestBugHuntNilDurable(t *testing.T) {
	var d *workflow.DurableGraph[int]
	_, err := d.Run(context.Background(), "r", 1, "")
	t.Log(err)
}
```

</details>
