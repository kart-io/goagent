# core/session、core/internal/txnlog Bug 审核

## 结论

> 主会话复核（12-28-2026 22:25:16）：10 条均已重跑复现，主要位置已对照源码，成立；定级不变。存疑项未复核。

P0：0，P1：1，P2：5，P3：4；共 10 条，全部**已复现**（测试按正确预期断言，在当前代码上失败）。另有存疑 1 条。

最重要的三条：

1. `core-session-01`（P1）：历史压缩两次以后，部分用户输入和工具结果既不在对话里，`recall_history` 也取不回来。默认 `Compaction` 配置即可触发。
2. `core-session-02`（P2）：`DurableStore` 遇到无法解码的快照事件，第一次 `Load` 报错，第二次返回旧快照且不报错。
3. `core-session-03`（P2）：含非法 UTF-8 的 ID 能写入成功，但重新打开后读不到，或写进了另一个会话。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `core/internal/txnlog/txnlog.go` | 172 | 是 | 05（与 file.go 共同造成） |
| `core/session/durable.go` | 143 | 是 | 02、03 |
| `core/session/errors.go` | 17 | 是 | 无 |
| `core/session/event.go` | 430 | 是 | 01 |
| `core/session/export.go` | 220 | 是 | 10 |
| `core/session/file.go` | 623 | 是 | 03、04、05、07 |
| `core/session/input_origin.go` | 24 | 是 | 无 |
| `core/session/recorder.go` | 337 | 是 | 01、06、08、09 |
| `core/session/schema.go` | 63 | 是 | 无 |
| `core/session/store.go` | 284 | 是 | 03（`validID` 只查空） |
| `core/session/validate.go` | 192 | 是 | 无 |
| `core/session/sessiontest/sessiontest.go` | 575 | 是 | 无 |

12/12 个非测试文件通读。`_test.go` 只按需查阅，没有通读。

复现方式：下列测试片段放在 `package session`（01 的端到端用例在 `package builder`），用 `go test -overlay=... -run '^TestBH' -v` 注入运行。`userEvent`、`durableWrites` 是包内已有的测试辅助函数，`m(...)` 表示把字符串转成用户消息切片。未加 `-race`。

## 发现

### core-session-01 只记在 `history/rewrite` 里的消息被再次改写后，无法取回

- 严重度：P1；证据级别：已复现
- 位置：`core/session/event.go:247-251`（`Archived` 只看三种消息事件）；`core/session/recorder.go:194-209`（改写时把后续新增消息一并放进 `RewriteData`）
- 触发条件：同一步里既压缩了旧历史、又有尚未记录的新消息，之后这些新消息再被压缩。Builder 先执行 PreStep（`builder/tool_events.go:430-434`），再同步日志（同文件 `:444`），所以每次压缩时的本轮新输入都会走到这里。
- 预期：`Archived` 的 godoc（`event.go:228-232`）与 `docs/guides/CONTEXT_POLICY_CN.md:82` 承诺被压缩的原文留在日志中并可取回。
- 实际：新消息只存在于第一次的 `history/rewrite`，没有自己的消息事件；第二次改写后 `Archived` 不返回它。原文仍在日志文件里，但没有接口交给模型；摘要却提示“用 recall_history 取回原文”。
- 查重：`docs/design/MEMORY_DESIGN.md:75` 把来源写成“被改写掉的消息事件”，但没有声明会漏掉这类消息，同文件 §2.4 的验收要求是“能取回被摘要的原文”，因此不算取舍。

最小复现：

```go
r.Sync(ctx, []llm.Message{llm.UserMessage("甲"), llm.AssistantMessage("乙")}, nil, nil)
r.Sync(ctx, []llm.Message{llm.UserMessage("摘要一"), llm.AssistantMessage("新消息丙")}, nil, nil)
r.Sync(ctx, []llm.Message{llm.UserMessage("摘要二")}, nil, nil)
got, _ := Archived(r.Events()) // 断言含“新消息丙”
```

```
Error: []string{"甲", "乙"} does not contain "新消息丙"
```

端到端复现：`Build` 配 `SessionLog`、`CompactionConfig{MaxTokens: 100, KeepTokens: 40, Estimate: 按字数}`（不自定义 `Keep`）和 `recall_history`，连续六轮，每轮输入、回答各约 28 字。检查每轮输入是否在 `DeriveMessages` 或 `Archived` 中：

