# memory/memeval、memory/memorytest Bug 审核（第二轮）

## 结论

- 盲审：P0 0 条，P1 0 条，P2 4 条，P3 6 条，共 10 条，全部「已复现」；另有存疑 3 条。
- 对比后：第一轮 9 条全部成立（两轮一致 8 条，第一轮独有·成立 1 条，不成立 0 条，未定 0 条）；第二轮新增 3 条（03、07、09）。两轮合计 12 条：P2 5 条，P3 7 条。
- 最重要的三条：
  1. `memory-sub-r2-01`：抽取任务没有登记或停在待处理时，`Memory.Ingest` 无休眠地一直循环，评测卡死且没有报错。
  2. `memory-sub-r2-04`：`memorytest.RunIndex` 放过 5 种违反 `memory.Index` 契约的实现，其中有会让命名空间互相覆盖、互相删除的。
  3. `memory-sub-r2-03`：抽取已经成功，之后的反思或社区请求失败一次，整个 Case 就作废。

盲审说明：阶段一没有打开第一轮报告、项目纪要、提交历史，也没有查 claude-mem。会话中途压缩后，钩子自动注入了一批历史标题（各目录第二轮审核的进度，没有本目录的发现内容），已忽略。

复现方式：测试文件在仓库外，用 `-overlay` 注入。

- memeval：`/private/tmp/claude-501/s/907756126884/scratchpad/r2/memory-sub/memeval_r2_test.go`
- memorytest：`/private/tmp/claude-501/s/907756126884/scratchpad/r2/memory-sub/memorytest_r2_test.go`

```bash
D=/private/tmp/claude-501/s/907756126884/scratchpad/r2/memory-sub
GOWORK=off go test -count=1 -overlay=$D/memeval.json -run '^TestR2' ./memory/memeval/
GOWORK=off go test -count=1 -overlay=$D/memorytest.json -run '^TestR2(RunIndexAcceptsMutants|ContractControls|MutantsViolateContract)$' ./memory/memorytest/
GOWORK=off go test -count=1 -v -timeout 60s -overlay=$D/memorytest.json -run '^TestR2PurgeFailure$/^suite/^清空与进行中的写入$' ./memory/memorytest/
```

除 `TestR2RunIndexAcceptsMutants` 与 `TestR2ContractControls` 应当通过外，其余测试在当前代码上失败，即问题存在。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---:|---|---|
| `memory/memeval/dataset.go` | 262 | 是 | 02、05；存疑 1 |
| `memory/memeval/run.go` | 218 | 是 | 08 |
| `memory/memeval/score.go` | 266 | 是 | 06、07 |
| `memory/memeval/system.go` | 322 | 是 | 01、02、03、09；存疑 2 |
| `memory/memorytest/index.go` | 208 | 是 | 04 |
| `memory/memorytest/memorytest.go` | 231 | 是 | 10；存疑 3 |
| `memory/memeval/memeval_test.go` | 650 | 是（测试） | 用于判断既有行为是否有意为之 |
| `memory/memorytest/file_store_test.go`、`memory_index_test.go` | 21、12 | 是（测试） | 无 |

## 发现

### memory-sub-r2-01 任务没有登记或停在待处理时，Ingest 无休眠地一直循环

- 严重度：P2；证据：已复现
- 位置：`memory/memeval/system.go:174-186`
- 触发条件（两条路径，各自复现）：
  1. 命名空间数据达到 `MaxStateBytes`（默认 8 MiB）。`Enqueue` 按约定丢弃任务并返回 nil（`memory/job.go:119-122`），`Job()` 返回 `Job{}, false, nil`，循环丢弃了第二个返回值。
  2. `Configure` 给出的 `Background` 预算用尽。任务保持待处理，`Attempts` 一直是 0。
- 实际：状态既不是 `done` 也不是 `failed`，`Attempts` 为 0 又跳过 `sleep`，循环只能靠 ctx 结束。CLI 的 ctx 只响应中断信号，所以评测会卡住，没有任何提示。
- 预期：任务不存在、被丢弃或无法推进时返回错误。
- 复现：`TestR2IngestSpinsWhenJobDropped`（`MaxStateBytes: 1`）、`TestR2IngestSpinsWhenBudgetExhausted`（只给 1 次请求）。

```
--- FAIL: TestR2IngestSpinsWhenJobDropped (3.04s)
    found: "context deadline exceeded"
    Messages: 一直循环到测试超时才结束
--- FAIL: TestR2IngestSpinsWhenBudgetExhausted (3.00s)
    Messages: 一直循环到测试超时才结束
```

