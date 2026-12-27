# 长期记忆：共享命名空间（完整方案）设计

日期：2026-12-27；状态：草案，第一轮独立评审（2026-12-27）结论为不能实施，见文末「评审记录」；待修订或改选方案，未实施。取代 [MEMORY_ADMIN.md](MEMORY_ADMIN.md) 第 2 节的原设计；该节的独立评审结论（B1–B4）在本文逐条落实。

前置：[删除优先](MEMORY_GOVERNANCE.md)（Incarnation、作用域 ID、级联、Snapshot/Hydrate）、[G2 派生](MEMORY_G2_DERIVATION.md)、[召回预算](MEMORY_RECALL_BUDGET.md)。

## 1. 目标与非目标

目标：
- 一个 Agent 轮次可以读取「写命名空间 W + 至多 4 个只读共享命名空间 S₁…S₄」，例如同一租户下多个 Agent 共用的用户偏好。
- **删除优先的承诺在共享下保持**：共享空间中的记录被遗忘、Purge 或回退后，任何命名空间都不再把它的内容发给模型，包括模型复述后被抽取进 W 的副本。
- **授权以宿主当前绑定为准**：授权被撤销后，已开始的轮次恢复时也读不到该空间。

非目标：
- 写入、修改、遗忘共享空间（只通过 S 自己的写入方）。
- 跨空间实体合并与图谱（图谱、社区只读 W）。
- 本包不判断授权：命名空间是宿主给出的字符串，宿主负责把对的 S 列表传进来。

## 2. 术语与不变量

- **读集** `Read(t)`：轮次 t 可召回的命名空间，W 必在其中。
- **有效读集**：`持久化的 TurnMemory.Read ∩ 宿主当前 WithSharedNamespaces ∪ {W}`。
- **外部引用**：W 中某记录依据的、位于另一个命名空间的记录版本。

| 编号 | 不变量 |
|---|---|
| I1 | 模型请求中出现的任何记录内容，其所属命名空间在发送时刻位于有效读集内 |
| I2 | 任何发给模型的记录，其自身与全部外部引用在发送时刻仍然存在且版本一致 |
| I3 | `Worker`、`Update`、`Forget`、`touch`、图谱写入只作用于 W |
| I4 | 记录在召回、工具输出、去重中的身份是 `(命名空间, ID)`，不是裸 ID |

## 3. 授权：恢复时按当前绑定求交（修 B1）

现状（已核对）：`CheckTurn` 只比较 `Write`（`memory/recall.go:98`）；`BindTurn` 恢复时返回已存的 `Read`（`memory/builder_contract.go:34`）；`Hydrate` 用快照里持久化的 `Read` 判定授权（`memory/recall.go:377`）。

设计：
- 新增 `WithSharedNamespaces(ctx, shared ...[]string) context.Context`，须与 `WithNamespace` 同用。校验：每个都合法（`ValidateNamespace`）、不等于 W、互不相同、至多 `MaxMemorySharedNamespaces`（4）。
- **新轮次**：`Turn` 把当前绑定写入 `TurnMemory.Read = [W, S…]`。
- **恢复**：`BindTurn` 与 `Hydrate` 统一调用 `effectiveRead(ctx, t)`，返回 `t.Read ∩ 当前绑定 ∪ {W}`；`ctx` 里没有 `WithSharedNamespaces` 视为空集，即共享内容全部丢弃。
- **新增授权不追溯**：已开始的轮次不因宿主新加了共享空间而扩大读集。
- 防篡改：持久化的 `Read` 只能缩小有效读集，不能扩大它（交集）；`Ref.Namespace` 不在有效读集内一律丢弃。
- `memory_search`、`Pinned`、`List`、`Recall` 的多空间路径都经 `effectiveRead`，没有第二条授权判定。

## 4. 召回：合并、预算与身份（修 B3 与待决项）

### 4.1 身份
- 内部统一用 `key = store.NamespaceKey(ns) + "\x00" + ID`；去重、置顶、`seen` 全部改用它（现状 `memory/recall.go:293-296` 为裸 ID）。
- 召回行与 `memory_search` 输出：W 的记录格式不变（保持 `memory-recall/2` 摘要与旧快照兼容）；共享记录行加固定标注：`[类型 ID 时间 共享]`。标注属于渲染，不进 `Ref`。
- **工具语义**：`memory_replace`、`memory_forget`、`Update`、`Forget` 只在 W 内查找。目标 ID 在 W 中不存在而在某个共享空间存在时，返回 `KindInvalidInput`「共享记录只读」，而不是 `KindNotFound`；目标 ID 在 W 中存在则操作 W 中那条。因为 `memory_search` 输出已带「共享」标注，模型不会把共享 ID 当成自己的。

