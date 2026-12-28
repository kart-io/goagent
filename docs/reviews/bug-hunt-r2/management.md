# management Bug 审核（第二轮）

## 结论

盲审数量：P0 0 条，P1 1 条，P2 6 条，P3 4 条，共 11 条（10 条已复现，1 条已确认）；另有存疑 4 条，不计入。

最重要的三条：

1. management-r2-01：分叉命令重试时无时限地等源会话执行锁，整个 worker 的命令轮询停摆，取消命令也无法处理。
2. management-r2-02：`attention` 任务可以凭旧的输入等待点直接续跑，绕过核对要求，外部效果重复执行。
3. management-r2-05、management-r2-04：一次短暂的会话日志读写失败，就让已完成任务丢失结果，或让从未开始的任务只能取消。

对比后的数量（两轮合并去重）：P0 0 条，P1 1 条，P2 9 条，P3 4 条，共 14 条，全部已复现。

- 两轮一致：第一轮 5 条（management-01、02、04、07、08），对应本轮 6 条（r2-01、07、04、05、03、09）。
- 第一轮独有：3 条（management-03、05、06），重跑复现测试后全部成立；不成立 0 条，未定 0 条。
- 第二轮新增：4 条（r2-02、r2-06、r2-08、r2-10）。
- 第一轮存疑：1 条成立（对应 r2-11），1 条仍存疑。
- 第一轮把 r2-02 的情形列为“已排除”，本轮复现测试推翻了该结论。

盲审说明：

- 上下文压缩后，会话启动钩子自动注入了 claude-mem 的条目标题（如“Detailed P1 Bug Findings for Management, MCP, and Media Modules”）。只见到标题，没有任何具体发现；没有主动查询历史记忆、第一轮报告、纪要或提交记录。
- 所有复现测试通过 `-overlay` 注入，没有修改仓库内的产品代码或测试。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| management/agent.go | 111 | 是 | 无发现 |
| management/auth.go | 55 | 是 | 无发现 |
| management/build_retry.go | 122 | 是 | 无发现（时长统计见 r2-09） |
| management/cursor.go | 25 | 是 | 无发现 |
| management/errors.go | 19 | 是 | 无发现 |
| management/history.go | 65 | 是 | 无发现 |
| management/observation.go | 247 | 是 | r2-09 |
| management/outbox.go | 179 | 是 | 存疑 S2、S3 |
| management/query.go | 259 | 是 | r2-10、r2-11 |
| management/reconciliation.go | 42 | 是 | 无发现 |
| management/recovery.go | 67 | 是 | 见 r2-05 |
| management/retention.go | 97 | 是 | 无发现（与 r2-11 相关） |
| management/revision.go | 43 | 是 | 无发现 |
| management/service.go | 276 | 是 | 无发现 |
| management/session.go | 443 | 是 | r2-01、r2-03 |
| management/store.go | 46 | 是 | 无发现 |
| management/task.go | 315 | 是 | r2-02 |
| management/terminal.go | 22 | 是 | 存疑 S4 |
| management/types.go | 619 | 是 | 无发现 |
| management/usage.go | 99 | 是 | 无发现 |
| management/worker.go | 1192 | 是 | r2-01、r2-02、r2-04 至 r2-08，存疑 S1、S2 |

21 个非测试文件全部通读，没有未读完的文件。测试文件按需阅读。

## 发现

复现测试：

- `/private/tmp/claude-501/s/907756126884/scratchpad/r2/management/r2_management_test.go`
- `/private/tmp/claude-501/s/907756126884/scratchpad/r2/management/r2_adapters_test.go`
- `/private/tmp/claude-501/s/907756126884/scratchpad/r2/management/overlay.json`

运行方式（在仓库根目录）：

```
D=/private/tmp/claude-501/s/907756126884/scratchpad/r2/management
GOWORK=off go test -overlay=$D/overlay.json -run '^TestR2' ./management/ ./management/adapters/
```

### management-r2-01 分叉命令无时限等待源会话锁，整个命令轮询停摆

