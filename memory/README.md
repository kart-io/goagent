# memory 长期记忆

跨会话的长期记忆：记录库保存正文，向量索引是可重建的投影，抽取与整理由 Worker 异步完成。会话内的历史与压缩由会话日志（`core/session`）与 `contextpolicy.Compaction` 负责，不在本包。设计见 [记忆系统设计](../docs/design/MEMORY_DESIGN.md)。

新增后台预算、上下文布局、纯聊天召回与 `/4` 升级的使用边界见 [运行与恢复指南](../docs/guides/MEMORY_RUNTIME_CN.md)（[English](../docs/guides/MEMORY_RUNTIME.md)）。

## 记录

| 类别 | 含义 | 来源 |
|---|---|---|
| `fact` | 稳定的事实、偏好与决定 | 抽取、`memory_save` |
| `episode` | 某一轮做了什么、结果如何 | 抽取 |
| `reflection` | 从多次经历提炼的结论；失败轮次的教训 | 反思、中止的轮次 |
| `skill` | 验证有效、可复用的做法 | 抽取、`memory_save` |
| `observation` | 由多条记录巩固出的结论，`Evidence` 列出依据 | 宿主调用 `Remember` |

`Record` 带有命名空间、关键词、实体、重要度（0 到 1）、来源与有效期。`Occurred` 是内容所述事情发生的时间（闭区间；起点为零表示未知，终点为零表示持续至今，时间点写成终点等于起点），与说话时间 `ValidFrom`、获知时间 `CreatedAt` 分开；episode、reflection 只给起点时存为时间点。没有写 `Occurred` 的记录在按时间过滤时回落：episode、reflection 视为发生在 `ValidFrom` 那一刻，fact、skill 视为从 `ValidFrom` 起持续至今。`Update` 的 `Patch.Occurred` 可改写或清除它。observation 没有写 `Occurred` 时与 fact 一样回落。`Sources` 是内容依据的全部轮次（会话与事件序号区间），合并更新时继承旧记录的来源。被新事实否定或合并、被遗忘或来源轮次被退回的记录写入 `InvalidAt`（被否定或合并时 `SupersededBy` 指向新记录），不再召回，保留期后删除。`Pinned` 的记录是核心记忆，每轮都放入召回块；整理合并或否定它、或模型以 `memory_replace` 取代它时，取代者继承钉住。

`Evidence` 只能写在 observation 上，至少一条；每条是一个 `RecordRef`（记录的 ID、实例号与正文版本）加极性 `Supports` 或 `Contradicts`。`Remember` 校验 `MergedFrom`、`ReflectedFrom`、`Evidence` 的每个引用：所指记录须在本命名空间内、版本与引用一致且未被擦除，否则返回 `KindInvalidInput`；已失效但未擦除的记录可以引用。证据被遗忘（或因自己的依据被遗忘而擦除）时，observation 清空正文并失效，向量删除；证据所在轮次被退回时，observation 失效、保留正文；两种情况都不分极性。证据被 `Update` 改了正文、过期或被取代时，observation 保持有效。抽取不产出 observation，`memory_save`、`memory_replace` 也不能写它。

## 命名空间

所有读写都在 `memory.WithNamespace(ctx, ...)` 绑定的命名空间内进行，没有绑定时返回 `errors.KindInvalidInput` 错误。命名空间须由宿主依据可信身份（如租户与用户）给出，不能取自模型或用户输入。

## 共享命名空间

多个 Agent 共用的偏好等内容可放在只读的共享命名空间里，由宿主授权：

```go
ctx = memory.WithNamespace(ctx, tenant, user, agent)               // 写命名空间 W
ctx = memory.WithSharedNamespaces(ctx, []string{tenant, user, "shared"}) // 只读，至多 4 个
```