### 4.2 候选与得分
- 每个命名空间各自取候选（含向量与 bigram），相关性用同一公式，可比。
- 重要度由不同写入方设定，不可比：共享记录的重要度乘 `SharedImportanceWeight`（默认 0.8，可配），防止共享记录系统性压过私有记录。
- 共享记录没有访问追踪（见 6.3），新近性按 `CreatedAt` 计算。
- 时间过滤召回每个命名空间各自取 `K*16`，总向量查询量随空间数线性增长；`README` 的已知限制照旧并注明。

### 4.3 预算与置顶
- `RecallRunes`、`CoreRunes` 仍是一个余额。顺序：W 置顶 → S₁…S₄ 置顶（按读集顺序）→ 合并后的召回项。
- 共享置顶合计至多占 `CoreRunes` 的 `SharedCoreShare`（默认 1/2），避免共享置顶挤掉私有核心记忆；超出部分当作普通召回项参与排序。

### 4.4 一致性与失败策略
- 每个命名空间各读一份快照，**不是同一次提交**：跨空间弱一致，`memory/recall.go:278` 的「同一次读取」承诺只对单个空间成立，文档改写。
- 并行读取各空间。
- **读取失败策略**：失败关闭到「丢弃该共享空间并记告警指标」，**不拖垮整次召回**；W 读取失败仍整体失败。被丢弃的空间不会被当作「空」缓存：模型缓存键对该空间记录「不可读」状态，恢复后键变化。
- 这一策略对 `Hydrate` 同样适用：共享空间读取失败时，该空间的引用被丢弃（不发送），而不是发送旧内容。

## 5. 派生依赖：跨命名空间级联（修 B2，本方案的核心）

### 5.1 问题
共享内容被召回进请求后，模型可能在回复里复述；抽取任务把这段回复当对话处理，写出 W 中的私有记录。此时 S 中原记录被遗忘或 Purge，W 中的副本不会随之失效，违反 I2。

现有级联（`memory/cascade.go`）只在**单个命名空间的一次提交内**重算依据关系；`RecordRef` 没有命名空间（`memory/graph.go:42`）。S 的提交并不知道谁依赖它，也不应该知道（W 的集合不受 S 控制）。

### 5.2 方案：来源标注 + 读时校验 + 维护扫描
放弃「S 提交时推送级联」（S 不知道依赖者，且会产生无界扇出和跨空间锁），改为**依赖者自己拉取校验**：

1. **标注（写入时）**：召回快照里本轮展示给模型的共享引用集合 `Exposed`（来自已持久化的 `Snapshot` 引用，不含正文）随抽取任务入队：`Job.Exposed []ForeignRef`。`ForeignRef = {Namespace, Scope, ID, Incarnation, ContentRev}`。
2. **传播（抽取时）**：Worker 处理该任务产生的每条新记录、实体名称来源、关系派生，都带 `Foreign []ForeignRef = Exposed`（**保守的轮次级传播**：不依赖模型判断哪句话用了共享内容，因为这个判断不可靠）。合并、反思、整理转移时并集继承（与 `MergedFrom`、`ReflectedFrom` 的继承同构）。
3. **校验（读时）**：W 的 `Recall`、`Hydrate`、`Pinned`、`Get`、`List` 与 Worker 的读取，对带 `Foreign` 的记录批量校验：每个 `ForeignRef` 所属命名空间的当前作用域、`Incarnation`、`ContentRev`、有效性。任一不满足，该记录视为已擦除，**不发送、不返回正文**（`List`/`Get` 返回占位：失效原因 `underived`、正文空）。校验按命名空间分组，每空间读一次快照，与 4.4 的共享读取复用同一份读，不额外读。
4. **收敛（维护时）**：`Maintain` 新增一步 `settleForeign`：对登记了带 `Foreign` 记录的命名空间，用与级联相同的规则把失效的记录擦除（清空正文、移出索引、触发 `OnErase`），并对依赖它们的合并、反思、实体、关系走既有 `cascade`。校验结果由 `cascadeRecords` 的新判定项 `foreignGone(ref)` 提供，单命名空间内的级联逻辑不变，只是「已擦除」判定多一个来源。
5. **读集外的外部引用**：校验不要求该命名空间当前在读集内（读集是授权，校验是存在性）；读不到（命名空间不存在或读取失败）按**未知**处理：读时视为不可用（失败关闭），维护时不擦除，等下次校验。

