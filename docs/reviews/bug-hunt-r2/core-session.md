# core/session 与 core/internal/txnlog Bug 审核（第二轮）

## 结论

- 盲审数量：P0 0、P1 0、P2 5、P3 4，共 9 条，其中已复现 8 条、已确认 1 条；存疑 1 条（不计数）。
- 最重要的三条：
  1. `core-session-r2-01`：首次追加失败或崩溃留下的残余文件被 `Read` 当作存在的空会话，管理端据此把会话判为永久失败。
  2. `core-session-r2-02`：历史改写丢失前几轮工具结果的 `ToolMeta`，轨迹的工具统计归零。
  3. `core-session-r2-03`：`List` 与任一会话的 `Delete` 并发时整体报错。
- 对比后（两轮合并，去重）：成立 12 条，P0 0、P1 1、P2 7、P3 4。其中两轮一致 6 条，第一轮独有且成立 4 条，第二轮新增 2 条（`r2-06`、`r2-09`）；第一轮没有被否定或未定的发现。盲审的 `r2-07` 对比后改为已排除。
- 对比后最重要的一条是盲审漏掉的第一轮 `core-session-01`（P1）：历史压缩两次后，部分用户原文既不在对话中，`recall_history` 也取不回来，已独立复现。
- 盲审时的代码基线：HEAD `b667e4ea5aac509a821e6e05c6f1f67d407acc4e`，`git diff --stat 093f5ff1 HEAD -- '*.go' go.mod` 无输出。
- 盲审隔离说明：审核中途会话重启时，环境自动注入了 claude-mem 的历史索引，只有条目标题，没有任何 core/session 发现的内容。当时候选清单已经形成，本报告的发现均不来自该索引。
- 复现测试：`/private/tmp/claude-501/s/907756126884/scratchpad/r2/core-session/r2_repro_test.go`，经同目录 `overlay.json` 注入，完整输出在同目录 `out.txt`。命令（在仓库根目录执行）：
  `go test -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/core-session/overlay.json -count=1 -v -run '^TestR2' ./core/session/`

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| core/session/event.go | 430 | 是 | 无发现 |
| core/session/durable.go | 143 | 是 | r2-04 |
| core/session/store.go | 284 | 是 | 无发现 |
| core/session/export.go | 220 | 是 | r2-08（r2-02 的表现也在此处） |
| core/session/recorder.go | 337 | 是 | r2-02、r2-05 |
| core/session/file.go | 623 | 是 | r2-01、r2-03、r2-06、r2-07、r2-09 |
| core/session/validate.go | 192 | 是 | 无发现 |
| core/session/schema.go | 63 | 是 | 无发现 |
| core/session/input_origin.go | 24 | 是 | 无发现 |
| core/session/errors.go | 17 | 是 | 无发现 |
| core/session/sessiontest/sessiontest.go | 575 | 是 | 无发现 |
| core/internal/txnlog/txnlog.go | 172 | 是 | 无发现 |

测试文件按需阅读，未全部通读。

## 发现

### core-session-r2-01 首次追加失败或崩溃的残余被当作存在的空会话

- 严重度：P2。证据级别：已复现（`Read`、`Fork`）；管理端后果为已确认（只追踪代码，未运行）。
- 位置：`core/session/file.go:182-227`（`load`）、`file.go:256-266`（`Read`）、`Fork` 中的 `os.Stat` 判断；后果在 `management/session.go:375-379`。
- 触发条件：会话的第一次 `Append` 在创建文件之后失败（如磁盘写满，`WriteAt` 失败后 `Truncate(0)` 留下空文件）或进程崩溃，留下空文件、半截文件头，或完整文件头加半截批次。
- 预期：`Append` 要么全部写入要么不写入，会话不存在时 `Read` 返回 `ErrSessionNotFound`。`appendLocked` 自己也把 `end == 0` 视为未创建并重新初始化。
- 实际：`Read` 返回 `(空, nil)`；以该 ID 为目标的 `Fork` 返回 `ErrSessionExists`，而 `List` 并不列出空文件对应的会话。
- 后果路径：`applySession` 读会话，`e == nil && len(events) == 0`，返回 `errSessionDiverged`；该错误在 `sessionApplyFinal`（`management/session.go:308`）中，`management/worker.go:319-320` 不再重试。若返回 `ErrSessionNotFound`，则会走创建分支，且 `Append(expected=0)` 会成功。
- 复现：`TestR2ResidueRead`、`TestR2ResidueFork`（直接写入残余文件，再调用公开方法）。

