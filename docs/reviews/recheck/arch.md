# arch 组复核明细

共 104 条：已解决 65，部分解决 7，未解决 2，有意不改 16，不成立 9，无法确认 5。另有复核新发现 1 条，不计入。未标“实测”的为读码加仓库现有测试通过；级别为审查文档所标，§14 两条未解决项为本次评定。 “无法确认”各条的后续结论见 RECHECK_REPORT 第 6 节，计数仍为复核时的数字。

版本：goagent 3ac8cb77、harness 28e5da9、contrib 1c2f93b、examples a63d660。临时测试在 /private/tmp/claude-501/s/058892629833/scratchpad/recheck/tmp-arch/。

| 来源文件 | 编号 | 级别 | 标题 | 判定 | 证据 |
|---|---|---|---|---|---|
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | G-01 | P1 | Dispatcher 工具外层的缓存使授权、撤销、预算失效 | 已解决 | tools/middleware/caching.go:170-173 拒绝包装 Dispatcher 工具；TestCachingRejectsDispatchedTool、TestCachingIsolatesTenantsSubjectsAndDelegationChains |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | G-02 | P1 | 远端工具的拒绝文本进入模型但不产生污点 | 已解决 | tools/dispatcher_admission.go labelUntrusted、tools/dispatcher.go:528-530；TestTaintLabelsUntrustedRejectedOutput |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | G-03 | P1 | 图编排相邻步骤默认不传污点 | 已解决 | workflow/execute.go:17-93、workflow/durable_parallel.go BranchTaints、builder/configurable_agent.go:78-103；TestWorkflowGraphTaintPropagation、TestDurableGraphTaintCheckpointAndMigration、TestMultiAgentTopologyTaintMatrix |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | G-04 | P2 | AuthorityScope 过期在审批等待后不复查 | 已解决 | tools/dispatcher.go:668-674；TestAuthorityScopeExpiryRecheckedAfterApprovalWait |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | G-05 | P2 | 一次单次审批放行两次并发的相同写调用 | 已解决 | tools/pipeline_approval.go；TestG05NonReadOnlyApprovalNeverCoalescesDifferentCalls |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | G-06 | P2 | 未登记危险等级的工具可通过 MaxRiskLevel=low | 已解决 | tools/dispatcher_admission.go checkAuthorityScope |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | G-07 | P2 | 工具自声明的持久重试与对账策略无需宿主确认 | 已解决 | tools/dispatcher.go:124-154、tools/dispatcher_durable.go:35-46 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | G-08 | P2 | 默认向 MCP 服务发送完整 Principal，接收辅助函数不验证来源 | 已解决 | mcp/remote/client.go attachPrincipalMeta、a2a/remote/client.go:335-351；principal_filter_test.go |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | G-09 | P2 | 会话级授权撤销不完整 | 部分解决 | 原两条路径已修（TestG09GrantRevocationTakesEffectAcrossInstances、TestG09RevokeCascadesToChildDelegationChain）。残留（约 P3，实测）：无 Subject 的授权、不能编码为非空 JSON 的 Grant 只存内存，另一实例撤销后本实例继续放行。tmp-arch/goagent/tools/recheck_arch_test.go：TestRecheckG09OpaqueGrantRevokedElsewhere、TestRecheckG09SubjectlessRevokedElsewhere；tools/pipeline.go:220-232 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | G-10 | P3 | 自定义 Validate 在授权之前执行 | 已解决 | tools/dispatcher.go:385-387 声明顺序，Validate 须无副作用 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | G-11 | P2 | AgentStep 与 HandoffTools 的成员治理不一致 | 已解决 | multiagent/step.go；TestAgentStepAndHandoffToolsConsistentDelegationChain |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | G-12 | P3 | LineageLimits 前缀不匹配时静默无限 | 部分解决 | 读码：core/budget/lineage.go:71-90 UnmatchedLineage 须宿主主动调用，拼错前缀时框架不告警、仍无限；TestUnmatchedLineageReportsMisspelledPrefix 只测查询函数 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | G-13 | P3 | 其他治理细节 | 已解决 | builder/config_snapshot.go:20 克隆 TrustedSources；其余为声明行为 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | G-14 | P3 | 无 Principal 时成员委派链为空 | 已解决 | multiagent/isolation.go:27-30 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | G-17 | P2 | 未配置授权策略时没有兜底策略 | 已解决 | tools/dispatcher_admission.go DefaultAuthorizationProvider；等级为空的未登记工具默认放行，godoc 已声明 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | G-18 | P2 | 检索租户过滤是可选项，没有强制断言 | 已解决 | builder/retrieval.go:31-34、builder/builder.go:173 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | G-19 | P2 | 单次授权结果不记策略 ID 与版本 | 已解决 | TestG19PolicyProvenanceOnEventsAndApprovals |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | G-20 | P3 | 压缩时对话记录不转义结束标记 | 已解决 | builder/contextpolicy/compaction.go:560-645 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | G-21 | P3 | 审批等待信息持久化完整工具参数 | 已解决 | management/adapters/native.go:29-30,250-260 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | G-22 | P1 | 只靠会话日志重放历史时污点丢失 | 已解决 | core/session/event.go:59,85,292-325、builder/session_log.go:189,226,260；TestSessionLogReplayTaint、TestSessionTaintAcrossInstances |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | G-23 | P3 | AuthorityBindingError 被归类为系统故障 | 已解决 | interfaces/authority.go |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | G-24 | P3 | CallID 为空时同一节点内的多次写调用共用幂等键 | 已解决 | tools/dispatcher.go:535-537,583-585 持久非只读且无 CallID 时报错 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | G-15 | P1 | 子 Agent 工具结果持久重放后丢污点 | 已解决 | tools/dispatcher_durable.go invokeDurable、tools/rejected.go:60；TestSubAgentToolTaintSurvivesDurableReplay、TestHandoffToolsTaintSurvivesDurableReplay |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | G-16 | P2 | 撤销授权与并发新增授权竞态 | 已解决 | updateGrants 校对 RevokeGen；TestG16RevokeRacingApprovalNeverResurrectsGrant |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | D-01 | P1 | 会话锁实现的 durable.Store 丢租约不取消旧执行者 | 已解决 | core/session/store.go、core/durable/leasestore/session.go:83；session_lease_test.go:43 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | D-02 | P1 | 持久图节点内的 Agent 因根 RunID 冲突失败 | 已解决 | workflow/durable.go resolveGraphRunID；TestDurableGraphNodeAgentRootRunID |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | D-03 | P2 | 旧持有者仍能追加会话事件 | 已解决 | leasestore/session.go withSessionFence；session_lease_test.go:86 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | D-04 | P2 | 写工具返回普通错误后重跑不经 Reconcile | 已解决 | tools/dispatcher_durable.go:26-34、core/durable/operation.go canReconcile；operation_reconcile_failed_test.go、tools/dispatcher_d04_test.go |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | D-05 | P2 | session.Store.Lock 无法表达锁丢失 | 已解决 | core/session/store.go Lock 返回随丢锁取消的 ctx；同 D-01 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | D-06 | P3 | 图节点与 Runner 步骤崩溃后无限次重跑 | 已解决 | core/durable/runner.go:157-161,269-272、workflow/durable.go:428-440 可设上限（默认不限）；runner_attempts_trace_test.go、workflow/phase3_batch4_test.go |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | D-07 | P3 | management 单活动 Worker | 有意不改 | P2_P3_FIX.md 4.6；management/README.md:74,116；worker_takeover_test.go 覆盖接管 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | D-08 | P3 | 持久化边角 | 已解决 | core/durable/file_store.go:458、core/session/file.go:467 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | D-09 | P2 | 旧执行者迟到写入使预算共享池少算 | 已解决 | core/budget/pool.go applySettle、controller.go:343-372；TestPoolStaleWriteNeverUndercountsAcrossSeparateStores、TestPoolCrashBetweenPoolAndLedgerStillRecovers |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | D-10 | P3 | 嵌套子图 ApprovalNodes 审批时父快照不记录等待 | 有意不改 | docs/guides/HUMAN_IN_THE_LOOP.md:107 写明限制，现状相符 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | D-11 | P3 | 内存 Store 写入忽略 ctx | 已解决 | store/memory/context_cancel_test.go |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | D-12 | P3 | taskspace 提交用无超时的 WithoutCancel | 已解决 | core/taskspace/store.go:317 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | D-13 | P3 | 删除会话后命名锁文件残留 | 已解决 | core/session/file.go:548-560；file_delete_locks_test.go |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | O-01 | P2 | MCP 与 A2A 不传 trace 上下文，检查点也不保存 | 部分解决 | 出站与检查点已修（mcp attachTraceMeta、a2a traceparent、core/durable/runner.go:50,337-356；trace_test.go）。残留（约 P3，读码）：management/worker.go:700-755 与 types.go:140 只存 TraceID，换 Attempt 后无父 span 或 link |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | O-02 | P2 | 事件与 span 缺关联字段 | 已解决 | observe/event.go；trace_correlation_test.go |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | O-03 | P3 | TelemetryProvider 与 DistributedTracer 接不起来 | 已解决 | observability/telemetry.go:202-210；tracing_propagation_test.go:118 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | O-04 | P3 | 内置指标未接入执行路径 | 已解决 | observability/observer_metrics.go；observer_metrics_test.go |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | O-05 | P2 | 工具 panic 不触发 `WithPanicHook` | 已解决 | tools/dispatcher.go:411、builder/panic.go；TestToolPanicTriggersPanicHook |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | K-01 | P2 | 上下文压缩与循环扩展点只对带工具的循环有效 | 已解决 | TestTopologyCompactionMatrix（multiagent/compaction_matrix_test.go:43） |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | K-02 | P2 | HandoffTools 交给成员的输入是结构体打印结果 | 已解决 | TestHandoffToolsSerializesPacketAsJSONForDefaultAgent（multiagent/handoff_test.go:544） |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | K-03 | P2 | 持久并行中 Agent 分支无法靠重跑恢复 | 有意不改 | docs/guides/MULTI_AGENT_PATTERNS_CN.md、workflow/README_CN.md 写明限制，现状相符 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | K-04 | P2 | 运行中控制只支持直接运行的 Agent | 有意不改 | docs/guides/AGENT_COMPOSITION_CN.md 写明限制，现状相符 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | K-05 | P3 | multiagent 绑定具体 Agent 输出类型 | 有意不改 | P2_P3_FIX.md 4.6；MULTI_AGENT_PATTERNS_CN.md:90-95；custom_agent_test.go |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | K-06 | P3 | LongTermMemory 接口按单一实现定形 | 已解决 | interfaces/long_term_memory.go；builder/minimal_ltm_test.go:106 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | K-07 | P3 | 记忆按命名空间单一状态块存储 | 有意不改 | memory/README.md:146、memory/memory.go:57 有 MaxStateBytes 上限；TestStateBenchmarkReport |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | K-08 | P3 | 同一节点内两次使用同一 DurableScope | 已解决 | builder/config_options.go:58-62 写明用法约束 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | K-09 | P3 | 单一模块承载超出 Kernel 的内容 | 有意不改 | P2_P3_FIX.md 4.6 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | K-10 | P3 | 会话回退与记忆无联动 | 已解决 | execution/rewind.go；rewind_test.go:20 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | K-11 | P3 | 持久运行不做超限后的压缩恢复 | 有意不改 | builder/contextpolicy/README_CN.md 写明持久运行不做就地恢复及替代办法；builder/audit_regression_test.go:121 固定行为 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | K-12 | P2 | 经 `plugin.Dispatch` 构建时漏检钩子名冲突 | 已解决 | builder/hooks.go；TestPluginDispatchDetectsHookNameConflict |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | K-13 | P3 | 插件工具与 `NewGovernedSpec` 不能组合 | 有意不改 | execution/README_CN.md 与 docs/guides/HOST_INTEGRATION_CN.md:58 写明禁止混用及替代接法，Build 显式拒绝 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | K-14 | P3 | 缓存的 HTTP 客户端可被共享修改 | 已解决 | client_race_test.go:16，-race 通过 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | K-15 | P2 | Agent 实例可以切换会话 | 已解决 | builder/execution_gate.go:75-98；TestAgentLifelongSessionBinding |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | K-16 | P2 | 没有请求级上下文预算 | 已解决 | builder/contextpolicy/request_budget.go、builder/loop_hooks.go:504-538；request_budget_test.go |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | K-17 | P3 | 记忆作业与无 ID 写入的重试会重复 | 有意不改 | P2_P3_FIX.md 4.5；memory/README.md:87 要求用固定 ID 重试 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | K-18 | P2 | Gemini 断流与空流不重试 | 已解决 | llm/providers/gemini.go:155,263,363；gemini_refusal_stream_test.go:55 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | K-19 | P3 | 零值 ProviderError 调用 Error 会 panic | 已解决 | provider_error.go:37-52；provider_error_zero_test.go |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | H-01 | P1 | 同一装配内多会话共享观察状态，整文件写丢失更新 | 已解决 | goagent harness/env/observed.go 按 SessionID 分桶，harness tools/coding/workspace.go:45 editMu；实测 TestRecheckH01 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | H-02 | P2 | 结束前验证依赖内存改动记录 | 部分解决 | 正常重启已修（TestWorkspaceChangesSurviveRestart、preset/verifystop_test.go:91）。残留（P2，实测 TestRecheckH02CrashDuringLinter）：tools/coding/file_tools.go:131-138 先写文件并跑 linter，之后才写变更日志；其间崩溃，重启后 Changes() 为空，preset/verifystop.go:52 跳过验证 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | H-03 | P2 | planning 没有计划确认门 | 已解决 | planning/plan_flow.go:13-89；TestConfirmPlanBlocksExecutionUntilApproved、TestConfirmPlanRoundsAreBounded |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | H-04 | P2 | 写任务复审不通过整单终止，重试不带复审意见 | 已解决 | TestWriteTaskReworksOnceWithReviewNotes、TestWriteTaskReworkIsBoundedToOne |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | H-05 | P3 | 运行中不能外部增删改子任务 | 已解决 | TestConfirmPlanAcceptsHostRevision；只在确认环节可改，运行中途不支持 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | H-06 | P2 | 并行写成员与并发 run 共享一个目录 | 有意不改 | planning/README_CN.md 写明同一仓库同时只跑一个写入型 run |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | H-07 | P2 | harness 无兼容检查与发布 | 已解决 | scripts/check_api_compat.sh、ci.yml api-compat 作业、标签 v0.1.0/v0.1.1 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | H-08 | P2 | contrib CI 以 go.work 覆盖版本，发布组合未测试 | 已解决 | contrib ci.yml isolated 作业；实测 19 个模块 GOWORK=off go vet 全部通过 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | H-09 | P3 | 版本漂移 | 部分解决 | contrib 与 examples 已到 v0.89.0。残留（P3，实测）：goagent-harness/go.mod:7 仍为 goagent v0.82.1，contrib/management/harness 仍用 harness 伪版本；harness 换用最新 goagent 可编译，但 preset 有 7 个压缩测试失败（用例输入未适配 30a84333） |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | H-10 | P3 | examples 不覆盖 harness | 已解决 | examples/orchestration/harness-planning、harness-preset；测试通过 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | H-11 | P3 | 前台子 Agent 中断后不可续跑 | 有意不改 | goagent-harness/preset/README.md:246-247 写明限制，现状相符 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | H-12 | P3 | 后台审批只展示截断参数 | 部分解决 | 读码：preset/subagent.go:376-388 增加 ArgsBytes、ArgsDigest，README.md:248 要求核对不了就拒绝；参数超限时仍无取全文的接口，审批人只能拒绝 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | H-13 | P2 | linter 撤销无条件覆盖不经 editMu 的写入 | 已解决 | tools/coding/file_tools.go:174-218 undoLintedWrite；pipeline_test.go:113 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | E-01 | P3 | 兼容检查脚本的提示与稳定性政策矛盾 | 已解决 | 兼容脚本提示已统一 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | E-02 | P3 | 文档与代码不一致 | 部分解决 | 读码，残留：harness README.md:11-12（版本 v0.60.2、“尚未发布版本标签”均不实）；API_STABILITY 称 VectorStore 已标注单一实现，interfaces/store.go:12-24 没有；ARCHITECTURE.md:108 基线仍为 2e565b2c；multiagent/handoff.go:22,30,67 称 MaxHops 会触发升级，全仓库无强制点 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | E-03 | P3 | 局部测试覆盖低 | 已解决 | harness#22 补 sshsandbox 与 swebench 离线测试；对应包测试通过 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | E-04 | P2 | 主分支没有保护规则，安全扫描不阻断 | 已解决 | gh：master 受保护，必过 Lint/Test/Build/Validate PR/Security Scan；ruleset 30706108 保护 v* 标签；pr.yml:63-73 gosec 无 -no-fail。保护详情接口 404，“须 PR、禁强推”未能直接读取 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | E-05 | P3 | 几项可诊断性与测试设施尚未实现 | 已解决 | RecordRequestManifest、goleak 已接入；会话日志物理压缩不做见 P2_P3_FIX.md 4.6 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | E-06 | P3 | MarkModelArgument 原地修改错误值 | 已解决 | errors/error.go:88-116；mark_model_argument_test.go |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | §10.8-1 | 声明行为 | ErrDeadlineReached 不算预算停止；成员权限拒绝结构化交给父模型 | 有意不改 | multiagent/handoff_tools.go godoc 与 core/budget 测试，现状相符 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | §10.8-2 | 声明行为 | 无工具 Agent 配循环扩展点时 Build 报错 | 不成立 | 前提已不存在：无工具与有工具统一走同一循环（K-01），只在客户端不支持 ToolStreamClient 等情形拒绝（builder/capabilities.go） |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | §10.8-3 | 声明行为 | 未启用 SessionState 时状态与污点随实例保留 | 已解决 | 实例终身绑定一个会话，换会话报错（K-15） |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | §10.8-4 | 声明行为 | 暴露过滤不咨询包装工具的授权方 | 有意不改 | tools/exposure.go godoc；缓存绕过已由 G-01 堵住 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | §10.8-5 | 声明行为 | 撤销不级联子委派链 | 已解决 | 现已级联；TestG09RevokeCascadesToChildDelegationChain |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | §10.8-6 | 声明行为 | RecallTool 不声明不可信输出 | 有意不改 | docs/guides/EXECUTION_GOVERNANCE.md:79；日志重放带污点见 G-22 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | §10.8-7 | 声明行为 | 无 CallID 的调用不记日志 | 已解决 | 持久且非只读时直接报错，tools/dispatcher.go:535,583 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | §10.8-8 | 声明行为 | leasestore 令牌不绑定加锁 ctx | 有意不改 | core/durable/runner.go 声明仅持锁者可 Save；写入另有 fencing |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | §10.9-1 | — | observability 缓存的 tracer 收不到后设置的 provider | 不成立 | 首次设置能收到，属 otel 通用行为 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | §10.9-2 | — | TurnMemory.Read 未被消费 | 不成立 | Hydrate 与 builder/model_cache.go 使用 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | §10.9-3 | — | FailureArtifact 反序列化不脱敏 | 不成立 | Go 1.27 json 调用 UnmarshalJSONFrom |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | §10.9-4 | — | taskspace 回退读取未检查 WriteKey | 不成立 | 读码未见可触发路径 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | §13.1 | P3 | TestLockFileWaiterOnRemovedFileRetries 偶发失败 | 已解决 | core/session 测试改为断言互斥并带 10 秒超时；全量 -race 通过 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | §14-1 | 待确认 | PostgreSQL/MySQL/Redis/Qdrant 集成 | 无法确认 → 已验证（contrib#48，未合并） | contrib CI 用真实 PostgreSQL、MySQL 跑 pgstore/gormstore/management；Redis、pgvector、Qdrant 的外部测试在 CI 跳过，约束禁止启动容器 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | §14-2 | 待确认 | 真实模型与真实 MCP 端到端 | 无法确认 → 已验证（本地 Ollama） | 约束禁止调用真实模型 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | §14-3 | 待确认 | 性能基准与长稳 | 无法确认 → 已验证（2 小时） | 基准全部跑完；长稳 2 小时请求与效果都是 37570，未跑 24 小时 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | §14-4 | 待确认 | 掉电持久性故障注入 | 无法确认 → 已验证并修复（goagent#101，未合并） | fsync 代码已在（D-08），无掉电注入证据 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | §14-5 | 待确认 | 并发工具下污点检查与吸收顺序 | 不成立 | 读码：准入检查在 tools/dispatcher_admission.go:243，吸收在执行后 dispatcher.go:545；同批写调用可先通过，但其参数由模型在看到该结果之前生成，下一轮调用必能看到污点 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | §14-6 | P1 | harness 后台子 Agent 重启后 Scope 与污点不恢复 | 未解决 | 实测：background/background.go:73-86 Task 不存主体、范围与污点，:448,734 用管理器或答复者的 ctx 启动。TestRecheckQueuedChildLosesScope：禁止 write_file 的子工作重启后写入成功；TestRecheckScopeLost：等待审批后续跑必失败；TestRecheckStatusInNextRunTaint：重启后父运行查到不可信结果再写文件，不触发审批 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | §14-7 | 待确认 | ACP、httpagent、management 如何绑定 Principal 与 Scope | 不成立 | 读码：三者均不绑定，由宿主在传入 ctx、Factory 或 Runtime 内绑定，未见绕过；文档没有说明须绑定，建议补充 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | §14-8 | 待确认 | harness hooks、trust、managed sandbox、循环检测、sandbox 内部 | 无法确认 → 已审查并修复（harness#25，未合并） | 已读 hooks、trust、managed_sandbox、loopdetect、executor、policy，发现 NEW-1；landlock、seccomp、supervisor、session、registry、sshsandbox 未读 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | §14-9 | 待确认 | 记忆向量索引写入的 fencing | 不成立 | 读码：memory/indexing.go:147-178 键含记录实例号与正文版本，写后重读并删除过期键，召回只采用当前版本，残留由 Maintain/Reindex 清理；不依赖 fencing |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | §14-10 | P3 | govulncheck 只跑 goagent | 未解决 | harness、contrib、examples 的 .github/workflows 中 govulncheck 命中数均为 0 |
| GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md | §14-11 | — | contrib 迁移分支未提交改动 | 不成立 | 已不适用：contrib 工作区干净，主分支 1c2f93b |
| 复核新发现 | NEW-1 | P2 | 钩子授权不覆盖被引用的工作区脚本 | 未解决 | 实测 TestRecheckHookScriptEditedByAgent：preset/hooks.go:255 在宿主机执行，preset/trust.go:39 摘要只含命令串；授权 sh check.sh 后，Agent 用 write_file 改 check.sh，下次工具调用即在沙箱外执行，重新 Build 也不再要求授权 |