```
用户原文“输入三”既不在对话中，也不能取回
用户原文“输入四”既不在对话中，也不能取回
用户原文“输入五”既不在对话中，也不能取回
--- FAIL: TestBHBuilderRecallDefault
```

- 修复方向：二选一。`Sync` 把真正新增的尾部消息写成独立消息事件，与 `history/rewrite` 同批追加；或让 `Archived` 也收集 `RewriteData` 中被替换掉的消息并去掉摘要与重复项。后者能补救已有日志，但同一改写的多条消息共用一个 `Seq`，而 `recall_history` 按 `Seq` 翻页，须一并处理。

### core-session-02 `DurableStore` 首次报告快照损坏后，再次读取返回旧快照

- 严重度：P2；证据级别：已复现
- 位置：`core/session/durable.go:55-65`（`:56` 先推进 `s.seq`，`:61-62` 才返回解码错误）
- 触发条件：日志中有一条 `boundary/snapshot`，其 `Data` 是合法 JSON 但不能解码为 `BoundaryData`；同一视图上读取两次。
- 预期：损坏未处理前每次都报错。
- 实际：第二次从坏事件之后读，返回它之前的旧快照；没有旧快照时按代码会返回 `os.ErrNotExist`（此分支未单独测试）。推断：调用方据此重试时，会把已完成的操作当成未完成或从未执行，可能重复副作用。`SaveAll` 的冲突重试也走 `refresh`，同样只报一次。

```go
DurableStore(s, "s").Save(ctx, "run", snap)
s.Append(ctx, "s", 1, Event{Type: constants.SessionEventBoundarySnapshot, Data: json.RawMessage(`{"id":5}`)})
v := DurableStore(s, "s")
_, e1 := v.Load(ctx, "run")
got, e2 := v.Load(ctx, "run") // 断言 e1、e2 都非空
```

```
第一次 事件 2：json: cannot unmarshal number into Go struct field BoundaryData.id of type string；第二次 true <nil>
Error: An error is expected but got nil.
```

- 修复方向：解码并写入 `s.snaps` 成功后再推进 `s.seq`。

### core-session-03 含非法 UTF-8 的 ID 写入成功，之后读不到或写到别的会话

- 严重度：P2；证据级别：已复现
- 位置：`core/session/store.go:93-98`（`validID` 只拒绝空串）；`core/session/file.go:302`、`:166`（文件头经 JSON 编码后与原 ID 比较）；`file.go:406`、`:351` 起（批量追加的 ID 经 JSON 往返）；`core/session/durable.go:117`（快照 ID 经 JSON 编码）
- 触发条件：会话 ID 或快照名含非法 UTF-8 字节，例如按字节截断的中文标识。
- 预期：写入时拒绝，或写入后能按原 ID 读回。`MemoryStore` 的会话 ID 不经 JSON，没有问题。
- 实际，三种表现各有一个测试：
  - `FileStore.Append` 成功；同一实例因读位置缓存仍可读，新实例 `Read` 报 `会话文件头无效`。
  - `FileStore.AppendAll` 返回成功，事件写进了名为 `会话\ufffd` 的会话；按原 ID 读取报 `会话不存在`。
  - `DurableStore.Save(ctx, "键\xff", …)` 成功，新视图 `Load` 报快照不存在。推断：持久运行重启后会重新执行；没有验证 `durable` 各入口是否在上游改写或拒绝这种键。

```
TestBHIDUTF8Fresh:  会话文件头无效
TestBHIDUTF8Batch:  List ["会话\ufffd"]   Error: 会话不存在
TestBHViewIDUTF8:   快照 键\xff: file does not exist（Load 返回 os.ErrNotExist）
```

- 修复方向：`validID` 和快照名校验用 `utf8.ValidString` 拒绝，所有 `Store` 实现一致。

### core-session-04 `FileStore.List` 与 `Delete` 并发时整体失败

- 严重度：P2；证据级别：已复现
- 位置：`core/session/file.go:552-555`
- 触发条件：`List` 读完目录后、打开某个文件前，另一协程或进程删除该会话。
- 预期：被删除的会话不出现在结果里，其余照常返回。
- 实际：返回 `no such file or directory`，拿不到任何会话。仓库内除测试外没有直接调用 `session.Store.List` 的代码，影响的是宿主。

复现：一个协程对“临时”会话反复 `Append`+`Delete` 300 次，同时循环 `List`：

