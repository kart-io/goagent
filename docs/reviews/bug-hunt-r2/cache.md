# cache Bug 审核（第二轮）

- 范围：`cache`、`cache/cachetest`；代码与基线 `093f5ff1` 一致（`git diff --stat 093f5ff1 HEAD -- cache` 为空）
- 环境：go1.27.5 darwin/arm64

## 结论

- 盲审：P0×0、P1×0、P2×2、P3×3，全部已复现。
- 盲审最重要的两条：`[]byte` 值与缓存内部共享底层数组，调用方复用缓冲区或改动读取结果会改掉缓存内容（r2-01）；键参数含非法 UTF-8 时，不同参数得到相同的键且不报错（r2-02）。
- 对比后成立 4 条，都是 P3：两轮一致 3、第一轮独有 0、否定 0、第二轮新增 1（r2-04）。r2-01 改为“仍存疑”，不计入成立数；r2-02 改取 P3。理由见“与第一轮对比”。

盲审独立性：审核规程（README）的进度表含其他目录的数量汇总，没有 cache 的条目；阶段一没有打开第一轮报告、项目纪要、提交说明，也没有查询 claude-mem。没有看到钩子注入的历史标题。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `cache/base.go` | 147 | 是 | r2-02 |
| `cache/bytes.go` | 9 | 是 | 无 |
| `cache/errors.go` | 13 | 是 | 无 |
| `cache/simple_cache.go` | 354 | 是 | r2-01、r2-03、r2-04、r2-05 |
| `cache/tagged.go` | 74 | 是 | r2-01 |
| `cache/cachetest/cachetest.go` | 259 | 是 | 无 |

测试文件按需阅读：标签、TTL、键、字节、惰性清理、配置测试已读；`simple_cache_bench_test.go` 与 `cache_test.go` 前半部分未读。原有测试 `GOWORK=off go test -race -short -count=1 ./cache/...` 通过。

## 发现

复现文件：`/private/tmp/claude-501/s/907756126884/scratchpad/r2/cache/r2_cache_test.go`。在仓库根目录执行（失败即复现）：

```bash
GOWORK=off go test -count=1 -v \
  -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/cache/overlay.json \
  -run '^TestR2' ./cache/
```

### cache-r2-01 字节值与缓存内部共享底层数组（P2，已复现）

- 位置：`cache/simple_cache.go:175-177`（`SetBytes` 直接存入调用方切片）、`:162-171`（`GetBytes` 直接返回内部切片）、`cache/tagged.go:20-22`（`SetTagged` 只复制标签，不复制值）。
- 触发条件：直接使用 `cache.Bytes`/`cache.Tagged` 的调用方在写入后复用缓冲区，或就地修改读取结果。
- 预期：`interfaces.ByteCache` 与外部后端共用一个契约，Redis 类后端天然不共享内存；换成 `SimpleCache` 不应改变结果。`SetTagged` 的注释专门说明标签切片会复制，值却没有复制，也没有说明。
- 实际：后续读取得到被改过的内容；并发读写同一切片时还会形成数据竞争。
- 证伪：仓库内两个使用方不受影响。`builder/model_cache.go` 写入新编码的字节、读取后只解码；`tools/middleware/caching.go` 写入和命中都做快照。所以只影响直接使用公开接口的宿主，定 P2。
- 复现：`TestR2BytesAliasing`

```text
写入后复用缓冲区：k1 = "mallo", 期望 alice
写入后复用缓冲区：k2 = "mallo", 期望 alice
修改读取结果后再读："Xlice", 期望 alice
```

- 修复方向：`SetBytes`、`SetTagged` 存入前与 `GetBytes` 返回前 `bytes.Clone`；一致性测试加上对应用例。

### cache-r2-02 `GenerateKey` 对含非法 UTF-8 的不同参数生成相同的键（P2，已复现）

- 位置：`cache/base.go:66-72`，经 `codec/json.Marshal` 的默认选项把非法字节替换为 U+FFFD。
- 触发条件：参数的字符串含非法 UTF-8（被截断的多字节文本、其他编码的文本、二进制标识），且只在这些字节上不同。
- 预期：godoc 写“根据提示和参数生成唯一的缓存键”；README 写参数无法序列化时返回 `KindInvalidInput`，“不会退化成相同的键”。
- 实际：两组参数的键相同，没有错误，调用方会取到另一组参数的缓存答案。`prompt` 按原始字节求摘要，没有这个问题。
- 复现：`TestR2KeyInvalidUTF8`，`"\xff"` 与 `"\xfe"`：

```text
a=llm:304e06072da7796427f9f627066bda02612ca873cf3688ba3b532055fe04e0f2 err=<nil>; b=llm:304e06072da7796427f9f627066bda02612ca873cf3688ba3b532055fe04e0f2 err=<nil>
```

