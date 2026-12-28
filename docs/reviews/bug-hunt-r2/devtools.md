# devtools Bug 审核（第二轮）

审核时 HEAD 为 `5ef61d45`，与基线 `093f5ff1` 相比没有 `.go` / `.html` 改动。盲审阶段没有看到第一轮的任何结果或历史记忆标题；规程文件的进度表含其他目录的数量统计，不含本目录的发现。

## 结论

盲审：P3 × 2，均已复现；没有 P0–P2。

对比后：成立 P3 × 2；两轮一致 2、第一轮独有 0、否定 0、第二轮新增 0。

- 最重要的一条：Writer panic 后，已接收的事件既不计入 `Recorded` 也不计入 `Dropped`，`Stats()` 显示没有丢失（devtools-r2-01）。
- 报告页面的注入与转义、文件权限、并发关闭未发现问题。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `devtools/recorder.go` | 139 | 是 | r2-01、r2-02 |
| `devtools/report.go` | 50 | 是 | 无发现 |
| `devtools/assets/report.html` | 9 | 是 | 无发现 |
| `devtools/recorder_test.go`、`panic_test.go`、`report_test.go` | 49、50、23 | 是 | 用于判断有意行为 |

为核实另读了 `core/observe` 的 `event.go`、`async.go`、`context.go`（部分）、`log.go`（部分），`codec/json/json.go`，`workflow/describe.go`，`docs/guides/COMPOSABLE_ORCHESTRATION*.md` 的“观察与报告”一节。

## 发现

复现测试：`/private/tmp/claude-501/s/907756126884/scratchpad/r2/devtools/r2_test.go`，overlay 为同目录 `overlay.json`。在仓库根目录运行：

```
GOWORK=off go test -race -count=1 -v -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/devtools/overlay.json -run '^TestR2' ./devtools/
```

### devtools-r2-01 Writer panic 后丢失的事件不计入 Dropped

- 严重度 / 证据：P3 / 已复现
- 位置：`devtools/recorder.go:102-114`；契约在 `recorder.go:27-29`
- 触发条件：宿主 Writer 在 `Write` 中 panic。
- 路径：`json.Encode`（108 行）中的 panic 直接离开 `for range r.queue` 循环，由 102 行恢复成 `r.err`。正在写的事件没有执行 110 行的 `dropped.Add(1)`；队列里剩余的事件没有协程再读取。panic 之后、`Close` 之前，`Observe`（85-87 行）还会继续把事件放进无人读取的队列并计为已接收，直到队列满。
- 预期：godoc 写明 Dropped 包含 “events lost to a Writer failure”。Writer 返回错误时正是这样计数的。
- 实际：`Close` 能返回 panic 错误，但 `Stats()` 为 `{0 0}`。
- 对照输出（两种情况都是 5 个事件全部丢失）：

```
TestR2WriterErrorAccounting: close err=disk failed stats={Recorded:0 Dropped:5}   PASS
TestR2WriterPanicAccounting: close err=panic 已恢复: devtools_recorder.write 发生 panic stats={Recorded:0 Dropped:0}
    5 个事件全部丢失，Recorded=0 Dropped=0   FAIL
```

- 定为 P3 的理由：`Close` 的错误仍然可见，只有统计错误，且需要 Writer panic。
- 修复方向：把单次编码写出放进带恢复的函数，panic 转成错误后走与普通写错误相同的分支，循环继续排空队列并计数。

### devtools-r2-02 拒绝上游 `events_dropped` 汇总事件时，其中的丢弃数量丢失

- 严重度 / 证据：P3 / 已复现
- 位置：`devtools/recorder.go:81-90`、`104-110`、`115-116`
- 触发条件：`observe.NewAsyncObserver(recorder, …)` 发生溢出，之后 Recorder 已达到 `MaxEvents` 或队列已满。
- 路径：`AsyncObserver.reportDropped`（`core/observe/async.go`）把增量放在一个 `events_dropped` 事件的 `Dropped` 字段里交给 sink，并将其标为已上报，不会补报。Recorder 拒绝该事件时只执行 `dropped.Add(1)`，不看 `e.Dropped`。报告的“丢弃记录数”由各事件的 `Dropped` 相加得到（`report.go:26-29`），因此同样偏小。
- 预期：汇总事件存在的目的是让下游看到丢失数量；被拒绝时应把 `e.Dropped` 并入自己的计数。
- 实际输出（104 个业务事件，写出 2 个，丢失 102 个）：