- 严重度：P1；证据：已复现（`TestR2ForkRetryBlocksPollLoop`）
- 位置：`management/session.go:397`；调用点 `management/worker.go:319`
- 触发条件：分叉已受理，但首次准备因存储读写失败退避，或停在 `attention` 后由 `ResetSession` 重新入队；此时源会话开始了新任务。
- 路径：`poll` 单协程逐条处理命令（worker.go:311）→ `applySession(ctx, c)`（:319）→ `Sessions.Lock(ctx, 源日志, "management/execution")`（session.go:397）。`Lock` 按契约阻塞到取得锁或 ctx 结束，这里的 ctx 是 worker 的 ctx，没有时限；`ActiveTaskID` 检查在取锁之后（:407），拦不住。任务执行路径对同一把锁有 `PersistTimeout` 时限（worker.go:802-809）。
- 实际：所有租户的命令停止处理，直到源任务结束；对该源任务的取消命令也排不到，源任务若只会因取消退出，则一直卡住。
- 预期：README“会话准备与重置”写明源会话忙或锁被占是暂时状态，命令保持 `pending`、`ErrorKind` 为 `session_busy`，按 `BuildRetryDelay` 重试；`types.go:381-384` 写明会话锁等待受 `PersistTimeout` 约束。
- 输出：

```
--- FAIL: TestR2ForkRetryBlocksPollLoop (3.63s)
    r2_management_test.go:54: 分叉命令: pending/application_retry
    r2_management_test.go:67: 取消 3 秒后任务仍为 canceling：poll 阻塞在分叉取锁
```

- 修复方向：取锁前先查 `ActiveTaskID`，并给取锁加上与执行路径相同的 `PersistTimeout` 时限，超时按 `ErrLockUnavailable` 走 `session_busy`。

### management-r2-02 `attention` 任务可用旧等待点续跑，绕过核对并重复执行

- 严重度：P2；证据：已复现（`TestR2AttentionResumeWithStaleWaitReruns`）
- 位置：`management/task.go:272-286`；`management/worker.go:621-645`、`:1132`
- 触发条件：任务先停在输入等待点，回答后续跑进入 `attention`；调用方再次用同一 `WaitID` 调用 `ResumeTask`，且运行时的 `Inspect` 返回 `absent` 或 `waiting`。
- 路径：进入 `attention` 时 `finish` 不清 `t.Waits`（:1132-1133），等待点和纪元都还在；`ResumeTask` 的输入分支不检查任务状态（task.go:273-282）；`start` 只排除 Running/Canceling（:611），等待点与纪元匹配即放行（:622-645）；`Inspect` 为 `absent` 时直接 `Run`（:951）。
- 实际：没有核对证据，第二次 `ResumeTask` 被接受，运行时再次执行。
- 预期：README“未知外部效果保持 attention，须提供可信核对证据，不能直接重新执行”。
- 影响边界：内置 native 运行时由 `durable.Do` 的操作记录兜住，graph 由 `Inspect` 的中断判定兜住；受影响的是自定义运行时，故定 P2。
- 输出：

```
    r2_management_test.go:92: attention 上不带核对证据的 ResumeTask 返回 err=<nil>
    r2_management_test.go:94: Not equal: expected: 1  actual: 2
        Messages: 未提供核对证据不得重新执行
```

- 修复方向：输入续跑只在 `WaitingInput`/`WaitingApproval` 时受理，`start` 事务内同样检查；或进入 `attention` 时清空等待点。

### management-r2-03 父会话可在分叉停于 `attention` 时被删除，分叉无法恢复

- 严重度：P2；证据：已复现（`TestR2DeleteParentWithAttentionFork`）
- 位置：`management/session.go:249`
- 触发条件：分叉准备失败停在 `attention`（日志一次读出无效内容即可），随后删除父会话。
- 路径：删除前只枚举 `pending`、`blocked` 命令；停在 `attention` 的分叉命令状态是 `attention`（worker.go:344），不在其中。
- 实际：`DeleteSession` 成功并删掉源日志；宿主再 `ResetSession` 时源会话已不存在，分叉只能回到 `attention`。
- 预期：README“有尚未就绪的分叉”时返回 `ErrManagementConflict`。
- 输出：

