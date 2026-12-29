# core 组 P2/P3 修复明细

提交号为合入前 `p2/core` 分支上的哈希。

## 1. 逐条结果

### core-durable（6）

| 编号 | 级别 | 结果 | 改法 | 提交 | 修复前的失败证据 |
|---|---|---|---|---|---|
| core-durable-02 | P2 | 已修 | 仅 `Resumable` 外层在重入期间再次中断时，记录保持可重入；非 `Resumable` 仍交宿主处理 | `faf956ba`（测试在 `b66a77af`） | 再次执行报 `operation "退款流程" needs host attention (ambiguous)` |
| core-durable-r2-02 | P2 | 已修 | 副作用已成功但输出不能存为 JSON 时记 `effect_unknown` | `c3222cbe` | 被记为普通失败，错误链中没有 `ErrOperationAttention` |
| core-durable-r2-03 | P3 | 已修 | `Runner` 保存执行意图期间丢失租约时，不再执行步骤 | `b84fcbb5` | 步骤执行 2 次，期望 1 次 |
| core-durable-03（r2-04） | P3 | 已修 | `leasestore.New` 校验租期能容纳一次等满 `OpTimeout` 的续约 | `c69d702d` | 不安全的配置没有报错 |
| core-durable-r2-05 | P3 | 已修 | `ValidateWrites` 拒绝非法 UTF-8 的 ID | `8ee5aa2b` | `SaveAll` 返回 nil |
| core-durable-S1 | P3 | 已修 | 作用域 `Load` 需要前滚提交时持闸门共享锁 | `e7247409` | 前滚途中 `RemoveScope` 返回 nil |

### core-session（11，含 core/internal/txnlog）

| 编号 | 级别 | 结果 | 改法 | 提交 | 修复前的失败证据 |
|---|---|---|---|---|---|
| core-session-02（r2-04） | P2 | 已修 | 解码成功后才推进已读序号 | `c3edb5ef` | 第二次 `Load` 不再报错，返回旧快照 |
| core-session-03 | P2 | 已修 | 会话 ID 拒绝非法 UTF-8（内存、文件、leasestore） | `d266e827` | 三种 Store 的 `Append` 均返回 nil |
| core-session-04（r2-03） | P2 | 已修 | `List` 跳过列举途中被删除的会话 | `ec2ec4ad` | 并发删除时 `List` 报 no such file |
| core-session-05 | P2 | 已修 | 会话与持久快照共用目录时，识别并跳过对方的批次，由所有者前滚；`.txn` 格式不变 | `bb6c8987` | 对方的批次被删，`Load`、`Read` 报不存在 |
| core-session-06（r2-02） | P2 | 已修 | 改写历史时按 `ToolCallID` 继承工具元数据 | `48d06073` | `Stats` 从 `{lookup,1,1}` 变为 nil |
| core-session-07（r2-01） | P2 | 已修 | 首次写入中断留下的残余视为会话不存在 | `9bbede64` | `Read` 返回 (空, nil)，`Fork` 报会话已存在 |
| core-session-08 | P3 | 已修 | `SyncSystem` 按 JSON 往返后的内容比较 | `00d4f815` | 含非法 UTF-8 的提示词每次重开都重复追加 |
| core-session-09（r2-05） | P2 | 已修 | 按实际序号的最小、最大值计算替换区间 | `0af7880e` | 中段改写后消息重复，或丢失“摘要” |
| core-session-10（r2-08） | P3 | 已修 | `WriteOpenAI` 输出图片内容块；ShareGPT 的取舍只写入文档 | `d19ad0c7` | 导出内容没有图片 |
| core-session-r2-06 | P3 | 已修 | 遇到半截尾行时重读，两次相同才采信 | `16fda4ad` | 读到拼接出的事件类型 `tool/ressage` |
| core-session-r2-09 | P3 | 改文档 | README 中英更正 `Delete` 对锁文件的处理 | `9bbede64` | 纯文档问题 |

### core-taskspace（4）

| 编号 | 级别 | 结果 | 改法 | 提交 | 修复前的失败证据 |
|---|---|---|---|---|---|
| core-taskspace-01 | P2 | 已修 | 保存失败后重读时，有 `WriteKey` 只认账本；没有时，租约丢失一律报错 | `d8db860b` | 三个“对方写入”用例误报成功 |
| core-taskspace-02 | P3 | 已修 | `MaxEntries` 不计系统键 | `eedad3dc` | 宿主写入 approved 后，首个普通条目被拒 |
| core-taskspace-03 | P3 | 已修 | 键拒绝全部 Unicode 控制字符 | `cd97e7c4` | 含 U+0085 的键返回 nil |
| core-taskspace-r2-03 | P3 | 已修 | 拒绝非法 UTF-8 的 `WriteKey` | `1a943720` | `Write` 返回 nil |

