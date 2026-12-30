# GoAgent 逐目录 Bug 审核报告

> 第二轮审核已完成，最新的问题清单、数量与定级见 [BUG_HUNT_R2_REPORT.md](BUG_HUNT_R2_REPORT.md)。本文保留第一轮的原始结论；修复状态也见该文文首。

- 日期：2026-12-28
- 基线：`master` 的 `093f5ff1`（v0.83.0 之后）
- 分支：`audit/per-directory-bug-hunt`（只新增文档，产品代码未改）
- 分报告、审核规程与进度：[bug-hunt/README.md](bug-hunt/README.md)

## 1. 结论

共 38 份分报告，确认 **247 个问题**：

| 级别 | 含义 | 数量 |
|---|---|---|
| P0 | 数据损坏、安全绕过或常规路径崩溃 | 4 |
| P1 | 可达场景下结果错误、重复副作用或泄漏 | 28 |
| P2 | 边界条件下出错 | 101 |
| P3 | 影响很小，含文档与注释错误 | 114 |

1. **4 个 P0 是同一类问题**：运行读过不可信内容后，写工具本应先审批，但“不可信”标记（污点）在某条路径上丢失，写操作直接执行。它们都需要特定组合才触发，见第 3 节。
2. **P1 中数量最多的是“结果不明”被误报**：操作可能已经生效，却被记为确定失败或成员失败，重试后重复执行。
3. **三个 P1 都是大整数精度丢失**，分别在 MCP、HTTP 工具和 DeepSeek 适配中：超过 2^53 的订单号或 ID 会变成另一个数，而且不报错。

建议先把 4 个 P0 作为一组修复，再按第 5 节的批次处理 P1。

## 2. 审核方法与边界

- **方式**：一个目录一个独立会话，逐文件通读；大目录按子目录再拆，共 38 个会话。
- **复核**：主会话核对了每份报告的源码，并重跑了复现测试。复现测试放在仓库之外，用 `go test -overlay` 注入。4 个 P0 全部复现；P1 复现 27 条，`media-06` 依据官方文档确认。
- **判断标准**：以 godoc、目录 README 和 `docs/` 中的契约为准；文档写明的取舍不算问题。

以下部分没有覆盖，不能当作“没有问题”：

- 各分报告另有 24 条存疑项，大多未逐一复核，不计入 247 条。
- `.github/workflows` 没有单独审核，只有 2 条读代码时发现的疑点，见 [scripts.md](bug-hunt/scripts.md)“移交”。
- 没有用真实密钥调用模型。`media-01`、`media-06` 对服务端行为的判断依据官方文档。
- 复核时只跑了各条复现测试，没有跑全量测试或 `-race`。

## 3. P0：写操作绕过审批

### internal-01 工具内再运行子 Agent 时，看不到外层污点

- **位置**：`internal/execscope/scope.go:186-195`
- **触发**：同一图节点先调用返回不可信内容的工具，再调用一个内部运行子 Agent 的工具，由子 Agent 调用写工具；且没有绑定记有该污点的 `UnifiedState`。
- **原因**：每次工具调用都会新建一个记录器。写入时沿父级向上传，`CurrentTaint` 读取时却只看最内层。
- **后果**：写工具执行 1 次、审批 0 次。外层委派工具若声明为只读，全程没有任何审批。
- **修复方向**：`CurrentTaint` 读取时合并各级父记录器的污点。
- **详情**：[internal.md](bug-hunt/internal.md)

### core-durable-04 `durable.Do` 回放已完成记录时不还原污点

- **位置**：`core/durable/operation.go:418-421`
- **触发**：宿主用 `durable.Do` 包住一次经 Dispatcher 的不可信读取；该操作完成后，外层节点失败并重跑。
- **原因**：回放直接返回记录，不进入 Dispatcher；记录里也没有保存污点。
- **后果**：重跑时运行污点为空，后续写工具不经审批执行。
- **修复方向**：把执行期间新增的污点写进记录，回放时还原。旧记录没有该字段，见第 6 节。
- **详情**：[core-durable.md](bug-hunt/core-durable.md)

### workflow-02 并行分支等待人工时丢失污点

- **位置**：`workflow/durable_parallel.go:223-226`、`:274-276`
- **触发**：并行分支先读不可信来源，再用 `durable.Await` 等待人工。
- **原因**：等待中的分支，其污点既不落盘也不上报。
- **后果**：审批界面看不到不可信来源。读取包在 `durable.Do` 里时，恢复后写工具不经审批执行；直接调用时恢复会重新产生污点，写工具仍会审批。
- **修复方向**：等待时上报并按分支保存污点，重入该分支时还原。内存图 `parallel.go:125-129` 有同样的遗漏（只读过代码），应一并处理。
- **详情**：[workflow.md](bug-hunt/workflow.md)

### workflow-03 嵌套子图后续节点失败或暂停时，不上报前面节点的污点

- **位置**：`workflow/execute.go:74`、`:80-98`；`workflow/durable.go:381`、`:392`、`:516-518`
- **触发**：子图节点 1 读不可信来源并成功，节点 2 失败或暂停；外层容忍该失败并继续，例如子图是 `BranchIsolate` 分支。
- **原因**：返回时只上报当前节点的污点，或完全不上报，没有带上累计污点。
- **后果**：失败内容并入状态后，下游写工具不经审批执行。
- **修复方向**：所有返回路径统一上报累计污点与当前节点污点的并集。设计文档 `GRAPH_TAINT_G03.md:123,135` 与 `:17,142` 自相矛盾，须同时修正。
- **详情**：[workflow.md](bug-hunt/workflow.md)

## 4. P1：28 条

### 4.1 重复副作用与结果误报（7 条）

| 编号 | 触发场景 | 后果 | 修复方向 |
|---|---|---|---|
| [workflow-01](bug-hunt/workflow.md) | 持久图并行节点用 `CompleteQuorum` 加 `BranchFailFast`，失败过多而取消其余分支时，某分支已成功 | 成功结果被丢弃，重跑时再执行一次 | 只有“已够数”引起的取消才按中止处理 |
| [multiagent-01](bug-hunt/multiagent.md) | 成员执行到一半崩溃，恢复前宿主改了提示词或工具定义，监督模型重新委派 | 意图变化被当作普通失败，副作用重复，运行仍报告成功 | 把 `ErrOperationIntentChanged` 加入上抛名单 |
| [multiagent-02](bug-hunt/multiagent.md) | 成员的工具已生效，但保存终态时存储失败一次 | “结果不明”信号丢失，重新委派后可能重复执行 | 由 `core/durable` 给存储失败加可识别的分类 |
| [mcp-02](bug-hunt/mcp.md) | 使用 `WithInputHandler`，续接请求已执行但响应丢失 | 仍返回旧检查点，宿主按 README 示例再次续接，操作执行两次 | 请求发出后失败，不再返回可续接的检查点 |
| [mcp-06](bug-hunt/mcp.md) | 远端已执行但响应丢失，宿主开启了失败重试 | 被记为普通失败并重试，付款从 1 次变成 2 次 | 传输错误默认标为 `ErrEffectUnknown` |
| [a2a-02](bug-hunt/a2a.md) | 对端已处理消息，响应前连接被重置 | 结果不明的发送被记为确定失败 | 同 mcp-06，一并处理 |
| [tools-01](bug-hunt/tools.md) | 配置了 Pipeline，工具成功返回时 ctx 已取消或超时 | 成功被记为失败：允许重试的工具会重跑，默认写工具停在等待人工处理 | 保留并返回已有结果；需先定此时是否执行 PostHook |

