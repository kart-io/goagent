# core/durable Bug 审核（第二轮）

审核范围：`core/durable` 及 `leasestore`、`leasestore/backendtest`、`migrate`、`storetest`。基线 `b667e4ea`，Go 代码与 `093f5ff1` 一致。

盲审说明：阶段一没有打开第一轮报告、项目纪要和提交记录。会话环境自动注入过历史记忆的条目标题，其中有一条写到“P0 和 P2 发现涉及 workflow、durable operations、internal scopes”，没有位置、编号和内容；盲审发现都来自读源码和运行测试。

## 结论

- 盲审：P0 0 条，P1 1 条，P2 1 条，P3 3 条；存疑 0 条。5 条全部已复现。
- 对比后：两轮一致 2 条，第一轮独有·成立 2 条（P0、P2 各 1），第一轮独有·不成立 0 条，未定 0 条，第二轮新增 3 条（P2 1 条、P3 2 条）。第一轮存疑 1 项，核实为成立（P3）。
- 盲审漏掉了第一轮的 P0 `core-durable-04` 和 P2 `core-durable-02`，两条都已独立复现。
- 最重要的两条：
  1. `core-durable-r2-01`（P1）：`Do` 用输入的原始字节算意图指纹，而快照保存时会压缩 JSON。续跑后同一份数据的字节变了，`Do` 误报“意图已变”，运行再也无法恢复。README 的 `charge` 示例就会触发。
  2. `core-durable-r2-02`（P2）：`run` 已成功返回、只是输出不是合法 JSON 时，记录被当成“结果已知的普通失败”，`RetryFailed` 会把副作用再执行一次。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---:|---|---|
| `run.go` | 155 | 是 | 02 的另一入口 |
| `errors.go` | 26 | 是 | 无 |
| `context.go` | 30 | 是 | 无 |
| `resume.go` | 37 | 是 | 无 |
| `inbox.go` | 146 | 是 | 无 |
| `interrupt.go` | 132 | 是 | 01 的受影响路径（`Await[json.RawMessage]`） |
| `operation.go` | 617 | 是 | 01、02 |
| `runner.go` | 343 | 是 | 01、03 |
| `diagnostics.go` | 200 | 是 | 无 |
| `file_store.go` | 590 | 是 | 01、05 |
| `migrate/operations.go` | 134 | 是 | 无 |
| `leasestore/backend.go` | 160 | 是 | 无 |
| `leasestore/store.go` | 702 | 是 | 01、04 |
| `leasestore/session.go` | 246 | 是 | 无 |
| `leasestore/backendtest/backendtest.go` | 130 | 是 | 无 |
| `storetest/storetest.go` | 630 | 是 | 无 |

测试文件按需读。为核实还读了 `codec/json/json.go`、`internal/execscope`、`core/internal/txnlog`、`execution/scope.go` 的 `Bind`、`core/session/durable.go` 和 gofrs/flock 源码。

复现测试在草稿目录 `/private/tmp/claude-501/s/907756126884/scratchpad/r2/core-durable`：`r2_durable_test.go`、`r2_leasestore_test.go`、`overlay.json`。运行方式：

```
go test -overlay=<草稿目录>/overlay.json -run '^TestR2' ./core/durable/ ./core/durable/leasestore/ -v
```

## 发现

### core-durable-r2-01 数据经快照保存后字节改变，续跑时 `Do` 误报意图已变，运行无法恢复

- 严重度：P1。证据级别：已复现（FileStore 与 leasestore）。
- 位置：`operation.go:379`、`operation.go:393-395`（按原始字节算指纹并拒绝）；`runner.go:217`、`runner.go:278`（内存里保留原始字节传给步骤）；`file_store.go:114`、`leasestore/store.go:469`（`json.Marshal(snapshot)` 会压缩 `Data` 的空白，并把 `<`、`>`、`&` 转义）；`operation.go:576`（`Value` 同样被改写）。
- 触发条件：
  1. Runner 的 `initial` 或上一步输出含多余空白或 `<`、`>`、`&`，步骤内以 `in.Data` 作为 `Do` 的输入（README `charge` 示例的写法），该步骤随后失败或进程崩溃，再续跑。首次拿到的是原文，续跑拿到的是 `Load` 出来的压缩文本。
  2. 不经 Runner：前一个 `Do` 返回的 `record.Value` 作为后一个 `Do` 的输入。首次执行是原文，回放是压缩文本。`Await[json.RawMessage]` 返回同一个 `record.Value`，情况相同。
