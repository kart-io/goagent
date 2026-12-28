# core/budget Bug 审核（第二轮）

- 审核对象：`core/budget`（无子目录）。当前 HEAD 与基线 `093f5ff1` 之间没有 `.go` 文件差异。
- 盲审说明：阶段一没有查看第一轮报告、项目纪要、git 提交记录或 claude-mem，也没有收到自动注入的历史标题。规程文件 `README.md` 的进度表含有其他目录的第一轮/第二轮统计数字，不涉及本目录的具体发现。

## 结论

盲审：P0×0、P1×0、P2×1、P3×4，全部已复现。

对比后：第一轮 5 条加 1 条存疑全部成立。两轮一致 5 条（含第一轮存疑 S1 → r2-05），第一轮独有·成立 1 条（`core-budget-02`，P3），不成立 0，未定 0，第二轮新增 0。合并后本目录为 P2×1、P3×5。盲审有两处判断在对比中更正，见文末。

最重要的几条：

1. `core-budget-r2-01`：`Controller.mu` 与 `Pool.mu` 是普通互斥锁，等待时不看 ctx。一个调用在等持久锁时，同进程其他调用（包括 `Pool.Freeze`）的超时和取消都失效。
2. `core-budget-r2-02`：宿主传入未设 `WithClock` 的 `Budget` 时，`Bind` 按墙钟判断截止时间，`Reserve` 按 Scope 时钟判断，两处结论相反。

预留守恒、父子池原子提交、版本围栏、冻结与恢复、溢出防护、重放不重复扣费这几条主线没有发现错误。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `controller.go` | 520 | 是 | r2-01、02、03、04、05 |
| `pool.go` | 371 | 是 | r2-01（池锁）、r2-04（同类） |
| `attribution.go` | 351 | 是 | 无 |
| `lineage.go` | 145 | 是 | 无 |
| `usage_hook.go` | 105 | 是 | 自身无；受 r2-01 影响 |
| `errors.go` | 34 | 是 | 无 |

测试按需阅读：`pool_test.go`、`pool_fencing_test.go`、`limits_test.go`、`lineage_test.go`、`usage_hook_test.go` 等。

## 发现

复现文件（草稿目录，未写入仓库）：

- `/private/tmp/claude-501/s/907756126884/scratchpad/r2/core-budget/budget_r2_test.go`
- `/private/tmp/claude-501/s/907756126884/scratchpad/r2/core-budget/scope_r2_test.go`
- `/private/tmp/claude-501/s/907756126884/scratchpad/r2/core-budget/overlay.json`

运行全部复现（在仓库根目录）：

```
GOWORK=off go test -count=1 -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/core-budget/overlay.json -run '^TestR2' -v ./core/budget/ ./execution/
```

### core-budget-r2-01 进程内互斥锁等待不响应 ctx，超时与取消失效

- 严重度：P2；证据：已复现。
- 位置：`core/budget/controller.go:236`、`core/budget/pool.go:156`、`core/budget/pool.go:308`。
- 触发条件：持久预算；同进程内调用 A 持有 `mu` 并在 `store.Lock`（`controller.go:244`、`pool.go:167/311`）或慢 Store 读写中等待；调用 B 使用同一 Controller 或同一 Pool，且带较短的超时或被取消。
- 路径：`Reserve`/`ReserveTool`/`RecordEvidence`/`Snapshot`/`Attribution` → `transaction` 在 233 行查一次 ctx → 236 行 `c.mu.Lock()` 不可取消。A 的等待上限由 A 自己的 ctx 决定，A 没有截止时间时 B 也无限等待。生产入口如 `tools/dispatcher_execute.go:75`（带单次工具超时的 `ReserveTool`）、`usage_hook.go:91`（声明受 `WithUsageHookTimeout` 限制的统计查询），上游都没有另设保护。
- 实际：50ms 超时的 `Reserve` 等了约 2.1 秒；50ms 超时的 `Pool.Freeze` 等了约 2.07 秒。时长完全取决于别的调用何时放手。
- 预期：`durable.Store.Lock` 的契约是 ctx 结束即返回（`core/durable/runner.go:55-57`）。对照组（无人占用 `mu`）确实在 50ms 返回。
- 复现：`TestR2CancelledCallerBlocksOnMutex`、`TestR2CancelledChildBlocksOnControllerMutex`。

