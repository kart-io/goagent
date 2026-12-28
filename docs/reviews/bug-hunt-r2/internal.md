# internal Bug 审核（第二轮）

审核目录：`internal`（`execscope`、`processgroup`、`snapshot`）。基线 093f5ff1，环境 go1.27.5 darwin/arm64。

## 结论

盲审：P0 0 条，P1 1 条，P2 1 条，P3 2 条，存疑 0 条；4 条均已复现。另移交 `builder` 1 条（已复现）。

最重要的：

1. `internal-r2-01`（P1）：`CurrentTaint` 只读最内层记录器。图节点先读不可信内容、再调用一个内部还会派发工具的工具时，内层写工具不触发污点审批，直接执行。
2. `internal-r2-02`（P2）：快照为切片的每个元素登记一条别名记录，`[]byte` 也不例外。内存 Store 读写 8MB 数据各需约 2.5 秒、累计分配 2GB。

对比后：两轮一致 2 条（01 改按 P0 计，02 为 P2），第二轮新增 1 条（04，P3），`internal-r2-03` 撤回；第一轮独有 0 条。合计 P0 1 条、P2 1 条、P3 1 条，另有 1 条移交 `builder`。盲审正文保持原样，修正都写在最后一节。

盲审独立性披露：

- 读到规程中“不看 git 历史”之前，首条命令执行过 `git log --oneline | head -3` 与 `ls docs/reviews`，只看到三条文档提交标题和文件名。
- 会话环境自动注入过 claude-mem 的条目标题，其中有一条提到 “P0 and P2 Bug Hunt Details for Workflow, Durable Operations, and Internal Scopes”。只有标题，没有内容；注入时本报告的候选项已经列出。
- 设计文档 `GRAPH_TAINT_G03.md` 的背景部分提到架构审核项 G-03。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---:|---|---|
| `internal/execscope/scope.go` | 309 | 是 | `internal-r2-01` |
| `internal/execscope/version.go` | 30 | 是 | 未发现问题 |
| `internal/processgroup/process_unix.go` | 28 | 是 | `internal-r2-03` |
| `internal/processgroup/process_other.go` | 11 | 是 | 未发现问题；windows、linux、js 三个目标的 `go vet ./internal/...` 通过 |
| `internal/snapshot/snapshot.go` | 242 | 是 | `internal-r2-02`、`internal-r2-04` |

四个测试文件也已读。`go test -race -count=1 ./internal/...` 通过。

核对过的调用方（只读相关部分）：`tools/dispatcher.go`、`tools/dispatcher_admission.go`、`tools/runnable_tool.go`、`tools/exposure.go`、`tools/middleware/{caching,wrap}.go`、`tools/shell/shell_tool.go`、`builder/{configurable_agent,session_log,hooks}.go`、`workflow/{execute,parallel,durable,durable_parallel,adapter}.go`、`execution/scope.go`、`core/state/planes.go`、`core/session/input_origin.go`、`store/memory/memory.go`、`store/decorator/metadata.go`、`harness/env/{executor,procgroup_unix}.go`、`scripts/compatcheck/main.go`。

## 发现

### internal-r2-01 `CurrentTaint` 不读上级记录器，嵌套派发绕过污点审批

- 严重度：P1。证据级别：已复现。
- 位置：`internal/execscope/scope.go` 的 `CurrentTaint`（186-195 行）；触发点为 `tools/dispatcher.go:511`。
- 触发条件：未绑定 `UnifiedState` 的图节点内，先经 Dispatcher 调用不可信工具，再经 Dispatcher 调用一个内部继续派发的工具（第二个 Dispatcher、子图或子 Agent）。

路径：

1. 节点持有记录器 R1，不可信工具完成后 `absorbTaints` 把标签写入 R1。
2. 第二次调用在 `tools/dispatcher.go:511` 用 `WithTaintRecorder(callCtx)` 新建 R2，父级为 R1。
3. 内层 `authorize` 经 `runTaint(ctx)` 读 `CurrentTaint(ctx)`。它只返回 `InheritedTaint` 与 R2 的标签，不沿 `parent` 读 R1，结果为空。
4. 内层非只读工具因此没有污点审批，也不会在 `AuthRequest.TaintedBy` 中带上来源。

