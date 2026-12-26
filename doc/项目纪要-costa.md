# costa · 项目纪要

- 项目目标：维护 `github.com/kart-io/goagent` Go Agent 执行内核
- 约束：遵循仓库 CLAUDE.md（导入分层、零兼容层、宿主拥有资源、双语文档）

## 当前状态
- ✅ 已完成：12-25-2026 完成「未推送 15 个提交 vs 审计文档」一致性核对（只读，未改产物）
- ▶️ 进行中：
- ⏸️ 待办：E-04 待用户决定；H-10（examples 依赖 harness v0.1.0）；新会话继续分析——审计文档中无「当前代码状态」标注的条目（G-12/G-22、D-07/D-10、K-05/K-09/K-17、H-02~H-13、E-03~E-05 等）仍未处理；夜间构建 issue #72 待下次定时运行确认关闭
- ❓ 待确认（已回写，12-25-2026）：审计文档 `docs/reviews/GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md` 是否回写「已修复」状态（现状：未推送提交修了约 50 项，文档仍按 v0.80.0 快照描述为未修复）

## 决策记录（实时维护）
- [12-26-2026 09:51:19] 补充设计文档并将 Completion 纳入 plan｜背景：用户对“补充什么”答「1，22」，我理解为选项 1（分析写成 docs/design 中文设计文档并回写 EXECUTION_CONTRACT）与选项 2（Completion 纳入计划摘要，破坏性变更）；CHANGELOG 此前曾有意把「Completion 不进计划摘要」写成文档化行为｜结论：计划只在 Completion 非零值时才把它并入摘要，使默认策略的在途运行不受影响；改 Completion 须配 MigrationCompatible 规则放行；须同步改 TestDurableParallelCompletionChangeOnResume 与新增测试、写 CHANGELOG｜结果：已落地——计划摘要新增 Completions（仅非零值，默认策略摘要与改动前逐字节一致，由测试用 HEAD 实现算出的摘要固定）；旧测试 TestDurableParallelCompletionChangeOnResume 改为「无规则被拒、有规则放行」；新增 docs/design/CHECKPOINT_DESIGN.md，并回写 NATIVE_ORCHESTRATION/MULTI_AGENT_PATTERNS（中英）、workflow/README（中英）、parallel.go godoc、CHANGELOG；全量 go test -race、vet、lint、verify_imports、check_api_compat 通过；后续若有宿主在用非默认 Completion 的在途运行，升级后需声明 MigrationCompatible 规则（FromPlan 固定旧摘要）｜来源：用户（答复含歧义，AI 作出上述理解）
- [12-26-2026 09:38:22] checkpoint 设计验证测试｜背景：用户要求为 checkpoint/并行/迁移的分析结论写场景测试｜结论：新增 `workflow/durable_design_scenarios_test.go`（6 项）与 `core/durable/runner_plan_scope_test.go`（1 项），全部通过且经 3 处变异验证；这些测试固定「现状行为」而非期望行为：①Completion 不进计划摘要，放宽策略后未启动分支被跳过；②并行每个分支落定整体重写父快照，总写入量二次增长；③Runner 计划不覆盖步骤函数体；④Snapshot 只读路径每次重新迁移、TransformState 必须纯；⑤compatible 迁移变换并行 Inputs/Outputs，breaking 拒绝并行检查点。未改任何产品代码；若日后把 Completion 纳入 plan，须同步改测试①并写 CHANGELOG｜来源：用户
- [12-26-2026 08:43:48] 清理 harness#21 遗留｜背景：#21 已合并，用户当次明确许可删除｜结论：已删工作树 harness-v0821，远端分支 chore/goagent-v0.80.0、chore/goagent-v0.82.1、feat/h02-persist-changes（#15 已关闭未合并，末提交 e2d8ad89，需要时可凭此 sha 恢复）；codex 工作树与 feat/agent-system-20261122 保留｜来源：用户
- [12-26-2026 08:43:02] 合并 harness#21｜背景：#21 升级 goagent v0.82.1，CI（Test、API 兼容检查）全绿，用户当次明确许可合并｜结论：已 squash 合并为 12c0de38；harness main 现依赖 goagent v0.82.1，规划/审查角色工具声明为只读；临时工作树 harness-v0821 待清理（删除需另行许可）｜来源：用户
- [12-26-2026 00:38:25] harness#12 关闭，改由 harness#21 升级到 goagent v0.82.1（未合并）｜背景：用户答「需要」；#12 含 effects/background 锁上下文适配，不能丢，故以其分支为基础合并 main 再升版本，而非重做｜结论：升到 v0.82.1 暴露 16 个测试失败，均为 v0.82 行为变化所致而非 bug：①远端 MCP 工具默认 DangerHigh（G-17），宿主须 MetadataOverrides 确认或提供审批人；②持久执行非只读工具须带 CallID（D-04）；③Agent 终身绑定会话（K-15），角色工厂须用 tools.WithSessionID 绑定角色会话；④纯对话操作 ID model/answer/0→model/turn/0（K-01），召回记录缺失现表现为 ErrReplayOnly；⑤规划/审查角色工具在 planning/agent.go 显式声明只读（行为变更，与文档“工厂只提供只读工具”一致）；CHANGELOG 已写升级说明；本地 vet/race/lint/api-compat 通过，integration/postgres 交 CI；合并后须回写（H-09 已合并无需），临时工作树新增 harness-v0821｜来源：用户
- [12-26-2026 00:26:30] 剩余问题复核与处理｜背景：用户要求处理仍存在的问题｜结论：①issue #72 已关闭，夜间构建 12-25 转绿，无需再做；②`TestLockFileWaiterOnRemovedFileRetries` 改为只断言互斥不变量、不依赖 B 打开锁文件的时机（race ×100 通过，消除时序误报）；注意 flock 每次轮询按路径重开文件，陈旧 inode 窗口极小，端到端测试无法稳定复现，该路径仍由 TestLockCurrent 覆盖，本次未增加检测力；③仍待用户：master 分支保护（需 admin）、harness#12（goagent v0.80.0 升级，早于当前已发 v0.82.1）、contrib#23（practical-readme）两个未合并 PR 的去留、`feat/h02-persist-changes` 分支删除；④不排期：K-05/K-09/K-17/D-07/E-05（无实际需求）、harness sshsandbox 与 eval/swebench 覆盖率低（需 SSH/Docker 环境）、H-10 的 preset 示例｜来源：AI
- [12-26-2026 00:18:54] master 分支保护未能启用｜背景：用户要求启用；当前 gh 凭据对 kart-io/goagent 只有 push 权限（admin=false），分支保护与 ruleset 需要 admin；尚无任何保护（API 404）｜结论：未改任何仓库设置；已向用户给出建议配置，待有 admin 权限的人（或授予本凭据 admin）操作；启用后直接推 master 将被拒，纪要等需走分支+PR（或设置允许管理员绕过）｜来源：AI
- [12-26-2026 00:17:55] 已清理已合并分支与临时工作树｜背景：用户明确许可｜结论：删除本会话所建且 PR 已合并的 10 个远端分支（harness 7、contrib 2、examples 1）及对应本地分支，移除 scratchpad 下 10 个临时工作树；保留：harness `feat/h02-persist-changes`（#15 关闭未合并）、`chore/goagent-v0.80.0`（#12 未合并）、contrib `docs/practical-readme`（#23 未合并）、`feat/agent-system-20261122` 及 ~/.codex 等非本会话创建的工作树；删分支后 tag v0.1.0 不受影响｜来源：用户
- [12-26-2026 00:13:48] examples#11 已合并｜背景：用户明确要求合并｜结论：squash 合并（`bfccf682`，CI 全绿）；审计文档 H-10 回写为部分修复（planning 已有外部消费方，preset 仍无）；H-10 的 preset 部分待补｜来源：用户
- [12-26-2026 00:02:44] H-10 已提 PR（未合并）｜背景：用户要求 examples 依赖 harness v0.1.0｜结论：examples#11（go.mod 加 goagent-harness v0.1.0；新增 orchestration/harness-planning，离线、不调模型，覆盖 planning 的计划确认门/证据引用/持久续接，3 个测试，变异检查已验证；本地 GOWORK=off 全量 race 测试、vet、lint 通过）；未走 preset（需真实模型与沙箱），该部分仍待补；合并后回写审计文档 H-10；临时工作树新增 examples-h10、harness-cl｜来源：用户
- [12-25-2026 23:41:33] harness CHANGELOG 归入 v0.1.0｜背景：用户答「需要」｜结论：harness#20 已按用户许可 squash 合并（CI 全绿），CHANGELOG 与 v0.1.0 tag 已对齐；文档同步完成｜来源：用户
- [12-25-2026 23:40:40] harness 首个 tag v0.1.0 已打｜背景：用户明确要求执行首个 tag，H-10、H-07 兼容检查都等它｜结论：在 origin/main `17411c7`（CI 全绿）上打附注 tag `v0.1.0` 并推送，proxy.golang.org 已可解析；`check_api_compat.sh` 以 v0.1.0 为基线跑通（无不兼容变更），H-07 检查从此生效；版本号用 v0.1.0（pre-1.0，依赖 goagent v0.79.1）；harness CHANGELOG「未发布」未改写为 v0.1.0 节（需 PR 合并，未获许可）；H-10（examples 改依赖 harness tag）仍未做｜来源：用户
- [12-25-2026 23:09:24] O-04 采用「实现 Observer 指标」｜背景：用户选择实现而非删除｜结论：新增 `observability.ObserverMetrics`（宿主提供 Registerer，有界标签，仅新增 API）；旧的 `GetMetrics`/`Record*` 保留（删除是破坏性且用户未要求），README 已标明区别；go.mod 因测试读取指标直接依赖 `prometheus/client_model`（原为间接）；未用 testutil（会引入 godebug 新依赖）｜来源：用户
- [12-25-2026 23:04:07] harness#19、contrib#39 已合并｜背景：用户答「需要」｜结论：squash 合并（`17411c75`、`67677dd1`），审计文档 H-09/H-11/H-12 已回写；剩余待决：H-10（等首个 harness tag）、O-04（实现或删除）、首个 harness tag、master 分支保护、清理分支与工作树｜来源：用户
- [12-25-2026 23:03:09] 其余 P3 条目处理｜背景：用户要求处理审计文档其余 P3 项｜结论：已开 PR 未合并——harness#19（H-11 文档、H-12 审批附 ArgsBytes/ArgsDigest，CI 绿）、contrib#39（H-09 全部 18 个模块升到 goagent v0.82.1，适配 Store.Lock 新签名，并把联调作业固定的 goagent 提交从 v0.80.0 改为 v0.82.1，CI 全绿）；未做——H-10（examples 依赖 harness，而 harness 无 tag，待首个 tag）、O-04（实现 Observer 指标或删除未接入部分，需用户选；删除是破坏性）、K-05/K-09/K-17/D-07/E-05（按审计结论出现需求再做，不排期）；合并后回写审计文档 H-09/H-11/H-12；临时工作树新增 harness-h11、contrib-h09｜来源：AI
- [12-25-2026 22:46:04] harness#18 已合并｜背景：用户明确要求合并｜结论：squash 合并（`37a5d70c`），H-03/H-04/H-05 已回写审计文档；状态版本升 planning-state-v2，升级前须跑完在途持久运行｜来源：用户
- [12-25-2026 21:56:35] E-04 选项 2 已落地｜背景：gosec 全量扫描 41 条，其中仅 1 条受控（openai_stream.go G104），其余在被忽略的本地 `.claude/`，CI 不扫｜结论：修掉该条并去掉 -no-fail，上传 SARIF 步骤加 if: always()；本地 `gosec -exclude-dir=.claude` 修复前 1 条、修复后 0；分支保护未配置；gosec 仅在 PR 工作流运行，master 推送不会验证，下个 PR 首次验证｜来源：用户
- [12-25-2026 21:44:05] E-04 选项 2｜背景：用户答「2」，我理解为 E-04 的选项 2（只去掉 gosec `-no-fail`，不开分支保护）；未回答是否合并 harness#18｜结论：去掉 -no-fail 使扫描失败可见，不改分支保护设置；去掉前须先清掉既有告警，否则 CI 变红；#18 仍未合并｜来源：用户
- [12-25-2026 21:43:18] H-03/H-04/H-05 已实现并开 PR（未合并）｜背景：用户选方案 A｜结论：harness#18（CI 绿）：confirm_plan 节点、宿主修订稿、Member.Reworkable 返工一次；状态版本升 planning-state-v2（升级前须跑完在途持久运行）；与承诺的差异：ReviewNotes 含限长（256 字节）的审查原因文本，标注为不可信提示，未做「完全不传自由文本」；合并后须回写审计文档 H-03/H-04/H-05；临时工作树新增 harness-h06、harness-h03｜来源：AI
- [12-25-2026 21:31:51] H-03/H-04/H-05 采用方案 A｜背景：planning 缺计划确认门、写任务复审不通过即终止、宿主无修订入口｜结论：新增可选 `confirm_plan` 节点（`Config.ConfirmPlan`，默认关；批准绑定目标摘要+计划修订+计划摘要；回答为批准/拒绝附意见/提交修订稿，修订稿复用 AdoptPlan 校验，重规划后须重新确认）；写任务返工须成员显式声明 Reworkable（宿主声明）、Assignment 带限长结构化 ReviewNotes（≤4 KiB）、返工作新尝试、次数上限 1（用户未单独回答，采纳我的建议）；状态 schema 升 v2，升级前须跑完在途运行；PR 先开不合并｜来源：用户
- [12-25-2026 21:17:09] harness#17 已合并，H-03/H-04/H-05 与 E-04 待用户拍板｜背景：用户要求按顺序执行｜结论：#17 squash 合并（`40f6940c`），H-06 已回写；H-03~H-05 的现状已读码核实（计划确认门缺失；`checkRepair` 禁止写任务 retry、Assignment 无复审意见；宿主无修订入口），方案在回复中给出待选；E-04 需用户决定是否启用分支保护，未改任何仓库设置｜来源：AI
- [12-25-2026 20:49:08] H-06 文档 PR 与 lint 教训｜背景：H-06 在 harness 开 PR #17（只改文档，CI 绿，未合并）；推送 `58231a76` 后 CI Lint 失败（新测试传字面量 nil ctx 触发 SA1012），已修｜结论：推送前除 race/覆盖率/bench 外还须本地跑 `golangci-lint run ./...`｜来源：AI
- [12-25-2026 20:36:49] 用户要求按建议顺序处理剩余项｜背景：顺序为 G-22 标注→G-12→E-03→D-10→H-06 文档｜结论：本仓库部分已完成（提交 `e2d2043e`）：UnmatchedLineage（仅新增 API，由宿主查询而非框架自动告警）、execscope 覆盖率 96.7% 加门禁 94、D-10 写入人工介入指南；H-06 在 harness 仓库，待做｜来源：用户
- [12-25-2026 20:22:33] 剩余未处理项复核（只读）｜背景：用户要求继续分析仍存在的问题｜结论：G-22 代码已修（`5ef2b891` 污点随日志持久化），仅审计文档未标注；G-12、D-07、D-10、O-04、K-05、K-09、K-17、E-03（internal/execscope 31.1%）、E-04（master 无保护、gosec 仍 -no-fail）、E-05 在当前代码中仍成立；H-03~H-06、H-09~H-12 上轮已核实仍成立。其中 P2 级为 H-03、H-04、H-06、E-04，其余 P3｜来源：AI
- [12-25-2026 19:02:32] 四个 PR 已按序合并（squash）｜背景：用户授权按序执行｜结论：contrib#38 `8255c466`、harness#13 `b5a8edf0`、#14 `7847f5e8`（与 #13 冲突，合并 main 解决 CHANGELOG）、#16 `0ef5e79c`（改目标为 main，合并 main 解决冲突）；均 CI 绿；审计文档 H-02/H-07/H-08/H-13 已回写；未打 tag，未删分支｜来源：AI
- [12-25-2026 18:53:00] 授权合并四个 PR｜背景：我提议先合并 #38/#13，再处理 #14/#16 顺序，用户答「按照顺序执行」｜结论：视为授权按序合并 contrib#38→harness#13→#14，#16 改目标为 main 后合并；不含打 tag、删分支、force-push｜来源：用户
- [12-25-2026 18:50:14] H-08/H-07/H-13/H-02 已提 PR（均未合并）｜背景：按用户顺序处理，代码在姊妹仓库｜结论：contrib#38（H-08，CI 全绿）、harness#13（H-07，全绿）、harness#14（H-13，Test 绿）、harness#16（H-02，叠在 #14 之上，目标分支非 main 故无 CI，#14 合并后须改目标为 main）；#15 已关闭（变基需 force-push，改用新分支）；首个 harness tag 未打，待用户决定｜来源：AI
- [12-25-2026 18:40:20] H-08/H-07 处理方式｜背景：用户要求按 H-08→H-07→H-13→H-02 顺序处理，代码在姊妹仓库｜结论：在各仓库临时工作树建分支并开 PR（不合并）：contrib#38（go.mod tidy + GOWORK=off CI 作业）、harness#13（check_api_compat.sh + CI；首个 tag 属发版决定，未打）｜来源：AI
- [12-25-2026 18:40:20] H-13 设计｜背景：linter 撤销无法区分 linter 自改与外部写入，现有测试 TestLinterUndoEdgeCases 约定 linter 自改后失败也要撤销｜结论：可配置，默认保守（内容与写入时不一致则不覆盖、拒绝并保留改动记录），新增 WithLinterRewrites 选项保留原无条件撤销行为｜来源：用户
- [12-25-2026 18:40:20] H-02 设计｜背景：结束前验证门禁取自进程内 Changes()，重启后为空｜结论：把写类改动记录持久化（Checkpointed 的 Changes），重启后恢复；不改用 git status；命令造成的改动仍不覆盖（已声明限制）｜来源：用户
- [12-25-2026 18:35:24] H-02~H-13 复核结论｜背景：H-02~H-13 的代码在 goagent-harness/contrib/examples（本机副本均落后，已 fetch，以 origin 最新提交为准：harness 35f8383、contrib f2ef3ea、examples 12993b3）｜结论：12 项在最新代码中全部仍成立，无一已修；H-08 本次 GOWORK=off 实测 integration/distributedmemory 与 management 两个模块报 go.mod 需更新（审计只记了前者）；这些问题不在本仓库，修复需在姊妹仓库做｜来源：AI
- [12-25-2026 18:18:21] issue #72 修复｜背景：推送后 CI 覆盖率门禁失败（core/observe 90.9%<94%、mcp/remote 84.9%<85%），夜间构建基准失败（builder BenchmarkModelCacheVersion 缺 MaxIterations，自 12-24 起在远端旧提交上已失败）｜结论：补 trace/SetPolicy/Meta 单测、基准加 MaxIterations:3；教训：推送前须在本地跑覆盖率门禁（scripts/coveragecheck）与 `go test -bench` 冒烟，仅跑 race 测试不够｜来源：AI
- [12-25-2026 16:09:51] 一致性核对口径｜背景：审计文档是 v0.80.0 快照（无任何状态标记），未推送提交按其 ID 逐项修复｜结论：以 CHANGELOG 声明 + 代码符号抽查 + verify_imports/vet/gofmt/race 测试做核对；文档回写需用户确认后再做｜来源：AI

## 待解决问题
- 审计文档 §10.1 风险矩阵保留 v0.80.0 快照等级，未随修复改写

## 工作文件集