### 4.2 无法恢复或任务卡死（6 条）

| 编号 | 触发场景 | 后果 | 修复方向 |
|---|---|---|---|
| [management-01](bug-hunt/management.md) | 会话分叉首次失败后重试，此时源会话正在执行任务 | Worker 主循环一直等锁：所有会话都不再领取任务，也不处理取消 | 取锁前先查 `ActiveTaskID`，并给取锁加超时 |
| [core-durable-01](bug-hunt/core-durable.md) | 直接使用 `Runner` 或 `Do`，步骤数据含多余空白或未转义的 `<`、`>`、`&`，中断后恢复 | 数据字节改变，操作被拒，运行停在该步骤 | 首次使用前就转成与落盘相同的形式 |
| [tools-02](bug-hunt/tools.md) | PreHook 换成另一个工具，两者 `MaxAttempts` 不同 | 调用已成功，但每次恢复都被拒绝 | 回放时沿用记录中的 `MaxAttempts` |
| [a2a-01](bug-hunt/a2a.md) | 带 `task_id` 的持久发送恢复时，归属查询失败一次 | 操作永久失败，人工输入没有发出 | 把归属检查移进首次发送的执行函数 |
| [management-sub-01](bug-hunt/management-sub.md) | `BuildGraph` 返回可重试的构建错误 | 任务直接变为终态失败，不重试 | 出错时只返回清理函数和错误 |
| [memory-02](bug-hunt/memory.md) | 模型或存储短暂故障 | 任务零间隔用完重试次数后永久失败，丢失这些轮次的记忆 | 持久记录下次重试时间，加有界退避 |

### 4.3 数据丢失或损坏（6 条）

| 编号 | 触发场景 | 后果 | 修复方向 |
|---|---|---|---|
| [harness-01](bug-hunt/harness.md) | 文件改动后，它或父目录被换成指向工作区内别处的符号链接，再回滚 | 覆盖或删除未改动过的文件 | 回滚前重新解析路径，不一致就报错并保留记录 |
| [core-session-01](bug-hunt/core-session.md) | 同一步既压缩旧历史又有新消息，之后新消息再被压缩 | 原文仍在日志里，但没有接口能取回 | 把新增消息写成独立事件，或让 `Archived` 收集被替换的消息 |
| [memory-01](bug-hunt/memory.md) | 同一事实被连续取代两次，再一次回退到两次取代之前 | 最早的事实没有恢复，过保留期后被物理删除 | 沿取代链跳过同样被退回的中间记录 |
| [builder-contextpolicy-01](bug-hunt/builder-contextpolicy.md) | 配置 `SessionLog` 与 `Offload`，没有跨轮的结果作用域 | 上一轮的引用失效，后续轮次失败 | 写入会话前还原原文，或让作用域跟随会话 |
| [builder-contextpolicy-02](bug-hunt/builder-contextpolicy.md) | 工具执行期间收到 `Steer`，随后触发压缩 | 模型还没看过的工具结果被压缩掉 | 压缩前先同步，并保护最近一组工具结果 |
| [builder-contextpolicy-04](bug-hunt/builder-contextpolicy.md) | 本轮中途追加用户消息，且请求超出 `MaxTokens` | 本轮问题和未读的工具结果被整组裁掉 | 由 Builder 传入本轮起点，从该处开始保护 |

### 4.4 授权、污点与隔离（4 条）

| 编号 | 触发场景 | 后果 | 修复方向 |
|---|---|---|---|
| [tools-sub-17](bug-hunt/tools-sub.md) | 同一 `APITool` 实例先后服务两个会话，前者的响应设置了 cookie | 后一个会话带着前一个会话的登录态发请求 | 关闭 cookie jar |
| [tools-sub-01](bug-hunt/tools-sub.md) | `Deny` 或 `Ask` 规则的首词带路径，如 `./deploy.sh` | 规则永不匹配，被更宽的 `Allow` 放行 | 原词与去掉路径后的词任一匹配即命中 |
| [tools-03](bug-hunt/tools.md) | 工具只在结果上自标不可信，PostHook 替换了结果 | 污点丢失，后续写工具不再审批 | 在钩子之前记下标记，之后合并 |
| [builder-contextpolicy-03](bug-hunt/builder-contextpolicy.md) | 工具原样返回外部文本，文本伪装成结果引用 | 外部内容可干扰其他证据或让运行失败 | 给引用加可信标记或签名 |

### 4.5 大整数被改写（3 条）

三条都是把数字解码成 `float64` 造成的，超过 2^53 的整数会变值，且不报错。

| 编号 | 入口 | 修复方向 |
|---|---|---|
| [mcp-01](bug-hunt/mcp.md) | MCP 结构化结果、人工输入回应 | 恢复值用 `json.UseNumber`；结构化结果的精度在 SDK 内已丢失，需向上游反馈或自行取原文解码 |
| [tools-sub-02](bug-hunt/tools-sub.md) | `APITool` 的 JSON 响应 | 用 `json.UseNumber`；依赖 `float64` 断言的调用方会受影响 |
| [llm-08](bug-hunt/llm.md) | DeepSeek 以文本写出的工具调用参数 | 保留原始 JSON |

### 4.6 图像生成默认配置不可用（2 条）

| 编号 | 问题 | 修复方向 |
|---|---|---|
| [media-01](bug-hunt/media.md) | OpenAI 默认模型 `gpt-image-1` 的请求固定带上它不支持的 `response_format` | GPT 图像系列不发送该字段 |
| [media-06](bug-hunt/media.md) | Google 默认模型 `imagen-3.0-generate-002` 已于 2025-11-10 关停 | 更换默认模型；替代模型的请求格式可能不同，不能只改常量 |

## 5. 建议修复顺序

| 批次 | 内容 | 主要风险与应对 |
|---|---|---|
| 1 | 4 个 P0，加 tools-03 | 审批会变多，可能影响现有流程：保留“串行、无污点时不审批”的对照测试，并写入 CHANGELOG |
| 2 | 结果误报与重复副作用（4.1） | 原来自动重试的调用会改为等待人工：对端明确拒绝、连接未建立的情况仍按普通失败处理 |
| 3 | 隔离与卡死：tools-sub-17、tools-sub-01、builder-contextpolicy-03、management-01 | 依赖 cookie 保持登录的宿主会受影响：在 CHANGELOG 写明迁移方式 |
| 4 | 其余 P1：恢复、数据丢失、大整数、图像生成 | 涉及持久格式的改动可能使旧数据无法恢复：用旧格式样本做恢复测试 |
| 5 | P2，按目录成批处理 | 同一根因的条目合并修，例如 `testing-04` 至 `testing-07` |
| 6 | P3 与第 7 节的文档 | 风险低，可随所在目录的修复一起处理 |

