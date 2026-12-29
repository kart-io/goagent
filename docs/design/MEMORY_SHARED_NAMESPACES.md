# 长期记忆：共享命名空间（方案 C）设计

日期：2026-12-27；状态：方案 C 已实施（第 2 到 4 步，见 9.1），第 5 步为文档与基准；第二轮独立复审已并入，会话粘滞已选定。曾提出的方案 B（跨空间 `Foreign` 来源标注与级联）被第一轮独立评审否决，其记录保留在文末「评审记录」。取代 [MEMORY_ADMIN.md](MEMORY_ADMIN.md) 第 2 节的原设计。

前置：[删除优先](MEMORY_GOVERNANCE.md)、[召回预算](MEMORY_RECALL_BUDGET.md)。

## 1. 目标、非目标与核心思路

目标：一个 Agent 轮次可读取「写命名空间 W + 至多 4 个只读共享命名空间」，例如同一租户下多个 Agent 共用的用户偏好。

**核心思路：共享内容没有进入 W 的渠道。** 共享内容只可能经三条路进入 W：抽取任务读到助手复述、抽取任务读到工具结果、模型调用写工具抄写。方案 C 把三条路都堵住，因此 S 的遗忘、Purge 不需要级联到 W。

| 路径 | 堵法 |
|---|---|
| 抽取读到助手复述、工具结果 | 读集含共享空间的轮次，抽取只取**用户消息**（`Worker.process` 的 `userOnly`） |
| 模型调用 `memory_save`、`memory_replace` 抄写 | 这类轮次拒绝模型的 `memory_save`、`memory_replace`、`memory_forget` |
| 其余内容（用户自己说的话） | 本来就不来自共享空间 |

非目标：写入、修改、遗忘共享空间；跨空间图谱、社区、实体合并（图谱与社区只读 W）；本包不判断授权，命名空间是宿主给出的字符串。

不承诺：助手复述一旦进入会话日志与持久日志，后续轮次的历史里仍会带着它（治理文档明确不清理这部分，`MEMORY_GOVERNANCE.md:704`）；承诺的是「S 遗忘完成后，此后组装的召回块不含该内容，也不会被抽取进 W」。

## 2. 不变量

| 编号 | 不变量 |
|---|---|
| I1 | 召回块中出现的任何共享记录，其命名空间在发送时刻位于**有效读集**内；有效读集 = 持久化的 `TurnMemory.Read` ∩（宿主当前 `WithSharedNamespaces` ∪ {W}） |
| I2 | 共享记录不会成为 W 的记录来源（上表三条路径） |
| I3 | `Worker`、`Update`、`Forget`、`touch`、图谱写入只作用于 W |
| I4 | 召回、工具输出、去重中的记录身份是 `(命名空间, ID)` |

## 3. 授权：求交（落实评审 B1）

现状：`CheckTurn` 只比较 `Write`（`memory/recall.go:98`）；`BindTurn` 恢复时返回已存的 `Read`（`memory/builder_contract.go:34`）；`Hydrate` 用快照里持久化的 `Read`（`memory/recall.go:377`）。

设计：
- 新增 `WithSharedNamespaces(ctx, shared ...[]string)`，须与 `WithNamespace` 同用；校验：每个合法（`ValidateNamespace`）、不等于 W、互不相同、至多 4 个（`memory` 包内未导出常量 `maxSharedNamespaces`）。
- `Turn` 把 `Read = [W, S…]` 写入轮次绑定。
- 新函数 `effectiveRead(ctx, t)` 返回 `t.Read ∩ (当前授权 ∪ {W})`（保持现有语义：持久化的 `Read` 不含 W 时 W 的引用同样被丢弃）。`BindTurn`（恢复时返回的读集，供模型缓存键使用）、`Hydrate`、`Snapshot` 三处都经它，没有第二条授权判定。ctx 中没有 `WithSharedNamespaces` 视为空集。
- 持久化的 `Read` 只能缩小有效读集，不能扩大；新增授权不进入已开始的轮次。

## 4. 召回

