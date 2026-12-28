# core/budget Bug 审核

## 结论

共 5 条：P0 0、P1 0、P2 1、P3 4，均已复现；另有 1 条存疑。未发现并发超支、重复扣减、归因不守恒或整数溢出。

1. `core-budget-01`（P2）：等进程内互斥锁时不响应 ctx。一个调用卡在 Store 锁上，会让同一控制器、同一持久池上其他运行的取消和超时一起失效。
2. `core-budget-02`（P3）：跨 Store 挂池时，账本写失败造成的池多算不会被“下一次写入”纠正，与 README 的承诺不符，可误拒其他运行。

- 基线：`093f5ff1`；`git diff --stat 093f5ff1 -- core/budget` 为空。
- 复现草稿：`/private/tmp/claude-501/s/187260844782/scratchpad/core-budget/`（`bh_test.go`、`bh_ext_test.go`，注入表 `o.json`，输出 `out.txt`、`out2.txt`）。临时目录可能被清理，关键代码已摘录在下文。
- 复现命令：`go test -overlay=<草稿目录>/o.json -run '^TestBH' -v ./core/budget/`

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `controller.go` | 520 | 是 | 01、03、04、05，存疑 S1 |
| `pool.go` | 371 | 是 | 01、02 |
| `attribution.go` | 351 | 是 | 无（04 经此处的键查找暴露，根因在编解码） |
| `lineage.go` | 145 | 是 | 无 |
| `usage_hook.go` | 105 | 是 | 01 的受影响入口 |
| `errors.go` | 34 | 是 | 无 |

测试按需读，未全部通读：基准测试、`accounting_alloc_test.go`、`attribution_process_test.go` 未读；`attribution_test.go`、`limits_test.go`、`detail_test.go`、`bounded_test.go`、`clone_test.go`、`errors_test.go`、`fmt_errors_test.go`、`unlimited_test.go` 只读了部分或未读到。

## 发现

### core-budget-01 等待进程内互斥锁时忽略 ctx 的取消与期限

- 严重度：P2；证据级别：已复现
- 位置：`core/budget/controller.go:236`、`core/budget/pool.go:156`、`core/budget/pool.go:308`
- 触发条件：持久控制器或持久池的账本锁被另一持有者（其他进程，或同进程另一实例）占用；协程 A 已拿到 `c.mu`/`p.mu`，正阻塞在 `Store.Lock`（`controller.go:244`、`pool.go:167`、`pool.go:311`）；协程 B 带较短期限调用同一控制器，或挂在同一 `*Pool` 上的另一运行。
- 实际：B 卡在 `sync.Mutex.Lock`，直到 A 放锁才返回，等待时长由 A 的 ctx 决定；A 无期限则 B 也无期限。
- 预期：B 在自己的 ctx 结束时返回。`durable.Store.Lock` 的契约是“ctx 结束时未拿到锁即返回错误”，没有互斥锁竞争时本包也是如此（见对照）。`NotifyUsage` 的 godoc（`usage_hook.go:76-78`）与 README 都写明统计查询受 `WithUsageHookTimeout` 约束，此时同样失效。

复现（锁被占 1.6 秒，B 的期限 100 毫秒）：

```go
release := bhHold(t, s, id)                                   // 另一持有者占用账本锁或池锁
go func() { done <- a.Reserve(context.Background(), "a1") }() // A：持有互斥锁并等 Store 锁
time.Sleep(100 * time.Millisecond)
time.AfterFunc(1500*time.Millisecond, release)
ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
start := time.Now()
err = b.Reserve(ctx, "b1")
require.Less(t, time.Since(start), 700*time.Millisecond)
```

```
同一控制器    耗时=1.59852175s  err=持久运行锁不可用: context deadline exceeded   FAIL
同池不同运行  耗时=1.574856459s err=持久运行锁不可用: context deadline exceeded   FAIL
用量钩子超时  耗时=1.529878583s err=持久运行锁不可用: context deadline exceeded   FAIL
对照（无互斥锁竞争，100ms 期限）                                                  PASS
```

- 修复方向：把两处互斥锁换成可随 ctx 退出的门（容量 1 的 channel 加 `select`，`leasestore` 的 `gate` 已是这种写法）。

### core-budget-02 跨 Store 挂池时，账本写失败后的多算不会被下一次写入纠正