- **只读**：共享空间只参与召回。写入、`Update`、`Forget`、访问追踪、图谱与抽取只作用于 W；共享记录在召回块里标 `- [共享 …]`，不带置顶与来源会话，`memory_search` 返回的共享项带 `namespace`、`shared:true` 且不含 `id`。身份是（命名空间，ID），同 ID 的 W 与共享记录互不影响。
- **授权由宿主给**：每次调用都要传当前授权。轮次绑定里持久化的读集与当前授权求交，授权被撤销后恢复的快照不再读到该空间；某个共享空间读失败只丢弃它并计入 `SharedReadErrors()`，取消与超时照常返回错误。
- **防止共享内容流入 W（方案 C）**：会话里只要有一个轮次读过共享空间，此后该会话的所有抽取任务（含补偿与中止任务）都只取用户消息，不取助手回复与工具结果；这一判定基于持久化的读集，被退回的轮次也计入，授权撤销后不放松。`memory_save`、`memory_replace`、`memory_forget` 在含共享读的轮次里、以及读过共享空间的会话此后的所有轮次里返回 `KindInvalidInput`（会话由 ctx 里的会话标识与 `Config.Sessions` 判定，读取失败时同样拒绝）。经 `multiagent` 交接的成员会话沿用委派方会话的限制（须共用同一个 `Config.Sessions` 存储），并记入轮次绑定供抽取判定。图的前序节点、或同一节点（同一次运行）内先前的 Agent 获得过共享授权时，后续节点与后续 Agent 同样受限，前者随图状态保存，都不依赖 `Config.Sessions`。宿主 API（`Remember` 等）不受限。
- **输入来源**：轮次开始事件记录 `TurnStart.InputOrigin`，空表示终端用户；经 `multiagent` 交接、`workflow.Adapt` 与 `tools.NewRunnableTool` 送入的输入由框架自动标为 `session.InputOriginUpstream`，`workflow` 图里直接收到用户原话的入口节点，用 `workflow.InheritInputOrigin` 包装 Runnable 后再传给 `Adapt`，沿用图调用方的来源。宿主自己把上游输出送入 Agent 时用 `session.WithInputOrigin(ctx, session.InputOriginUpstream)` 声明。读过共享空间的会话，抽取只取用户消息且丢弃来源为上游的整轮。框架无法发现的是宿主不声明来源、直接把上游输出当作用户输入送入：这类输出会被当作用户陈述抽取，须由宿主声明或走工具结果通道。写工具的会话判定要求 ctx 带会话标识且配置了 `Config.Sessions`（Builder 自动提供），否则只按本轮读集判定。
- **容量**：每个共享空间使每次召回多读一份状态。`TestSharedRecallBenchmark`（`MEMORY_STATE_BENCH=1`，真实中文 + UUID，含图谱，各 2,000 条）实测完整召回（Snapshot 加 Hydrate）p95：仅私有 热 3.0ms / 冷 19.1ms；私有 + 4 共享 热 3.4ms / 冷 47.7ms（Apple 本机，仅作量级参考）。`Snapshot` 并行读取各共享空间，`Hydrate` 逐个读取（通常命中状态缓存）；配置向量索引时每个空间各发一次查询嵌入，并同时发出，按数量与规模规划各空间。
- **缓存**：缓存键含召回文本，共享空间的 `Update`、`Forget` 会使键变化而未命中；共享空间的 `Forget` 由执行它的 `Memory` 实例的 `OnErase`（`ModelCache.Eraser()`）物理删除读过它的缓存条目（缓存条目的标签含每个读命名空间的版本，`TestModelCacheRunSharedNamespaceErase` 覆盖）；执行 `Forget` 的实例没配 `OnErase` 时，只剩逻辑上的未命中，物理删除退回缓存 TTL。因此 `ModelCache.Erase` 为 `EraseRequired` 时，读过共享空间的轮次默认不缓存；宿主保证所有可写共享空间的实例都配置 `OnErase` 后，设 `ModelCache.AllowSharedRead` 才缓存。没配 `OnErase` 的实例跑维护时不再注销别的实例登记的擦除，到时限后才注销。到时限后注销意味着：若配置了 `OnErase` 的实例在整个 `EraseWithin` 期间都不可用，那次时限之后的最终擦除不会再执行；宿主须保证至少一个配置了 `OnErase` 的实例在时限内存活。
- **回退**：回滚到不含此功能的版本前，让仍在途的含共享读的任务先处理完；旧版本不识别「仅用户消息」判定，会把此前读过共享内容的会话按完整对话抽取。

