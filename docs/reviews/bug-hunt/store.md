# store Bug 审核

## 结论

> 主会话复核（12-28-2026 22:36:41）：01、02 重跑复现，源码一致；03 为文档问题，未另行核对。定级不变。02 只在注入时钟下出现，系统时钟 20000 轮中为 0 次。

P0×0、P1×0、P2×1、P3×2，存疑 0。

- **store-01（P2，已复现）**：`memory.Store.Search` 用两个以上条件且其中一个值为 `nil` 时，会返回根本没有该字段的记录；同一数据、同一查询的结果还可能随 map 遍历顺序变化。
- store-02（P3，已复现）：写入时间在锁外读取，并发写同一键时可能得到 `Updated` 早于 `Created` 的记录。
- store-03（P3，已确认）：`store/README.md` 仍描述已删除的接口与错误分类。

本目录只有一个内存实现和一个元数据装饰器，没有 Redis、SQL 后端，也没有 TTL、CAS、租约、分页、事务或后台协程。任务所列的跨后端一致性、注入、迁移、连接泄漏、过期清理等风险在此没有对应代码。

## 逐文件记录

非测试 `.go` 文件 4 个，全部通读；测试文件 6 个，`memory_test.go` 只看了测试名，其余 5 个通读。

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `store/store.go` | 68 | 是 | 无 |
| `store/namespace.go` | 17 | 是 | 无 |
| `store/memory/memory.go` | 450 | 是 | store-01、store-02 |
| `store/decorator/metadata.go` | 98 | 是 | 无 |
| `store/README.md`（契约文档） | 19 | 是 | store-03 |

为核实另通读了 `internal/snapshot/snapshot.go` 和 `testing/mocks/mock_store.go`。

## 发现

### store-01 多条件过滤中的 nil 值匹配到缺少该字段的记录

- 严重度：P2　证据级别：已复现
- 位置：`store/memory/memory.go:419`
- 触发条件，需同时满足：
  1. 过滤条件不少于两个，且全部可索引；
  2. 其中一个值为 `nil`；
  3. 同一命名空间内至少有一条记录显式存了该字段的 `nil`（否则在 `:388` 提前返回空）；
  4. 选中的最小候选集来自别的条件。
- 路径：`Search`（`:174`）→ `searchValues`（`:187`）→ `searchWithIndex`（`:358`）。`indexable(nil)` 为真（`:434`），不走 `matchesFilter` 扫描；其余条件在 `:419` 用 `value.Metadata[filterKey]` 比较，没有检查键是否存在，缺失字段读出的 `nil` 与过滤值 `nil` 相等。
- 实际：返回没有该字段的记录。候选集大小相同时，由 map 遍历顺序决定选哪个候选集，结果不稳定。
- 预期：字段必须存在才算匹配。同文件的 `matchesFilter`（`:290-293`）明确检查存在性，单条件查询也只返回显式存了 `nil` 的记录；同一查询再加一个不可索引的条件（如切片）会走扫描，规则随之改变。
- 影响：查询结果多出不符合条件的记录。仓库内的生产调用只有 `memory/migrate.go:209、236`，过滤条件都是 `nil`，不受影响；受影响的是直接使用 `memory.Store` 的宿主。
- 复现：

  ```go
  s.PutWithMetadata(ctx, ns, "无负责人字段", 1, map[string]interface{}{"状态": "待处理"})
  s.PutWithMetadata(ctx, ns, "甲", 1, map[string]interface{}{"状态": "已完成", "负责人": nil})
  s.PutWithMetadata(ctx, ns, "乙", 1, map[string]interface{}{"状态": "已完成", "负责人": nil})
  s.Search(ctx, ns, map[string]interface{}{"状态": "待处理", "负责人": nil}) // 应为空
  ```

  ```
  --- FAIL: TestBugHuntNilFilterMatchesMissingField
      命中 "无负责人字段"，matchesFilter=false
      Should be empty, but was [0x3ebc98d94700]
  --- FAIL: TestBugHuntNilFilterNondeterministic
      结果条数分布: map[0:874 1:126]      （同一查询连续执行 1000 次）
  ```

- 修复方向：交集阶段直接调用 `matchesFilter(value, filter)`，两条路径共用一套规则。已在 overlay 副本中验证，上述测试与包内现有测试都通过。

### store-02 写入时间在锁外读取，并发写同一键时时间戳倒退