```
对照：无人占用进程内互斥锁时 run-b.Reserve: 50ms 后返回 err=持久运行锁不可用: context deadline exceeded
Pool.Freeze: 2.07s 后返回 err=持久运行锁不可用: context deadline exceeded
50ms 超时的 Reserve 用了 2.12s, err=持久运行锁不可用: context deadline exceeded
```

- 修复方向：用容量 1 的 channel 代替 `mu`，`select` 同时等 `ctx.Done()`；或持久模式只靠 Store 锁串行，`mu` 仅保护内存账本。

### core-budget-r2-02 未设 WithClock 时 Bind 与 Reserve 使用不同时钟

- 严重度：P3（只影响自定义 Scope 时钟的宿主，如回放和确定性测试）；证据：已复现。
- 位置：`core/budget/controller.go:480-481`（`Bind` 用墙钟）与 `core/budget/controller.go:467-471`（准入用 `execscope.Now(ctx)`）。
- 触发条件：`execution.Config` 同时设 `Clock` 与 `Budget`，该 Budget 由 `budget.New/NewDurable` 创建但没有 `WithClock`，且设了 `DeadlineUnixMilli`。`NewScope` 不拒绝也不提示（`execution/scope.go:101-107`），`Scope.Bind` 在 `execution/scope.go:324` 调用 `budget.Bind`。
- 实际：Scope 时钟为 2020-01-01、截止时间为其后 5 分钟时，`Scope.Bind` 直接返回 `context deadline exceeded`，而同一控制器在同一 Scope 时钟下 `Reserve` 成功。用 `BudgetConfig` 走同一配置则正常。
- 预期：两处用同一时钟。`WithClock` 的 godoc（`controller.go:91-92`）写的是省略时用 `SystemClock()`，与 `nowFrom` 的实际行为也不符。
- 复现：`TestR2ScopeClockIgnoredByBudgetBind`。

```
BudgetConfig: Bind err=<nil>
Budget: Bind err=context deadline exceeded
Reserve(同一 Scope 时钟) err=<nil>；Reserve(无 Scope) err=根预算截止时间已到: context deadline exceeded
```

- 修复方向：`Bind` 在 `c.clock == nil` 时也取 `execscope.Clock(ctx)`，并订正 godoc。

### core-budget-r2-03 sameStore 对含接口字段的值类型 Store 会 panic

- 严重度：P3；证据：已复现。
- 位置：`core/budget/controller.go:352-355`，调用点 `controller.go:315`。
- 触发条件：持久运行挂接持久池，两者用同一个值类型 Store 包装器，且其接口字段的动态类型不可比较（例如 `struct{durable.Store}` 套在一个带 map 字段的结构体外）。
- 实际：`reflect.Type.Comparable()` 对含接口字段的结构体返回 true，`a == b` 仍会 panic。构造时不报错，每次写操作（`Reserve`、`RecordUsage` 等）都 panic。
- 预期：不可比较时返回 false，走跨 Store 路径；函数已对直接不可比较的类型这样处理，说明意图如此。
- 复现：`TestR2SameStorePanics`。

```
Reserve panic: runtime error: comparing uncomparable type budget.labelled
```

- 修复方向：改用 `reflect.ValueOf(a).Comparable()`，它会检查接口字段的动态值。

### core-budget-r2-04 键含非法 UTF-8 时持久账本少算，RootKey 含非法 UTF-8 时运行卡死

- 严重度：P3（需要宿主传入非法 UTF-8；框架自身生成的键不会触发）；证据：已复现。
- 位置：`core/budget/controller.go:446`（工具键只查非空）、`core/budget/attribution.go:98`（模型键同）、`core/budget/controller.go:126`（RootKey 同）；落盘 `controller.go:316/332`。`pool.go:79` 的 `Key` 校验相同，未单独复现。
- 触发条件：持久预算，键或 RootKey 含非法 UTF-8 字节。JSON 编码把非法字节替换为 U+FFFD。
- 实际：
  - 同一工具键 `"k\xff"` 三次 `ReserveTool` 都成功，既没有返回 `ErrReservationExists`，账本也只记 1 次。
  - RootKey 为 `"run\xff"` 时首次 `Reserve` 成功，之后所有操作都返回 `budget configuration or record changed`。
