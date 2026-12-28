# memory Bug 审核

范围：`memory/*.go` 根包非测试文件，不含 `memeval`、`memorytest`。基线提交 `80583171`。

## 结论

> 主会话复核（12-28-2026 22:25:16）：6 条均已重跑复现，主要位置已对照源码，成立；定级不变。存疑项未复核。

- P0：0；P1：2；P2：4；P3：0。6 条全部有失败测试（已复现）。另有存疑 2 条。
- memory-01（P1）：一次回退跨过连续取代链（A 被 B 取代、B 被 C 取代）时，最早的事实 A 不恢复；分两次退到同一位置则会恢复。
- memory-02（P1）：Worker 对失败任务零间隔重试，模型短暂故障几十毫秒就用完 3 次机会，任务永久 `failed`，该轮记忆丢失，且不能用同一 Key 重新登记。
- memory-03（P2）：压缩期间执行的 `Forget` 丢失擦除标记，正文留在基础快照里，违反 `EraseWithin` 承诺。

## 逐文件记录

共 32 个文件，已通读 32 个。测试文件只按需查阅，没有逐份通读。

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `memory/access.go` | 178 | 是 | 无 |
| `memory/background_budget.go` | 252 | 是 | memory-06（相关） |
| `memory/builder_contract.go` | 128 | 是 | 无 |
| `memory/cache_version.go` | 54 | 是 | 无 |
| `memory/cascade.go` | 610 | 是 | 无 |
| `memory/community.go` | 371 | 是 | 存疑 2 |
| `memory/deletions.go` | 58 | 是 | 无 |
| `memory/derivation.go` | 59 | 是 | 无 |
| `memory/derivation_worker.go` | 196 | 是 | 无 |
| `memory/durable_state.go` | 369 | 是 | 无 |
| `memory/erase.go` | 69 | 是 | 无 |
| `memory/errors.go` | 10 | 是 | 无 |
| `memory/graph.go` | 514 | 是 | 存疑 1 |
| `memory/index.go` | 144 | 是 | 无 |
| `memory/indexing.go` | 360 | 是 | memory-05 |
| `memory/job.go` | 424 | 是 | memory-02、04、06 |
| `memory/list.go` | 155 | 是 | 无 |
| `memory/memory.go` | 1033 | 是 | memory-01 |
| `memory/migrate.go` | 292 | 是 | 无 |
| `memory/rank.go` | 216 | 是 | 无 |
| `memory/recall.go` | 591 | 是 | 无 |
| `memory/recall_index.go` | 341 | 是 | 无 |
| `memory/record.go` | 237 | 是 | 无 |
| `memory/rewind.go` | 121 | 是 | 无 |
| `memory/scope.go` | 126 | 是 | 无 |
| `memory/shared.go` | 68 | 是 | 无 |
| `memory/state_cache.go` | 163 | 是 | 无 |
| `memory/state_codec.go` | 379 | 是 | 无 |
| `memory/state_head.go` | 590 | 是 | memory-03 |
| `memory/state_tx.go` | 367 | 是 | memory-03 |
| `memory/tools.go` | 345 | 是 | 无 |
| `memory/worker.go` | 1132 | 是 | memory-02、06 |

## 发现

复现均用 `go test -overlay=<json> -run '^TestBH' ./memory/ -v` 注入包内测试，在 FileStore 上运行。

### memory-01 一次回退跨过连续取代链时，最早的记录不恢复