写入时 `RecordTaint` 遍历全部上级，读取时却只看一层，两者不对称。

预期：`EXECUTION_GOVERNANCE_CN.md:81` 规定污点集合非空时，调用非 `ReadOnly` 工具都会单独审批；同文 85 行规定图节点直接调用 Dispatcher 同样读写运行级污点。实际：内层写工具直接执行。把不可信读取放到上一节点（对照组）则审批正常，说明不是有意的边界。

外层组合工具本身仍会触发一次污点审批，但它只批准外层调用；宿主把外层工具标为只读时，连这一次也没有。

复现：`wf_test.go`（`TestR2InternalNestedDispatchTaint`、`TestR2InternalNestedGraphInToolTaint`）与 `bd2_test.go`（`TestR2InternalSubAgentToolTaint`）。

```go
g.AddNode("a", func(ctx context.Context, s string) (string, error) {
	if err := call(ctx, "fetch"); err != nil { // 不可信
		return s, err
	}
	return s, call(ctx, "publish") // publish 内部：inner.Invoke(ctx, write)
})
```

```
对照_跨节点: 外层审批=1 ["读取过不可信来源（tool:fetch）后调用非只读工具 publish"] 内层审批=1 写入=0
同节点:     外层审批=1 ["读取过不可信来源（tool:fetch）后调用非只读工具 publish"] 内层审批=0 写入=1
    内层 write 应发起 1 次污点审批且不执行；实际审批 0 次、写入 1 次
子图 经工具=false 内层审批=1 写入=0
子图 经工具=true  内层审批=0 写入=1
子 Agent 同节点=false write=0 审批=["读取过不可信来源（tool:fetch）后调用非只读工具 write"]
子 Agent 同节点=true  write=1 审批=[]
```

修复方向：`CurrentTaint` 沿 `parent` 合并全部可见记录器。隔离记录器没有父级，并行分支的隔离不受影响。同步修改函数 godoc 与 G03 设计文档。

### internal-r2-02 切片快照逐元素登记别名，字节数据放大约 259 倍

- 严重度：P2。证据级别：已复现。
- 位置：`internal/snapshot/snapshot.go` 的 Slice 分支（132-143 行）与 `registerInterior`（187 行起）。
- 触发条件：经 `store/memory` 的 Put、Get、Search，或工具缓存中间件，存取较大的 `[]byte`、数值切片。

每个元素都向 `seen` 写入一条 `cloneVisit → reflect.Value`，再逐个反射复制。README 明确支持 `[]byte`，且没有大小限制或性能说明。

复现：`mem_test.go`（`TestR2InternalBytesCloneCost`）。

```
 1MB Put 耗时=257ms   分配=259MB  (259x)   Get 耗时=255ms
 8MB Put 耗时=2.42s   分配=2073MB (259x)   Get 耗时=2.84s
32MB Put 耗时=13.98s  分配=8293MB (259x)   Get 耗时=12.83s
32MB bytes.Clone 耗时=3.2ms 分配=32MB
```

“分配”是累计分配量，不是峰值。复制期间不检查 ctx，调用方的超时不能中断它。

修复方向：元素为无指针标量时直接用 `reflect.Copy`。需要保留元素指针别名（`&s[i]`）时，改为记录切片地址区间并按需换算，不逐个登记。

### internal-r2-03 macOS 上目标组只剩僵尸进程时，`Kill` 返回 EPERM 而非 `ErrProcessDone`

- 严重度：P3。证据级别：已复现（库函数层面）。
- 位置：`internal/processgroup/process_unix.go` 的 `Kill`。
- 触发条件：macOS；命令已经退出、尚未被 `Wait` 回收时 ctx 取消。

`exec.Cmd` 把取消函数返回的 `ErrProcessDone` 当作“已正常结束”忽略，其他错误则作为 `Wait` 的结果。因此已经成功退出（退出码 0）的命令会被报告为失败。正常调用中进程很快被回收，窗口很小；复现用 300ms 延迟放大了窗口。

复现：`pg_test.go`（`TestR2InternalZombieGroup`），连续 3 次结果相同。

```
Kill=operation not permitted 是ErrProcessDone=false os.Process.Kill=<nil>
Wait=exec: canceling Cmd: operation not permitted
```

