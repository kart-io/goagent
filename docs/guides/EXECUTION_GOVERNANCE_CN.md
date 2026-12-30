# 根预算、资源治理与运行诊断

[English](EXECUTION_GOVERNANCE.md) | [中文](EXECUTION_GOVERNANCE_CN.md)

## 根预算

`core/budget.Config` 在原请求次数上增加以下可选字段，零值禁用：

| 字段 | 语义 |
|---|---|
| `MaxReservedTokens` | 宿主估计值的累计准入上限，不是实际账单硬上限 |
| `TokenPolicyVersion` | 开启Token限额时必填，标识宿主估计规则 |
| `MaxToolCalls` | Dispatcher实际调用工具体的总次数；回放和准入拒绝不消耗，重试是新执行 |
| `DeadlineUnixMilli` | 根任务的绝对截止时间（Unix毫秒） |

```go
controller, err := budget.NewDurable(budget.Config{
    RootKey: requestID, Version: "task-v1", MaxModelRequests: 20,
    MaxReservedTokens: 100000, TokenPolicyVersion: "host-estimator-v1",
    MaxToolCalls: 30, DeadlineUnixMilli: time.Now().Add(5*time.Minute).UnixMilli(),
}, journal)
if err != nil { return err }
runCtx, cancel := budget.Bind(ctx, controller)
defer cancel()
agent, err := builder.Build(runCtx, builder.Spec{
    Loop:       builder.LoopConfig{MaxIterations: 10},
    Client:     client,
    Dispatcher: dispatcher,
    Model:      builder.ModelConfig{TokenEstimator: hostEstimate},
})
```

`hostEstimate` 的类型为 `builder.TokenEstimator`，参数是只读模型请求及工具列表；必须包含输入、工具定义和最大输出的保守估计。没有默认近似算法；开启Token限额却缺少估计函数、返回零/负数或估计失败时，网络调用前拒绝。每次重试独立预留；已完成操作回放不重新估计。

直接准入可调用 `ReserveEstimated(ctx,key,tokens)`；旧 `Reserve` 在Token限额关闭时保持原行为。无论实际用量较少、取消或崩溃，都不退还预留。`Snapshot.ReservedTokens` 是估计总量，`KnownTokenDelta` 是已知实际Token减去对应预估，仅统计有usage证据的条目；未知用量继续计入UnknownUsageEntries，不能当作零。实际用量超过估计时仍记录真实值，不篡改证据。

根预算在子调用间共享；独立子任务配额和金额定价由宿主基于业务分配，本版不引入价格表或假定模型费率。工具计数以实际经过Dispatcher调用边界为准，嵌套工具边界各自计数，绕过Dispatcher的函数不自动计数。

跨运行的额度（如租户额度）用 `budget.Pool`：以 `NewPool` 或 `NewDurablePool` 创建，在每次运行的 `New`/`NewDurable` 中传 `budget.WithParent(pool)`。运行与池都有余量才准入，超出池限额报 `budget.ErrPoolBudgetExceeded`。`Pool.Freeze(ctx, reason)` 是冻结开关：之后凡有消耗的预留都报 `budget.ErrBudgetFrozen`，已在跑的运行在下一次模型请求或工具调用时停止；`Unfreeze` 恢复准入。池限额是累计额度，从不退还；按日或按月计额时按时间窗口轮换 `PoolConfig.Key`。超过 `MaxAgentCalls` 报 `budget.ErrAgentCallLimit`。`budget.IsBudgetStop` 覆盖这五种预算停止；management 任务记录的 `ErrorKind` 为 `budget_exhausted` 或 `budget_frozen`。

分支限额在同一本根账本内约束多 Agent 运行的某一条分支。`Config.LineageLimits` 是 `budget.LineageLimit` 列表：`Prefix` 是从根开始的 AgentID 路径，与 `usage.Lineage(ctx)` 比对；`MaxModelRequests`、`MaxReservedTokens`、`MaxAgentCalls` 约束该前缀下的全部调用（0 表示不限）。`MaxAgentCalls` 按子树内的 Agent 节点计数，包含前缀节点本身。兄弟分支互不影响，但根限额仍约束所有分支。超过分支限额返回 `budget.ErrLineageBudgetExceeded`，且不入账。分支设置 `MaxReservedTokens` 时，根必须同时设置 `MaxReservedTokens`。工具调用没有分支限额，不带 lineage 的调用不受分支限额约束，`Controller.Remaining` 也不计入分支限额。未设置 `IdentityConfig.AgentID` 的 Agent 在路径中记为 `anonymous`；匹配不到任何调用的前缀不起限制作用。