```
upstream dropped=100 recorder={Recorded:2 Dropped:3} trailer={...,"Type":"events_dropped",...,"Dropped":3}
实际丢失 102 个事件，记录器只报告 3   FAIL
```

- 说明：`RecorderStats` 的 godoc 只说统计被拒绝的“事件”，按字面 3 不算错；问题在于这是数量信息的唯一一次传递，丢失后文件和报告都无法体现。`AsyncObserver.Dropped()` 仍有正确值，所以定为 P3。
- 修复方向：拒绝或写出失败时，对带 `Dropped` 的汇总事件累加 `e.Dropped`。

## 存疑

无。

## 已排除

- **报告脚本注入**：`report.go` 使用 `html/template`，全部动态值处于元素文本或 `class` 属性，没有脚本、URL 或 CSS 上下文；`eventClass` 只返回固定字符串。把引号、反引号、`<script>`、模板语法、NUL、非法 UTF-8 放入每个显示字段，输出全部转义。页面另有 CSP `default-src 'none'`。
- **大整数在页面脚本中失真**：页面没有脚本，`Dropped: 1<<63` 原样显示为 `9223372036854775808`。
- **事件指针字段的并发修改**：`send`、`tee`、`AsyncObserver` 都用 `cloneEvent` 给每个 sink 独立副本，经框架投递时 Recorder 持有的指针不与他人共享。
- **向已关闭通道发送、重复 Close、`r.err` 竞争**：发送与关闭都在 `mu` 内；`r.err` 只在 `done` 关闭后读取，关闭文件先于 `done`。`-race` 通过。
- **文件权限与覆盖**：目录 0700、文件 0600，`O_EXCL` 拒绝已有文件和符号链接，与指南一致。记录是流式 JSONL，文档没有承诺原子替换或落盘。
- **半条记录**：`json.Encode` 先完整编码再一次写入；写失败后不再写后续事件和尾行。
- **不可编码的事件使后续事件全部丢弃**：唯一能触发的字段是 `At`（年份超出 0–9999，已实测，后续事件计入 Dropped，`Close` 返回错误）；其他字段都是字符串、整数、布尔。框架的 `At` 来自时钟，正常运行不可达。
- **ctx 已取消时 Close 的结果**：写出已完成且 ctx 已取消时，实测 1000 次有 514 次返回 `context.Canceled`，写入错误可能暂时被盖住。godoc 写明 “or returns ctx.Err”，用有效 ctx 再次调用即可取得结果。
- **报告时间带 `m=+0.004…`**：直接传入内存中的事件时，`{{.At}}` 按 `time.Time.String` 显示单调时钟后缀。时刻本身正确，没有格式约定，属于显示问题。
- **Principal 写入 JSONL**：`Event` 的公开字段；指南只承诺不含输入、输出和原始异常文本，HTML 报告不显示它。
- **Writer 永不返回时 Close 无法结束写出协程**：godoc 已写明。

## 移交

无。

## 与第一轮对比

盲审结果写完后才读第一轮的 `docs/reviews/bug-hunt/devtools.md`。

| 第一轮编号 | 第二轮编号 | 归类 | 核实依据 |
|---|---|---|---|
| devtools-01（P3） | devtools-r2-01（P3） | 两轮一致 | 位置、路径、严重度相同。本轮另加了 Writer 返回错误的对照测试：同样丢 5 个事件，错误时 `Dropped=5`，panic 时 `Dropped=0` |
| devtools-02（P3） | devtools-r2-02（P3） | 两轮一致 | 位置、路径、严重度相同，用例参数不同：第一轮实际丢 9、报告显示 2；本轮实际丢 102、记录器计数和结尾记录为 3 |

- 第一轮存疑项：无，不需要给结论。
- 第二轮新增：无。查重 `BUG_HUNT_REPORT.md`、`GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md` 和 `doc/项目纪要-costa.md`，只有上述两条被记为 `devtools` 的缺陷，没有推迟或取舍的记录。
- 第一轮“已排除”中的“模型编造的工具名经 `Path` 进入报告”，本轮盲审时也查过代码：`builder/tool_events.go` 的 `prepareToolCalls` 先拒绝未提供的工具，同意排除，盲审部分漏写了这一条。

未验证：没有在浏览器中打开报告页面；没有用真实磁盘写满测试。

## 主会话复核

- 复现命令重跑（`-race`），两条均复现，对照用例通过，与报告一致；`recorder.go:79-119` 已对读，路径属实。
- 统一口径：成立 2 条（P3×2），两轮一致 2，第一轮独有成立 0，否定 0，新增 0。
