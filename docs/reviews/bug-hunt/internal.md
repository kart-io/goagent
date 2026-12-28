# internal Bug 审核

- 范围：根目录 `internal/` 全部 5 个非测试文件（620 行）；4 个测试文件（576 行）也已读，用于判断设计意图
- 代码基线：`92e7f530`；写报告时 HEAD 为 `374d2cf3`，两者之间没有 `.go` 改动

## 结论

> 主会话复核（12-28-2026 22:36:41）：2 条均重跑复现，源码一致，定级不变。01 与 workflow-02、workflow-03 同一口径，定 P0；按报告的修复方向用 overlay 试改后，三个用例全部通过（未重跑试改后的其余现有测试）。02 实测 8 MiB 累计分配 2073 MiB、耗时约 2.8 秒。存疑项未复核。

P0×1、P2×1，均已复现；存疑 1。

1. `internal-01`（P0）：图节点内先读不可信内容，再把写作子 Agent 当工具调用，子 Agent 的写工具不经审批直接执行。
2. `internal-02`（P2）：深拷贝 `[]byte` 时累计分配约为数据量的 260 倍，向内存 Store 写入 8 MiB 会向系统申请约 1.2 GiB。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `internal/execscope/scope.go` | 309 | 是 | internal-01 |
| `internal/execscope/version.go` | 30 | 是 | 无 |
| `internal/processgroup/process_unix.go` | 28 | 是 | 存疑 1 |
| `internal/processgroup/process_other.go` | 11 | 是 | 无 |
| `internal/snapshot/snapshot.go` | 242 | 是 | internal-02 |

## 发现

### internal-01 `CurrentTaint` 不含外层记录器的污点，嵌套工具内的写操作绕过审批

- 严重度：P0（安全相关，与 workflow-02、workflow-03 同一口径）
- 证据级别：已复现
- 位置：`internal/execscope/scope.go:186-195`
- 触发条件（同时满足）：
  1. 在图节点内运行，且没有绑定记有该污点的 `UnifiedState`；
  2. 同一节点先经 Dispatcher 调用返回不可信内容的工具；
  3. 再经 Dispatcher 调用一个工具，由它在内部运行子 Agent（`NewRunnableTool`），子 Agent 调用写工具。

**原因**

1. 节点的隔离记录器收到第一个工具的污点。
2. 调用第二个工具时，`tools/dispatcher.go:511` 用 `WithTaintRecorder` 新建一个空记录器，父级指向节点记录器。
3. `RecordTaint` 写入时沿父级向上，`CurrentTaint` 读取时却只看最内层，所以工具内部读到的污点为空。
4. 子 Agent 只从外层 Agent 状态和 `InheritedTaint` 取基线（`builder/configurable_agent.go:76-85`），也看不到节点记录器。
5. 写工具的 Dispatcher 算出的运行污点为空（`tools/dispatcher_admission.go:324-330`），不触发审批，授权方收到的 `TaintedBy` 也为空。

**实际与预期**

- 预期：`docs/design/GRAPH_TAINT_G03.md:71` 规定 `CurrentTaint` 返回当前可见的全部运行级污点，`:76` 规定同一节点先读后写必须立即审批。`interfaces/authority.go:221` 规定 `TaintedBy` 非空时，非只读工具执行前必须审批。
- 实际：写工具执行了 1 次，写工具审批 0 次。

外层委派工具未声明只读时，它自己会触发一次审批，但审批人看到的是“委派”，不是具体的写操作。外层被声明为只读时，全程没有审批。

**复现**：`multiagent` 包，`-race -count=3`，每次结果相同。

| 用例 | 写执行 | 写工具审批 | 委派工具审批 |
|---|---|---|---|
| 节点直接运行子 Agent（对照） | 0 | 1 | 0 |
| 子 Agent 作为工具 | **1** | **0** | 1 |
| 子 Agent 作为只读工具 | **1** | **0** | 0 |

```
zz_internal_test.go:75: 写执行=1 写审批=0 委派审批=1
    Error:    Not equal: expected: int(0)  actual: int32(1)
    Test:     TestInternalNestedRecorderHidesOuterTaint/子Agent作为工具
    Messages: 写工具应先审批
```

复现代码（注入为 `multiagent/zz_internal_test.go`，复用包内的 `taintMemberTools`）：