每条修复前，先把分报告中的复现测试移入仓库并确认它失败，再改代码。

## 6. 需要拍板

1. **旧日志如何兼容（core-durable-04）**：旧记录没有污点字段。建议把旧记录按“不可信”处理，更安全，代价是升级后会多出一些审批。
2. **工具自报“中危”是否采信（tools-12，P2）**：现在，未登记的非只读工具自报中危，就能通过 `MaxRiskLevel=medium`，与接口文档不符，但测试与 CHANGELOG 把它记为有意行为。建议不采信、按高危处理，代价是部分现有工具会被拦下。

## 7. 过期或矛盾的文档

以下均未修改。

| 文档 | 问题 | 相关编号 |
|---|---|---|
| `docs/design/GRAPH_TAINT_G03.md:123,135` | 与同一文档 `:17,142` 矛盾 | workflow-03 |
| `docs/design/TASK_WORKSPACE.md:195` | 仍写“不另设提交超时” | — |
| `docs/guides/CONSTANTS_MIGRATION.md:102`、`CONSTANTS_MIGRATION_CN.md:102` | `DefaultModelResendAttempts` 实际不参与校验 | — |
| `cache/README.md:39`、`docs/guides/CACHING_GUIDE.md:16`、`CACHING_GUIDE_CN.md:16` | 写 `ttl <= 0` 时取 5 分钟，实际永不过期 | cache-01 |
| `store/README.md` | 描述了已删除的接口和错误分类 | store-03 |
| `testing/README.md:413-424` | 示例不能编译 | testing-15 |
| `constants` 的两份 README | 文件清单与实际不符 | constants-03 |
| observability README | 分布式示例没有结束 span，照抄则不会导出 | observability-11 |
| `llm/providers/README.md:57,60`、`README_CN.md:57,60` | Gemini 超时范围与 MiniMax 推理配置的描述与代码不符 | — |
| `tools/dispatcher.go:136` 的 godoc | 自报中危等级的说明与行为不符 | interfaces-01 |
| `scripts/README.md:27`、`.github/workflows/README.md:340` | 所述手动发版脚本不可用 | scripts-01 |

## 附录 A：各目录数量

| 目录 | 分报告 | P0 | P1 | P2 | P3 |
|---|---|---|---|---|---|
| `core/durable`（含子目录） | [core-durable](bug-hunt/core-durable.md) | 1 | 1 | 1 | 1 |
| `core/session`（含子目录）、`core/internal/txnlog` | [core-session](bug-hunt/core-session.md) |  | 1 | 5 | 4 |
| `core/budget` | [core-budget](bug-hunt/core-budget.md) |  |  | 1 | 4 |
| `tools`（仅根包） | [tools](bug-hunt/tools.md) |  | 3 | 5 | 4 |
| `builder`（仅根包） | [builder](bug-hunt/builder.md) |  |  | 2 | 5 |
| `memory`（仅根包） | [memory](bug-hunt/memory.md) |  | 2 | 4 |  |
| `management`（仅根包） | [management](bug-hunt/management.md) |  | 1 | 6 | 1 |
| `workflow` | [workflow](bug-hunt/workflow.md) | 2 | 1 | 2 | 2 |
| `builder/contextpolicy` | [builder-contextpolicy](bug-hunt/builder-contextpolicy.md) |  | 4 | 3 | 2 |
| `core` 根包及 `flow`、`logging`、`middleware`、`observe`、`state`、`usage` | [core](bug-hunt/core.md) |  |  | 1 | 4 |
| `core/taskspace` | [core-taskspace](bug-hunt/core-taskspace.md) |  |  |  | 3 |
| `tools` 的全部子目录 | [tools-sub](bug-hunt/tools-sub.md) |  | 3 | 7 | 7 |
| `management` 的全部子目录 | [management-sub](bug-hunt/management-sub.md) |  | 1 | 3 | 4 |
| `memory/memeval`、`memory/memorytest` | [memory-sub](bug-hunt/memory-sub.md) |  |  | 4 | 5 |
| `llm`（含子目录） | [llm](bug-hunt/llm.md) |  | 1 | 7 | 3 |
| `multiagent` | [multiagent](bug-hunt/multiagent.md) |  | 2 | 1 | 2 |
| `harness` | [harness](bug-hunt/harness.md) |  | 1 | 8 | 6 |
| `execution` | [execution](bug-hunt/execution.md) |  |  | 2 |  |
| `internal` | [internal](bug-hunt/internal.md) | 1 |  | 1 |  |
| `mcp` | [mcp](bug-hunt/mcp.md) |  | 3 | 2 | 1 |
| `a2a` | [a2a](bug-hunt/a2a.md) |  | 2 | 1 |  |
| `plugin` | [plugin](bug-hunt/plugin.md) |  |  | 2 | 3 |
| `skills` | [skills](bug-hunt/skills.md) |  |  | 3 | 2 |
| `store` | [store](bug-hunt/store.md) |  |  | 1 | 2 |
| `cache` | [cache](bug-hunt/cache.md) |  |  |  | 3 |
| `codec` | [codec](bug-hunt/codec.md) |  |  | 4 | 8 |
| `errors` | [errors](bug-hunt/errors.md) |  |  | 3 | 1 |
| `interfaces` | [interfaces](bug-hunt/interfaces.md) |  |  |  | 2 |
| `observability` | [observability](bug-hunt/observability.md) |  |  | 5 | 6 |
| `revision` | [revision](bug-hunt/revision.md) |  |  |  | 1 |
| `media` | [media](bug-hunt/media.md) |  | 2 |  | 4 |
| `utils` | [utils](bug-hunt/utils.md) |  |  | 3 | 4 |
| `testing` | [testing](bug-hunt/testing.md) |  |  | 7 | 8 |
| `evaluation` | [evaluation](bug-hunt/evaluation.md) |  |  | 2 | 3 |
| `scripts` | [scripts](bug-hunt/scripts.md) |  |  | 3 | 2 |
| `devtools` | [devtools](bug-hunt/devtools.md) |  |  |  | 2 |
| `constants` | [constants](bug-hunt/constants.md) |  |  |  | 3 |
| `examples` | [examples](bug-hunt/examples.md) |  |  | 2 | 2 |
| **合计** | 38 | 4 | 28 | 101 | 114 |

## 附录 B：P2 清单（101 条）

触发条件、证据与修复方向见各分报告。位置只列第一处。

