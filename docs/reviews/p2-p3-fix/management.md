# management 组 P2/P3 修复明细

提交号为合入前 `p2/management` 分支上的哈希。

## 1. 逐条结果

`r2-NN` 为第二轮编号；`sub-` 为 management-sub 报告的编号。

| 编号 | 级别 | 结果 | 改法 | 提交 | 修复前的失败证据 |
|---|---|---|---|---|---|
| management-02 = r2-07（含 sub-r2-02） | P2 | 已修 | 审批记录暂时读不到时重排续跑命令，不当成校验拒绝 | `5ae374c7` | 命令 conflict/validation_rejected |
| management-03 | P2 | 已修 | 取消 attention 任务时，不再等待只能由宿主解除阻塞的恢复命令 | `52ac4e4c` | 取消后仍为 attention |
| management-04 = r2-04 | P2 | 已修 | 运行开始前的读信封、Inspect、取锁暂时故障改为重试 | `01ccd72a` | 任务变 attention，或 failed/execution |
| management-05 | P2 | 已修 | 同上，普通构建错误按可重试处理 | `01ccd72a` | 构建错误后任务 failed |
| management-06 | P2 | 已修 | Build 不再受 PersistTimeout 限制 | `01ccd72a` | 构建耗时超过 PersistTimeout 后任务 failed |
| management-07 = r2-03 | P2 | 已修 | 删除会话时把停在 attention 的分叉计入未就绪 | `9024f04b` | DeleteSession(来源) 返回 nil，期望 Conflict |
| management-08 = r2-09 | P3 | 已修 | blocked 之后的等待计入排队时间 | `e68135e9` | queued=1000，应为 8000 |
| r2-02 | P2 | 已修 | attention 任务拒绝针对旧等待点的续跑与审批；已排队的旧命令转 conflict | `c5020108` | 旧等待点命令被重新执行 |
| r2-05 | P2 | 已修 | 保存结果时的暂时故障在 PersistTimeout 内重试 | `01ccd72a` | 保存失败一次即 attention |
| r2-06 | P2 | 已修 | cleanup panic 单独上报，不覆盖已得到的结果 | `700a3a3a` | 任务变 attention/panic |
| r2-08 | P3 | 已修 | 再次进入 attention 且无未决操作时清空列表 | `3b510629` | Operations 仍为上一次的“付款” |
| r2-10 | P3 | 已修 | 列表原样返回授权器错误 | `bc179476`（提交信息漏写此条） | 返回“没有操作权限”，而非“依赖暂不可用” |
| r2-11 | P3 | 已修 | ListRuns 与汇总跳过列出后被 Prune 的任务 | `bc179476` | 整页返回“资源不存在” |
| sub-02 = sub-r2-10 | P2 | 已修 | 脱敏函数拿到参数的深拷贝 | `763bc5ba` | 实际执行参数 6222 变成 "***" |
| sub-03 = sub-r2-07 | P2 | 已修 | 已接纳但阻塞或被校验拒绝的回答不再报成冲突 | `ed978793`、`91745ec3` | A2A 报 “this operation is not supported”，MCP isError |
| sub-r2-06 | P2 | 已修 | 回答尚未应用时 task_wait 继续等待，不再次索要 | `ed978793`、`91745ec3` | task_wait 立即返回并再次索要 |
| sub-04 = sub-r2-09 | P2 | 已修 | storetest 补上修订比较、可见范围、过滤条件、错误类型检查 | `2133f687`、`9d6be262` | 9 种违约 Store 用旧套件全部通过，用新套件全部失败；正常 Store 两者都通过 |
| sub-05 | P3 | 已修 | 图任务拒绝一个输入时只标记本次回答的等待点 | `3918933a` | 未回答的“甲”也 Rejected=true |
| sub-06 = sub-r2-11 | P3 | 已修 | 人工输入轮数超限时返回真实原因 | `f7dbcbc2` | 只得到“依赖暂不可用” |
| sub-07 = sub-r2-12 | P3 | 已修 | 保存版本的响应不再带 Location | `481e3ab4` | Location 指向没有 GET 路由的地址 |
| sub-08 | P3 | 已修（大小写冲突除外，见第 2 节） | 公开 `ValidateRevision` 拒绝技能超过 2000 个或单级名称超过 255 字节的修订 | `ba3e122e` | 三种修订 Validate 均返回 nil |
| sub-r2-03 | P2 | 已修 | 图任务同 management-02 | `5ae374c7` | 图任务到不了 succeeded |
| sub-r2-04 | P2 | 已修 | 决定未被图采纳时，审批回到 pending | `c9620c4a` | 审批停在 approved，不能再决定 |
| sub-r2-05 | P2 | 已修 | 识别 WithBeforeApprove 的拒绝 | `c9620c4a` | 命令 applied，任务 failed |
| sub-r2-08 | P3 | 已修 | A2A 取消已接纳但任务未终结时返回当前任务 | `a62ecca6` | “task cannot be canceled” |
| sub-r2-13 | P3 | 改文档 | README 改为审批等待默认不带工具参数，须配置 `RedactApprovalArgs` | `d81c9b77` | 纯文档 |

提交瑕疵：`ed978793` 的测试文件多一个导入，单独检出时 `management/protocol` 的测试编译不过，下一个提交 `91745ec3` 已修正。因禁止修改已有提交而未合并；bisect 时跳过 `ed978793`。

新增导出符号一个：`(*management.Service).AcceptedResume(ctx, actor, taskID) (accepted, held bool, err error)`，供协议层判断回答是否已接纳，鉴权与读取任务相同。

## 2. 需拍板或推迟

**sub-08 的附带触发条件：仅大小写不同的文件名（未改）**
- 问题：这类修订能发布，但在不区分大小写的文件系统（macOS 默认、Windows）上无法构建。
- 选项：A 保持现状并在文档说明（已做）；B 发布时一律拒绝；C 作为可选校验。
- 建议 A。Linux 上可以正常构建，发布主机也不一定是构建主机，一律拒绝会误伤可用的修订。

**原已知限制（不属于上述 26 条；12-29-2026 在分支 `fix/goagent-finish` 处理，方案见 `docs/design/P2_P3_FIX.md` 4.5）**
- 结果在整个 PersistTimeout 内都保存失败：已修，暂时性错误照常以真实结果结束，`ResultRef` 为空；权限等错误仍停在 attention/outcome_unconfirmed。
- 没有 Operations 的 attention 任务无法提交核对：已修，可用空列表核对续跑；模型请求与 `mcp/call` 中断的仍只能取消。
- 非 attention 任务的恢复命令因宿主原因阻塞时，取消仍会等待：已修，直接取消。命令因可重试的构建失败阻塞时仍等待核对，由既有用例 `TestBuildRetryCancelRacePreservesPriorRecovery`、`TestBuildRetryAttentionCancelStillInspectsCompletedEvidence` 固定。
- 尚未核对的执行遇普通构建错误时停在 attention/start_failed，不自动重试：维持现状，修好原因后可提交空列表核对。
- MCP 的回答已接纳、但等宿主处理时，返回的 TaskView 没有字段说明“已接纳”：已修，新增 `resume_accepted`。
- 第二轮测试 `TestR2OutboxExitsOnReadBlip` 指出的问题已处理（分支 `fix/stream-final`）：读错误上报后按退避重试。