- 修复方向：检查 `Job()` 的第二个返回值，把不存在与 `JobDropped` 当作失败；一轮处理后任务仍待处理且次数没有增加时报错。
- 定级理由：自带 CLI 不设置这两项，默认上限 8 MiB 也不容易达到，因此没有定 P1。

### memory-sub-r2-02 同一 Case 中会话 ID 重复时，后一个会话不抽取也不报错

- 严重度：P2；证据：已复现
- 位置：`memory/memeval/system.go:169`（任务键用 `s.ID`）；`memory/memeval/dataset.go:69-82`（加载时不检查重复）
- 触发条件：`haystack_session_ids` 中有重复的 ID。
- 实际：第二次 `Enqueue` 因键已存在而不做事，`Job()` 返回第一次的 `done`，灌入「成功」。`Recent` 仍使用两段原文，方案之间的历史不一致。
- 预期：两段都抽取，或加载时报错（同一函数对数量不一致已经报错）。
- 复现：`TestR2DuplicateSessionIDSilentlySkipped`，召回只有「用户住在北京」，没有第二段的「上海」。

```
"...- [fact ... 2023-05-01 09:00:00] 用户住在北京" does not contain "上海"
Messages: 第二段会话没有抽取，也没有报错
```

- 修复方向：任务键加上区间（如 `会话/From/To`），或加载时拒绝重复 ID。
- 不确定处：没有核对公开数据集里是否真有重复 ID。

### memory-sub-r2-03 抽取成功后，反思等后续请求失败一次就作废整个 Case

- 严重度：P2；证据：已复现
- 位置：`memory/memeval/system.go:180-182`
- 触发条件：`ProcessPending` 在任务提交之后还会做反思、社区摘要等维护，它们的错误也从这里返回。反思在未反思经历的重要度累计达到阈值（默认 3.0）后触发，长对话中常见。
- 实际：任务已经 `done`，`Ingest` 仍直接返回错误；设置了 `Stores` 时还会删除已灌入的目录（`system.go:133-138`）。抽取失败却会退避重试（`system.go:172` 的注释），两者处理相反。
- 预期：按任务状态判断是否继续，维护失败时退避重试，次数用尽再报错。
- 复现：`TestR2TransientReflectionErrorAbortsCase`，反思第一次返回的内容不是 JSON（含一次修正请求），之后恢复正常。

```
--- FAIL: TestR2TransientReflectionErrorAbortsCase (0.05s)
    Received unexpected error: 记忆模型没有返回 JSON
    Messages: 反思调用 2 次
```

- 修复方向：先取任务状态；维护错误计入重试，不立即返回。

### memory-sub-r2-04 RunIndex 放过 5 种违反 Index 契约的实现

- 严重度：P2；证据：已复现
- 位置：`memory/memorytest/index.go:99-116、127-141、157-175、189-199`
- 契约：`memory/index.go:14-32` 规定各方法只作用于精确命名空间、「Search 先过滤再取 k 个」、`Score` 为余弦相似度；`memory/README.md:122` 要求自行实现者用 `RunIndex` 验证契约。
- 下列变异全部通过 `RunIndex`，但各有一个直接的契约检查失败：

| 变异 | 漏检原因 | 后果 |
|---|---|---|
| 先取 k 个再过滤命名空间与维度 | 混合场景的用例都用 k=5，数据只有 2–3 条 | 其他租户的向量占满名额，召回变少或为空 |
| 只按 ID 作键，命名空间之间互相覆盖 | 精确命名空间用例的三个 ID 各不相同 | 一个租户的写入抹掉另一个租户的向量 |
| `Delete` 忽略命名空间 | 删除用例只有一个命名空间 | 删除影响其他租户 |
| 命名空间用 `/` 拼接 | 没有 `["t/alice"]` 与 `["t","alice"]` 的对照 | 两个命名空间互相可见 |
| 丢掉负余弦的结果 | 用例只有 0 与 1 两种分数 | 结果缺失，分数契约没有验证 |

- 复现：`TestR2RunIndexAcceptsMutants` 全部通过（套件漏检）；`TestR2MutantsViolateContract` 5 个子用例全部失败；对照 `TestR2ContractControls` 通过，说明检查本身对 `MemoryIndex` 与不带变异的实现成立。