- 严重度：P1；证据级别：已复现
- 位置：`memory/memory.go:810-829`；关系部分同类判断在 `memory/memory.go:838-845`（仅读码，未复现）
- 触发条件：A（未被退回的轮次）被 B 取代，B 又被 C 取代，B、C 都来自被退回的轮次；宿主调用一次 `Rewound` 退到 B 之前。Worker 的更新判定或 `memory_replace` 连续改同一事实两次即可形成。
- 机制：第一个循环只把“有效”的记录改为 `rewound`（`:812`），B 早已失效，原因仍是 `superseded`。恢复条件要求 A 的直接取代者 `InvalidReason == ReasonRewound`（`:822`），因此 A 不恢复，之后再对同一位置回退也不会恢复。
- 预期：godoc（`memory/memory.go:776`）写明“退回的轮次不再留下记忆，也不会带走更早轮次的事实”。先退到 B、C 之间再退到 A、B 之间时 A 会恢复，同一终点应得到同样结果。设计 `MEMORY_G2_DERIVATION.md` 第 4 节只描述单级算法，没有把取代链声明为取舍。
- 影响：A、B、C 全部失效，用户的事实从召回中消失；A 过 `InvalidRetention` 后被物理删除。

```go
func bhChain(t *testing.T) (*Memory, context.Context) {
	m := newMemory(t, Config{})
	ctx := WithNamespace(context.Background(), "u")
	src := func(from int64) []Source { return []Source{{Session: "s", From: from, To: from}} }
	_, err := m.Remember(ctx, Record{ID: "a", Content: "用户住在上海", Importance: .5, Sources: src(1)})
	require.NoError(t, err)
	for _, x := range []struct {
		id, c, old string
		seq        int64
	}{{"b", "用户住在杭州", "a", 5}, {"c", "用户住在北京", "b", 9}} {
		_, err = m.remember(ctx, Record{ID: x.id, Content: x.c, Importance: .5, Sources: src(x.seq)}, "", x.old)
		require.NoError(t, err)
	}
	return m, ctx
}

func TestBHRewindChain(t *testing.T) {
	m, ctx := bhChain(t)
	require.NoError(t, m.Rewound(ctx, "s", 6))
	require.NoError(t, m.Rewound(ctx, "s", 3))
	step := stateOf(t, m).Records
	t.Logf("逐步回退：a=%q b=%q c=%q", step["a"].InvalidReason, step["b"].InvalidReason, step["c"].InvalidReason)
	require.True(t, step["a"].Valid())
	m, ctx = bhChain(t)
	require.NoError(t, m.Rewound(ctx, "s", 3))
	once := stateOf(t, m).Records
	t.Logf("一次回退：a=%q b=%q c=%q", once["a"].InvalidReason, once["b"].InvalidReason, once["c"].InvalidReason)
	require.True(t, once["a"].Valid(), "一次回退到同一位置，a 应同样恢复")
}
```

```
逐步回退：a="" b="rewound" c="rewound"
一次回退：a="superseded" b="superseded" c="rewound"
Error: Should be true   一次回退到同一位置，a 应同样恢复
```

- 修复方向：沿 `SupersededBy` 跳过来源同样被退回的中间记录，直到找到终点；终点因回退失效则恢复，终点仍有效或被遗忘则不恢复。关系的恢复条件一并核对。

### memory-02 失败任务零间隔重试，短暂故障使任务永久失败

- 严重度：P1；证据级别：已复现
- 位置：`memory/worker.go:41-49`、`memory/worker.go:152`、`memory/job.go:221-227`
- 触发条件：Worker 用 `Run` 运行，模型、会话存储或嵌入服务短暂返回普通错误（如 503、限流）。
- 机制：任务失败记入任务，`ProcessPending` 返回 `n>0, nil`；`Run` 据此取 `wait=0` 立即重试。默认 `JobAttempts=3`（`constants/memory.go:31`），三次机会在同一次故障内用完。`failed` 任务留在 `Jobs` 中，`Enqueue` 视同一 Key 为已登记（`memory/job.go:93-100`），包内没有重置失败任务的公开入口。
- 预期：重试应能跨过短暂故障。`memory/README.md:143` 只写“失败按 `JobAttempts` 重试后标记 failed”，没有声明立即重试；同包的派生任务有退避（`docs/guides/MEMORY_RUNTIME_CN.md:28`）。
- 边界：宿主传入的模型客户端如果自带重试与退避，影响会减轻。
- 影响：一次短于 2 秒的故障会让期间处理的全部待抽取轮次丢失记忆；`onError` 也收不到通知。