- 修复方向：生成键时关闭 `jsontext.AllowInvalidUTF8`，让非法输入返回 `KindInvalidInput`。

### cache-r2-03 `WithMaxEntries` 的检查与淘汰不是原子的，并发时超限或多淘汰（P3，已复现）

- 位置：`cache/simple_cache.go:343-354`（`evict`）、`:332-340`（`remove`）、`:218-222`（只有新增键才检查上限）。
- 路径：
  - 超限：`Set(新键)` → `afterInsert` → `evict` 遍历到热点键的旧条目 → 另一协程的 `Set(热点键)` 换入新条目 → `remove` 的 `CompareAndDelete` 失败 → 遍历结束，不重试。覆盖写不检查上限，超限会一直保留到下次新增键。
  - 多淘汰：两个协程都读到 `size > maxEntries`，再各自删除一个条目，结果低于上限；两者互相淘汰时，刚写入的两个键都丢失。
- 预期：godoc 写“限制条目数：超出时先回收过期条目，仍超出则淘汰其他条目”。
- 实际：上限 1，4 个协程覆盖热点键、1 个协程插入新键，全部写入返回后仍有 2 个条目。
- 影响：超出量以并发覆盖的热点键数量为界，下次新增键时会再淘汰；多淘汰只降低命中率。定 P3。
- 复现：`TestR2EvictOverLimitNatural`（自然并发）、`TestR2EvictLeavesOverLimit` 与 `TestR2EvictTooMany`（持 `tagMu` 固定交错）：

```text
5000 次中 1417 次在全部写入返回后仍超限
所有写入返回并再覆盖 100 次后 Size=2, 上限 1
200 次中 36 次缓存被清空（上限 1，刚写入的两个键都丢失）
```

  次数随调度变化。

- 修复方向：在 `tagMu` 内完成“检查上限并删除当前条目”，按键 `LoadAndDelete`，不比较遍历时读到的旧条目。

### cache-r2-04 惰性模式下读取不回收其他到期条目，与 godoc 不符（P3，已复现）

- 位置：`cache/simple_cache.go:223-229`（惰性清理只在写入后触发）；`Get`（`:143`）与 `Has`（`:254`）只删除被访问的那个到期键。
- 预期：`WithoutBackgroundCleanup` 的 godoc（`:100-101`）写“以访问和写入驱动清理”“闲置期间到期数据在下次访问或写入回收”。
- 实际：写入停止后，只有读取的负载不会回收到期条目，内存一直占用到下一次写入。读取结果本身正确。
- 复现：`TestR2LazyReadNoReclaim`，用 `WithClock` 前移一天：`到期一天后又访问 2000 次，仍有 1000 个到期条目`。
- 修复方向：`Get`/`Has` 也检查 `nextCleanup`；或把文档改为“写入时清理，读取只回收被访问的键”。

### cache-r2-05 README 写 `ttl <= 0` 取 5 分钟，实际永不过期（P3，已复现）

- 位置：`cache/README.md:39`、`docs/guides/CACHING_GUIDE.md:16`、`docs/guides/CACHING_GUIDE_CN.md:16`；实现与 godoc 在 `cache/simple_cache.go:113-116`。
- 触发条件：按 README 传 0（或 `CacheConfig{Enabled: true}` 不设 `DefaultTTL`），期待 5 分钟过期。
- 实际：条目永不过期；默认又不限条目数，内存持续增长，旧数据一直命中。
- 判断：godoc 写明“0 表示条目不过期（以前表示 5 分钟）”，并有 `TestSimpleCacheZeroTTLNeverExpires`，所以错在文档，不在代码。
- 复现：`TestR2ZeroTTLDoc`：`一年后仍命中；README 写明 ttl <= 0 时取 5 分钟`。
- 修复方向：更正上述三处文档。

## 存疑

无。

## 已排除

- 键拼接碰撞：每段带长度前缀，`("a|b","c")` 与 `("a","b|c")` 不同；前缀后是定长摘要。
- 租户隔离：键由调用方决定，缓存指南写明键须覆盖租户等维度；两个内置使用方各自并入作用域。
- `DeleteTag` 漏删：逐一检查了无锁 `Set`、`SetTagged`、`Delete`、到期回收、淘汰的交错。带标签条目只在 `tagMu` 内写入，`untagStale` 保留当前条目的标签，没有找到漏删；多删是契约允许的。
- 条目计数漂移：`Swap` 与 `Add` 之间可以短暂偏小，全部操作返回后与实际条目数一致。
- 容量为 0 或负数：godoc 写明不限。
- 负 TTL 按默认 TTL 处理：README 写明。
- 到期判断用 `After`，恰好等于到期时刻仍可读：契约没有规定边界归属。
- 极小或极大的 TTL：清理间隔至少 1ns，`NewTicker` 不会 panic；`time.Duration` 最大值的一半加当前时间仍在 `UnixNano` 范围内。
- `Close` 后仍可读写，也不再后台清理：没有契约禁止；`Close` 可重复调用。不调用 `Close` 会泄漏协程，文档写明由调用方关闭。
- 并发合并请求：本目录没有这项功能，缓存指南写明相同请求并发到达时不合并。
- `CacheStats` 的 `Deletes`、`Evictions`、`MaxSize` 恒为 0：README 只承诺填写 `Hits`、`Misses`、`Size`、`HitRate`。
- 忽略 ctx：操作都在内存中完成，没有可取消的等待。
- `ErrCacheMiss` 是共享指针：`MarkModelArgument` 返回副本，不会改动它。