修复方向：EPERM 时用 `cmd.Process.Kill()` 再判断一次，或在 darwin 上确认组内没有存活进程后返回 `ErrProcessDone`。不能把 EPERM 一律视为已结束，否则会掩盖真正的无权限。

### internal-r2-04 `CloneSnapshot` 经方法集提升后被误用

- 严重度：P3。证据级别：已复现。
- 位置：`internal/snapshot/snapshot.go:82-97`。
- 触发条件：写入 Store 的值属于以下形态之一。

| 形态 | 实际结果 |
|---|---|
| 值接收者实现 `CloneSnapshot() → T`，传入 `*T` | 报“必须返回同类型副本”；传入 `T` 正常 |
| 结构体嵌入一个实现协议的类型 | 提升的方法返回内层类型，同样报错 |
| 结构体嵌入 nil 的协议指针或接口 | 调用提升方法时空指针 panic |

`store/README.md` 要求实现返回同类型副本，但一个值接收者实现无法同时满足 `T` 与 `*T`。前两种只是拒绝写入，不会共享引用；第三种的 panic 会从 `Put` 传给调用方。

复现：`snap_test.go`（`TestR2InternalCloner`）。

```
值接收者 T: out={N:1} err=<nil>
值接收者 *T: err=存储快照协议必须返回同类型副本：*snapshot_test.valueCloner
嵌入 Cloner 的结构: err=存储快照协议必须返回同类型副本：snapshot_test.embeds
嵌入 nil 指针: panic runtime error: invalid memory address or nil pointer dereference
嵌入 nil 接口: panic runtime error: invalid memory address or nil pointer dereference
```

修复方向：指针的元素类型自身实现协议时，先解引用再复制元素。提升方法可用反射识别，至少应给出明确错误，并在 README 说明嵌入类型须自行实现协议。

## 存疑

无。

## 已排除

- `builder/configurable_agent.go:81` 只读 `InheritedTaint`，怀疑同节点内后续 Agent 的写工具漏审批：复现测试通过。Agent 执行时 ctx 仍带节点记录器，`runTaint` 会读到（`bd_test.go`，三种形态均审批 1 次、写入 0 次）。会话持久化仍有缺口，见移交。
- 路由函数记录的污点不传给后继；持久图路由的 ctx 不带图污点：`workflow/README_CN.md:151` 要求 Router 无副作用，`multiagent` 的 `Next`、`Until` 注释要求纯函数。
- 失败节点只上报 `rec.Labels()`，不含此前节点的污点：G03 设计文档 3.1、3.2 如此规定。
- 并行节点以 `InheritedTaint(ctx)` 为基线：并行节点入口的记录器是新建的，此时没有额外标签。
- 重叠切片视图、跨独立对象的内部指针不保留别名：`store/README.md:5` 已说明。
- 复制期间并发修改输入：`store/README.md:3` 由调用方负责。
- 后代用 `setsid` 脱离进程组：`Configure` 注释已说明；调用方都设置了 `WaitDelay`，不会因管道未关而一直等待。
- `SessionID` 的显式值优先于作用域：`execution/scope.go` 的 `Bind` 拒绝冲突的会话标识，测试也固定了该顺序。
- `RecordTaint`、`WithTaintRecorder` 不接受 nil ctx：没有调用方会传 nil。

## 移交

- `builder`（建议 P2，已复现）：`builder/configurable_agent.go:81` 与 `builder/session_log.go:67` 只把 `InheritedTaint` 并入 Agent 状态，节点记录器中的污点不会写入会话日志。同一节点内先读不可信内容，再把内容交给带 `SessionLog` 的 Agent，之后独立运行同一会话时，写工具不经审批直接执行。对照组（读取在上一节点）正常。应改用 `CurrentTaint`。复现：`bd2_test.go` 的 `TestR2InternalSessionTaintPersist`。

```
同节点=false 后续运行 write=0 审批=["读取过不可信来源（tool:fetch）后调用非只读工具 write"]
同节点=true  后续运行 write=1 审批=[]
```

复现文件目录：`/private/tmp/claude-501/s/907756126884/scratchpad/r2/internal`。运行方式（仓库根目录）：

