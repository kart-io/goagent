# builder 组 P2/P3 修复明细

提交号为合入前 `p2/builder` 分支上的哈希。

## 1. 逐条结果

| 编号 | 级别 | 结果 | 改法 | 提交 | 修复前的失败证据 |
|---|---|---|---|---|---|
| builder-01 / r2-07 | P2 | 已修 | 并发批次提前返回时，由批次上报真正失败（或第一个等待）的工具名 | 60ce8ceb | 期望“等审批”，得到已成功的“查订单” |
| builder-02 | P2 | 已修（有残留，见下） | 新一轮开始前，按同一任务键补登最近已结束的一轮 | bd3a6cc5 | 期望登记 [2 6 10]，得到 [6 10] |
| builder-r2-04 | P2 | 已修 | 决定重试时清空本次尝试已流出的文本 | 79cf3ca1 | 期望“有效片段”，得到“作废片段有效片段” |
| builder-03 | P3 | 已修 | 发出 done/error 前释放执行权 | f09ecfba | 收到终态后立即再执行，300 次中 5 次报忙 |
| builder-04 | P3 | 已修 | 执行已成功时，释放临时作用域失败只记警告 | 2d3ea1da | 已完成的执行返回“清理失败” |
| builder-05 / r2-09 | P3 | 已修 | ReturnDirect 与 Offload 校验识别类型化 nil 工具 | ccf8b468 | Build 空指针 panic |
| builder-06 / r2-10 | P3 | 已修 | 快照 `ModelCache` 与 `TurnMigration` | 7579f320 | 构建后改配置，已有 Agent 不再写原缓存 |
| builder-07 | P3 | 已修（后续，PR #89） | 阈值哈希的输入加 `TemperatureSet`，不兼容旧指纹 | 3fdcb192 | 两种温度配置的 ThresholdHash 相同 |
| builder-r2-05 | P3 | 已修 | FailOpen 钩子出错时丢弃返回值（TurnStopping、RequestError） | 82d8b229 | 模型被多调用一次；应报错却成功 |
| builder-r2-06 | P3 | 已修（后续，PR #89） | 已有输出的失败尝试与中断后重发记入持久回合记录，`usage_complete=false` | 3fdcb192 | 账本 unknown=1，而 usage_complete=true |
| builder-r2-08 | P3 | 已修 | 替换请求前先登记失败尝试的用量，出错即停 | fd654031 | “替换消息”子用例应报错，得到 nil |
| builder-r2-11 | P3 | 改文档 | 更正为“实例忙时立即返回 KindConflict，不排队” | 769849a3（注释折行随 bd3a6cc5） | 文档写 Timeout 含排队时间，与代码和 QUICKSTART 不符 |
| builder-r2-13 | P3 | 已修 | 不可比较的会话存储类型改报 KindInvalidConfig | 53e2611b | panic: comparing uncomparable type |
| contextpolicy-06 / r2-05 | P2 | 已修 | 摘要被截断或拦截时按摘要失败处理，改写省略说明 | ffe55968 | 截断正文被当作摘要 |
| contextpolicy-07 / r2-07 | P2 | 已修 | 图片按 `DefaultImageTokens` 计入请求预算 | 6061d710 | 带 10 张图的旧轮次未被裁剪 |
| contextpolicy-05 / r2-03 | P2 | 已修 | 调用 ID 跨轮复用时外置结果另存一份 | fc39192c | result identity or content conflict |
| contextpolicy-r2-04 | P2 | 已修（有残留，见下） | 作用域内记住已用别名，压缩后不从头编号 | 3e0ce133 | 期望 r2，得到 r1 |
| contextpolicy-08 / r2-09 | P3 | 已修 | 省略说明按自定义附注标记去掉旧附注 | a3d4b61f，6cf9b001 | 附注累积 3 次，期望 1 次 |
| contextpolicy-09 / r2-11 | P3 | 已修 | `recall_history` 返回并可检索 `tool_calls` | 2bb59bd7 | messages 为 null |
| contextpolicy-r2-08 | P3 | 已修 | 完整转义由单个或重复字符组成的标记 | ce34a127 | 输出仍含标记 |
| contextpolicy-r2-10 | P3 | 已修 | 加附注前先拆开正文自带的标记 | 112d466f，8033586a | 摘要止于“读取失败”，其后内容丢失 |
| contextpolicy-r2-12 | P3 | 改文档 | `WithResultScope` 说明改为由宿主调用 `Offload.Release` | 4d9e878a | 说明与实现不符 |
| contextpolicy-r2-13 | P3 | 已修 | 压缩时预留或记账失败直接上报 | 3805800d | 期望错误，得到 nil |

`a3d4b61f` 单独检出时测试包不能编译，由下一个提交 `6cf9b001` 修正；`8033586a` 修正 `112d466f` 的测试数据。按规则没有改写提交。

已修条目的残留：

- builder-02：补登失败只记警告，不阻止新一轮。若记忆后端连续多轮不可用，更早几轮的任务仍会丢失（这些轮次的 `Invoke` 都已返回错误）。没有选择“补登失败即报错”，是因为更换记忆后端后旧绑定可能无法识别，会使所有近期会话无法继续。
- contextpolicy-r2-04：由宿主提供作用域、新进程仅凭对话重建，且旧引用已被压缩删掉时，仍可能从头编号。

## 2. 需拍板或推迟

### builder-07：迁移指纹遗漏 `TemperatureSet`（已在 PR #89 修复）

- 实际改法：用户决定不考虑旧数据，按 A 改。以下为首轮分析。

- 问题：“未设置温度”与“显式 0”指纹相同，只允许改措辞的 `TurnMigration` 会放过这一变化。
- 选项：A 直接把 `TemperatureSet` 加入阈值哈希，会使升级前已存的指纹全部不匹配；B 另加带版本的指纹字段，旧记录按旧规则比较；C 保持现状。
- 建议：B，与下一次持久格式变更一起做。
- 理由：改哈希输入属于停手范围；触发面窄，仅限配置了 `TurnMigration` 且温度在这两种状态间切换。

### builder-r2-06：`usage_complete` 未计失败的重试（已在 PR #89 修复）

- 实际改法：按 A 改；没有任何输出的失败（429、连接失败）不影响完整性。以下为首轮分析。

- 问题：失败尝试没有用量报告时，结果仍标 `usage_complete=true`。
- 选项：A 在持久轮次记录中保存失败尝试的用量状态，恢复时结果一致；B 只要发生重试就标为不完整；C 保持现状，由宿主查根预算账本的 unknown。
- 建议：A，与下一次持久格式变更一起做。
- 理由：A 改持久格式；B 与既有断言 `TestModelCacheRunCallAccounting`（主模型失败后换备用模型，期望完整）冲突，且所有 429 重试都会被标为不完整。

### 建议其他组跟进

- `interfaces.LongTermMemory.EnqueueTurn` 的 godoc 没有写明须按 `Key` 幂等。重放和中止补登原本就依赖这一点，本次补登也依赖。`*memory.Memory` 已满足。该文件不在本组目录，只在 BUILDER_API_REFERENCE 中写明。