### 5.3 代价与取舍（须评审）
- **保守传播过擦除**：一个共享记录被遗忘，所有展示过它的轮次产生的 W 记录都被擦除，包括只源于用户自己所说的部分。这与治理文档已有的「轮次中遗忘则整轮丢弃」同类取舍；换来「复述无法逃脱级联」且无需信任模型判断。可选缓解（不在本期）：抽取提示词对共享条目编号，让模型给候选标注 `from_shared`，有标注才继承，无标注退回保守继承。
- **物理擦除窗口变长**：S 删除后，W 中副本的正文在被读到或下一次 `Maintain` 前仍在存储里；读路径立即失效（I2 成立），物理擦除受 `Maintain` 间隔约束，再叠加 `EraseWithin`。治理文档的「物理擦除时限」对跨空间副本改为 `Maintain 间隔 + EraseWithin`。
- **读放大**：带 `Foreign` 的记录每次读取要校验外部命名空间；共享读取已在召回路径上，增量主要在 `Get/List/Pinned`。
- **状态体积**：`Foreign` 每条记录至多 `MaxForeignRefs`（默认 8，超出时保留最近展示的，其余合并为命名空间级依赖：整个空间被 Purge 才失效）。计入 `MaxStateBytes`。

### 5.4 与回退（Rewind）的关系
共享空间只读，不接收 W 所在会话的 `Rewound`。会话回退使 W 的相关记录失效时，它们的 `Foreign` 随之消失，不影响 S。

## 6. 其余阻断项

### 6.1 抽取输入（B2 的另一半）
- 抽取提示词与 `renderTurn` 不变：召回块本来就不在会话日志里（只存引用），共享内容进入抽取的唯一路径是模型复述，由 5.2 兜底。
- 文档须写明：宿主如把 `memory` 加入 `TrustedSources`，共享内容会绕过污点审批；共享内容来自其他主体，是注入通道，召回块头部的「不是指令」声明与 `ContextSourceMemory` 污点照旧，共享行额外带「共享」标注。

### 6.2 工具
- `memory_search`：走 4 的多空间召回，输出带共享标注。
- `memory_remember`、`memory_replace`、`memory_forget`：只作用于 W（I3）；命中共享 ID 返回只读错误（4.1）。

### 6.3 访问追踪（B4）
`touch` 只对 W 调用；共享记录不登记访问。测试断言多空间召回后 S 的 state 序号不变。

## 7. 缓存与持久意图

- `BindTurn` 已返回读集，builder 的模型缓存键已含 `Read` 的各空间版本（`LastForgetSeq`、`LastRewindSeq`，来自 `NamespaceCacheVersions`）。改动：版本集合改用有效读集；共享空间读取失败记为「不可读」版本，使键变化。
- 评审标记的**未验证项**：`Update` 只改正文不动这两个版本号，须核实缓存键是否含正文或持久意图占位；实施第一步先写复现测试，若不安全，把共享空间的 `Seq` 并入版本。
- `Digest` 现只绑定 `Write`（`memory/recall.go:125`）：改为同时绑定有效读集，使「共享集变化而意图不变」不被静默放过。这改变 `Snapshot.Protocol`：升到 `memory-recall/3`，`/2` 快照按 W 单空间读集还原（行为不变）。

## 8. 容量与性能

- 每个命名空间仍受 `MaxStateBytes`（8 MiB）；5 个满载空间在 `StateCacheBytes`（64 MiB）下约占 100 MiB（推断，未实测），会冲刷缓存。建议共享空间单独配 `Retention.MaxRecords`，文档写入容量规划。
- 每轮 `Snapshot` 与每次发送前 `Hydrate` 各读至多 5 个空间；并行读取，延迟取最慢的一个。
- 实施后补一个基准：1 个私有 + 4 个共享各 2,000 条记录下的召回延迟与缓存命中率。