## 使用

```go
fs, err := durable.NewFileStore(dir) // 须实现 durable.Scoped；PostgreSQL 见 goagent-contrib/durable/pgstore
mem, err := memory.New(memory.Config{
    Durable:  fs,                      // 记录、图谱与抽取任务都存于其中
    Index:    memory.NewMemoryIndex(), // 可选，与 Embedder 同时提供
    Embedder: embedClient,             // llm.EmbeddingClient
    EmbedModel: "text-embedding-3-small",
    Model:    extractClient,           // 抽取、整理、教训与反思
    Sessions: sessions,                // 与 ContextConfig.SessionLog 相同的会话日志
})
go mem.Run(ctx, func(err error) { log.Println(err) }) // 不运行 Worker 时改用 go mem.RunMaintenance(ctx, time.Minute, onError)

// 记忆工具含写操作，须经 Dispatcher 接入
registry := tools.NewRegistry()
for _, t := range mem.Tools() {
    if err := registry.Register(t); err != nil {
        return err
    }
}
d, err := tools.NewDispatcher(registry, tools.DispatchConfig{
    MetadataOverrides: map[string]tools.MetadataOverride{
        "memory_search":  {Danger: interfaces.DangerLow, ReadOnly: true, UntrustedOutput: true},
        "memory_save":    {Danger: interfaces.DangerLow},
        "memory_replace": {Danger: interfaces.DangerLow},
        "memory_forget":  {Danger: interfaces.DangerLow},
    },
})
if err != nil {
    return err
}
agent, err := builder.Build(ctx, builder.Spec{
    Loop:   builder.LoopConfig{MaxIterations: 10},
    Client: client,
    Tools:  d.Tools(),
    Context: builder.ContextConfig{
        SessionLog:     sessions,
        LongTermMemory: mem,
    },
})
```

