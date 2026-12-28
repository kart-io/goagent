# memory Bug 审核（第二轮）

## 结论

- 盲审发现 9 条：P0 0，P1 4，P2 4，P3 1，全部已复现。存疑 3 条。
- 对比后成立 11 条：P1 3（01、02、第一轮 memory-02），P2 6（03、04、05、07、08、第一轮 memory-05），P3 2（09、10）。
- 对比归类：两轮一致 4，第一轮独有成立 2，不成立 0，未定 0；第二轮新增 5（02、05、08、09，以及由第一轮存疑转成立的 10）。盲审的 06 在对比阶段改列已排除，03、04 改按 P2 计。以下“发现”一节保留盲审原文，更正只写在“与第一轮对比”。
- 问题集中在两处：回退恢复（取代链只能恢复一层）与删除承诺（物理擦除、向量清理依赖后续写入或一次性登记）。
- 范围：`memory/*.go` 的 32 个非测试文件，不含 `memeval`、`memorytest`。测试与设计文档只按需查阅。
- 复现方式：`go test -overlay=<草稿目录>/overlay.json -run '^TestR2' -v ./memory/`，未改动仓库代码。草稿目录 `/private/tmp/claude-501/s/907756126884/scratchpad/r2/memory`，测试文件 `zz_r2_test.go`、`zz_r2b_test.go`。
- 盲审披露：开始时执行过一次 `git log --oneline | head -3`（只见三条提交标题）与 `ls docs/reviews`（只见文件名）；会话压缩后，钩子自动注入了 claude-mem 的时间线标题（只提到第一轮审核活动，没有 memory 包的结论）。未主动查询历史记忆，阶段一未打开第一轮报告。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| memory.go | 1033 | 是 | 01、05、06 |
| state_head.go | 590 | 是 | 03 |
| state_tx.go | 367 | 是 | 03 |
| durable_state.go | 369 | 是 | 02 |
| job.go | 424 | 是 | 02、04、07 |
| worker.go | 1132 | 是 | 07、08、09 |
| graph.go | 514 | 是 | 08（写入次序） |
| scope.go、access.go、shared.go | 126、178、68 | 是 | 未发现 |
| record.go、errors.go、cache_version.go | 237、10、54 | 是 | 未发现 |
| state_codec.go、state_cache.go | 379、163 | 是 | 未发现 |
| cascade.go、rewind.go | 610、121 | 是 | 未发现 |
| derivation.go、derivation_worker.go、background_budget.go | 59、196、252 | 是 | 未发现 |
| deletions.go、erase.go、migrate.go | 58、69、292 | 是 | 未发现 |
| indexing.go、index.go | 360、144 | 是 | 未发现（04、06 的修补入口在此） |
| community.go | 371 | 是 | 未发现 |
| recall.go、recall_index.go、rank.go、list.go | 591、341、216、155 | 是 | 未发现 |
| tools.go、builder_contract.go | 345、128 | 是 | 未发现 |

## 发现

### memory-r2-01 一次回退撤销多次取代时，最早的事实不恢复（P1，已复现）

- 位置：`memory/memory.go:810-828`（记录），`memory/memory.go:838-854`（关系）。
- 触发：A 被 B 取代、B 被 C 取代，`Rewound` 一次退掉 B 与 C 所在的轮次；或 update 链 A←B←C 中只退掉 B 的会话（C 的来源含 B 的轮次，也随之失效）。
- 实际：B 已是 superseded，不是有效记录，因此不会改为 rewound；恢复 A 的条件是取代者的原因为 rewound（`:822`），于是 A 保持 superseded，三条事实全部失效。关系同形：条件 `before[e.SupersededBy]`（`:840`）要求取代者在回退前有效，B 的关系不满足。
- 预期：`Rewound` 的 godoc 为“恢复只被它们取代的旧记录与旧关系……不会带走更早轮次的事实”。把同样的回退分两步做，结果正确，说明一步的结果不是取舍。
- 复现：`TestR2RewindSupersessionChain`、`TestR2RewindMiddleOfUpdateChain`、`TestR2RewindEdgeChain`。