- **身份**：去重 key 为 `NamespaceKey(ns) + "\x00" + ID`（现状 `memory/recall.go:293-296` 为裸 ID）。
- **渲染**：W 的行格式不变，共享记录行为 `- [共享 类型 ID 时间] 内容`；共享记录的 `Pinned` 不生效（不进入置顶区、不显示「核心」），避免共享置顶挤占私有核心预算。`Ref` 不变，`memory-recall/2`、`Digest` 不变，旧快照照常还原（`Digest` 已含引用里的命名空间，共享集变化而选中的引用不变时内容也不变，意图不变是正确的）。
- **候选与得分**：每个共享空间各自读一份快照，各自向量与文本召回；相关性同一公式；新近性按 `CreatedAt`（共享记录没有访问追踪）；不加重要度折扣，也不新增配置项（评审指出任何默认值都无依据，且新增 `Config` 字段会改变 `Identity` 使在途快照失效）。合并后按得分统一排序，进入同一个 `RecallRunes` 余额。
- **读取并发**：先读 W（失败则整体失败，不再读共享空间），再并行读取各共享空间，结果按读集顺序合并；读取共享空间时宿主代码 panic 转为错误返回，不计入读取失败；解码基础快照在 singleflight 的协程里进行，私有与共享空间的存储 panic 都在那里恢复。调用方取消时返回的错误总是匹配取消错误，即使此前已有共享空间读取失败。向量召回时每个空间各发一次查询嵌入，共享空间的这几次请求同时发出。`Hydrate` 按引用顺序逐个空间读取，通常命中刚才的状态缓存。
- **失败策略**：共享空间读取失败 → 丢弃该空间并计入 `SharedReadErrors()`，不拖垮整次召回；W 读取失败仍整体失败。`Hydrate` 同理：读不到的共享空间，其引用被丢弃。**不会把失败当成「空」缓存**：`BindTurn` 返回的读集仍含该空间，`NamespaceCacheVersions` 读它的版本失败时 builder 关闭本次缓存（现有行为，`builder/model_cache.go`）。
- **一致性**：各空间不是同一次提交，跨空间弱一致；单个空间内仍是同一次读取。
- **时间过滤召回**：每空间各自 `K*16` 候选，向量查询量随空间数线性增长；README 的已知限制注明。
- **图谱、社区**：只读 W。共享空间中的关系与社区不会被召回，共享引用只含 record。

## 5. 抽取与写入（方案 C 的核心）

- **判定放在 `Worker.process`，不给 `Job` 加字段**（第二轮复审阻断项 A）：`cutTurns`（`memory/rewind.go:96-121`）自己构造补偿 `Job`，手里没有 `TurnMemory`，在 `EnqueueTurn` 置位会漏掉回退补偿、旧任务与重放。`process` 已读出会话事件，在其中找到 `j.From` 所在 `turn/start`，解码 `TurnStart.Memory` 得到持久化的 `Read`，`len(Read) > 1` 则 `userOnly`。所有入队路径共用这一处；`Job` JSON 不变（`codec/json` 拒绝未知成员，加字段会让回滚后的旧二进制读新状态失败）。
- **取持久化的 `Read`，不取求交后的有效读集**：授权撤销后守卫与 `userOnly` 不得一起放松，因为历史里已有共享内容。
- `renderTurn` 在 `userOnly` 时只保留 `user` 消息，不输出助手消息、工具调用与工具结果。
- 这类轮次的代价：不从助手产出学习；用户当轮所说仍被抽取，W 的删除语义不变。
- 记忆工具：轮次读集含共享空间时，`memory_save`、`memory_replace`、`memory_forget` 返回 `KindInvalidInput`「本轮含共享记忆，模型不得改写长期记忆」；宿主仍可调用 `Remember`、`Update`、`Forget` API。理由：共享 ID 与 W 的 ID 空间不同，模型看到共享 ID 后调用 `memory_forget`/`memory_replace` 可能误改同 ID 的私有记录（评审 B3），而这类轮次本就不依赖模型直写。
- `memory_search`：走与召回相同的多空间路径，输出每项带 `namespace` 与 `shared` 字段。
- `Get`、`Update`、`Forget`、`Pinned`、`List`、`Reindex` 等 API 只作用于 W。
- 访问追踪：`touch` 只对 W 调用（现状只在 W 路径上调用，多空间路径不得对共享空间调用）。

### 5.1 会话跨轮携带（已决：B1 会话粘滞）