### 生产建议值

零值仍表示不限，GoAgent 不会替宿主套用这些值。可以从它们起步，再按 `Controller.Attribution` 的数据调整。

| 字段 | 起步值 |
|---|---|
| `Loop.MaxIterations` | 10 |
| `Loop.Timeout` | 5 分钟 |
| `budget.Config.MaxModelRequests` | 50 |
| `budget.Config.MaxToolCalls` | 100 |
| `budget.Config.MaxAgentCalls` | `constants.DefaultMaxAgentCalls` |
| `budget.LineageLimit.MaxModelRequests` | 每个子 Agent 15 |

带工具的 Agent，没有任何上限的回合（`MaxIterations` 与 `Timeout` 为 0，且 ctx 既无截止时间也无设了限额的预算）返回 `errors.KindInvalidConfig`，除非 `Loop.Unbounded` 为 true。回合超时或 ctx 截止时间同样算作上限。本运行或所挂预算池限了模型请求或预留 token，或本运行设了 `DeadlineUnixMilli`，预算才算上限；`MaxToolCalls`（被拒或无效的调用不扣额度）、`MaxAgentCalls` 与 `LineageLimits` 不算。没有工具的 Agent 没有工具循环，不做此检查，请求次数只受 `MaxRequestRecoveries` 与 `InterruptedModelResends` 限制。每个 Agent 单独判定：子 Agent 继承 ctx 的截止时间与预算，不继承父级的 `MaxIterations`。

`Bind` 把根期限传播给整个图、宿主回调函数和子任务。只用 `WithController` 时Builder和Dispatcher仍会为自身执行绑定期限，但任意宿主图节点与外部回调要获得同一期限，应使用Bind。第三方仍须响应context。

持久运行必须配持久Controller，包括纯工具任务；内存预算不能在重启后保留额度。新增Config字段的零值JSON被省略，旧ledger与completed模型intent保持可恢复；启用或改变新限制、估计版本时拒绝旧运行，需新RootKey/版本，不能偷偷修改原账本。

## 主体与权限绑定

授权从 ctx 读取调用者的 `interfaces.Principal` 和 `interfaces.AuthorityScope`，二者只能由 `interfaces.BindAuthority(ctx, principal, scope)` 写入。一个 ctx 上的第一次绑定是根绑定；之后在派生 ctx 上的每次绑定必须相同或更窄，否则返回 `*interfaces.AuthorityBindingError`，并指出越界的字段。“更窄”指：

- `Subject`、`TenantID`、`Environment`、`AgentVersion` 不变；`Roles` 取子集；`DelegationChain` 只在末尾追加。
- 父级 `AllowedTools` 非空时，子级必须非空且不超出父列表；`DeniedTools` 保留父级全部项。
- 父级设置了 `MaxRiskLevel`、`ExpiresAtUnix` 后，子级不能更宽；父级风险等级未知时，子级必须原样相同。
- 父级 `ResourceScopes` 中值非空的键，子级保持原值；父级为空或没有的键，子级可以填写。

放宽的绑定直接报错，不自动取交集，让配置错误暴露出来，而不是悄悄缩小权限。`AuthorityScope.Narrow` 计算出的更窄范围总能通过这项检查。

`execution.Config.Principal` 与 `Config.Authority` 把本次运行的身份交给 Scope；`Scope.Bind` 调用 `BindAuthority`，超出宿主中间件已绑定的范围时返回 `errors.KindPermissionDenied`。`execution.NewGovernedSpec` 要求 `Principal` 有效。它的模型请求和工具授权只接受来自该 Scope `Bind` 的 ctx，因此持有 Dispatcher 的代码无法在 `context.Background()` 上另建根绑定来更换身份；入口处不再单独复核身份，因为 Scope 标记是未导出类型，且 `Bind` 只在绑定成功后才写入它。脱离这套装配单独使用的 `tools.Dispatcher` 识别不了新建的根绑定：宿主须在自己的请求入口完成绑定，不要把未绑定的 ctx 交给调用方。