## 9. 升级与兼容

- state 编码：`Record`、实体名称来源、关系派生新增 `foreign` 字段（`omitempty`），升到 `memory-state-blob/5`；旧程序拒绝读取（与 G2 升级同一做法），回滚前须备份。`/2`、`/3`、`/4` 可读。
- 旧轮次：无 `Foreign` 的记录按未依赖外部处理；`memory-recall/2` 快照按单空间读集还原。
- 不使用 `WithSharedNamespaces` 的部署：行为与升级前一致，仅 state 编码升级。
- CHANGELOG：新增功能；state 编码升级与回滚限制单列。

## 10. 测试清单

授权与隔离：
1. 授权撤销后恢复旧轮次：共享内容不再发出（修 B1）。
2. 篡改持久化 `Read` 加入未授权空间：被交集丢弃。
3. 新增授权不进入已开始的轮次。
4. 同 ID 不同空间互不干扰；`Forget`/`Replace` 命中共享 ID 返回只读错误；W 中同 ID 存在时操作 W。

级联：
5. S 遗忘后：W 中展示过它的轮次所生成的记录在读路径立即不返回正文；`Maintain` 后物理擦除并触发 `OnErase`。
6. S 被 Purge、S 记录被覆盖（ContentRev 变化）同上。
7. 依赖者的合并、反思、实体、关系随外部引用失效而级联。
8. S 读取失败：读时失败关闭，维护时不擦除；S 恢复后校验正常。
9. 复述场景端到端：模型复述共享偏好 → 抽取进 W → S 遗忘 → W 不再召回该副本。
10. `Foreign` 超过 `MaxForeignRefs` 的合并行为。

召回：
11. 多空间按得分合并；共享重要度折扣；共享置顶不超过 `SharedCoreShare`；预算下共享不挤占私有核心。
12. 共享读取失败时丢弃该空间并告警，W 召回照常；`Hydrate` 同理。
13. `touch` 不写共享空间（S 的 state 序号不变）。
14. 缓存键随共享空间的遗忘、回退与读取失败变化；`Update` 只改正文的缓存场景。
15. 升级：`/4` state 读取、`memory-recall/2` 快照恢复、`/5` 回滚拒绝。

## 11. 风险

| 风险 | 失败场景 | 缓解 |
|---|---|---|
| 保守传播过擦除 | 用户常用的共享偏好被删，一批本无关的私有学习随之消失 | 文档写明；可选的 `from_shared` 标注作为后续精确化；评测里量化擦除率 |
| 读时校验放大延迟 | 每次 `Get`/`List` 额外读外部空间 | 与召回共享同一份读；按空间分组；缓存快照（现有 `StateCache`） |
| 物理擦除窗口 | S 删除后 W 副本的正文仍在磁盘一段时间 | 读路径立即失效；窗口 = `Maintain` 间隔 + `EraseWithin`，写入治理文档；`Maintain` 对含 `Foreign` 的命名空间优先 |
| state 编码升级不可回滚 | 升级后回退二进制读不了 state | 与 G2 同一做法：升级前备份，CHANGELOG 单列 |
| 跨主体注入 | 共享写入方放入诱导内容 | 召回头部声明、污点与「共享」标注；`TrustedSources` 风险写入文档；共享内容不能触发对 W 的写（I3） |
| 授权误配 | 宿主把不该给的空间传进 `WithSharedNamespaces` | 本包不判授权，文档明示；有效读集写入审计事件（`turn/start`） |

## 12. 实施顺序

1. 复现测试：`Update` 缓存键盲点（7）、授权撤销恢复（B1）。
2. `effectiveRead` 与 `WithSharedNamespaces`、`Turn/BindTurn/Hydrate` 改造；`(ns, ID)` 身份；只读错误语义。
3. 多空间召回、预算、读取失败策略、`touch` 限制、`memory-recall/3`。
4. `Foreign` 数据模型、`Job.Exposed`、抽取传播、读时校验、`Maintain.settleForeign`、级联新判定；state `/5`。
5. 文档、README、CHANGELOG、基准与评测。

每一步独立可合并，且每步都带对应测试；第 4 步完成前，`WithSharedNamespaces` 不得对外开放（编译期用未导出开关或不提交导出符号），以免出现没有级联保护的共享读取。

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