第二轮复审阻断项 B：第 1 轮读集含 S、助手复述了 S 的内容并留在会话历史；第 2 轮读集只含 W，助手复用历史中的内容，`renderTurn` 会把它抽取进 W，I2 被破坏。选项：
- **B1 会话粘滞（用户已选定）**：`process` 扫描该会话原始事件，出现过读集含共享的 `turn/start` 之后，该会话所有后续轮次 `userOnly`。代价：该会话的助手产出永久不再学习。
- **B2 仅限单轮**：I2 只承诺含共享的轮次本身，文档写明跨轮残余风险。

**已决：选 B1。** 实现须用原始事件（不经 `session.Active` 过滤）扫描；`turn/start` 在 `history/rewrite` 后是否保留尚**未验证**，实施该步时先确认。

## 6. 缓存与持久意图

- `BindTurn` 返回有效读集（第 3 节），builder 的缓存键按它取各空间的 `LastForgetSeq`、`LastRewindSeq`。
- 缓存键哈希整个请求（含召回文本），`Hydrate` 在 `ContentRev` 变化时丢弃旧引用，故只改正文的 `Update` 会使键变化（复审静态判断，**未运行验证**）；实施第一步写复现测试：S 的 `Update`、`Forget` 后同请求必须 miss；S 的 `NamespaceCacheVersions` 读取失败时本次缓存关闭。S 的物理擦除（`OnErase` 与读者缓存的 `memoryTag`）跨 `Memory` 实例的接线**未验证**，只承诺逻辑 miss。
- 不升 `RecallProtocol`；不新增 `Config` 字段；不改 `memory-state-blob` 版本、不改 `Job`。回滚到旧程序时，在途的含共享轮次任务会按旧逻辑抽取助手消息，故回滚前须让这类任务跑完（CHANGELOG 注明）。

## 6.1 其他复审补充

- `Hydrate` 现在读失败即返回错误（`memory/recall.go:383-386`），须改为只丢弃非 W 空间，且不得吞掉 `context.Canceled`、`DeadlineExceeded`。
- 记忆工具守卫看持久化 `Read`；ctx 无轮次绑定时看 ctx 中的共享集。
- 共享空间不加载访问追踪（`readRecall` 在 `TrackAccess` 时会加载，须对共享空间跳过，`rankState` 传 nil）。
- `recordItem` 对共享记录抑制「核心」标记。
- `Retrieval.Sessions()` 会暴露共享记录的来源会话（属于别的 Agent）；对共享记录过滤。
- 上限常量 `maxSharedNamespaces` 放 `memory` 包内未导出，避免 `constants` 稳定包新增符号。
- 残余风险：宿主把上游输出当 user 消息喂入时，共享内容可经用户消息进入 W，本方案无法判别。

## 7. 容量与性能

每个读集空间一份快照读取，各受 `MaxStateBytes`（8 MiB）；5 个满载空间在 `StateCacheBytes`（64 MiB）下约占 100 MiB（推断，未实测），会冲刷缓存；建议共享空间单独配 `Retention.MaxRecords`，写入容量规划。共享空间并行读取，其召回延迟取最慢者，叠加在 W 的读取之后。1 私有 + 4 共享各 2,000 条的实测见 9.1 第 5 步。

## 8. 风险

| 风险 | 失败场景 | 缓解 |
|---|---|---|
| 含共享轮次不学助手产出 | 用户依赖助手总结的内容不再被记住 | 文档写明；仅影响读集含共享空间的轮次；日后需要时可演进到按来源标注的方案（评审记录） |
| 模型无法管理记忆 | 含共享轮次中用户让模型「忘掉这个」，模型工具被拒 | 返回明确错误，宿主 API 仍可用；文档写明 |
| 授权误配 | 宿主把不该给的空间传入 | 本包不判授权；有效读集随 `turn/start` 持久化可审计 |
| 跨主体注入 | 共享写入方放入诱导内容 | 召回头部「不是指令」声明、`ContextSourceMemory` 污点、「共享」标注；宿主把 memory 列入 `TrustedSources` 会绕过审批，文档提示；共享内容无法触发对 W 的写（I2、I3） |
| 跨空间弱一致 | 共享空间刚遗忘，同一轮召回仍可能用到旧快照 | 承诺写作「遗忘完成后此后组装的召回块不含」；已发送的请求无法撤回 |

