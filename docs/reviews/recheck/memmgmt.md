# memmgmt 组复核明细

被审提交：goagent `3ac8cb77`。合计 91 条：已解决 84、有意不改 5、不成立 1、部分解决 1。

“旧复现”指两轮审查的原复现测试注入仓库副本后重跑；仓库自带 `./memory/... ./management/...` 测试全部通过。未写“实测”的条目为读码并核对仓库测试。

| 来源文件 | 编号 | 级别 | 标题 | 判定 | 证据 |
|---|---|---|---|---|---|
| bug-hunt/memory.md | memory-01 | P1 | 连续取代链一次回退后最早记录不恢复 | 已解决 | memory/memory.go Rewound（replacementRewound/nextReplacement）；TestRewoundRestoresThroughChain graph_test.go:224；旧复现 4 子项实测通过 |
| bug-hunt/memory.md | memory-02 | P1 | 失败任务零间隔重试 | 已解决 | memory/job.go:52、:196、:234（1 秒翻倍，上限 5 分钟），memory/worker.go:127 过滤；旧复现 TestR2RetryBurst 实测通过 |
| bug-hunt/memory.md | memory-03 | P2 | 压缩期间 Forget 丢擦除标记 | 已解决 | memory/state_head.go:508-510 按新基础重判并登记；TestErasureDuringCompactionWithinDeadline state_incremental_test.go:509；旧复现实测通过 |
| bug-hunt/memory.md | memory-04 | P2 | Maintain 索引修补失败后登记丢失 | 已解决 | memory/job.go Maintain 先 Reindex 成功再移除登记；TestMaintainKeepsIndexRepairAfterFailure background_repair_test.go:237；旧复现实测通过 |
| bug-hunt/memory.md | memory-05 | P2 | 一个无法嵌入的对象阻塞其后对象 | 已解决 | memory/indexing.go（stopsEmbedding）；TestReindexContinuesPastUnembeddableObject index_test.go:312；旧复现实测通过 |
| bug-hunt/memory.md | memory-06 | P2 | 预算冻结时 Worker 空转 | 已解决 | memory/worker.go processPending 返回 progressed；TestRunWaitsBetweenRoundsWhileFrozen background_repair_test.go:262；旧复现实测通过 |
| bug-hunt/memory.md | 存疑1 | 存疑 | 实体改名后 ID 冲突 | 已解决 | memory/graph.go:254 freshEntityID；旧复现 TestR2S2EntityIDCollision 实测通过（两个独立实体） |
| bug-hunt/memory.md | 存疑2 | 存疑 | RefreshCommunities 未启用时静默返回 nil | 不成立 | 行为未变（community.go:205 返回 nil，实测 err=nil、社区数 0），但 memory/README.md:111 把手动执行限定在 Config.Communities 为真时；与第二轮结论一致 |
| bug-hunt-r2/memory.md | memory-r2-01 | P1 | 一次回退撤销多次取代时不恢复 | 已解决 | 同 memory-01；另有 TestRewoundRestoresPastDeletedReplacement graph_test.go:297（先退中间再退最后） |
| bug-hunt-r2/memory.md | memory-r2-02 | P1 | 空闲命名空间不按 EraseWithin 擦除 | 已解决 | memory/durable_state.go:284-287 提交前登记 queueCompact，job.go:398 到期压缩；TestErasureWithinDeadlineWithoutWrites state_incremental_test.go:615；旧复现实测通过 |
| bug-hunt-r2/memory.md | memory-r2-03 | P2 | 压缩期间遗忘丢标记 | 已解决 | 同 memory-03 |
| bug-hunt-r2/memory.md | memory-r2-04 | P2 | 索引修补登记丢失 | 已解决 | 同 memory-04 |
| bug-hunt-r2/memory.md | memory-r2-05 | P2 | 已退回的记录之后复活 | 已解决 | memory/memory.go Rewound；TestRewoundNeverRevivesEarlierRewoundRecord lifecycle_test.go:408；旧复现实测通过 |
| bug-hunt-r2/memory.md | memory-r2-06 | P2 | Rewound 不登记索引修补 | 有意不改 | docs/design/MEMORY_G2_DERIVATION.md:550（第 14 节）写明由 Reindex 修复，与代码相符；但 memory/README.md:94 说的“失败后可用相同参数重试”补不回向量。实测 TestR2RewoundIndexNotRepaired 仍失败 |
| bug-hunt-r2/memory.md | memory-r2-07 | P2 | 预算冻结空转 | 已解决 | 同 memory-06 |
| bug-hunt-r2/memory.md | memory-r2-08 | P2 | 先 noop 后取代使关系失效 | 已解决 | memory/worker.go:777；TestNoopRelationFollowsMergedRecord commit_test.go:541、TestNoopRelationDroppedWhenRecordInvalidated :562；旧复现实测通过 |
| bug-hunt-r2/memory.md | memory-r2-09 | P3 | chatJSON 修正时残留首次字段 | 已解决 | memory chatJSON 修正前恢复初值；TestChatJSONRepairDiscardsPartialReply memory_test.go:734；旧复现实测通过 |
| bug-hunt-r2/memory.md | memory-r2-10 | P3 | 改名后原名新实体并入旧实体 | 已解决 | 同第一轮存疑1；memory/graph.go:223、:254 |
| bug-hunt-r2/memory.md | 存疑D1 | 存疑 | 失败任务重试无退避 | 已解决 | 同 memory-02。docs/design/P2_P3_FIX.md“维持现状”一节仍列此项，属文档过时 |
| bug-hunt-r2/memory.md | 存疑D2 | 存疑 | 补录旧会话时被取代关系立即删除 | 已解决 | memory/graph.go:81、:486、:511，memory/memory.go:1032 改用 InvalidatedAt；TestPruneKeepsSupersededEdgeFromProcessingTime graph_test.go:671。修复带来升级问题，见新发现 |
| bug-hunt-r2/memory.md | 存疑D3 | 存疑 | 提交后、登记前崩溃缺向量 | 有意不改 | 同 memory-r2-06，第 14 节声明由 Reindex 修复 |
| bug-hunt/memory-sub.md | memory-sub-01 | P2 | 任务被丢弃时 Ingest 空转 | 已解决 | memeval/system.go:199-243；TestMemoryIngestFailsWhenJobIsDropped ingest_test.go:47；旧复现实测通过 |
| bug-hunt/memory-sub.md | memory-sub-02 | P2 | RunIndex 放过违约实现 | 已解决 | memorytest/index.go:96、:131、:147、:215、:224、:244、:258；5 种变异实测全部被抓到 |
| bug-hunt/memory-sub.md | memory-sub-03 | P2 | 重复会话 ID 使后一会话不抽取 | 已解决 | memeval/system.go:180；TestMemoryIngestHandlesRepeatedSessionID ingest_test.go:109 |
| bug-hunt/memory-sub.md | memory-sub-04 | P2 | 同名方案、跨 Case 同名题合并统计 | 已解决 | memeval/run.go:63-69、score.go:106、:210；TestRunnerRejectsDuplicateSystemNames report_test.go:88、TestSummarizeSeparatesCasesWithSameQuestionID :76 |
| bug-hunt/memory-sub.md | memory-sub-05 | P3 | LOCOMO 多证据只取第一个 | 已解决 | memeval/dataset.go:109、:166-176；TestLoadLoCoMoEvidenceFormats report_test.go:14 |
| bug-hunt/memory-sub.md | memory-sub-06 | P3 | Sample 保底名额又得余数名额 | 已解决 | memeval/dataset.go:235-237；TestSampleGuaranteedQuotaTakesNoRemainder report_test.go:35 |
| bug-hunt/memory-sub.md | memory-sub-07 | P3 | 取消时丢掉已收集的错误 | 已解决 | memeval/run.go:114；TestRunnerKeepsCaseErrorsWhenCanceled report_test.go:106 |
| bug-hunt/memory-sub.md | memory-sub-08 | P3 | 各轮题数不等时召回权重不对 | 已解决 | memeval/score.go:182-184；TestSummarizeEvidenceRecallPerQuestion report_test.go:52 |
| bug-hunt/memory-sub.md | memory-sub-09 | P3 | testPurgeInflight 泄漏写协程 | 部分解决 | 泄漏已修（memorytest.go t.Cleanup 取消并等待）。同条所列“清空后后端一直返回 KindConflict 时挂起”未修：循环条件 len(after)<5 永不满足，实测挂到 go test 超时 |
| bug-hunt/memory-sub.md | 存疑1 | 存疑 | 提问日期之后的会话两方案口径不同 | 有意不改 | memeval/system.go:99 写明；P2_P3_FIX.md 列为“只补文档”，与代码相符 |
| bug-hunt-r2/memory-sub.md | memory-sub-r2-01 | P2 | 任务未登记或停在待处理时 Ingest 空转 | 已解决 | 同 memory-sub-01；TestMemoryIngestFailsWhenBudgetIsExhausted ingest_test.go:58 |
| bug-hunt-r2/memory-sub.md | memory-sub-r2-02 | P2 | 重复会话 ID | 已解决 | 同 memory-sub-03 |
| bug-hunt-r2/memory-sub.md | memory-sub-r2-03 | P2 | 反思失败一次作废整个 Case | 已解决 | memeval/system.go:229-241；TestMemoryIngestRetriesMaintenance ingest_test.go:76；旧复现实测通过 |
| bug-hunt-r2/memory-sub.md | memory-sub-r2-04 | P2 | RunIndex 放过 5 种违约实现 | 已解决 | 同 memory-sub-02 |
| bug-hunt-r2/memory-sub.md | memory-sub-r2-05 | P3 | Sample 保底名额 | 已解决 | 同 memory-sub-06 |
| bug-hunt-r2/memory-sub.md | memory-sub-r2-06 | P3 | 召回率未按题平均 | 已解决 | 同 memory-sub-08 |
| bug-hunt-r2/memory-sub.md | memory-sub-r2-07 | P3 | 无证据题显示 0.0% | 已解决 | memeval/score.go:93、:265-268；TestReportMarksMissingEvidenceRecall report_test.go:66 |
| bug-hunt-r2/memory-sub.md | memory-sub-r2-08 | P3 | 取消时丢错误 | 已解决 | 同 memory-sub-07 |
| bug-hunt-r2/memory-sub.md | memory-sub-r2-09 | P3 | Recent 空尾算作证据 | 已解决 | memeval/system.go:85-88；TestRecentSkipsBlankTail ingest_test.go:119 |
| bug-hunt-r2/memory-sub.md | memory-sub-r2-10 | P3 | 清空用例提前失败后写协程不停 | 已解决 | memorytest.go testPurgeInflight 的 t.Cleanup；旧复现实测剩余写协程为 0，此条不含 KindConflict 挂起 |
| bug-hunt-r2/memory-sub.md | 存疑1 | 存疑 | LOCOMO 证据含多个引用 | 已解决 | 同 memory-sub-05 |
| bug-hunt-r2/memory-sub.md | 存疑2 | 存疑 | Memory 召回提问日期之后的会话 | 有意不改 | 同第一轮存疑1 |
| bug-hunt-r2/memory-sub.md | 存疑3 | 存疑 | 清空与写入不保证重叠 | 已解决 | memorytest.go 的 <-wrote 保证写入已开始才清空 |
| bug-hunt/management.md | management-01 | P1 | 分叉重试卡住 Worker 主循环 | 已解决 | management/session.go:406、:409-418；TestForkRetryDoesNotStallWorker session_fork_lock_test.go:16、TestForkLockWaitIsBounded；旧复现实测通过 |
| bug-hunt/management.md | management-02 | P2 | 审批记录读失败后任务无法继续 | 已解决 | management/worker.go:971-977、:1204 reopenApproval；adapters/approval_retry_test.go:121；旧复现加长等待后实测 succeeded、工具执行 1 次 |
| bug-hunt/management.md | management-03 | P2 | 恢复命令 blocked 时取消不能完成 | 已解决 | management/task.go:87-154；TestCancelAttentionBehindForbiddenResume worker_recovery_test.go:355 |
| bug-hunt/management.md | management-04 | P2 | 未执行任务读日志失败进 attention | 已解决 | management/worker.go execute（unready）；TestTransientStartFailureRetriesTask worker_recovery_test.go:104；旧复现实测通过 |
| bug-hunt/management.md | management-05 | P2 | 重启恢复构建报错写成 failed | 已解决 | management/worker.go:904-907；TestBuildErrorDoesNotFailUnverifiedExecution worker_recovery_test.go:195（现停在 attention） |
| bug-hunt/management.md | management-06 | P2 | 构建受 5 秒持久化时限限制 | 已解决 | management/worker.go:963-978；TestBuildIsNotBoundedByPersistTimeout worker_recovery_test.go:226；旧复现实测通过 |
| bug-hunt/management.md | management-07 | P2 | 分叉停在 attention 时可删源会话 | 已解决 | management/session.go:252；TestDeleteSessionKeepsSourceOfAttentionFork session_delete_test.go:105 |
| bug-hunt/management.md | management-08 | P3 | blocked 间隔未计入时长 | 已解决 | TestProjectDurationsCountsBlockedGapAsQueued observation_review_test.go:34；旧复现实测通过 |
| bug-hunt/management.md | 存疑1 | 存疑 | ListRuns 因并发清理整体失败 | 已解决 | management/query.go:276；TestListRunsSkipsPrunedTask list_consistency_test.go:61 |
| bug-hunt/management.md | 存疑2 | 存疑 | 一次读错误使 outbox 派发器退出 | 已解决 | management/outbox.go:62-66、:148-151；TestOutboxRunSurvivesReadFailure outbox_owner_test.go:217 |
| bug-hunt-r2/management.md | management-r2-01 | P1 | 分叉无时限等锁 | 已解决 | 同 management-01 |
| bug-hunt-r2/management.md | management-r2-02 | P2 | attention 用旧等待点续跑重复执行 | 已解决 | management/worker.go:647、task.go:289；TestAttentionRejectsWaitPointResume worker_recovery_test.go:393；旧复现实测通过 |
| bug-hunt-r2/management.md | management-r2-03 | P2 | 分叉 attention 时父会话可删 | 已解决 | 同 management-07 |
| bug-hunt-r2/management.md | management-r2-04 | P2 | 执行前暂时故障使任务卡住 | 已解决 | 同 management-04；management/worker.go:913-941 |
| bug-hunt-r2/management.md | management-r2-05 | P2 | 保存结果信封失败一次丢结果 | 已解决 | management/worker.go:797 persistOutcome、:815 settleOutcome；TestOutcomeSaveRetriesTransientFailure :265、TestOutcomeSurvivesUnwritableJournal :283 |
| bug-hunt-r2/management.md | management-r2-06 | P2 | Cleanup panic 覆盖成功结果 | 已解决 | management/worker.go:1138；TestCleanupPanicKeepsTaskOutcome worker_recovery_test.go:34；旧复现实测通过 |
| bug-hunt-r2/management.md | management-r2-07 | P2 | 审批读取失败被当成校验拒绝 | 已解决 | 同 management-02 |
| bug-hunt-r2/management.md | management-r2-08 | P3 | Operations 保留旧值 | 已解决 | management/worker.go:1132；TestAttentionReplacesPreviousOperations worker_recovery_test.go:333 |
| bug-hunt-r2/management.md | management-r2-09 | P3 | blocked 间隔未计排队 | 已解决 | 同 management-08 |
| bug-hunt-r2/management.md | management-r2-10 | P3 | 列表掩盖授权器故障 | 已解决 | management/query.go:164-171；TestListReportsAuthorizerOutage list_consistency_test.go:28 |
| bug-hunt-r2/management.md | management-r2-11 | P3 | ListRuns 遇 Prune 整页失败 | 已解决 | 同第一轮存疑1 |
| bug-hunt-r2/management.md | 存疑S1 | 存疑 | Authorizer 返回 NotFound 时续跑命令一直 pending | 已解决 | management/worker.go:503 authorizeResume 转为 blocked；offline_execution_test.go:732“隐藏存在性”用例 |
| bug-hunt-r2/management.md | 存疑S2 | 存疑 | 认领已提交但返回错误时不释放槽位 | 已解决 | management/worker.go:151-162；TestClaimErrorAfterCommitReleasesSlot worker_claim_test.go:60 |
| bug-hunt-r2/management.md | 存疑S3 | 存疑 | OutboxDispatcher 可并发 Run | 已解决 | management/outbox.go:33；TestOutboxRunRejectsConcurrentRun outbox_owner_test.go:260 |
| bug-hunt-r2/management.md | 存疑S4 | 存疑 | 终态任务保留 Waits | 已解决 | management/terminal.go:12；offline_execution_test.go:166 断言为空 |
| bug-hunt/management-sub.md | management-sub-01 | P1 | GraphFactory 构建失败仍返回 Runtime | 已解决 | management/adapters/graph.go:29-34；TestGraphBuildErrorReturnsNoRuntime graph_build_test.go:16 |
| bug-hunt/management-sub.md | management-sub-02 | P2 | 脱敏函数改到真实嵌套参数 | 已解决 | management/adapters/native.go:208-231、:259；TestRedactApprovalArgsCannotChangeCallArgs approval_redact_test.go:15；旧复现实测通过 |
| bug-hunt/management-sub.md | management-sub-03 | P2 | 已接纳的输入被 task_wait 报冲突 | 已解决 | management/protocol/service.go:148；TestResponseBlockedByHostIsAccepted accepted_response_test.go:97；旧复现实测通过 |
| bug-hunt/management-sub.md | management-sub-04 | P2 | storetest 漏测 | 已解决 | management/storetest/storetest.go 过滤、可见性与 CAS 用例；违约 Store 实测被抓到 |
| bug-hunt/management-sub.md | management-sub-05 | P3 | 拒绝一个输入时其他等待也标为拒绝 | 已解决 | management/adapters/graph.go:117-127；TestGraphRejectsOnlyAnsweredWait regression_test.go:88 |
| bug-hunt/management-sub.md | management-sub-06 | P3 | 64 轮超限提示不对 | 已解决 | management/mcpserver/server.go:190、:249、:254；TestLegacyMCPReportsTooManyInputRounds mcp_limits_test.go:52 |
| bug-hunt/management-sub.md | management-sub-07 | P3 | 版本保存返回死链 Location | 已解决 | management/httpapi/handler.go:174-205，无读取路由时不发；实测为空 |
| bug-hunt/management-sub.md | management-sub-08 | P3 | 发布校验放行必然无法构建的修订 | 已解决 | management/adapters/archived.go:85；TestArchivedValidationRejectsUnbuildableRevision archived_retry_test.go:217。附带的“仅大小写不同的文件名”有意不拒绝，docs/guides/AGENT_REVISIONS_CN.md:102 已说明，理由成立 |
| bug-hunt-r2/management-sub.md | management-sub-r2-01 | P1 | GraphFactory 可重试构建失败的处理 | 已解决 | 同 management-sub-01；旧复现 TestR2GraphRetryableBuild 实测通过 |
| bug-hunt-r2/management-sub.md | management-sub-r2-02 | P2 | 原生任务读审批瞬断后卡住 | 已解决 | 同 management-02；旧复现 TestR2NativeApprovalReaderTransient 实测通过 |
| bug-hunt-r2/management-sub.md | management-sub-r2-03 | P2 | 图任务读审批瞬断后 failed | 已解决 | management/adapters/approval_retry_test.go:167 TestGraphApprovalReadFailureKeepsDecision；旧复现 TestR2GraphApprovalReaderTransient 实测通过 |
| bug-hunt-r2/management-sub.md | management-sub-r2-04 | P2 | ResumeHandler 拒绝后任务卡死 | 已解决 | management/adapters/graph.go:110-129；补测 TestMMResumeHandlerRedecide：审批回到 pending，再次批准后 succeeded、节点执行 1 次；TestGraphRejectedDecisionCanBeDecidedAgain :173 |
| bug-hunt-r2/management-sub.md | management-sub-r2-05 | P2 | BeforeApprove 拒绝使任务 failed | 已解决 | 同上；补测 TestMMBeforeApproveRedecide 实测通过 |
| bug-hunt-r2/management-sub.md | management-sub-r2-06 | P2 | task_respond 后立即 task_wait 重复索要输入 | 已解决 | management/protocol/service.go:177-221；accepted_response_test.go:55；旧复现实测通过 |
| bug-hunt-r2/management-sub.md | management-sub-r2-07 | P2 | 已接纳的回答报告为失败 | 已解决 | 同 management-sub-03；旧复现实测通过 |
| bug-hunt-r2/management-sub.md | management-sub-r2-08 | P3 | A2A 取消已接纳却答不可取消 | 已解决 | management/a2a/handler.go:230-264；TestA2ACancelAcceptedBeforeTaskEnds a2a_cancel_concurrent_test.go:88 |
| bug-hunt-r2/management-sub.md | management-sub-r2-09 | P2 | storetest 放过违约 Store | 已解决 | 同 management-sub-04 |
| bug-hunt-r2/management-sub.md | management-sub-r2-10 | P2 | 脱敏改嵌套参数 | 已解决 | 同 management-sub-02 |
| bug-hunt-r2/management-sub.md | management-sub-r2-11 | P3 | 输入轮数超限提示 | 已解决 | 同 management-sub-06 |
| bug-hunt-r2/management-sub.md | management-sub-r2-12 | P3 | Location 死链 | 已解决 | 同 management-sub-07 |
| bug-hunt-r2/management-sub.md | management-sub-r2-13 | P3 | README 对审批等待参数的说明不对 | 已解决 | management/README.md:41 已写明默认不含工具参数 |
| bug-hunt-r2/management-sub.md | 存疑1 | 存疑 | 图节点中断一律按 input 等待 | 有意不改 | management/adapters/graph.go:14-15 已写明需审批应使用图审批；P2_P3_FIX.md 列为“只补文档”，与代码相符 |

## 新发现

- P3，已实测：升级后首次 Prune 会提前删除旧版本写入的失效关系。`memory/memory.go:1032` 只看 `InvalidatedAt`，旧数据没有该字段（零值），状态版本仍为 `memory-state/1`，没有回落到 `InvalidAt`。补测 `TestMMUpgradePrunesFreshEdge`：失效 9 分钟、保留期 1 小时，仍被删除。
- 文档过时：`docs/design/P2_P3_FIX.md` 的“维持现状”仍列 memory D1 与 LOCOMO 多引用，两项代码均已修。

补测代码在 `/private/tmp/claude-501/s/058892629833/scratchpad/recheck/tmp-memmgmt/goagent` 的 `zz_mm_test.go`（memory、memory/memorytest、management/adapters）。
