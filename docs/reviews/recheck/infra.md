# infra 组复核明细

代码：goagent 3ac8cb77。未写“实测”或“读码”的，为读码加所列测试通过（go test -race，全部通过）。bug-hunt/ci.md 不存在。

合计 115 条：已解决 109，未解决 2，不成立 3，部分解决 1。两轮重复的问题各计一行；D01–D20 为本组给文档表项的临时编号，表中的 testing/README 与 MULTI_AGENT_PATTERNS 已计入模块明细。

| 来源文件 | 编号 | 级别 | 标题 | 判定 | 证据 |
|---|---|---|---|---|---|
| bug-hunt/scripts.md | scripts-01 | P2 | create_release.sh 停在导入层级检查 | 已解决 | scripts/create_release.sh:122；TestCreateReleasePushesTagFromMaster、TestCreateReleaseShowsLayeringFailure |
| bug-hunt/scripts.md | scripts-02 | P2 | 删整个稳定包时兼容检查通过 | 已解决 | scripts/check_api_compat.sh:18-45（基线与当前清单并集、识别 package removed）；TestAPICompatCheckCoversDelistedPackages |
| bug-hunt/scripts.md | scripts-03 | P2 | 未运行/崩溃的示例计为通过 | 已解决 | scripts/verify_all_examples.sh:11；TestVerifyAllExamplesReportsRealOutcome |
| bug-hunt/scripts.md | scripts-04 | P3 | macOS 预发布序号总为 1 | 已解决 | scripts/create_release.sh:63；TestCreateReleaseNumbersPrereleases |
| bug-hunt/scripts.md | scripts-05 | P3 | 缺比较链接时静默失败 | 已解决 | scripts/finalize_changelog.sh:27；TestFinalizeChangelogExplainsMissingCompareLink |
| bug-hunt/scripts.md | 移交1 | - | ci.yml 以 HEAD^1 为归档检查基线 | 已解决 | .github/workflows/ci.yml:160；TestCIArchiveCheckCoversWholePush |
| bug-hunt/scripts.md | 移交2 | - | 归档分支合并并删除后重跑 auto-tag 再次推出同名分支 | 未解决 | auto-tag.yml:422 仅查远端分支是否存在，分支删除后不拦；gate 只挡完整重跑，单独重跑 auto-tag 作业仍会再推。后果只是多一个无用分支。读码 |
| bug-hunt/testing.md | testing-01 | P2 | 重放丢失轮次图片 | 已解决 | testing/replay/replay.go:97、:128；TestReplayTurnWithImages |
| bug-hunt/testing.md | testing-02 | P2 | MockLLM 流式改写结束原因、丢模型名与用量 | 已解决 | testing/mocks/mock_llm.go:146、:159；TestMockLLMClientStreamKeepsResponseMetadata、TestMockLLMClientStreamReportsUsageFields |
| bug-hunt/testing.md | testing-03 | P2 | 契约套件不检查工具调用所在块 | 已解决 | testing/llmtest/contract.go:130；TestCheckToolCallStreamMatchesToolLoop |
| bug-hunt/testing.md | testing-04 | P2 | MockStore 命名空间用 / 拼接会碰撞 | 已解决 | testing/mocks/mock_store.go:26（改用 memory.Store）；TestMockStoreBehavesLikeMemoryStore |
| bug-hunt/testing.md | testing-05 | P2 | MockStore 保存并返回内部引用 | 已解决 | 同上，memory.Store 快照语义 |
| bug-hunt/testing.md | testing-06 | P2 | MockStore.Search 忽略元数据过滤 | 已解决 | testing/mocks/mock_store.go 的 Search（剔除 prefix/limit 后交 inner.Search） |
| bug-hunt/testing.md | testing-07 | P2 | MockStore.Get 错误类别不是 NotFound | 已解决 | testing/mocks/mock_store.go 的 Get 直接返回 inner 错误；TestMockStoreBehavesLikeMemoryStore |
| bug-hunt/testing.md | testing-08 | P3 | 请求历史与外部共享 | 已解决 | testing/mocks/scripted_client.go:156；TestScriptedClientRespondAndDeepCopiedHistory、TestMockLLMClientHistoryIsIndependent |
| bug-hunt/testing.md | testing-09 | P3 | 持锁调用回调死锁 | 已解决 | testing/mocks/mock_tools.go:196、scripted_client.go:112；TestMockToolExecutorCallbackCanReadCallCount、TestScriptedClientMatchCanReadClientState |
| bug-hunt/testing.md | testing-10 | P3 | 三个 Reset 不清自定义行为 | 已解决 | mock_tools.go:112、:257，mock_llm.go:176、:203；TestMockToolResetRestoresDefaultBehavior |
| bug-hunt/testing.md | testing-11 | P3 | SetFunctionResponse 不起作用 | 已解决 | testing/mocks/mock_llm.go:71；TestMockLLMClientFunctionResponseAppearsInReply |
| bug-hunt/testing.md | testing-12 | P3 | ScriptedClient 增量块无累计内容 | 已解决 | testing/mocks/scripted_client.go:133 replyStream；TestScriptedClientChunksCarryCumulativeContent |
| bug-hunt/testing.md | testing-13 | P3 | panictest 误判已恢复的 panic | 已解决 | testing/panictest/panictest.go:24-36；TestRunAcceptsRecoveredPanicInOutput |
| bug-hunt/testing.md | testing-14 | P3 | 重放对失败操作的分歧判断有误 | 已解决 | testing/replay/replay.go:222、:314-340；TestRecordedFailureIsReplayedWithoutRetry、TestRetryMatchingRecordResumesReplay |
| bug-hunt/testing.md | testing-15 | P3 | README Harness 示例不能编译 | 已解决 | testing/README.md（读码核对） |
| bug-hunt/testing.md | S1 | 存疑 | 重放不带长期记忆绑定 | 不成立 | 召回写入操作日志 memory/recall、memory/use/N（builder/memory_recall.go:44、:64），重放取日志值。读码 |
| bug-hunt/devtools.md | devtools-01 | P3 | Writer panic 后未写事件不计 Dropped | 已解决 | devtools/recorder.go:99-125；TestRecorderCountsEventsLostToWriterPanic |
| bug-hunt/devtools.md | devtools-02 | P3 | 拒收 events_dropped 时丢上游丢弃数 | 已解决 | devtools/recorder.go:95；TestRecorderKeepsUpstreamDropCountOfRejectedSummary |
| bug-hunt/evaluation.md | evaluation-01 | P2 | 温度 0 被换成默认温度 | 已解决 | evaluation/budget.go:75；TestBudgetZeroTemperatureOverridesClientDefault |
| bug-hunt/evaluation.md | evaluation-02 | P2 | Meter 使推理模型请求被拒 | 已解决 | evaluation/agentbench/meter.go:69-78；TestRunEvaluatesReasoningModels |
| bug-hunt/evaluation.md | evaluation-03 | P3 | 用量入账晚于转发 | 已解决 | evaluation/agentbench/meter.go:161、:178；TestMeterRecordsUsageBeforeForwardingIt |
| bug-hunt/evaluation.md | evaluation-04 | P3 | 标准答案带空白永远判错 | 已解决 | evaluation/agentbench/run.go:209、:213；TestAnswerComparisonIgnoresSurroundingSpaceOnBothSides |
| bug-hunt/evaluation.md | evaluation-05 | P3 | 对比脚本超时不留失败记录 | 已解决 | evaluation/frameworkbench/run_comparison.py:80-90；test_statistics.py FailureRetentionTest（已跑通过） |
| bug-hunt/evaluation.md | 移交 | - | builder 裸工具不做参数校验 | 不成立 | 参数校验是 Dispatcher 的职责，tools/README_CN.md:93；另见 docs/design/BARE_TOOL_CALL_GUARD.md |
| bug-hunt/examples.md | examples-01 | P2 | 账本不比较金额，跳过审核 | 已解决 | examples/multi-agent-patterns/main.go:327；TestRefundRejectsSecondProposalWithDifferentAmount |
| bug-hunt/examples.md | examples-02 | P2 | Anthropic 示例自定义端点只部分生效 | 已解决 | examples/llm/anthropic/main.go:47；TestExamplesShareCustomEndpointAndReportFailures |
| bug-hunt/examples.md | examples-03 | P3 | 缺有效金额时自动退款 | 已解决 | TestRefundRejectsInvalidProposal |
| bug-hunt/examples.md | examples-04 | P3 | 测试不检查场景结果 | 已解决 | examples/multi-agent-patterns/main_test.go:75（全文比对输出） |
| bug-hunt-r2/ci.md | ci-r2-01 | P1 | 预发布 tag 后跳过正式版、绕过 v1 手动指定 | 已解决 | .github/workflows/auto-tag.yml:107、:143-150；TestAutoTagVersion |
| bug-hunt-r2/ci.md | ci-r2-02 | P2 | 破坏性变更按 patch 发布 | 部分解决 | auto-tag.yml:180-219。原触发条件（带标签、标题 fix/refactor）已修，TestAutoTagVersion 覆盖。残余见最终说明：feat 标题只升 minor；归档未合并时在旧标题下加条目仍为 patch。实测 |
| bug-hunt-r2/ci.md | ci-r2-03 | P2 | 重跑旧作业会发更低版本 | 已解决 | auto-tag.yml:147、:241-246；TestAutoTagRerunSkipsCommitReleasedLater |
| bug-hunt-r2/ci.md | ci-r2-04 | P3 | 排队运行被顶替 | 已解决 | auto-tag.yml:33 queue: max；TestAutoTagQueuesAllRuns（只查配置；线上排队未实测） |
| bug-hunt-r2/ci.md | ci-r2-05 | P3 | 手动派发缺分支条件 | 已解决 | auto-tag.yml:95、:101；TestAutoTagGateRequiresCIOnMaster |
| bug-hunt-r2/ci.md | ci-r2-06 | P3 | 自动升 v2 产出不可用版本 | 已解决 | auto-tag.yml:303-310；TestAutoTagVersion（手动脚本打 tag 无此检查） |
| bug-hunt-r2/ci.md | ci-r2-07 | P3 | tag 说明丢失标题 | 已解决 | auto-tag.yml 的 --cleanup=whitespace；TestAutoTagKeepsNoteHeadings |
| bug-hunt-r2/ci.md | ci-r2-08 | P3 | Release 正文把泛型调用改成链接 | 已解决 | .github/workflows/release.yml:120；TestReleaseNotesRewriteOnlyMarkdownLinks |
| bug-hunt-r2/ci.md | ci-r2-09 | P3 | nightly 在全部包重跑同名测试 | 已解决 | TestNightlyRerunsOnlyFailedPackages |
| bug-hunt-r2/ci.md | ci-r2-10 | P3 | 任意分支 nightly 会关 master issue | 已解决 | .github/workflows/nightly.yml:109、:151；TestNightlyIssueTracksMasterOnly |
| bug-hunt-r2/ci.md | ci-r2-11 | P3 | Makefile 使用 &> | 已解决 | TestMakeMockReportsMissingMockgen |
| bug-hunt-r2/ci.md | ci-r2-12 | P3 | 固定的 lint 版本不生效 | 已解决 | Makefile:159、:170；TestMakeLintUsesPinnedVersion、TestMakeSecurityUsesPinnedVersion |
| bug-hunt-r2/ci.md | ci-r2-13 | P3 | 一次推多个提交漏检归档 | 已解决 | ci.yml:160；TestCIArchiveCheckCoversWholePush |
| bug-hunt-r2/ci.md | ci-r2-14 | P3 | 汇总的 Bump Type 不符 | 已解决 | auto-tag.yml 汇总改用 calc-version 的 bump_type（读码） |
| bug-hunt-r2/ci.md | ci-r2-15 | P3 | 发版与工作流文档不符 | 已解决 | .github/RELEASE.md、.github/workflows/README.md（读码） |
| bug-hunt-r2/ci.md | 存疑1 | 存疑 | fork 运行顶替排队发版 | 已解决 | queue: max 下不再顶替（auto-tag.yml:33）；线上未实测 |
| bug-hunt-r2/ci.md | 移交1 | - | create_release.sh 要求 main 分支 | 已解决 | TestCreateReleasePushesTagFromMaster |
| bug-hunt-r2/ci.md | 移交2 | - | create_release.sh 调用不存在的脚本 | 已解决 | scripts/create_release.sh:122 |
| bug-hunt-r2/ci.md | 移交3 | - | grep -oP 不支持 macOS | 已解决 | scripts/create_release.sh:63 |
| bug-hunt-r2/scripts.md | scripts-r2-01 | P2 | create_release.sh 引用不存在的路径 | 已解决 | 同 scripts-01 |
| bug-hunt-r2/scripts.md | scripts-r2-02 | P2 | 清单删行后兼容门禁漏报 | 已解决 | 同 scripts-02 |
| bug-hunt-r2/scripts.md | scripts-r2-03 | P2 | 缺 timeout 时误判通过 | 已解决 | 同 scripts-03 |
| bug-hunt-r2/scripts.md | scripts-r2-04 | P3 | macOS 预发布序号 | 已解决 | 同 scripts-04 |
| bug-hunt-r2/scripts.md | scripts-r2-05 | P3 | 认错主分支、放行未推送提交 | 已解决 | scripts/create_release.sh:101；TestCreateReleaseRejectsUnpushedCommit |
| bug-hunt-r2/scripts.md | scripts-r2-06 | P3 | 推送失败后被本地标签挡住 | 已解决 | scripts/create_release.sh:183；TestCreateReleaseCanRetryAfterPushFailure |
| bug-hunt-r2/scripts.md | 存疑 | 存疑 | apicheck 不查测试文件的导入 | 不成立 | docs/architecture/IMPORT_LAYERING.md:5 写明规则只约束非测试代码 |
| bug-hunt-r2/testing.md | testing-r2-01 | P2 | 重放实跑记录为失败的内层操作 | 已解决 | 同 testing-14 |
| bug-hunt-r2/testing.md | testing-r2-02 | P2 | 带图片轮次重放失败 | 已解决 | 同 testing-01 |
| bug-hunt-r2/testing.md | testing-r2-03 | P3 | 重放丢失输入来源 | 已解决 | testing/replay/replay.go:160；TestReplayKeepsInputOrigin |
| bug-hunt-r2/testing.md | testing-r2-04 | P2 | 契约放行 Agent 拒绝的流 | 已解决 | 同 testing-03 |
| bug-hunt-r2/testing.md | testing-r2-05 | P2 | 取消契约漏检泄漏 | 已解决 | testing/llmtest/contract.go:110；TestCheckCanceledStreamDetectsBlockedProducer |
| bug-hunt-r2/testing.md | testing-r2-06 | P2 | MockStore 内部引用 | 已解决 | 同 testing-05 |
| bug-hunt-r2/testing.md | testing-r2-07 | P2 | MockStore.Search 过滤 | 已解决 | 同 testing-06 |
| bug-hunt-r2/testing.md | testing-r2-08 | P2 | MockLLM 流式丢字段 | 已解决 | 同 testing-02 |
| bug-hunt-r2/testing.md | testing-r2-09 | P2 | MockStore 命名空间碰撞 | 已解决 | 同 testing-04 |
| bug-hunt-r2/testing.md | testing-r2-10 | P2 | MockStore 错误与取消行为 | 已解决 | 同 testing-07；ctx 透传给 memory.Store |
| bug-hunt-r2/testing.md | testing-r2-11 | P3 | 请求历史仍共享 | 已解决 | 同 testing-08 |
| bug-hunt-r2/testing.md | testing-r2-12 | P3 | Match panic 后永久持锁 | 已解决 | testing/mocks/scripted_client.go:112；TestScriptedClientStaysUsableAfterMatchPanics |
| bug-hunt-r2/testing.md | testing-r2-13 | P3 | MockToolExecutor 持锁回调 | 已解决 | 同 testing-09 |
| bug-hunt-r2/testing.md | testing-r2-14 | P3 | SetFunctionResponse 与 Reset | 已解决 | 同 testing-10、11；TestMockStreamingLLMClientResetClearsChunks |
| bug-hunt-r2/testing.md | testing-r2-15 | P3 | panictest 误判 | 已解决 | 同 testing-13 |
| bug-hunt-r2/testing.md | testing-r2-16 | P3 | README 示例不能编译 | 已解决 | 同 testing-15 |
| bug-hunt-r2/devtools.md | devtools-r2-01 | P3 | Writer panic 不计 Dropped | 已解决 | 同 devtools-01 |
| bug-hunt-r2/devtools.md | devtools-r2-02 | P3 | 丢弃数量丢失 | 已解决 | 同 devtools-02 |
| bug-hunt-r2/evaluation.md | evaluation-r2-01 | P2 | 温度 0 不生效 | 已解决 | 同 evaluation-01 |
| bug-hunt-r2/evaluation.md | evaluation-r2-02 | P2 | 关闭连接后才记用量 | 已解决 | 同 evaluation-03 |
| bug-hunt-r2/evaluation.md | evaluation-r2-03 | P3 | 答案带空白判失败 | 已解决 | 同 evaluation-04 |
| bug-hunt-r2/evaluation.md | evaluation-r2-04 | P3 | Meter 改写大整数 | 已解决 | evaluation/agentbench/meter.go:61；TestMeterForwardsOtherFieldsVerbatim |
| bug-hunt-r2/evaluation.md | evaluation-r2-05 | P3 | 丢弃缓存与推理 Token | 已解决 | meter.go:136-139；TestMeterReadsCachedAndReasoningTokenDetails |
| bug-hunt-r2/evaluation.md | evaluation-r2-06 | P3 | goagent_dirty 总为 true | 已解决 | evaluation/agentbench/cmd/stress/main.go:105-106；TestManifestRecordsRepositoryStateBeforeWritingOutputs |
| bug-hunt-r2/evaluation.md | evaluation-r2-07 | P3 | 对比脚本不留失败记录 | 已解决 | 同 evaluation-05 |
| bug-hunt-r2/evaluation.md | evaluation-r2-08 | P3 | peak_rss_bytes 小 1024 倍 | 已解决 | evaluation/frameworkbench/python_runner.py:214（读码） |
| bug-hunt-r2/evaluation.md | S1 | 存疑 | ScoreRetrieval 重复 ID 占名额 | 已解决 | evaluation/retrieval.go:26-40；TestMetricsPenalizeWrongAndMissingEvidence |
| bug-hunt-r2/evaluation.md | S2 | 存疑 | BudgetClient 等锁不响应取消 | 已解决 | evaluation/budget.go:43-51；TestBudgetWaitHonorsContext |
| bug-hunt-r2/examples.md | examples-r2-01 | P2 | gemini-verify 不检查用量 | 已解决 | examples/llm/gemini-verify/main.go:208；TestMissingStreamUsageFailsVerification |
| bug-hunt-r2/examples.md | examples-r2-02 | P2 | Anthropic 自定义端点 | 已解决 | 同 examples-02 |
| bug-hunt-r2/examples.md | examples-r2-03 | P3 | 全部失败仍以 0 退出 | 已解决 | examples/llm/anthropic/main.go:16-23；TestExamplesShareCustomEndpointAndReportFailures |
| bug-hunt-r2/examples.md | examples-r2-04 | P3 | 审核输入不严格解码 | 已解决 | examples/multi-agent-patterns/main.go:336、:400、:409；TestRefundReviewInputValidation |
| bug-hunt-r2/examples.md | examples-r2-05 | P3 | 缺金额时跳过审核 | 已解决 | 同 examples-03 |
| bug-hunt-r2/examples.md | 移交 | 文档 | MULTI_AGENT_PATTERNS 引用不存在的目录 | 未解决 | docs/guides/MULTI_AGENT_PATTERNS.md:9 与 _CN.md:9 仍写 examples/advanced/multi-agent-*，本仓库无此目录（在 goagent-examples 的 advanced/ 下） |
| BUG_HUNT_REPORT / R2_REPORT 过期文档表 | D01 | 文档 | GRAPH_TAINT_G03.md 自相矛盾 | 已解决 | docs/design/GRAPH_TAINT_G03.md:17、:112-146 已统一为单调累计 |
| BUG_HUNT_REPORT / R2_REPORT 过期文档表 | D02 | 文档 | CACHING_GUIDE 两版、cache/README 的 ttl<=0 | 已解决 | docs/guides/CACHING_GUIDE.md:16、CACHING_GUIDE_CN.md:16、cache/README.md:39 |
| BUG_HUNT_REPORT / R2_REPORT 过期文档表 | D03 | 文档 | CONSTANTS_MIGRATION 重发常量 | 已解决 | docs/guides/CONSTANTS_MIGRATION.md:102 与中文版 |
| BUG_HUNT_REPORT / R2_REPORT 过期文档表 | D04 | 文档 | TASK_WORKSPACE.md 提交超时 | 已解决 | docs/design/TASK_WORKSPACE.md |
| BUG_HUNT_REPORT / R2_REPORT 过期文档表 | D05 | 文档 | llm/providers/README 超时与推理 | 已解决 | llm/providers/README.md:57、:60 与中文版 |
| BUG_HUNT_REPORT / R2_REPORT 过期文档表 | D06 | 文档 | store/README 描述不存在的接口 | 已解决 | store/README.md |
| BUG_HUNT_REPORT / R2_REPORT 过期文档表 | D07 | 文档 | scripts/README、workflows/README 手动发版脚本 | 已解决 | 脚本已可用，说法成立（.github/workflows/README.md:343） |
| BUG_HUNT_REPORT / R2_REPORT 过期文档表 | D08 | 文档 | MEMORY_G2_DERIVATION 三处矛盾 | 已解决 | docs/design/MEMORY_G2_DERIVATION.md:189、:478 均注明以第 14 节为准 |
| BUG_HUNT_REPORT / R2_REPORT 过期文档表 | D09 | 文档 | MESSAGE_KIND_R1_1.md:275 | 已解决 | docs/design/MESSAGE_KIND_R1_1.md:275 |
| BUG_HUNT_REPORT / R2_REPORT 过期文档表 | D10 | 文档 | MIDDLEWARE_API 与 core/middleware README 矛盾 | 已解决 | core/middleware/README.md:69 与中文版已改为与 API 文档一致 |
| BUG_HUNT_REPORT / R2_REPORT 过期文档表 | D11 | 文档 | TOOL_API.md:27 Validate 前提 | 已解决 | docs/api/TOOL_API.md |
| BUG_HUNT_REPORT / R2_REPORT 过期文档表 | D12 | 文档 | PROTOCOL_ADAPTERS 的 a2a-go 版本 | 已解决 | docs/guides/PROTOCOL_ADAPTERS.md:33 与 go.mod:8 均为 v2.9.0 |
| BUG_HUNT_REPORT / R2_REPORT 过期文档表 | D13 | 文档 | CACHING_GUIDE_CN.md:37 容量限制 | 已解决 | docs/guides/CACHING_GUIDE_CN.md:37 |
| BUG_HUNT_REPORT / R2_REPORT 过期文档表 | D14 | 文档 | COMPATIBILITY_CLEANUP_CN.md:87 容量 | 已解决 | docs/guides/COMPATIBILITY_CLEANUP_CN.md 通用缓存节写明 WithMaxEntries |
| BUG_HUNT_REPORT / R2_REPORT 过期文档表 | D15 | 文档 | httpclient/README.md:69 写到 stderr | 已解决 | utils/httpclient/README.md 日志脱敏节 |
| BUG_HUNT_REPORT / R2_REPORT 过期文档表 | D16 | 文档 | interfaces/README 的 Validate 前提 | 已解决 | interfaces/README.md:29 |
| BUG_HUNT_REPORT / R2_REPORT 过期文档表 | D17 | 文档 | CHANGELOG 不会误读（六十进制） | 已解决 | codec/yaml/yaml.go:246 对六十进制写法加引号，说法成立（读码） |
| BUG_HUNT_REPORT / R2_REPORT 过期文档表 | D18 | 文档 | constants 两份 README 文件清单 | 已解决 | constants/README.md:9-27 与目录逐项一致 |
| BUG_HUNT_REPORT / R2_REPORT 过期文档表 | D19 | 文档 | observability README 分布式示例未结束 span | 已解决 | observability/README.md:100、:104 |
| BUG_HUNT_REPORT / R2_REPORT 过期文档表 | D20 | 文档 | dispatcher.go 自报中危 godoc | 已解决 | tools/dispatcher.go:138-141 与 :345-347 一致 |