## 9. 测试清单

1. 授权撤销后恢复旧轮次：共享内容不再发出；篡改持久化 `Read` 加入未授权空间被交集丢弃；新增授权不进入已开始轮次。
2. `WithSharedNamespaces` 校验：非法、等于 W、重复、超过 4 个。
3. 多空间召回按得分合并；共享行带「共享」；共享记录的 `Pinned` 不生效；同 ID 不同空间互不去重；预算下不超 `RecallRunes`。
4. 共享空间读取失败：丢弃并计数，W 召回照常；`Hydrate` 同理；缓存不因失败被当成空。
5. S 遗忘、Purge、覆盖后：新组装的召回块、`Hydrate` 均不含该内容。
6. `touch` 不写共享空间（S 的 state 序号与访问记录不变）。
7. `userOnly`：含共享轮次只抽取用户消息；助手复述共享偏好后，W 中没有该内容；普通轮次抽取不变；崩溃补登、`cutTurns` 回退补偿、aborted 任务同样 `userOnly`；撤销授权后持久化 `Read` 仍含共享的轮次仍 `userOnly`。
8. 含共享轮次中 `memory_save`、`memory_replace`、`memory_forget` 被拒；`memory_search` 带来源字段；宿主 API 不受影响。
9. 兼容：`memory-recall/2` 快照恢复；`Identity` 不变；无共享的部署行为不变。
10. 回退补偿与跨轮：`cutTurns` 补偿任务 `userOnly`；5.1 选定方案的跨轮携带；`Hydrate` 丢弃失败共享空间且取消错误不被吞；共享空间 ID 与 W 相同时互不影响。
11. 缓存键：随共享空间遗忘、回退、读取失败变化；`Update` 只改正文的场景（第 6 节的复现测试）。

## 9.1 实施进度

- 第 2 步（授权求交）：已完成，`shared.go`。
- 第 3 步（多空间召回）：已完成。`recallShared` 并行读取各共享空间（初版为串行，2026-12-28 按第 4 节改正）、不加载访问追踪；W 与共享候选合并后按得分稳定排序；共享行 `- [共享 类型 ID 时间]`，置顶与来源会话被抹掉；`Hydrate` 读不到共享空间只丢弃其引用并计入 `sharedReadErrors`（第 4 步导出为 `SharedReadErrors()`），取消错误照常返回。共享引用只含 record。缓存键端到端复现测试待补（需 builder 层装配，放在第 4 步之后与整体联调一起做）。

- 第 4 步（抽取与写入守卫）：已完成。`sessionReadsShared` 扫描原始事件（含被退回、中止的轮次）里持久化的 `TurnMemory.Read`，任一轮次读集多于一个即对该任务及之后所有任务 `userOnly`，`renderTurn` 只留用户消息；判定在 `Worker.process`，`cutTurns` 补偿任务与重启重放同样覆盖。`memory_save`/`memory_replace`/`memory_forget` 在持久化读集含共享、或 context 里有共享授权时返回 `KindInvalidInput`；`memory_search` 并入共享结果（带 `namespace`、`shared:true`，不含 `id`，不加载访问追踪、不读图与社区）。`WithSharedNamespaces`、`SharedReadErrors()` 已导出。
  - 残余处理（第 6 步）：写工具同样按会话粘滞拒绝（`sessionReadsSharedNow`，会话取自 ctx 的会话标识与 `Config.Sessions`，读取失败即拒绝，会话不存在或无标识按否）；上游输出冒充用户消息属宿主约定，框架无法检测，已写入文档；共享空间 `Forget` 的缓存物理删除由执行实例的 `OnErase` 完成，`TestModelCacheRunSharedNamespaceErase` 覆盖，实例未配 `OnErase` 时退回 TTL。
  - 已核：`session.Rewind` 只遮蔽、不删除事件，`TestSessionReadsSharedSurvivesRewind` 覆盖；`history/rewrite` 同为追加写。