```go
func TestBHRetryNoBackoff(t *testing.T) {
	var calls atomic.Int64
	start := time.Now()
	var last time.Duration
	m := workerMemory(t, Config{Model: &lockedModel{reply: func(string, string) (string, error) {
		calls.Add(1)
		last = time.Since(start)
		return "", errors.New("503 暂时不可用")
	}}})
	ctx := WithNamespace(context.Background(), testNS...)
	from, to := appendTurn(t, m.cfg.Sessions, "s", false, llm.UserMessage("一个事实"))
	require.NoError(t, m.Enqueue(ctx, Job{Key: "k", Namespace: testNS, Scope: initialScope, Session: "s", From: from, To: to}))
	run, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	start = time.Now()
	_ = m.Run(run, nil)
	j, _, err := m.Job(ctx, "k")
	require.NoError(t, err)
	t.Logf("调用 %d 次，最后一次在启动后 %v；状态 %s", calls.Load(), last, j.Status)
	require.NotEqual(t, JobFailed, j.Status, "一次短于 2 秒的模型故障使任务永久失败")
}
```

```
调用 3 次，最后一次在启动后 37.60725ms；状态 failed
```

- 修复方向：任务持久记录下次可重试时间，沿用派生任务的有界退避；`Run` 只在有实际进展时取 `wait=0`。

### memory-03 压缩期间的 Forget 丢失擦除标记，正文留在基础快照

- 严重度：P2；证据级别：已复现
- 位置：`memory/state_head.go:431-453`、`memory/state_head.go:491-507`；`Erase` 的判定在 `memory/state_tx.go:71-94`
- 触发条件：记录只在覆盖层（写入后还没压缩过）；压缩者已读取 head 并把含正文的新快照写入槽位，尚未切换 head；此时另一写者 `Forget` 这条记录。压缩写槽位期间不持 head 锁，这种交错是设计允许的。
- 机制：`Forget` 时记录不在当时的基础快照中，变更不带 `Erase`。`switchBase` 保留该变更并切到含正文的新快照，只看 `kept.erasing()`，得到 false，把 `ErasePending` 清零。
- 预期：`MEMORY_GOVERNANCE.md:46` 与 `MEMORY_G1_INCREMENTAL.md` 第 6 节承诺基础快照中的旧内容在 `EraseWithin`（默认 5 分钟）内物理擦除。
- 影响：读取立即看不到正文，但存储中的残留没有时限，直到其他条件触发下一次压缩；低写入量的命名空间可能长期残留。

```go
func TestBHCompactForget(t *testing.T) {
	st := newHookStore(t)
	m := manualCompaction(durableMemory(t, st, Config{}))
	now := time.Unix(1_800_000_000, 0)
	m.now = func() time.Time { return now }
	ctx := WithNamespace(context.Background(), testNS...)
	_, err := m.mutate(ctx, testNS, "", addRecord("base"))
	require.NoError(t, err)
	require.NoError(t, m.compact(ctx, testNS, true, true))
	_, err = m.Remember(ctx, Record{ID: "secret", Content: "机密内容甲乙丙", Importance: .5})
	require.NoError(t, err)
	done := false
	st.h.afterSave = func(_, id string) error {
		if !done && (id == baseID(0) || id == baseID(1)) {
			done = true
			require.NoError(t, m.Forget(ctx, "secret")) // 此时压缩者不持 head 锁
		}
		return nil
	}
	require.NoError(t, m.compact(ctx, testNS, true, true))
	require.True(t, done)
	st.h.afterSave = nil
	h := headOf(t, m)
	t.Logf("ErasePending 是否为零：%v", h.ErasePending.IsZero())
	now = now.Add(24 * time.Hour)
	_, err = m.mutate(ctx, testNS, "", addRecord("trigger"))
	require.NoError(t, err)
	require.NoError(t, m.compact(ctx, testNS, false, true))
	require.NotContains(t, scopeText(t, m), "机密内容甲乙丙", "遗忘 24 小时后正文仍在基础快照")
}
```