- 预期：`Store` 契约要求“stores every Snapshot field verbatim”（`runner.go:65`）；同一份数据重放应回放已完成记录。
- 实际：返回 `ErrOperationIntentChanged`，每次续跑都一样。外部效果已生效，运行却无法继续。`MigrateIntent` 只能救已完成的记录，默认也没有配置。
- 对照：输入本来就是紧凑且不含上述字符时正常，所以用 `json.Marshal` 生成数据的调用方不受影响。`workflow/interrupt.go:116` 的 `sameJSON` 已按压缩后的字节比较，说明项目在别处考虑过空白差异。

复现（`TestR2RunnerDataBytesChangeAcrossResume`、`TestR2RecordValueBytesChangeOnReplay`、`TestR2LeaseRunnerDataBytesChange`）：

```go
rec, err := durable.Do(ctx, "charge", in.Data, durable.OperationPolicy{MaxAttempts: 3, RetryFailed: true}, charge)
// ……首次运行在 Do 完成后返回错误，再用同一 ID 续跑
_, err := r.Run(ctx, "refund-42", json.RawMessage(`{"order": "o-1"}`), "")
_, err = r.Run(ctx, "refund-42", nil, "")
```

```
第 1 次续跑：charges=1 err=replay refused: operation intent or attempt policy changed
第 2 次续跑：charges=1 err=replay refused: operation intent or attempt policy changed
--- PASS: TestR2RunnerDataBytesChangeAcrossResume/紧凑
--- FAIL: TestR2RunnerDataBytesChangeAcrossResume/含空格
--- FAIL: TestR2RunnerDataBytesChangeAcrossResume/含小于号
--- FAIL: TestR2RecordValueBytesChangeOnReplay   （同一流程重放应全部回放）
--- FAIL: TestR2LeaseRunnerDataBytesChange
```

- 修复方向：让首次执行和回放看到相同的字节。可在 `Runner`（`initial` 与步骤输出）和 `Do`（`Value`）接收数据时先规范化为保存后的形式，再传给步骤或返回。这样紧凑输入的旧指纹不变；若改为规范化指纹本身，含空白的旧记录会失配，需要兼容。

### core-durable-r2-02 `run` 已成功但输出不是合法 JSON 时记为普通失败，`RetryFailed` 会重复副作用

- 严重度：P2（需要执行体返回非法输出）。证据级别：已复现。
- 位置：`operation.go:480-483`、`operation.go:506-514`（记为 `failed/execution`）、`operation.go:452-453`（`RetryFailed` 直接放行）；`run.go:125-128`（`Call` 编码返回值失败，如含 NaN，走同一分类）。
- 触发条件：`run` 返回 nil 错误，输出为非 JSON 文本；或 `Call[T]` 的返回值无法编码。策略为 `RetryFailed` 且 `MaxAttempts` 大于 1，之后再次调用。
- 预期：`operation.go:475` 写明“run 已成功返回时效果已经生效”，`RetryFailed` 的 godoc 限定为“结果已知的普通失败”。这里效果已经发生，不应当作没有发生而重跑。
- 实际：`Interrupted()` 为 false，不会当作待核对的中断；没有配置 `Reconcile` 时直接再次执行。

复现（`TestR2UnencodableOutputRerunsEffect`）：

```
operation output is not JSON
status=failed kind=execution interrupted=false
operation output is not JSON
expected: 1   actual: 2   （run 已成功返回，效果不应重复）
```

- 修复方向：`run` 返回 nil 错误而输出不可保存时，记为不会被 `RetryFailed` 自动重跑的类别（如 `effect_unknown`），`Call` 的编码失败同样处理。

### core-durable-r2-03 Runner 保存执行意图期间丢失租约，仍会执行步骤

- 严重度：P3。证据级别：已复现（用保存成功后撤销租约的 Store）。
- 位置：`runner.go:267-270`。保存意图后直接调用 `step.Run`，没有再检查 `ctx`。同一情形 `operation.go:470-473` 有专门检查，注释为“写 pending 期间丢了租约就不能再执行副作用”。
- 触发条件：`Save` 返回成功，但锁 ctx 在此期间已以 `ErrLeaseLost` 取消（续约被判丢失，或本地有效期到期）。
- 预期：`Store.Lock` 契约要求锁内工作在租约丢失后停止。
- 实际：不理会 ctx 的步骤会在失去锁后执行，可能与接管者同时执行同一步。
- 严重度理由：窗口很窄；步骤本来就是至少执行一次，外部写入须按 `Key` 去重；理会 ctx 的步骤不受影响。