- 严重度：P3；证据级别：已复现
- 位置：`core/budget/pool.go:248-258`；写入次序 `core/budget/controller.go:327-337`
- 触发条件：控制器与池分属不同 `Store`；一次预留已写入池，但账本 `Save` 失败；随后该运行成功写入一次，且内容与失败的那次不同。
- 实际：失败后账本修订号未前进，下一次写入复用同一修订号，`applySettle` 对同修订号逐维取最大值，多算原样保留。按代码推断，要等第二次成功写入（修订号前进，直接覆盖）才纠正；若那是运行的最后一次写入，则一直保留到池键轮换，其他运行会被误拒。
- 预期：`core/budget/README_CN.md:85` 写明“池写入之后崩溃或运行写入失败只会多算，运行的下一次预留或用量登记即纠正”。同一段也写了同修订号取最大值，两处说法互相矛盾；崩溃多算本身是声明过的取舍，这里报的是纠正时机不成立。

复现（池限 100 Token）：

```go
require.NoError(t, a.ReserveEstimated(ctx, "a1", 10))
fail = true // 仅让账本 Save 失败一次
require.ErrorContains(t, a.ReserveEstimated(ctx, "a2", 80), "crash")
require.NoError(t, a.RecordUsage(ctx, "a1", &interfaces.TokenUsage{TotalTokens: 9})) // 下一次用量登记
require.NoError(t, b.ReserveEstimated(ctx, "b1", 50))
```

```
账本 tokens=10 requests=1；池 tokens=90 requests=2；运行 b 预留 50：共享预算池额度已用完   FAIL
```

- 修复方向：最小改动是把 README（中英文）改为“第二次成功写入后纠正”。若要兑现原承诺，需要能区分“同一持有者重试”与“旧持有者竞争”的标识（如每次写入的随机令牌），不能直接去掉取最大值，否则会重新引入 D-09 的少算。

### core-budget-03 未设 WithClock 时，准入判断与 Bind 使用不同时钟

- 严重度：P3；证据级别：已复现
- 位置：`core/budget/controller.go:467-472`（`nowFrom` 回落到 `execscope.Now(ctx)`）、`controller.go:480-482`（`Bind` 用系统时间）；契约在 `controller.go:91-92`
- 触发条件：宿主用 `budget.New` 建控制器且未传 `WithClock`，设置了 `DeadlineUnixMilli`，再把它交给带自定义 `Clock` 的 `execution.Scope`。由 `BudgetConfig` 自动建的控制器会带上 Scope 时钟，不受影响。
- 实际：`Bind` 按系统时间给出剩余 1 小时，`Reserve` 却按 Scope 时钟判定已到期。
- 预期：godoc 写明省略时使用 `interfaces.SystemClock()`；两处至少应使用同一时钟。

复现（截止时间在 1 小时后，Scope 时钟快 2 小时）：

```go
c, _ := budget.New(budget.Config{RootKey: "run", Version: "v1", DeadlineUnixMilli: time.Now().Add(time.Hour).UnixMilli()})
s, _ := execution.NewScope(execution.Config{RunID: "run", Budget: c, Clock: fastClock{interfaces.SystemClock()}})
ctx, cancel, _ := s.Bind(context.Background())
err := c.Reserve(ctx, "x")
```

```
Bind 后 ctx 剩余=1h0m0s，Reserve err=根预算截止时间已到: context deadline exceeded   FAIL
```

- 修复方向：先定契约。`435a3234` 引入了 Scope 时钟回落，看起来是有意为之；若保留，`Bind` 应改用同一来源并更新 `WithClock` 的 godoc，否则 `nowFrom` 改回系统时钟。

### core-budget-04 持久账本接受非法 UTF-8 的键，写入后键被改写

- 严重度：P3；证据级别：已复现
- 位置：编解码 `core/budget/controller.go:261`、`controller.go:329-337`；重复键判断 `core/budget/attribution.go:113`、用量查找 `attribution.go:151`
- 触发条件：宿主直接调用公开 API，传入含非法 UTF-8 的预留键或 `RootKey`（例如按字节截断的中文标识）。框架内的模型、工具与压缩键取自摘要或 UUID，不受影响；`memory` 后台键含命名空间文本，是否可达未验证。
- 实际：JSON 编码把非法字节换成 U+FFFD。
  - 预留键：同一键可反复准入，账本只记 1 次，绕过 `MaxModelRequests`；随后登记用量报“没有预留”。
  - `RootKey`：第一次预留成功，之后每次都报“配置已变更”，该运行的账本不可再用。
- 预期：重复键返回 `ErrReservationExists`（README），或在入口拒绝非法键。内存控制器行为正确，两种控制器不一致。