```
ErasePending 是否为零：true
Error: ... should not contain "机密内容甲乙丙"   遗忘 24 小时后正文仍在基础快照
```

- 修复方向：`switchBase` 对保留的变更按新基础快照重算 `Erase`（该键在 `nb` 中存在，且变更为删除或擦除过），再决定 `ErasePending`。

### memory-04 Maintain 的索引修补失败后登记已丢，残留向量不再清理

- 严重度：P2；证据级别：已复现
- 位置：`memory/job.go:382-389`、`memory/job.go:396-398`
- 触发条件：未配置 `Background`；`Forget` 后删除向量失败（登记了 `queueIndex`），下一轮 `Maintain` 的 `Reindex(false)` 又失败，或进程在两步之间崩溃；该命名空间没有其他登记。
- 机制：先 `settle` 移除登记再 `Reindex`。先移除是为了不漏掉期间新提交的 `Forget`（`MEMORY_G1_STORAGE.md:371`），但失败后没有重新登记。周期性 `Reindex` 只覆盖仍有登记的命名空间（`:392-393`），所以不会再修补。
- 预期：`MEMORY_G1_STORAGE.md:585`“‘索引待清理’登记让 `Maintain` 清除残留”；`memory/worker.go` 的 `errIndexAfterCommit` 也承诺“已登记由维护补齐”。配置 `Background` 时失败会保留登记，两种模式不一致。
- 影响：被遗忘记录的向量长期留在索引中（召回时不被采用）；Worker 写入后缺失的向量也不再补齐，向量召回漏掉这些记录，直到宿主手动 `Reindex`。

```go
type bhIDsFail struct {
	Index
	fail *atomic.Bool
}

func (h bhIDsFail) IDs(ctx context.Context, ns []string) ([]string, error) {
	if h.fail.Load() {
		return nil, errors.New("索引暂不可用")
	}
	return h.Index.IDs(ctx, ns)
}

func (h bhIDsFail) Delete(ctx context.Context, ns []string, id string) error {
	if h.fail.Load() {
		return errors.New("索引暂不可用")
	}
	return h.Index.Delete(ctx, ns, id)
}

func TestBHMaintainLosesRegistration(t *testing.T) {
	base := NewMemoryIndex()
	var fail atomic.Bool
	m := newMemory(t, Config{Index: bhIDsFail{base, &fail}, Embedder: bigramEmbedder{}, EmbedModel: "v1", ReindexEvery: 2})
	ctx := WithNamespace(context.Background(), "u")
	_, err := m.Remember(ctx, Record{ID: "a", Content: "机密：项目代号青鸟", Importance: .5})
	require.NoError(t, err)
	fail.Store(true)
	require.Error(t, m.Forget(ctx, "a"))
	require.Error(t, m.Maintain(ctx)) // 索引仍不可用
	fail.Store(false)
	q, err := m.queued(ctx)
	require.NoError(t, err)
	t.Logf("失败后的登记数：%d", len(q))
	for range 10 {
		require.NoError(t, m.Maintain(ctx))
	}
	t.Logf("恢复后维护 10 轮，残留键：%v", indexKeys(base, []string{"u"}))
	require.Empty(t, indexKeys(base, []string{"u"}))
}
```

```
失败后的登记数：0
恢复后维护 10 轮，残留键：[a#1.1#3bfc269594ef]
```

- 修复方向：保持先移除的顺序，`Reindex` 失败时重新登记；要覆盖崩溃，则改为 `Reindex` 成功后按登记版本比较再移除（`Background` 模式已有类似结算）。