```
--- FAIL: TestR2ResidueRead
    空文件 / 半截头 / 完整头加半截批次：Read: events=0 err=<nil>
    从未成功追加的会话应返回 ErrSessionNotFound
--- FAIL: TestR2ResidueFork
    Received unexpected error: 会话已存在
```

- 修复方向：`load` 在没有任何完整批次、且文件不是由 `Fork` 空会话正常生成时返回 `ErrSessionNotFound`；至少对 `end == 0` 如此处理。`Fork` 用同一判断代替 `os.Stat`。注意 `Fork` 可合法产生只有文件头的会话，“完整头加半截批次”需与它区分。

### core-session-r2-02 历史改写丢失前几轮工具结果的 ToolMeta

- 严重度：P2。证据级别：已复现。
- 位置：`core/session/recorder.go:180-186`（`data` 只查传入的 `tools`）、`recorder.go:188-202`；统计在 `core/session/export.go:61-79`；调用方 `builder/session_log.go:167` 每轮新建 `tools`。
- 触发条件：某轮有工具调用；后一轮发生改写（压缩、PreStep 改写历史），改写区间包含前一轮保留下来的工具结果。
- 预期：对话中仍保留该工具结果，其 `ToolMeta` 也应保留；README 说明轨迹统计“每个工具的调用次数与失败次数”。`entries[i].Tool` 中有该信息。
- 实际：改写事件中的工具结果没有 `Tool`，`BuildTrajectory` 的统计丢失该次调用与失败。
- 复现：`TestR2RewriteKeepsToolMeta`。对话内容前后一致，只有统计变化。

```
expected: []session.ToolStat{{Name:"lookup", Calls:1, Failures:1}}
actual  : []session.ToolStat(nil)
```

- 修复方向：`Sync` 改写时，`tools` 中没有的工具调用 ID 沿用现有 `entries` 中同一 `ToolCallID` 的 `Tool`。

### core-session-r2-03 List 与 Delete 并发时整体失败

- 严重度：P2。证据级别：已复现。
- 位置：`core/session/file.go:540-555`。
- 触发条件：`List` 在 `os.ReadDir` 之后、`os.Open` 之前，另一个 goroutine 或进程删除了任一会话。
- 预期：被删除的会话不出现在结果中，其余会话正常列出；`MemoryStore` 如此。
- 实际：`List` 返回文件不存在错误，所有会话都列不出来。
- 复现：`TestR2ListDuringDelete`，4 个 goroutine 循环追加与删除，两次运行分别在第 122、124 次 `List` 失败。

```
--- FAIL: TestR2ListDuringDelete (0.04s)
    第 122 次 List
    open .../2e7d2c03….jsonl: no such file or directory
```

- 修复方向：`os.Open` 返回 `fs.ErrNotExist` 时跳过该条目。

### core-session-r2-04 损坏的快照只报错一次，之后变成“不存在”或旧快照

- 严重度：P2。证据级别：已复现。
- 位置：`core/session/durable.go:55-65`（解码前先推进 `s.seq`）。
- 触发条件：日志中有无法解码为 `BoundaryData` 的 `boundary/snapshot`（手写、导入或版本不兼容的事件；`Append` 不校验内容）；同一 `DurableStore` 实例读取两次。
- 预期：损坏持续报错。`durable.Store` 约定 `Load` 返回最近一次成功 `Save` 的快照，只有记录不存在才返回 `os.ErrNotExist`。
- 实际：第一次报解码错误，第二次跳过该事件，返回 `os.ErrNotExist`；若之前有快照则返回旧快照。`core/durable/operation.go:302,381` 与 `core/durable/runner.go:206-207` 把 `ErrNotExist` 当作没有记录，重试时会从头执行。
- 复现：`TestR2DurableLoadSkipsBadEvent`。

