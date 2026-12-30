# P2/P3 修复方案（330 条）

- 分支：`fix/p2-p3`，基于 `fix/p1-rest`；全部完成后与前几批一起开 PR
- 来源：`docs/reviews/BUG_HUNT_R2_REPORT.md` 第 6 节第 6、7 批；每条的证据与修复方向见 `docs/reviews/bug-hunt-r2/` 各分报告（第一轮独有的条目见 `docs/reviews/bug-hunt/`）
- 原则：不考虑旧数据；先查关联逻辑再改；先有失败的复现测试再改代码；最小变更

## 1. 分组与文件归属

每组在独立工作树和分支 `p2/<组>` 上修改，只改本组目录及其文档，复核后合入 `fix/p2-p3`。

| 组 | 目录 |
|---|---|
| core | `core` 全部子目录 |
| builder | `builder`、`builder/contextpolicy` |
| memory | `memory`（含子目录）、`store`、`cache` |
| management | `management`（含子目录） |
| tools | `tools`（含子目录） |
| llm | `llm`、`media`、`codec`、`constants` |
| harness | `harness`、`execution`、`plugin`、`skills`、`evaluation` |
| agents | `multiagent`、`mcp`、`a2a`、`workflow`、`internal`、`interfaces`、`errors`、`revision` |
| support | `observability`、`utils`、`testing`、`devtools`、`examples` |
| ci | `scripts`、`.github/workflows`、`Makefile` |

## 2. 每条的处理规则

1. 先确认问题在当前代码上仍存在；前几批已顺带修掉的，注明由哪处修掉，不重复改。
2. 查清被改符号的全部调用方、godoc 与文档契约、现有测试断言，再决定改法。
3. 报告给出“改代码或改文档”两种改法时，取与现有公开契约一致、影响面小的一种。
4. 同根因的条目合并为一个提交，否则一条一个提交，可单独回滚。
5. 以下情况停手，不改代码，列入“需拍板或推迟”：
   - 要移除或改名公开符号、改持久格式或哈希输入、改变安全默认值；
   - 报告第 7 节的待定项：`tools-12`、`interfaces-r2-02`、`llm-r2-06`、`llm-01`；
   - 需要改到别组目录才能修完。

## 3. 风险与缓解

| 失败模式 | 缓解 |
|---|---|
| 修一处破坏另一处的既有行为 | 改前列调用方；跑本组与直接依赖包的测试；合入后跑全量 `-race` |
| 并行分支改到相同文件，合并时丢改动 | 按目录划定归属；`CHANGELOG.md` 只在合入时由一处统一写 |
| 为让测试通过而放宽既有断言 | 复核时逐个查看被修改的既有测试，须说明原断言为何是错的 |
| 测试只证明了新实现，没有证明原问题 | 每条记录修复前的失败输出 |
| 边界行为变化影响宿主 | 可观察的行为变化一律写入 `CHANGELOG.md` |

## 4. 结果

逐条的编号、改法、提交与修复前的失败证据见 `docs/reviews/p2-p3-fix/<组>.md`。

| 组 | 条数 | 已修 | 改文档 | 已被前批修掉 | 部分修复 | 推迟 |
|---|---|---|---|---|---|---|
| [ci](../reviews/p2-p3-fix/ci.md) | 21 | 19 | 1 | 1 | 0 | 0 |
| [core](../reviews/p2-p3-fix/core.md) | 35 | 33 | 2 | 0 | 0 | 0 |
| [tools](../reviews/p2-p3-fix/tools.md) | 36 | 32 | 3 | 0 | 0 | 1 |
| [llm](../reviews/p2-p3-fix/llm.md) | 35 | 28 | 5 | 0 | 0 | 2 |
| [harness](../reviews/p2-p3-fix/harness.md) | 41 | 39 | 2 | 0 | 0 | 0 |
| [agents](../reviews/p2-p3-fix/agents.md) | 38 | 31 | 2 | 1 | 1 | 3 |
| [builder](../reviews/p2-p3-fix/builder.md) | 23 | 19 | 2 | 0 | 0 | 2 |
| [memory](../reviews/p2-p3-fix/memory.md) | 27 | 25 | 2 | 0 | 0 | 0 |
| [management](../reviews/p2-p3-fix/management.md) | 26 | 25 | 1 | 0 | 0 | 0 |
| [support](../reviews/p2-p3-fix/support.md) | 51 | 47 | 3 | 0 | 0 | 1 |
| 合计 | 333 | 298 | 23 | 2 | 1 | 9 |

