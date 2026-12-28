# cache Bug 审核

## 结论

> 主会话复核（12-28-2026 22:38:08）：3 条均已重跑复现并对照源码，成立，定级不变。存疑 1 的共享底层数组已重现，是否算缺陷仍取决于约定，保持存疑。移交 `tools-sub` 的 1 条已重跑复现，补记为 `tools-sub-16`。

- P0×0、P1×0、P2×0、P3×3，三条均已复现；存疑 1；移交 1。
- 没有发现跨租户串读、标签漏删、旧值复活、清理协程泄漏或重复关闭崩溃。
- 最值得先处理的两条：
  1. `cache-01`：README 与缓存指南写"ttl <= 0 时取 5 分钟"，实际永不过期。照文档传 0 会一直读到旧值，默认又不限条目数。
  2. `cache-02`：`WithMaxEntries` 的淘汰在并发下不准，既会多删有效条目，也会在写入全部结束后仍超过上限。
- 本目录没有单飞合并、回填、语义缓存和外部后端，任务中的相应风险点不适用。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `cache/base.go` | 147 | 是 | cache-03 |
| `cache/bytes.go` | 9 | 是 | 无 |
| `cache/errors.go` | 13 | 是 | 无 |
| `cache/simple_cache.go` | 354 | 是 | cache-01（文档与此处不符）、cache-02、存疑 1 |
| `cache/tagged.go` | 74 | 是 | 无 |
| `cache/cachetest/cachetest.go` | 259 | 是 | 无 |

非测试文件 6/6 读完。目录内测试与 `README.md` 也已读，用于判断既有约定。

现有测试 `go test -race -count=1 ./cache/...` 通过。以下复现均用 `-overlay` 注入，草稿在 `/private/tmp/claude-501/s/187260844782/scratchpad/cache/`（`bh_test.go`、`bh2_test.go`、`mw_test.go`），环境 go1.27.5 darwin/arm64。

## 发现

### cache-01 文档写"ttl <= 0 时取 5 分钟"，实际永不过期

- 严重度：P3（代码行为是有意的，错在文档；但照文档使用会得到永久旧值）
- 证据级别：已复现
- 位置：文档 `cache/README.md:39`、`docs/guides/CACHING_GUIDE_CN.md:16`、`docs/guides/CACHING_GUIDE.md:16`；代码 `cache/simple_cache.go:113-116`、`:66-71`
- 触发条件：`NewSimpleCache(0)` 或负数，或 `NewCacheFromConfig` 的 `DefaultTTL` 为 0，且 `Set` 也没有给出正的 ttl。
- 预期（README 与指南）：5 分钟后过期。
- 实际：条目永不过期。godoc 与 `CHANGELOG.md:1611` 已声明改为"0 = 不过期"，README 和中英文指南没有跟着改。默认不限条目数，内存也会随不同键持续增长。
- 复现：

```go
now := time.Now()
c := NewSimpleCache(0, WithoutBackgroundCleanup(), WithClock(func() time.Time { return now }))
_ = c.Set(ctx, "k", "v", 0)
now = now.Add(24 * 365 * time.Hour)
v, err := c.Get(ctx, "k")
```

```text
TestBHZeroTTLDoc: 一年后仍命中: v
```

- 修复方向：把三处注释改为"0 或负数表示不过期"。同时更正 `docs/guides/CACHING_GUIDE_CN.md:37` 的"`SimpleCache` 不提供容量限制"，它与 `WithMaxEntries` 及同一指南后文矛盾。

### cache-02 并发写入时，条目上限淘汰会多删，也会在写入结束后仍超限