- 严重度：P3　证据级别：已复现（用注入时钟固定交错；系统时钟下未自然触发）
- 位置：`store/memory/memory.go:84-88`
- 触发条件：两个 `Put` 并发写同一键。甲读完时钟后尚未取得锁，乙读到更晚的时间并先提交，甲随后提交。
- 实际：甲的值成为当前值，`Updated` 却是较早的时间。若乙是首次写入，记录的 `Created` 取自乙，于是 `Updated` 早于 `Created`；若键已存在，则 `Updated` 比上一版本倒退。
- 预期：`store/README.md:19` 写明“时钟在存储持锁时读取”，时间顺序应与提交顺序一致。
- 影响：按 `Updated` 判断新旧或做增量同步的宿主可能漏掉最后一次写入。仓库内没有代码使用这两个字段作判断。
- 复现：第一次 `Now()` 阻塞到第二个 `Put` 提交之后再返回较早时间。

  ```
  --- FAIL: TestBugHuntUpdatedBeforeCreated
      值=慢写入 Created=1001 Updated=1000
  ```

  默认系统时钟、8 个协程写同一新键，20000 轮中出现 0 次 `Updated` 早于 `Created`，说明实际窗口很窄。这一统计没有覆盖“已存在的键 `Updated` 倒退”的情形。
- 修复方向：把 `s.clock.Now()` 移到 `s.mu.Lock()` 之后。已在 overlay 副本中验证，上述测试与包内现有测试都通过。

### store-03 README 契约描述了已删除的接口和错误分类

- 严重度：P3　证据级别：已确认（文档与代码对照）
- 位置：`store/README.md:3、9、11、13、15、17`
- 触发条件：宿主按 README 编写代码。
- 实际与预期：

  | README 所写 | 代码现状 |
  |---|---|
  | Watch 订阅、Update 回调、Close 的行为（第 3、9、15、17 行） | `store/` 下没有这些方法；CHANGELOG 第 437 行记录 LangGraphStore 家族已删除 |
  | 快照失败为 `STORE_SERIALIZATION`，关闭缓存为 `STORE_CONNECTION`（第 11 行） | 全仓 `.go` 文件没有这两个标识；快照失败实为 `KindInternal`（`memory.go:80、139`） |
  | 装饰器配置不可快照时“首次 Put 时返回错误”（第 13 行） | 所有方法都返回该错误（`decorator/metadata.go:47、62、70、78、86、94`），与 godoc 一致 |

- 查重：`docs/design/PHASE4_CLEANUP_ASSESSMENT.md:34、195` 在删除方案里列了清理 README，代码已删而 README 没有清理，因此上报。
- 修复方向：删除 Watch、Update、Close 的段落，错误分类改为当前的 `Kind`，更正装饰器报错时机。

## 存疑

无。

## 已排除

| 怀疑 | 证伪理由 |
|---|---|
| 命名空间拼接造成串读 | 按字节长度前缀编码，可唯一解码；现有隔离测试覆盖 `a/b`、空组件、根空间，另测了组件自带 `1:a` 的情况 |
| 返回值或输入与内部状态共享引用 | 写入、`Get`、`Search`、`Namespaces` 都取副本；合并元数据时新旧记录共享嵌套值，但已存记录不会被原地修改 |
| `Get`、`Search` 在锁外复制时与写入竞争 | 写入总是替换整条记录，不改旧记录；`go test -race ./store/...` 通过 |
| 快照失败或 panic 留下半次写入、锁不释放 | 写入的复制在加锁前完成，加锁后没有会失败的步骤；读取的锁由 `defer` 释放 |
| 索引残留：覆盖时字段从标量变为切片、删除、清空、正负零、NaN | 实测删除后 `index` 与 `data` 均为空；NaN 按不可索引处理 |
| 大整数、`nil` 值、非 UTF-8 键值、空键失真 | 不经 JSON，保留 Go 类型；实测原样读回，`nil` 值与不存在可由 `NotFound` 区分 |
| 过滤时 `int` 与 `int64` 不相等 | README 声明标量用索引、结构化值用完整相等，类型严格是现有约定，两条路径一致 |
| `NewWithMetadata(后端, nil)` 类型断言 panic | 带类型的 nil map 复制后仍是同类型的 nil map，实测正常 |
| 叠加装饰器时元数据覆盖顺序错误 | 内层配置先写，外层及调用方传入值后写，一次提交；现有测试覆盖不同字段的叠加 |
| 读操作不检查已取消的 ctx | godoc 只承诺写操作检查；D-11 已按此修复 |

## 移交

1. **`testing/mocks/mock_store.go`（归 testing，仅读码，未复现）**：`MockStore` 与 `store.Store` 契约有几处不同，会让使用它的测试得出错误结论。
   - `:233` 起的 `joinNamespace` 用 `/` 拼接，`["a/b"]` 与 `["a","b"]` 落在同一空间。
   - `Get`、`Search` 直接返回内部指针，修改返回值会写回存储；`Namespaces` 返回内部切片。
   - `Search` 只认 `prefix` 和 `limit`，忽略其他过滤字段；`Search` 与 `List` 不排序。
   - 不存在时返回普通 `fmt.Errorf`，不是 `KindNotFound`。

## 复现文件

- 测试：`/private/tmp/claude-501/s/187260844782/scratchpad/store/hunt.go.txt`
- 注入：同目录 `overlay.json`；`overlay-fixed.json` 另外替换为修复副本
- 命令：`go test -overlay=/private/tmp/claude-501/s/187260844782/scratchpad/store/overlay.json -count=1 -v -run '^TestBugHunt' ./store/memory/`
