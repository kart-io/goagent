# devtools Bug 审核

## 结论

> 主会话复核（12-28-2026 22:42:09）：2 条均已重跑复现并对照源码，成立；定级不变。

P0×0、P1×0、P2×0、P3×2，存疑 0。两条都是丢弃计数偏小，不影响业务执行，也不会写错已录制的事件。

- **devtools-01（P3，已复现）**：Writer 发生 panic 时，正在写的和已排队的事件既不计入 `Recorded` 也不计入 `Dropped`。
- **devtools-02（P3，已复现）**：录制器拒收 `events_dropped` 事件时只记 1 条，丢掉它携带的上游丢弃数，报告中的“丢弃记录数”因此偏小。

报告模板没有脚本，全部内容由 `html/template` 转义，所以“注入 `<script>` 数据”和“空数据时脚本出错”两类风险没有对应代码。

## 逐文件记录

共 6 个文件，全部通读。当前 HEAD（`f279717b`）的 `devtools/` 与基线 `093f5ff1` 无差异。

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `devtools/recorder.go` | 139 | 是 | devtools-01、devtools-02 |
| `devtools/report.go` | 50 | 是 | 无（devtools-02 在这里显现） |
| `devtools/assets/report.html` | 9 | 是 | 无 |
| `devtools/recorder_test.go` | 49 | 是 | 无 |
| `devtools/panic_test.go` | 50 | 是 | 无 |
| `devtools/report_test.go` | 23 | 是 | 无 |

为核实另读了 `core/observe/event.go`、`codec/json/json.go`、`workflow/describe.go`，以及 `core/observe/async.go`、`core/observe/log.go`、`core/panic_handler.go`、`builder/tool_events.go`、`tools/dispatcher.go` 的相关部分。

## 发现

### devtools-01 Writer panic 后，未写出的事件不计入 Dropped

- 严重度：P3　证据级别：已复现
- 位置：`devtools/recorder.go:102-114`
- 触发条件：宿主提供的 `Writer` 在 `Write` 中 panic。
- 路径：`Observe`（`:86`）入队 → `write` 循环（`:103`）→ `json.Encode` 调用 `Writer.Write`（`:108`）panic → `:102` 的 `RecoverPanic` 在函数退出时恢复。循环已经结束，`:105`、`:110` 的计数都不执行，队列也不再有人读取。
- 实际：当前这一条和队列里剩下的事件都没有计数。panic 之后到 `Close` 之前新来的事件还会继续入队，直到队列满才开始计入 `Dropped`；所以最多漏记 `QueueCapacity + 1` 条，默认 65 条。
- 预期：`RecorderStats` 的 godoc（`:28`）写明 `Dropped` 包含“events lost to a Writer failure”。CHANGELOG 第 824 行也把“既不算写出也不算丢弃”当作缺陷修复过，但只覆盖了 `Write` 返回 error 的情形。
- 影响：`Close` 仍会返回 `PanicError`，宿主能知道录制失败；只看 `Stats()` 的宿主会看到 `Dropped=0`。
- 查重：CHANGELOG 第 800 行修的是 panic 时的文件句柄泄漏；`docs/development/PANIC_HANDLING.md:89` 说明 panic 只经 `Close` 返回，指的是不触发钩子，没有声明计数可以缺失。
- 复现（用通道挡住首次写入，等 5 条全部送入后再 panic，结果固定）：

  ```go
  type gatePanicWriter struct{ gate chan struct{} }

  func (w gatePanicWriter) Write([]byte) (int, error) { <-w.gate; panic("写入器崩溃") }

  func TestBugHuntPanicLosesCount(t *testing.T) {
  	w := gatePanicWriter{make(chan struct{})}
  	r, err := NewRecorder(RecorderConfig{Writer: w, QueueCapacity: 8})
  	require.NoError(t, err)
  	for range 5 {
  		r.Observe(context.Background(), observe.Event{Type: "node_start", Path: "订单查询"})
  	}
  	close(w.gate)
  	require.Error(t, r.Close(context.Background()))
  	s := r.Stats()
  	t.Logf("送入=5 Recorded=%d Dropped=%d", s.Recorded, s.Dropped)
  	require.EqualValues(t, 5, s.Recorded+s.Dropped)
  }
  ```

  ```
  hunt_test.go:38: 送入=5 Recorded=0 Dropped=0
      Error:  Not equal:
              expected: int(5)
              actual  : uint64(0x0)
  --- FAIL: TestBugHuntPanicLosesCount (0.00s)
  ```