合计比标题的 330 条多 3 条：标题按 `BUG_HUNT_R2_REPORT.md` 的汇总数，本表按各组合并两轮分报告后的实际条目计，差异未逐条追溯。

推迟与部分修复的条目（上表为首轮结果；“后续”列是分支 `fix/deferred` 的处理）：

| 编号 | 首轮未改的原因 | 建议 | 后续 |
|---|---|---|---|
| `llm-r2-02` | 改持久缓存键 | 仅在配置了非零默认值时把摘要追加进 `CacheIdentity` | 已修：按建议；自定义头不计入，缓存指南已写明 |
| `llm-r2-06` | 改安全默认值 | 用 `option.WithoutEnvironmentDefaults()`，先确认影响范围 | 已修：按建议 |
| `tools-12`、`interfaces-01`（`interfaces-r2-02`） | 改安全默认值；两条是同一个决定 | 未登记工具自报中危时不采信，按高危处理（agents 组建议保留实现、只改 godoc，需统一） | 已修：自报低危、中危都不采信 |
| `mcp-03` | 换键会使在途运行重发远端调用 | 先保持文档限制 | 已改（不兼容旧键，PR #89），见 4.1 |
| `mcp-r2-01` | 须改等待的失效规则 | 身份不符时不作废等待 | 已修：在 `durable.Do` 中，`Resumable` 操作遇到内层因意图不同拒绝回放时保持待处理；`a2a/remote` 同样受益 |
| `multiagent-r2-03`（部分修复） | 改默认会话会影响共享空间写入判断 | 保持由宿主声明 | 已改，PR #90，见 4.2 |
| `builder-07`、`builder-r2-06` | 改哈希输入或持久记录 | 与下次持久格式变更一起做 | 已改（不兼容旧指纹，PR #89），见 4.1 |
| `llm-01` | 未对真实服务实测 | 是 400 时按 P1 修 | 已改（PR #89），见 4.1；12-30-2026 用 MiniMax 实测，缺字段不被拒绝，见 4.7 |
| `observability-r2-02` | 删除监控标签 | 删除 `llm.tokens`、`memory.size`、`chain.steps`，另加 token 计数器 | 已修：按建议，计数器为 `agent.llm.tokens.total` |
| `execution-r2-02`（已改文档） | 根因须改 `interfaces`、`memory` 公开接口 | 回退通知带上界 | 已修：`Rewound` 增加回退事件序号 `seq`，之后开始的轮次不受影响 |

另修：中间的取代者先随别的轮次退回而删除时，更早的关系此后无法恢复（`memory/memory.go` 的 `nextReplacement`）。

### 4.1 剩余四项的改法（分支 `fix/remaining`）

不兼容旧持久记录：升级前在途的运行须先完成或取消。

| 编号 | 改法 | 不能破坏的既有行为 |
|---|---|---|
| `mcp-03` | 每次外层操作执行维护一张调用序号表（`internal/execscope`，由 `durable.Do` 安装），按远端工具名计数；子操作键为 `mcp/call/<序号>/<轮次>/<工具名>`，等待键同理 | 结果未知的调用不重发；外发身份变化后恢复仍被拒绝，换回后可继续 |
| `builder-07` | `ThresholdHash` 的输入加 `TemperatureSet` | 其他字段的放行规则不变 |
| `builder-r2-06` | 失败尝试已流出内容、返回了部分回合，或回合是中断后重发的，记入持久回合记录的 `model_usage_lost`，并使 `usage_complete=false` | 未产生任何输出的失败（429、连接失败）不影响，`TestModelCacheRunCallAccounting` 保持通过；回放结果与首次一致 |
| `llm-01` | 请求体改写层为缺 `content` 的 `role=tool` 消息补空字符串 | 其余字段按原文保留（大整数不经 float64） |

`mcp-03` 的序号何时前进：