复现（`TestR2RunnerRunsStepAfterLeaseLost`）：

```
步骤执行时 cause=持久运行锁已失效，拒绝写入
Should be zero, but was 1
```

- 修复方向：在 `runner.go:269` 之后加与 `Do` 相同的检查。

### core-durable-r2-04 `OpTimeout` 校验不足，通过校验的配置在一次续约超时后就丢租约

- 严重度：P3（默认配置不受影响）。证据级别：已复现。
- 位置：`leasestore/store.go:141-144`。注释称本地有效期“须容得下一次续约失败后的下一次续约”，校验式是 `OpTimeout < LeaseTTL-2*RenewInterval`，没有计入失败的那次续约本身最长占用 `OpTimeout`。
- 触发条件：显式设置较大的 `OpTimeout`，如 TTL 3s、续约间隔 100ms、`OpTimeout` 2.7s。本地有效期只有 300ms，一次续约挂起就过期。要满足注释，需要大致 `RenewInterval + OpTimeout < LeaseTTL - OpTimeout`。
- 实际：健康的持有者被取消，正在执行的操作以 `ErrLeaseLost` 中断。
- 默认的 `OpTimeout` 不超过 `(LeaseTTL-2*RenewInterval)/2`，满足上式。

复现（`TestR2OneRenewTimeoutLosesLease`）：

```
300ms 后丢失：持久运行锁已失效，拒绝写入
--- PASS: .../OpTimeout默认
--- FAIL: .../OpTimeout接近上限
```

- 修复方向：校验改为 `2*OpTimeout + RenewInterval < LeaseTTL`。

### core-durable-r2-05 `FileStore.SaveAll` 遇到含非法 UTF-8 的 ID 时返回成功，却写到另一个 ID

- 严重度：P3。证据级别：已复现。
- 位置：`file_store.go:155-158`、`file_store.go:198-200`、`file_store.go:172`。ID 作为 JSON 字符串写入提交日志，非法字节被替换为 U+FFFD，应用时按替换后的 ID 计算文件路径；`Save` 和 `Load` 直接用原始 ID 计算路径（`file_store.go:68`）。
- 触发条件：ID 含非法 UTF-8，且走 `SaveAll`。`ValidateWrites` 不检查 ID 编码，契约也没有限制。
- 实际：`SaveAll` 返回 nil，随后 `Load` 同一 ID 得到旧值。

复现（`TestR2SaveAllInvalidUTF8ID`）：

```
expected: "新"
actual  : "旧"
```

- 修复方向：提交日志中保存 `digest(id)` 或字节编码的 ID（须兼容旧日志），或在 `ValidateWrites` 拒绝非法 UTF-8 的 ID。

## 存疑

无。

## 已排除

- 能通过 `json.Valid` 却无法保存的输出：重复键、非法 UTF-8、孤立代理项都能保存并回放（`TestR2ValidButUnsavable` 通过）。
- 内层 `Scope.Bind` 被外层执行键遮蔽：`execution/scope.go:282-286` 会拒绝已绑定日志或执行键不同的 ctx。
- 等锁失败泄漏文件描述符：gofrs/flock 在 `try` 失败时由 `ensureFhState` 关闭文件。
- `Do` 的锁 ctx 派生、写 pending 期间丢租约、迟到的取消仍记 completed、终态保存用独立期限：实现与注释、契约一致。
- `nested_attention` 不计次数并总是重新进入；`Resumable` 的 pending 只在 `MaxAttempts` 内重新进入：`OperationPolicy` godoc 写明。
- `Reconcile` 确认效果未发生后仍需 `RetryFailed` 且次数未用尽才重跑：godoc 说的是必要条件，不是缺陷。
- 步骤可能重复执行、`WithReplayOnly` 下不写入：README 与 godoc 写明。
- FileStore 批量写入的崩溃恢复：`Load`、`Save` 都先前滚，不会读到旧值，也不会被迟到的前滚覆盖。
- `fileScope.Load` 前滚与 `RemoveScope` 竞争：墓碑已先生效，读取会复核墓碑；最坏是 `RemoveScope` 返回目录非空错误，可重试。
- 闸门文件被 `PruneRemoved` 替换：`lockGate` 用 `SameFile` 复核后重试。
- leasestore 的进程内闸门、令牌、定时器、`Close` 与 `WaitGroup` 的先后：未发现竞争；批量写入被拒时整批按丢失处理、解锁失败返回 nil 均有说明。
- `FileStore.Save` 传入 nil 快照会写入 `null`：契约只要求 `SaveAll` 拒绝 nil 快照，包内没有这样的调用。
- `AppendOnce` 多次使用空键被视为重复：键由调用方提供，与 godoc 一致。
- 计划描述符用 NUL 分隔，步骤名含 NUL 时可能碰撞：步骤名是代码常量，只能刻意构造。
- 收件箱在锁内读改写；`migrate` 的加锁顺序和 ctx 传递：未发现问题。