- 修复方向：把单次写入放进 `core.CallSafely`，panic 转成 error 后走现有的失败分支，循环继续排空队列并计数；结尾的丢弃记录仍由现有 `RecoverPanic` 保护。已在 overlay 副本中验证，输出变为 `Recorded=0 Dropped=5`，包内现有测试全部通过。

### devtools-02 拒收 events_dropped 事件时丢掉上游丢弃数

- 严重度：P3　证据级别：已复现
- 位置：`devtools/recorder.go:82、89、105、110`；结果显示在 `devtools/report.go:26-29`、`devtools/assets/report.html:8`
- 触发条件，需同时满足：
  1. 录制器接在 `observe.AsyncObserver` 之后，且上游发生过溢出；
  2. 上游上报的 `events_dropped` 事件到达时，录制器已达 `MaxEvents`、队列已满或已关闭。
- 路径：`AsyncObserver.reportDropped`（`core/observe/async.go`）把 N 条丢弃合成一个 `Dropped=N` 的事件，并把这批标为已上报，不会重发 → `Recorder.Observe` 拒收，`:82` 只加 1 → 结尾记录写出的总数少 N−1 → `WriteReport` 累加各事件的 `Dropped`，得到偏小的总数。
- 实际：产生 10 条、写出 1 条，报告显示“丢弃记录数：2”。
- 预期：显示 9。`docs/guides/COMPOSABLE_ORCHESTRATION_CN.md:64、66` 写明溢出累计到 `Dropped`，报告展示观察丢弃；`AsyncObserver` 的 godoc 说明上报的目的就是让下游能看到损失。
- 说明：按 `RecorderStats` 的字面定义，“被拒收的事件”记 1 条说得通；错的是结尾记录与报告的总数，它在其他情况下都包含上游丢弃数。
- 影响：只影响总数，“有丢弃”这一事实仍然可见。上游若有大量丢弃，偏差可以很大。
- 复现（上游的丢弃由真实的 `AsyncObserver` 溢出产生，录制器 `MaxEvents: 1`）：

  ```go
  func TestBugHuntUpstreamDropsCollapsed(t *testing.T) {
  	ctx := context.Background()
  	var out bytes.Buffer
  	r, err := NewRecorder(RecorderConfig{Writer: &out, MaxEvents: 1})
  	require.NoError(t, err)
  	entered, release := make(chan struct{}), make(chan struct{})
  	var once sync.Once
  	a, err := observe.NewAsyncObserver(observe.ObserverFunc(func(c context.Context, e observe.Event) {
  		once.Do(func() { close(entered); <-release })
  		r.Observe(c, e)
  	}), 1, 1)
  	require.NoError(t, err)
  	const sent = 10
  	a.Observe(ctx, observe.Event{Type: "node_start"})
  	<-entered
  	for range sent - 1 {
  		a.Observe(ctx, observe.Event{Type: "node_end"})
  	}
  	close(release)
  	require.NoError(t, a.Close(ctx))
  	require.NoError(t, r.Close(ctx))
  	events := decodeAll(t, out.Bytes()) // 逐行解码 JSONL
  	var html bytes.Buffer
  	require.NoError(t, WriteReport(&html, workflow.GraphDescription{FormatVersion: workflow.GraphFormatVersion}, events))
  	got := regexp.MustCompile(`丢弃记录数：\d+`).FindString(html.String())
  	require.Equal(t, "丢弃记录数：9", got) // 省略了一行 t.Logf
  }
  ```

  ```
  hunt_test.go:78: 产生=10 上游丢弃=8 Recorded=1 实际丢失=9 报告=丢弃记录数：2
      Error:  Not equal:
              expected: "丢弃记录数：9"
              actual  : "丢弃记录数：2"
  --- FAIL: TestBugHuntUpstreamDropsCollapsed (0.00s)
  ```