| 方法 | 说明 |
|---|---|
| `Remember(ctx, Record)` | 写入一条新记录，ID 已存在返回 `KindConflict`（修改用 `Update`）；先提交正文再写向量索引。返回 `ErrMemoryCommitUnknown` 时用同一个 ID 重试才是幂等的，ID 留空每次生成新 ID |
| `Recall(ctx, Query)` | 混合召回：向量相似度与字符对重合取较大者为相关性，与新近性（半衰期 `HalfLife`）、重要性按 `Weights` 加权；查询含字符对时不返回相关性为 0 的记录；`TrackAccess` 开启时异步记录访问时间（默认关闭），退出前调用 `Close` 等待这些写入完成。`Query.Time` 只保留时间与窗口 `[From, To]` 相交的记录（两端可留一端为零表示不限），`Basis` 取 `ByOccurred`（事件时间）或 `ByLearned`（获知时间）；只给了起点的 fact、skill 会被之后的任何窗口命中，要表达时间点须把终点写成与起点相同；向量索引不按时间过滤，带 `Time` 时多取候选（`K*16`），窗口外更相似的记录超过这个数时窗口内的仍可能漏掉 |
| `RecallBlock(ctx, query)` / `Retrieve(ctx, query)` | 核心记忆在前、召回结果在后的注入文本，不超过 `RecallRunes`；`Retrieve` 另返回写入块中的记录、关系与社区，`Sessions()` 给出它们依据的会话 |
| `Snapshot(ctx, query)` / `Hydrate(ctx, s, refs)` | 召回分两步：`Snapshot` 只返回引用（可写入持久日志），`Hydrate` 按引用还原召回块，丢弃已删除、失效或不在读绑定内的项；宿主绑定的命名空间与快照不同时返回 `memory.ErrMemoryNamespaceChanged` |
| `Turn(ctx)` / `WithTurn` / `CheckTurn` | 轮次的记忆绑定 `TurnMemory`：轮次内的读写与任务都使用开始时的写命名空间 |
| `List(ctx, ListOptions)` | 管理端分页列表：当前命名空间的记录按 `CreatedAt`、`ID` 降序，可按 `Kinds` 过滤，`IncludeInvalid` 时含失效记录；`Limit` 默认 50、上限 200。返回 `Page{Records, Next}`，`Next` 为空即最后一页。每页读自同一份快照；页间弱一致（翻页期间的新写入可能不出现，已出现的记录不会重复）。游标绑定命名空间、作用域与过滤条件，换空间、换条件或 `Purge` 后使用返回 `KindInvalidInput`。记录带 `Revision`，可直接作为 `Update` 的 `expect`。共享命名空间见下文「共享命名空间」 |
| `Forget(ctx, id)` / `Purge(ctx)` | 使一条记录失效 / 删除整个命名空间。记录向量在 `Index` 的 `append(ns, "#"+scope)` 下（实体在其下的 `#entity`），键形如 `ID#实例号.ContentRev#模型摘要`，`scope` 可从 `CacheVersion` 取得，据此核对遗忘后的清理 |
| `Rewound(ctx, session, to, seq)` | 宿主在 `session.Rewind` 后调用（推荐使用 `execution.RewindSession` 或 `Scope.RewindSession` 联动调用以免遗漏）：有消息被遮蔽的轮次整轮失效，来自这些轮次的关系派生与实体名称删除，只被它们取代的旧记录与旧关系恢复（连续取代时看最终的取代者，一次退回多轮与以任意顺序逐轮退回结果相同；已被退回的记录不会因之后的回退恢复）；回退点切开一轮时为可见部分补登抽取任务；回退时仍在进行的轮次之后登记会被截断或丢弃；`seq` 是 `session.Rewind` 返回的回退事件序号，之后开始的轮次不受影响。返回错误时用相同参数重试：记录与关系已提交后只剩向量索引写入失败的，重试不会补写，改用 `Reindex`（Worker 或 `RunMaintenance` 每 `ReindexEvery` 轮也会补齐） |
| `Reindex(ctx, force)` | 为缺少当前版本向量的记录与实体补写向量（`force` 时全部重写），删除过期的键；换嵌入模型或升级后运行，不写记录。单个对象无法嵌入时继续处理其余对象，返回的错误带对象 ID；服务不可用、预算耗尽或写索引失败时停止 |
| `Prune(ctx)` | 按 `Retention` 删除过期、超出容量与超过保留期的失效记录，以及保留期外的已完成任务与回退标记；Worker 处理完一批任务后执行 |
| `Enqueue` / `Job` / `DroppedJobs` | 登记抽取任务（Builder 在每轮结束登记）/ 查询任务状态，已完成的任务带统计 `Stats`（写入的记录与关系、丢弃的关系、复核不成立而降级的整理决定 `Conflicts`、模型给出不存在的 target 而降级为新增的整理决定 `InvalidTargets`）/ 因作用域切换、遗忘、回退或 state 超限而丢弃的任务数。完成记录按 `Retention.InvalidRetention` 删除，之后回放再次登记同一任务会重新调用模型抽取；登记的轮次之后发生过遗忘的任务仍按遗忘序号丢弃，被遗忘的内容不会学回。重试登记要沿用同一个 `Job.Key`：任务待处理或保留期内已完成时再次登记不会重复抽取；要保证回放不重抽，把 `InvalidRetention` 设得比最长回放延迟更长；无 ID 的 `Remember` 不受这个判重保护 |
| `Run` / `ProcessPending` | Worker：每轮先执行 `Maintain`，再处理各命名空间的待处理任务；多个实例同时运行时由锁保证同一时刻只有一个在处理。任务提交之后写向量索引失败时任务仍算完成，错误随本轮返回，缺失的向量由下一轮维护补齐 |
| `Maintain(ctx)` / `RunMaintenance(ctx, interval, onError)` | 不需要模型的维护：完成 Purge 遗留的旧作用域清理、Forget 崩溃后残留的向量清理、到 `EraseWithin` 时把已遗忘内容从基础快照中擦除，每 `ReindexEvery` 轮补写向量并清理过期的删除标记。**不运行 Worker 的部署必须运行 `RunMaintenance`** |
| `Tools()` | `memory_search`、`memory_save`、`memory_replace`（以新内容取代旧记录）、`memory_forget`；`memory_search` 的 query 最长 2000 字节（工具参数校验按 UTF-8 字节计 `maxLength`）；结果与召回块共用 `RecallRunes` 额度（按条目 JSON 计，外层结构不计），带事件时间的记录在结果里多一个 `occurred` 字段，`memory_replace` 的新记录继承被取代记录写明的事件时间（工具本身没有时间参数）；放不下的条数记在 `omitted`；`memory_save`、`memory_replace` 拒绝放不进召回块或单条检索结果的正文（`KindInvalidInput`），`Remember` 不受此限；`memory_search` 声明 `ReadOnly` 与 `UntrustedOutput`，运行有污点后仍可直接调用，结果给运行加 `tool:memory_search` 污点，信任记忆的宿主用 `DispatchConfig.MetadataOverrides` 清除；三个写工具不是只读，有污点后需要审批 |
| `Close()` | 等待 `TrackAccess` 的后台访问写入完成，之后的召回照常可用但不再登记访问；不关闭宿主传入的存储，可重复调用 |
| `MigrateFromStore(ctx, src, namespaces, opts)` | 从 G0 的 `store.Store` 迁入记录，见下文"从 G0 迁移" |