```
    r2_management_test.go:111: DeleteSession(父)=<nil>
    r2_management_test.go:115: 故障排除后重置分叉，仍回到 attention：源日志已删
    r2_management_test.go:117: Expected error with "资源状态或幂等内容冲突" in chain but got nil.
```

- 修复方向：枚举条件加上 `attention` 状态的分叉命令。

### management-r2-04 执行前一次暂时性日志故障，就让未开始的任务只能取消或直接失败

- 严重度：P2；证据：已复现（`TestR2TransientReadStrandsUnstartedTask`、`TestR2LockErrorFailsUnstartedTask`）
- 位置：`management/worker.go:827-831`（读结果信封失败）；`:810-817`（取锁返回 I/O 错误）；`:832-836` 同型
- 触发条件：任务启动时会话日志读取失败一次，或 `Lock` 返回非 `ErrLockUnavailable` 的错误一次。
- 实际：读失败时任务进入 `attention`，没有 `Operations` 也没有等待点，不能核对也不能续跑，只能取消；取锁失败时任务直接终结为 `failed/execution`。两种情况 `Run` 都没有执行过，故障随后已恢复。
- 预期：尚未执行任何步骤时应像 `session_locked`、`build_unavailable` 一样重排（:812-814 的注释就是这个理由）。README 对暂时故障的重试承诺只明文写在会话命令上，任务侧没有文档说明这种终结是有意的，故定 P2。
- 输出：

```
    r2_management_test.go:147: 故障早已恢复，任务仍为 attention（error_kind="" operations=[] waits=[] runs=0）
    r2_management_test.go:182: expected: "succeeded"  actual: "failed"
        Messages: error_kind="execution" runs=0
```

- 修复方向：这几处的存储错误按阻塞重排处理；信封内容不匹配等确定性错误仍进 `attention`。

### management-r2-05 保存结果信封失败一次，已完成的结果丢失且任务只能取消

- 严重度：P2；证据：已复现（`TestR2SaveOutcomeTransientLosesResult`）
- 位置：`management/worker.go:995-999`
- 触发条件：`Run` 返回 `completed`，随后 `saveOutcome` 写会话日志失败一次。
- 实际：任务变为 `attention/outcome_unconfirmed`，`Result` 为空，`Operations` 为空，因此不能核对续跑；`retryUnconfirmed`（recovery.go）只处理命令仍为 `applying` 的情况，而这里 `finish` 已把命令置为 `applied`，不会再试。结果没有写进任务，也没有经 `Report` 上报原因。
- 预期：暂时性写失败应重试，或留在可恢复的状态。
- 输出：

```
    r2_management_test.go:218: expected: "succeeded"  actual: "attention"
        Messages: error_kind="outcome_unconfirmed" operations=[] result=null
```

- 修复方向：在 `PersistTimeout` 内重试保存；仍失败时保留 `RecoveryNeeded`，使命令可重新核对。

### management-r2-06 `Cleanup` 回调 panic 覆盖已落盘的成功结果

- 严重度：P2；证据：已复现（`TestR2CleanupPanicDiscardsResult`）
- 位置：`management/worker.go:873-877` 与 `:779-783`
- 触发条件：任务成功、结果信封已保存，之后 `Binding.Cleanup` 发生 panic。
- 路径：`Cleanup` 的 defer 先于外层 defer 执行，panic 由外层 `recover` 接住，`result` 被整体替换为 `attention/panic`。
- 实际：任务为 `attention`，已保存的 `completed` 信封不再被读取，没有 `Operations`，只能取消。`Cleanup` 返回错误时只上报、不影响结果（:876）。
- 预期：清理失败不应改变已确认的业务结果，panic 与返回错误的处理应一致。
- 输出：

```
    r2_management_test.go:244: 已落盘的结果信封: {... "Result":{"outcome":"completed","output":{"ok":true}, ...}}
    r2_management_test.go:247: expected: "succeeded"  actual: "attention"
        Messages: error_kind="panic"
```

- 修复方向：给 `Cleanup` 调用单独 `recover` 并上报。

### management-r2-07 审批记录读取失败一次被当成校验拒绝，已同意的审批再也无法推进