```
第一次：事件 1：json: cannot unmarshal number into Go struct field BoundaryData.id of type string
第二次：快照 op: file does not exist
```

- 修复方向：处理成功后再推进 `s.seq`。

### core-session-r2-05 日志含中段改写时，Sync 算错替换区间

- 严重度：P2。证据级别：已复现。
- 位置：`core/session/recorder.go:188-208`。
- 触发条件：日志中有只覆盖历史前段的 `history/rewrite`，之后 `Sync` 再改写历史。仓库内只有 `Sync` 写该事件，且总是覆盖到末尾，因此需要宿主手写或导入；README 允许这种来源，`Validate` 也放行。
- 预期：`Sync` 之后 `DeriveMessages` 等于传入的 `messages`（`Sync` 的 godoc）。
- 实际：替代消息的序号大于排在它后面的原消息，`Surface{Start: entries[start].Seq, End: 末条.Seq}` 不再对应 `entries[start:]`。改首条时区间倒置，什么都没有替换，历史重复；改后续条时区间误含前面的替代消息，丢失一条。
- 复现：`TestR2SyncAfterMidRewrite`。

```
改首条：   期望 4 条 [改写 三 四 五]，实际 6 条，多出“三”“四”
改后续条：期望 4 条 [摘要 改写 四 五]，实际 3 条，丢失“摘要”
```

- 修复方向：区间取 `entries[start:]` 序号的最小值与最大值，并把 `start` 向前扩展，直到更早的条目都不落在区间内。

### core-session-r2-06 读到半截尾行时遇到并发修复，会拼出错误事件

- 严重度：P3。证据级别：已复现（用读取钩子固定交错次序）。
- 位置：`core/session/file.go` 的 `scan` 与 `Read`（读取不加锁）；`appendLocked` 的 `Truncate(end)` 后原位重写。
- 触发条件：文件带有崩溃留下的半截尾行；读取方读完半截内容、尚未读到 EOF 时，另一写入者截断并从同一偏移写入新批次。
- 预期：读取方得到旧的或新的完整内容。
- 实际：旧的半截前缀与新行的后半段拼成一行。本例恰好是合法 JSON，`Read` 不报错却返回不存在的事件类型；多数情况会报“会话文件损坏”。
- 复现：`TestR2ReadDuringTornTailRepair`。

```
seq=1 type=user/message
seq=2 type=tool/ressage      （实际写入的是 user/message）
```

- 修复方向：遇到不完整尾行后又读到换行时，从该行起点重读并比较；或读到半截尾行时取会话锁重读。

### core-session-r2-07 持有会话命名锁时 Delete 一直等待，且数据已删却返回错误

- 严重度：P3。证据级别：已复现。
- 位置：`core/session/file.go:494-506`、`file.go:509-532`。
- 触发条件：调用方用 `Store.Lock(ctx, id, name)` 排除写入者后调用 `Delete`，或仍有别的持有者。
- 预期：`Deleter` 只要求没有写入方继续追加，没有说明不能持有命名锁；`MemoryStore` 立即成功。
- 实际：`FileStore` 先删除数据，再逐个等待命名锁。`ctx` 无期限时一直阻塞；有期限时返回锁不可用错误，而会话已被删除。
- 反证检查：`management` 调用 `Delete` 时未持有会话锁，仓库内没有自锁路径，因此定为 P3。
- 复现：`TestR2DeleteWhileHoldingNamedLock`。

```
memory：耗时 0s；Delete err=<nil>；Read err=会话不存在
file：  耗时 1s；Delete err=持久运行锁不可用: context deadline exceeded；Read err=会话不存在
```

- 修复方向：清理命名锁时只尝试加锁，拿不到就保留该文件。

### core-session-r2-08 ShareGPT 导出丢失带工具调用的助手正文