- 严重度：P3（多删只降低命中率；超限条目数少，下一次插入新键时会再次淘汰）
- 证据级别：已复现（只经公开接口的自然并发）
- 位置：`cache/simple_cache.go:343-354`（`evict`）、`:332-340`（`remove`）、`:218-222`（`afterInsert`）
- 触发条件：设置了 `WithMaxEntries`，条目已满，多个协程并发写入。工具缓存中间件用同一实现（`tools/middleware/caching.go:150`），设置 `MaxEntries` 后同样受影响。
- 预期：`WithMaxEntries` 的 godoc 写明"超出时先回收过期条目，仍超出则淘汰其他条目"，即淘汰到上限为止，写入结束后不超过上限。
- 实际有两种偏差，根因都是 `evict` 的判断与删除不是一个原子步骤：
  1. 多删：多个淘汰者在 `:346` 都看到 `size` 超限，再各自到 `remove` 里排队取锁，取到锁后不复查，于是各删一条。上限为 1 时，两个写者会互删，两条都不剩。
  2. 超限残留：淘汰者遍历时拿到 `hot` 的旧条目，取锁前 `hot` 被 `Set` 覆盖，`CompareAndDelete`（`:336`）失败且不重试，遍历随即结束。覆盖写的 `loaded` 为 true，不触发淘汰（`:220`），所以只要没有新键写入，超限会一直保持。
- 复现一（先写满旧键，再由 N 个协程各写一个新键，全部结束后读 `GetStats().Size`）：

```text
TestBH2Evict:
上限 1、并发写 2：3000 轮中 15 轮少于上限，最少剩 0 条
上限 8、并发写 8：3000 轮中 871 轮少于上限，最少剩 5 条
上限 100、并发写 64：3000 轮中 942 轮少于上限，最少剩 95 条
```

- 复现二（上限 1，一个协程覆盖 `hot` 30 次，另一个写入一个新键）：

```text
TestBH2Over: 200000 轮中 535 轮结束后超过上限 1
```

- 复现三（占住 `tagMu` 固定上述交错，之后再覆盖 `hot` 100 次）：

```text
TestBHCapExceededDeterministic: 上限 1，全部写入结束后仍有 2 条
```

- 修复方向：淘汰时在 `tagMu` 内复查 `size` 再删除，删除当前条目而不是遍历时看到的旧条目；一轮结束仍超限则重试。只在锁内复查能解决多删，不能解决超限残留。

### cache-03 参数含非法 UTF-8 时，不同参数生成相同的键

- 严重度：P3（仓库内没有产品代码调用 `GenerateKey`，影响直接使用公开 API 的宿主）
- 证据级别：已复现
- 位置：`cache/base.go:66-72`
- 触发条件：`params` 中的字符串含不同的非法 UTF-8 字节，例如按字节截断的中文，或非 UTF-8 编码的文件名。
- 预期：godoc 写明"根据提示和参数生成唯一的缓存键"；`cache/README.md:101` 写明无法序列化时返回错误，"不会退化成相同的键"。
- 实际：`codec/json` 默认按 v1 规则把非法字节替换为 U+FFFD，不报错，两组参数得到同一个键，后一组会读到前一组的结果。`prompt` 与 `GenerateKeySimple` 的各段直接按原始字节求摘要，不受影响。
- 复现：

```go
a, e1 := g.GenerateKey("p", map[string]any{"path": "报告\xe4"})
b, e2 := g.GenerateKey("p", map[string]any{"path": "报告\xe5"})
```

```text
TestBHKeyUTF8: 不同参数同键 llm:babdf542470c44e4e517f0af13b8f6c61bffda861637732a89fb27814b4f62b0 err=<nil>,<nil>
```

- 修复方向：生成键时拒绝非法 UTF-8（返回 `KindInvalidInput`），不要改变 `codec/json` 的默认规则。合法参数的键保持不变。

## 存疑