### memory-05 一个无法嵌入的对象阻塞其后所有对象的向量修补

- 严重度：P2；证据级别：已复现
- 位置：`memory/indexing.go:331-334`
- 触发条件：索引缺少若干对象的向量，其中 ID 排序靠前的一个持续嵌入失败，如正文超过嵌入模型的输入上限，或后台模式下超过 `MaxInputRunes`（`memory/background_budget.go:219`）。为已有记录新启用或更换嵌入模型时最容易遇到。
- 机制：`reindex` 按 ID 顺序逐个嵌入，第一个错误即返回；下次仍从同一对象失败，后面的对象与实体空间永远轮不到。
- 预期：单个对象失败不应使其他对象失去向量。返回的错误不含对象 ID，宿主也难以定位。

```go
type bhLimited struct{ bigramEmbedder }

func (e bhLimited) Embed(ctx context.Context, s string) ([]float32, error) {
	if len([]rune(s)) > 20 {
		return nil, errors.New("输入超过模型长度上限")
	}
	return e.bigramEmbedder.Embed(ctx, s)
}

func (e bhLimited) Embed(ctx context.Context, s string) ([]float32, error) {
	if len([]rune(s)) > 20 {
		return nil, errors.New("输入超过模型长度上限")
	}
	return e.bigramEmbedder.Embed(ctx, s)
}

func TestBHReindexBlocked(t *testing.T) {
	st := newHookStore(t)
	plain := newMemory(t, Config{Durable: st})
	ctx := WithNamespace(context.Background(), "u")
	_, err := plain.Remember(ctx, Record{ID: "a", Content: "这是一条超过嵌入模型输入长度上限的很长很长很长的记忆正文", Importance: .5})
	require.NoError(t, err)
	_, err = plain.Remember(ctx, Record{ID: "b", Content: "用户喜欢咖啡", Importance: .5})
	require.NoError(t, err)
	base := NewMemoryIndex()
	m := newMemory(t, Config{Durable: st, Index: base, Embedder: bhLimited{}, EmbedModel: "v1"})
	for range 3 {
		t.Log(m.Reindex(ctx, false))
	}
	t.Logf("索引键：%v", indexKeys(base, []string{"u"}))
	require.Len(t, indexKeys(base, []string{"u"}), 1, "b 可以嵌入，应有向量")
}
```

```
生成记忆向量：输入超过模型长度上限   （连续 3 次）
索引键：[]
Error: "[]" should have 1 item(s), but has 0   b 可以嵌入，应有向量
```

- 修复方向：记录该对象的错误（带 ID）后继续处理其余对象，最后合并返回；ctx 结束与预算耗尽仍立即停止。

### memory-06 后台预算池冻结时 Worker 零间隔空转

- 严重度：P2；证据级别：已复现
- 位置：`memory/worker.go:45-49`、`memory/worker.go:152`、`memory/job.go:217-220`
- 触发条件：配置了 `Background`，预算的父池被 `Freeze`，存在一个待处理的抽取任务，Worker 用 `Run` 运行。
- 机制：冻结的任务保持待处理且不计次数，`processEntry` 仍返回 `len(jobs)`，`Run` 取 `wait=0`。预算耗尽的任务有 `BlockedBudgetRootKey` 过滤，冻结没有。
- 预期：没有进展时按 `DefaultMemoryWorkerInterval`（2 秒）轮询。现有测试 `TestFrozenPoolDefersMaintenanceWithoutCountingAttempts` 的注释要求冻结轮次不放大写入，但只测了单次 `ProcessPending`，没有测 `Run`。
- 影响：冻结期间持续占用 CPU 与存储，每轮都加锁、扫描全部登记分片、读会话并写心跳，直到解冻。