```
D=/private/tmp/claude-501/s/907756126884/scratchpad/r2/internal
go test -overlay=$D/ov.json  -count=1 -v -run '^TestR2Internal' ./workflow/ ./builder/ ./store/memory/ ./internal/snapshot/
go test -overlay=$D/ov2.json -count=1 -v -run '^TestR2Internal' ./builder/
go test -overlay=$D/ov3.json -count=1 -v -run '^TestR2Internal' ./internal/processgroup/
```

## 与第一轮对比

第一轮报告：`docs/reviews/bug-hunt/internal.md`。以下均对照当前源码核实。

| 第一轮编号 | 第二轮编号 | 归类 | 核实依据 |
|---|---|---|---|
| `internal-01`（P0） | `internal-r2-01`（P1） | 两轮一致 | 根因、位置、修复方向相同，两轮复现独立编写。严重度改按 P0：规程把“安全绕过”列为 P0，盲审定低了。第二轮另外证明，嵌套 Dispatcher 与子图也会触发，不限于子 Agent |
| `internal-02`（P2） | `internal-r2-02`（P2） | 两轮一致 | 实测放大倍数相同（259 倍）。第二轮补了 32 MB 的数据：Put 约 14 秒 |

第一轮没有被否定的编号，也没有第二轮漏掉的编号。

### 第一轮存疑项

`processgroup.Kill` 可能误杀无关进程组：**仍存疑**，维持不计数。

- 机制成立：`Wait` 之后按旧编号发信号，若编号恰好被新进程组复用就会误杀。
- 没有观察到命中。本机连续创建 3000 个进程组，编号递增、无回绕、无重复，`Wait` 之后的 `Kill` 命中 0 次，单次最长 118 微秒（`pid_test.go`，`ov4.json`）。
- 命中需要编号分配恰好绕回原值，且落在这个窗口内。本机未覆盖编号上限很小的 Linux 容器，最短验证步骤仍是第一轮所写的那一条。

### 对盲审条目的修正

| 第二轮编号 | 归类 | 说明 |
|---|---|---|
| `internal-r2-03` | 撤回，归入已排除 | 第一轮已排除同一现象，核对后同意。`tools/shell/shell_tool.go`、`harness/env/executor.go:373` 与 `scripts/compatcheck` 都会另查或合并 ctx 错误。取消函数返回 nil 时，`Wait` 同样以 ctx 错误结束，因此“成功命令被报告为失败”并非 EPERM 独有。差别只在库函数返回的错误类型，没有调用方受影响 |
| `internal-r2-04` | 第二轮新增（P3），范围收窄 | “嵌入类型的提升方法返回错误类型”第一轮已排除，理由是会明确报错，同意。新增部分是：值接收者实现无法用于 `*T`；嵌入 nil 协议指针或接口时，`Put` 直接 panic |
| 移交 `builder` 的会话污点缺口 | 第二轮新增（建议 P2） | 见下 |

第一轮“移交”一节认为子 Agent 基线会随 internal-01 一并修复。这对即时审批成立，对会话持久化不成立。用 overlay 让 `CurrentTaint` 沿父级合并后（`scope_fix.go`，`ovfix.json`）：

```
TestR2InternalNestedDispatchTaint     PASS
TestR2InternalNestedGraphInToolTaint  PASS
TestR2InternalSubAgentToolTaint       PASS
TestR2InternalSessionTaintPersist     FAIL  同节点=true 后续运行 write=1 审批=[]
```

因此 `builder` 须单独改为读取 `CurrentTaint`。

### 查重

在 `BUG_HUNT_REPORT.md`、`GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md` 与 `doc/项目纪要-costa.md` 中按关键词检索（污点、快照、`CurrentTaint`、`InheritedTaint`、`CloneSnapshot`、进程组等），没有找到与新增两条相同的条目，也没有找到把它们列为有意暂缓的记录。架构审核的 G-22（会话日志重放丢污点）已修复，它处理的是 Agent 自己读到的内容；本次缺口在于图节点记录器中的污点没有进入 Agent 状态。

## 主会话复核

重跑污点与快照的复现测试（含试改 `CurrentTaint` 的对照），结果与报告一致；进程组的两个测试没有重跑。移交 `builder` 的 1 条改按 P0 计，编号 `builder-r2-12`，理由见 [builder.md](builder.md)，不计入本目录合计。