- 第 5 步（文档与基准）：已完成。`memory/README.md`「共享命名空间」、`MEMORY_RUNTIME(_CN).md`、`RUNTIME_READINESS(_CN).md`、`CHANGELOG.md`、`MEMORY_ADMIN.md` 状态已同步；`TestSharedRecallBenchmark`（1 私有 + 4 共享各 2,000 条）完整召回 p95：仅私有 热 3.3ms / 冷 17.7ms，含 4 共享 热 4.4ms / 冷 52.0ms（当时共享空间为串行读取）。2026-12-28 改为并行后同机对比：含 4 共享 冷 54.5–67.4ms → 45.2–47.7ms，热 3.4–3.6ms → 3.3–3.4ms；仅私有不变（冷约 18–19ms）。冷读关闭了缓存，`Hydrate` 仍逐个空间重读，故降幅有限。`TestCacheVersionCoversShared` 证明共享空间遗忘改变读集缓存版本。
  - 已补：`builder.TestModelCacheRunSharedNamespace`（真实 Builder + `ModelCache`）运行验证：共享状态不变时命中；共享空间 `Update` 只改正文、`Forget` 之后都不命中（缓存键含召回文本的判断已被运行证实）。
  - 已补：`TestCacheVersionFailsWhenSharedVersionUnreadable` 证明共享空间版本读不到时 `NamespaceCacheVersions` 返回错误；`resolveModelCache` 对该错误统一不查不写（既有的 `model_cache_read_error` 路径，未再针对共享空间做 builder 层单测）。
  - 第 7 步（残余风险的框架级处理，调研后定）：①输入来源——`TurnStart.InputOrigin`（空=终端用户，`session.InputOriginUpstream`=上游），`session.WithInputOrigin(ctx, …)` 经 `internal/execscope` 传递；Builder 在轮次开始写入，multiagent 交接/步骤、`workflow.Adapt` 与 `tools.NewRunnableTool` 自动标上游；`renderTurn` 在 userOnly 时整轮丢弃上游轮次；无标记按用户处理，不改变既有行为。`workflow.InheritInputOrigin` 让直接转发图输入的入口节点沿用图调用方的来源（不是强制标为用户，图嵌在上游节点里时仍为上游；图执行器在 ctx 内部记下图的输入来源与是否首步，子图运行在外层图的非首步时按上游处理，普通节点看到的公开来源不变）。否决“首步之后一律标上游”：后续节点常仍转发用户原话，如先分类再回答；默认仍标上游，`multiagent.AgentStep` 不提供该声明。否决：按 taint 判定（召回本身即打 `source:memory`，且只增不减）、无标记默认不抽取（普通字符串输入会让共享会话几乎不抽取）。②缓存物理删除——调研确认读路径无版本比较、版本进了键哈希，旧键无法重建，惰性删除不可行；`ModelCache.AllowSharedRead`：`EraseRequired` 下读过共享空间的轮次默认不缓存；修 `maintainErase` 在无 `OnErase` 的实例上提前注销别的实例登记的擦除（到 `Until` 才注销）。
  - 第 8 步（2026-12-29，图节点独立会话）：`AgentStep` 默认使用独立会话后，会话粘滞无法覆盖兄弟节点。含共享读的轮次在运行级污点记录器写入内部标记 `execscope.SharedMemoryTaint`，随图步骤、并行合并与检查点传递；后续节点据此拒绝写工具，并置 `TurnMemory.SharedParent` 供抽取判定。标记不进入 `UnifiedState`、授权请求与图快照。
  - 仍不由框架保证：宿主不声明来源、直接把上游输出当用户输入送入，或对含上游输出的节点误用 `InheritInputOrigin`；`EraseAuto` 下执行 `Forget` 的实例没配 `OnErase`（退回 TTL，构造时已有告警）。

## 10. 实施顺序

1. 复现测试：缓存键盲点、授权撤销恢复。
2. `WithSharedNamespaces`、`effectiveRead`、`Turn`/`BindTurn`/`Hydrate` 改造。
3. 多空间 `snapshot`、`(ns, ID)` 身份、共享渲染、读取失败策略、`SharedReadErrors`。
4. `userOnly`、`renderTurn`、记忆工具拒绝、`memory_search` 多空间。
5. README、运行指南、容量规划、CHANGELOG、基准。

每步带测试、独立可合并；第 2 到第 4 步全部完成前，`WithSharedNamespaces` 不得出现在导出 API 中（先用未导出符号开发，第 4 步完成后一并导出），以免出现没有 C 保护的共享读取。