- 严重度：P3。证据级别：已复现。
- 位置：`core/session/export.go:158-175`。
- 触发条件：助手消息同时有 `Content` 与 `ToolCalls`。
- 预期：README 称导出“模型最终看到的对话”；godoc 列出了为满足格式所做的合并，没有说明会丢弃正文。
- 实际：只输出 `function_call`，正文消失，且没有错误或提示。
- 复现：`TestR2ShareGPTKeepsToolCallText`，“我先查询订单状态”不在输出中。

```
{"conversations":[{"from":"human","value":"查订单"},{"from":"function_call","value":"{\"name\":\"lookup\",\"arguments\":{}}"},…]}
```

- 修复方向：ShareGPT 的一轮无法同时表示两者，应选定一种表示方式；若决定丢弃，写入 godoc 与 README。

### core-session-r2-09 README 对锁文件去留的说明与实现相反

- 严重度：P3（文档）。证据级别：已确认。
- 位置：`core/session/README_CN.md:74`（英文版相同）；`core/session/file.go:479-506`。
- 触发条件：按 README 判断 `Delete` 之后的目录内容。
- 实际与预期：README 称 `FileStore` 保留锁文件；godoc 与实现在非 Windows 平台删除会话锁与命名锁，已有测试 `TestFileStoreDeleteRemovesLockFile` 断言删除。
- 修复方向：改正两份 README。

## 存疑

- `appendLocked` 初始化时 `syncDir` 失败（`file.go:328-332`）会返回错误，但事件已写入且可读，不符合“要么全部写入要么不写入”。缺少的证据：该错误在支持的平台上能否实际发生，以及调用方是否把它当作结果未知。最短验证：注入 `syncDir` 错误后读取会话，并检查调用方的重试结果。

## 已排除

- `applyTxn` 前滚时不取会话锁：其他写入者持有会话锁后都先在 `recover` 中等待提交日志锁，不会同时写。
- 删除并重建会话后读位置缓存失效：`stillAt` 校验末行与序号，`sessiontest` 的 `testDeleteThenFork` 覆盖了等长重建。
- 删除锁文件后两个持有者同时持锁：`lockFile` 加锁后复核文件身份。
- `Data` 中含换行会破坏 JSONL：`RawMessage` 编码时被压缩，换行不会原样写入。
- `Validate` 按原始事件判断轮次交替，而退回可能撤销 `turn/start`：Builder 的 `OpenTurn` 同样使用原始事件，两者一致；未找到用有效事件调用它的代码。
- 退回与改写的检查点恢复（`activeEvents`）：嵌套退回、退回跨越改写、中止轮次逐一推演，结果与设计 §6 一致。
- 改写后 `Taint` 仍计入被替换的消息：偏保守，不会漏掉污点。
- 提交结果未知后 `Recorder` 持续返回序号冲突，直到重新打开：已有测试固定为约定行为。
- `Archived` 把文本相同的消息视为仍可见：文档已说明。
- `Recorder.Append` 返回的 `Time` 可能与持久化的值相差极小：未找到依赖两者相等的代码。
- 删除会话后，旧 `durableStore` 实例仍保留快照：`Deleter` 要求调用方保证没有写入方，属于调用方约定。

## 移交

无。r2-01 的后果在 `management`，但根因在 `FileStore`，由本目录修复。

## 与第一轮对比

盲审报告写完后才打开第一轮报告；以上“发现”各节在对比阶段没有改动，修正只写在本节，“结论”增加了两条对比结果。