## 移交

无。

## 与第一轮对比

阶段二的核实测试为草稿目录中的 `r2_phase2_test.go`（注入 `core/durable`）和 `r2_taint_test.go`（注入 `workflow`），用例名以 `TestR2P2` 开头。

| 第一轮编号 | 第二轮编号 | 归类 | 核实依据 |
|---|---|---|---|
| core-durable-01（P1） | core-durable-r2-01（P1） | 两轮一致 | 原因、位置、严重度相同。第二轮另用 `leasestore` 实际复现，第一轮该处是读码 |
| core-durable-02（P2） | 无 | 第一轮独有·成立（P2） | `operation.go:465` 重入前把 `nested_attention` 改写为 `ambiguous`，下次在 `:423` 判定 `nested` 为假，`:446` 不放行。重写测试后，崩溃和取消各两个子用例都返回 `operation "outer" needs host attention`，不中断的对照组通过。违反 `OperationPolicy.Resumable` godoc 的“always re-entered” |
| core-durable-03（P3） | core-durable-r2-04（P3） | 两轮一致 | 原因、位置、严重度相同，修复条件等价：`2*OpTimeout + RenewInterval < LeaseTTL` |
| core-durable-04（P0） | 无 | 第一轮独有·成立（P0） | `operation.go:418-421` 直接返回记录，不进入 Dispatcher；失败节点的检查点不前进（`docs/design/GRAPH_TAINT_G03.md:135`），重跑时污点只能靠回放恢复。复现结果 `writes=1 asks=0`；不包 `Do` 重跑、包 `Do` 但不重跑两个对照组都是 `writes=0 asks=1`。写工具绕过审批，按规程属安全绕过，维持 P0 |
| 无 | core-durable-r2-02（P2） | 第二轮新增 | 见发现。审计 D-04 讲的是工具返回普通错误后重跑，修复在 `tools` 的默认策略；本条是 `run` 返回 nil 错误，入口和原因都不同 |
| 无 | core-durable-r2-03（P3） | 第二轮新增 | 见发现。第一轮“已排除”中的“写 `pending` 后复查租约”只对 `Do` 成立，`Runner` 没有复查 |
| 无 | core-durable-r2-05（P3） | 第二轮新增 | 见发现。与第一轮 `core-session-03` 同类，但在 `durable.FileStore`，修 `core/session` 不会覆盖这里 |

查重范围：`BUG_HUNT_REPORT.md`、合并审计 §10、`doc/项目纪要-costa.md`，另查了 `CHANGELOG.md` 和设计文档。三条新增都没有记录为有意推迟或取舍。

### 第一轮存疑项的结论

**S1 作用域 `Load` 与 `RemoveScope` 并发：成立，P3。** 让 `Load` 通过墓碑检查后停在提交日志锁上，再让它的前滚与 `RemoveScope` 删除目录并发（`TestR2P2ScopeLoadRacesRemove`）。时序由测试刻意安排：

```
RemoveScope: unlinkat .../scopes/acba25…: directory not empty；残留文件 60；Load: 持久作用域已删除，拒绝读写
RemoveScope 报错 10/15，返回成功却有残留 0/15
```

- 影响：`RemoveScope` 偶尔返回错误并留下文件。墓碑已生效，数据读不到；测试中每次重试都清理干净。
- 触发前提：作用域内有崩溃留下的未应用批量写入，且读取与删除同时发生。
- 位置：`file_store.go:549`（`Load` 不持闸门却会前滚写入）、`file_store.go:258`（`os.RemoveAll`）。

### 对盲审内容的更正

- 盲审“已排除”称 `nested_attention` “总是重新进入”是 godoc 写明的正确行为。只有重入期间不再中断时才成立，`core-durable-02` 是反例。
- 盲审“已排除”把 `fileScope.Load` 与 `RemoveScope` 的竞争归为可重试错误。影响判断无误，但它确实违反 `RemoveScope` 先等进行中写入结束再删除的说明，改按 S1 计为 P3。