```
List 10490 次，失败 43 次
Error: open …/0ccf2064….jsonl: no such file or directory
```

- 修复方向：`os.Open` 返回 `fs.ErrNotExist` 时跳过该文件。

### core-session-05 与 `durable.FileStore` 共用目录时，崩溃恢复会删掉对方已提交的批次

- 严重度：P2；证据级别：已复现
- 位置：`core/internal/txnlog/txnlog.go:35`（两个存储都用 `<目录>/.txn`）；`core/session/file.go:344-353`；`core/durable/file_store.go:165-178`
- 触发条件：宿主把两个 `FileStore` 指到同一目录；一方在提交点之后、应用之前崩溃；重启后另一方先读写。两边 godoc 与 README 中未找到禁止共用目录的说明。仓库内没有这种用法。
- 预期：各自前滚自己的提交，或识别出不是自己的记录并报错。
- 实际：两种记录都是带 `id` 的 JSON 数组。会话侧把 durable 的记录解码成没有事件的批次并跳过，随后 `txnlog` 删除提交文件，durable 快照丢失。反方向同样丢失会话事件。

复现：用 `txnlog.AfterCommit` 触发 panic 模拟崩溃，再由另一存储读取：

```
durable.SaveAll 崩溃 -> session.List（err 为 nil）-> durable.Load: open …2d711642….json: no such file or directory
session.AppendAll 崩溃 -> durable.Load -> session.Read: 会话不存在
```

- 修复方向：提交目录或提交文件名按存储类型区分，或在记录中带类型标识，不匹配时报错并保留文件。须兼容升级时已有的 `.txn`。

### core-session-06 改写历史后，往轮工具结果的名称与成败丢失

- 严重度：P2；证据级别：已复现
- 位置：`core/session/recorder.go:186-192`（`ToolMeta` 只取自参数 `tools`，不沿用原条目）
- 触发条件：改写范围包含往轮的工具消息。Builder 每轮新建空的 `tools` 表（`builder/session_log.go:167`），所以之前各轮的工具信息都不在其中。
- 预期：仍保留在对话里的工具结果，其 `ToolMeta` 不变；`Trajectory.Stats` 是“每个工具的调用次数与失败次数”（README 轨迹导出一节）。
- 实际：改写后这些消息的 `Tool` 为空，`Stats` 漏计。

复现：先 `Sync` 一次带失败标记的工具调用，再用新 `Recorder` 把前两条消息改写为摘要，保留工具调用与结果：

```
前 [{Name:查询 Calls:1 Failures:1}] 后 []
Error: Expected value not to be nil.
```

- 修复方向：`tools` 中没有该调用时，从 `entries` 按 `ToolCallID` 继承旧值。

### core-session-07 首次写入中断留下的空文件使该 ID 不能分叉

- 严重度：P3；证据级别：已复现
- 位置：`core/session/file.go:582-583`（只看文件是否存在）；`file.go:311-323`（先创建文件再写入）
- 触发条件：首次 `Append` 创建文件后崩溃，或写入失败后截断为空；随后以该 ID 为目标 `Fork`。
- 预期：会话不存在，`Fork` 成功。`Append` 已把同一情形当作首次写入重建。
- 实际：`List` 不列出它，`Read` 返回空且不报 `ErrSessionNotFound`，`Fork` 报已存在；须先 `Append` 或 `Delete` 才能解除。

```
List [源] Read <nil>
Error: 会话已存在
```

- 修复方向：`Fork` 与 `Read` 把没有完整文件头的文件视为不存在。

### core-session-08 system 提示词含非法 UTF-8 时，每轮重复记录

- 严重度：P3；证据级别：已复现
- 位置：`core/session/recorder.go:133`（原文与 JSON 往返后的值比较）
- 触发条件：system 提示词含非法 UTF-8 字节；Builder 每轮开始调用一次（`builder/session_log.go:338`）。
- 预期：与上次相同则不写。`Sync` 已对同类消息做了处理，这里没有。
- 实际：每次都追加一条 `system/message`。

```
同一提示词连续 SyncSystem 3 次：expected: int(1)  actual: int64(3)
```

- 修复方向：复用 `sameMessage` 的编码后比较。

### core-session-09 日志含中间区间改写时，`Sync` 写出倒置的区间并重复消息