## 第二轮复审（针对方案 C）

结论：有条件可落地。阻断项 A（`cutTurns` 补偿任务绕过抽取过滤，已按 5 节改为在 `process` 判定）、B（会话跨轮携带，见 5.1，已选 B1）；重要风险与小问题已并入第 4、5、6.1 节与测试清单。授权求交单点、`W` 其余写入路径、召回协议兼容、`interfaces/` 不需改动等均经复审核实。复审为纯静态阅读，未运行测试。

## 评审记录

### 2026-12-27 第一轮独立评审：不能进入实施（5 个阻断项）

作者已复核 B1、B2 的代码依据（`interfaces/long_term_memory.go:19` 的 `MemoryTurnJob` 无展示引用；`memory_save` 是不经 Worker 的直接写路径）。

- **B1 `Job.Exposed` 在入队点拿不到。** `EnqueueTurn` 只收到 `Key/Session/From/To/Aborted/Turn`，`Turn` 是轮次开始时的绑定，不含召回引用；引用快照只写入 durable 日志，无 journal 时不落盘；崩溃补登的任务只用 `TurnStart`。非 durable 运行、或发送后记录前崩溃时 `Exposed` 为空，抽取出的记录没有 `Foreign`，I2 被击穿。给 `MemoryTurnJob` 加字段是稳定包 API 变更。
- **B2 展示发生在 `Snapshot` 之外的路径漏了。** `memory_search` 结果不在 `Snapshot`；模型可用 `memory_save`/`memory_replace` 直接抄写共享内容，不经 Worker，没有 `Foreign` 入口（草案把工具名误写为 `memory_remember`，实为 `memory_save`）。
- **B3 `MaxForeignRefs=8` 的溢出分支是常态。** `RecallK` 默认 6，再加共享置顶，一轮超 8 条很容易；降为命名空间级依赖后，S 中单条被遗忘不再使 W 副本失效，I2 不成立。
- **B4 失效判定与现有级联语义不一致。** 现有级联只在源记录被擦除时才擦除下游，superseded 的源保留下游为 idle（`memory/cascade.go:45-58`）。按草案，S 自己的整理或 Replace（superseded、`ContentRev` 变化）及 30 天过期删除会批量擦除 W 的记录。须把 `foreignGone` 映射到 `originOf` 的四种结果。
- **B5 「不存在按未知」与代码不符，存在不可逆误擦除。** `loadMeta` 缺失返回 `Current="0"`、`ErrScopeRemoved` 返回空视图，均不报错，「不存在」读起来就是「空」；备份恢复、指错存储或副本滞后会让 W 副本被永久擦除；存储整体清空后重建时 scope 回到 `"0"`、Incarnation 重新分配，旧 `Foreign` 可能被误判为存在（ID 复用现状未验证）。

其余：I1 与目标措辞过强（助手复述已进入会话历史，治理文档明确不清理已进入会话日志的副本，`MEMORY_GOVERNANCE.md:704`）；校验遗漏 `Related`、社区摘要、`ExplainSnapshot`、关系与社区引用；校验与发送间有竞态，承诺应写成「S 遗忘完成后此后组装的请求不含该内容」；`Maintain` 需新增登记与轮询机制，`cascadeAll` 为 O(N)；物理擦除时限被削弱；S 在轮次中遗忘不触发整轮丢弃；`memory-recall/3` 须保留 `/2` 的 Hydrate 分支；新增配置字段不加 `json:"-"` 会改变 `Identity` 使在途快照失效；`/5` 建议仅在存在 `Foreign` 时写出；0.8、1/2、8 无依据，应由评测与实测基数分布标定。

### 评审提出的更简单替代（方案 C，未实现，推断）

**对读集含共享空间的轮次，抽取只取用户消息，丢弃助手消息与全部工具结果；这类轮次禁用模型对 W 的直接写入（`memory_save`/`memory_replace`）。** 共享内容无进入 W 的渠道，不需要 `Foreign`、读时校验、`settleForeign`，state 编码不变，B1–B5 的来源问题消失；判据只用已持久化的 `TurnMemory.Read`。代价：这类轮次不再从助手产出中学习，用户当轮所说仍被抽取。
