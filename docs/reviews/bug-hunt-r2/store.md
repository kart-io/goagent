# store Bug 审核（第二轮）

## 结论

- 盲审数量：P0 0、P1 0、P2 1、P3 2，共 3 条，其中已复现 2 条、已确认 1 条；存疑 0 条。
- 最重要的是 `store-r2-01`：多字段过滤中某字段的期望值为 `nil` 时，`Search` 会返回根本没有该字段的记录；同一查询的结果还会随无关记录和 map 遍历顺序变化。
- 对比后数量：成立 3 条，P0 0、P1 0、P2 1、P3 2。两轮一致 3 条；第一轮独有（成立、不成立、未定）均为 0；第二轮新增 0 条。
- 代码基线：HEAD `7e3559576a99c5861028d4f6c8c6317a97577ef5`，`git diff --stat 093f5ff1 HEAD -- '*.go'` 无输出。
- 盲审隔离说明：未查看第一轮结果、项目纪要、提交记录或 claude-mem，本会话也没有注入历史标题。查找 `store` 的使用方时，全仓搜索命中了 `docs/audit/CODE_QUALITY_AUDIT.md` 的一行（R-09“已修复”，只有编号、状态和位置）、`docs/design/PHASE4_CLEANUP_ASSESSMENT.md` 的几行和 `CHANGELOG.md` 的几行；内容是已修复的 NaN 索引问题和已删除的 LangGraphStore，不是本报告任何发现的来源。
- 复现测试：`/private/tmp/claude-501/s/907756126884/scratchpad/r2/store/r2_store_test.go`，经同目录 `overlay.json` 注入，输出在同目录 `out.txt`。在仓库根目录执行：

```
GOWORK=off go test -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/store/overlay.json -count=1 -v -run '^TestR2' ./store/memory/
```

现有测试 `GOWORK=off go test -race -count=1 ./store/...` 全部通过。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| store/store.go | 68 | 是 | 无发现 |
| store/namespace.go | 17 | 是 | 无发现 |
| store/memory/memory.go | 450 | 是 | r2-01、r2-02 |
| store/decorator/metadata.go | 98 | 是 | 无发现 |
| store/README.md | 19 | 是 | r2-03 |

5 个测试文件（共 798 行）也已读。为核实另读了 `internal/snapshot/snapshot.go`。

## 发现

### store-r2-01 多字段过滤把“缺少字段”当成“字段为 nil”

- 严重度：P2。证据级别：已复现。
- 位置：`store/memory/memory.go:419`。
- 路径：`Search`（174）→ `searchValues`（187）→ `searchWithIndex`（207、358）。`nil` 可索引（434–436），所以走索引路径。379–390 只检查每个过滤条件在整个命名空间内有没有匹配记录，并选最小的候选集；413–423 再逐条核对其余字段，用的是 `value.Metadata[filterKey]`，没有判断键是否存在。键不存在时得到 `nil`，与期望值 `nil` 相等，于是误判为匹配。
- 触发条件：过滤条件不少于两个；其中一个期望值为 `nil`；命名空间内另有记录显式存了该字段的 `nil`；选中的候选集来自别的字段。
- 预期：不返回缺少该字段的记录。同文件的扫描路径 `matchesFilter`（290–293）明确要求键存在，单字段 `nil` 过滤也只返回显式存了 `nil` 的记录，README 第 13 行称两条路径只是实现不同（标量用索引，结构化值用扫描）。
- 实际：误返回。并且：
  - 写入两条不匹配的无关记录，就会让结果从空变成一条；
  - 候选集大小相同时，选哪个取决于 map 遍历顺序，同一查询时有时无。

```go
// 工单1 没有“负责人”；工单2、工单3 状态为“已关闭”，负责人显式为 nil
s.PutWithMetadata(ctx, ns, "工单1", 1, map[string]interface{}{"状态": "待处理"})
s.Search(ctx, ns, map[string]interface{}{"状态": "待处理", "负责人": nil})
```

```
--- FAIL: TestR2SearchNilFilterMatchesMissingField
    写入无关记录前：[]
    写入无关记录后：[工单1]
    索引路径返回了扫描路径判为不匹配的 工单1
--- FAIL: TestR2SearchNilFilterNondeterministic
    结果条数分布 map[0:869 1:131]      （同一查询执行 1000 次）
```

- 修复方向：419 行改为先取 `v, ok`，`!ok` 即不匹配；或直接复用 `matchesFilter`。

### store-r2-02 时间戳在锁外读取，并发写同一键时 `Updated` 可倒退并早于 `Created`

- 严重度：P3。证据级别：已复现（注入时钟控制交错）。默认系统时钟下 20000 轮、每轮 4 个协程的自然竞争没有出现，概率很低。
- 位置：`store/memory/memory.go:84`（读时钟）与 `:88`（加锁）、`:95`（继承 `Created`）。
- 路径：写入 A 在 84 行读到 t1 后尚未取得锁；写入 B 读到 t2（大于 t1），先提交，记录为 `Created=t2`；A 随后取得锁，继承 `Created=t2`，但 `Updated` 仍为 t1。
- 预期：`store/README.md:19` 写明“时钟在存储持锁时读取”，`CHANGELOG.md:702` 相同；时间戳顺序应与提交顺序一致。`store.Value.Updated` 的 godoc 是最后一次更新的时间。
- 实际：

```
--- FAIL: TestR2UpdatedBeforeCreated
    值=A Created=2026-01-01 00:00:02 +0000 UTC Updated=2026-01-01 00:00:01 +0000 UTC
```