1. **`SimpleCache` 的字节接口与调用方共享底层数组。** `SetBytes`/`SetTagged` 保存传入的切片（`cache/simple_cache.go:175-177`、`cache/tagged.go:20-22`），`GetBytes` 直接返回内部切片（`:162-172`）。
   - 已实测：写入后改缓冲区，缓存从"订单1"变为 `"XXX单1"`；修改 `GetBytes` 的返回值，再次读取从 `"abc"` 变为 `"Zbc"`。
   - 不定为 bug 的原因：`interfaces/cache.go` 的 `ByteCache`、`TaggedCache` 没有写明切片归谁所有。仓库内唯一使用者 `builder/model_cache.go` 每次写入新编码的字节，读取后先转成字符串再解码（`builder/model_cache_key.go:153-163`），不受影响。
   - 缺少的证据：契约上是否允许调用方复用或修改切片。最短验证步骤：由接口负责人确认。若允许，则实现应复制，`cachetest.RunTagged` 也应补用例；若不允许，则在接口 godoc 写明。

## 已排除

| 怀疑 | 排除理由 |
|---|---|
| 键的各段拼接有歧义 | 每段带长度前缀（`base.go:80-86`）；前缀后接定长摘要，不同前缀不会撞键 |
| 无锁 `Set` 与 `SetTagged`、`DeleteTag` 交错造成漏删 | 带标签条目只在 `tagMu` 内写入，`untagStale` 保留当前条目的标签；逐一推演交错后成立，已有测试覆盖 |
| 覆盖写后沿用旧的过期时间，或过期清理误删新值 | 每次写入都换成新的条目指针，`remove` 用 `CompareAndDelete` 比较指针 |
| 单条 ttl 为负时改用默认值，而不是立即过期 | README 与指南已声明"ttl <= 0 时使用构造时的默认 TTL" |
| 极大 ttl 溢出 | 实测 ttl 为 `math.MaxInt64` 纳秒时仍能命中，清理时刻也在 `UnixNano` 范围内 |
| 重复或并发 `Close` 崩溃、清理协程泄漏 | 实测 8 个协程并发关闭后再次关闭均正常；`Close` 会等待协程退出，不调用则泄漏是文档声明的使用要求 |
| 计数先删后加，短暂为负导致漏淘汰 | 待加的一方加完后自己会判断上限，最终计数正确 |
| `Get`/`Set` 共享任意 Go 值的引用 | 通用接口按引用存放；工具缓存中间件在写入和读取两侧都克隆 |
| 未命中与空值混淆 | 未命中返回 `ErrCacheMiss`，`nil` 值返回 `nil` 错误 |
| 错误或部分结果被缓存、后端故障被吞 | `SimpleCache` 没有加载逻辑，也没有外部后端；是否写入由调用方决定 |
| `Deletes`、`Evictions`、`MaxSize` 始终为 0 | README 只声明填写 `Hits`、`Misses`、`Size`、`HitRate` |
| 恰好到期的时刻仍命中 | 只差一个时钟刻度，契约没有规定端点归属 |
| 惰性模式下只读不写时，其他过期键不回收 | 过期值不会被返回；文档没有承诺读取会清扫其他键 |
| `ErrCacheMiss` 与其他 `KindNotFound` 错误混淆 | `errors.Error` 没有自定义 `Is`，`errors.Is` 按指针和错误链匹配 |
| `cachetest` 的并发用例误报或偶发失败 | 只依赖 `DeleteTag` 的开始与返回顺序，序号推演成立 |

## 移交

- **`tools/middleware/caching.go` 的 `defaultCacheKeyFunc`（P3，已复现）**：与 `cache-03` 同因，但会直接返回错误结果。同一 `CallerID` 先后以 `path="a\xe4"` 和 `path="a\xe5"` 调用列入 `WithReadOnlyTools` 的工具，第二次没有执行工具，返回了第一次的结果：

```text
TestBHToolKeyUTF8: calls=1 第二个参数得到 "a\xe4" err=<nil>
```

  从 JSON 解码得到的模型参数中，非法字节在解码时已被替换，因此主要影响宿主直接以 Go 值构造参数的调用。该函数约定参数无法序列化时返回空键、不缓存，非法 UTF-8 可同样处理。`tools-sub` 报告对该文件记为"无"，需要补记。