```
ok   github.com/kart-io/goagent/memory/memorytest   0.382s   （AcceptsMutants 与 ContractControls）
--- FAIL: TestR2MutantsViolateContract
    先取k个再过滤命名空间与维度：expected []string{"b"}     actual []string{}
    ID跨命名空间互相覆盖：      expected []string{"same"}  actual []string{}
    Delete不看命名空间：        expected []string{"same"}  actual []string{}
    命名空间用斜杠拼接：        Should be empty, but was [x]
    丢掉负余弦：                expected []string{"neg"}   actual []string{}
```

- 修复方向：把 `r2Contracts` 中的 5 个检查加入套件。

### memory-sub-r2-05 Sample 的保底名额又参与余数分配，小题型多拿一个

- 严重度：P3；证据：已复现
- 位置：`memory/memeval/dataset.go:220-234`
- 触发条件：某题型的精确名额小于 1，且小数部分较大。
- 实际：甲 55、乙 36、丙 9，共 100 题抽 10 题，得到 5/3/2。丙从 0.9 提到 1 后，仍以 0.9 的余数再得一个。
- 预期：注释写明用最大余数法，名额与题数成正比，应为 5/4/1。
- 复现：`TestR2SampleLargestRemainder`。

```
expected: map[string]int{"丙":1, "乙":4, "甲":5}
actual  : map[string]int{"丙":2, "乙":3, "甲":5}
```

- 修复方向：提到保底值的题型，余数记为 0。

### memory-sub-r2-06 证据召回率按次数合并，不是先按题平均

- 严重度：P3；证据：已复现
- 位置：`memory/memeval/score.go:158-177`
- 触发条件：`Repeats` 大于 1，且有 Case 在部分轮次失败，各题轮数不同（`Run` 会保留部分结果）。
- 实际：q1 跑 1 轮命中，q2 跑 3 轮都没命中，召回率 0.25；同一行的准确率按题平均，为 0.5。
- 预期：`Row` 的注释规定「以题目为单位：每道题先在各轮间取平均，再在题目间平均」，应为 0.5。
- 复现：`TestR2EvidenceRecallUnit`。

```
Max difference between 0.5 and 0.25 allowed is 1e-09, but difference was 0.25
```

- 修复方向：累加 `hits/evidence`，再除以有证据的题数。

### memory-sub-r2-07 没有可计入的题时，报告显示证据召回率 0.0%

- 严重度：P3；证据：已复现
- 位置：`memory/memeval/score.go:175-177、257-259`
- 触发条件：分组中没有计入召回率的题。弃答题一律不计入，所以每个「（弃答）」行都是这样。
- 实际：显示 `0.0%`，与「全部没有召回」无法区分。
- 预期：`run.go:47` 写明没有证据会话的题不计入召回率，这里应显示为「无」或 `-`。
- 复现：`TestR2ReportNoEvidenceShownAsZero`。

```
| a | t（弃答） | 1 | 100.0% | 21%–100% | 100%–100% | 0.000 | 0.0% | 0 |
```

- 修复方向：`Row` 增加有证据的题数，为 0 时显示 `-`。

### memory-sub-r2-08 ctx 取消时，已发生的 Case 错误全部丢失

- 严重度：P3；证据：已复现
- 位置：`memory/memeval/run.go:105-108`
- 触发条件：有组合失败，之后运行被取消（如 Ctrl-C）。
- 实际：只返回 `context canceled`。
- 预期：注释写明「返回的错误合并了所有失败组合」。
- 复现：`TestR2CancelDropsCaseErrors`，先前的「磁盘已满」不在错误链中，得到 `context canceled`。
- 修复方向：`errors.Join(ctx.Err(), errors.Join(errs...))`。

### memory-sub-r2-09 Recent 只剩 1 个字符时，把空内容的会话算作证据来源

- 严重度：P3；证据：已复现
- 位置：`memory/memeval/system.go:78-85`
- 触发条件：放完较新的会话后预算恰好剩 1 个字符。
- 实际：较早的会话只取到末尾的换行，仍列入 `Sessions`；若它是证据会话，就算作命中。
- 预期：`Retrieved.Sessions` 是「上下文内容所依据的会话 ID」，没有正文就不应列入。
- 复现：`TestR2RecentCountsEmptyTailAsEvidence`。

```
[]string{"s2", "s1"} should not contain "s1"
上下文 "\n\n[2023-05-02 09:00:00]\nuser: 今天天气不错\n" 中没有 s1 的任何文字
```

- 修复方向：截取后去掉空白为空时不加入。

### memory-sub-r2-10 清空用例提前失败时，写入协程不再停止