## 时序知识图谱

`Config.Graph` 为真时，抽取同时输出实体与关系。每条关系以 `from` 指向同一次抽取中的一条记录，缺少合法 `from` 的关系丢弃。关系与实体名称记下依据的记录：记录被遗忘、改写正文或回退时，只由它支撑的关系失效、名称删除，由它合并或反思出的记录随之失效，相关社区删除后重写。

- 实体：先按类型与规范化名称（含别名）精确匹配；匹配不到的取名称向量或字符对相似的同类型实体为候选，由模型一次判定是否为同一对象，判为重复时名称并入别名。翻译名需要配置 `Embedder` 才能找到。
- 关系：带有效期，生效时间是对话发生的时间。`exclusive` 的谓词（如"住在"）出现新客体时旧边失效并指向新边，迟到的旧事实写入即失效；`Edge.ValidAt(t)` 查询某一时刻成立的关系。
- 召回：以查询中出现的实体与召回记录的实体为种子，取 `GraphHops` 跳内的有效边，按 Personalized PageRank 取至多 `GraphRelations` 条，放入召回块并由 `memory_search` 返回；也可直接调用 `Related`。
- 社区：`Config.Communities` 为真时，Worker 处理完一批任务后用标签传播划分社区，为成员或关系变化的社区请求模型写摘要（`RefreshCommunities` 可手动执行）；召回时附上与种子最相关的 `GraphCommunities` 个摘要。

## 分布式部署

多个进程共享同一份长期记忆时，缓存与向量索引需要换成外部后端：

| 组件 | 进程内默认 | 共享后端（`goagent-contrib`） |
|---|---|---|
| 模型调用缓存 | `cache.SimpleCache` | `github.com/kart-io/goagent-contrib/cache/redis`（Redis 7 及以上，单机、哨兵与 Cluster） |
| 向量索引 | `memory.MemoryIndex` | `github.com/kart-io/goagent-contrib/memory/pgvector` |

换法：Redis 缓存实现 `cache.Bytes` 与 `cache.Tagged`，作为 `builder.ModelCache.Cache` 传入；pgvector 实现 `memory.Index`，作为 `memory.Config.Index` 传入。自行实现 `memory.Index` 时用 `memorytest.RunIndex` 验证契约。

部署须知：