### core-budget（6）

| 编号 | 级别 | 结果 | 改法 | 提交 | 修复前的失败证据 |
|---|---|---|---|---|---|
| core-budget-01（r2-01） | P2 | 已修 | 控制器与池的进程内锁改为等待时响应 ctx | `a47d7bb5` | 20ms 超时的调用 5 秒后仍在等待 |
| core-budget-02 | P3 | 改文档 | README 中英更正：第二次成功写入才纠正多算 | `ad6e6de0` | 纯文档问题 |
| core-budget-03（r2-02） | P3 | 已修 | `Bind` 未设时钟时用执行作用域的时钟；时钟与墙钟一致时仍保留准确截止时间 | `5d4933c0`、`5960025e` | `Bind` 立即返回已过期的 ctx |
| core-budget-04（r2-04） | P3 | 已修 | 持久预算与持久池拒绝非法 UTF-8 的键；内存预算不变 | `df132701` | `NewDurable` 没有报错 |
| core-budget-05（r2-03） | P3 | 已修 | 按值判断 Store 是否可比较 | `ac52bbd0` | `panic: comparing uncomparable type` |
| core-budget-r2-05（S1） | P3 | 已修 | 事务出口用 `durable.JoinLeaseLost` 还原租约丢失 | `03142b96` | 错误只有 `context canceled` |

### core（8）

| 编号 | 级别 | 结果 | 改法 | 提交 | 修复前的失败证据 |
|---|---|---|---|---|---|
| core-01（r2-01） | P2 | 已修 | 状态单元改用反射按原类型深拷贝，支持循环引用 | `9c0b540e`、`9c9c22d0` | 2^53+1 读出 `9.007199254740992e+15`，未导出字段清零 |
| core-05（r2-03） | P2 | 已修 | 日志中间件脱敏错误文本中的每个 URL | `fe94f254` | 日志中出现 `secret-b`、`secret-c` |
| core-02（r2-07） | P3 | 已修 | `FromChannel` 跳过只带事件的块 | `8cf1acc5` | 得到 `["", "", "退款已受理"]` |
| core-03 | P3 | 已修 | 没有新建 span 时不填父级 | `9e4fb5da` | `ParentSpanID` 等于自身 `SpanID` |
| core-04 | P3 | 已修 | 日志记录时间取事件的 `At` | `f97b09cb` | 记录时间是处理时刻 |
| core-r2-05 | P3 | 已修 | 空请求在运行中间件前返回 `KindInvalidInput` | `8f47c3ed` | nil 指针 panic |
| core-r2-06 | P3 | 已修 | 计时回退改读请求元数据 | `595085a7` | 平均耗时为 0，期望 1s |
| core-r2-08 | P3 | 已修 | `Start` 与 `Emit` 共用路径拼接 | `fe07867d` | 路径为“客服/” |

顺带更正：`8f47c3ed` 统一了 `core/middleware` README 与 `docs/api/MIDDLEWARE_API.md` 对“`OnBefore` 的错误被吞掉后沿用哪个请求”的说法，以代码和 API 文档为准。

## 2. 需拍板或推迟

没有推迟项。下面几点是我选的做法，请主会话确认并记入项目纪要（本组未改纪要，避免并行冲突）：

1. **非 `Resumable` 的外层操作再次中断仍交宿主处理**（core-durable-02）。放开会重复副作用。
2. **UTF-8 校验只用于持久预算**（core-budget-04）。内存预算以原文为键，不会合并；一并拒绝会影响 memory 现有的命名空间。
3. **状态单元中只由未导出字段引用的数据可能与原值共享**（core-01）。反射读不到这部分；类型自身的 JSON 能完整还原时（如 `big.Int`）仍会复制。另一选项是让 `SetCell` 拒绝这类值，但会让现在可用的写入报错，因此没有采用。
4. **`nil` 的 `[]string`、`[]any`、`[]int`、`[]float64`、`map[string]any` 仍复制为空值**（core-01）。这是原有行为，保留它可避免绑定到工具参数时从 `[]` 变成 `null`。