- 严重度：P2；证据：已复现（`TestR2ApprovalReaderBlipStrandsApprovedTask`，使用真实 `NativeFactory`）
- 位置：`management/worker.go:853-855`（`ApprovalReader`）、`:1172-1176`；`core/durable/interrupt.go:92-93`
- 触发条件：审批已同意，续跑时运行时经 `ApprovalReader` 读审批记录失败一次。
- 路径：读取错误从审批校验函数返回，`checkInput` 把任何错误都视为拒绝 → 等待点带 `Rejected` 返回 → `finish` 把续跑命令置为 `conflict/validation_rejected`，任务回到 `waiting_approval`。审批记录已是 `approved`，`DecideApproval` 只接受 `pending`，`ResumeTask` 又拒绝审批等待点。
- 实际：工具没有执行，任务停在 `waiting_approval`，审批不能再次决定，只能取消。
- 预期：读取失败是暂时故障，不是对回答的否定；人已同意的操作应继续执行。
- 输出：

```
    r2_adapters_test.go:57: ResumeTask: 审批等待必须通过审批决定处理
    r2_adapters_test.go:59: task=waiting_approval approval=approved/conflict 拒绝原因="数据库连接中断" 再次决定=资源状态或幂等内容冲突 工具执行=0
```

- 修复方向：区分“读取失败”与“校验不通过”，读取失败时命令保持待处理并重试。

### management-r2-08 后一次 `attention` 没有未决操作时，`Task.Operations` 仍是旧值

- 严重度：P3；证据：已复现（`TestR2StaleOperationsKept`）
- 位置：`management/worker.go:1081-1083`
- 触发条件：任务因某操作进入 `attention`，续跑后又因没有操作列表的原因再次进入 `attention`。
- 实际：`Operations` 仍为上一次的列表；针对旧操作的核对证据仍能通过 `sameOperations` 检查（task.go:268）。
- 预期：README“表示最近一次进入 attention 时的未决操作”。
- 输出：`r2_management_test.go:301: Should be empty, but was [{p tool/pay}]`
- 说明：该测试借 r2-02 的路径续跑；经核对续跑后再次中断也走同一段 `finish`。
- 修复方向：结果为 `attention` 时无条件覆盖 `Operations`，其他结果保留历史。

### management-r2-09 阻塞后的等待时间不计入 `QueuedMillis`

- 严重度：P3；证据：已复现（`TestR2BlockedGapNotCountedAsQueued`）
- 位置：`management/observation.go:56-61`
- 触发条件：任务因构建暂不可用或会话锁被占而阻塞后重试。
- 实际：阻塞的尝试 `Outcome` 为 `blocked`，不匹配 switch 的任何分支，到下次尝试之间的时间不计入任何一项。
- 预期：任务此时处于排队状态，应计入排队时长。
- 输出：`r2_management_test.go:269: elapsed=535 queued=15 execution=0 waiting=0`
- 修复方向：增加 `blocked` 分支，计入 `QueuedMillis`。

### management-r2-10 列表把授权服务故障报成“没有操作权限”

- 严重度：P3；证据：已复现（`TestR2ListMasksAuthorizerOutage`）
- 位置：`management/query.go:142-148`
- 触发条件：自定义 `Authorizer` 对列表项返回 `ErrManagementUnavailable` 或 ctx 错误。
- 实际：列表一律返回 `ErrManagementForbidden`，原错误丢失；同一故障下详情接口原样返回（service.go:176）。
- 预期：与详情接口一致，保留原错误，调用方才能判断该重试还是放弃。
- 输出：

```
    r2_management_test.go:325: GetAgent: 依赖暂不可用
    r2_management_test.go:328: expected: "依赖暂不可用"  in chain: "没有操作权限"
```

- 修复方向：直接返回原错误。

### management-r2-11 列运行记录时任务被回收，整页返回 NotFound