- 前一次成功：前进。同参的第二次调用会真正发到远端。
- 前一次失败，本次意图不同：前进。失败后可以换参数再调。
- 前一次失败，本次意图相同：不前进，返回原记录的失败，不重发。
- 前一次因意图不同被拒绝回放：不前进，换回原意图才能继续，避免跳过未核对的记录去发新调用。

已否决的做法：直接按调用次数递增，失败后的重试会换到新键并重发；把 `CallID` 放进键，直接 `Invoke` 时它可能是随机值，恢复时会重发；把参数哈希放进键，参数不确定（如含当前时间）时，恢复会从“拒绝”变成重发。

风险与缓解：

- 同一操作内并发调用同一工具，恢复时次序可能对调：第二个并发调用直接报错，要求各自包一层 `durable.Do`。此前并发调用也只会得到回放或意图冲突。
- 核对回调（`Reconcile`）里也调用同一工具，会占用执行体的序号：执行体使用自己的序号表。
- `usage_complete` 变得更严格，依赖它为 true 的宿主会看到更多 false：写入 CHANGELOG。
- 空 `content` 对拒绝空字符串的兼容服务无效：此前缺字段同样不合规范；尚未对真实服务实测。

### 4.2 `multiagent-r2-03`：`AgentStep` 默认独立会话（分支 `fix/agent-step-session`）

问题：`ctx` 已带会话 ID 时，未声明会话的 `AgentStep` 节点沿用图会话，绑定会话日志后，后面的节点看到前面节点的对话，并行分支写日志冲突。

| 位置 | 改法 |
|---|---|
| `multiagent/isolated_step.go` | `ctx` 已带会话 ID 时，每次节点访问绑定新的默认会话，派生方式与 `HandoffTools` 相同：持久图按 `DurableKey` 与节点名算出，恢复与重试时不变；其余每次随机。节点自己声明的会话仍优先，`ctx` 没有会话 ID 时行为不变 |
| `internal/execscope`、`memory` | 轮次读共享命名空间时，向运行级污点记录器写入一个内部标记；后续节点的图基线含该标记时，拒绝模型改写长期记忆，并把 `SharedParent` 记入轮次绑定 |
| `core/state`、`tools`、`workflow` | 内部标记不进入 `UnifiedState`、授权请求的 `TaintedBy` 与 `GraphSnapshot.Taint` |

为什么用污点通道：它已随图步骤、并行合并、检查点与持久操作记录传递，恢复后不丢；不可见的标记不会让“只授权、未读到内容”的运行变成受污染，从而多触发审批。

已否决的做法：在父会话日志登记兄弟会话，图会话本身没有写入者，并行分支会写冲突；只在内存登记，恢复后丢失；直接用 `source:memory` 判断，节点召回自己的私有记忆后也会被拒绝写入。

风险与缓解：

- 共享内容经图状态流到兄弟节点后被抄进私有记忆：由上面的标记拦截，先写失败用例。
- 标记泄漏到授权与审批：三个公开出口过滤，用例断言 `TaintedBy` 不含标记。
- 同一图会话多次运行时，节点不再自动看到上次运行的对话，会话级授权、工具结果缓存与落盘的大结果也不再跨节点共享：需要时由宿主声明 `Identity.SessionID`，写入 CHANGELOG 破坏性变更。
- 上次运行读过共享空间、本次撤销授权后，限制不再因图会话相同而延续：本次节点看不到上次对话；宿主自己把上次输出放进图状态时，须继续传授权。

### 4.3 取消与已完成结果、outbox 读错误、交接工具 schema（分支 `fix/stream-final`）

问题一：`core.StreamRunnable` 的执行源已经给出最终块、副作用已生效，此时 `ctx` 结束，结果会被换成取消错误；持久图恢复时会重跑节点。workflow 与 multiagent 各自绕过了一次，`AgentStep`、Builder 的 `AsRunnable` 仍受影响。

规则：执行源给出唯一最终块并返回 nil，就是成功，之后的取消不改变结果；没有最终块时，取消仍返回 `ctx.Err()`。