- 严重度：P3；证据级别：已复现
- 位置：`core/session/recorder.go:208`
- 触发条件：日志中有一条只覆盖中间消息的 `history/rewrite`，其后 `Sync` 又从该处改写。此时派生条目的序号不再递增。`Recorder` 自己总是改写到末尾，仓库内没有代码会写出中间改写，所以只影响用公开 API 手写或导入的日志。
- 预期：`Sync` 后派生的对话等于传入的消息。
- 实际：`Surface` 为 `{Start:5 End:4}`，不覆盖任何事件，新旧消息同时保留；这样的区间也不符合 `Validate` 的规则。

```
对话 1,2,3,4；手写改写把 2 换成“改2”（Surface 2..2）；再 Sync(1,再改,3,4)
区间 &{Start:5 End:4}
期望 4 条消息，实际 7 条
```

- 修复方向：区间取被替换条目序号的最小值与最大值，并把区间内其他条目一并放进替代消息。

### core-session-10 轨迹导出静默丢弃图片和带工具调用的助手文本

- 严重度：P3；证据级别：已复现
- 位置：`core/session/export.go:107`（`WriteOpenAI` 不含 `Images`）；`export.go:156-175`（`WriteShareGPT` 不含图片，且忽略带 `ToolCalls` 的消息的 `Content`）
- 触发条件：导出含图片输入的会话，或模型在调用工具的同时给出文本。
- 预期：README 写明“导出的是模型最终看到的对话”，并列出了合并规则，没有提到丢弃内容。
- 实际：两处内容缺失且不报错，用作训练数据时样本与真实对话不一致。

```
WriteOpenAI:   {"role":"user","content":"看图"}   （图片地址缺失）
WriteShareGPT: human“看图” -> function_call -> observation -> gpt   （“先查订单”缺失）
```

- 修复方向：OpenAI 格式输出图片内容块；ShareGPT 无法表达时返回错误或在文档中声明取舍。须由维护者确认目标格式。

## 存疑

- **无锁 `Read` 与 `Append` 截断不完整尾行并发**（`file.go:150-179`、`:317-320`）。从代码看，读者读到旧半行后，写者截断并写入新行，读者可能把两段拼在一起并误报损坏。构造约 600 KB 的不完整尾行，300 轮共读 8783 次，没有出现。缺少实际触发的证据；最短验证步骤是在 `scan` 的两次底层读取之间插入等待，让 `Append` 在其间完成。

## 已排除

- `applyTxn` 前滚时不持会话锁会与写者冲突：其他写者取得会话锁后须先经过 `recover`，会等待提交日志锁。
- `AppendAll` 死锁：会话锁按字节序获取，之后才取提交日志锁，顺序一致。
- 删除重建或截断后读位置缓存过期：`stillAt` 会核对末行与序号，不符则全量重读。
- `activeEvents` 的检查点与区间切片互相污染：检查点用 `slices.Clone`，`removeSpan` 返回新切片。
- `OpenTurn` 不看 `session/rewind`，恢复会续写已退回的轮次：`completedSessionTurn` 先遇到退回并返回冲突（`builder/session_log.go:306-310`）；换新执行键时该轮记为中止。
- `BuildTrajectory` 从未过滤的事件取 system 与工具定义：与 `Recorder` 判断“是否变化”的口径一致。
- `Taint` 仍计入被改写消息的污点：`docs/design/SESSION_TAINT_G22.md:63` 明确要求。
- 非法 UTF-8 的对话消息被反复判为改写：已处理，有测试 `TestSyncInvalidUTF8IsNotARewrite`。
- `Recorder.Append` 返回的事件时间与日志略有差异：重新取了当前时间，但未找到使用该时间的代码。
- 调用方持有命名锁时对同一会话调用 `Delete` 会等待：属于自锁，受 ctx 约束，且 `Deleter` 要求调用方先停止使用该会话。
- 命名锁残留、会话锁丢失、目录 fsync、日志不压缩：总审计 D-13、D-01/D-03/D-05、D-08 已记录，或 godoc 已声明。

## 移交

- `builder/contextpolicy`：若 01 采用“`Archived` 收集改写内消息”的方案，`recall.go` 按 `Seq` 过滤的 `before`/`next_before` 翻页会在同一 `Seq` 的多条消息之间漏读，须同时修改。
- `builder`：PreStep 先于日志同步。若工具结果在首次同步前就被压缩掉或换成引用，按 `tool_events.go:430-444` 的顺序，原文不会进入会话日志。已由 `builder-contextpolicy.md` 的 01、02 复现，默认保留规则没有排除这种情况。
