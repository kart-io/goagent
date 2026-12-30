# core 组复核明细

共 105 条（两轮同一问题各计一条，含存疑与移交项）：已解决 88，部分解决 4，未解决 1，有意不改 3，不成立 7，无法确认 2。未标“实测”或测试名的为读码。代码路径相对 goagent 仓库（3ac8cb77），tmp-core 在 recheck/ 下。 “无法确认”各条的后续结论见 RECHECK_REPORT 第 6 节，计数仍为复核时的数字。

| 来源文件 | 编号 | 级别 | 标题 | 判定 | 证据 |
|---|---|---|---|---|---|
| bug-hunt/core.md | 01 | P2 | 状态单元深拷贝有损 | 已解决 | core/state/copy.go:15 deepCopyValue 按原类型反射拷贝；实测 TestR2CellCopy*、自环结构自测 PASS |
| bug-hunt/core.md | 02 | P3 | FromChannel 混入事件块零值 | 已解决 | core/generator.go FromChannel 跳过事件块；实测 TestR2FromChannelEventChunks PASS |
| bug-hunt/core.md | 03 | P3 | 无 tracer 时 ParentSpanID==SpanID | 已解决 | core/observe/event.go 约 403 行，父子相同不写；实测 TestHuntSelfParent PASS |
| bug-hunt/core.md | 04 | P3 | AsyncObserver 日志时间为投递时刻 | 已解决 | core/observe/log.go logObserver.Observe 用 e.At 建记录；实测 TestHuntLogTime PASS；不暴露 Handler 的 logger 例外已写入 godoc |
| bug-hunt/core.md | 05 | P2 | LoggingMiddleware.OnError 只脱敏第一个 URL | 已解决 | core/middleware/middleware.go:382-395 redactError；实测 TestR2JoinedURLErrorRedaction PASS |
| bug-hunt/core-budget.md | 01 | P2 | 互斥锁忽略 ctx | 已解决 | core/budget/controller.go:252-267 ctxMutex；TestWaitingForAnotherCallerHonorsContext |
| bug-hunt/core-budget.md | 02 | P3 | 跨 Store 挂池多算，下次成功写入前不纠正 | 有意不改 | 行为保留，理由写在 core/budget/README_CN.md:86，与代码相符（只会偏严）；TestPoolOverCountPersistsUntilNextSuccessfulWrite |
| bug-hunt/core-budget.md | 03 | P3 | 未设 WithClock 时 Reserve 与 Bind 时钟不同 | 已解决 | Bind 用 execscope 时钟；scope_clock_test.go TestBindUsesScopeClock |
| bug-hunt/core-budget.md | 04 | P3 | 非法 UTF-8 键 | 已解决 | controller.go:183-194 validText/checkKeys；TestDurableBudgetRejectsInvalidUTF8 |
| bug-hunt/core-budget.md | 05 | P3 | sameStore 对不可比较类型 panic | 已解决 | controller.go:385-394；TestStoreHoldingUncomparableValue |
| bug-hunt/core-budget.md | S1 | 存疑 | 租约丢失只返回 Canceled | 已解决 | controller.go:287 JoinLeaseLost；TestLeaseLossIsReported |
| bug-hunt/core-durable.md | 01 | P1 | 恢复后 JSON 字节变化导致 ErrOperationIntentChanged | 已解决 | core/durable/operation.go:683 storedForm、runner.go:225,292；旧复现测试 PASS |
| bug-hunt/core-durable.md | 02 | P2 | nested_attention 重入后再中断不再重入 | 已解决 | operation.go 的 nested/resume 判定；Resumable=true 的崩溃、取消均实测 PASS；Resumable=false 交宿主为有意，godoc operation.go:97-104 |
| bug-hunt/core-durable.md | 03 | P3 | leasestore OpTimeout 校验 | 已解决 | leasestore/store.go New 校验 OpTimeout 与 LeaseTTL、RenewInterval 的关系；旧测试的错误配置现被拒绝 |
| bug-hunt/core-durable.md | 04 | P0 | Do 回放不还原污点 | 已解决 | operation.go:406 restoreTaint、:518 保存；实测 TestR2P2DoReplayTaint PASS。Reconcile 找回路径另有缺口，见文末新问题 N1 |
| bug-hunt/core-durable.md | S1 | 存疑 | fileScope.Load 前滚与 RemoveScope 并发 | 已解决 | Load 持闸门共享锁，与 RemoveScope 互斥（读码） |
| bug-hunt/core-session.md | 01 | P1 | 只在 history/rewrite 中的新消息再改写后取不回 | 已解决 | core/session/recorder.go:261 newTail 写成独立事件；recorder_rewrite_test.go，旧复现 PASS。修复前已写入的旧日志不追溯 |
| bug-hunt/core-session.md | 02 | P2 | DurableStore 损坏快照后二次 Load 正常 | 已解决 | core/session/durable.go refresh 遇损坏不推进 seq；旧复现 PASS |
| bug-hunt/core-session.md | 03 | P2 | 非法 UTF-8 会话 ID 与快照名 | 已解决 | file.go validID 拒绝；旧复现 PASS |
| bug-hunt/core-session.md | 04 | P2 | List 与 Delete 并发报错 | 已解决 | file.go:595 忽略 ErrNotExist；旧复现 PASS |
| bug-hunt/core-session.md | 05 | P2 | 与 durable.FileStore 共用目录互删 txnlog | 已解决 | applyTxn:388 ErrForeign；shared_dir_test.go，旧复现 PASS |
| bug-hunt/core-session.md | 06 | P2 | 改写丢失 ToolMeta | 已解决 | recorder.go:187-203；旧复现 PASS |
| bug-hunt/core-session.md | 07 | P2 | 首次写入残余文件 | 已解决 | file.go:248 load 与 appendLocked；file_residue_test.go |
| bug-hunt/core-session.md | 08 | P3 | system 提示词非法 UTF-8 重复记录 | 已解决 | sameMessage:319 编码后比较；旧复现 PASS |
| bug-hunt/core-session.md | 09 | P2 | 中段改写后 Sync 区间错误 | 已解决 | rewriteRange:244；旧复现 PASS |
| bug-hunt/core-session.md | 10 | P3 | 导出丢图片及带 ToolCalls 的正文 | 已解决 | WriteOpenAI 输出 image_url，无 URL 报错；WriteShareGPT 的格式限制已写入 export.go:158-166 与 README_CN.md:91 |
| bug-hunt/core-session.md | 存疑 | 存疑 | 无锁 Read 与截断并发 | 已解决 | file.go:183 stableTail 两次读取相同才采信；实测仓库 TestFileStoreReadDuringTornTailRepair PASS |
| bug-hunt/core-session.md | 移交1 | 移交 | recall 同 Seq 翻页遗漏 | 不成立 | 最终没有采用会产生同 Seq 的方案，Archived 每事件一条、Seq 唯一（event.go:233；builder/contextpolicy/recall.go:171-175） |
| bug-hunt/core-session.md | 移交2 | 移交 | PreStep 先于日志同步 | 已解决 | builder/tool_events.go:445-448 先 sync 再 runPreStep |
| bug-hunt/core-taskspace.md | 01 | P2（剩余 P3） | 失锁后重读，CAS 双成功 | 部分解决 | SaveAll 返回普通超时错误（未提交）后租约被接管，对方写入相同正文与版本，且没有 WriteKey 时，双方仍都报告成功；core/taskspace/store.go:325-341 只看 err 是否为 ErrLeaseLost，不看锁 ctx 的取消原因。实测 tmp-core/goagent/core/taskspace/zz_core_test.go TestZZTimeoutThenLeaseLost。原主触发路径已修（taskspace_save_error_test.go:69-70） |
| bug-hunt/core-taskspace.md | 02 | P3 | 系统条目占用 MaxEntries | 已解决 | store.go:88 countUserEntries、:266 Write |
| bug-hunt/core-taskspace.md | 03 | P3 | CheckKey 放行 C1 控制字符 | 已解决 | core/taskspace/taskspace.go:302 CheckKey， unicode.IsControl |
| bug-hunt/core-taskspace.md | 移交1 | P2 | tools/taskspace reject 把失锁当业务拒绝 | 已解决 | tools/taskspace/taskspace.go:271-275 |
| bug-hunt/core-taskspace.md | 移交2 | 移交 | TASK_WORKSPACE.md:195 过期 | 已解决 | docs/design/TASK_WORKSPACE.md 的“取消与超时”一段已更新 |
| bug-hunt/execution.md | 01 | P2 | RewindSession 重试作废新记忆 | 已解决 | execution/rewind.go:32、memory/memory.go:780 Rewound 带 Seq 上界；实测 TestR2RewoundRetryKeepsNewTurns 与 memory/rewind_test.go:317 |
| bug-hunt/execution.md | 02 | P2 | 外层 UsageHook 遮蔽 Config.UsageHook | 已解决 | execution/scope.go:317-325；实测 TestR2ScopeUsageHookShadowed PASS |
| bug-hunt/revision.md | 01 | P3 | Open 新目录未同步父目录 | 已解决 | revision/archive.go:36,47 mkdirAllSync 逐级创建并同步（读码；仓库无对应测试） |
| bug-hunt/revision.md | 移交 | P3 | management-sub-08 归档可存但无法物化 | 有意不改 | 技能过多、名称过长已由 ValidateRevision 拒绝；大小写冲突仍通过校验、构建时失败且标为可重试（实测），理由见 docs/guides/AGENT_REVISIONS_CN.md:102 |
| bug-hunt/interfaces.md | 01 | P3 | Remote/Danger godoc 与 medium 处理不符 | 已解决 | interfaces/tool.go:58-66 与 tools/dispatcher.go:346 一致，低于高危均清除 |
| bug-hunt/interfaces.md | 02 | P2 | Document.Clone 嵌套不是深拷贝 | 已解决 | interfaces/store.go:110,140 cloneContainer；实测旧复现 PASS |
| bug-hunt/interfaces.md | 移交 | P2 | tools-12 自报 medium 通过 MaxRiskLevel | 已解决 | tools/dispatcher.go:344-351、dispatcher_admission.go:222-228；实测空、low、medium 自报均被拒 |
| bug-hunt/internal.md | 01 | P0 | CurrentTaint 不含外层污点 | 已解决 | internal/execscope/scope.go:208 CurrentTaint 合并基线与 recorder 链；实测子图、节点内 Agent、嵌套分发三组复现 PASS；builder/taint_graph_test.go |
| bug-hunt/internal.md | 02 | P2 | 深拷贝 []byte 时间与内存放大 | 已解决 | internal/snapshot/snapshot.go plainScalar 分支整块复制；实测 TestR2InternalBytesCloneCost PASS |
| bug-hunt/internal.md | 存疑1 | 存疑 | processgroup.Kill 可能误杀复用编号的进程组 | 无法确认 → 已修复（goagent#101，未合并） | Wait 之后仍调用 Kill：tools/shell/shell_tool.go:222,250，internal/processgroup/process_unix.go:20-28 直接对 -pid 发 SIGKILL。组内进程全部退出且编号恰在此间隙被新进程组复用才会误杀；没有构造出复用，方案文档只解释了 EPERM，未提编号复用 |
| bug-hunt-r2/core.md | r2-01 | P2 | 同 01 | 已解决 | 同 bug-hunt/core.md 01 |
| bug-hunt-r2/core.md | r2-02 | P2（改列已排除） | OnBefore 返回请求的语义 | 不成立 | 约定行为；README_CN.md:69 与 docs/api/MIDDLEWARE_API.md:61 现已一致 |
| bug-hunt-r2/core.md | r2-03 | P2 | 同 05 | 已解决 | 同 bug-hunt/core.md 05 |
| bug-hunt-r2/core.md | r2-04 | P3（改列已排除） | 中间件约定行为 | 不成立 | 报告内已排除，行为与 docs/api/MIDDLEWARE_API.md 一致 |
| bug-hunt-r2/core.md | r2-05 | P3 | nil 请求使内置中间件 panic | 已解决 | 返回 KindInvalidInput，README 写明；实测 TestR2NilRequestWithBuiltin PASS |
| bug-hunt-r2/core.md | r2-06 | P3 | 计时中间件回退读错元数据 | 已解决 | 实测 TestR2TimingZeroDuration PASS |
| bug-hunt-r2/core.md | r2-07 | P3 | 同 02 | 已解决 | 同 bug-hunt/core.md 02 |
| bug-hunt-r2/core.md | r2-08 | P3 | Start 空 Path 产生尾斜杠 | 已解决 | core/observe/event.go:227 scopedPath；实测 TestR2EmptyPathUnderPrefix PASS |
| bug-hunt-r2/core.md | 存疑1 | 存疑 | 用量日志不看 KnownFields | 已解决 | core/observe/log.go:188；实测 TestR2UnknownUsageLogged PASS |
| bug-hunt-r2/core.md | 存疑2 | 存疑 | 等待审批的 span 记为 Error | 已解决 | event.go 约 433-437 行，等待类不设 codes.Error |
| bug-hunt-r2/core.md | 存疑3 | 存疑 | WithObserver(nil) 语义 | 已解决 | event.go:109-112 godoc 写明 nil 表示未设置 |
| bug-hunt-r2/core.md | 移交 | 移交 | RedactURLError 只处理第一个 URL | 已解决 | errors/redact.go:179 遍历整棵错误树；调用方 tools/http/api_tool.go:301、utils/httpclient/client.go:217,226 |
| bug-hunt-r2/core-budget.md | r2-01 | P2 | 同 01 | 已解决 | 同第一轮 01 |
| bug-hunt-r2/core-budget.md | r2-02 | P3 | 同 03 | 已解决 | 同第一轮 03 |
| bug-hunt-r2/core-budget.md | r2-03 | P3 | 同 05 | 已解决 | 同第一轮 05 |
| bug-hunt-r2/core-budget.md | r2-04 | P3 | 同 04 | 已解决 | 同第一轮 04 |
| bug-hunt-r2/core-budget.md | r2-05 | P3 | 同 S1 | 已解决 | 同第一轮 S1 |
| bug-hunt-r2/core-budget.md | 附注 | 附注 | memory/background_budget.go 键未校验 UTF-8 | 已解决 | ReserveAttributed 现在报错，不再错并 |
| bug-hunt-r2/core-durable.md | r2-01 | P1 | 同 01 | 已解决 | 同第一轮 01 |
| bug-hunt-r2/core-durable.md | r2-02 | P2 | 执行成功但输出无法保存记为 failed，RetryFailed 重复副作用 | 部分解决 | 直接调用 durable.Do 已修（core/durable/operation.go:507-516、653；unstorable_output_test.go）。经 Dispatcher 时，编码失败、输出绑定或写回判定出错以普通错误从 run 返回（tools/dispatcher_durable.go:183-191），仍记为 failed/execution。实测 tmp-core/goagent/tools/zz_unencodable_test.go：成功结果含 NaN、登记 RetryFailed=true，恢复时工具执行第 2 次 |
| bug-hunt-r2/core-durable.md | r2-03 | P3 | Runner 保存意图期间丢租约仍执行步骤 | 已解决 | core/durable/runner.go:282 复查，Do 侧 operation.go:493；旧复现 PASS |
| bug-hunt-r2/core-durable.md | r2-04 | P3 | 同 03 | 已解决 | 同第一轮 03 |
| bug-hunt-r2/core-durable.md | r2-05 | P3 | SaveAll 非法 UTF-8 ID | 已解决 | runner.go:115 ValidateWrites；旧复现 PASS |
| bug-hunt-r2/core-durable.md | S1 | P3 | fileScope.Load 与 RemoveScope 并发 | 已解决 | 同第一轮 S1（读码；旧测试因互斥后挂起，未跑） |
| bug-hunt-r2/core-session.md | r2-01 | P2 | 同 07 | 已解决 | 同第一轮 07 |
| bug-hunt-r2/core-session.md | r2-02 | P2 | 同 06 | 已解决 | 同第一轮 06 |
| bug-hunt-r2/core-session.md | r2-03 | P2 | 同 04 | 已解决 | 同第一轮 04 |
| bug-hunt-r2/core-session.md | r2-04 | P2 | 同 02 | 已解决 | 同第一轮 02 |
| bug-hunt-r2/core-session.md | r2-05 | P2 | 同 09 | 已解决 | 同第一轮 09 |
| bug-hunt-r2/core-session.md | r2-06 | P3 | 半截尾行并发拼成错误事件 | 已解决 | file.go:183,232 stableTail；实测 TestFileStoreReadDuringTornTailRepair PASS |
| bug-hunt-r2/core-session.md | r2-07 | P3（改列已排除） | 持命名锁时 Delete 等待 | 不成立 | 约定行为（D-13），removeNamedLocks:553 仍如此 |
| bug-hunt-r2/core-session.md | r2-08 | P3 | 同 10 | 已解决 | 同第一轮 10 |
| bug-hunt-r2/core-session.md | r2-09 | P3 | README 锁文件说明相反 | 已解决 | core/session/README.md:77、README_CN.md:76 已更正 |
| bug-hunt-r2/core-session.md | 存疑1 | 存疑 | syncDir 失败但事件已写入 | 已解决 | file.go:359-363 失败时截断回原位置 |
| bug-hunt-r2/core-taskspace.md | r2-01 | P2（剩余 P3） | 同 01 | 部分解决 | 同第一轮 01 |
| bug-hunt-r2/core-taskspace.md | r2-02 | P3 | 同 02 | 已解决 | 同第一轮 02 |
| bug-hunt-r2/core-taskspace.md | r2-03 | P3 | WriteKey 非法 UTF-8 使去重失效 | 已解决 | taskspace.go:313 checkWriteKey |
| bug-hunt-r2/core-taskspace.md | 移交1 | P2 | 同第一轮移交 1 | 已解决 | 同第一轮 |
| bug-hunt-r2/core-taskspace.md | 移交2 | 移交 | 同第一轮移交 2 | 已解决 | 同第一轮 |
| bug-hunt-r2/core-taskspace.md | 移交3 | 文档 | 合并审计报告称 WriteKey 回退读取“未见可触发的路径”应更正 | 未解决 | docs/reviews/GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md:1423 原文未改（读文档）；代码本身已修，只影响审计记录 |
| bug-hunt-r2/execution.md | r2-01 | P2 | 同 02 | 已解决 | 同第一轮 02 |
| bug-hunt-r2/execution.md | r2-02 | P2 | 同 01 | 已解决 | 同第一轮 01 |
| bug-hunt-r2/execution.md | r2-03 | P3 | NewScope 不一次报全 BudgetConfig 问题 | 已解决 | 错误同时含 Timeout 与 RootKey，旧复现 PASS |
| bug-hunt-r2/execution.md | r2-04 | P3 | Report 不发给观测器，与 README 不符 | 已解决 | execution/README.md:77、README_CN.md:77 已改为只交给 Config.Errors.Report |
| bug-hunt-r2/execution.md | 存疑1 | 存疑 | Store 冲突后重读 | 不成立 | Store 契约写明由调用方重读 |
| bug-hunt-r2/execution.md | 移交 | P3 | builder-r2-13 不可比较的 SessionLog panic | 已解决 | builder/spec.go 用 Comparable() 检查；实测 TestR2UncomparableSessionLogBuild PASS |
| bug-hunt-r2/revision.md | r2-01 | P3 | 同 01 | 已解决 | 同第一轮 01 |
| bug-hunt-r2/revision.md | r2-02 | 撤回 | 深路径平方耗时 | 不成立 | 报告内撤回，核对后同意 |
| bug-hunt-r2/revision.md | 移交 | P3 | 同 management-sub-08 | 有意不改 | 技能过多、名称过长已由 ValidateRevision 拒绝；大小写冲突仍通过校验、构建时失败且标为可重试（实测），理由见 docs/guides/AGENT_REVISIONS_CN.md:102 |
| bug-hunt-r2/interfaces.md | r2-01 | P2 | 同 02（影响 contrib retrieval） | 已解决 | contrib 的 retrieval 模块依赖 goagent v0.89.0，该标签已含修复 |
| bug-hunt-r2/interfaces.md | r2-02 | P3 | 同 01 | 已解决 | 同第一轮 01 |
| bug-hunt-r2/interfaces.md | r2-03 | P3 | ToolOutput.Labels 说明与行为不符 | 部分解决 | interfaces/tool.go:239-243、interfaces/README_CN.md:51、README.md:51 已更正；docs/api/TOOL_API.md:60 仍写“预留的来源/可信度标签，目前不传播”，与 tools/dispatcher_admission.go:311、dispatcher_execute.go:89-99 的实际行为相反（读码） |
| bug-hunt-r2/interfaces.md | 移交1 | P2 | 同 tools-12 | 已解决 | 同第一轮移交 |
| bug-hunt-r2/interfaces.md | 移交2 | 文档 | 裸工具不执行 Validate | 已解决 | interfaces/README_CN.md:29、README.md:29、docs/api/TOOL_API.md:27 已写明仅经 Dispatcher |
| bug-hunt-r2/interfaces.md | 移交3 | 文档 | 中间件文档称不解包 | 已解决 | tools/middleware/README_CN.md:67、docs/guides/TOOL_MIDDLEWARE_CN.md:39 及英文版已更正 |
| bug-hunt-r2/internal.md | r2-01 | P0 | 同 01 | 已解决 | 同第一轮 01 |
| bug-hunt-r2/internal.md | r2-02 | P2 | 同 02 | 已解决 | 同第一轮 02 |
| bug-hunt-r2/internal.md | r2-03 | P3（撤回） | macOS 上 Kill 返回 EPERM | 不成立 | 报告内撤回；调用方均另查 ctx 错误（docs/design/P2_P3_FIX.md:201） |
| bug-hunt-r2/internal.md | r2-04 | P3 | CloneSnapshot 值接收者与嵌入 nil 协议值 | 已解决 | internal/snapshot/snapshot.go callCloner:254、nilEmbeddedCloner:265 及指针补回；旧复现 PASS |
| bug-hunt-r2/internal.md | 存疑1 | 存疑 | processgroup 编号复用 | 无法确认 → 已修复（goagent#101，未合并） | Wait 之后仍调用 Kill：tools/shell/shell_tool.go:222,250，internal/processgroup/process_unix.go:20-28 直接对 -pid 发 SIGKILL。组内进程全部退出且编号恰在此间隙被新进程组复用才会误杀；没有构造出复用，方案文档只解释了 EPERM，未提编号复用 |
| bug-hunt-r2/internal.md | 移交 | P0 | builder-r2-12 会话不保存节点内污点 | 已解决 | builder/session_log.go、configurable_agent.go 改用 CurrentTaint；实测同节点与跨节点两种情形后续写工具均需审批（tmp-core/goagent/builder/zz_bd2_test.go PASS） |

## 新发现

| 编号 | 级别 | 问题 | 证据 |
|---|---|---|---|
| N1 | P2 | 操作执行中读到不可信内容，最终记录保存前崩溃；恢复时 Reconcile 返回 found=true，记录直接完成，执行期污点丢失，后续写工具不再触发污点审批。工具自身声明 UntrustedOutput 时结果会重新打标签，不受影响；受影响的是污点来自内层调用或自行使用 durable.Do 的操作 | core/durable/operation.go:443-458；实测 tmp-core/goagent/core/durable/zz_reconcile_taint_test.go（恢复后污点为空）；文档未写明 |
| N2 | P3 | 同一图节点内先后运行两个独立会话的 Agent，前者读过共享记忆，后者仍可调用 memory_save 写长期记忆；写入守卫只读 InheritedTaint，不含本节点 recorder。跨节点已拦截，文档也只承诺前序节点 | memory/tools.go:208；实测 tmp-core/goagent/memory/zz_shared_test.go（SharedParent=false，写入成功） |