- 修复方向：四处计数都改为加 `max(1, e.Dropped)`，并在 `RecorderStats` 的 godoc 中写明包含上游上报数。已在 overlay 副本中验证，报告变为 9，包内现有测试全部通过。

两条复现不带 `-race` 连续运行 20 次，每次都失败（共 40 次 `--- FAIL`）。

## 存疑

无。

## 已排除

| 怀疑 | 证伪理由 |
|---|---|
| `</script>`、引号、模板语法、U+2028、NUL、非法 UTF-8 造成注入或破坏页面结构 | 把恶意文本填入模板输出的所有字符串字段并生成报告：没有 `<script`，表格数不变。class 只取固定值，页面另有禁止脚本的 CSP |
| 非法 UTF-8 或换行使 JSONL 断行、编码失败 | 实测一条事件仍是一行，可以解码；非法字节按 v1 规则替换，不报错 |
| 空节点、空事件时页面出错 | 没有脚本；实测正常输出，总数为 0 |
| 报告含提示词、参数或异常原文 | `Event` 没有这些字段，错误只有类别 |
| 模型编造的工具名（任意文本）经 `Path` 进入报告 | `builder/tool_events.go` 的 `prepareToolCalls` 先核对本轮提供的工具，不在其中的调用报错或直接反馈给模型，不会走到发出事件的 `invokeToolCall` |
| JSONL 含主体、租户、会话 ID | `Event` 公开声明的字段，属于有意设计；文件权限 0600 |
| 录制器保存可变引用，与生产方竞争 | 经 `Start`、`Emit`、`AddObserver`、`AsyncObserver` 送入的事件都先由 `cloneEvent` 复制 |
| `r.err`、文件与计数的并发竞争；关闭后发送导致 panic | `err` 在 `done` 关闭后才读；发送与关闭队列同持一把锁。8 个协程写入同时 `Close`，`-race` 通过，两类计数之和等于送入总数 |
| 内存无界增长 | 队列与 `MaxEvents` 都有上限，溢出不阻塞调用方 |
| 覆盖已有文件、权限过宽 | `O_EXCL` 创建，实测已存在时报错；文件 0600，新目录 0700 |
| 写入中断留下半行 | 每条先完整编码再一次写出；写入失败后停止写后续事件，`Close` 返回该错误 |
| 取消时缺少结束事件 | 录制器不看事件的 ctx；实测取消后图和节点的开始、结束共 4 条都在，类别为 `canceled` |
| `Close` 的 ctx 已取消时没有写完，或拿不到写入错误 | godoc 声明返回 `ctx.Err`；可以换有效的 ctx 再次调用 `Close` 取得结果 |
| 一次写入失败后不再录制 | 现有测试把“写出失败及其后的事件计入 Dropped”固定为约定 |
| 写入失败的录制在报告中显示丢弃数为 0 | Writer 已不可用，无法写结尾记录；`Close` 会返回错误，模板也注明事件可能缺失 |
| 结尾丢弃记录的时间为零值，报告显示 0001 年 | 只影响显示；没有契约要求它带时间，报告按传入顺序展示，不按时间排序 |
| 耗时、Token、费用汇总口径错误 | 报告不做这些汇总，只逐条显示事件自带的耗时 |

## 移交

无。

## 未验证

- 没有在浏览器中打开报告，页面结论来自读模板和检查输出文本。
- 没有用真实磁盘写满测试，写入失败由返回错误的 Writer 模拟。
- 取消场景用 `observe.Start` 直接构造，没有运行真实的图、模型流或持久等待。

## 复现文件

- 测试：`/private/tmp/claude-501/s/187260844782/scratchpad/devtools/hunt_test.go.txt`
- 注入：同目录 `o.json`；`o-fixed.json` 另外替换为修复副本 `recorder_fixed.go.txt`
- 命令：`go test -race -count=1 -v -overlay=/private/tmp/claude-501/s/187260844782/scratchpad/devtools/o.json -run '^(TestBugHunt.*|TestHunt.*)$' ./devtools`
