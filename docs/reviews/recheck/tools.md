# tools 组复核明细

共 101 条：部分解决 3，已解决 95，不成立 2，有意不改 1。未标“实测”的为读码加仓库现有测试通过。代码路径相对 goagent 仓库（3ac8cb77）。

| 来源文件 | 编号 | 级别 | 标题 | 判定 | 证据 |
|---|---|---|---|---|---|
| bug-hunt/tools.md | 01 | P1 | 有 Pipeline 时迟到的成功被丢弃 | 部分解决 | execute 只在外层 `ctx.Err()!=nil` 时保留迟到成功（tools/dispatcher_execute.go:49-59），TestLateSuccessWithPipeline 通过；但 Around 自己给 next 套更短超时时外层 ctx 未结束，成功仍被丢弃、记为 failed(deadline)。实测 tmp-tools/goagent/tools/zz_recheck_test.go |
| bug-hunt/tools.md | 02 | P1 | 替代调用 MaxAttempts 不同时完成后无法回放 | 已解决 | tools/dispatcher_durable.go:160 按已完成记录的 MaxAttempts 回放；TestCompletedSubstituteReplaysDespitePolicy |
| bug-hunt/tools.md | 03 | P1 | PostHook/Around 替换结果后自标 untrusted 丢失 | 已解决 | tools/dispatcher_execute.go:34-46、86 keepUntrusted；TestReplacedOutputKeepsUntrusted |
| bug-hunt/tools.md | 04 | P2 | 宿主对账 applied 不生成输出绑定单元 | 已解决 | 对账与执行走同一写回路径（tools/dispatcher_durable.go buildDurablePolicy）；TestHostReconciliationRecordsOutputCells |
| bug-hunt/tools.md | 05 | P2 | 并发写同一不可变单元 | 已解决 | tools/binding.go:236 outputLockKeys、:250 immutableConflict 加锁后复查；TestImmutableOutputSerializesConcurrentCalls |
| bug-hunt/tools.md | 06 | P2 | 替代工具 Timeout 不生效 | 已解决 | tools/dispatcher.go:494 替代后按替代工具重设截止；TestSubstituteRunsWithItsOwnTimeout |
| bug-hunt/tools.md | 07 | P2 | Schema 不提升匿名嵌入字段 | 已解决 | tools/function_tool.go:186 structProperties 展开匿名字段；TestStructSchemaFlattensEmbeddedFields |
| bug-hunt/tools.md | 08 | P3 | 有预算截止时 OnResult 收到进入前 ctx | 已解决 | tools/dispatcher.go:454、764 valuesCtx；TestResultCallbackContextSameWithRootDeadline |
| bug-hunt/tools.md | 09 | P3 | InputValidator 拒绝合法 Schema/取值 | 已解决 | tools/validator.go:171、263-425；TestInputValidatorAcceptsWhatSchemaAllows |
| bug-hunt/tools.md | 10 | P3 | any 字段 Schema 为 string | 已解决 | tools/function_tool.go:299 接口字段返回空 Schema；TestStructSchemaLeavesInterfaceFieldsUntyped |
| bug-hunt/tools.md | 11 | P3 | MaxAttempts godoc 与默认重试相反 | 已解决 | tools/dispatcher.go:29-41 godoc 已与失败即停的行为一致（只对宿主确认 ReadOnly 的调用默认重跑） |
| bug-hunt/tools.md | 12 | P2 | 自报 medium 的未登记工具通过 MaxRiskLevel=medium | 已解决 | tools/dispatcher.go:338 governedMetadata 不信任放宽治理的自报值；TestSelfReportedMediumNeedsConfirmation、TestUnconfirmedNonReadOnlyToolBlockedByMaxRiskLevel |
| bug-hunt/tools.md | 存疑-1 | P3 | 损坏授权记录撤销时代际重置为 1 | 已解决 | tools/pipeline_grants.go:446 损坏记录改以当前纳秒数为代际；TestRevokingCorruptGrantsInvalidatesPendingApproval。P2_P3_FIX.md:201 仍把“tools 撤销代际”列为维持现状，与代码不符 |
| bug-hunt/tools-sub.md | 01 | P1 | Deny/Ask 首词带路径不匹配 | 已解决 | tools/policy/policy.go:125、242 restrictedPrefix；TestRestrictedRuleWithPath |
| bug-hunt/tools-sub.md | 02 | P1 | HTTP 响应大整数舍入 | 已解决 | tools/http/api_tool.go:307 用 toolargs.ParseValue；TestAPIToolKeepsLargeIntegers |
| bug-hunt/tools-sub.md | 03 | P2 | 模型可设 Host 头 | 已解决 | tools/http/api_tool.go:241 拒绝 Host 头；TestAPITool_RejectsHostHeader |
| bug-hunt/tools-sub.md | 04 | P2 | 高级计算器不按 CalculatorOperations 限制 | 已解决 | tools/compute/calculator_tool.go:251 names()、:322 拒绝未启用运算；TestAdvancedCalculatorTool_OnlyRunsEnabledOperations |
| bug-hunt/tools-sub.md | 05 | P2 | 溢出/无定义返回成功 Inf/NaN | 已解决 | tools/compute/calculator_tool.go:83 finite；TestCalculatorsRejectNonFiniteResults |
| bug-hunt/tools-sub.md | 06 | P2 | 极小指数占用 CPU | 已解决 | tools/toolargs/toolargs.go:249 numberRat；TestExtremeExponentsStayCheap；另实测 0e-1000000000、1e±1000000000 均在 0.1ms 内 |
| bug-hunt/tools-sub.md | 07 | P2 | 请求头数字/null 被改写 | 已解决 | tools/http/api_tool.go 拒绝非字符串头值；TestAPITool_RejectsNonStringHeaderValues |
| bug-hunt/tools-sub.md | 08 | P2 | workspace_write 无效键崩溃后无法恢复 | 已解决 | tools/taskspace/taskspace.go:186 Reconcile 对无效参数返回未发生，由 Dispatcher 重跑得到同样拒绝；TestDispatcherRecoversInterruptedInvalidWrite |
| bug-hunt/tools-sub.md | 09 | P3 | timeout 小数/超大值处理错误 | 已解决 | tools/http/api_tool.go:253-256 支持小数，超大值不溢出；TestAPITool_TimeoutArgumentConversion |
| bug-hunt/tools-sub.md | 10 | P3 | 空格隔开的两数连成一个 | 已解决 | tools/compute/calculator_tool.go:113 skipSpaces 只在记号间跳过；TestCalculatorTool_WhitespaceHandling、TestEvaluateExpressionEdgeCases |
| bug-hunt/tools-sub.md | 11 | P3 | 部分引擎空结果误报全部失败 | 已解决 | tools/search/search_tool.go:276 仅全部引擎出错才报全部失败；TestAggregatedSearchPartialFailure |
| bug-hunt/tools-sub.md | 12 | P3 | 无 URL 结果只剩一条 | 已解决 | tools/search/search_tool.go:293 空 URL 结果全部保留；TestAggregatedSearchKeepsResultsWithoutURL |
| bug-hunt/tools-sub.md | 13 | P3 | 并发 Prune 报错停止 | 已解决 | tools/spill/spill.go:260、288 ignoreRemoved；TestConcurrentPrune（-race 通过） |
| bug-hunt/tools-sub.md | 14 | P3 | 命令未启动 exit_code 为 0 | 已解决 | tools/shell/shell_tool.go:234 初值 -1；TestShellTool_ExitCodeWhenNotStarted |
| bug-hunt/tools-sub.md | 15 | P2 | 工作区锁失效被转成业务拒绝 | 已解决 | tools/taskspace/taskspace.go:271-273 ErrLeaseLost/ErrScopeRemoved 原样返回；TestLostFencingIsNotRejection |
| bug-hunt/tools-sub.md | 16 | P3 | 非法 UTF-8 缓存撞键 | 已解决 | tools/middleware/caching.go:311 含替换字符时不缓存；TestCachingSkipsInvalidUTF8Args |
| bug-hunt/tools-sub.md | 17 | P1 | APITool 跨调用共用 cookie | 已解决 | tools/http/api_tool.go:108 SetCookieJar(nil)；TestAPIToolDoesNotShareCookies |
| bug-hunt/tools-sub.md | 存疑-1 | 存疑 | 168.63.129.16 与 fec0::/10 视为公网 | 已解决 | tools/http/api_tool.go:337-341、392；TestPublicAddressRejectsReservedRanges、TestPublicAddressRejectsSiteLocal |
| bug-hunt/tools-sub.md | 存疑-2 | 存疑 | Shell 输出不标不可信 | 不成立 | 第二轮复核判误报：docs/guides/EXECUTION_GOVERNANCE.md:79 写明由宿主登记 UntrustedOutput，现状与文档一致 |
| bug-hunt/mcp.md | 01 | P1 | structuredContent、恢复值、远端 Schema 大整数被改写 | 部分解决 | 恢复值已修：mcp/remote/client.go:519-532 UseNumber，TestDurableInputKeepsLargeIntegers。structuredContent 与远端 Schema 仍由 SDK 解码成 float64，超过 2^53 会舍入；限制写在 mcp/README_CN.md:40、P1_REST_FIX.md:23 |
| bug-hunt/mcp.md | 02 | P1 | 续接结果不明仍返回可续接检查点 | 已解决 | 结果未知时不再附检查点（mcp/remote/client.go:348 起、input.go:76）；TestContinueUnknownOutcomeDropsCheckpoint |
| bug-hunt/mcp.md | 03 | P2 | 子操作键不区分工具与调用 | 已解决 | mcp/remote/client.go:450、469 键含序号、步骤、工具名；TestDurableInputRepeatedInvokesInOneOperation、TestDurableInputRejectsConcurrentInvokes |
| bug-hunt/mcp.md | 04 | P2 | inputRequests 含 null 时 panic | 已解决 | mcp/remote/client.go:421-423 recover；TestMalformedInputRequestReturnsError |
| bug-hunt/mcp.md | 05 | P3 | 非文本错误结果丢失说明 | 已解决 | mcp/remote/client.go:553 errorText；TestErrorDetailOutsideText |
| bug-hunt/mcp.md | 06 | P1 | 响应丢失的远端调用被记为已知失败 | 已解决 | mcp/remote/effect.go:17、38 只有明确未执行的错误算已知失败；TestRetryFailedOnlyForKnownFailures、TestCallFailureKeepsDefiniteFailures |
| bug-hunt/mcp.md | 存疑1 | 存疑 | 外发身份变化后持久等待无法恢复 | 已解决 | 可中断工具 Resumable（tools/dispatcher.go:310），身份不符时拒绝本次恢复但保留等待，换回原身份可继续；TestR2DurableResumeAfterRoleChange。mcp/remote/README_CN.md:77 仍写旧行为 |
| bug-hunt/mcp.md | 存疑2 | 存疑 | nil Args 发 null | 已解决 | mcp/remote/client.go:421 callTool 把 nil 参数按空对象发送；TestNilArgsSentAsObject |
| bug-hunt/mcp.md | 存疑3 | 存疑 | 订阅失败时连接未关闭 | 不成立 | 核对 go-sdk v1.8.0 mcp/transport.go 的 callSubscriptionsListen：只发送、不等应答、不返回错误，服务端拒绝不会使 Connect 失败 |
| bug-hunt/plugin.md | 01 | P2 | 插件 Priority 排到宿主后覆盖宿主 | 已解决 | plugin/install.go:328 yieldToHost 使宿主 RequestHooks/ResponseHooks 最后执行；TestComposeRunsHostRequestAndResponseHooksLast。PreStep、ToolFilters 仍按 Priority，godoc 已写明理由（顺序进入持久意图），TestComposeKeepsJournaledHookPriorities |
| bug-hunt/plugin.md | 02 | P2 | 先到先得/逆序阶段插件压过宿主 | 已解决 | plugin/install.go:328 宿主 RequestErrors/TurnStopping 在前；TestComposeAsksHostFirstWhereFirstDecisionWins。OnAfter 顺序不变，已写入 godoc |
| bug-hunt/plugin.md | 03 | P3 | 已无 RequestErrors 的插件仍抬高 MaxRecoveries | 已解决 | plugin/install.go:420-422；TestComposeIgnoresMaxRecoveriesOfRemovedHooks |
| bug-hunt/plugin.md | 04 | P2 | 共用 ToolOverrides、Metadata map | 已解决 | plugin/install.go:396-397 maps.Clone；TestComposeResultDoesNotShareHostMaps |
| bug-hunt/plugin.md | 05 | P3 | 带类型 nil 工具使 Compose 崩溃 | 已解决 | plugin/install.go:314 isNil；TestComposeRejectsConflictsWithoutMutatingHostSpec 的“带类型的 nil 工具”用例（install_test.go:86） |
| bug-hunt/plugin.md | 存疑 | 存疑 | 同名提示词片段两份并存 | 已解决 | plugin/install.go:360 withoutHostNamed；TestComposeHostPromptReplacesSameNamedPluginPrompt |
| bug-hunt/skills.md | 01 | P2 | DiscoverFS 遇 FIFO 永久阻塞 | 已解决 | skills/fs.go:96 打开前 Stat 拒绝非普通文件；TestDiscoverFSRejectsFIFOWithoutOpening |
| bug-hunt/skills.md | 02 | P2 | 悬空符号链接 SKILL.md 静默跳过 | 已解决 | skills/catalog.go:217 discoverSkill；TestDiscoverRejectsDanglingManifestLink |
| bug-hunt/skills.md | 03 | P2 | MaxFileBytes 复用为 frontmatter 展开预算 | 已解决 | skills/parse.go:91 独立预算；TestDiscoverOptionsKeepAliasBudgetIndependentOfFileLimit |
| bug-hunt/skills.md | 04 | P3 | ReadDir 只读一次静默截断 | 已解决 | skills/fs.go:63-86 循环读到 EOF；TestDiscoverFSReadsDirectoriesReturnedInBatches |
| bug-hunt/skills.md | 05 | P3 | Source URL 被 path.Join 改写 | 已解决 | skills/fs.go sourcePath 不改写标签；TestDiscoverFSKeepsSourceLabelVerbatim |
| bug-hunt/skills.md | 存疑 | 存疑 | ReadReference(name,"SKILL.md") 返回磁盘当前内容 | 已解决 | skills/catalog.go:324 对 SKILL.md 返回快照；TestReadReferenceServesManifestFromSnapshot |
| bug-hunt-r2/tools.md | r2-01 | P1 | 迟到成功被丢弃（同 01） | 部分解决 | execute 只在外层 `ctx.Err()!=nil` 时保留迟到成功（tools/dispatcher_execute.go:49-59），TestLateSuccessWithPipeline 通过；但 Around 自己给 next 套更短超时时外层 ctx 未结束，成功仍被丢弃、记为 failed(deadline)。实测 tmp-tools/goagent/tools/zz_recheck_test.go |
| bug-hunt-r2/tools.md | r2-02 | P1 | 替代调用无法回放（同 02） | 已解决 | tools/dispatcher_durable.go:160 按已完成记录的 MaxAttempts 回放；TestCompletedSubstituteReplaysDespitePolicy |
| bug-hunt-r2/tools.md | r2-03 | P2 | 对账不生成输出单元（同 04） | 已解决 | 对账与执行走同一写回路径（tools/dispatcher_durable.go buildDurablePolicy）；TestHostReconciliationRecordsOutputCells |
| bug-hunt-r2/tools.md | r2-04 | P2 | 覆盖 DurablePolicy 后 Resumable 丢失 | 已解决 | tools/dispatcher_durable.go:41 保留 Resumable；TestDurableOverrideKeepsResumable |
| bug-hunt-r2/tools.md | r2-05 | P2 | 已完成调用受当前 Validate/策略影响无法回放 | 已解决 | tools/dispatcher_durable.go:160 已完成记录先回放，不受当前校验与策略影响；TestCompletedCallReplaysDespiteCustomValidation。工具 Schema 变化仍拒绝回放，属已写明的例外 |
| bug-hunt-r2/tools.md | r2-06 | P1 | 替换结果丢失 untrusted（同 03） | 已解决 | tools/dispatcher_execute.go:34-46、86 keepUntrusted；TestReplacedOutputKeepsUntrusted |
| bug-hunt-r2/tools.md | r2-07 | P2 | OnResult ctx（同 08） | 已解决 | tools/dispatcher.go:454、764 valuesCtx；TestResultCallbackContextSameWithRootDeadline |
| bug-hunt-r2/tools.md | r2-08 | P2 | 嵌入字段与 any 字段 Schema（同 07、10） | 已解决 | 嵌入字段 tools/function_tool.go:186，any 字段 :299；TestStructSchemaFlattensEmbeddedFields、TestStructSchemaLeavesInterfaceFieldsUntyped |
| bug-hunt-r2/tools.md | r2-09 | P3 | 默认 Schema 的函数工具注册失败 | 已解决 | FunctionToolBuilder 对空 Schema 补默认值；TestFunctionToolBuilderWithoutSchemaIsDispatchable |
| bug-hunt-r2/tools.md | r2-10 | P3 | InputValidator 误拒（同 09） | 已解决 | tools/validator.go:171、263-425；TestInputValidatorAcceptsWhatSchemaAllows |
| bug-hunt-r2/tools.md | 存疑1 | 存疑 | 撤销代际重置（同 存疑-1） | 已解决 | tools/pipeline_grants.go:446 损坏记录改以当前纳秒数为代际；TestRevokingCorruptGrantsInvalidatesPendingApproval。P2_P3_FIX.md:201 仍把“tools 撤销代际”列为维持现状，与代码不符 |
| bug-hunt-r2/tools-sub.md | r2-01 | P2 | Inf/NaN（同 05） | 已解决 | tools/compute/calculator_tool.go:83 finite；TestCalculatorsRejectNonFiniteResults |
| bug-hunt-r2/tools-sub.md | r2-02 | P1 | HTTP 大整数（同 02） | 已解决 | tools/http/api_tool.go:307 用 toolargs.ParseValue；TestAPIToolKeepsLargeIntegers |
| bug-hunt-r2/tools-sub.md | r2-03 | P1 | 带路径命令（同 01） | 已解决 | tools/policy/policy.go:125、242 restrictedPrefix；TestRestrictedRuleWithPath |
| bug-hunt-r2/tools-sub.md | r2-04 | P2 | Host 头（同 03） | 已解决 | tools/http/api_tool.go:241 拒绝 Host 头；TestAPITool_RejectsHostHeader |
| bug-hunt-r2/tools-sub.md | r2-05 | P2 | 带 zone 的 IPv6 绕过公网限制 | 已解决 | tools/http/api_tool.go:379 Unmap().WithZone("")；TestRejectNonPublicIgnoresZone |
| bug-hunt-r2/tools-sub.md | r2-06 | P3 | 增加 Deny 规则把拒绝放宽为询问 | 已解决 | tools/policy/policy.go:111-142 unjudged 只收紧不放宽；TestUnjudgeableCommandNeverLoosensDefault |
| bug-hunt-r2/tools-sub.md | r2-07 | P2 | CalculatorOperations（同 04） | 已解决 | tools/compute/calculator_tool.go:251 names()、:322 拒绝未启用运算；TestAdvancedCalculatorTool_OnlyRunsEnabledOperations |
| bug-hunt-r2/tools-sub.md | r2-08 | P2 | 聚合搜索按到达顺序、不稳定排序 | 已解决 | tools/search/search_tool.go:253-273 按引擎配置顺序合并、:311 SliceStable；TestAggregatedSearchKeepsEngineOrderOnTies |
| bug-hunt-r2/tools-sub.md | r2-09 | P2 | 极小指数（同 06） | 已解决 | tools/toolargs/toolargs.go:249 numberRat；TestExtremeExponentsStayCheap；另实测 0e-1000000000、1e±1000000000 均在 0.1ms 内 |
| bug-hunt-r2/tools-sub.md | r2-10 | P2 | workspace_write 恢复（同 08） | 已解决 | tools/taskspace/taskspace.go:186 Reconcile 对无效参数返回未发生，由 Dispatcher 重跑得到同样拒绝；TestDispatcherRecoversInterruptedInvalidWrite |
| bug-hunt-r2/tools-sub.md | r2-11 | P3 | README 清理步骤漏 v2. | 已解决 | tools/spill/README.md:66、README_CN.md:66 已写明 v1./v2. 两种前缀 |
| bug-hunt-r2/tools-sub.md | r2-12 | P3 | 并发 Prune（同 13） | 已解决 | tools/spill/spill.go:260、288 ignoreRemoved；TestConcurrentPrune（-race 通过） |
| bug-hunt-r2/tools-sub.md | r2-13 | P3 | timeout 换算（同 09） | 已解决 | tools/http/api_tool.go:253-256 支持小数，超大值不溢出；TestAPITool_TimeoutArgumentConversion |
| bug-hunt-r2/tools-sub.md | r2-14 | P3 | 静默覆盖模型 Content-Type | 已解决 | tools/http/api_tool.go:272 保留请求的 Content-Type，不匹配时报错；TestAPITool_KeepsRequestedContentType |
| bug-hunt-r2/tools-sub.md | r2-15 | P3 | 无 URL 结果（同 12） | 已解决 | tools/search/search_tool.go:293 空 URL 结果全部保留；TestAggregatedSearchKeepsResultsWithoutURL |
| bug-hunt-r2/tools-sub.md | r2-16 | P3 | 误报全部失败（同 11） | 已解决 | tools/search/search_tool.go:276 仅全部引擎出错才报全部失败；TestAggregatedSearchPartialFailure |
| bug-hunt-r2/tools-sub.md | r2-17 | P3 | 空格连数（同 10） | 已解决 | tools/compute/calculator_tool.go:113 skipSpaces 只在记号间跳过；TestCalculatorTool_WhitespaceHandling、TestEvaluateExpressionEdgeCases |
| bug-hunt-r2/tools-sub.md | r2-18 | P3 | 相对根目录拒绝根内绝对 work_dir | 已解决 | tools/shell/shell_tool.go:285 先取绝对根目录；TestShellTool_RelativeRootDir |
| bug-hunt-r2/tools-sub.md | r2-19 | P3 | 缓存中间件 nil 输入 panic | 已解决 | tools/middleware/caching.go:178；TestCachingPassesNilInputThrough |
| bug-hunt-r2/tools-sub.md | r2-20 | P3 | 文档称不解包 WrappedTool | 已解决 | docs/guides/TOOL_MIDDLEWARE.md:39 与 tools/middleware/README.md 已说明沿 Unwrap() 查找，与 tools/validator.go:58 一致；TestDispatcherAndValidatorUnwrapWrappedTool |
| bug-hunt-r2/tools-sub.md | 存疑 | 存疑 | 168.63.129.16 | 已解决 | tools/http/api_tool.go:337-341、392；TestPublicAddressRejectsReservedRanges、TestPublicAddressRejectsSiteLocal |
| bug-hunt-r2/mcp.md | r2-01 | P2 | 身份变化后持久等待无法恢复 | 已解决 | 可中断工具 Resumable（tools/dispatcher.go:310），身份不符时拒绝本次恢复但保留等待，换回原身份可继续；TestR2DurableResumeAfterRoleChange。mcp/remote/README_CN.md:77 仍写旧行为 |
| bug-hunt-r2/mcp.md | r2-02 | P1 | 恢复值大整数（同 01） | 已解决 | mcp/remote/client.go:519-532 用 UseNumber 从原文重建；TestDurableInputKeepsLargeIntegers |
| bug-hunt-r2/mcp.md | r2-03 | P3 | 非文本错误说明（同 05） | 已解决 | mcp/remote/client.go:553 errorText；TestErrorDetailOutsideText |
| bug-hunt-r2/mcp.md | r2-04 | P3 | 重连后续接缺 Mcp-Param-* | 已解决 | 按文档修复：mcp/remote/input.go:76 godoc、mcp/remote/README_CN.md:75 要求重连后先调用 Tools/ListTools |
| bug-hunt-r2/mcp.md | 存疑 | 存疑 | nil Args | 已解决 | mcp/remote/client.go:421 callTool 把 nil 参数按空对象发送；TestNilArgsSentAsObject |
| bug-hunt-r2/plugin.md | r2-01 | P2 | 宿主优先顺序（同 01、02） | 已解决 | plugin/install.go:328；TestComposeRunsHostRequestAndResponseHooksLast、TestComposeAsksHostFirstWhereFirstDecisionWins |
| bug-hunt-r2/plugin.md | r2-02 | P3 | 同名提示词片段 | 已解决 | plugin/install.go:360 withoutHostNamed；TestComposeHostPromptReplacesSameNamedPluginPrompt |
| bug-hunt-r2/plugin.md | r2-03 | P3 | MaxRecoveries（同 03） | 已解决 | plugin/install.go:420-422；TestComposeIgnoresMaxRecoveriesOfRemovedHooks |
| bug-hunt-r2/plugin.md | 存疑1 | 存疑 | Contribute panic 穿透 Compose | 已解决 | plugin/host.go:197 contributePlugin 捕获 panic；TestComposeTurnsContributePanicIntoError |
| bug-hunt-r2/skills.md | r2-01 | P2 | FIFO 阻塞（同 01） | 已解决 | skills/fs.go:96 打开前 Stat 拒绝非普通文件；TestDiscoverFSRejectsFIFOWithoutOpening |
| bug-hunt-r2/skills.md | r2-02 | P2 | 短批次 ReadDir（同 04） | 已解决 | skills/fs.go:63-86 循环读到 EOF；TestDiscoverFSReadsDirectoriesReturnedInBatches |
| bug-hunt-r2/skills.md | r2-03 | P2 | 悬空链接（同 02） | 已解决 | skills/catalog.go:217 discoverSkill；TestDiscoverRejectsDanglingManifestLink |
| bug-hunt-r2/skills.md | r2-04 | P2 | MaxFileBytes 收紧后误拒（同 03） | 已解决 | skills/parse.go:91 独立预算；TestDiscoverOptionsKeepAliasBudgetIndependentOfFileLimit |
| bug-hunt-r2/skills.md | r2-05 | P3 | ReadReference 绕过快照 | 已解决 | skills/catalog.go:324 对 SKILL.md 返回快照；TestReadReferenceServesManifestFromSnapshot |
| bug-hunt-r2/skills.md | r2-06 | P3 | 来源标签改写（同 05） | 已解决 | skills/fs.go sourcePath 不改写标签；TestDiscoverFSKeepsSourceLabelVerbatim |
| bug-hunt-r2/skills.md | 存疑 S1 | 存疑 | Select 经链接读到其他技能 | 有意不改 | skills/catalog.go:265 Select 的 godoc 写明 fs.FS 内链接例外；P2_P3_FIX.md“只补文档”一节，理由成立 |

## 附注（不计入条数）

| 级别 | 问题 | 证据 |
|---|---|---|
| P3 | 移交项仍在：开启 ToolErrorFeedback 时，工具成功返回 NaN、通道等无法编码的值，仍直接结束回合 | builder/tool_events.go:332-335；实测 tmp-tools/goagent/builder/zz_test.go：`json: unsupported value: NaN` |
| 边界 | 移交项现状：Reconcile 返回永久性错误时每次恢复都失败 | core/durable/operation.go:443-448；godoc 写明“返回错误则记录不变”，读码 |
| P3 | 文档过期：称等待期间角色变化后“该操作需宿主处理”；代码是拒绝本次恢复但保留等待，换回原身份即可继续（client.go:227-228 godoc） | mcp/remote/README.md:77、README_CN.md:77 |
| P3 | 方案文档把“tools 撤销代际”列为维持现状，代码已修 | docs/design/P2_P3_FIX.md:201；tools/pipeline_grants.go:446 |