```text
--- FAIL: TestR2RewindSupersessionChain/update/分1次回退       expected: ["用户住在上海市区"]  actual: []string(nil)
--- PASS: TestR2RewindSupersessionChain/update/分2次回退
--- FAIL: TestR2RewindSupersessionChain/invalidate/分1次回退   actual: []string(nil)
--- PASS: TestR2RewindSupersessionChain/invalidate/分2次回退
--- FAIL: TestR2RewindMiddleOfUpdateChain                      actual: []string(nil)
--- FAIL: TestR2RewindEdgeChain/分1次回退   用户住在上海 valid=false reason=superseded
--- PASS: TestR2RewindEdgeChain/分2次回退   用户住在上海 valid=true
```

- 修复方向：来源被退回的 superseded 记录也改为 rewound；恢复时沿 `SupersededBy` 找到第一个未被退回的取代者，全链都被退回才恢复。关系按同一规则处理。

### memory-r2-02 遗忘后命名空间不再写入时，明文不按 EraseWithin 擦除（P1，已复现）

- 位置：`memory/durable_state.go:199-204`（压缩的唯一调用点，在 `mutate` 之后），`memory/job.go:360-403`（`Maintain` 不检查压缩条件）。
- 触发：`Forget` 提交后，该命名空间没有后续写入；`Maintain` 与 Worker 照常运行。
- 实际：`ErasePending` 已置位，但只有再次对该命名空间调用 `mutate` 才会检查时限。配置了索引时，索引登记的 `settle` 会带来一次检查，但第一轮维护在时限之前到来并移除登记，之后不再检查。没有配置索引与 `OnErase` 时连这一次也没有。
- 预期：`docs/design/MEMORY_GOVERNANCE.md:46` 与 `Config.EraseWithin` 承诺旧内容在默认 5 分钟内物理擦除；`MEMORY_G1_INCREMENTAL.md` 4.2 写明压缩“由 `Maintain` 或 Worker 执行”。
- 复现：`TestR2EraseDeadlineIdleNamespace`，默认压缩参数，41 条记录。

```text
遗忘后 ErasePending=2027-01-15 16:00:00 覆盖层=3480 基础=120618
Messages: 遗忘 30 天、维护 60 轮之后，基础快照仍有明文
--- FAIL: TestR2EraseDeadlineIdleNamespace
```

- 修复方向：登记待擦除的作用域，由 `Maintain` 到期执行 `compact`，成功后再移除登记。

### memory-r2-03 压缩期间提交的遗忘丢失擦除标记（P1，已复现）

- 位置：`memory/state_tx.go:71-94`（按当前旧基础快照判断 `inBase`），`memory/state_head.go:495-507`（切换时按 `kept.erasing()` 重算 `ErasePending`）。
- 触发：记录只在覆盖层中；`compact` 已把它写入新基础快照、尚未切换 head 时提交 `Forget` 或删除。
- 实际：旧基础快照中没有该键，`Erase` 不置位；切换后 `ErasePending` 为零，而新的活动快照含明文。即使之后持续有写入，时限也不再生效，只有字节数或项数达到阈值才会清除。
- 预期：同 02；设计 4.2 第 4 步要求“`erase_pending_since` 按剩余覆盖层重新计算”，应以新基础快照为准。
- 复现：`TestR2ForgetDuringCompaction`，在槽位保存成功后调用 `Forget`，其后三天每天写入并维护。

```text
压缩期间遗忘=false  ErasePending=2027-01-15 16:00:00   PASS
压缩期间遗忘=true   ErasePending=0001-01-01 00:00:00   FAIL  三天后快照中仍有已遗忘的明文
```

- 修复方向：`switchBase` 对保留的变更按新基础快照重新标记 `Erase`（键在新快照中，且为删除或内容已清空）。

### memory-r2-04 维护的 Reindex 失败一次，索引修补登记就丢失（P1，已复现）

- 位置：`memory/job.go:382-389` 与 `:396-398`，未配置 `Background` 时。
- 触发：`Forget` 或任务提交后索引写入失败并登记，下一轮 `Maintain` 时索引或嵌入服务仍不可用。
- 实际：登记先移除、再执行 `Reindex(false)`，失败后没有重新登记；定期 Reindex 只覆盖有登记的命名空间。被遗忘记录的向量留在索引中，缺失的向量也不再补写。
- 预期：`MEMORY_G1_STORAGE.md:585` 为“登记让 `Maintain` 清除残留”；`worker.go:55` 为“缺失的向量登记由维护补齐”。先移除登记是为了不漏掉并发的 Forget，不是为了放弃失败的修补。配置 `Background` 的路径在成功后才移除登记。
- 复现：`TestR2MaintainLosesIndexRepair`。