| 位置 | 改法 | 不能破坏的既有行为 |
|---|---|---|
| `core/stream_runnable.go` | 取消后仍接受最终块；中间块因取消发送失败不作废后面的最终块；终止块在取消后让出缓冲位再写，保证送达 | 执行源返回错误时保留其类型并附上取消原因；重复最终块、最终块后再发事件仍是错误；校验器出错即失败 |
| `multiagent/isolated_step.go` | 删除自建的 `isolatedRunnable`，改用 `core.NewStreamRunnable` | 清理在节点流关闭之后执行；无人读取时不阻塞 |
| `multiagent/step.go`、`workflow/execute.go` | 中间块因取消发送失败时继续读到流关闭，接受其后的最终块。按 `emit` 所用的 ctx 或错误类型判断，不看派生 ctx：父 ctx 先标记取消，派生 ctx 稍后 | 其他发送错误照旧立即失败；调用方未取消时不掩盖 `emit` 的失败 |
| `workflow/durable.go`、`durable_parallel.go` | 删除各自留存结果的变量 | 持久并行中，够数引起的取消仍按中止处理 |
| `workflow/parallel.go` | 分支返回时工作 `ctx` 已结束，仍按取消归类 | `CompleteAny`、`CompleteQuorum` 的分支归类不变 |
| `builder/runnable.go` | 取消后读尽事件，取内部的权威结果；已成功则返回。没有输出校验器时，校验步骤不再检查 ctx | 配置了输出校验器时，未经校验的结果不放行；`Handle` 不变，仍以取消为准 |
| `tools/dispatcher.go` 的 `AsRunnable` | 不改 | v0.85.0 的契约（`tools-01`）：结果写入记录，调用仍返回 context 错误 |

问题二：`OutboxDispatcher.Run` 遇到一次存储读错误就退出，此后不再投递；同一循环里的保存错误会上报并退避重试，`Worker` 的读错误也只上报。改为上报（kind `outbox_poll`）后按退避重试；启动认领失败、槽位被接管（`ErrManagementOwner`）仍返回。读取失败与结果保存失败分开计数，取较大者退避，避免一方成功清零另一方。

问题三：`HandoffTools` 的 schema 没有列出 `delegated_scope` 的字段。已决定不兼容在途旧数据，直接补进 schema；未知字段仍由解码拒绝，保留“可用字段”提示。工具定义改变，写入 CHANGELOG。

撤回：原计划改 `agentbench` 与 `testing/replay` 的数字比较。实测 `big.Rat.SetString` 自带指数上限，最坏约 14ms，不是真实缺陷。

风险与缓解：

- 按 `err` 判断是否取消的调用方，取消后可能收到成功结果：需要停止时应查自己的 `ctx`，写入 CHANGELOG 破坏性变更与执行契约。
- 并行的够数取消把已完成分支计为成功，改变汇合结果：两个并行入口显式保留原归类，现有用例须不改断言通过。
- 取消后写终止块阻塞：只有一个写入者，先让出缓冲位，用例覆盖无人读取的情况。
- 永久性读错误使投递器不再退出，宿主察觉不到：每次失败都上报，README 写明。

### 4.4 第二轮审查的存疑清单（分支 `fix/doubts`）

存疑项缺的是契约依据。逐条查代码、文档与官方资料后分为三类：修复、只补文档、维持现状。依据为官方资料的，核对日期均为 12-29-2026。

**一、停用的默认模型。** 未显式指定模型的宿主现在会直接失败或被上游改道。

| 常量 | 原值与状态 | 新值 | 随之必须处理的约束 |
|---|---|---|---|
| `DeepSeekDefaultModel` | `deepseek-chat`，官方定于 2026-07-24 停用 | `deepseek-flash` | 默认开启思考；`effort=none` 已能关闭；工具循环已回传 `reasoning_content` |
| `KimiDefaultModel` | `moonshot-v1-8k`，已下线 | `kimi-k3.2-flash` | `kimi-k3` 系列只接受固定采样参数，传其他值报错：不发 `temperature`、`top_p`，上限改发 `max_completion_tokens` |
| `MiniMaxDefaultModel` | `minimax-m2.7`，2026-11-18 退役 | `MiniMax-M3.1-Flash`（官方给 M2.7 套餐请求指定的去向） | `isMiniMaxM3` 按“包含 m3”判断，会对 M3.1 发送它拒绝的 `thinking: disabled`，须只匹配 M3；M4、M3.1 采样参数固定，不发送 |
| `SiliconFlowDefaultModel` | `Qwen/Qwen2-7B-Instruct`，2026-03-17 下线 | `Qwen/Qwen3.6-35B-A3B` | 无 |
| `GeminiDefaultModel` | `gemini-2.5-flash`，2026-12-01 起自动转到 `gemini-3.5-flash-lite` | `gemini-3.5-flash-lite`（与上游现有改道一致） | 无 |
| `OpenAIImageDefaultModel` | `gpt-image-1`，2026-10-23 关停 | `gpt-image-2.5-flare` | `gpt-image` 前缀已不发 `response_format` |
| `DeepSeekDefaultEmbeddingModel` | `deepseek-embedding`，官方未列出任何嵌入模型 | 删除常量；`Embed` 未指定模型时在发送前返回 `KindInvalidInput` | 破坏性变更 |