| 编号 | 问题 | 位置 |
|---|---|---|
| [core-durable-02](bug-hunt/core-durable.md) | 内层待核对的外层操作，重入时再中断一次就永远不再重入 | `core/durable/operation.go:465` |
| [core-session-02](bug-hunt/core-session.md) | `DurableStore` 首次报告快照损坏后，再次读取返回旧快照 | `core/session/durable.go:55-65` |
| [core-session-03](bug-hunt/core-session.md) | 含非法 UTF-8 的 ID 写入成功，之后读不到或写到别的会话 | `core/session/store.go:93-98` |
| [core-session-04](bug-hunt/core-session.md) | `FileStore.List` 与 `Delete` 并发时整体失败 | `core/session/file.go:552-555` |
| [core-session-05](bug-hunt/core-session.md) | 与 `durable.FileStore` 共用目录时，崩溃恢复会删掉对方已提交的批次 | `core/internal/txnlog/txnlog.go:35` |
| [core-session-06](bug-hunt/core-session.md) | 改写历史后，往轮工具结果的名称与成败丢失 | `core/session/recorder.go:186-192` |
| [core-budget-01](bug-hunt/core-budget.md) | 等待进程内互斥锁时忽略 ctx 的取消与期限 | `core/budget/controller.go:236` |
| [tools-04](bug-hunt/tools.md) | 宿主对账为 applied 时不生成输出绑定单元 | `tools/dispatcher_durable.go:101-121` |
| [tools-05](bug-hunt/tools.md) | 并发调用写同一不可变单元时，第二个调用先生效再失败 | `tools/dispatcher_admission.go:109-112` |
| [tools-06](bug-hunt/tools.md) | 替代工具自己的超时不生效 | `tools/dispatcher.go:449-454` |
| [tools-07](bug-hunt/tools.md) | 结构体生成的 Schema 不提升匿名嵌入字段，参数静默丢失 | `tools/function_tool.go:146-300` |
| [tools-12](bug-hunt/tools.md) | 自报中危的未登记工具能通过 `MaxRiskLevel=medium` | `tools/dispatcher.go:339-343` |
| [builder-01](bug-hunt/builder.md) | 并发批次等待时 error 事件指向已成功的工具 | `builder/tool_events.go:280-282` |
| [builder-02](bug-hunt/builder.md) | 长期记忆任务登记失败或中途崩溃后不补登 | `builder/session_log.go:406-413` |
| [memory-03](bug-hunt/memory.md) | 压缩期间的 Forget 丢失擦除标记，正文留在基础快照 | `memory/state_head.go:431-453` |
| [memory-04](bug-hunt/memory.md) | Maintain 的索引修补失败后登记已丢，残留向量不再清理 | `memory/job.go:382-389` |
| [memory-05](bug-hunt/memory.md) | 一个无法嵌入的对象阻塞其后所有对象的向量修补 | `memory/indexing.go:331-334` |
| [memory-06](bug-hunt/memory.md) | 后台预算池冻结时 Worker 零间隔空转 | `memory/worker.go:45-49` |
| [management-02](bug-hunt/management.md) | 续跑时一次审批记录读取失败，会让已批准的任务无法继续 | `management/worker.go:1116-1129` |
| [management-03](bug-hunt/management.md) | 恢复命令因权限被阻塞时，取消永远不能完成 | `management/task.go:105-134` |
| [management-04](bug-hunt/management.md) | 从未执行过的任务遇到一次日志读取失败就进入无法核对的 attention | `management/worker.go:827-831` |
| [management-05](bug-hunt/management.md) | 重启恢复时构建报错，未核对的旧执行被直接终结为 failed | `management/worker.go:865-870` |
| [management-06](bug-hunt/management.md) | 构建与检查共用 5 秒持久化时限，慢构建的任务无法执行 | `management/worker.go:820` |
| [management-07](bug-hunt/management.md) | 分叉处于 attention 时仍可删除源会话 | `management/session.go:249-260` |
| [workflow-04](bug-hunt/workflow.md) | 通过 ctx 输入续跑中断会消耗 `MaxNodeAttempts` | `workflow/interrupt.go:58-66` |
| [workflow-05](bug-hunt/workflow.md) | `AddRunnable` 节点成功后调用方取消，结果丢失并重跑 | `workflow/durable.go:475-478` |
| [builder-contextpolicy-05](bug-hunt/builder-contextpolicy.md) | 压缩后轮次编号回退，重复的调用 ID 造成存储冲突 | `builder/contextpolicy/offload.go:235-238` |
| [builder-contextpolicy-06](bug-hunt/builder-contextpolicy.md) | 被截断或拦截的摘要当作完整摘要使用 | `builder/contextpolicy/compaction.go:320-335` |
| [builder-contextpolicy-07](bug-hunt/builder-contextpolicy.md) | RequestBudget 不计图片 | `builder/contextpolicy/request_budget.go:109-112` |
| [core-01](bug-hunt/core.md) | 状态单元深拷贝有损：大整数变值、未导出字段清零 | `core/state/copy.go:46-59` |
| [tools-sub-03](bug-hunt/tools-sub.md) | 模型可经 Host 请求头带着默认凭据访问其他虚拟主机 | `tools/http/api_tool.go:220-234` |
| [tools-sub-04](bug-hunt/tools-sub.md) | 高级计算器不按 CalculatorOperations 限制操作 | `tools/compute/calculator_tool.go:236` |
| [tools-sub-05](bug-hunt/tools-sub.md) | 计算溢出或无定义时以成功返回 Inf、NaN | `tools/compute/calculator_tool.go:70` |
| [tools-sub-06](bug-hunt/tools-sub.md) | 极小指数的数字使参数解析长时间占用 CPU | `tools/toolargs/toolargs.go:193` |
| [tools-sub-07](bug-hunt/tools-sub.md) | 请求头的数字与 null 被改写 | `tools/http/api_tool.go:224-227` |
| [tools-sub-08](bug-hunt/tools-sub.md) | 键无效的 workspace_write 崩溃后无法恢复 | `tools/taskspace/taskspace.go:192-199` |
| [tools-sub-15](bug-hunt/tools-sub.md) | 工作区锁失效时 workspace_write 返回业务拒绝，写入丢失且不重试 | `tools/taskspace/taskspace.go` |
| [management-sub-02](bug-hunt/management-sub.md) | 脱敏函数改写嵌套字段时，已批准的工具无法执行 | `management/adapters/native.go:232-236` |
| [management-sub-03](bug-hunt/management-sub.md) | 已接纳的输入可能被 task_wait 报成冲突 | `management/protocol/service.go:146-163` |
| [management-sub-04](bug-hunt/management-sub.md) | storetest 漏测修订比较和可见范围，违约的 Store 也能通过 | `management/storetest/storetest.go:24-120` |
| [memory-sub-01](bug-hunt/memory-sub.md) | 任务被丢弃时 `Memory.Ingest` 空转不返回 | `memory/memeval/system.go:173-186` |
| [memory-sub-02](bug-hunt/memory-sub.md) | `RunIndex` 放过违反契约的索引实现 | `memory/memorytest/index.go` |
| [memory-sub-03](bug-hunt/memory-sub.md) | 重复的会话 ID 使后一个会话不被抽取 | `memory/memeval/system.go:169` |
| [memory-sub-04](bug-hunt/memory-sub.md) | 同名方案、跨 `Case` 的同名题目被合并统计 | `memory/memeval/score.go:95-142` |
| [llm-01](bug-hunt/llm.md) | 空的工具结果在 OpenAI 兼容请求中丢失 `content` 字段 | `llm/providers/openai_stream.go:59` |
| [llm-02](bug-hunt/llm.md) | 缓存身份遗漏客户端级请求配置，改了系统提示仍命中旧答案 | `llm/internal/common/base.go:224-230` |
| [llm-03](bug-hunt/llm.md) | Anthropic 连接在结束事件前关闭时，被归为不可重试的内部错误 | `llm/providers/anthropic.go:414-422` |
| [llm-04](bug-hunt/llm.md) | `StreamReader` 把取消、超时或截断的流当作成功 | `llm/stream_client.go:110-151` |
| [llm-05](bug-hunt/llm.md) | Gemini 拒绝带有其他提供方 `ProviderState` 的历史 | `llm/providers/gemini_native.go:127-130` |
| [llm-06](bug-hunt/llm.md) | OpenAI 兼容流因长度截断时仍交付半截工具调用 | `llm/providers/openai_stream.go:172-184` |
| [llm-07](bug-hunt/llm.md) | 跨主机重定向时重新附加自定义头，泄漏 `Authorization` | `llm/providers/openai.go:180-186` |
| [multiagent-03](bug-hunt/multiagent.md) | 叠加 IsolatedStep 时，外层 RevokeGrants 清掉父级授权 | `multiagent/isolated_step.go:33、46、50` |
| [harness-02](bug-hunt/harness.md) | 路径解析在部分路径上无限空转，不响应取消 | `harness/env/localfs.go:127-142` |
| [harness-03](bug-hunt/harness.md) | 发布后报错时原始内容丢失，之后的回滚恢复成错误内容 | `harness/env/checkpoint.go:98-104` |
| [harness-04](bug-hunt/harness.md) | 大小写不敏感文件系统上，同一文件的不同写法被当作两个文件 | `harness/env/localfs.go:113-121` |
| [harness-05](bug-hunt/harness.md) | 文件变成同名目录后永久无法回滚 | `harness/env/checkpoint.go:194-207` |
| [harness-06](bug-hunt/harness.md) | Docker 命令没能启动时，被报告为命令以 1 退出 | `harness/env/executor.go:207-209` |
| [harness-07](bug-hunt/harness.md) | 镜像带 ENTRYPOINT 时，Argv 不是被执行的命令 | `harness/env/executor.go:199-200` |
| [harness-08](bug-hunt/harness.md) | 超时或取消后残留匿名卷 | `harness/env/executor.go:205` |
| [harness-09](bug-hunt/harness.md) | 工作目录不存在时，Docker 执行器以 root 身份在工作区新建目录 | `harness/env/executor.go:173` |
| [execution-01](bug-hunt/execution.md) | 回退通知失败后重试 `mem.Rewound`，会作废回退之后新轮次的记忆 | `execution/rewind.go:17-19` |
| [execution-02](bug-hunt/execution.md) | 外层 ctx 已有用量钩子绑定时，`Config.UsageHook` 静默失效 | `execution/scope.go:279-319` |
| [internal-02](bug-hunt/internal.md) | 深拷贝基本类型切片时逐元素登记地址，内存放大约 260 倍 | `internal/snapshot/snapshot.go:132-143` |
| [mcp-03](bug-hunt/mcp.md) | 持久输入的子操作键不区分工具与调用 | `mcp/remote/client.go:403` |
| [mcp-04](bug-hunt/mcp.md) | 远端返回空的输入请求使宿主 panic | `mcp/remote/input.go:82` |
| [a2a-03](bug-hunt/a2a.md) | Agent Card 的接口列表含 null 时 Connect 崩溃 | `a2a/remote/client.go:172-173` |
| [plugin-01](bug-hunt/plugin.md) | 插件自报 Priority 即可排到宿主钩子之后并覆盖宿主设置 | `plugin/install.go:283-298` |
| [plugin-02](bug-hunt/plugin.md) | “先到先得”和逆序执行的阶段里，插件压过宿主 | `plugin/install.go:346-404` |
| [skills-01](bug-hunt/skills.md) | DiscoverFS 遇到 FIFO 永久阻塞，ctx 与 Close 都无法解除 | `skills/fs.go:74` |
| [skills-02](bug-hunt/skills.md) | SKILL.md 为悬空符号链接时静默跳过，并回退到低优先级同名技能 | `skills/catalog.go:185` |
| [skills-03](bug-hunt/skills.md) | MaxFileBytes 被复用为 frontmatter 展开预算，合法小文件被拒绝 | `skills/catalog.go:226` |
| [store-01](bug-hunt/store.md) | 多条件过滤中的 nil 值匹配到缺少该字段的记录 | `store/memory/memory.go:419` |
| [codec-01](bug-hunt/codec.md) | `Convert` 数值越界时静默回绕 | `codec/convert.go:13-18` |
| [codec-02](bug-hunt/codec.md) | `Convert` 不填充嵌入结构体的字段 | `codec/convert.go:13-18` |
| [codec-03](bug-hunt/codec.md) | 别名作映射键时，内部随机标记泄漏到结果 | `codec/yaml/yaml.go:98-103` |
| [codec-04](bug-hunt/codec.md) | `!!binary` 解码得到错误内容 | `codec/yaml/yaml.go:73-84` |
| [errors-01](bug-hunt/errors.md) | query 或 fragment 含 `@` 时，`RedactURL` 把其后的密钥当作主机名输出 | `errors/redact.go:68-69` |
| [errors-02](bug-hunt/errors.md) | 按逗号切分多地址时泄漏密码前半段与 query 中的密钥 | `errors/redact.go:21-31` |
| [errors-03](bug-hunt/errors.md) | `RedactURLError` 丢失外层 Kind 与其他错误分支，分类结论改变 | `errors/redact.go:131-143` |
| [observability-01](bug-hunt/observability.md) | 默认配置改 `Environment` 不生效，导出的环境仍是 development | `observability/telemetry.go:67-69` |
| [observability-02](bug-hunt/observability.md) | 并发 `Shutdown` 会丢失未导出的 span，且两次都返回 nil | `observability/telemetry.go:223-244` |
| [observability-03](bug-hunt/observability.md) | 采样器忽略上游的采样决定，跨服务链路残缺 | `observability/telemetry.go:151-155` |
| [observability-04](bug-hunt/observability.md) | token 数、字节数作为标签，序列数随调用增长并挤掉其他指标 | `observability/agent_metrics.go:144-152` |
| [observability-05](bug-hunt/observability.md) | 直接向调用方的变参切片追加，并发时 span 带上别人的名字 | `observability/tracer.go:60,66,72,78,84` |
| [utils-01](bug-hunt/utils.md) | PUT 正文为 `io.Reader` 时，重试发出空正文并返回成功 | `utils/httpclient/client.go:334-336` |
| [utils-02](bug-hunt/utils.md) | 已收到响应、本地处理失败时仍重发 PUT/DELETE | `utils/httpclient/client.go:332-336` |
| [utils-03](bug-hunt/utils.md) | `RetryCount` 为负时不发请求，返回 `(nil, nil)` | `utils/httpclient/client.go:131` |
| [testing-01](bug-hunt/testing.md) | 重放丢失轮次的图片 | `testing/replay/replay.go:91-96` |
| [testing-02](bug-hunt/testing.md) | `MockLLMClient` 的流式入口改写结束原因并丢掉模型名与用量明细 | `testing/mocks/mock_llm.go:121-127` |
| [testing-03](bug-hunt/testing.md) | provider 契约套件不检查工具调用所在的块 | `testing/llmtest/contract.go:107-125` |
| [testing-04](bug-hunt/testing.md) | `MockStore` 用 `/` 拼接命名空间，不同命名空间互相覆盖 | `testing/mocks/mock_store.go:233-242` |
| [testing-05](bug-hunt/testing.md) | `MockStore` 保存并返回内部引用 | `testing/mocks/mock_store.go:51-52` |
| [testing-06](bug-hunt/testing.md) | `MockStore.Search` 忽略元数据过滤条件 | `testing/mocks/mock_store.go:139-172` |
| [testing-07](bug-hunt/testing.md) | `MockStore.Get` 找不到时错误类别不是 `KindNotFound` | `testing/mocks/mock_store.go:84` |
| [evaluation-01](bug-hunt/evaluation.md) | `Budget.Temperature` 为 0 时被换成客户端默认温度 | `evaluation/budget.go:55` |
| [evaluation-02](bug-hunt/evaluation.md) | `Meter` 使推理模型的评测请求被上游拒绝 | `evaluation/agentbench/meter.go:51-53` |
| [scripts-01](bug-hunt/scripts.md) | 发布脚本总是停在导入层级检查 | `scripts/create_release.sh:115` |
| [scripts-02](bug-hunt/scripts.md) | 删除整个稳定包时兼容检查通过 | `scripts/check_api_compat.sh:22-30` |
| [scripts-03](bug-hunt/scripts.md) | 示例验证把没运行和 panic 的示例计为通过 | `scripts/verify_all_examples.sh:60` |
| [examples-01](bug-hunt/examples.md) | 演示账本沿用旧判定而不比较金额，800 元退款跳过审核或误报已退款 | `examples/multi-agent-patterns/main.go:357` |
| [examples-02](bug-hunt/examples.md) | anthropic 示例只有一部分使用自定义端点，其余请求带着密钥发往官方地址 | `examples/llm/anthropic/main.go:47` |