```text
维护失败一次后仍有登记=false
Should be empty, but was [x#1.1#e3b0c44298fc]   索引恢复后维护 10 轮，被遗忘记录的向量仍在
```

- 修复方向：`Reindex` 失败时重新登记，或与 `Background` 路径一样在成功后按版本复核再移除。

### memory-r2-05 已被退回的轮次的记录在之后的回退中复活（P2，已复现）

- 位置：`memory/memory.go:816-827`。
- 触发：b 会话的记录 B 被 c 会话的 C 否定；先退回 b，再退回 c。
- 实际：退回 b 时 B 是 superseded，状态与来源都不变；退回 c 时只核对本次的 `sessionID/to`，不查已有的回退标记，B 恢复为有效，更早的 A 反而不恢复。
- 预期：godoc 为“退回的轮次不再留下记忆”。
- 复现：`TestR2RewoundRecordComesBack`，expected `["用户住在上海市区"]`，actual `["用户住在上海市区杭州"]`。
- 修复方向：与 01 相同，退回时把来源被退回的 superseded 记录也标为 rewound。

### memory-r2-06 Rewound 不登记索引修补，恢复的记录可能一直没有向量（P2，已复现）

- 位置：`memory/memory.go:859-885`。
- 触发：`Rewound` 提交后嵌入或索引写入失败，或进程崩溃。
- 实际：没有 `queueIndex` 登记；重复调用 `Rewound` 时没有可恢复的记录，也不会补写。恢复的记录缺向量，失效记录的向量残留。
- 预期：`MEMORY_G2_DERIVATION.md:189` 要求“本次提交会删除或新增向量时，在 queue 分片中登记 `queueIndex`……推广到所有调用 `settle` 的路径”。
- 复现：`TestR2RewoundIndexNotRepaired`。

```text
回退前 [b#2.1#…]   有登记=false   维护 10 轮并重复 Rewound 后 [b#2.1#…]   （应只有 a 的键）
```

- 修复方向：在 `withBeforeSave` 中登记 `queueIndex`，与 `Forget` 相同。

### memory-r2-07 预算池冻结期间 Run 不间断空转（P2，已复现）

- 位置：`memory/worker.go:45-49`、`:152`，`memory/job.go:217-220`。
- 触发：`Background` 的父预算池被 `Freeze`，且有待处理的抽取任务。
- 实际：任务保持待处理，`processEntry` 仍返回任务数且无错误，`Run` 把等待时间设为 0。冻结期间持续加锁、读 16 个队列分片并保存心跳。
- 预期：`background_budget.go:73` 为“下一轮照常重试”，轮次间隔应为 `DefaultMemoryWorkerInterval`（2 秒）。
- 复现：`TestR2RunSpinsWhileFrozen`，`2 秒内轮次（心跳）=196 模型调用=0`。
- 修复方向：只有任务状态有进展时才立即进入下一轮。

### memory-r2-08 同一任务先 noop 后取代同一条记录时，关系写入即失效（P2，已复现）

- 位置：`memory/worker.go:692`、`:757-764`，`memory/worker.go:608-609`。
- 触发：一轮抽取两条候选，第一条对已有记录 X 判为 noop，第二条对 X 判为 update；关系的 `from` 指向第一条。
- 实际：noop 映射到 X 的引用，随后 X 被取代，`transferOrigins` 在 `writeRelations` 之前运行，搬不到新关系。新关系以已失效的 X 为依据，级联后为 underived。
- 预期：设计要求 update 时“目标的派生与名称来源各追加一条指向新记录的副本”，合并更新不使图谱流失。
- 复现：`TestR2NoopThenUpdateLosesRelation`，`edge valid=false reason=underived`，合并记录“用户住在上海浦东”有效。
- 修复方向：写关系前把 `existing` 中已被 update 取代的引用改为取代者。

### memory-r2-09 JSON 修正回复沿用首次解析残留的字段（P3，已复现）

- 位置：`memory/worker.go:1094-1118`（`chatJSON`）。
- 触发：首次回复语法合法但有字段类型错误，解析部分写入后报错；修正回复省略了某些可选字段。
- 实际：两次解析使用同一个 `out`，省略的字段保留首次的值。
- 预期：结果只取自修正后的完整回复。
- 复现：`TestR2RepairKeepsStaleFields`，修正回复只有 `kind` 与 `content`，结果为 `{Kind:fact Content:新 Keywords:[错] Importance:0.9}`。
- 修复方向：每次解析使用新的零值，成功后再赋给 `out`。