- 严重度：P3；证据：已复现
- 位置：`memory/memorytest/memorytest.go:204-222`
- 触发条件：被测后端的 `Purge` 返回错误。
- 实际：`require.NoError` 让用例在 `stop.Store(true)` 之前退出，写入协程没有别的停止条件，会在测试进程余下时间里继续写后端，并使 `TempDir` 清理失败，给出误导性的第二个错误。
- 预期：用例退出时协程随之停止。
- 复现：`TestR2PurgeFailure`，用协程栈统计。

```
memorytest.go:219: Received unexpected error: 磁盘已满
testing.go:1619: TempDir RemoveAll cleanup: unlinkat ...: directory not empty
后端保留=false，再等 2s 后仍在运行的写入协程：1
后端保留=true，再等 2s 后仍在运行的写入协程：2   （含上一次遗留的 1 个）
```

- 修复方向：用可取消的 ctx，并在 `t.Cleanup` 中取消和等待协程。

## 存疑

1. **LOCOMO 证据字段含多个引用时只取第一个会话**（`dataset.go:161-166`）。行为已用 `TestR2LoCoMoEvidenceFormats` 确认：`"D8:6; D9:17"` 只得到 `session_8`，`"D9:1 D4:4 D4:6"` 只得到 `session_9`，`"D:11:26"` 得到不存在的 `session_`，`"D08:6"` 得到 `session_08`。缺的证据：官方 `locomo10.json` 是否真有这些写法（我只有印象，按规程没有联网）。最短验证：在本地数据集上列出不匹配 `^D[1-9][0-9]*:[0-9]+$` 的 `evidence`。
2. **Memory 会召回提问日期之后的会话，Recent 会排除**（`system.go:70` 对比 `system.go:160`）。行为已用 `TestR2MemorySeesFutureSessions` 确认。缺的证据：数据集中是否有晚于 `question_date` 的会话，以及文档是否要求两者一致。最短验证：在本地数据集上统计这类会话。
3. **「清空与进行中的写入」不保证写入与清空真的重叠**（`memorytest.go:204-221`）。协程可能在两次 `Purge` 之后才开始写，用例仍会通过。没有构造出因此漏检的后端。

## 已排除

- **`Run` 发现不了不互斥的 `Lock`**：排除。根与作用域的 `Lock` 都改为空操作后，连续 3 次运行，「修订号冲突」与「并发写入不丢失」每次都失败（`TestR2RunCatchesNoLock`）。
- **`Compare` 把同一题的多轮当作独立样本**：排除。`TestR2RepeatsInflateSignificance` 中 1 道题重复 10 轮得到 p = 0.002，但按同一轮同一道题配对是 `MEMORY_DESIGN.md` §6 写明的方法；在 `Pair.P` 注释的「两者实际无差别」假设下，各轮的胜负仍是独立的对半概率，计算正确。它不能说明结论可推广到其他题目，这属于方法取舍。
- **两个 `Recent` 配置不同却同名，汇总时合并**：排除。行为存在（`TestR2SameNameSystemsMerged`），但各处都以名称标识方案，文档没有承诺支持同名，CLI 也造不出两个不同的 `recent`。
- **`Wilson` 与符号检验在空集、n=0 时得到 NaN**：排除。分组至少有一道题；`signTest` 对 n=0 返回 1。
- **`Sample` 分配余数时死循环**：排除。只有 `n < total` 时才进入，总有题型未满。
- **LOCOMO 忽略图片说明、`speaker_a` 解析失败不报错**：排除。没有文档承诺。
- **`Run` 不验证 `RemoveScope`、租约等存储层行为**：排除。`MEMORY_G1_STORAGE.md:937` 写明由其他测试覆盖。

## 移交

无。

## 与第一轮对比

第一轮报告：`docs/reviews/bug-hunt/memory-sub.md`。盲审部分写完后才打开，下面的更正不改动盲审原文。