```go
package multiagent

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/testing/mocks"
	"github.com/kart-io/goagent/tools"
	"github.com/kart-io/goagent/workflow"
)

// 图节点先经 Dispatcher 读不可信网页，再运行写作子 Agent：直接运行，或作为工具经 Dispatcher 运行。
func TestInternalNestedRecorderHidesOuterTaint(t *testing.T) {
	for _, tc := range []struct {
		name            string
		asTool, readTag bool
	}{{"直接运行子Agent_对照", false, false}, {"子Agent作为工具", true, false}, {"子Agent作为只读工具", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			var writes, asks, outerAsks atomic.Int32
			readDisp, writeDisp := taintMemberTools(t, &writes, &asks)
			child, err := builder.Build(context.Background(), builder.Spec{
				Client: mocks.NewScriptedClient(mocks.ToolCallReply("w1", mocks.ToolCall("c2", "write", `{}`)), mocks.TextReply("w2", "写完")),
				Tools:  writeDisp.Tools(),
				Loop:   builder.LoopConfig{MaxIterations: 4},
			})
			require.NoError(t, err)
			delegate, err := tools.NewRunnableTool(child.AsRunnable(), tools.RunnableToolConfig[any, *builder.AgentOutput]{
				Name: "delegate", Version: "v1", Description: "委派写作", ArgsSchema: `{"type":"object"}`, ModelInvoking: true,
				Decode: func(map[string]any) (any, error) { return "写报告", nil },
				Encode: func(o *builder.AgentOutput) (any, error) { return o.Result, nil },
			})
			require.NoError(t, err)
			reg := tools.NewRegistry()
			require.NoError(t, reg.Register(delegate))
			cfg := tools.DispatchConfig{Pipeline: &tools.Pipeline{Approver: tools.ApproverFunc(func(context.Context, tools.ApprovalRequest) (tools.ApprovalResult, error) {
				outerAsks.Add(1)
				return tools.ApprovalResult{Outcome: tools.ApprovalAllowedOnce}, nil
			})}}
			if tc.readTag {
				cfg.MetadataOverrides = map[string]tools.MetadataOverride{"delegate": {ReadOnly: true, Danger: interfaces.DangerLow}}
			}
			outer, err := tools.NewDispatcher(reg, cfg)
			require.NoError(t, err)
			call := func(ctx context.Context, d *tools.Dispatcher, name string) error {
				_, err := d.Invoke(ctx, tools.ToolRequest{Name: name, Input: &interfaces.ToolInput{Args: map[string]any{}}})
				return err
			}
			g := workflow.NewGraph[int](workflow.Config{})
			require.NoError(t, g.AddNode("节点", func(ctx context.Context, n int) (int, error) {
				if err := call(ctx, readDisp, "fetch"); err != nil {
					return n, err
				}
				if tc.asTool {
					return n, call(ctx, outer, "delegate")
				}
				_, err := child.AsRunnable().Invoke(ctx, "写报告")
				return n, err
			}))
			require.NoError(t, g.AddEdge(constants.WorkflowStart, "节点"))
			require.NoError(t, g.AddEdge("节点", constants.WorkflowEnd))
			c, err := g.Compile(context.Background())
			require.NoError(t, err)
			root, err := budget.New(budget.Config{RootKey: "审核", Version: "v1", MaxModelRequests: 10, MaxToolCalls: 10})
			require.NoError(t, err)
			_, err = c.Invoke(budget.WithController(context.Background(), root), 1)
			require.NoError(t, err)
			t.Logf("写执行=%d 写审批=%d 委派审批=%d", writes.Load(), asks.Load(), outerAsks.Load())
			assert.EqualValues(t, 0, writes.Load(), "写工具应先审批")
			assert.EqualValues(t, 1, asks.Load())
		})
	}
}
```

**修复方向**：`CurrentTaint` 读取时沿 `parent` 合并各级标签。隔离记录器没有父级，并行分支之间的隔离不受影响。

已用 overlay 试改验证，仓库代码未动：上述三个用例全部通过；`internal/execscope`、`workflow`、`multiagent`、`builder`、`tools`（含子目录）的现有测试也全部通过。

### internal-02 深拷贝基本类型切片时逐元素登记地址，内存放大约 260 倍

- 严重度：P2
- 证据级别：已复现
- 位置：`internal/snapshot/snapshot.go:132-143`、`:187-210`
- 触发条件：克隆的值里有较大的基本类型切片，如 `[]byte`、`[]float64`。公开入口包括内存 Store 的 `Put`/`Get`（`store/memory/memory.go:78`、`:137`）、工具结果缓存（`tools/middleware/caching.go:336`）和 `store/decorator/metadata.go:31`。