- 严重度：P3；证据：已确认（未写复现测试）
- 位置：`management/query.go:251-255`
- 触发条件：`ListRuns` 读出任务页之后、逐条 `GetRun` 之前，`Prune` 删除了其中一个已结束任务。
- 路径：`ListRuns`（:246）已取得任务列表 → `GetRun`（:252）再次读取任务 → 任务已删，返回 `ErrManagementNotFound` → :253-254 整页失败。中间没有事务或 NotFound 处理。
- 预期：与 `listAuthorized` 对已消失会话的处理一致（:135-137），跳过这一项。
- 修复方向：NotFound 时跳过该项。

## 存疑

| 编号 | 内容 | 缺少的证据 | 最短验证步骤 |
|---|---|---|---|
| S1 | `start` 中 `Authorizer` 返回 `ErrManagementNotFound` 时，续跑命令可能一直 `pending` 并在每次轮询上报 | 没有确认内置或常见授权实现在受理通过后会这样返回 | 让 Authorizer 在受理后返回 NotFound，观察命令状态和上报次数 |
| S2 | 认领 worker 槽位的事务“已提交但返回错误”时，`Run` 直接退出、不释放槽位 | 注释显示已考虑过取消场景；没有确认真实存储后端会出现该结果 | 用提交后返回错误的 Store 包装启动 `Run`，再启动第二个实例 |
| S3 | 同一 `OutboxDispatcher` 并发两次 `Run` 不会被拒绝，可能并行投递 | godoc 没有写明是否允许；投递本身是至少一次 | 并发调用两次 `Run`，检查同一 Delivery 是否同时投递 |
| S4 | 从等待状态取消或失败后，终态任务的 `Waits` 仍保留 | 没有找到终态 `Waits` 应为空的文档契约 | 由维护者确认契约 |

## 已排除

| 怀疑 | 排除依据 |
|---|---|
| 执行锁等待超时的错误类型不对，导致任务被终结 | `core/session/store.go` 的 `Lock` 契约要求包装 `ErrLockUnavailable`，内存与文件实现都如此 |
| `retryUnconfirmed` 与 `finish` 竞态 | 二者以命令状态和槽位所有权在事务内互斥 |
| 双等待点时 `resume` 纪元错配 | worker.go:1108 对非目标等待点保留纪元 |
| `Shutdown` 与 `Run` 关闭竞态、关闭时收尾写入被取消 | 收尾使用脱离取消的 `persistCtx` |
| `mutate` 跨主体串用幂等记录、冲突内容被重放 | 记录按租户与 Subject 隔离，且比对请求内容 |
| `Prune` 误删 `task.resume` 幂等记录 | 清理条件已覆盖按任务拼接的操作名 |
| `ContextSession` 并发与归属、`FilterHistory` 上限 0、列表游标哈希、`recover` 分页 | 逐条读代码核对，行为符合 godoc |
| 出站投递结果覆盖较新的记录 | 更新带修订号比较 |
| 取消与领取竞态 | 在同一协程处理，且领取事务内重读任务 |

## 移交

- core/durable：`core/durable/interrupt.go:92-93` 把校验函数的任何错误都当作拒绝，调用方无法表达“暂时无法校验”。management-r2-07 的修复可能需要在这里增加区分方式。

## 与第一轮对比

核实方法：每个编号回到源码核对，并在当前代码上重跑第一轮报告里的复现代码；8 条全部仍然失败。