```go
func TestBHFrozenSpin(t *testing.T) {
	st := newHookStore(t)
	pool, err := budget.NewDurablePool(budget.PoolConfig{Key: "tenant"}, st)
	require.NoError(t, err)
	b := maintenanceConfig(t, st, "unpooled", 1)
	b.Budget, err = budget.NewDurable(budget.Config{RootKey: "frozen", Version: "1", MaxModelRequests: 20, MaxReservedTokens: 100000, TokenPolicyVersion: "1"}, st, budget.WithParent(pool))
	require.NoError(t, err)
	m := workerMemory(t, Config{Durable: st, Background: b, Model: &scriptedModel{reply: func(string, string) (string, error) { return "{}", nil }}})
	ctx := WithNamespace(context.Background(), testNS...)
	from, to := appendTurn(t, m.cfg.Sessions, "s", false, llm.UserMessage("一个事实"))
	require.NoError(t, m.Enqueue(ctx, Job{Key: "k", Namespace: testNS, Scope: initialScope, Session: "s", From: from, To: to}))
	require.NoError(t, pool.Freeze(ctx, "租户欠费"))
	var rounds atomic.Int64
	st.h.before = func(op, _, id string) error {
		if op == "lock" && id == workerID {
			rounds.Add(1)
		}
		return nil
	}
	run, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_ = m.Run(run, func(err error) { t.Log(err) })
	t.Logf("2 秒内 Worker 轮数：%d", rounds.Load())
	require.LessOrEqual(t, rounds.Load(), int64(3))
}
```

```
2 秒内 Worker 轮数：199
```

- 修复方向：返回值区分“取出”与“有进展”，本轮只有冻结任务时等待正常间隔。可与 memory-02 一起修。

## 存疑

1. 实体改名后的 ID 冲突（可能 P3），`memory/graph.go:221`。实体 ID 由创建时的名称派生；原名因遗忘被移除、实体改用别名后，原名再次出现且判定为不重复时，新实体的 ID 等于旧实体，两者可能被合并。缺少提交阶段的实际结果。最短验证：建实体（两个来源各贡献一个名称），遗忘原名来源，再抽取一条含原名的关系，检查实体数。
2. `RefreshCommunities` 静默不做事（可能 P3），`memory/community.go:155-206`。`Config.Communities=false` 时返回 nil；后台模式下派生暂停或预算阻塞时也返回 nil。godoc 没有写明是否有意。最短验证：确认契约后断言返回值。

## 已排除

- 压缩提交未使用 head 锁返回的 ctx：租约由 `leasestore.Store` 按 ID 核对，`saveAll` 会拒绝失去租约的写入，不依赖 ctx 的值；`mutate` 的提交同样使用 `WithoutCancel`。
- `maintenanceParent` 丢弃 ctx 的值：`durable.Store` 的租约不存于 ctx 值，同上。
- `compact` 等锁被取消时的错误类型：`core/durable/runner.go` 的契约规定同时包装 `ErrLockUnavailable`。
- 取代时用新记录的 `CreatedAt` 作为失效时间：`replaces` 非空只来自 `memory_replace`，调用方不能指定 `CreatedAt`。
- Worker 写入的正文与向量键不一致：`createRecord` 不改写正文。
- 提交后写向量失败：设计第 14 节与 godoc 声明由 `Reindex` 修复。登记丢失的部分见 memory-04。
- 迁移混入子命名空间：`store.Store.Search` 的内置实现按精确命名空间读取；两阶段提交在各崩溃点重跑可补完，`Migrated` 置位后不再导入（读码，未另写测试）。
- 共享读授权：读集取持久化绑定与当前授权的交集；共享空间只还原记录，检索结果不含 ID，三个写工具在含共享读的轮次与会话中被拒绝（读码）。
- 索引召回与逐条打分不一致：覆盖层遮蔽、失效过滤与分母一致（读码，另有 `recall_index_test.go`）。
- 无 ID 的 `Remember` 重试写出两条、完成记录过期后重抽：审计文档 K-17 已记录。`Rewound` 须宿主调用：K-10 已记录。

## 移交

无。