## 存疑

- D1 普通失败没有退避：`TestR2RetryBurst` 显示模型不可用时，1 秒内用完 3 次尝试，任务变为 failed。文档只写按 `JobAttempts` 重试，没有约定间隔，派生任务则有退避。缺少契约依据；最短验证：向维护者确认短暂故障是否应导致整轮记忆丢失。
- D2 补录旧会话时，被取代的关系可能立即被删除：`graph.go:498` 的 `InvalidAt` 取对话时间，`Prune`（`memory.go:966`）按它计算保留期。用 2023 年的轮次运行 `TestR2RewindEdgeChain` 时，被取代的关系在同一轮即被删除，回退后没有可恢复的关系。`InvalidAt` 为对话时间是设计所定，保留期是否应按处理时间计没有写明。
- D3 任务提交后、登记索引修补前崩溃：`worker.go:629-631` 在提交后才登记，窗口内崩溃会留下缺失的向量。代码注释说明了不持锁的理由，没有说明崩溃窗口；未做故障注入。最短验证：在 head 保存后让进程上下文中断，重启后运行 `Maintain`。

## 已排除

- 钉住的记录也会因 TTL 过期：`Retention.TTL` 按类别定义，只有未列出的类别不过期，钉住只豁免容量淘汰。
- 空闲命名空间不执行 `Prune`：`memory/README.md:96` 写明“Worker 处理完一批任务后执行”，宿主可自行调用。
- `Config.Communities` 为假时 `RefreshCommunities` 不做事：README 只在该项为真时描述手动执行。
- 排他关系与已有的相同有效关系重合时，不使其他客体失效：设计只在“出现新客体”时处理。
- 工具参数 `k`、`importance` 为 `json.Number` 时按 0 处理：`toolargs.Parse` 对可精确表示的数字给出 float64，常规取值不受影响。
- 新实体 ID 与已改名实体相同时并入该实体：同一类型与名称的稳定 ID 本就表示同一对象，未找到错误结果的可达路径。
- 覆盖层合并保留擦除标记、旧槽位复用、`Purge` 加锁次序、共享读集与当前授权取交集、List 游标、索引键解析、两阶段迁移、擦除登记到期重做、PageRank、`Hydrate` 版本核对：逐项核对，未发现问题。

## 移交

无。

## 与第一轮对比

第一轮报告：`docs/reviews/bug-hunt/memory.md`（发现 6 条，存疑 2 条）。补充复现在 `zz_r2c_test.go`。

| 第一轮编号 | 第二轮编号 | 归类 | 核实依据 |
|---|---|---|---|
| memory-01（P1） | 01 | 两轮一致 | 位置、机制与定级相同。第一轮的关系形态只读码，本轮由 `TestR2RewindEdgeChain` 复现；本轮另复现“只退中间一环”的形态 |
| memory-02（P1） | 存疑 D1 | 第一轮独有·成立 | 盲审看到同一行为，但因没有约定重试间隔列为存疑，未计入发现。`worker.go:45-49` 对失败任务取 `wait=0`，`TestR2RetryBurst` 1 秒内 3 次用完；`job.go:93-100` 使同一 Key 不能重新登记。`CHANGELOG.md:1035` 写明可重试错误照旧重试，零间隔使这一重试对短暂故障无效。默认配置即可触发且丢失整轮记忆，取 P1。没有文档明文承诺间隔，这是依据中的弱点 |
| memory-03（P2） | 03（P1） | 两轮一致 | 机制相同。严重度取第一轮的 P2：需要遗忘恰好落在压缩写槽位的窗口内，且之后达到普通压缩阈值时仍会清除 |
| memory-04（P2） | 04（P1） | 两轮一致 | 机制相同。严重度取 P2：需要连续两次索引失败，残留向量不会被召回采用，缺失向量可由手动 `Reindex` 补齐。`docs/guides/MEMORY_RUNTIME_CN.md:30` 的“索引更新失败保留修补队列”是补充的契约依据 |
| memory-05（P2） | 无 | 第一轮独有·成立 | `indexing.go:331-334` 遇首个错误即返回。自写 `TestR2S2ReindexBlocked` 对照：超长记录 ID 为 a 时，三次 `Reindex` 后索引为空；为 z 时，排在前面的 m 有向量。维持 P2。第一轮报告所印代码重复定义了 `bhLimited.Embed`，照抄不能编译，不影响结论 |
| memory-06（P2） | 07 | 两轮一致 | 位置、机制与定级相同，轮数 199 与 196 |