- 预期：重复键返回 `ErrReservationExists`（README“Behavior Notes”）；非法标识在入口拒绝。内存预算没有这个问题。
- 复现：`TestR2InvalidUTF8Keys`。请求限额为 1 的子用例通过：限额已满时仍会拒绝，少算只发生在限额内。

```
<nil> / <nil> / <nil>
三次准入，入账 1 次, err=<nil>
第二次预留: budget configuration or record changed
```

- 修复方向：构造与预留入口用 `utf8.ValidString` 拒绝。

### core-budget-r2-05 账本租约丢失时只返回 context.Canceled，丢掉 ErrLeaseLost

- 严重度：P3；证据：已复现。
- 位置：`core/budget/controller.go:302-304`，同类 `core/budget/pool.go:195-197`、`pool.go:338-340`。
- 触发条件：Store 的锁可丢失，租约在读出账本之后、写入之前丢失，`lockCtx` 以 `ErrLeaseLost` 为 cause 被取消。
- 实际：调用方没有取消，`Reserve` 却只返回 `context canceled`，`errors.Is(err, durable.ErrLeaseLost)` 为 false。
- 预期：`durable.JoinLeaseLost`（`core/durable/runner.go:161-169`）就是为区分两种情况而设，`Runner.Run`（205 行）、`core/durable/operation.go:378`、`workflow/durable.go:272` 都已使用，预算没有用。没有错误写入，只影响错误归类。
- 复现：`TestR2LeaseLossReportedAsCancel`。

```
err=context canceled
调用方未取消，租约丢失却只返回 context canceled
```

- 修复方向：取得锁后加 `defer func() { err = durable.JoinLeaseLost(lockCtx, err) }()`。

## 存疑

无。

## 已排除

- 跨 Store 时先写池再写账本，崩溃后池多算：README 明确写明的保守取舍。
- 崩溃后同版本重试取 `max`，多算会保留到再下一次写入，比 README“直到下一次写入”多一次：只多算不少算，且同一条说明写了同版本取 `max`，不列为 bug。
- 旧执行者迟到写入令池少算：旧版本被 `pool.go:244` 拒绝，同版本逐维取 `max`，构造不出少算。
- `Remaining` 出现负数或在冻结时非 0：`BudgetUnlimited` 是 `math.MaxInt`，`min`/`max` 组合正确。
- Token 累加溢出：`reservedTokens`、`addTokens`、`poolRecord.validate`、`applySettle` 都在相加前检查。
- 用量超过估算或请求取消后不退还：README 明确的保守预留。
- 冻结后仍能 `RecordUsage`、重复登记已有 Agent：不消耗额度，README 已写明。
- 内存池里 RootKey 登记后不释放：`WithParent` 与 README 要求每个运行使用不同 RootKey。
- `IsBudgetStop` 不含 `ErrDeadlineReached`：文档只列五种停止信号。
- 分支限额漏算中间节点或后代：中间节点匹配前缀当且仅当整条链匹配，计数覆盖全部节点。
- 聚合溢出使 `Snapshot`/`Attribution` 报错：`ATTRIBUTION_IMPLEMENTATION.md` 末段已说明。

## 移交

无。

## 与第一轮对比

本节在盲审结果写入报告之后完成，上文各条发现未改动，只在“结论”中补了对比后的数量。盲审写完后，会话压缩恢复时钩子注入了一批历史标题，其中没有本目录的具体发现，未采用。