## 不可信输出与污点

工具从系统外取回的内容（网页、搜索结果、HTTP 响应、邮件）可能夹带写给模型的指令。Dispatcher 按运行记录这类来源，并在据此行动前先要求审批：

- 以下工具的输出视为不可信：`ToolMetadata.UntrustedOutput` 为真；`DispatchConfig.MetadataOverrides` 为它设置了 `UntrustedOutput`；没有覆盖项的 `Remote` 工具；结果带 `Labels["trust"] == "untrusted"`。覆盖项整体替换工具自报的元数据，是把不可信工具改回可信的唯一途径；标签只能增加污点：工具自己标了不可信后，`Around` 或 `PostHook` 替换结果也不会去掉它，Dispatcher 在新结果的副本上补回 `trust` 与 `source`。内置的搜索工具、HTTP API 工具与 `memory_search` 声明了 `UntrustedOutput`；搜索工具与 `memory_search` 同时是 `ReadOnly`，连续检索不会被自己带来的污点或记忆召回的污点拦住。写记忆的三个工具不是 `ReadOnly`。`recall_history` 是 `ReadOnly`，不声明 `UntrustedOutput`：它读回本会话的历史，被召回内容的污点已随日志还原。
- Dispatcher 在这类结果的副本上设置 `trust=untrusted` 与 `tool=<名称>`（不改工具返回的对象），并把 `tool:<名称>` 写入 ctx 中绑定的 `*state.UnifiedState` 的污点集合；结果带 `source` 标签时另加 `source:<值>`。标签随结果写入操作日志，崩溃后回放已完成的调用即恢复污点，工具不再执行。自行用 `durable.Do` 包住的调用同样如此：执行期间产生的污点写进操作记录（`OperationRecord.Taints`），回放、重试与返回已记录的失败时一并恢复。没有该字段的旧记录不还原污点，框架不追溯；需要时由宿主在升级前跑完未完成的运行。
- 污点集合非空时，调用非 `ReadOnly` 工具都会单独发起一次审批，与 `Authorization` 的裁决无关：Allow 不能取消它，Deny 照常中止。这次审批不带 Grant，此前的“本会话允许”覆盖不到它；污点前后的调用也不会合并为同一次审批。没有 Approver 时调用被拒绝并退回模型。替代调用的目标同样检查。
- 不可信上下文进入请求时，Builder 同样给运行打污点：检索证据非空时加 `source:retrieval`，长期记忆召回正文非空时加 `source:memory`，调用后钩子给工具结果追加 `AdditionalContext` 时加 `source:tool-context`（附加段并入该调用的 tool 消息，`return_direct` 的答案不含它）。检索和记忆从记录重放已完成轮次时也一样，召回的记忆条目此后被删除也照打；结果为空不加。宿主信任的来源列在 `Context.TrustedSources` 中，不打污点。
- `AuthRequest.TaintedBy` 在 Layer 1 与 Layer 2 都把污点集合交给授权提供方，宿主要更严的规则（例如直接拒绝）在那里判断。
- 污点随 `UnifiedState` 存在，不在两次运行之间清空（不可信内容仍留在会话历史里）。它随 `Context.SessionState` 持久化，只配会话日志时也会持久化：`turn/start` 与消息事件带污点集合，Builder 使用历史前先并入状态，因此同一日志上的新 Agent 实例一开始就带污点。清除污点要开新会话并换新实例，或回退到打污点之前并换新实例继续。未开启 `Context.SessionState` 时，仍在运行的旧实例保留内存中的污点，并会写进之后的事件；开启时状态随日志回退，旧实例上的污点也一并清掉。从日志还原的污点不按当前 `Context.TrustedSources` 过滤；记录污点之前写下的会话不带污点。每个 Agent 实例在生命周期内绑定单个会话（切换会话会直接返回 `errors.KindConflict`），因此每个会话必须使用各自的 Agent 实例，不会跨会话共享状态或污点。
- Builder 每次执行用 `state.WithUnifiedState` 绑定自己的状态。嵌套 Agent 开始时继承外层 Agent 的污点，返回时（含失败）把自己的污点交回。在 `workflow.Graph` 与 `workflow.DurableGraph`（含全部 `multiagent` 拓扑）中，污点作为运行级上下文跨节点传递并随持久检查点（`GraphSnapshot.Taint`）与并行分支检查点落盘，审批暂停、中断恢复与迁移均保留污点；并行兄弟分支从同一只读基线出发、运行期互不串染，汇合时再合并（落定失败分支保守并入，被取消分支忽略）。图失败或暂停时同样把累计污点交回外层，等待人工的分支也计入；外层容忍子图失败后继续写入时仍须审批。图节点直接调用 `Dispatcher` 同样读写运行级污点。脱离图与 Builder 单独使用 Dispatcher 且未绑定 `UnifiedState` 时不跟踪污点；裸 `Spec.Tools` 不经 Dispatcher，需要污点治理时使用 `Spec.Dispatcher` 或 `Dispatcher.Tools()`。