**二、修复。**

| 来源 | 位置 | 改法 | 不能破坏的既有行为 |
|---|---|---|---|
| #91 的 CI 偶发失败 | `managementtest/fixture.go` `ReadySession` | 会话就绪后再等 `create_session` 命令离开待处理状态，才停止工作器 | 只改夹具，不改断言 |
| management S1 | `worker.go` `start` | 续跑时授权返回 `ErrManagementNotFound` 按拒绝处理，命令转 `blocked` | 对外仍不透露资源是否存在；其他错误照旧上报重试 |
| management S2 | `worker.go`、`outbox.go` 的认领 | 认领返回错误且不是 `ErrManagementOwner` 时，尽力释放自己的槽位 | 释放只作用于自己的 `OwnerID`；仍返回原错误 |
| management S3 | `outbox.go` `Run` | 同一实例并发第二次 `Run` 返回 `ErrManagementConflict` | 顺序重跑仍允许 |
| management S4 | `terminal.go` `finishTerminal` | 进入终态时清空 `Waits` | `finish` 中已有的清空不变 |
| llm A | `openai.go`、`deepseek_stream.go` | 放开 SDK 每次读取 300 个非数据行的上限（DeepSeek 排队时持续发保活注释） | 空闲时限仍只认数据，保活注释不续期，写入 godoc |
| llm B | `provider_error.go` | 流内错误的数字 `code` 在 400–599 时当作状态码（OpenRouter 即如此） | 字符串 code 的映射不变 |
| core 1 | `observe/log.go` | 用量日志只输出已知字段，补缓存与推理 Token | 已知为 0 的字段照常输出 |
| core 2 | `observe/event.go` | 等待审批或输入时 span 不标 Error | 真实失败与 panic 仍为 Error |
| errors | `ModelMessage` | 按分支依次取首个可见文本 | 仍只取 `ModelVisible`；单分支结果不变 |
| evaluation S1、S2 | `retrieval.go`、`budget.go` | 先去重再算名额与排名；等待串行名额时响应 `ctx` | `BudgetClient` 零值可用；名额仍持有到流结束 |
| builder 1 | `configurable_agent.go` | `ErrorHandler` 返回 nil 时保留原错误，补 godoc | 返回非 nil 时照旧替换 |
| builder 4 | `handle.go` | 中间件吞掉失败的轮次后，后续轮次能看到该轮输入（只记文本，图片不写入历史） | 成功轮次的历史不变 |
| multiagent S-1、S-2 | `handoff.go`、`handoff_tools.go` | 停止原因与最后失败都写入交接包；`ErrReplayOnly`、`ErrDispatcherReentry` 上抛 | 二者相同时不重复 |
| plugin | `install.go` `Compose` | `Contribute` 的 panic 转为 `PanicError` | 普通错误不变 |
| core-session | `session/file.go` | 目录同步失败时截断已写内容，与 `Sync` 失败一致 | 成功路径不变 |
| memory D2 | `memory.go` `Prune` | 新增 `Edge.InvalidatedAt`，被取代关系的保留期从处理时间算起 | `InvalidAt` 仍为对话时间 |
| memory-sub 3 | `memorytest.go` | 清空前确认写入已经开始 | 只加强用例 |
| tools-sub | `api_tool.go` | 拒绝 168.63.129.16（Azure 平台地址） | 显式配置 `baseURL` 的行为不变 |