| 第一轮编号 | 第二轮编号 | 归类 | 核实依据 |
|---|---|---|---|
| `core-budget-01`（P2） | `core-budget-r2-01`（P2） | 两轮一致，取 P2 | 位置与根因相同，两轮各自复现。需要锁被长时间占用才出现，结果是超时失效，不会记错账，故不到 P1 |
| `core-budget-02`（P3） | 无（盲审误列入“已排除”） | 第一轮独有·成立，取 P3 | 重新复现，见下。`README_CN.md:85` 承诺“下一次预留或用量登记即纠正”，实测要到第二次成功写入 |
| `core-budget-03`（P3） | `core-budget-r2-02`（P3） | 两轮一致，取 P3 | 同一根因的两个方向：第一轮是 Scope 时钟偏快，`Bind` 放行而 `Reserve` 拒绝；本轮是 Scope 时钟偏慢，`Bind` 直接过期而 `Reserve` 放行 |
| `core-budget-04`（P3） | `core-budget-r2-04`（P3） | 两轮一致，取 P3 | 第一轮“绕过 `MaxModelRequests`”成立，本轮重测准入 10 次、限额 2。前提是宿主传入非法 UTF-8，故仍为 P3 |
| `core-budget-05`（P3） | `core-budget-r2-03`（P3） | 两轮一致，取 P3 | 位置、触发条件、panic 信息相同 |
| S1（存疑） | `core-budget-r2-05`（P3） | 两轮一致；存疑项结论：成立，取 P3 | 用真实 `leasestore` 复现，见下 |

第二轮新增：无。已在 `BUG_HUNT_REPORT.md`、`GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md`、`doc/项目纪要-costa.md` 中检索，没有发现把以上各条记为有意推迟或取舍；`D-09` 说的是少算，与 `core-budget-02` 的多算不同。

### 对盲审结论的更正

1. “已排除”第 2 条不应排除。README 同一段既说同修订号取最大值，又承诺下一次写入即纠正，后一句不成立，并且会误拒同池的其他运行。以 `core-budget-02` 为准。
2. `core-budget-r2-04` 中“少算只发生在限额内”“限额已满时仍会拒绝”是错的。盲审子用例的限额恰好为 1，未入账的重复键在限额大于 1 时可无限准入，限额形同虚设。
3. `core-budget-r2-04` 中“框架自身生成的键不会触发”没有证据。`memory/background_budget.go:103` 的键含命名空间原文，`memory/record.go:228` 的 `ValidateNamespace` 不检查 UTF-8。能否一路走到预算仍未验证；最短验证：用含 `\xff` 的命名空间跑一次带持久预算的后台维护，看 `RecordEvidence` 是否报“没有预留”。这不影响该条成立与严重度。

### 复现：core-budget-02 与 r2-04 的限额绕过

文件 `/private/tmp/claude-501/s/907756126884/scratchpad/r2/core-budget/phase2_r2_test.go`。

```
写账本失败后:       池 ReservedTokens:90 ModelRequests:2
第一次成功写入后:   池 ReservedTokens:90 ModelRequests:2
运行 b 预留 50 被拒: 共享预算池额度已用完
第二次成功写入后:   池 ReservedTokens:11 ModelRequests:2
--- FAIL: TestR2Phase2PoolOvercountCorrection
限额 2，准入 10 次
--- FAIL: TestR2Phase2ModelKeyBypass
```

### 复现：S1 在真实 leasestore 下成立

文件 `/private/tmp/claude-501/s/907756126884/scratchpad/r2/core-budget/lease_r2_test.go`，后端用仓库测试自带的内存后端，租约由另一实例接管。

- `TestR2RealLeaseLossWhileWaitingPool`：账本在 `leasestore`，池在另一个 `FileStore`，等池锁期间账本租约丢失。窗口长度等于等池锁的时间，不是第一轮推测的“极短”。此处错误来自 `store.Lock`（`pool.go:167`），所以只替换三处 `ctx.Err()` 不够，应在函数出口统一 `JoinLeaseLost`。
- `TestR2RealLeaseLossAfterLoad`：只用 `leasestore`，在 `Load` 返回后人为停顿到租约丢失。这条窗口确实很短，只有进程停顿时才会遇到。

```
err=持久运行锁不可用: context canceled   （不含 ErrLeaseLost）
err=context canceled                     （不含 ErrLeaseLost）
```

阶段二复现命令：

```
GOWORK=off go test -count=1 -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/core-budget/overlay.json -run '^TestR2(Phase2|Real)' -v ./core/budget/ ./core/durable/leasestore/
```

## 主会话复核

- 重跑 `overlay.json` 的全部测试，结果与报告一致；核对 `controller.go:236`、`:302-304`、`:352-355`、`:467-481` 与报告描述相符。定级不变，合计 6 条。
- 进度表与其他目录统一口径：第一轮存疑转成立的 S1（r2-05）计入“新增”，故登记为两轮一致 4、第一轮独有成立 1、新增 1。
