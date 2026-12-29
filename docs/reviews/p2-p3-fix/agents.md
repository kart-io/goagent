# agents 组 P2/P3 修复明细

提交号为合入前 `p2/agents` 分支上的哈希。

## 1. 逐条结果

### multiagent（9）

| 编号 | 级别 | 结果 | 改法 | 提交 | 修复前的失败证据 |
|---|---|---|---|---|---|
| multiagent-01 | P2 | 已修 | `ErrOperationIntentChanged` 直接上抛，不转成成员失败交给模型 | `062b4342` | 子用例“持久操作意图已变化”失败：`propagates` 返回 false |
| multiagent-r2-07 | P2 | 已修 | `ErrWaitNotResumable` 直接上抛 | `062b4342` | 子用例“等待不可恢复”失败：`propagates` 返回 false |
| multiagent-r2-02 | P2 | 已修（残留见 2.5，已处理） | `IsolatedStep` 的节点已给出最终结果时，之后取消也保留 | `1e49d824` | 三个子用例报“已完成的扣款被重复执行” |
| multiagent-r2-03 | P2 | 已修（后续，PR #90，见 2.4） | 首轮：节点可用 `Identity.SessionID` 声明自己的会话；后续：默认使用独立会话 | `ddd4936a`，分支 `fix/agent-step-session` | `Agent 实例已绑定会话 "会话-退款"，不能切换到会话 "图会话"` |
| multiagent-r2-04 | P2 | 已修 | `ErrHandoffEscalated` 逐层上抛 | `5174b701` | `Expected error with "handoff escalated" in chain but got nil` |
| multiagent-03 | P2 | 已修 | 吊销时把委托链追加到本节点，只清本节点的授权 | `a4f7c646` | 吊销时委托链为 nil，应为 `[analyst]` |
| multiagent-04 | P3 | 已修 | 解码时拒绝 `delegated_scope` 的未知字段，参数错误列出可用字段；schema 不变 | `844603e9` | 传 `allowedTools` 时返回 nil 错误，成员以未收窄的范围运行 |
| multiagent-05 | P3 | 已修 | 吊销与环境清理各自限时 | `7dfbdaa4` | 两者共用时限（相差 0s，应不小于 20ms） |
| multiagent-r2-05 | P3 | 已修 | `IsolateEnv` 失败时也吊销授权 | `7dfbdaa4` | 错误链只有“创建沙箱失败”，没有“吊销失败” |

### mcp（6）

| 编号 | 级别 | 结果 | 改法 | 提交 | 修复前的失败证据 |
|---|---|---|---|---|---|
| mcp-03 | P2 | 已修（后续，PR #89，见 2.2） | 每次操作执行按工具名计数，子操作键含调用序号 | `3fdcb192` | 审核复现 `TestBHKeyCollision`：第二次相同调用没有发到远端却报成功 |
| mcp-r2-01 | P2 | 已修（后续，v0.85.0，见 2.3） | 恢复被拒后等待保持待处理，换回原值可继续 | `e15e8c82` | 未改代码。见审核报告的复现 |
| mcp-04 | P2 | 已修 | 响应含空输入请求时返回 `ErrEffectUnknown` | `14b21257` | nil pointer panic |
| mcp-05（r2-03） | P3 | 已修 | 错误没有文本时，取内嵌资源文本或结构化内容 | `0a5a2e79` | `MCP tool pay: no error message` |
| mcp 空参数（第一轮存疑 2） | P3 | 已修 | nil 参数按 `{}` 发送 | `90470740` | 请求体为 `"arguments":null` |
| mcp-r2-04 | P3 | 改文档 | 写明重连后续接检查点前须先列出工具 | `2b812bc8` | 纯文档 |

### a2a（2）

| 编号 | 级别 | 结果 | 改法 | 提交 | 修复前的失败证据 |
|---|---|---|---|---|---|
| a2a-03（r2-02） | P2 | 已修 | 接口列表里的 null 跳过 | `0550dd9e` | `Connect` 空指针 panic |
| a2a-r2-03 | P3 | 已修 | 任务不存在与属于他人时返回相同的 `not_found` | `c6eaadaa` | 引用审核复现 `kind=internal err=task not found`；新用例因同次运行先 panic，没有单独看到它失败 |

### workflow（5）