- **所有实例使用相同的 `TagKey`**：标签是 HMAC，`TagKey` 不同则同一记忆在各实例上的标签不同，`DeleteTag` 删不到其他实例写的条目。
- **每个持有记忆的进程都要接上擦除**：包括只跑 `memory/worker` 的进程，它执行的 `Forget`、`Purge` 也要通过 `OnErase` 调到共享缓存。
- **切换缓存**：混合部署期间（部分实例仍用 `SimpleCache`）删除不会到达本地缓存，跨实例删除承诺不成立。建议一次性切换，或切换期间关闭 ModelCache。从 Redis 回退到本地无需迁移数据，Redis 中的条目按 TTL 过期。
- **切换向量索引**：切到 pgvector 后表为空，召回暂时只有非向量分；宿主对现有命名空间逐个调用 `Reindex(ctx, false)` 回填。回退到本地索引同样靠 `Reindex`。
- **Redis 淘汰策略**：令牌设计使“删除后读不到”不受淘汰影响；“返回时已物理删除”要求 `maxmemory-policy` 为 `noeviction`（或用量不触及 `maxmemory`），否则被淘汰的成员集合会让部分条目只能等 TTL 回收。
- **换嵌入模型**：`Index` 允许同一命名空间共存不同维度的向量，`Search` 只考虑与查询同维度的向量。维度变化时，旧向量因维度不同被 `Search` 跳过、不占名额，`Reindex(ctx, false)` 写入新键并删除旧键；同维度换模型时，旧向量仍会进入 `Search` 结果，靠 `adopted` 按模型过滤，占用前 k 名额、召回条数可能少于 k，须 `Reindex` 清理。

## 评测

`memory/memeval` 与 `scripts/memeval` 在 LongMemEval、LOCOMO 上对比只看最近原文的基线与长期记忆、图谱、社区各配置，见设计文档第 6 节。

## 抽取流程

1. 轮次结束（含中止）后 Builder 登记任务，Key 为 `会话 ID/轮次起始序号`（如 `s1/1`；回退切开一轮时补登的任务为 `会话 ID/起始/截止`），重复登记不产生新任务。
2. Worker 读日志前先做 `session.CheckSchema`，旧格式日志的任务直接记为 failed、不重试；再从会话日志读该轮的消息（跳过 `memory_search`、`memory_save`、`memory_replace`、`memory_forget` 的调用与结果）。轮次已被退回时跳过；中止的轮次只写一条教训。
3. 抽取模型输出候选；每个候选与同类最相似的 `ReconcileCandidates` 条旧记录比较，判定新增、合并更新、否定旧记录或忽略。相关性大于 0 即入选，没有更高的下限；没有入选记录时直接新增，不请求模型。候选可带事件时间，Worker 按对话时间的时区解析成 `Occurred`：fact、skill 没有结束时间表示持续至今，结束时间与开始不在同一天的也按持续至今处理；episode、reflection 只有日期时取整天，带时分时取时间点；只有结束时间、结束早于开始或格式不对的不记事件时间。合并更新时候选没给事件时间，新记录照抄被合并记录写明的 `Occurred`；否定旧记录时不继承。
4. 未参与反思的情景累计重要度达到 `ReflectionThreshold` 时提炼结论。
5. 记录 ID 由任务 Key 与序号决定，崩溃后重做同一任务覆盖而不是重复；失败后等到 `Job.RetryAt` 再试，间隔从 1 秒起每次翻倍、最多 5 分钟，满 `JobAttempts` 次标记 failed；业务拒绝（`KindRejected`，如模型按内容策略拒答）不重试，直接标记 failed。回复不是合法 JSON 时，同一次尝试内把原回复交回模型修正一次，所以每个请求在一次尝试内至多发两次；因截断（`finish_reason` 不是 `stop`）的回复不修正。
6. 任务存于命名空间的 state，与登记它的作用域绑定：Purge 之后旧作用域的任务随之消失，处理中的任务写回时发现作用域已切换即丢弃；登记之后该命名空间发生过 Forget 的任务也丢弃，不让遗忘的内容被重新抽取。丢弃计入 `DroppedJobs`。

多个 Worker 可以同时运行，同一时刻只有持锁的一个在处理。每个命名空间的记录、图谱与待处理任务存于单个按块增量提交的状态块中（默认 `MaxStateBytes` 为 8 MiB）。在 `TestStateBenchmarkReport`（真实中文 + UUID，含图谱实体/关系/社区与 3,000 条已完成作业）实测下：单命名空间 5,000 条记录解压后约 7.8–8.5 MiB（落盘 4.5–6.4 MiB），`mutate` p95 约 13.1ms、串行吞吐约 83–84/s、端到端召回热/跨实例/冷 p95 约 0.1–0.6ms / 2.0–2.3ms / 14.9–19.4ms。规模接近或超过约 5,000 条带图谱记录时，应通过 `Retention.MaxRecords` 控制命名空间容量，或按业务需求显式调大 `MaxStateBytes` 与 `StateCacheBytes`。