**原因**：切片的每个元素都会调用 `registerInterior`，向 `seen` 写入一条记录，并经 `src.Interface()` 装箱。这一步是为了保留指向元素的内部指针，但对 `[]byte` 也逐字节执行。

**实际与预期**：拷贝结果正确，但内存与耗时远超数据本身。预期开销与数据量同级。

| 操作 | 数据 | 累计分配 | 堆增量（向系统申请） | 耗时 |
|---|---|---|---|---|
| `snapshot.Clone` | 1 MiB | 259 MiB | 159 MiB | 0.25 s |
| `snapshot.Clone` | 8 MiB | 2073 MiB | 1104 MiB | 2.43 s |
| `store/memory` 的 `Put` | 8 MiB | 2081 MiB | 1275 MiB | 2.46 s |

几十 MiB 的附件或向量数据可能使内存受限的进程被系统终止。这一后果是按上表推算的，没有实测。

复现代码（注入为 `store/memory/zz_internal_test.go`，只打印数值，不做断言）：

```go
package memory

import (
	"context"
	"runtime"
	"testing"
	"time"
)

func TestInternalStorePutBytes(t *testing.T) {
	s := New()
	var a, b runtime.MemStats
	runtime.ReadMemStats(&a)
	start := time.Now()
	if err := s.Put(context.Background(), []string{"附件"}, "合同.pdf", make([]byte, 8<<20)); err != nil {
		t.Fatal(err)
	}
	d := time.Since(start)
	runtime.ReadMemStats(&b)
	t.Logf("Put 8 MiB: 累计分配 %d MiB, 向系统申请 %d MiB, 耗时 %v", (b.TotalAlloc-a.TotalAlloc)>>20, (b.HeapSys-a.HeapSys)>>20, d)
}
```

**修复方向**：元素类型不含指针时用 `reflect.Copy` 整段复制，不逐元素登记。若要保留“同一对象图里另有指针指向该切片元素”的别名关系，需要单独处理，例如只在图中出现同类型指针时才登记。

## 存疑

1. **`processgroup.Kill` 可能误杀无关进程组**（`internal/processgroup/process_unix.go:20-28`）。调用方会在 `Wait` 之后再次按进程组号发信号。如果组内进程已全部退出，且该编号恰好被新进程组复用，信号会发给无关进程。
   - 缺的证据：没有观察到编号复用，窗口极短。
   - 最短验证步骤：在进程号上限很小的 Linux 容器里反复创建进程组，检查第二次 `Kill` 时该编号是否已属于别的组。

## 已排除

| 怀疑 | 排除理由 |
|---|---|
| macOS 上对已退出未回收的进程组 `Kill` 返回 EPERM，掩盖取消错误 | 现象存在，但 shell 工具、harness 执行器都另查 `ctx.Err()`，最终错误正确 |
| 取消早于 `Setpgid` 生效 | `Start` 在子进程 exec 之后才返回，此时进程组已建立 |
| 首进程先退出、后代占住管道时无法结束 | 调用方都设了 `WaitDelay`；实测 1 秒后返回，随后 `Kill` 清掉了后代 |
| 非 Unix 平台、`setsid` 脱离的进程不清理 | godoc 已声明 |
| 克隆后与原值共享内存 | 实测重叠切片、元素指针、数组切片、指针键 map，修改副本都不影响原值 |
| 循环引用、nil、空切片、空 map 处理错误 | 实测或现有测试覆盖，结果正确 |
| `*big.Int` 克隆失败 | 含私有字段的类型须实现 `Cloner`，godoc 已声明，且明确报错 |
| 嵌入字段提升的 `Cloner` 返回错误类型 | 类型不符时明确报错，不会静默写错 |
| 并行分支只取 `InheritedTaint`，漏掉节点记录器（`workflow/parallel.go:79`、`workflow/durable_parallel.go:143`） | 分支启动时节点记录器为空，基线已含入口污点。依据是读注册路径，没有穷尽搜索其他入口 |
| 标签去重、排序、并发写入有误 | 读代码未见问题，`internal/...` 带 `-race` 通过 |

## 移交

无独立问题。`builder/configurable_agent.go:76-85` 的子 Agent 基线随 internal-01 一并修复，试改时未改该文件，用例已通过。