| 编号 | 级别 | 结果 | 改法 | 提交 | 修复前的失败证据 |
|---|---|---|---|---|---|
| workflow-04（r2-02） | P2 | 已修 | 无键续跑回应中断时，不消耗 `MaxNodeAttempts` | `8a71c1b7` | `node "ask" exceeded max attempts (1)` |
| workflow-05（r2-03） | P2 | 已修（残留见 2.5，已处理） | `AddRunnable` 节点在取消前完成的结果会保存 | `82f28543` | 节点执行次数期望 1、实际 2 |
| workflow-06（r2-06） | P3 | 已被前批修掉 | `8d5383af` 已修，已有 `TestDurableRouterSeesTaint` | 无 | 复现 `TestR2DurableRouterTaint` 在基线上已通过 |
| workflow-07（r2-08） | P3 | 已修 | nil `*DurableGraph` 返回 `KindInvalidConfig` | `96b6be27` | 空指针 panic |
| workflow-r2-07 | P3 | 已修 | `Snapshot` 中宿主解码 panic 转为 `PanicError` | `fe9f0eb9` | panic “旧订单格式无法解码” |

### internal（2）

| 编号 | 级别 | 结果 | 改法 | 提交 | 修复前的失败证据 |
|---|---|---|---|---|---|
| internal-02（r2-02） | P2 | 已修 | 标量切片整块复制 | `13d11b4b` | 复制 1 MB 数据分配 271758406 字节 |
| internal-r2-04 | P3 | 已修 | 快照协议支持值接收者；嵌入的 nil 协议字段返回错误 | `3d666eba` | “存储快照协议必须返回同类型副本”；nil 嵌入时 panic |

### interfaces（3）

| 编号 | 级别 | 结果 | 改法 | 提交 | 修复前的失败证据 |
|---|---|---|---|---|---|
| interfaces-01（r2-02） | P3 | 已修（后续，v0.85.0，见 2.1） | 与 `tools-12` 一起改：自报中危回到“未声明” | 见 CHANGELOG 0.85.0 | 首轮未改代码 |
| interfaces-02（r2-01） | P2 | 已修 | `Document.Clone` 复制嵌套的 map 与切片 | `23655ffa` | “修改克隆体的标签影响了原文档: 草稿” |
| interfaces-r2-03 | P3 | 改文档 | 更正 `ToolOutput.Labels` 与 `Validate` 的说明 | `bf0432d5` | 纯文档 |

### errors（10）

| 编号 | 级别 | 结果 | 改法 | 提交 | 修复前的失败证据 |
|---|---|---|---|---|---|
| errors-01 | P2 | 已修 | 重写 `RedactURL` 的地址切分 | `045854b7` | `…/v1?email=a@b.com&api_key=S3CRET` 输出 `https://b.com&api_key=S3CRET` |
| errors-r2-02 | P2 | 已修 | 同上 | `045854b7` | query 中 `@` 后有逗号时，其余 query 原样保留 |
| errors-r2-03（errors-02） | P2 | 已修 | 同上 | `045854b7` | `https://admin:S3CRET,tail@db.example.com/x` 保留凭据 |
| errors-r2-07（errors-04 的键值部分） | P3 | 已修 | 同上 | `045854b7` | `host=db password=S3CRET://x dbname=app` 原样输出 |
| errors-r2-08（errors-04 的协议头部分） | P3 | 已修 | 同上 | `045854b7` | `admin:S3CRET@h/cb?next=…` 保留凭据 |
| errors-03（r2-06） | P2 | 已修 | `RedactURLError` 脱敏整棵错误树，保留分类与其他分支 | `ff323a4f` | `%w` 包装的 `permission_denied` 变成 `internal` |
| errors-r2-04 | P2 | 已修 | 同上，含 URL 解析失败的文本 | `ff323a4f` | `invalid port ":S3CRET"` |
| errors-r2-05 | P3 | 已修 | 同上，含 `*Error.Message` | `ff323a4f` | `Message` 中仍有 S3CRET |
| errors-r2-10 | P3 | 已修 | 同上，类型化 nil 不再解引用 | `ff323a4f` | `(*url.Error)(nil)` panic |
| errors-r2-09 | P3 | 已修 | 分类器识别指向 nil 嵌入值的指针 | `f827af4a` | `&pointerEmbed{}` 的 fault 为 false；`&interfaceEmbed{}` panic |