| 第一轮编号 | 第二轮编号 | 归类 | 核实依据 |
|---|---|---|---|
| management-01（P1） | management-r2-01（P1） | 两轮一致 | `session.go:397` 取锁无时限，两轮测试都显示取消送不到。第一轮测试还显示无关会话停在 `preparing` |
| management-02（P2） | management-r2-07（P2） | 两轮一致 | 两轮都用 `NativeFactory` 复现；源头是 `core/durable/interrupt.go:92-93` |
| management-03（P2） | 无 | 第一轮独有·成立 | `task.go:107-108` 把 `blocked` 的恢复命令算作会继续执行，`:123` 因此不终结；`worker.go:479-483` 在权限恢复前不会执行该命令，`task.go:244` 又拒绝新的恢复。重跑输出：`首次取消 1s 后=attention cancel_requested=true；再次取消=attention；会话占用=true` |
| management-04（P2） | management-r2-04、management-r2-05（均 P2） | 两轮一致 | 主位置 `worker.go:827-831` 相同。第一轮只按代码判断的 `saveOutcome` 分支由 r2-05 复现；取锁返回 I/O 错误直接 `failed` 的分支（`:810-817`）是本轮补充。`Inspect` 出错的分支（`:884-889`）经读码确认走同一出口 |
| management-05（P2） | 无 | 第一轮独有·成立 | `worker.go:865-870` 不看 `RecoveryNeeded`，`finish` 默认分支（`:1144-1155`）写终态。违反 `docs/guides/AGENT_REVISIONS_CN.md:93` 保留核对责任的要求。重跑输出：`任务=failed ErrorKind=execution Inspect=0 Report=[]` |
| management-06（P2） | 无 | 第一轮独有·成立 | `worker.go:820` 创建的限时 ctx 被 `:847`、`:856`、`:884` 沿用；`types.go:381-384` 没有说明它限制构建。重跑输出：`任务=attention ErrorKind="" Operations=0 Run=0` |
| management-07（P2） | management-r2-03（P2） | 两轮一致 | `session.go:249` 只枚举 `pending`、`blocked` |
| management-08（P3） | management-r2-09（P3） | 两轮一致 | `observation.go:56-61` 没有 `blocked` 分支 |
| 无 | management-r2-02（P2） | 第二轮新增 | 第一轮“已排除”写“执行前仍先经过 `Inspect`”。反证：`Inspect` 返回 `absent` 就放行（`worker.go:895`、`:943`），而内置 native 运行时对中断记录就按约定返回 `absent`（README 第 33 行），`Inspect` 不能替代核对证据；复现测试中效果执行了 2 次 |
| 无 | management-r2-06（P2） | 第二轮新增 | 查重无记录 |
| 无 | management-r2-08（P3） | 第二轮新增 | 查重无记录 |
| 无 | management-r2-10（P3） | 第二轮新增 | 查重无记录 |

新增项已在 `docs/reviews/BUG_HUNT_REPORT.md`、`docs/reviews/GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md`（含 §10）和 `doc/项目纪要-costa.md` 查重，没有找到同一问题或有意推迟的记录。

### 第一轮存疑项的结论

| 第一轮存疑 | 结论 | 依据 |
|---|---|---|
| 1. `ListRuns`/`SummarizeRuns` 可能因并发清理整体失败 | 成立，P3，对应 management-r2-11 | 盲审时按代码路径确认，阶段二补了复现（`TestR2ListRunsFailsWhenTaskPruned`）：列出任务后执行一次 `Prune`，`ListRuns` 返回“资源不存在”。`SummarizeRuns` 直接调用 `ListRuns`（`observation.go:169`），同样失败 |
| 2. 一次存储读取错误会让 outbox 派发器退出 | 仍存疑 | 行为已复现（`TestR2OutboxExitsOnReadBlip`：`Run` 返回“存储瞬时不可用”），但错误已交给调用方，README 与 godoc 都没有写明应自愈还是由宿主重启。需维护者确认契约 |

### 对盲审内容的更正

- 盲审数量中 r2-11 的证据级别是“已确认”，阶段二补测试后升为“已复现”；盲审正文保持原样。

### 阶段二测试文件

- `/private/tmp/claude-501/s/907756126884/scratchpad/r2/management/r2_extra_test.go`（两项存疑的复现）
- `/private/tmp/claude-501/s/907756126884/scratchpad/r2/management/r1_rerun_test.go`（第一轮复现代码原样提取）
- `/private/tmp/claude-501/s/907756126884/scratchpad/r2/management/overlay_phase2.json`

运行：`GOWORK=off go test -overlay=$D/overlay_phase2.json -run '^(TestBug|TestR2)' ./management/ ./management/adapters/`

## 主会话复核

- 重跑 `overlay_phase2.json` 的全部测试（两轮复现代码与存疑项复现），结果与报告一致。
- 核对 `session.go:249`、`:397`，`task.go:272-286`，`worker.go:621-645`、`:873-877`、`:1081-1083`，`query.go:142-148`、`:251-255`，均与报告描述相符。
- 定级不变。计入第一轮存疑转成立的 r2-11 后，本轮新增为 5 条，合计 14 条。