| 第一轮编号 | 第二轮编号 | 归类 | 核实依据 |
|---|---|---|---|
| memory-sub-01（P2） | 01（P2） | 两轮一致 | `system.go:174-186` 忽略 `Job()` 的第二个返回值。第一轮「只读代码、未复现」的后台预算路径，本轮已复现（`TestR2IngestSpinsWhenBudgetExhausted`）；`JobDropped` 路径两轮都没有复现 |
| memory-sub-02（P2） | 04（P2） | 两轮一致 | 第一轮的 4 种错误实现本轮都独立构造并通过套件；本轮另加「丢掉负余弦」 |
| memory-sub-03（P2） | 02（P2） | 两轮一致 | `system.go:169` 以 `s.ID` 为键，加载时不校验重复。公开数据集是否有重复 ID，两轮都没有验证 |
| memory-sub-04（P2，跨 Case 为 P3） | 已排除项「两个 `Recent` 配置不同却同名」 | 第一轮独有·成立 | 盲审的排除理由不足，更正为成立：`Recent.Runes` 是公开字段而 `Name()` 固定，`Row` 的注释又写明是「一个 System」的汇总。`TestR2P2SameNameSystems`：一对一错的两个方案合成一行 50.0%，比较表为空。`TestR2P2SameQuestionIDAcrossCases`：两个 Case 的同名题只计 1 题。内置加载器与 CLI 不触发 |
| memory-sub-05（P3） | 存疑 1 | 两轮一致 | 盲审确认了行为，只缺真实数据。本轮在本机的 `locomo10.json` 上核实：1986 题中有 4 题漏掉证据会话（conv-26/37、conv-49/31、conv-49/38、conv-49/46），与第一轮相同。conv-43/18 的 `D:11:26` 产生 `session_`，漏掉 `session_11`；conv-42/88 的 `D` 被忽略。存疑 1 由此转为成立，P3 |
| memory-sub-06（P3） | 05（P3） | 两轮一致 | `dataset.go:220-234`，两轮用不同数据各自复现 |
| memory-sub-07（P3） | 08（P3） | 两轮一致 | `run.go:105-107` |
| memory-sub-08（P3） | 06（P3） | 两轮一致 | `score.go:158-177` 与 `Row` 的注释不符 |
| memory-sub-09（P3） | 10（P3） | 两轮一致 | `memorytest.go:204-222`；本轮用协程栈确认协程仍在运行。第一轮所说「一直返回冲突时用例挂起」，读代码成立（第 206 行的条件），两轮都没有复现 |
| 无 | 03（P2） | 第二轮新增 | 第一轮报告、`BUG_HUNT_REPORT.md`、合并审核报告与项目纪要中没有相同记录，也没有记为有意取舍 |
| 无 | 07（P3） | 第二轮新增 | 同上 |
| 无 | 09（P3） | 第二轮新增 | 同上。第一轮「`Recent` 的字符预算计算正确」说的是字数，与来源会话的归属不冲突 |

第一轮存疑项的结论：

- **存疑 1（提问日期之后的会话）**：仍为存疑，与本轮存疑 2 相同。两轮都确认了行为：`Recent` 排除，`Memory` 不排除。LOCOMO 的提问日期取最后一个会话，不会触发；本机没有找到 LongMemEval 数据文件，无法确认真实数据是否触发。

复现说明的更正：

- 盲审中「其余测试失败即问题存在」说得过宽。`TestR2MemorySeesFutureSessions` 对应存疑 2；`TestR2RepeatsInflateSignificance` 对应已排除项，失败不代表有问题；`TestR2RunCatchesNoLock` 失败说明套件正常工作。
- 阶段二新增 `/private/tmp/claude-501/s/907756126884/scratchpad/r2/memory-sub/memeval_phase2_test.go`，已加入同一个 `memeval.json`，可单独运行：

```bash
GOWORK=off go test -count=1 -v -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/memory-sub/memeval.json -run '^TestR2P2' ./memory/memeval/
```

不注入复现测试时，两个包现有的测试全部通过。

## 主会话复核

- 两个包的复现测试全部重跑，除 r2-10 外与报告一致。真实 `locomo10.json` 的 4 题统计没有重跑，采信报告（两轮各自得到同样的题目）。
- **r2-10 收窄**：报告记录“后端保留=false，2 秒后仍有 1 个写入协程”，我用同一命令重跑 5 次（含一次全量），2 秒后均为 0。用例目录随 `TempDir` 删除后，协程的写入一般会出错并退出；后端数据不随用例删除（如数据库后端）时，5 次都仍有 1 个协程在运行。因此“协程一直不停”只对后者稳定成立，前者取决于时序。根因（`memorytest.go:204-222` 提前退出时不停止协程）不变，仍为 P3。
- r2-03 已对读 `system.go:172-186` 与 `memory/worker.go:53-57`：`ProcessPending` 写明任务自身的失败不作为返回错误，返回的错误来自维护与索引，`Ingest` 却据此直接放弃，同意计入 P2。
- 统一口径：成立 12 条（P2×5、P3×7），两轮一致 8，第一轮独有成立 1，否定 0，新增 3。存疑仍留 2 条：提问日期之后的会话（与第一轮存疑 1 相同）、清空用例不保证写入重叠。