**三、只补文档。** `WithObserver(nil)` 表示未设置，会回落到作用域上的观察者；`ByteCache` 切片归属；`Skills.Select` 对 `fs.FS` 内链接的例外；`GraphFactory` 的节点中断一律是输入等待，需要审批应使用图审批；`memeval.Memory` 灌入全部会话；`MEMORY_G2_DERIVATION.md` 第 14 节与正文的矛盾。

**四、维持现状。** 普通记忆任务的重试间隔（memory D1）；builder 3（内置提供方断流时已报错，现有测试依赖宽松行为）；`tools` 撤销代际；LOCOMO 多引用；execution 的 `RewindSession`；apicheck 对测试文件的取舍；fork 触发发版；`processgroup.Kill` 的 EPERM（第二轮终审已撤回）。独立复核更正：memory D1、`tools` 撤销代际、LOCOMO 多引用后来已修复，不再属于维持现状。

核对后移出修复清单：mcp nil 参数发成空对象在提交 `4163554b` 中已修好，`TestNilArgsSentAsObject` 覆盖。

发版：#91 以合并提交合入，提交标题不符合约定格式，自动发版判为无需发版。它的条目仍在 `[Unreleased]`，随本批一起发布，因此本批须用 squash 合并并保留约定格式的标题。

风险与缓解：

- 换默认模型改变费用、延迟与输出，DeepSeek、Kimi 默认会思考，`max_tokens` 过小可能只剩思考内容：写入 CHANGELOG 破坏性变更，指南写明生产应显式指定模型。MiniMax 已于 12-30-2026 实测（见 4.7），其余供应商未用真实密钥验证。
- 按模型名省略采样参数会静默丢弃宿主设置的温度：与 OpenAI 推理模型现有做法一致，前缀限定到官方写明“固定”的系列，指南写明。
- `ErrManagementNotFound` 若来自任务本身已删除，误转 `blocked` 会留下无主命令：只包住两处 `Authorize` 调用，存储层的 NotFound 不受影响。
- 认领失败后释放可能误放他人的槽位：释放事务自带 `OwnerID` 校验，不匹配即放弃。
- `ErrorHandler` 返回 nil 的宿主会开始收到错误：此前得到的是没有输出的“成功”，写入 CHANGELOG。

### 4.5 收尾七项（分支 `fix/goagent-finish`）

逐项核对关联代码后，五项修复，两项维持现状。

**一、修复。**

| 项 | 位置 | 根因 | 改法 | 不能破坏的既有行为 |
|---|---|---|---|---|
| 发版判定漏发 | `auto-tag.yml` | 只看提交标题。合并提交和中文标题不符合约定格式，判为不发版（#91 因此没有触发） | 仍在工作流步骤内判定（`scripts/changelogcheck` 已能直接执行该步骤）。约定格式没有得出升版时，再看主线上标题不合约定格式的提交：它给 `[Unreleased]` 新增了条目就发版，级别按新增标题取（破坏性 → major，新增 → minor，其余 → patch） | `docs:`、`chore:`、`ci:` 等提交改更新日志仍不发版；归档提交只移走条目，不发版；约定格式的判定结果不变 |
| 结果信封写不进会话日志 | `worker.go` `execute`、`confirmOutcome` | 执行结果已知，仅信封保存失败就丢弃结果、停在 attention | 错误属于可重试一类时，上报 `outcome` 后照常用真实结果提交任务；没有信封时 `ResultRef` 留空 | 权限、归属冲突、内容损坏仍停在 `outcome_unconfirmed`；任务库也写不进时由恢复流程重新 `Inspect`，与现在相同 |
| 没有 `Operations` 的 attention 无法核对 | `task.go` `sameOperations` | 两边都为空时一律判不相符 | 两边都为空视为相符，由宿主的核对记录授权继续。`native.Reconcile` 收到空列表时不再要求覆盖未决调用：没有结论的调用在续跑中照常停下，并写进 `Operations`，宿主再逐项核对。核对续跑再次停在已决定的审批点时，审批记录回到 `pending`（决定没有被采纳，否则任务停在没有待决审批的等待状态） | 任务有未决操作时，核对记录必须逐一列出；证据摘要、核验人、版本、结论的检查不变 |
| 待恢复任务的命令等宿主处理时，取消一直等待 | `task.go` `CancelTask` | 不等宿主阻塞命令的规则只用于 attention | 待恢复任务（`RecoveryNeeded`）同样适用：命令全部在等宿主时直接取消 | 没有任何命令的待恢复任务仍拒绝取消；有会自动重试的命令时仍先核对 |
| MCP、A2A 看不出回答已接纳 | `protocol/service.go` `TaskView` | 视图只有等待点 | 新增 `resume_accepted`，任务停在等待点且已有未结束的恢复命令时为 `true` | 其他情况不输出该字段；`View` 不查库 |

