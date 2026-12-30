# 统一 Agent 运行管理

`github.com/kart-io/goagent/management` 是可嵌入宿主的管理服务，统一 Agent 注册与配置发布、Session 与 Fork、Task 接纳/取消/恢复、Approval 决定及运行观测。使用单个活动 worker 持续处理已持久接纳的命令；执行复用现有 Builder、Graph、durable、budget 和 execution.Scope。

| 包 | 职责 |
| --- | --- |
| `management` | 实体、Store/Runtime/Factory 合约、管理服务、Worker、Outbox、只读运行查询 |
| `management/adapters` | 原生 Agent、Graph 与不可变归档的执行适配 |
| `management/protocol` | A2A/MCP 公共任务身份、回复与状态观测 |
| `management/a2a` | 官方 A2A JSON-RPC/SSE、能力发现、取消与恢复 |
| `management/mcpserver` | Agent 工具、长任务、MCP 人工输入与审批续接 |
| `management/httpapi` | 可挂载的标准库 HTTP Handler 与 [OpenAPI](httpapi/openapi.yaml) |

宿主向 `management.New(Config)` 注入管理 Store、Session Store、HistoryReader、Authorizer 和固定版本 Factory；显式启动 `NewWorker(service).Run(ctx)`，通过 `httpapi.New` 生成 Handler。构造器不建表、不监听端口，也不自动启动后台工作。宿主负责认证、数据库迁移、资源关闭和确认旧进程停止后的 owner 回收。

存储由三个端口注入：`Store`（实体）、`HistoryReader`（业务历史）和 `ReconciliationStore`（核对记录，`Config.Reconciliations` 只需要其中的读接口）。端口的通用规则在本包：`FormatCursor` / `ParseCursor` 是分页游标的格式，`HistoryVisible` / `FilterHistory` 是业务历史的可见规则和分页形状，`NormalizeReconciliation` / `SameReconciliation` 是核对记录的存储形式和幂等判等。`memstore` 提供进程内实现，`SessionHistory` 在任意 `session.Store` 上实现 `HistoryReader`；自己实现端口时用 `management/storetest` 的三组一致性测试验证。