复现（`MaxModelRequests: 2`，键为 `"任务一"[:7]`）：

```
内存：同一键 10 次预留，准入 1 次，账本 1，末次 err=model request reservation already exists；登记用量 err=<nil>
持久：同一键 10 次预留，准入 10 次，账本 1，末次 err=<nil>；登记用量 err=usage has no reservation   FAIL
RootKey="任务一"[:7]：第二次 Reserve err=budget configuration or record changed                    FAIL
```

- 修复方向：在 `newController`、`NewDurablePool` 与各预留入口用 `utf8.ValidString` 校验。`AgentID`、分支 `Prefix` 等同样落盘的字符串应一并检查（未单独复现）。

### core-budget-05 sameStore 对内含不可比较值的 Store 包装会 panic

- 严重度：P3；证据级别：已复现
- 位置：`core/budget/controller.go:347-356`
- 触发条件：控制器与池共用一个值类型的 `Store` 包装，其接口字段里装着不可比较的动态值（如含切片的结构体值）。外层类型通过 `reflect.Type.Comparable()`，`a == b` 在运行时仍会 panic。指针形式的 Store 不受影响。
- 实际：首次预留即 panic。预期：按“不同 Store”走跨 Store 路径，或正常比较；`durable.Store` 契约未要求实现可比较。

复现：

```go
type bhInner struct { durable.Store; tags []string }
type bhOuter struct{ durable.Store }
s := bhOuter{bhInner{Store: newTestStore(t)}}
// NewDurablePool(…, s) 与 NewDurable(…, s, WithParent(p)) 均成功
c.Reserve(ctx, "x")
```

```
Panic value: runtime error: comparing uncomparable type budget.bhInner
  core/budget.sameStore → (*Controller).transaction → ReserveAttributed → ReserveEstimated → Reserve   FAIL
```

- 修复方向：改用 `reflect.Value.Comparable()`，它会检查接口字段的动态值。

## 存疑

### S1 租约丢失时可能只返回 context.Canceled

- 位置：`core/budget/controller.go:302`、`core/budget/pool.go:195`、`pool.go:338`，持锁后直接返回 `ctx.Err()`，未像 `core/durable/runner.go:205`、`operation.go:378`、`workflow/durable.go:272` 那样用 `durable.JoinLeaseLost` 补上原因。
- 已有证据：用加锁后立即以 `ErrLeaseLost` 取消的替身 Store，得到 `err=context canceled，leaseLost=false`，调用方会误以为是自己取消。
- 缺少的证据：真实 `leasestore` 下能否遇到。它的 `Lock`、`Load`、`SaveAll` 自己会补 `ErrLeaseLost`，只剩两次 Store 调用之间的纯计算窗口，极短。两种情况都不会写入，只影响错误分类。
- 最短验证：用 `leasestore` 加内存后端，在 `Load` 返回后、`ctx.Err()` 检查前触发续约失败，断言返回错误包含 `ErrLeaseLost`。

## 已排除

- 并发超支：检查与写入在同一把锁内完成；现有争用测试（如 `TestLineageLimitAdmitsExactlyUnderContention`）断言准入数恰等于限额。
- 预留失败留下半份登记：`transaction` 在 `fn` 出错时丢弃副本，不写回。
- 重放重复扣减：重复键返回 `ErrReservationExists`；同一证据重复登记幂等。
- 归因不守恒：每条预留只计入一个 Self 或 Unattributed，Inclusive 沿祖先累加；环与缺失祖先会被拒绝。
- 整数溢出：`reservedTokens`、用量累加、池校验与 `applySettle` 都有上界检查。本目录没有浮点费用字段。
- 预留不退还、池崩溃后多算、池准入串行：README 声明的取舍。
- 旧持有者迟到写入使池少算（D-09）：修订号围栏有效，未发现绕过。
- 分支限额前缀拼错不生效（G-12）：已记录，由 `UnmatchedLineage` 报告。
- 流式中途取消丢用量：`builder/agent_usage.go:137` 用 `WithoutCancel` 加落盘期限登记；缺失用量记为未知。
- 运行锁与池锁互锁：全部路径都是先运行锁后池锁。
- `Remaining` 查询池时传外层 ctx（`controller.go:389`）：只读，未发现错误结果。
- `Bind` 到期后返回普通 `DeadlineExceeded` 而非 `ErrDeadlineReached`：README 只承诺包装 `context.DeadlineExceeded`。

## 移交

无。