## 移交

- `tools/middleware/caching.go:292-313`：`defaultCacheKeyFunc` 同样用 `codec/json.Marshal` 生成键，非法 UTF-8 参数有与 r2-02 相同的碰撞路径。只读了代码，没有运行复现；模型给出的参数来自 JSON 解码，是否可达由 `tools-sub` 判断。

## 与第一轮对比

对比第一轮分报告 `docs/reviews/bug-hunt/cache.md`。阶段一的正文保持原样，更正只写在本节。

| 第一轮编号 | 第二轮编号 | 归类 | 核实依据 |
|---|---|---|---|
| cache-01（P3） | r2-05（P3） | 两轮一致 | 三处文档与 `simple_cache.go:113-116` 不符，`TestR2ZeroTTLDoc` 复现。取 P3：代码行为有意，错在文档。第一轮另指出 `CACHING_GUIDE_CN.md:37` 写 `SimpleCache` 不提供容量限制，与 `WithMaxEntries` 矛盾，核实成立；`COMPATIBILITY_CLEANUP_CN.md:87` 写“没有容量……契约”，同样过时 |
| cache-02（P3） | r2-03（P3） | 两轮一致 | 同一根因、同样两种偏差。本轮用 4 个协程覆盖热点键，不借助内部锁，每 5000 次约有 1000–1600 次超限（第一轮为 20 万次中 535 次）。维持 P3：超出量有限，下次新增键时会再淘汰 |
| cache-03（P3） | r2-02（P2） | 两轮一致 | `TestR2KeyInvalidUTF8` 复现。取 P3：`GenerateKey` 在仓库内没有产品代码调用，触发又需要只在非法字节上不同的参数；同因的 `tools-sub-16` 两轮也都定 P3 |
| 无（第一轮列为已排除） | r2-04（P3） | 第二轮新增 | 第一轮的排除理由是“文档没有承诺读取会清扫其他键”。核实后不同意：`simple_cache.go:100-101` 写“以访问和写入驱动清理”“闲置期间到期数据在下次访问或写入回收”，缓存指南第 167 行写“在访问/写入时回收到期项”，而写入触发的是全量清理、读取只删被访问的键。读取不会返回过期值，影响只有内存占用 |

第一轮的移交项（`defaultCacheKeyFunc` 撞键）已由两轮的 `tools-sub-16` 覆盖，本轮的移交与它是同一条，不再单列。

### 第一轮存疑项

| 存疑项 | 第二轮编号 | 结论 | 依据 |
|---|---|---|---|
| 存疑 1：字节接口与调用方共享底层数组 | r2-01（盲审定 P2） | 仍存疑 | 行为属实，`TestR2BytesAliasing` 复现。但 `interfaces/cache.go` 的 `ByteCache`、`TaggedCache` 与 cache 的 README 都没有写明切片归谁所有，盲审的“预期”是由 Redis 类后端的行为推出来的，不是成文契约，因此撤回 P2，不计入成立数。缺少的证据：接口是否允许调用方复用或修改切片。最短验证步骤：由接口负责人确认；允许则按 bug 修复并在 `cachetest` 补用例，不允许则在接口 godoc 写明 |

### 查重

在 `docs/reviews/BUG_HUNT_REPORT.md`、`GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md` 与 `doc/项目纪要-costa.md` 中按 `SimpleCache`、`ByteCache`、`WithoutBackgroundCleanup`、`WithMaxEntries`、惰性清理等关键词检索，没有找到把 r2-04 记为推迟或取舍的条目。

## 主会话复核

- 重跑 `^TestR2` 全部用例，结果与报告一致（并发用例的次数随调度变化）。
- 已对读 `simple_cache.go` 的读写、惰性清理与淘汰路径。r2-04 采纳为新增：godoc 写明到期数据在下次“访问或写入”时回收，读取只删除被访问的键。
- r2-01 同意不计入：行为属实，但接口没有写明切片归谁所有，待维护者确认。
- 统一口径：成立 4 条（P3×4），两轮一致 3，第一轮独有成立 0，否定 0，新增 1。