PostgreSQL 参考实现、真实数据库集成测试、退款业务案例位于 [contrib/management](https://github.com/kart-io/goagent-contrib/tree/master/management)。可选 Harness 适配保持独立；核心管理包不依赖 pgx、contrib 或 Harness。

## 请求与执行合约

- 创建和命令使用 Idempotency-Key，记录按租户与 Subject 隔离：同一 Subject 内容相同复用原响应，内容不同拒绝；其他 Subject 用相同的键各自执行。修订更新采用 expected_revision。
- 业务配置版本为不可变记录。发布影响新 Session，已有 Session 和 Fork 继续绑定原版本；这不属于软件旧接口兼容。
- Agent 停用后拒绝新 Session（包括 Fork）和新 Task；重新启用后可重试先前被拒绝的请求。
- 任务取消在生产者实际退出后确认。未知外部效果保持 attention，须提供可信核对证据，不能直接重新执行：attention 任务的审批决定与带 `WaitID` 的续跑返回 `ErrManagementConflict`，此前已受理、尚未执行的转为 `conflict`。
- 每条终态路径（直接取消、认领时取消、取消 Attention、worker 收尾、构建阻塞时取消）都在同一事务内释放会话、作废待决审批，并写恰好一条 `task.<state>` 投递（payload `{"task_id","state"}`）。
- Attention 任务没有已接纳的恢复命令时可直接取消：转为 `canceled`，保留原 `ErrorKind` 与未决 `Operations`（不替宿主定案），审计记录取消人。已有恢复命令时仍由该命令先核对；该命令因权限不足、Agent 停用或缺少实现而阻塞（`permission_denied`、`agent_disabled`、`implementation_missing`）时不再等它，直接取消；崩溃后待恢复、尚未进入 attention 的任务同样如此。
- 没有 `Operations` 的 attention 可用 `OperationRefs` 为空的核对记录续跑，表示宿主已处理停下的原因（见下节）。模型请求中断，以及 `mcp/remote` 工具内层的远程调用（`mcp/call/<序号>/<轮次>/<工具名>`，只执行一次）中断，续跑不会重复执行，而是再次停在 attention，这两种只能取消。
- 被取消的轮次在会话日志中被下一轮整轮遮蔽，后续任务的模型看不到它。

## 原生运行时的核对

`adapters.NativeFactory` 声明 `Capabilities.Reconcile`。工具调用经 Dispatcher 写入操作日志，崩溃或结果未知（工具返回 wrap 了 `durable.ErrEffectUnknown` 的错误）后：

- `Inspect` 对本轮中断的工具记录一律返回 `absent`，只统计本任务所在轮次；续跑中的 `durable.Do` 按工具策略处理。默认策略（`MaxAttempts` 3、`RetryInterrupted`）的工具自动重跑；声明 `{MaxAttempts: 1}` 的工具先调用 `tools.ReconcilableTool.Reconcile`，查到结果即定案，查不到才进入 attention，`Task.Operations` 只列出这些调用（`tool/` 前缀，带 `ParentKey`）。
- 宿主核对后以 `ResumeTask{ReconciliationRef}` 续跑。`Reconcile` 要求 `OperationRefs` 恰好覆盖本轮未决的工具调用，否则返回 `ErrManagementConflict`；通过后返回 `absent`，worker 带着结论调用 `Run`。`OperationRefs` 须与 `Task.Operations` 一致；两者都为空时不核对任何调用，只让任务继续，仍未决的写工具不会重跑，而是列入 `Task.Operations` 再次停在 attention，等宿主核对。结论对整组统一适用：`applied` 取工具 `Reconcile` 的成功结果，取不到时工具结果为 `operation was verified as applied; output unavailable`；`not_applied` 记为业务拒绝 `operation was not applied; call again if still needed`，不调用工具 `Reconcile`、不重跑。未列入的调用照常按策略执行。需要逐个给结论时，宿主应让写工具串行，使未决调用最多一项。
- 子智能体（RunnableTool、Supervisor 成员）内层工具未决时，外层调用记录保持 pending、不消耗尝试次数；续跑时无论外层是否 `Resumable` 都重新进入，只回放内层已完成的步骤，核对结论直接作用于内层记录。
- 运行报错的任务转为 `failed`：`ErrorKind` 为 `execution`；错误链含 `durable.ErrOperationIntentChanged`（版本、插件或宿主工具定义在本轮开始后变了，已完成的操作无法按原意图回放）时为 `intent_changed`，重试同一任务不会成功，只能重新提交。两种情况的原因都经 `Config.Report("run", err)` 交给宿主，任务记录只留 `ErrorKind`。
- 运行开始前（取会话锁、读结果信封、`Inspect`）遇到暂时故障时不改变任务结果：命令转为 `blocked`（`ErrorKind` 为 `storage_unavailable`），按 `BuildRetryDelay` 重试，同一段持续故障经 `Config.Report("start", err)` 上报一次。权限错误、内容损坏等重试不会好转的错误，以及此前执行尚未核对时的普通构建错误，让任务停在 attention（`ErrorKind` 为 `outcome_unreadable`、`inspection_failed` 或 `start_failed`），原因同样经 `start` 上报；宿主排除原因后以核对记录续跑，`Operations` 为空时用空列表。续跑又停在已决定但尚未采纳的审批点时，该审批回到 `pending`，须重新决定。从未执行过的任务遇到确定性取锁错误或普通构建错误仍转为 `failed`。已请求取消的任务不再重试，依赖仍不可用时停在 attention，再次取消即可结束。
- `Task.Operations` 是历史记录：核对成功、任务之后成功或被取消都不清空，表示最近一次执行后进入 attention 时的未决操作，那次没有可核对的操作时为空；运行开始前就停在 attention 的，保留原列表。
- 审批等待的 `Wait.Info` 默认只带 `intent_hash`、`tool`、`reason` 与策略标识，不含工具调用参数；配置 `NativeFactory.RedactApprovalArgs` 后，才把该函数返回的脱敏结果写入 `arguments`，供审批人判断。
- 审批必须经 DecideApproval；决定和续跑命令原子持久化，普通 ResumeTask 不能绕过审批。
- 审批决定没有被运行时采纳（校验拒绝，图的 `ResumeHandler` 或 `WithBeforeApprove` 拒绝）时，续跑命令为 `conflict`/`validation_rejected`，任务仍为 `waiting_approval`，等待点带 `Rejected` 与 `Reason`；审批记录回到 `pending` 并记一条 `reopen` 审计，须重新决定。审批记录暂时读不到不算拒绝：命令转为 `blocked`（`storage_unavailable`）自动重试，原决定继续有效。
- 输入续跑命令记下提交时等待点的纪元（`Command.WaitEpoch`）。回答被接受后运行再次停在同一等待点（ID 相同）时换新纪元，针对上一轮等待、尚未处理的输入命令判为 `conflict`，不会被新一轮等待消费；回答被校验拒绝时仍是同一轮，纪元不变。
- JSON 使用 codec/json，精确保留数字并拒绝重复键；HTTP DTO 使用 Strict 规则，拒绝未知字段、非法 UTF-8 和不匹配大小写的字段名。
- 查询只读取已存在的日志/用量证据，未知消耗保留未知；运行汇总不把查询页大小当作总量限制。

## 删除会话

`Service.DeleteSession(ctx, actor, id)` 删除一个 Session、它的会话日志和会话命令，授权动作为 `session.delete`。删哪些会话由宿主决定，`Prune` 不删会话。以下情况返回 `ErrManagementConflict`：会话还有任务记录（已结束的任务由 `Prune` 在 `TaskRetention` 之后回收）、有待处理命令、或有尚未就绪的分叉（停在 `attention` 的分叉重置后仍要读来源日志，先重置到就绪或删除它）；`Config.Sessions` 未实现 `session.Deleter` 时返回 `ErrManagementUnsupported`。

删除分三步：先把会话标为 `deleting`（此后不再接收任务与分叉），再删日志，最后删管理记录。中途失败时会话停在 `deleting`，再次调用即完成。任务的持久快照按执行键存放，不在本接口范围内。

## 会话准备与重置

新建会话与分叉由 Worker 执行持久命令完成准备（`preparing` → `ready`）。只有日志内容决定的失败才让会话进入 `attention`：根会话日志头不属于本会话、分叉源前缀或已有目标日志的哈希与受理时不一致、源会话或其日志不存在、日志结构无效。源会话正在执行任务、会话锁被占和存储读写失败都是暂时状态，命令保持 `pending`，按 `BuildRetryDelay` 不限次重试。等待源会话或会话锁时 `ErrorKind` 为 `session_busy`，不上报；存储读写失败时为 `application_retry`，经 `Config.Report`（kind `session_apply`）上报，同一命令从别的状态转入 `application_retry` 时上报一次，其后连续的存储失败不再重复上报。

宿主排除原因后调用 `Service.ResetSession(ctx, actor, id)`，授权动作为 `session.reset`：会话回到 `preparing`，它停在 `attention` 的会话命令重新入队并记一条 `reset` 审计。会话不在 `attention` 或没有可重新入队的会话命令时返回 `ErrManagementConflict`。原因未排除时重置，命令重跑后会话再次进入 `attention`。

## 限额配置

限额属于宿主策略，`Config.Limits` 的每个字段按类别独立解释，不再有“全零才套默认”：

- 限额类：`MaxPageSize`、`MaxPending`（按租户分页计数，到上限即停）、`ActorPending`（同一 Actor 的未完成任务数，超出时提交返回 `ErrManagementActorBusy`）、`MaxInputBytes`、`MaxOutputBytes`、`IdempotencyRetention`、`TaskRetention`、`AuditRetention`、`DeliveryMaxAttempts`，0 表示不限制或永不清理。保留期在写入时算出 `ExpiresAt`，改配置只影响新行。`PageSize` 为 0 时取 `constants.DefaultManagementPageSize`（50），`DeliveryTimeout` 为 0 时只受 ctx 约束。
- 槽位分配：`KindWorkers`（`RunnerKind` → 槽数）在 `Workers` 之外为某类任务另留专用槽，该类任务先占专用槽，占满后再占共享槽；别的任务会提交并等待的那类任务（例如工具内部提交的子任务）应配专用槽，否则共享槽被等待方占满时双方都不前进。`ActorWorkers` 限制同一 Actor（租户 + Subject）同时占用的共享槽数，超出的任务留在队列，专用槽不计入；二者为 0 或 nil 表示不启用，负数报错。
- 必需值：`Workers`、`PollInterval`、`OutboxPollInterval`、`PersistTimeout`、`DeliveryBackoffMax`、`BuildRetryDelay`，0 取同名 `Default*` 常量，负数报错。`PersistTimeout` 约束脱离取消的写入、`Inspect` 和会话锁等待，不约束 `Factory.Build`；执行结果在该时限内重试暂时性写失败，仍未写入时原因经 `Config.Report("outcome", err)` 上报，任务照常以真实结果结束，`ResultRef` 为空；权限错误等重试不会好转的写失败让任务停在 attention（`outcome_unconfirmed`）。
- 任务预算：`Config.DefaultTaskBudget` 与 `SubmitTaskRequest.Budget`（`MaxModelRequests`、`MaxToolCalls`、`MaxAgentCalls`、`Timeout`），0 表示不限，计入幂等哈希并随 Task 以 `management/v2` 持久化；`management/v1` 任务解码时把 `MaxAgentCalls` 补成 1000。远程调用方无法自带预算（httpapi、a2a、mcpserver 都丢弃客户端提交的预算），所以 `DefaultTaskBudget` 为零值时这三个入口构造报错；确需远程任务不限时设置 `Config.UnlimitedRemoteTaskBudget`。自建远程入口应在构造时调用 `Service.ValidateRemoteTaskBudget()`。
- 入站请求大小（`httpapi`、`a2a`、`mcpserver` 的 `MaxInputBytes`）是防滥用上限：0 取 `constants.DefaultManagementMaxRequestBytes`（1 MiB），`UnlimitedRequestBytes` 显式取消。

`DefaultLimits()` 返回旧版本在 `Limits` 全零时套用的取值，需要保持旧行为时显式传入。

## 已知限制

- 单 worker 槽：同一 Store 只允许一个活动 Worker，`Limits.Workers` 只是该进程内的并发数，不是多实例分片；没有心跳超时自动接管，回收须由 `Config.ConfirmWorkerStopped` 确认旧进程停止后调用 `RecoverWorkerSlot`（步骤见[主备接管](#主备接管)）。Outbox 投递器同样占单槽：槽位经 `RecoverOutboxSlot` 回收并交给其他投递器后，原投递器不再认领新投递并返回 `ErrManagementOwner`；已开始的投递照常保存结果。
- 全局 advisory lock：contrib 的 PostgreSQL Store 在每个管理写事务和迁移中取同一把 `pg_advisory_xact_lock`，所有管理写入串行。多实例部署的分片与锁粒度另行设计，本版本不处理。
- 持久（journal）模式下 Builder 的 `errorFeedback` 被禁用：工具返回 Go 错误或超时会让任务失败，而不是把错误交给模型。工具的业务失败应作为工具结果返回（如 `tools.Rejected`）。
- 投递重试按 `DeliveryBackoffMax` 封顶退避；`DeliveryMaxAttempts` 为 0（默认）时不限次数，接收端持续失败的投递会一直重投并阻止对应任务回收。设了上限时，投递尝试次数（含结果未能保存的尝试）到上限后转入终态 `dead`，经 `Config.Report`（kind `outbox_dead`）上报，不再重投，也不再阻止任务回收；没有重新入队接口。`Prune` 回收任务时连同它的 `done`、`dead` 投递记录一起删除。结果保存失败经 `Config.Report`（kind `outbox_save`）上报后按退避整轮重试，接收端 panic 计为一次失败。读取投递记录失败经 `Config.Report`（kind `outbox_poll`）上报后按退避重试，投递器不退出；只有租约归属丢失（`ErrManagementOwner`）才返回错误。

领域错误定义在本包中（`management.ErrManagement*`），底层错误分类由 `github.com/kart-io/goagent/errors` 的 `Kind*` 承载。迁移说明和完整对应关系见 [核心迁移指南](../docs/guides/MANAGEMENT_MIGRATION_CN.md)。

## 本地验证

在 GoAgent 根目录运行：

```bash
env -u GOROOT GOTOOLCHAIN=go1.27.4 GOWORK=off go test -race ./management/...
env -u GOROOT GOTOOLCHAIN=go1.27.4 GOWORK=off go build ./...
```

核心单测不需要数据库。持久恢复、进程故障和 HTTP 退款案例继续在 contrib 使用专用 Postgres 验证，不能用内存单测或数据库 SKIP 代替。

`make test-management` 执行默认离线回归；`make coverage` 额外要求 management ≥75%、adapters ≥75%、httpapi ≥80%，三个包分别检查，不能用其他包的覆盖率抵消。

## 纯聊天与恢复边界

`adapters.NativeFactory` 支持只有 `llm.Client` 的纯聊天 Builder，无需添加占位工具。适配器绑定的会话日志记录完整轮次，重建后可按原执行键回放，Fork 继续绑定原配置版本。循环钩子和 Handle 仍要求原生工具循环。

单个活动 Worker 可按 `Limits.Workers` 并发执行不同会话；这不提供多实例分片或心跳超时自动接管。异常退出后，宿主必须通过 `ConfirmWorkerStopped` 确认旧进程停止，再执行带 owner、generation 和原因的回收。`Shutdown` 超时不代表旧生产者已退出。

### 主备接管

同一 Store 可以部署多个进程，但只有占到槽位的 Worker 在执行；其余进程的 `Worker.Run` 返回 `ErrManagementOwner`，由宿主决定何时重试。主机正常退出会释放槽位，备机直接启动即可；主机崩溃后槽位不会自动释放，由宿主按以下步骤接管：

1. 用自己的机制（进程管理器、Kubernetes 或租约）确认主机已停止，并在 `Config.ConfirmWorkerStopped` 中落实这项检查，未确认时返回错误。
2. 读取当前属主，再回收并启动备机 Worker：

```go
doc, err := store.Get(ctx, "workers", "__system", "default")
if err != nil {
	return err
}
var owner management.WorkerOwner
if err := json.Unmarshal(doc.Data, &owner); err != nil {
	return err
}
if err := service.RecoverWorkerSlot(ctx, actor, owner.OwnerID, owner.Generation, "主机已确认停止"); err != nil {
	return err // 属主或代次已变化时返回 ErrManagementConflict，重新读取后再判断
}
return management.NewWorker(service).Run(ctx)
```

- `actor` 须有 `worker.recover` 权限；`json` 为 `github.com/kart-io/goagent/codec/json`。Outbox 投递器的槽位 ID 是 `outbox`，用 `RecoverOutboxSlot` 单独回收。
- 被中断的任务由备机按正常恢复流程处理：可安全重跑的继续执行，效果未知的停在 `attention` 等待核对。
- 任务执行期间持有会话执行锁。多机部署时会话 Store 的锁必须跨机有效（如 contrib 的 `durable/pgstore`，锁带租约）；`session.FileStore` 的锁只在本机有效，不能用于跨机主备。主机崩溃后，它持有的租约到期前，备机无法执行同一会话的任务。
- 误把存活的主机判为停止时，会话执行锁阻止同一任务被同时执行，旧 Worker 随后以 `ErrManagementOwner` 退出。这只是兜底，不能代替第 1 步的确认：主机与存储断连而租约过期时，它已发出的外部操作仍可能生效。

启动恢复每批读取200条 running/canceling 任务和 applying 命令，修改状态后继续读取，直到集合排空，不再截断于10000条；全部批次仍在同一事务内，失败或取消时回滚。数据库必须支持事务内读到自身写入和原子 CAS；超大积压的事务时长、锁等待及恢复目标仍由实际容量测试确定。

跨仓实库验收使用 `make compatibility-postgres`，须配置专用测试数据库和允许重启的容器。它要求数据库存储契约、崩溃接管、重启、同步提交、管理审批进程恢复、Fork 崩溃恢复，以及 Harness 跨连接恢复、旧持有者失效和 Inbox 去重具有实际通过事件；缺失或跳过即失败。

新增20组HTTP与4项数据库业务案例的功能映射、红绿修复和执行结果见 扩展案例验收。

DeepSeek与Gemini的真实模型、审批续跑、多轮会话、Fork及实际用量结果见 真实模型验收。

真实模型验收工具的失败退出、请求增量证据和配置前检修复见 可靠性修复。

纯聊天支持、恢复分页、覆盖门禁及跨仓数据库复验见 管理层稳定化验收。

A2A、HTTP 与 MCP 共用任务的装配及互操作约束见 [协议接入指南](../docs/guides/PROTOCOL_ADAPTERS_CN.md)。

不可变配置、提示词、Skills 与程序工件的实际归档和旧版本加载见 [AgentRevision 与会话绑定](../docs/guides/AGENT_REVISIONS_CN.md)。