| 第一轮编号 | 第二轮编号 | 归类 | 核实依据 |
|---|---|---|---|
| core-session-01（P1） | 无 | 第一轮独有·成立，P1 | 自写测试复现：`TestR2V01Archived` 只取回“甲”，缺“新输入”；端到端 `TestR2V01Builder` 用默认 `Keep` 连续六轮，“输入2、3、4”既不在对话中也取不回。`Archived`（`core/session/event.go:248-252`）只收集三种消息事件，而 `Sync` 改写时把新消息一并写入 `RewriteData`；Builder 先执行 PreStep 再同步日志（`builder/tool_events.go`）。`docs/design/MEMORY_DESIGN.md` §2.4 要求“能取回被摘要的原文”。盲审读过这两处但没有连起来看，属于漏报 |
| core-session-02（P2） | r2-04（P2） | 两轮一致，P2 | 同一根因。第一轮验证了返回旧快照，本轮验证了返回 `os.ErrNotExist`（第一轮注明未测的分支） |
| core-session-03（P2） | 无 | 第一轮独有·成立，P2 | `TestR2V03InvalidUTF8ID` 三种表现都复现：新实例报“会话文件头无效”；`AppendAll` 写进了替换字符命名的会话；快照重新打开后不存在。`validID` 只拒绝空串 |
| core-session-04（P2） | r2-03（P2） | 两轮一致，P2 | 同一位置、同一错误 |
| core-session-05（P2） | 无 | 第一轮独有·成立，P2 | `TestR2V05SharedDir` 两个方向都丢失已提交的数据。两个 `FileStore` 都使用 `<目录>/.txn`，批次记录都是带 `id` 的数组，互相解码不报错。未找到禁止共用目录的说明；仓库内没有这种用法 |
| core-session-06（P2） | r2-02（P2） | 两轮一致，P2 | 同一根因与表现 |
| core-session-07（P3） | r2-01（P2） | 两轮一致，取 P2 | 第一轮只记录了 `Fork` 与 `Read` 的表现。本轮追踪到 `management/session.go:375-379`：残余文件使会话创建被判为 `errSessionDiverged` 且不再重试，而返回 `ErrSessionNotFound` 时本可创建成功 |
| core-session-08（P3） | 无 | 第一轮独有·成立，P3 | `TestR2V08SystemUTF8`：同一提示词三次 `SyncSystem` 写了三条事件。`core/session/recorder.go:133` 用原文与 JSON 往返后的值比较 |
| core-session-09（P3） | r2-05（P2） | 两轮一致，取 P2 | 第一轮只有区间倒置、消息重复。本轮另复现了静默丢失一条未改动的消息；README 明确允许宿主手写或导入事件，且 `Validate` 放行。若维护者认为手写中段改写不受支持，可降为 P3 |
| core-session-10（P3） | r2-08（P3） | 两轮一致，P3 | 第一轮范围更大，还包含图片。`TestR2V10Images` 确认 `WriteOpenAI` 丢弃图片地址；`WriteShareGPT` 从代码看同样不含图片。以第一轮的范围为准 |
| 存疑：无锁 `Read` 与截断尾行并发 | r2-06（P3） | 存疑转为成立，P3；计入第二轮新增 | 按第一轮建议的最短步骤，在两次底层读取之间执行 `Append`，结果确定复现。后果比第一轮推测的更重：除误报损坏外，还可能不报错而返回内容错误的事件。自然触发的概率很低，第一轮 8783 次读取未出现 |

第一轮存疑项结论：1 条，成立（见上表最后一行）。

盲审独有各条的处理：

| 第二轮编号 | 归类 | 依据 |
|---|---|---|
| r2-06 | 第二轮新增，P3 | 第一轮仅列为存疑；汇总报告、总审计与项目纪要中没有取舍记录 |
| r2-07 | 改为已排除 | 第一轮已将其排除：调用方自己持锁属于自锁，等待受 `ctx` 约束，且 `Deleter` 要求先停止使用该会话。总审计 D-13 的推荐方向就是“删除时清理同前缀锁文件，逐个加锁后删”，等待是该修复的有意行为。复现结果属实，但不计为缺陷 |
| r2-09 | 第二轮新增，P3（文档） | 上述三份文档中没有记录。总审计 D-13 的修复改变了锁文件行为，README 没有同步 |

补充：

- 修复第一轮 01 时要注意 `recall_history` 按 `Seq` 翻页，同一改写事件中的多条消息共用一个 `Seq`（第一轮“移交”已指出，本轮同意）。
- 对比阶段的测试：同一草稿目录下的 `r2_verify_test.go`（`core/session`）与 `r2_builder_test.go`（`builder`），用同一个 `overlay.json`，命令为 `go test -overlay=<overlay.json> -count=1 -v -run '^TestR2V' ./core/session/ ./builder/`，输出在 `out2.txt`。