- 影响：按 `Updated` 做增量同步或判断新旧的调用方会漏掉最后一次写入。仓库内没有这样的使用方。
- 修复方向：把 `s.clock.Now()` 移到取得锁之后。

### store-r2-03 README 描述了不存在的接口和错误码

- 严重度：P3。证据级别：已确认。
- 位置：`store/README.md:3`、`:9`、`:11`、`:15`、`:17`。
- 事实：README 把 Watch 订阅、Update 回调、取消与 Close 写成当前契约，但 `store` 下的非测试代码没有任何 `Watch`、`Update`、`Close`。第 11 行说快照失败归为 `STORE_SERIALIZATION`、关闭缓存归为 `STORE_CONNECTION`，这两个错误码在全仓 `.go` 文件中都不存在；实际是 `KindInternal`（`memory.go:80`、`:139`），`TestDesignMemorySnapshotErrorClassification` 也这样断言。
- 实际输出（`TestR2ObserveSnapshotErrorKind`）：`kind=internal err=存储写入快照失败: 类型 chan int 不支持快照，需要实现 CloneSnapshot`
- 影响：按 README 判断错误类别的代码不会命中；读者会以为有变更通知和原子更新能力。
- 修复方向：删去这些段落，错误分类改为当前的 `Kind`。

## 存疑

无。

## 已排除

- **命名空间键碰撞**：长度前缀编码是单射，`[]`、`[""]`、`["a:b"]`、`["a","b"]` 互不相同；`TestDesignMemoryNamespaceIsolation` 覆盖。
- **返回值与内部状态共享引用**：写入与读取都经 `snapshot.Clone`；记录发布后不再修改，合并元数据时使用新 map，锁外复制安全。`Namespaces` 也返回副本。
- **索引残留**：Put、Delete、Clear 都同步维护索引；`Put` 在 99 行删掉空的命名空间索引后，106 行会重建。NaN 按不可索引处理，增删对称。
- **Put 途中取消仍提交**：入口检查之后、快照期间取消，写入仍会提交并返回 `nil`（`TestR2ObserveCancelDuringPut`：`err=<nil> ctx.Err=context canceled size=1`）。返回值与实际效果一致，调用方不会被误导；契约只要求写入前检查一次，不算 bug。
- **Get、Search、List 不检查 ctx**：godoc 只承诺写操作检查，且读取不阻塞在外部资源上。
- **过滤区分数值类型**（`int(500)` 不匹配 `float64(500)`）：README 规定完整相等比较。
- **装饰器中调用方元数据覆盖配置值**：没有契约规定配置值优先，叠加装饰器依赖同一合并规则。
- **装饰器以 nil 元数据构造**：`snapshot.Clone` 对 nil map 返回同类型的 nil map，`metadata.go:36` 的类型断言不会 panic。
- **装饰器丢失能力**：`MetadataWriter` 已转发；`Size`、`Namespaces` 不属于 `store.Store` 接口。后端不支持时每个方法都返回配置错误，构造函数 godoc 已写明。
- **TTL、分页、CAS、关闭后使用**：当前包没有这些功能。

## 移交

无。

## 与第一轮对比

| 第一轮编号 | 第二轮编号 | 归类 | 核实依据 |
|---|---|---|---|
| store-01（P2） | store-r2-01（P2） | 两轮一致 | `memory.go:419` 未检查键是否存在；本轮独立写的两个测试都复现，不稳定分布 869/131，第一轮为 874/126。严重度取 P2：结果错误，但需多条件加 `nil` 值；仓库内生产调用只有 `memory/migrate.go:209`、`:236`，过滤条件都是 `nil`，不受影响 |
| store-02（P3） | store-r2-02（P3） | 两轮一致 | `memory.go:84` 读时钟早于 `:88` 加锁；注入时钟复现，系统时钟 20000 轮为 0 次，与第一轮相同。第一轮补充的“键已存在时 `Updated` 比上一版本倒退”由同一路径推出，成立 |
| store-03（P3） | store-r2-03（P3） | 两轮一致 | 不存在的接口与错误码均已搜索确认。第一轮另列 `README.md:13`“首次 Put 时返回错误”，本轮盲审未列为发现；核实 `decorator/metadata.go:47`、`:62`、`:70`、`:78`、`:86`、`:94`，所有方法都返回该错误，这一点成立，并入本条 |

第一轮没有存疑项。

修复方向已验证：在 overlay 副本中按 r2-01、r2-02 的方向各改一处，`./store/memory/` 全包（含本轮复现测试）通过，未改产品代码：

```
GOWORK=off go test -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/store/overlay-fixed.json -count=1 ./store/memory/
```

第一轮移交的 `MockStore` 四点已收入 testing 的 testing-04 至 testing-07，属 `testing` 目录，本报告不重复核实。

## 主会话复核

- 重跑本轮复现测试，结果与报告一致：前 3 个用例失败（即复现成功），系统时钟对照用例通过。不稳定查询本次的分布为 871/129。
- 已对读源码：`store/memory/memory.go:413-423` 核对其余字段时不判断键是否存在（r2-01）；`:84` 读时钟早于 `:88` 加锁，与 `store/README.md:19` 不符（r2-02）。
- 已搜索确认：`STORE_SERIALIZATION`、`STORE_CONNECTION` 不在任何 `.go` 文件中，`store` 非测试代码没有 `Watch`、`Update`、`Close` 方法（r2-03）。
- 修复方向的 overlay 验证由审核会话运行，主会话未重跑。
- 统一口径：成立 3 条（P2×1、P3×2），两轮一致 3，第一轮独有 0，否定 0，新增 0。