## 附录 C：P3 清单（114 条）

触发条件、证据与修复方向见各分报告。位置只列第一处。

| 编号 | 问题 | 位置 |
|---|---|---|
| [core-durable-03](bug-hunt/core-durable.md) | `OpTimeout` 校验过宽，一次续约超时就会丢失租约 | `core/durable/leasestore/store.go:141-144` |
| [core-session-07](bug-hunt/core-session.md) | 首次写入中断留下的空文件使该 ID 不能分叉 | `core/session/file.go:582-583` |
| [core-session-08](bug-hunt/core-session.md) | system 提示词含非法 UTF-8 时，每轮重复记录 | `core/session/recorder.go:133` |
| [core-session-09](bug-hunt/core-session.md) | 日志含中间区间改写时，`Sync` 写出倒置的区间并重复消息 | `core/session/recorder.go:208` |
| [core-session-10](bug-hunt/core-session.md) | 轨迹导出静默丢弃图片和带工具调用的助手文本 | `core/session/export.go:107` |
| [core-budget-02](bug-hunt/core-budget.md) | 跨 Store 挂池时，账本写失败后的多算不会被下一次写入纠正 | `core/budget/pool.go:248-258` |
| [core-budget-03](bug-hunt/core-budget.md) | 未设 WithClock 时，准入判断与 Bind 使用不同时钟 | `core/budget/controller.go:467-472` |
| [core-budget-04](bug-hunt/core-budget.md) | 持久账本接受非法 UTF-8 的键，写入后键被改写 | `core/budget/controller.go:261` |
| [core-budget-05](bug-hunt/core-budget.md) | sameStore 对内含不可比较值的 Store 包装会 panic | `core/budget/controller.go:347-356` |
| [tools-08](bug-hunt/tools.md) | 设了预算截止时间时，OnResult 收到的是进入 Dispatcher 前的 ctx | `tools/dispatcher.go:445-448` |
| [tools-09](bug-hunt/tools.md) | InputValidator 拒绝合法 Schema 与合法取值 | `tools/validator.go:160-215` |
| [tools-10](bug-hunt/tools.md) | `any` 字段生成的 Schema 为 string | `tools/function_tool.go:317-318` |
| [tools-11](bug-hunt/tools.md) | `MaxAttempts` 文档与默认重试策略相反 | `tools/dispatcher.go:28-35` |
| [builder-03](bug-hunt/builder.md) | 收到 done 后立即再次执行可能得到 KindConflict | `builder/events.go:103-104,167` |
| [builder-04](bug-hunt/builder.md) | Offload 临时作用域清理失败会丢弃已完成的回答 | `builder/tool_events.go:372-378` |
| [builder-05](bug-hunt/builder.md) | 工具为带类型的 nil 时 Build 崩溃而不是返回配置错误 | `builder/builder.go:193` |
| [builder-06](bug-hunt/builder.md) | Build 后修改 ModelCache 会影响已有 Agent | `builder/config_snapshot.go:6-22` |
| [builder-07](bug-hunt/builder.md) | 轮次迁移指纹遗漏 TemperatureSet | `builder/durable_turn.go:128-134` |
| [management-08](bug-hunt/management.md) | 任务被阻塞重排的时间没有计入任何时长 | `management/observation.go:56-61` |
| [workflow-06](bug-hunt/workflow.md) | 持久图的路由函数看不到运行级污点 | `workflow/durable.go:379` |
| [workflow-07](bug-hunt/workflow.md) | nil `*DurableGraph` 的检查不可达，直接 panic | `workflow/durable.go:220` |
| [builder-contextpolicy-08](bug-hunt/builder-contextpolicy.md) | 自定义附注标记时，旧附注逐次累积 | `builder/contextpolicy/compaction.go:356` |
| [builder-contextpolicy-09](bug-hunt/builder-contextpolicy.md) | recall_history 丢掉工具调用的名称与参数 | `builder/contextpolicy/recall.go:154` |
| [core-02](bug-hunt/core.md) | `FromChannel` 把增量事件当成数据，混入零值 | `core/generator.go` |
| [core-03](bug-hunt/core.md) | 未配置 tracer 时，事件的父 span 指向自己 | `core/observe/event.go` |
| [core-04](bug-hunt/core.md) | 经 `AsyncObserver` 写日志时，时间是投递时刻 | `core/observe/log.go:129` |
| [core-05](bug-hunt/core.md) | 日志中间件只脱敏第一个地址，其余地址的密钥写入日志 | `core/middleware/middleware.go:376-390` |
| [core-taskspace-01](bug-hunt/core-taskspace.md) | 失锁后的重读把别人的相同写入当成自己的，CAS 出现两个成功者 | `core/taskspace/store.go:304-313` |
| [core-taskspace-02](bug-hunt/core-taskspace.md) | 宿主写的系统条目占用 MaxEntries 配额 | `core/taskspace/store.go:251` |
| [core-taskspace-03](bug-hunt/core-taskspace.md) | CheckKey 放行 C1 控制字符 | `core/taskspace/taskspace.go:303` |
| [tools-sub-09](bug-hunt/tools-sub.md) | HTTP 超时的小数与超大值使请求立即超时 | `tools/http/api_tool.go:239-243` |
| [tools-sub-10](bug-hunt/tools-sub.md) | 计算器把空格隔开的两个数连成一个 | `tools/compute/calculator_tool.go:79` |
| [tools-sub-11](bug-hunt/tools-sub.md) | 部分引擎正常返回空结果时误报全部失败 | `tools/search/search_tool.go:272-274` |
| [tools-sub-12](bug-hunt/tools-sub.md) | 没有 URL 的搜索结果只剩一条 | `tools/search/search_tool.go:289-301` |
| [tools-sub-13](bug-hunt/tools-sub.md) | 并发清理落盘文件时 Prune 报错并提前停止 | `tools/spill/spill.go:268-279` |
| [tools-sub-14](bug-hunt/tools-sub.md) | 命令未启动时退出码报 0 | `tools/shell/shell_tool.go:234-237` |
| [tools-sub-16](bug-hunt/tools-sub.md) | 参数含非法 UTF-8 时缓存撞键，返回另一组参数的结果 | `tools/middleware/caching.go:292-304` |
| [management-sub-05](bug-hunt/management-sub.md) | 图任务拒绝一个输入时，其他等待点也被标为拒绝 | `management/adapters/graph.go:103-117` |
| [management-sub-06](bug-hunt/management-sub.md) | 旧协议超过 64 轮输入时，提示被换成“依赖暂不可用” | `management/mcpserver/server.go:189-191` |
| [management-sub-07](bug-hunt/management-sub.md) | 创建版本返回的 Location 无法访问 | `management/httpapi/handler.go:209-211` |
| [management-sub-08](bug-hunt/management-sub.md) | 发布校验放行了确定无法构建的修订 | `management/adapters/archived.go:76-131` |
| [memory-sub-05](bug-hunt/memory-sub.md) | LOCOMO 一个字符串含多个证据时只取第一个 | `memory/memeval/dataset.go:161-166` |
| [memory-sub-06](bug-hunt/memory-sub.md) | `Sample` 的保底名额会再得一个余数名额 | `memory/memeval/dataset.go:219-234` |
| [memory-sub-07](bug-hunt/memory-sub.md) | 取消时丢掉已收集的组合错误 | `memory/memeval/run.go:105-107` |
| [memory-sub-08](bug-hunt/memory-sub.md) | 各轮题数不等时证据召回的权重不对 | `memory/memeval/score.go:158-177` |
| [memory-sub-09](bug-hunt/memory-sub.md) | `testPurgeInflight` 失败时泄漏写协程 | `memory/memorytest/memorytest.go:204-222` |
| [llm-09](bug-hunt/llm.md) | DeepSeek 流式缺少非 SSE 响应识别，配置错误被当成可重试断流 | `llm/providers/deepseek_stream.go:26` |
| [llm-10](bug-hunt/llm.md) | DeepSeek `Embed` 在基础地址带尾斜杠时请求双斜杠路径 | `llm/providers/deepseek.go:158` |
| [llm-11](bug-hunt/llm.md) | `ListModels` 的失败没有归类 | `llm/providers/openai_compatible.go:57-60` |
| [multiagent-04](bug-hunt/multiagent.md) | delegated_scope 的字段名写错时静默失去收窄 | `multiagent/handoff_tools.go:40` |
| [multiagent-05](bug-hunt/multiagent.md) | 吊销授权超时后，环境清理拿到已过期的 ctx | `multiagent/isolation.go:80-92` |
| [harness-10](bug-hunt/harness.md) | 启动失败的退出码靠匹配命令输出，会误判 | `harness/env/executor.go:213-217` |
| [harness-11](bug-hunt/harness.md) | 经 Checkpointed 无法删除部分符号链接 | `harness/env/checkpoint.go:118-121` |
| [harness-12](bug-hunt/harness.md) | Walk 起点不存在或不可读时返回 nil | `harness/env/localfs.go:377-383` |
| [harness-13](bug-hunt/harness.md) | 覆盖写入改变文件属组，未声明 | `harness/env/localfs.go:297-331` |
| [harness-14](bug-hunt/harness.md) | Checkpointed 没有释放会话记录的途径 | `harness/env/checkpoint.go:33,65-83` |
| [harness-15](bug-hunt/harness.md) | 删除容器失败时不报告 | `harness/env/executor.go:202-206` |
| [mcp-05](bug-hunt/mcp.md) | 非文本的错误结果丢失全部说明 | `mcp/remote/client.go:463-477` |
| [plugin-03](bug-hunt/plugin.md) | 已无 RequestErrors 的插件仍抬高其他插件的恢复次数 | `plugin/install.go:385` |
| [plugin-04](bug-hunt/plugin.md) | 合成结果与 hostSpec 共用 ToolOverrides | `plugin/install.go:346-404` |
| [plugin-05](bug-hunt/plugin.md) | 插件贡献带类型的 nil 工具时 Compose 崩溃 | `plugin/install.go:177-182` |
| [skills-04](bug-hunt/skills.md) | 目录只读一次，遇到合法的短读会静默截断 | `skills/fs.go:62` |
| [skills-05](bug-hunt/skills.md) | Source 标签中的 URL 被 path.Join 改写 | `skills/fs.go:38` |
| [store-02](bug-hunt/store.md) | 写入时间在锁外读取，并发写同一键时时间戳倒退 | `store/memory/memory.go:84-88` |
| [store-03](bug-hunt/store.md) | README 契约描述了已删除的接口和错误分类 | `store/README.md:3、9、11、13、15、17` |
| [cache-01](bug-hunt/cache.md) | 文档写"ttl <= 0 时取 5 分钟"，实际永不过期 | `cache/README.md:39` |
| [cache-02](bug-hunt/cache.md) | 并发写入时，条目上限淘汰会多删，也会在写入结束后仍超限 | `cache/simple_cache.go:343-354` |
| [cache-03](bug-hunt/cache.md) | 参数含非法 UTF-8 时，不同参数生成相同的键 | `cache/base.go:66-72` |
| [codec-05](bug-hunt/codec.md) | 带锚点的标量键使别名值变成字符串 | `codec/yaml/yaml.go:99-101` |
| [codec-06](bug-hunt/codec.md) | 经别名形成的重复键不报错 | `codec/yaml/yaml.go:57-58` |
| [codec-07](bug-hunt/codec.md) | `DecodeNext` 传入 opts 时丢掉 Decoder 上的解码钩子 | `codec/json/json.go:127-129` |
| [codec-08](bug-hunt/codec.md) | `Strict` 无法读回本包编码的部分时长 | `codec/json/json.go:170-184` |
| [codec-09](bug-hunt/codec.md) | `0755` 按八进制解析，与声明的 YAML 1.2 不符 | `codec/yaml/yaml.go:1` |
| [codec-10](bug-hunt/codec.md) | 编码未给 YAML 1.1 六十进制形式的字符串加引号 | `codec/yaml/yaml.go:200-218` |
| [codec-11](bug-hunt/codec.md) | `Convert` 对部分 map 类型仍会给 `json:"-"` 字段赋值 | `codec/convert.go:27` |
| [codec-12](bug-hunt/codec.md) | `UseNumber` 不写入 `any` 中预置的指针 | `codec/json/json.go:32-42` |
| [errors-04](bug-hunt/errors.md) | key=value 与 MySQL DSN 的部分合法写法未脱敏 | `errors/redact.go:74-92` |
| [interfaces-01](bug-hunt/interfaces.md) | godoc 称自报的中危等级会被清除，实际被采信 | `interfaces/tool.go:64-66` |
| [interfaces-02](bug-hunt/interfaces.md) | `Document.Clone` 不是深拷贝 | `interfaces/store.go:106-123` |
| [observability-06](bug-hunt/observability.md) | `AgentTracer.RecordError(ctx, nil)` 空指针 panic | `observability/tracer.go:46-50` |
| [observability-07](bug-hunt/observability.md) | `TraceHTTPRequest` 遇到 `Header` 为 nil 的请求会 panic，并留下未结束的 span | `observability/tracing_distributed.go:152-155` |
| [observability-08](bug-hunt/observability.md) | 以秒计的时长直方图使用毫秒量级的默认桶 | `observability/agent_metrics.go:66-79` |
| [observability-09](bug-hunt/observability.md) | 手动记录函数会在业务路径上 panic | `observability/metrics.go:42-143` |
| [observability-10](bug-hunt/observability.md) | 重放的失败模型调用仍计入时长直方图 | `observability/observer_metrics.go:153` |
| [observability-11](bug-hunt/observability.md) | README 的分布式示例不结束 span，照抄则这些 span 不会导出 | `observability/README.md` |
| [revision-01](bug-hunt/revision.md) | `Open` 新建目录后未同步父目录，掉电可能丢失整个归档 | `revision/archive.go:34` |
| [media-02](bug-hunt/media.md) | Google 密钥随跨主机重定向发给另一主机 | `media/image/google.go:78` |
| [media-03](bug-hunt/media.md) | 空图片被当作成功返回 | `media/image/minimax.go:102-107` |
| [media-04](bug-hunt/media.md) | 响应超过 40 MiB 时报成 JSON 损坏 | `media/image/openai.go:83` |
| [media-05](bug-hunt/media.md) | `TruncateError` 可能切断多字节字符 | `media/image/provider.go:110-111` |
| [utils-04](bug-hunt/utils.md) | 原始 query 含引号、尖括号或空格时，Debug 日志泄漏其后的密钥 | `utils/httpclient/client.go:229` |
| [utils-05](bug-hunt/utils.md) | `NewMultiCloser` 直接持有调用方切片，`Add` 会互相覆盖 | `utils/closer.go:117-119` |
| [utils-06](bug-hunt/utils.md) | `Config()` 把大小写不同的同名请求头记成两条，用它重建客户端时结果随机 | `utils/httpclient/client.go:275` |
| [utils-07](bug-hunt/utils.md) | URL 解析失败时，重试日志泄漏密码（默认日志级别即可见） | `utils/httpclient/client.go:205-214` |
| [testing-08](bug-hunt/testing.md) | 声明为深拷贝或副本的请求历史仍与外部共享数据 | `testing/mocks/scripted_client.go:145-163` |
| [testing-09](bug-hunt/testing.md) | 持锁调用使用方回调，回调读取替身状态时死锁 | `testing/mocks/mock_tools.go:201-215` |
| [testing-10](bug-hunt/testing.md) | 三个 `Reset` 不清除自定义行为 | `testing/mocks/mock_tools.go:117-125` |
| [testing-11](bug-hunt/testing.md) | `SetFunctionResponse` 不起作用 | `testing/mocks/mock_llm.go:65-69` |
| [testing-12](bug-hunt/testing.md) | `ScriptedClient` 的文本增量块没有累计内容 | `testing/mocks/scripted_client.go:129` |
| [testing-13](bug-hunt/testing.md) | `panictest.Run` 把已恢复的 panic 误判为崩溃 | `testing/panictest/panictest.go:35` |
| [testing-14](bug-hunt/testing.md) | 重放对失败操作的分歧判断有误，报告与实际处理不一致 | `testing/replay/replay.go:303` |
| [testing-15](bug-hunt/testing.md) | README 的 Harness 示例不能编译，且断言了不存在的事件 | `testing/README.md:413-424` |
| [evaluation-03](bug-hunt/evaluation.md) | 用量入账晚于转发，Token 阈值可能放过下一请求 | `evaluation/agentbench/meter.go:94-102` |
| [evaluation-04](bug-hunt/evaluation.md) | 标准答案带首尾空白的题目永远判错 | `evaluation/agentbench/run.go:209,213` |
| [evaluation-05](bug-hunt/evaluation.md) | 对比脚本在任务超时时不保留失败记录 | `evaluation/frameworkbench/run_comparison.py:75` |
| [scripts-04](bug-hunt/scripts.md) | macOS 上预发布序号总是算成 1 | `scripts/create_release.sh:63` |
| [scripts-05](bug-hunt/scripts.md) | 缺少比较链接时静默失败 | `scripts/finalize_changelog.sh:25-29` |
| [devtools-01](bug-hunt/devtools.md) | Writer panic 后，未写出的事件不计入 Dropped | `devtools/recorder.go:102-114` |
| [devtools-02](bug-hunt/devtools.md) | 拒收 events_dropped 事件时丢掉上游丢弃数 | `devtools/recorder.go:82、89、105、110` |
| [constants-01](bug-hunt/constants.md) | `DefaultModelResendAttempts` 的注释说默认共发 3 次，实际默认只发 1 次 | `constants/execution.go:5-10` |
| [constants-02](bug-hunt/constants.md) | `DefaultMemoryCommunityHubDegree` 的注释比实现少 1 | `constants/memory.go:54-55` |
| [constants-03](bug-hunt/constants.md) | A2A 与 HTTP 常量的 godoc 挂错对象，README 的文件清单与实际不符 | `constants/http.go:30-40` |
| [examples-03](bug-hunt/examples.md) | 退款提议缺少有效金额时，审批门禁按“无争议”自动退款 | `examples/multi-agent-patterns/main.go:345-355` |
| [examples-04](bug-hunt/examples.md) | multi-agent-patterns 的测试不检查场景结果 | `examples/multi-agent-patterns/main_test.go:42-44` |