**二、维持现状。**

| 项 | 理由 |
|---|---|
| 普通构建错误停在 `start_failed`，不自动重试 | 宿主用 `RetryableBuildError` 声明“可以重试”是既有契约；对未声明的错误自动重试，会让配置错误的任务无限循环。上面第三项完成后，宿主修好原因即可提交核对继续，不再只能取消 |
| 命令因 `RetryableBuildError` 阻塞时，取消待核对的任务仍要等到构建恢复 | 既有用例明确要求先核对旧执行：已完成的结果优先于取消，提前终结会丢掉它。宿主不想再等时，可停用 Agent 或撤销恢复权限，命令转为等宿主处理后即可取消 |
| K-17 完成记录过期后重跑 | 水位判重要么按命名空间，要么按会话。按命名空间时，等待审批超过保留期的轮次第一次登记也会被当成旧任务丢弃，记忆静默丢失。按会话时，水位随会话数无限增长，回退后按截断区间重新登记的任务会被误判为已完成。现状的代价只是重放时多一次抽取，遗忘过的内容已由 `LastForgetSeq` 挡住 |

**三、风险与缓解。**

- 信封缺失且任务库随后也写失败：恢复流程重新 `Inspect`，失败的执行可能再跑一次。改之前 attention 的写入同样会失败并进入同一流程，没有新增风险；工具操作仍受 `durable.Do` 约束。
- 自定义 `RuntimeReconciler` 会收到空的 `OperationRefs`：只有宿主主动记录空列表的核对才会发生。原生运行时由 `durable.Do` 保证只执行一次的工具不重跑，用崩溃加构建失败的端到端用例确认。
- 发版判定误触发：只看标题不合约定格式的主线提交，且必须新增条目；用归档提交、文档提交和 #91 的真实历史作用例。
- 模型请求中断造成的 attention 核对后会再次进入 attention：文档写明仍只能取消。

### 4.6 四项推迟项的验证（用户已确认按推荐处理：goagent #97 只补说明与用例，未改产品代码）

基线 `76e4a2ed`（#95 分支头），用临时探针实测，探针未提交。

| 项 | 问题是否成立 | 实测 | 推荐 |
|---|---|---|---|
| D-07 单活动 Worker | 部分成立：不能多实例分担负载；故障接管宿主现在就能做，但没有文档 | 主机存活时备机认领返回 `ErrManagementOwner`；主机崩溃后宿主读 `workers/__system/default` 取属主与代次、调 `RecoverWorkerSlot`，新 Worker 接管并跑完原任务。旧进程仍在执行时被误回收：任务只执行 1 次，新 Worker 采用旧进程的结果，旧进程以 `ErrManagementOwner` 退出 | 补主备接管说明与两个回归用例，不改槽位模型 |
| K-05 绑定 `*builder.AgentOutput` | 不成立为接入障碍：只有类型依赖 | 不经 `builder.Build` 的 Agent 直接返回 `*builder.AgentOutput`，在 `AgentStep`（普通、持久）与 `HandoffTools` 中均正常运行 | 补示例说明与一个用例，不抽接口 |
| K-09 单一模块 | 依赖体积不成立；版本抬升是推断 | 只用内核的宿主 `go mod tidy` 后，编译进来的模块：`core/durable` 6 个、`builder` 与 `multiagent` 各 8 个、`management` 9 个（均含 goagent），不含 LLM SDK 与 gRPC。contrib 没有用 `exclude` 处理冲突，`replace` 都是仓库内互引 | 不拆，触发条件不变 |
| E-05③ 会话日志不压缩 | 只在一种场景成立：状态持续变大的图把快照写进会话日志 | 见下表 | 补说明，图快照用独立的 `durable.Store`；不做压缩 |