## 结构写回门禁

写状态对象（工单、发票、工资记录）的工具，要靠宿主保证写入不越出调用者租户、格式正确、引用的对象存在、内容来自已验收结果而不是模型文本。`DispatchConfig.Writeback` 按工具声明这些规则，由 Dispatcher 在工具执行前裁决；声明方式见 [tools](../../tools/README_CN.md#写回门禁)。

- 作用域：绑定的权限范围设置了 `ResourceScopes[ScopeKey]` 时，`ScopePath` 处的值必须与之相等，写回门禁沿用上文的权限绑定。
- 已验收内容：`AcceptedPaths` 的字段必须由输入绑定从带 `Provenance.ReceiptRef` 的 Cell 注入；`ReceiptRef` 由宿主在验收通过后设置，或由门禁写在它写入的 Cell 上。模型自行给出的值会被拒绝。
- 被阻断的调用以列出违规项的 `Rejected` 结果交还模型，模型可以修正重试；反复被拒由 `LoopExhaustedError` 或 `PreStep` 停止信号收尾。宿主要在首次阻断时中止，在 `OnResult` 中处理。
- 门禁只在同一 Dispatcher 内串行化同幂等键或同目标的调用。多个进程写同一对象时，需要工具自身幂等，或经 harness `effects` 队列；回执中的幂等键摘要可供这些层共用。
- 撤销句柄由工具返回，因为只有工具知道如何撤销外部副作用。工具没有返回时写入照常记录，裁决为 `applied_with_warnings`，而不是报失败引发重试。

## Dispatcher 的两阶段准入

- `MaxConcurrency`（默认4）只约束实际执行，不再被审批等待占用。
- `MaxAdmissionConcurrency`（默认0，不限）独立约束校验及Pipeline准入；需控制大量待审批请求的宿主应显式配置。
- `MaxQueued`（默认0，不限）限制两阶段共用的阻塞等待人数；立即取得空槽不占排队名额。超限返回可 `errors.Is` 匹配的 `tools.ErrDispatcherBusy`。
- 两段排队仅受宿主/根预算ctx约束。校验、授权、日志和执行累计消耗单次Timeout；Pipeline准入与等待执行槽暂停计时。取得槽位后再次检查取消，避免迟到执行。
- 回放、准入拒绝不需要执行槽；取消或排队失败不新建pending操作。第三方不响应context不能靠超时强行停止。

审批不再占执行槽是有意的语义修复。若宿主依赖旧MaxConcurrency同时限制待审批人数，应新增MaxAdmissionConcurrency；它们不保证公平调度。

## 异步观测与授权回收

`observe.NewAsyncObserver(sink,capacity,workers)` 返回实现Observer的适配器。队列有界、入队不等待sink、worker数固定；workers>1时sink须支持并发。`Dropped()`统计队列溢出、关闭后提交及取消关闭时丢弃的排队事件；sink panic被隔离。

宿主须调用 `Close(ctx)`：正常关闭先停止接收再排空；ctx取消时取消sink context并返回，之后可再次Close等待。忽略context的sink仍占原worker，框架不额外创建替代goroutine，也不能强杀它。异步事件保留上下文值并脱离原调用取消，不作为持久审计或计量证据。

`Pipeline.GrantTTL` 设置新会话授权自批准起的有效期，<=0保持不过期。过期授权即使尚未清理也不再生效；`Grants`过滤过期项；宿主定期调用 `PruneGrants(ctx)` 回收过期授权和空会话，返回删除的授权条数。`RevokeGrants(ctx, sessionID)`显式撤销；清理不修改在途审批。

授权按 `HookSpec.Name` 记录，钩子改名会使其授权失效。设置 `Pipeline.GrantStore` 后，会话授权以 `goagent-grants-v2` 格式按会话落盘（平滑兼容读取旧版 `v1`），连同单调递增的撤销代际（`revoke_gen`）、主体、Grant 摘要与过期时间；命中校验以 `GrantStore` 为准，另一实例撤销后立即失效，且 `addGrants` 在存储锁内比对撤销代际，防止与 `RevokeGrants` 并发的审批复活授权。`RevokeGrants` 按委派链前缀匹配：撤销父主体会级联清除其子委派链授权，而撤销子链不影响父链与兄弟链。没有主体或 Grant 无法编码为非空 JSON 的授权只留在内存，配置 `GrantStore` 时仍核对 `revoke_gen`：任一实例对同一租户会话做过撤销（不论范围），它们即失效并重新询问；`PruneGrants(ctx)` 只回收内存。运行带持久日志时，每次调用的审批答复连同 `PolicyID`/`PolicyVersion` 记为 `approval/<CallID>/<意图哈希前缀>`：恢复时回放答复，不再询问；参数、绑定单元、提出 Ask 的钩子或主体任一变化都会重新询问。Approver 可调用 `durable.Await[T]` 暂停运行，此时 `ApprovalTimeout` 不起作用。无人可答与审批超时不入日志，恢复后重新询问；回放的"允许本会话"只放行本次调用，不登记授权。`GrantStore` 读写失败或记录无法解析时调用失败；`RevokeGrants` 直接覆盖记录，可清除损坏的记录。PreHook 与 Guard 在恢复时会重跑，须保持幂等。

## 持久运行的只读报告

`Runner.Diagnose(ctx,runID,refs...)` 与 `DurableGraph.Diagnose` 返回 `durable.DiagnosticReport`，可直接JSON编码。报告包含位置、状态、障碍与建议动作，不包含业务状态、工具结果、审批键或原始存储错误。显式 `OperationRef{ParentKey,ID}` 可加入已知操作；不自动遍历未知子任务。

| 报告状态 | 可以得出的结论 |
|---|---|
| `not_found` | 未找到该运行或引用，应核对标识 |
| `completed` | 已保存的续跑位置为完成 |
| `approval_waiting` | 检查点等待宿主审核与批准 |
| `outcome_unknown` | 未完成；可能运行中、崩溃或执行失败，不能直接安全重跑 |
| `migratable` | 仅图报告：版本或计划不符，但已登记的迁移策略可在下次 `Run` 时迁移，建议动作 `resume_to_migrate_checkpoint` |
| `blocked` | 版本、拓扑或检查点结构不匹配 |

`blocked` 的建议动作按障碍给出、去重并保持障碍顺序：`version_mismatch` 与 `plan_mismatch` 对应 `restore_matching_plan_or_migrate_checkpoint`，`invalid_checkpoint` 对应 `restore_valid_checkpoint`。操作的 `FailureKind` 取 `execution`、`canceled`、`deadline`、`not_resumable`、`effect_unknown` 之一，其余记为 `unknown`。

仅显式操作记录提供pending/failed证据：pending表示结果未知，failed也须核对外部效果与重试策略。建议动作不是执行授权，诊断不修改状态、不批准、不调用节点/路由/协调器、不取执行锁。跨多条Load不是一致性事务，实际恢复前须协调在途执行。图报告不调用宿主状态反序列化函数，也不验证业务状态类型兼容性。

版本迁移必须由宿主明确执行；诊断本身不迁移或修复存储数据。

## 升级兼容核对

持久图可声明StateVersion/Components，导出Manifest并对指定运行调用CheckCompatibility。该检查复用只读Diagnose，不执行、加锁、写入或迁移任务；Compatible不证明效果可安全重跑。见[版本清单与排空流程](EXECUTION_ACCEPTANCE_CN.md#恢复清单和升级前检查)。