`ff323a4f` 同时修掉 `errors-r2-01`。它与 core 组的 `core-r2-03` 是同一条，不计入 38 条；合并时请核对两组改动。

### revision（1）

| 编号 | 级别 | 结果 | 改法 | 提交 | 修复前的失败证据 |
|---|---|---|---|---|---|
| revision-01（r2-01） | P3 | 已修 | `Open` 新建目录时逐级同步父目录 | `d688af49` | 父目录不可打开时，`Open` 仍返回 nil 错误 |

## 2. 需拍板或推迟

### 2.1 interfaces-01（r2-02）：未确认的自报 `DangerMedium` 是否清除（已按 b 修复，v0.85.0）

- 问题：godoc 说会清除，实际保留，并参与风险上限裁决。与 `tools-12` 是同一个决定。
- 选项：a) 保留实现，改 `interfaces/tool.go` 与 `tools/dispatcher.go` 两处 godoc；b) 按 godoc 清除。
- 建议：a。b 改变安全默认值。

### 2.2 mcp-03：持久输入的子操作键只含轮次（已在 PR #89 修复）

实际改法见 `docs/design/P2_P3_FIX.md` 4.1，不兼容旧键。以下为首轮分析。

- 问题：同一外层操作里直接 `Invoke` 两次，第二次会命中第一次的记录；不同工具会报意图冲突。经 Dispatcher 调用不受影响。
- 选项：a) 键加工具名与调用 ID，并兼容旧键；b) 检测到同一操作内重复直接 `Invoke` 时报错；c) 保持文档限制（现状）。
- 建议：先保持 c；要修时选 a，须读旧键。只换键会使在途运行重发远端调用。

### 2.3 mcp-r2-01：外发身份变化后恢复被拒，等待永久作废（已按 b 修复，v0.85.0）

- 问题：外发身份计入 MCP 意图哈希。A2A 已决定计入，MCP 没有定过。
- 选项：a) 从意图中去掉角色等易变字段，配合 `MigrateIntent`；b) 沿用 A2A 口径，但身份不符时不作废等待，换回原身份后可恢复。
- 建议：b。它不改哈希输入，但要改等待的失效规则，可能涉及 `core/durable`，未做验证。

### 2.4 multiagent-r2-03：AgentStep 默认是否使用独立会话（已改，PR #90，v0.87.0）

用户决定按 a 改，实际改法见 `docs/design/P2_P3_FIX.md` 4.2。影响 1 已由用例证实：只改默认会话时，兄弟节点的写入从拒绝变为允许；加跨节点标记后恢复拒绝。以下为首轮分析。

- 已做：节点可以声明自己的会话。
- 未做：默认仍共用图会话。改默认有三个影响：
  1. `memory/tools.go` 的 `sessionReadsSharedNow` 只看自身与委派方会话。改后，兄弟节点读过共享空间，本节点的写入会从拒绝变为允许。这是读代码得出的，没有跑测试。
  2. 图的多轮对话丢失连续历史，会话级授权不再共享。
  3. 在途运行中按会话派生的意图会变化，如 A2A `contextId`。
- 选项：a) 默认派生独立会话，先让 `memory` 识别兄弟会话；b) 由宿主声明（现状）；c) `AgentStep` 增加显式选项。
- 建议：先保持 b；要改默认时，与 `memory` 的改动一起做 a。

### 2.5 workflow-05 与 multiagent-r2-02 的残留（已处理，分支 `fix/stream-final`）

实际改法见 `docs/design/P2_P3_FIX.md` 4.3。以下为首轮分析。

- 问题：经 `core.StreamRunnable`（含 `Adapt`）运行的节点，完成后遇到取消仍会丢结果，恢复时会重跑；`AgentStep` 也经过这一层。位置是 `core/stream_runnable.go` 的 `run`，属 core 组。core 组报告没有提到它。
- 建议：由 core 组另修，做法可参照 `multiagent/isolated_step.go` 的 `collectStream`。

### 2.6 可选后续（已处理，分支 `fix/stream-final`）

schema 已列出字段；未知字段仍由解码拒绝，因为那里的错误能列出可用字段。以下为首轮分析。

`HandoffTools` 的 schema 没有列出 `delegated_scope` 的字段，模型要传错一次才知道可用字段。写进 schema 会改变工具定义，使在途持久运行报 `ErrOperationIntentChanged`，因此没有做。