### 第二轮新增

查重范围为 `BUG_HUNT_REPORT.md`、`GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md`、`doc/项目纪要-costa.md`，以下各条均无对应记录。

| 编号 | 定级 | 说明 |
|---|---|---|
| memory-r2-02 | P1 | **第二轮新增**。与 memory-03 不同：这里标记正确，但没有写入就没有人执行到期压缩，无需并发窗口 |
| memory-r2-05 | P2 | **第二轮新增**。与 01 同在 `Rewound` 的恢复规则，结果相反：不该恢复的恢复了 |
| memory-r2-08 | P2 | **第二轮新增** |
| memory-r2-09 | P3 | **第二轮新增** |
| memory-r2-10 | P3 | **第二轮新增**（第一轮存疑 1 转成立），见下 |

### memory-r2-10 实体改名后，原名的新实体并入旧实体（P3，已复现）

- 位置：`memory/graph.go:221`（ID 由类型与名称派生）、`memory/graph.go:399-416`（按 ID 取到已有实体）。
- 触发：“王小明”与“王小明经理”判为同一人；遗忘提供“王小明”的记录，实体只剩“王小明经理”，ID 不变；之后再出现“王小明”，模型判为不同的人。
- 实际：新实体的 ID 与旧实体相同，“王小明”成为旧实体的别名，新关系记在“王小明经理”名下。
- 预期：`resolveEntities` 的 godoc 与 `MEMORY_DESIGN.md:137` 规定只有判为重复时名称才并入别名，否则新建。
- 复现：`TestR2S2EntityIDCollision`。

```text
遗忘后   person name=王小明经理 aliases=[] 原ID=true
第三轮后 person name=王小明经理 aliases=[王小明] 原ID=true
关系 "王小明负责朱雀" 主体为原ID=true valid=true
expected: 2  actual: 1   判为不同对象，应为两个实体
```

- 修复方向：新建实体时，若派生的 ID 已被名称不相交的实体占用，改用带序号的 ID。

### 对盲审结论的更正

- **memory-r2-06 改列已排除**：行为属实，但 `MEMORY_G2_DERIVATION.md:549`（第 14 节，实施与设计不同之处）写明“只有 `Forget` 在 `beforeSave` 登记……提交后失败时由 `Reindex` 修复”，属已声明的取舍。盲审引用的 `:189` 与 `:477` 是被它修改的设计条文，三处文字仍相互矛盾，建议维护者统一。
- **存疑 D3 改列已排除**：同一出处，提交后、登记前崩溃留下的缺失由 `Reindex` 修复。
- **存疑 D1**：按 memory-02 计为成立。**存疑 D2** 维持存疑。
- 盲审“已排除”中“新实体 ID 与已改名实体相同”一项不成立：当时没有找到可达路径，memory-r2-10 给出了路径。

### 第一轮存疑项的结论

1. 实体改名后的 ID 冲突：**成立，P3**，见 memory-r2-10。
2. `RefreshCommunities` 静默不做事：**不成立**。`Communities` 为假时返回 nil 属实（`TestR2S2RefreshCommunitiesDisabled`：err=nil，社区数 0），但 `memory/README.md:111` 把手动执行限定在该项为真时；`docs/guides/MEMORY_RUNTIME_CN.md:28-32` 写明能力未启用、派生暂停与预算阻塞时保留进度待办，不产生请求。

## 主会话复核

- 重跑 `overlay.json` 的全部测试，结果与报告一致。`TestR2RewoundIndexNotRepaired` 仍失败，对应改列已排除的 r2-06，不计数。
- 核对 `memory.go:810-854`、`durable_state.go:199-204`、`job.go:360-403`、`worker.go:45-49`、`:1094-1118`，均与报告描述相符；`compact` 的产品代码调用点只有 `durable_state.go:201`，`Maintain` 不检查压缩条件，r2-02 成立。
- r2-06 的排除依据 `MEMORY_G2_DERIVATION.md:549` 已核对，属已声明的取舍。
- 对比后的定级不变，合计 11 条。