会话日志实测：

| 场景 | 日志大小 | 被后续快照覆盖的占比 |
|---|---|---|
| Agent 20 轮 × 5 次工具调用，结果 1 KiB | 0.63 MiB | 24.2% |
| 同上，结果 8 KiB | 1.99 MiB | 7.6% |
| 图 10 轮，状态每轮增加约 4 KiB | 0.64 MiB | 93.6% |
| 图 40 轮，同上 | 9.8 MiB（改用 `durable.FileStore` 为 0.16 MiB） | 98.4% |

首次读取：13 MiB 约 49 ms，160 MiB 约 0.49 s。读取耗时不是问题，问题只在图快照的磁盘占用按轮数平方增长。

**不采用的做法。**

- D-07 按分区多槽：`recover` 与 `poll` 都是全库范围，contrib 的 PostgreSQL Store 写事务又共用一把全局锁。改动涉及恢复、命令路由和存储，且写入仍串行。没有扩展需求时不做。
- K-05 抽结果接口：破坏公开签名，没有新增能力。
- 日志删除旧快照：序号须连续，分叉以日志前缀哈希核对，重放与预算读取旧快照；普通 Agent 会话最多省 24%。
- 日志按行透明压缩：Agent 会话压到 25%–59%（合成数据），但改文件格式，图快照的平方增长仍在。

**风险与缓解。**

- 误回收仍存活的主机：探针在单进程内用内存 Store 验证。跨进程时依赖会话 Store 的锁：`session.FileStore` 只在本机有效，多机须用带租约的 Store。说明中写明这一前提。
- 主机崩溃后租约未到期：新 Worker 拿不到会话锁，任务以 `session_locked` 重排，到期后继续。接管时间不会短于租约时长。
- 图快照移出会话日志后，会话分叉不带图快照，management 原生运行时的核对也只读会话日志。说明限定为宿主直接运行的图；management 任务内的图维持现状。

### 4.7 MiniMax 真实密钥实测（12-30-2026）

OpenAI 兼容端点 `https://api.minimaxi.com/v1`，模型为 v0.89.0 的默认值 `MiniMax-M3.1-Flash`。

| 检查 | 结果 |
|---|---|
| `llm-01`：`role=tool` 消息缺 `content` | HTTP 200，正常回答 |
| 同一请求，`content` 为空字符串（修复后的写法） | HTTP 200，正常回答 |
| 同一请求，`content` 为“已登记” | HTTP 200，正常回答 |
| goagent Builder 端到端，工具返回空结果 | 默认模型可用，工具执行 1 次，回答正确 |
| `scripts/provider_live.sh minimax`（Anthropic 协议） | 通过：请求 2、工具效果 1；重放新增请求 0、新增效果 0 |

结论：`llm-01` 在 MiniMax 上没有危害，修复后的写法也被接受，不升 P1。OpenAI、DeepSeek、Kimi 等是否拒绝缺字段的消息仍未实测，补空字符串的修复保留；其他供应商的新默认模型同样未实测。

### 4.8 contrib 发布（12-30-2026，全部要求 goagent v0.89.0）

| 批次 | 提交 | 标签 |
|---|---|---|
| 1 | `a3ecaec6`（#42） | acp v0.9.0、cache/redis v0.8.0、durable/gormstore v0.7.0、durable/pgstore v0.15.0、httpagent v0.8.0、management/harness v0.5.0、memory/pgvector v0.8.0、memory/qdrant v0.8.0、retrieval v0.11.0、tools/database v0.10.0、tools/practical v0.11.0 |
| 首发 | `ea8b1f4a`（#43，先把模块加入 CI） | tools/search v0.1.0 |
| 2 | `c285a245`（#44，改用 retrieval v0.11.0、pgstore v0.15.0） | document v0.9.0、management v0.9.0、retrieval/cohere v0.10.0、retrieval/qdrant v0.9.0、retrieval/vertexai v0.9.0 |
| 3 | `1c2f93b8`（#45，改用 document v0.9.0、retrieval v0.11.0） | document/pdf v0.9.0 |

发布后在独立模块中从 Go 官方代理拉取 18 个版本并编译通过（management 只验证 `management/pgstore` 子包）。`integration/distributedmemory` 不发布。