## Worker 回复格式

`Model` 的每次回复取第一个 `{` 到最后一个 `}` 之间的内容解析为 JSON，可以带代码块或前后说明。各类请求期望的字段（以 `worker.go`、`graph.go`、`community.go` 中的提示词与结构体为准）：

| 请求 | 回复 |
|---|---|
| 抽取 | `{"language":"…","memories":[{"kind":"fact\|episode\|skill","content":"…","keywords":[],"entities":[],"importance":0.0,"occurred_from":"","occurred_to":""}]}`，两个时间字段写成 `2006-01-02` 或 `2006-01-02 15:04`，可留空；`Graph` 为真时同一对象另含 `"relations":[{"from":0,"subject":{"name":"…","type":"…","aliases":[]},"predicate":"…","object":{…},"fact":"…","exclusive":true}]`，`from` 是 `memories` 的下标；`language` 是模型先写出的对话语言，解析时忽略 |
| 整理 | `{"op":"add\|update\|invalidate\|noop","target":"已有记忆的 id","content":"update 时合并后的完整内容"}` |
| 教训（中止的轮次） | `{"lesson":"…","keywords":[],"importance":0.0}`，`lesson` 为空时不写 |
| 反思 | `{"insights":[{"content":"…","keywords":[],"importance":0.0}]}` |
| 实体判重 | `{"resolutions":[{"index":0,"duplicate_of":"候选实体的 id，不是同一对象时为空串"}]}` |
| 社区摘要 | `{"language":"…","name":"…","summary":"…"}` |

## 从 G0 迁移

G0 把记录与图谱以 JSON 文本存在 `store.Store` 中。升级步骤：

1. 停止 Agent 流量与 Worker，让持久运行结束；备份旧存储与旧索引。
2. 配置 `Durable`；需要数据回滚能力时设置 `RollbackWindow`。
3. 迁移：

   ```go
   report, err := mem.MigrateFromStore(ctx, memory.MigrationSource{Store: oldStore, Index: oldIndex},
       [][]string{{tenantID, userID}}, memory.MigrateOptions{ClearLegacy: true})
   ```

   每个命名空间两阶段提交，失败或冲突（`report.Namespaces[i].Status`）处理后重跑即可，已迁移的不再导入，Purge 之后重跑也不会导入。只迁入记录，没有取代者的失效记录视为已遗忘并清空正文；关系、实体与社区由之后的抽取重建。旧任务列在 `report.Jobs`，不迁入；`report.Unlisted` 是旧任务中出现、但不在清单里的命名空间。`ClearLegacy` 删除这个命名空间的旧数据、它的旧任务与旧向量。
4. 恢复流量，启动 Worker（或 `RunMaintenance`）。

回滚数据时从迁移前的备份恢复，再按 `Deletions` 重放回滚窗口内的遗忘与 Purge；没有开启删除日志时，迁移后遗忘的内容会重新出现。

## 代码结构

```text
memory/
├── record.go   # Record、Kind、命名空间
├── job.go      # 抽取任务、待处理队列、Maintain
├── migrate.go  # 从 G0 的 store.Store 迁移
├── durable_state.go # 命名空间 state 的读写（mutate/read）
├── index.go    # Index 接口与进程内 MemoryIndex
├── memory.go   # Memory：写入、召回、遗忘、保留
├── worker.go   # 抽取、整理、教训与反思
├── graph.go    # 实体判重与带有效期的关系
├── rank.go     # 多跳召回与 Personalized PageRank
├── community.go # 标签传播划分社区与社区摘要
├── tools.go    # memory_search / memory_save / memory_replace / memory_forget
└── memeval/    # LongMemEval、LOCOMO 评测
```
