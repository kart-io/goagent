# Changelog

All notable changes to GoAgent will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.90.0] - 2026-12-30

### 破坏性变更（`constants`、`llm/providers`）：Ollama 默认模型改为 `llama3.1`

- **`constants.OllamaDefaultModel` 由 `llama2` 改为 `llama3.1`**：`llama2` 不支持工具，此前不指定模型就运行带工具的 Agent 会收到 400。
- 迁移：先运行 `ollama pull llama3.1`（只装了 `llama3.1:8b` 等其他标签时也需要）；要继续使用 `llama2`，请设置 `OLLAMA_MODEL=llama2` 或 `llm.WithModel("llama2")`。

### 修复（`tools`、`core/taskspace`、`management`）：执行超时、授权撤销与失锁的边界情形

- **`Around` 自设超时后的迟到成功按成功返回**：工具已生效且调用方的 ctx 未结束时，返回结果，不再连同超时错误丢弃。
- **只在内存中的授权可被其他实例撤销**：同一 `GrantStore` 上由另一个 `Pipeline` 撤销后，本实例不再沿用内存里的授权。
- **工作区保存出错且租约已丢失时返回错误**：此前保存超时等错误本身不含失锁信息时，可能误报写入成功。
- **恢复执行的 trace 连到上一次尝试**：`Attempt` 增加 `TraceParent`（JSON `trace_parent`），续跑的 span 以链接指向上一次尝试的 span。

### 修复（`memory`、`builder`）：共享记忆隔离、关系清理与上下文别名

- **同一节点内先前的 Agent 读过共享记忆后，后续 Agent 不能写用户记忆**：此前只检查图的前序节点与会话。
- **`Prune` 不再过早删除旧版本写入的失效关系**：这些关系没有 `InvalidatedAt`，改按 `InvalidAt` 计算保留期。此前升级后首次清理就会删除。
- **卸载结果的短别名不再与摘要或正文提到的编号重复**：其他实例恢复会话时，新别名从已提及的最大编号之后开始。
- **`ToolErrorFeedback` 遇到无法编码的工具结果时说明工具已执行**：避免模型误以为没有执行而重复调用。

### 修复（`llm/providers`、`media/image`、`observability`）：中断识别、密钥保护、错误分类与指标

- **DeepSeek `finish_reason=aborted` 按可重试错误返回**：与 `insufficient_system_resource` 相同。新增常量 `constants.FinishReasonAborted`。
- **Gemini 密钥与自定义请求头不随重定向发往其他主机**。
- **生图网络错误与 HTTP 200 中的错误带错误分类**：可用 `agentErrors.IsRetryable` 判断是否重试。
- **丢弃事件后 `goagent_inflight` 不再长期偏高**：重新计数，只含丢弃之后开始的生命周期。

### 修复（`llm/providers`、`internal/processgroup`、`core`、`revision`、`harness/env`、`mcp/remote`）：Kimi 错误分类、空工具结果、误杀进程与 Windows 文件存储

- **Kimi 欠费不再当作限流重试**：`exceeded_current_quota_error` 按不可重试返回。Kimi 流内的其他错误类型也按文档映射到状态码。
- **Anthropic 工具结果为空或只有空白时省略 `content`**：此前发送空白文本块，服务端会拒绝整个请求。
- **命令已回收且进程编号被复用时不再误杀无关进程组**：命令仍有后台进程时照常清理。
- **Windows 上文件存储可以写入**：系统不支持同步目录，此前写入会报 `Access is denied`。现在跳过这一步，掉电后最近一次新建或改名可能丢失。`durable.FileStore` 的 `RemoveScope` 此前因文件锁一律失败，读写并发时改名、打开与删除会偶发 `Access is denied`，现已修复：后者最多重试 2 秒。`PruneRemoved` 在 Windows 上清空墓碑而不删除，每个已删除的作用域留下一个空文件。
- **`LocalFS.Remove` 返回后掉电不再恢复被删文件**：删除后同步所在目录，与 `WriteFile` 一致。
- **远端 MCP 工具结果不再把服务端信息交给模型**：2026-07-28 协议的服务端在每次结果的 `_meta` 中附带自身名称、版本与图标，内嵌图标可达数 KB，此前每次调用都会进入模型上下文。

### 修复（`core/durable`、`core/session`、`memory/memeval`）：已生效的写入可识别，评测不再误判

- **写入已生效但后续步骤失败时返回 `durable.ErrCommitIncomplete`**：用于 `durable.FileStore` 的 `Save`、`SaveAll` 与 `session.FileStore` 的 `AppendAll`、`Fork`。此前同步目录失败返回普通错误，调用方会以为没有写入。底层错误仍可用 `errors.Is` 判断。
- **评测按整词解析判定**：`not yes`、`yesterday` 不再算作正确。官方脚本只看是否包含 `yes`，这类回复的得分会与官方不同。

升级须知：

- 收到 `durable.ErrCommitIncomplete` 时重新读取当前状态，不要按未写入处理；掉电后这次写入仍可能丢失。
- 配置了 `GrantStore` 时，同一租户与会话的任何一次撤销都会使只在内存中的授权（没有 `Subject` 或无法编码）失效，须重新审批；没有 `Subject` 的调用现在也会读取存储。
- 带有效 span 的管理端执行会多写一次 `Attempt`；按写入次数断言的宿主须相应调整。
- `goagent_inflight` 在丢弃事件后会暂时偏低，直到当时仍在执行的调用结束。

## [0.89.1] - 2026-12-30

### 修复（`tools`、`core/durable`）：已生效的操作不再误重跑，找回的结果不再丢失来源

- **工具成功但结果无法记录时按结果未知处理**：结果含 NaN 等无法编码的值，或写回门禁、产物处理失败时，操作记录以 `effect_unknown` 失败，只设 `RetryFailed` 的工具不会重跑。此前记为普通失败，恢复时会重复执行副作用。返回的错误同时含具体原因。
- **`Reconcile` 找回的结果保留不可信来源**：执行期间读到的新来源立即写进 pending 记录。此前只在最终保存时写入，进程在这之前退出后，找回的结果会被当作可信内容。

### 修复（`llm/providers`、`builder`）：DeepSeek 因资源不足中断的输出不再当作完整结果

- **`finish_reason=insufficient_system_resource` 按可重试错误返回**：正文与工具调用都适用，不完整的工具参数不会执行。此前按正常结束处理。新增常量 `constants.FinishReasonInsufficientResource`；自定义客户端返回该值时，Agent 与上下文压缩同样按未完成处理。

### 修复（`builder`）：长期记忆补登不再只补最近一轮

- **连续多轮登记失败后全部补登**：下一轮开始前补登 24 小时内结束且未登记的轮次，每次最多补最近 16 轮，按旧到新登记。此前只补最近一轮，更早的轮次永久丢失。

升级须知：

- 持久执行中每出现一个新的不可信来源，会多写一次存储；按写入次数计量或断言的宿主须相应调整。

## [0.89.0] - 2026-12-29

### 变更（`management`）：停下的任务有核对出口，已知结果不再因日志写失败而作废

- **没有 `Operations` 的 attention 可以核对续跑**：核对记录的 `OperationRefs` 与 `Task.Operations` 都为空时视为一致，任务继续执行。此前只能取消。仍未决的写工具不会重跑，而是列入 `Task.Operations` 再次停在 attention；模型请求与 `mcp/call` 中断的任务会再次停在 attention，仍只能取消。
- **结果信封持续写不进时照常提交结果**：暂时性写失败超过 `PersistTimeout` 后，任务以真实结果结束，`ResultRef` 为空，原因经 `Config.Report("outcome", err)` 上报。此前停在 attention（`outcome_unconfirmed`）；权限错误等不可重试的失败仍是如此。
- **待恢复任务可以直接取消**：续跑命令因权限、Agent 停用或缺少实现而阻塞时，取消立即生效。此前一直等到宿主处理该命令。
- **核对续跑会重开未采纳的审批**：任务回到已决定但尚未采纳的审批点时，审批回到 `pending`，可重新决定。
- **`TaskView` 新增 `resume_accepted`**（A2A `metadata.goagent`、MCP structuredContent）：已有回答在等待处理时为 true，调用方不要重复提交。

升级须知：

- 依赖 `ResultRef` 的宿主须处理成功任务的 `ResultRef` 为空的情况，此时读取 `Task.Result`。
- 自定义 `Reconciler` 可能收到 `OperationRefs` 为空的核对记录，须自行确认能否继续。

### 修复（CI）

- **自动打标签识别标题不合约定格式的提交**：合并提交与中文标题按它新增的更新日志条目判定版本级别。此前这类提交不触发发版。

## [0.88.0] - 2026-12-29

### 破坏性变更（`core`、`builder`、`multiagent`、`workflow`）：执行完成后才取消，不再丢弃结果

- **已经完成的执行返回成功结果**：`core.StreamRunnable`、`ConfigurableAgent.AsRunnable`、`AgentStep` 和图节点在执行完成后、结果交付前被取消时，返回该结果。此前返回 context 错误，结果被丢弃，持久图恢复时会重跑已完成的节点，重复其副作用。未完成的执行照旧返回 context 错误。
- **`StreamRunnable.Stream` 保证送达终止块**：缓冲已满且无人读取时，会丢弃一个未读的中间块来放入终止块。此前取消时终止块可能丢失。

升级须知：

- 不要用 `ctx.Err()` 判断 `StreamRunnable` 的成败，以终止块或 `Invoke` 的返回值为准。取消后不应继续的调用方，须自查自己的 context。
- 自定义执行源在取消后仍可提交最终块；中间块的 `emit` 照旧返回 context 错误。

### 破坏性变更（`constants`、`llm`、`builder`）：更换已停用的默认模型，错误处理器不再吞掉错误

- **默认模型更换**：原默认模型已停用、下线或被上游改道，未指定模型的宿主会受影响。

  | Provider | 原默认 | 新默认 |
  |---|---|---|
  | DeepSeek | `deepseek-chat` | `deepseek-flash` |
  | Kimi | `moonshot-v1-8k` | `kimi-k3.2-flash` |
  | MiniMax | `minimax-m2.7` | `MiniMax-M3.1-Flash` |
  | SiliconFlow | `Qwen/Qwen2-7B-Instruct` | `Qwen/Qwen3.6-35B-A3B` |
  | Gemini | `gemini-2.5-flash` | `gemini-3.5-flash-lite` |
  | OpenAI 生图 | `gpt-image-1` | `gpt-image-2.5-flare` |

- **删除 `constants.DeepSeekDefaultEmbeddingModel`**：DeepSeek 没有列出嵌入模型。`DeepSeekProvider.Embed` 未指定嵌入模型时，在发送前返回 `KindInvalidInput`。
- **采样参数固定的模型不再发送 `temperature` 与 `top_p`**：适用于 `kimi-k3*`、`MiniMax-M3.1*`、`MiniMax-M4*`，对它们设置的温度不生效；`kimi-k3*` 的输出上限改用 `max_completion_tokens` 发送。
- **`ErrorHandler` 返回 nil 时保留原错误**：此前这次运行会以没有输出的“成功”结束。

升级须知：

- 生产环境应显式指定模型。新默认模型的费用、延迟与输出都不同；DeepSeek、Kimi 的默认模型会先思考，`MaxTokens` 过小可能只得到思考内容。新默认值依据官方文档选定，未用真实密钥实测。
- 使用 DeepSeek 兼容端点做嵌入的宿主，用 `llm.WithEmbeddingModel` 指定模型。
- 靠 `ErrorHandler` 返回 nil 忽略错误的宿主，改为在调用处处理返回的错误。

### 变更

- **交接工具的 schema 列出 `delegated_scope` 的字段**：此前模型传错一次才知道可用字段。工具定义因此改变，升级前先完成或取消使用 `HandoffTools` 的在途持久运行，否则恢复时报 `ErrOperationIntentChanged`。

### 修复

- **投递器读取失败后重试**：`OutboxDispatcher.Run` 读取投递记录失败时，经 `Config.Report`（kind `outbox_poll`）上报并按退避重试。此前一次数据库瞬断就会让投递器退出。失去执行宿主归属（`ErrManagementOwner`）时仍返回错误。
- **长时间排队的流不再中断**（`llm`）：OpenAI 兼容客户端此前连续收到 300 行保活注释就报错。现在只受空闲时限与总时限约束，保活注释不延长空闲时限。
- **流内错误的数字 `code` 按 HTTP 状态码分类**（`llm`）：如 OpenRouter 的 429 现在归为限流，此前按 `type` 归类。
- **关闭思考只对 MiniMax M3 发送**（`llm`）：M3.1 拒绝该参数，此前对它设置 `none` 会使请求失败。
- **续跑被授权器以 `ErrManagementNotFound` 拒绝时，命令转为 `blocked`**（`management`）：此前命令一直待处理，每次轮询都重试并上报。
- **认领槽位失败后释放自己的槽位**（`management`）：此前须等租约到期。同一个 `OutboxDispatcher` 并发第二次 `Run` 返回 `ErrManagementConflict`，任务进入终态时清空等待点。
- **失败轮次的输入留在历史中**（`builder`）：中间件吞掉失败后，后续轮次能看到该轮的文本输入。
- **交接包同时记录停止原因与最后一次失败**（`multiagent`）：两者不同时都写入 `OpenQuestions`。委托执行返回的 `ErrReplayOnly`、`ErrDispatcherReentry` 直接上抛，不再作为工具结果交给模型。
- **关系的保留期从失效处理时间算起**（`memory`）：新增 `Edge.InvalidatedAt`。此前按对话中的失效时间计算，刚被取代的旧关系可能立即被 `Prune` 删除。
- **首次写入会话时目录同步失败，撤回已写内容**（`core/session`）：与文件同步失败一致，重试不会重复写入。
- **日志与追踪**（`core/observe`）：用量日志补上缓存与推理 Token；等待审批或输入的 span 不再标为错误。
- **多分支错误都能给出模型可见文本**（`errors`）：`ModelMessage` 按顺序取首个可见的分支。
- **插件 `Contribute` 的 panic 转为 `PanicError` 返回**（`plugin`）：此前直接向调用方抛出。
- **评测**（`evaluation`）：重复的检索结果不再占用名额；`BudgetClient` 等待串行名额时响应取消。
- **HTTP 工具拒绝 Azure 平台地址 `168.63.129.16`**（`tools/http`）。

## [0.87.0] - 2026-12-29

### 破坏性变更（`mcp/remote`、`builder`）：同一操作内的多次远端调用各自执行，用量缺失如实报告

- **同一持久操作内可多次直接调用 MCP 工具**（`mcp-03`）：使用 `WithDurableInput` 时，每次调用各有日志记录。此前第二次同参调用不发请求，直接返回第一次的结果；参数不同则报 `ErrOperationIntentChanged`。失败后同参再调仍返回已记录的失败，不重发；换参数则是新的调用。同一远端工具的并发直接调用改为报错，须各自包一层 `durable.Do` 或经 Dispatcher 调用。
- **`usage_complete` 计入失败尝试的消耗**（`builder-r2-06`）：已有输出的失败尝试被重试或替换，或中断后重发请求时，值为 false。此前为 true，而累计用量少算了这部分。没有任何输出的失败（如 429、连接失败）不影响。
- **回合迁移区分“未设置温度”与“显式 0”**（`builder-07`）：两者之间的变化须由 `AllowThresholdRelaxation` 放行。此前只放行措辞也会通过。

升级须知：

- 升级前先完成或取消在途的持久运行。`WithDurableInput` 的日志键已改变，旧记录不会被识别，恢复在途运行会**重新发送已完成的远端调用**。
- 仅靠指纹放行迁移的在途回合，恢复时须同时设置 `AllowThresholdRelaxation`，或用 `PriorIntents` 给出旧意图。

### 破坏性变更（`multiagent`、`memory`）：图节点默认使用独立会话

- **`AgentStep` 每次节点访问使用独立会话**（`multiagent-r2-03`）：`ctx` 已带会话 ID（如 `execution.Scope`）时生效，恢复时不变。此前节点沿用图会话，绑定会话日志后，后面的节点会看到前面节点的对话，并行分支会因写冲突失败。节点自己设置的 `Identity.SessionID` 仍优先。
- **共享记忆的写入限制跨图节点传递**：任一前序节点获得过共享命名空间后，后续节点的 `memory_save`、`memory_replace`、`memory_forget` 被拒绝，抽取只取用户消息，恢复后仍有效。此前只在共用会话时有效。

升级须知：

- 依赖节点沿用图会话来保留多轮对话的宿主，须为该节点设置 `Identity.SessionID`。
- 会话级审批授权、工具结果缓存、溢写结果、A2A `contextId` 与 `env.Observed` 不再跨节点共用；会话日志中每次节点访问多出一个会话，由宿主清理。

### 修复

- **空的工具结果保留 `content` 字段**（`llm-01`）：OpenAI、DeepSeek 及 OpenAI 兼容客户端发送空文本的 tool 消息时，此前丢失该字段，不符合接口要求，严格的服务可能拒绝请求。未对真实服务实测。

## [0.86.0] - 2026-12-29

### 破坏性变更（`mcp/remote`、`builder`）：同一操作内的多次远端调用各自执行，用量缺失如实报告

- **同一持久操作内可多次直接调用 MCP 工具**（`mcp-03`）：使用 `WithDurableInput` 时，每次调用各有日志记录。此前第二次同参调用不发请求，直接返回第一次的结果；参数不同则报 `ErrOperationIntentChanged`。失败后同参再调仍返回已记录的失败，不重发；换参数则是新的调用。同一远端工具的并发直接调用改为报错，须各自包一层 `durable.Do` 或经 Dispatcher 调用。
- **`usage_complete` 计入失败尝试的消耗**（`builder-r2-06`）：已有输出的失败尝试被重试或替换，或中断后重发请求时，值为 false。此前为 true，而累计用量少算了这部分。没有任何输出的失败（如 429、连接失败）不影响。
- **回合迁移区分“未设置温度”与“显式 0”**（`builder-07`）：两者之间的变化须由 `AllowThresholdRelaxation` 放行。此前只放行措辞也会通过。

升级须知：

- 升级前先完成或取消在途的持久运行。`WithDurableInput` 的日志键已改变，旧记录不会被识别，恢复在途运行会**重新发送已完成的远端调用**。
- 仅靠指纹放行迁移的在途回合，恢复时须同时设置 `AllowThresholdRelaxation`，或用 `PriorIntents` 给出旧意图。

### 修复

- **空的工具结果保留 `content` 字段**（`llm-01`）：OpenAI、DeepSeek 及 OpenAI 兼容客户端发送空文本的 tool 消息时，此前丢失该字段，不符合接口要求，严格的服务可能拒绝请求。未对真实服务实测。

## [0.85.0] - 2026-12-29

### 破坏性变更（`mcp/remote`、`a2a/remote`、`core/durable`、`multiagent`、`tools`、`workflow`、`harness/env`）：结果未知时不再自动重做，回滚不再写到别处

- **远端调用区分“已知失败”与“结果未知”**（`mcp-06`、`a2a-02`）：MCP 工具调用、A2A 发送与取消在连接中断、网关 5xx、远端内部错误或响应无法解析时，返回包装了 `durable.ErrEffectUnknown` 的错误，持久运行记为 `effect_unknown`。此前记为普通失败，`RetryFailed` 会重发可能已生效的请求。连接未建立或被远端明确拒绝时仍可重试。
- **MCP 续接结果未知时不再返回旧检查点**（`mcp-02`）：使用 `WithInputHandler` 时，答复已发出但结果未知，错误中不再包含 `*InputRequiredError`，避免宿主据此重复提交。发送前取消、回调失败、达到轮数上限或被明确拒绝时照旧返回。
- **新增 `durable.ErrJournalUnavailable`**（`multiagent-02`）：操作记录读写失败时，错误匹配它，外层操作保持待处理。交接工具直接返回该错误，不再当作成员失败交给模型，避免模型换新键重复委派。
- **取消时保留已成功的工具结果**（`tools-01`）：配置了 `Pipeline` 时，工具成功但调用已被取消或超时，结果仍经过 PostHook 并写入回执与记录，恢复时回放。调用仍返回 context 错误，最多多等 5 秒。
- **并行节点保留已成功的分支**（`workflow-01`）：兄弟失败使完成条件不可达时，已成功的分支结果会保存，下一次尝试不再重跑。
- **`Checkpointed.Revert` 拒绝被改道的路径**（`harness-01`）：文件或其父目录后来被换成符号链接时，报错并保留记录，其余文件照常回滚。此前会改写或删除链接指向的其他文件。

升级须知：

- 非只读的 MCP/A2A 工具设了 `RetryFailed` 时，断线后会停在 `durable.ErrOperationAttention`，须核对后用 `tools.WithReconciliation` 定案。确认远端幂等的，用 `MetadataOverrides` 的 `DurablePolicy.RetryInterrupted` 允许重试。宿主确认 `ReadOnly` 的工具默认仍自动重试。
- 依赖错误中的 `*InputRequiredError` 重试 MCP 续接的宿主，取不到它时须先向远端核对。
- 操作记录与检查点格式不变；升级前已记为普通失败的调用不追溯。

### 破坏性变更（`multiagent`、`builder`、`builder/contextpolicy`、`tools/http`、`tools/policy`、`management`、`memory`）：会话、证据与凭据不再串用

- **每次交接使用独立的成员会话**（`multiagent-r2-01`）：`HandoffTools` 为每次委派绑定自己的会话 ID，持久运行中恢复时不变。此前成员沿用父会话 ID，多次委派会互相看到历史，成员自设的 `Identity.SessionID` 则报冲突；现在可以自设。共享记忆的写入限制随委派传给成员。
- **嵌套 Agent 不再共用外层的临时卸载作用域**（`builder-r2-03`）：非持久执行时，内层结束会释放外层仍在使用的证据。持久执行键与 `WithResultScope` 指定的作用域照旧沿用。
- **卸载引用改由 `llm.KindContextResult` 识别**（`builder-contextpolicy-03`）：此前按正文识别，工具输出可仿造引用，读到或改写其他证据。
- **工具内用 `Start` 运行的子 Agent 不再继承父 Agent 的历史**（`builder-r2-01`）。
- **API 工具不再保存 cookie**（`tools-sub-17`）：此前各会话共用一个 cookie jar，一个会话的登录态会带到另一个会话。
- **带路径的拒绝、询问规则现在生效**（`tools-sub-01`）：如规则写 `/usr/bin/git push`。此前只比较命令的文件名，这类规则永不命中。
- **管理会话的 fork 限时等待锁**（`management-01`）：有任务在运行时返回 `ErrManagementBusy`；取锁超过 `PersistTimeout` 时返回 `ErrLockUnavailable`。此前会一直占住工作协程。

升级须知：

- 交接成员的工厂须每次返回新 Agent；复用未设 `Identity.SessionID` 的实例，第二次委派会报会话冲突。
- 父会话批准过的会话级授权不再适用于成员；观测、缓存、溢写结果与 A2A `contextId` 改按成员会话区分。
- 配置了会话日志时，每次委派新增一个会话（前缀 `handoff-`），由宿主清理。
- 需要 cookie 的接口用 `WithHeader("Cookie", …)` 显式设置。
- 旧日志里的卸载引用没有类型标记，恢复后不再识别；升级前先让使用结果卸载的运行结束。

### 破坏性变更（`media/image`、`builder`、`builder/contextpolicy`、`core/durable`、`core/session`、`memory`、`tools`、`a2a/remote`、`mcp/remote`、`llm`、`management`）：长对话不丢内容，恢复与首次执行一致

- **Google 生图改用 `generateContent`**（`media-06`）：Imagen 的 `:predict` 接口已关停。常量 `ImagenDefaultModel` 改为 `GeminiImageDefaultModel`；`Count` 大于 1 时逐次请求。
- **`gpt-image` 系列不再发送 `response_format`**（`media-01`）：该系列不接受此参数，此前请求必失败。
- **PreStep 之前先把原文写入会话日志**（`builder-contextpolicy-02`）：此前刚返回的工具结果可能只以摘要形式入日志。压缩也不再压掉模型还没读过的工具结果，如工具执行期间收到 Steer。
- **轮次结束时，卸载引用换回原文**（`builder-contextpolicy-01`）：此前会话历史只留引用，证据随执行释放后，下一轮读取或最后一次请求会失败。证据已释放时改为返回说明，不再中止执行。
- **请求预算保留整轮消息**（`builder-contextpolicy-04`）：此前 Steer 或空回答重问后，本轮问题与工具结果可能被裁掉。`RequestBudgetInput` 新增 `TurnMessages`，零值为原行为。
- **改写会话历史时，新消息记为独立事件**（`core-session-01`）：此前只写进 `history/rewrite`，再次压缩后 `recall_history` 取不回。
- **带会话日志的持久 `Followup` 可用原执行键恢复**（`builder-r2-02`）：此前报会话冲突。
- **持久步骤首次返回落盘形式的 JSON**（`core-durable-01`）：空白压缩、`<>&` 转义，键序与数字写法不变。此前与恢复时的字节不同，下游可能报意图变化。
- **已完成的工具调用回放时不再比对 `MaxAttempts`**（`tools-02`）：此前经替代工具完成的调用无法回放。
- **A2A 持久发送恢复时不再查询远端任务归属**（`a2a-01`）：此前远端清理任务后，已完成的发送无法恢复。
- **大整数保留原文**（`tools-sub-02`、`llm-08`、`mcp-01`）：HTTP 工具响应、DeepSeek 正文工具调用、MCP 恢复输入中超过 2^53 的整数不再舍入。新增 `toolargs.ParseValue`。
- **记忆抽取任务失败后按间隔重试**（`memory-02`）：从 1 秒起翻倍，最多 5 分钟，时间记在新字段 `Job.RetryAt`。此前故障几秒内就用完次数。
- **一次退回多轮时恢复最早的记录与关系**（`memory-01`）：此前连续取代的记录都不恢复。
- **遗忘后不再有写入的命名空间也按时擦除**（`memory-r2-02`）：由 `Maintain` 在 `EraseWithin` 到期后压缩。此前旧内容会一直留在基础快照中。
- **图构建失败可以重试**（`management-sub-01`）：此前被当作已执行。

升级须知：

- 升级前跑完未完成的持久运行。旧版本记录的带会话日志的轮次，用新版本恢复或重放可能报历史不一致或意图变化。
- 脱敏不能依赖 PreStep，须在工具返回前处理。使用结果卸载时，会话日志会随轮次记录原文，体积变大。
- 使用 Google 生图时，把模型换成 Gemini 图像模型。
- 依赖会话日志事件顺序或序号的宿主须核对：消息事件会出现在 `history/rewrite` 之前或之后，不再只在其中。
- 直接循环调用 `ProcessPending` 的宿主，须等到 `RetryAt` 才能取到失败的任务。
- 对 HTTP 工具响应中的数字做 `float64` 断言的宿主，须同时处理 `json.Number`。
- 自行实现 `durable.Store` 的宿主须重跑 `storetest`：现在要求保留 JSON 的键序与数字写法。

### 破坏性变更（`llm`、`codec`、`media/image`）：残缺、被拒与越界的结果不再当作成功

- **残缺工具调用改为错误**（`llm-r2-07`）：OpenAI 兼容端点与 DeepSeek 因 `length` 或 `content_filter` 中断且已有工具调用时，终止块带 `Error`，不再带 `ToolCalls`。纯文本回复不变。
- **模型拒答返回错误**（`llm-r2-05`）：OpenAI 兼容端点返回 `refusal` 时得到 `KindRejected`，此前是成功的空回答。
- **取消后的流读取返回错误**（`llm-04`）：`ReadAll`、`ReadChunks`、`CollectDeltas` 在流因 ctx 结束而关闭时返回 ctx 错误及已读内容，此前可能返回成功。
- **空向量报错**（`llm-r2-11`）：OpenAI 兼容端点与 DeepSeek 返回空向量时不再当作成功。
- **自定义请求头不随跨主机重定向发出**（`llm-r2-03`）：OpenAI 兼容端点、DeepSeek、Anthropic 的 `WithCustomHeaders` 只发往配置的主机及其子域名。此前网关令牌会发给跳转后的主机。
- **`codec.Convert` 更严格**（`codec-01`、`codec-02`）：整数越界报错，不再回绕；没有 json 名的嵌入结构体字段会被赋值，不再丢弃。
- **YAML 解码更严格**（`codec-04`、`codec-06`）：非 UTF-8 的 `!!binary` 与经别名重复的键报错。
- **生图失败可分类**（`media-r2-02`）：HTTP 失败返回 `*llm.ProviderError`，MiniMax 业务码映射为错误类别，可识别限流与暂时不可用。

升级须知：

- 网关会跳转到其他主机且依赖自定义头的，把 `WithBaseURL` 直接设为最终地址。
- 按错误文本匹配生图失败的宿主，改用 `errors.As` 取 `*llm.ProviderError` 或用 `errors.KindOf`。

### 修复（`llm`、`codec`、`media/image`）

- **断流与超时可重试**：拨号超时、HTTP 客户端超时不再当作取消（含 DeepSeek 向量请求经自定义或共享传输层时偶发的误判）；Anthropic 流在结束原因之前断开时归为可重试的断流。启用了 `RetryTransient` 或 `WithEmbeddingRetries` 的宿主会看到重试（`llm-r2-01`、`llm-r2-04`）。
- **模型调用**：Gemini 中断的末帧保留文本与结束原因；DeepSeek 收到非 SSE 响应时报告真实原因，`Embed` 接受带尾斜杠的 BaseURL；`ListModels` 失败返回 `*llm.ProviderError`（`llm-r2-08`、`10`、`12`，`llm-11`）。
- **生图**：空图片与超限响应明确报错，错误正文不再截断半个字符，Google 密钥不随跨主机重定向发出（`media-02`、`03`、`04`、`05`）。
- **JSON**：`UseNumber` 写入已有指针，`DecodeNext` 保留调用方的解码钩子，`Strict` 能读回 `,string` 时长与时长键（`codec-12`、`07`、`08`）。
- **YAML**：锚点与别名键不再改变值或泄漏内部标记，下溢数字保留原文，`12:30:45` 这类字符串输出时加引号（`codec-03`、`05`、`10`，`codec-r2-07`）。
- **`codec.Convert`**：对 map 指针与 `map[any]any` 同样跳过 `json:"-"` 字段（`codec-11`）。

### 破坏性变更（`core/durable`、`core/session`、`core/taskspace`、`core/budget`、`core/middleware`、`core`）：含糊的标识与配置直接报错

- **输出无法保存时记为结果未知**（`core-durable-r2-02`）：操作已成功但输出不能编码为 JSON 时，返回 `durable.ErrOperationAttention` 并记 `effect_unknown`，不再被 `RetryFailed` 重做。
- **拒绝含非法 UTF-8 的标识**（`core-durable-r2-05`、`core-session-03`、`core-taskspace-r2-03`、`core-budget-04`）：快照 ID、会话 ID、`WriteKey`，以及持久预算的 `RootKey`、池键、预留键、工具键和 Agent 归属。此前不同的标识会被存成同一个，造成串写或绕过限额。
- **`leasestore.New` 拒绝过短的租期**（`core-durable-03`）：租期须容纳一次等满 `OpTimeout` 的续约。
- **任务工作区键拒绝全部控制字符**（`core-taskspace-03`）：包括 U+0080 至 U+009F。
- **首次写入中断的会话视为不存在**（`core-session-07`）：`Read` 返回 `ErrSessionNotFound`，`List` 不列出，可以作为 `Fork` 目标。
- **`WriteOpenAI` 导出图片**（`core-session-10`）：输出 `image_url` 内容块；图片只有 `Ref` 而没有 URL 时返回 `KindInvalidInput`。
- **中间件链先拒绝空请求**（`core-r2-05`）：不运行任何中间件即返回 `KindInvalidInput`，此前内置中间件会 panic。
- **`FromChannel` 不再产出增量事件块**（`core-02`）。

升级须知：

- 使用 `leasestore` 时，若启动报租期配置错误，加长 `LeaseTTL`，或缩短 `OpTimeout`、`RenewInterval`。
- 标识来自外部字节流时，先转成合法 UTF-8 再传入。
- 自行实现会话 Store 的宿主须重跑 `sessiontest`，它新增了非法 UTF-8 会话 ID 的用例。
- 依赖 `RetryFailed` 重做“输出无法编码”的操作时，改为核对副作用后定案。

### 修复（`core` 及子包）

- `Resumable` 的外层操作恢复途中再次中断后，仍可继续恢复（`core-durable-02`）。
- 保存执行意图时丢失租约，不再执行该步骤（`core-durable-r2-03`）；读取快照时的前滚不再与删除作用域冲突（`core-durable-S1`）。
- 会话与持久快照共用目录时，不再丢失对方已提交的数据（`core-session-05`）。
- 会话快照损坏时持续报错，不再返回旧内容（`core-session-02`）；并发删除不再使 `List` 失败（`core-session-04`）；与写入并发的读取不再返回拼接出的事件（`core-session-r2-06`）。
- 改写会话历史保留工具统计（`core-session-06`），不再重复或丢失消息（`core-session-09`）；含非法 UTF-8 的系统提示词不再重复写入（`core-session-08`）。
- 任务工作区不再把对方的写入当成自己的成功（`core-taskspace-01`）；`MaxEntries` 不计系统键（`core-taskspace-02`）。
- 等待预算锁时响应取消与超时（`core-budget-01`）；租约丢失时返回 `durable.ErrLeaseLost`（`core-budget-r2-05`）；`Bind` 遵循执行作用域的时钟（`core-budget-03`）；Store 包装器内含 map 时不再 panic（`core-budget-05`）。
- 机械状态单元的复制保留大整数、未导出字段与原类型（`core-01`）。
- 日志中间件脱敏错误中的每个 URL（`core-05`）；响应被替换时计时仍有记录（`core-r2-06`）。
- 事件日志使用事件发生时间（`core-04`）；未启用追踪时不再把自身记为父 span（`core-03`）；空路径不再带尾部斜杠（`core-r2-08`）。

### 破坏性变更（`tools`、`tools/compute`、`tools/http`、`tools/policy`、`tools/shell`、`tools/search`）：工具行为与声明一致

- **并发调用不再覆盖不可变单元**（`tools-05`）：产出不可变单元的调用在同一会话内串行，后到的在执行前被拒绝。此前会先产生副作用再报错，恢复时也一直失败。只在同一个 `Dispatcher` 内有效，多个 `Dispatcher` 共用同一机械状态时仍可能争用。
- **替代调用使用目标工具的超时**（`tools-06`）：此前沿用被替换工具的截止时间，目标声明的超时不生效。
- **已完成的调用回放时不受自定义 `Validate` 影响**（`tools-r2-05`）：如删除文件后，校验因文件不存在而失败，此前无法恢复。
- **宿主覆盖持久策略时保留 `Resumable`**（`tools-r2-04`）：此前覆盖重试次数会让子流程的等待无法恢复。
- **宿主确认已生效时补记输出单元**（`tools-04`）：仅限工具能取回真实结果时。
- **根预算有截止时间时，`OnResult` 的 ctx 保留本次调用的值**（`tools-08`）：此前回调内子 Dispatcher 的结果会静默丢失，重入检查失效。
- **撤销损坏的授权记录后，审批中的授权不再写回**（`tools` 存疑-1）。
- **由结构体生成的 Schema 平铺匿名嵌入字段，`any` 字段不限类型**（`tools-07`、`tools-10`）：此前按 Schema 传入的嵌入字段会静默变成零值。
- **未设 Schema 的 `FunctionToolBuilder` 工具可以注册**（`tools-r2-09`）。
- **`InputValidator` 接受合法的 Schema 与取值**（`tools-09`）：联合类型、大写 UUID、非 HTTP 的 URI、未声明的必填项、无符号整数等。
- **计算器对溢出、无定义和空格隔开的数字返回错误**（`tools-sub-05`、`tools-sub-10`）：此前返回 `Inf`、`NaN` 或拼出的数。
- **高级计算器只提供 `CalculatorOperations` 开放的操作**（`tools-sub-04`）。
- **HTTP 工具收紧请求参数**（`tools-sub-03`、`tools-sub-07`、`tools-sub-09`、`tools-sub-r2-14`）：拒绝模型指定的 `Host` 与非字符串请求头值；保留模型指定的 JSON 类 `Content-Type`；`timeout` 支持小数。
- **非公网检查拒绝带 zone 的内网地址与 `fec0::/10`**（`tools-sub-r2-05`、`tools-sub` 存疑-1）。
- **权限策略对无法判断的命令不再比 `Default` 更宽松**（`tools-sub-r2-06`）：`Default` 为 `Deny` 时仍拒绝。
- **聚合搜索结果稳定**（`tools-sub-11`、`tools-sub-12`、`tools-sub-r2-08`）：同分按引擎配置顺序；只在全部引擎出错时失败；无 URL 的结果不再合并。
- **工作区写入遇到租约丢失或作用域删除时返回错误**（`tools-sub-15`）；无效键在崩溃恢复后得到拒绝，不再一直报错（`tools-sub-08`）。
- **Shell 工具在命令未启动时 `exit_code` 为 -1**（`tools-sub-14`）；相对根目录也接受目录内的绝对 `work_dir`（`tools-sub-r2-18`）。
- **修复极端指数占用大量 CPU**（`tools-sub-06`）、**并发清理落盘文件中止**（`tools-sub-13`）、**含非法 UTF-8 的参数命中他人缓存**（`tools-sub-16`）与**缓存中间件遇 nil 输入 panic**（`tools-sub-r2-19`）。

升级须知：

- 零值 `CalculatorOperations{}` 只剩 sin、cos、tan、log、ln；需要的操作须逐项开启。
- 需要自定义 `Host` 的宿主用 `WithHeader` 设置。
- 被替换工具的超时不再约束替代工具；需要限时的，在替代工具或 `DispatchConfig.Timeout` 上声明。
- 声明了 `ConcurrentSafe` 且产出不可变单元的工具，同一会话内不再并行执行。
- 以 `exit_code == 0` 判断命令成功的代码不受影响；依赖“未启动为 0”的须改。
- 持久记录与授权记录的格式不变。

### 破坏性变更（`multiagent`、`a2a/remote`）：交接失败与权限字段写错时不再含糊

行为变化：

- **交接工具上抛更多错误**（`multiagent-01`、`multiagent-r2-04`、`multiagent-r2-07`）：`durable.ErrOperationIntentChanged`、`durable.ErrWaitNotResumable` 与 `ErrHandoffEscalated` 直接返回，不再作为成员失败交给模型。
- **交接工具拒绝 `delegated_scope` 的未知字段**（`multiagent-04`）：返回参数错误。此前忽略写错的字段，成员得不到预期的权限限制。
- **A2A 任务不存在时返回 `not_found`**（`a2a-r2-03`）：此前为 `internal`，可据此判断他人的任务是否存在。

升级须知：

- 叠加使用 `IsolatedStep` 时，`RevokeGrants` 回调收到的委托链末尾多了本节点名；按委托链匹配授权的宿主须核对。
- `IsolateEnv` 失败时也会调用 `RevokeGrants`，回调须能处理环境未建成的情况。
- 自行处理 `ErrHandoffEscalated` 的宿主须在顶层调用处接收。

### 修复（`errors`、`interfaces`、`internal/snapshot`、`revision`、`mcp/remote`、`a2a/remote`、`workflow`、`multiagent`）

- **地址脱敏覆盖更多写法**（`errors-01`、`errors-02`、`errors-04`、`errors-r2-02`）：`RedactURL` 正确处理含逗号、邮箱、引号与空格的地址和 DSN。此前部分密码或 query 会留在输出中。
- **`RedactURLError` 脱敏整棵错误树**（`errors-03`、`errors-r2-04`、`errors-r2-05`、`errors-r2-10`）：包括嵌套的 `*url.Error`、`errors.Join` 的各分支、`*Error.Message` 与 URL 解析错误，并保留 Kind 与其他分支。
- **分类器识别指向 nil 嵌入值的指针**（`errors-r2-09`）：此前会误判或 panic。
- **`Document.Clone` 复制嵌套元数据**（`interfaces-02`）。
- **复制大块字节数据不再放大内存**（`internal-02`）：此前复制 1 MB 约分配 259 MB。
- **快照协议支持值接收者**（`internal-r2-04`）：嵌入的 nil 协议字段返回错误，不再 panic。
- **归档目录新建后同步父目录**（`revision-01`）：避免掉电后丢失整个归档。
- **Agent Card 接口列表含 null 时不再崩溃**（`a2a-03`）。
- **远端 MCP 返回空输入请求时不再 panic**（`mcp-04`）：改为返回 `durable.ErrEffectUnknown`。
- **MCP 的 nil 参数按空对象发送**（`mcp` 空参数）：此前发出 `null`，TypeScript SDK 的服务端会拒绝。
- **MCP 错误没有文本时给出说明**（`mcp-05`）：取内嵌资源文本或结构化内容。
- **取消前已完成的图节点结果会保存**（`workflow-05`、`multiagent-r2-02`）：恢复时不再重跑 `AddRunnable` 与 `IsolatedStep` 节点。经 `core.StreamRunnable` 运行的节点除外，包括 `AgentStep`。
- **无键续跑回应中断不再消耗 `MaxNodeAttempts`**（`workflow-04`）。
- **持久图的两处 panic 改为返回错误**（`workflow-07`、`workflow-r2-07`）：nil `*DurableGraph`，以及 `Snapshot` 中的宿主解码 panic。
- **`IsolatedStep` 只吊销本节点的授权**（`multiagent-03`）：此前叠加使用时会撤销父级与兄弟节点的授权。
- **吊销授权与环境清理各自限时**（`multiagent-05`、`multiagent-r2-05`）：`IsolateEnv` 失败时也会吊销。
- **`AgentStep` 的节点可以声明自己的会话**（`multiagent-r2-03`）：在 `Identity.SessionID` 中设置，此前报会话冲突。

### 破坏性变更（`harness/env`、`plugin`、`skills`、`execution`、`evaluation`）：执行失败如实返回，宿主设置优先

行为变化：

- **docker 自身失败时返回错误**（`harness-06`、`harness-10`）：镜像拉取失败、网络不存在、守护进程失联等情况此前记为命令的退出码。退出码现在取自容器状态，命令输出不再影响它。
- **DockerExecutor 用 `Argv[0]` 覆盖镜像的 ENTRYPOINT**（`harness-07`）：此前命令会作为参数传给镜像自带的入口程序。
- **删除容器时一并删除匿名卷，删除失败返回含容器名的错误**（`harness-08`、`harness-15`）：命令已正常结束时，`Result` 仍然有效。
- **工作目录不存在或不是目录时返回错误**（`harness-09`）：此前 docker 会在工作区里创建该目录。
- **读过的文件被移走或删除后，写入返回 `ErrStale`**（`harness-r2-12`）：此前会重新创建。
- **`LocalFS.Walk` 的起点不存在或不可读时返回错误**（`harness-12`）：此前当作空目录。
- **Compose 中宿主的钩子优先于插件**（`plugin-01`、`plugin-02`）：恢复与停止钩子由宿主先决定，请求与回复钩子由宿主最后处理。插件的 `Priority` 只在插件之间有效。PreStep、ToolFilter 的顺序不变。
- **宿主的同名提示词片段与上下文取代插件的**（`plugin-r2-02`）：此前两段都会发给模型。
- **SKILL.md 是悬空链接时，发现返回错误**（`skills-02`）：此前跳过该目录，后面来源的同名技能会顶替它。
- **`DiscoverFS` 的来源标签原样写入 `Metadata.Source`**（`skills-05`）：可以使用 `embed://builtin` 这类 URL。
- **`ReadReference` 读取 `SKILL.md` 时返回发现时的原文**（`skills-r2-05`）：与 `Digest` 一致。
- **Scope 配置的 `UsageHook` 覆盖外层 ctx 的钩子**（`execution-r2-01`）：此前外层已绑定或已清除时，Scope 的钩子静默失效。
- **评测 `Meter` 保留请求使用的输出上限字段**（`evaluation-02`）：请求带 `max_completion_tokens` 时写回同一字段，不补写温度，推理模型可以评测。

升级须知：

- 容器不再带 `--rm`，由执行器删除。宿主进程崩溃时，已退出的容器会残留，按 `goagent-env-` 前缀清理。
- 依赖镜像 ENTRYPOINT 的宿主，须把入口程序写进 `Argv`。
- 宿主的恢复钩子先作决定后，插件的同类钩子不再被询问，仅作观察用的插件钩子可能收不到回调。
- 插件与宿主钩子改写同一请求字段时，最终请求可能变化；升级前先让使用这类插件的在途持久运行结束。
- `DiscoverFS` 的标签不再清理，`./技能` 会原样出现在 `Source` 中。
- 评测端点收到 `max_completion_tokens` 时须支持该字段，否则输出上限不生效。此前 `Meter` 会改写成 `max_tokens`。

### 修复（`harness/env`、`plugin`、`skills`、`execution`、`evaluation`）

- **回滚**：写入发布后才报错时保留记录（`harness-03`）；原文件位置变成目录后仍可回滚（`harness-05`）；经链接改过目标再删链接时，恢复首次修改前的内容（`harness-r2-13`）；可以删除悬空、指向外部或目录的链接（`harness-11`）。
- **路径解析**：大小写不敏感的卷上，同一文件只用一把写入锁和一条回滚记录（`harness-04`）；目录在解析中途消失时不再无限重试（`harness-02`）；`Observed.Forget` 接受非规范路径（`harness-r2-11`）。
- **新增 `Checkpointed.ForgetSession`**（`harness-14`）：接受改动并释放保存的原始内容。
- **插件合成**：不再改写宿主的 `ToolOverrides`、`Metadata`（`plugin-04`）；带类型的 nil 工具或中间件返回校验错误，不再 panic（`plugin-05`）；恢复钩子被移除的插件不再影响 `MaxRecoveries`（`plugin-03`）。
- **技能发现**：命名管道不再使 `DiscoverFS` 阻塞（`skills-01`）；目录分批返回时不再漏掉技能（`skills-04`）；调整 `MaxFileBytes` 不再改变 frontmatter 展开的基础上限（`skills-03`）。
- **`NewScope` 一次报告全部配置错误**（`execution-r2-03`）。
- **评测**：`BudgetClient` 的温度 0 生效（`evaluation-01`）；用量在转发前入账（`evaluation-03`）；标准答案的首尾空白不再导致误判（`evaluation-04`）；大整数原样转发（`evaluation-r2-04`）；计入缓存与推理 Token（`evaluation-r2-05`）；`goagent_dirty` 不再受自身输出影响（`evaluation-r2-06`）；框架对比在超时或输出无效时保留失败记录（`evaluation-05`）；Linux 上的 `peak_rss_bytes` 换算为字节（`evaluation-r2-08`）。

### 破坏性变更（`builder`、`builder/contextpolicy`）：预算计入图片，不完整的摘要不再采用

行为变化：

- **请求预算计入图片**（`builder-contextpolicy-07`）：`RequestBudget` 按 `constants.DefaultImageTokens` 计每张会发送的图片。此前图片不占预算，请求可能超限。
- **不完整的压缩摘要不再采用**（`builder-contextpolicy-06`）：摘要因长度或内容过滤中断时，改写省略说明。
- **压缩记账失败会返回错误**（`builder-contextpolicy-r2-13`）：预算预留或用量登记失败，此前当作摘要失败处理，账本少记而无人知晓。
- **上一轮的长期记忆任务会补登**（`builder-02`）：登记失败或进程提前退出时，下一轮开始前按同一任务键再登记。只补 24 小时内结束的最近一轮，补登失败只记警告。
- **释放外置结果的临时作用域失败时，不再丢弃已完成的答案**（`builder-04`）：只记警告日志。
- **FailOpen 钩子出错时丢弃其返回值**（`builder-r2-05`）：适用于 `TurnStopping` 与 `RequestError`。此前仍会按随错误返回的内容续跑或重试。
- **`recall_history` 返回工具调用**（`builder-contextpolicy-09`）：结果新增 `tool_calls`，关键词也匹配调用名与参数。

升级须知：

- 带图且超出 `RequestBudget` 的在途持久运行，升级后裁剪结果可能不同，恢复时会报意图冲突；升级前先让它们结束。
- 自定义 `RequestBudgetConfig.Estimate` 已计入图片的，请去掉这部分，避免重复计算。
- 自定义 `LongTermMemory` 的 `EnqueueTurn` 须按 `Key` 幂等，否则重建 Agent 后可能重复抽取上一轮。

### 修复（`builder`、`builder/contextpolicy`）

- **并发工具批次失败或等待时，`error` 事件的 `Tool` 是真正失败或等待的工具**（`builder-01`）。
- **收到 `done` 或 `error` 事件后可立即发起下一次执行**（`builder-03`）：此前偶发 `KindConflict`。
- **`Redirect` 保留的文本不再混入重试作废的片段**（`builder-r2-04`）。
- **`RequestError` 替换消息或客户端前先登记失败尝试的用量**（`builder-r2-08`）：登记失败即停止。
- **带类型的 nil 工具、不可比较的会话存储类型不再使 `Build` panic**（`builder-05`、`builder-r2-13`）：返回配置错误。
- **构建后修改 `ModelCache`、`TurnMigration` 不再影响已有 Agent**（`builder-06`）。
- **模型跨轮复用工具调用 ID 时，外置结果不再因冲突中止**（`builder-contextpolicy-05`）。
- **压缩删掉旧引用后，新的外置别名不再与旧别名重复**（`builder-contextpolicy-r2-04`）：宿主提供作用域、又在新进程仅凭压缩后的对话重建时除外。
- **摘要的附注与分隔标记**（`builder-contextpolicy-08`、`r2-08`、`r2-10`）：自定义标记、正文自带的标记、由重复字符组成的标记都能正确处理，压缩不再累积附注或丢内容。

### 破坏性变更（`memory`、`memory/memeval`、`memory/memorytest`、`cache`、`store/memory`）：退回的内容不再复活，索引修补不再丢失

行为变化：

- **退回会话时，已被取代的记录也记为 `rewound`**（`memory-r2-05`）：保留 `SupersededBy`。此前先退回中间的会话、再退回后面的会话，会使已退回的内容重新生效。
- **单个对象无法嵌入时，`Reindex` 继续处理其余对象**（`memory-05`）：最后返回合并的错误，带对象 ID。预算、权限、配置与可重试的错误仍立即停止。
- **`Maintain` 修补索引失败时保留登记**（`memory-r2-04`）：下一轮重做。此前失败后不再修补。
- **缓存键生成拒绝非法 UTF-8 的参数**（`cache-r2-02`）：返回 `KindInvalidInput`。此前不同参数可能得到同一个键。
- **内存存储的多字段过滤要求字段存在**（`store-r2-01`）：此前缺少该字段的条目会匹配值为 nil 的条件。
- **评测拒绝重名的方案**（`memory-sub-04`）：`Runner.Run` 返回 `KindInvalidInput`；汇总与比较按对话和题目 ID 区分题目。
- **评测的证据召回先按题平均**（`memory-sub-r2-06`、`memory-sub-r2-07`）：新增 `Row.EvidenceQuestions`；没有可计入的题目时报告显示 `-`。
- **`memorytest.RunIndex` 新增用例**（`memory-sub-r2-04`）：先过滤再截断、命名空间隔离、负余弦。

升级须知：

- 持续无法嵌入的对象会使每轮维护重试一次并返回错误，按错误中的对象 ID 处理。
- 自定义 `Index` 可能不通过新用例，升级后先运行 `memorytest.RunIndex`。
- 证据召回、抽样名额与 LOCOMO 证据解析都有更正，新旧评测结果不能直接比较。
- 升级前已退回的记录不追溯改标。

### 修复（`memory`、`memory/memeval`、`cache`、`store/memory`）

- **压缩期间删除或遗忘的内容按 `EraseWithin` 擦除**（`memory-r2-03`）：此前会留在新的基础快照中，且没有登记。
- **预算池冻结时 `Memory.Run` 不再空转**（`memory-r2-07`）。
- **同一轮中先判重、后合并的记忆不再丢失关系**（`memory-r2-08`）。
- **记忆模型修正 JSON 时不再混入上一次回复的字段**（`memory-r2-09`）。
- **原名被遗忘的实体不再吸收之后出现的同名对象**（`memory-r2-10`）。
- **评测灌入在任务丢弃或没有进展时报错**（`memory-sub-r2-01` 至 `03`）：此前会一直循环，或漏掉重复会话 ID 的内容。
- **评测的抽样、LOCOMO 证据解析、原文基线依据与取消时的错误**（`memory-sub-05`、`memory-sub-r2-05`、`08`、`09`）。
- **`SimpleCache` 并发写入时不超过上限，也不多淘汰**（`cache-r2-03`）；惰性模式读取时也回收到期条目（`cache-r2-04`）。
- **内存存储的时间戳先后与提交顺序一致**（`store-r2-02`）。

### 破坏性变更（`management` 及其子包）：暂时故障不再误判任务，attention 任务不能绕过核对

行为变化：

- **attention 任务拒绝旧等待点的续跑与审批**（`management-r2-02`）：`ResumeTask`（带等待点）与 `DecideApproval` 返回 `ErrManagementConflict`，已排队的这类命令转为 `conflict`。此前会绕过核对重新执行。
- **来源会话在分叉停于 attention 时不能删除**（`management-07`）：`DeleteSession` 返回 `ErrManagementConflict`。
- **归档修订在保存与发布时检查能否构建**（`management-sub-08`）：技能超过 2000 个，或任一级文件名、目录名超过 255 字节，返回 `ErrManagementInvalid`。
- **保存版本的 HTTP 响应不再带 `Location`**（`management-sub-07`）：该地址从来没有对应的读取接口。
- **`storetest` 检查更严**（`management-sub-04`）：`RunListConformance` 增加过滤条件、时间边界、可见范围与错误类型检查；`RunInsertConformance` 增加 CAS、Delete 的修订比较与 `ErrManagementNotFound` 检查。

升级须知：

- 已发布且超出上述归档限制的修订，任务启动时由反复重试改为 `implementation_missing` 阻塞；需发布新修订。macOS 上按字符计长的非 ASCII 长文件名原可构建，现在按字节计也会被拒绝。
- 自定义 `management.Store` 升级后，一致性套件可能出现新的失败，应修正 Store。
- 持久格式、哈希输入与默认鉴权、审批要求不变。

### 修复（`management` 及其子包）

- **暂时故障改为重试**（`management-04`、`management-05`、`management-r2-05`、`management-02`、`management-sub-r2-03`）：运行开始前读日志、取锁、构建失败，保存结果失败，以及读不到审批记录时会重试，不再把任务判为失败或待核对。
- **构建不再受 `PersistTimeout` 限制**（`management-06`）。
- **`Cleanup` 回调 panic 不再覆盖任务结果**（`management-r2-06`）：单独上报。
- **可以取消恢复命令被阻塞的 attention 任务**（`management-03`）。
- **未被采纳的图审批回到待决定**（`management-sub-r2-04`、`management-sub-r2-05`）：图的 `ResumeHandler` 或 `WithBeforeApprove` 拒绝后需重新决定，不会自动重放。此前任务卡死或失败。
- **图任务拒绝一个输入时不再影响其他并行等待点**（`management-sub-05`）。
- **已接纳的回答不再报成冲突或被重复索要**（`management-sub-03`、`management-sub-r2-06`）：新增 `Service.AcceptedResume` 供协议适配使用。
- **A2A 取消已接纳而任务未结束时返回当前任务**（`management-sub-r2-08`），不再答不可取消。
- **旧版 MCP 客户端人工输入轮数超限时返回真实原因**（`management-sub-06`）。
- **脱敏函数拿到参数的深拷贝**（`management-sub-02`）：原地修改嵌套字段不再改到实际执行的参数。
- **任务与运行视图**：排队时间计入阻塞后的等待（`management-08`）；不再显示上一次的未决操作（`management-r2-08`）；列表原样返回授权器错误（`management-r2-10`），并跳过列出后被回收的任务（`management-r2-11`）。

### 破坏性变更（`observability`、`utils/httpclient`、`testing`）：监控数据准确，HTTP 请求不再误重发，Mock 与真实实现一致

行为变化：

- **采样沿用上游决定**（`observability-r2-07`）：`SampleRate` 只作用于根 span。此前上游未采样时，本服务仍可能采样，留下残缺的链路。
- **耗时直方图改用秒级桶**（`observability-08`）：边界为 0.01 至 120 秒。此前用默认边界，秒级耗时几乎都落在同一个桶。
- **请求类指标新增标签 `operation.type`**（`observability-r2-12`）：取值为 `agent`、`llm`、`memory`、`chain`。直接调用 `RecordRequest` 时不带。
- **缓存的 HTTP 客户端不能再就地修改传输层**（`utils-r2-01`）：在其 `Resty()` 上设置 TLS、代理或根证书只记录错误日志，不生效。此前一处关闭证书校验或设置代理，会影响共用该客户端的其他调用方。
- **部分请求不再重试**（`utils-r2-02`、`utils-r2-03`）：正文为 `io.Reader` 或 multipart 时不重试，此前会用空正文重发；已收到响应后的本地失败也不再重发。读取响应正文时连接中断仍会重试。
- **重放返回记录中的失败**（`testing-r2-01`）：不再重试或真实执行，并按状态、失败分类和值判断分歧；重试后与记录一致时恢复回放。
- **`llmtest` 契约变严**（`testing-r2-04`、`testing-r2-05`）：工具调用只能出现在终止块，ID 唯一，参数为 JSON 对象；取消后先停止读取，再检查通道是否关闭。
- **`MockStore` 与真实存储一致**（`testing-r2-06`、`07`、`09`、`10`）：保存快照、支持元数据过滤、命名空间不再混淆、不存在时返回 not_found、已取消的写入失败、不可复制的值报错。新增 `PutWithMetadata`。
- **Mock 的函数响应生效，`Reset` 清除自定义函数与流式分块**（`testing-r2-14`）。

升级须知：

- 按旧桶边界写的分位数查询需要核对；按全部标签精确匹配请求指标的查询需要加上 `operation.type`。
- 需要自定义传输层时，用 `httpclient.NewClient` 或 `Config.HTTPClient`。对缓存客户端做 `Transport.(*http.Transport)` 断言不再成立。
- 需要重试的上传，请传 `[]byte` 或字符串正文。
- 重放带图片的轮次，输入须用 `builder.UserInput{Text, Images}`。`replay.Turn` 新增 `Images` 切片，不能再用 `==` 比较。
- 自研 Provider 升级后可能首次通不过 `llmtest`，请按报错修正 Provider。
- `Reset` 之后仍要使用自定义函数的测试，须重新设置。
- `MockStore.Search` 把 `prefix`、`limit` 作为保留键。`ScriptedRule` 的 `Match` 不得向同一客户端发请求。

### 修复（`observability`、`utils`、`testing`、`devtools`）

- `DefaultTelemetryConfig` 不再用 `development` 覆盖 `Environment`（`observability-r2-01`）。
- 并发或重复调用 `Shutdown` 会等首次完成并返回同一结果，不再丢失 span（`observability-r2-03`）。
- span 与手动指标标签中的非法 UTF-8 替换为 `?`，不再整批丢失或 panic（`observability-r2-04`、`r2-11`）。
- 记录指标时不再改写调用方的属性切片（`observability-r2-06`）。
- 以错误结束的重放不再计入耗时（`observability-r2-08`）。
- 指标注册冲突后，`GetMetrics` 每次都报告原因（`observability-r2-10`）。
- `RecordError(nil)` 与 Header 为 nil 的请求不再 panic；新增 `HTTPCarrier.Values`，读取重复的 baggage 头（`observability-r2-13` 至 `r2-15`）。
- 负的重试次数与等待时间按 0 处理，不再漏发请求或 panic（`utils-r2-04`、`r2-08`）。
- `NewMultiCloser` 复制切片；`Config().Headers` 不再保留大小写不同的重复项（`utils-r2-05`、`r2-07`）。
- 调试与重试日志不再泄漏 query 或无法解析的 URL 中的凭据（`utils-r2-06`、`r2-09`）。
- 重放恢复图片与输入来源，比较数字时不再展开极端指数（`testing-r2-02`、`r2-03`）。
- `MockLLMClient` 流式保留结束原因、模型与用量明细；请求历史为深拷贝；`ScriptedClient` 的增量块带累计内容（`testing-r2-08`、`r2-11`、`testing-12`）。
- `ScriptedClient` 的匹配函数和 `MockToolExecutor` 的自定义函数内可读取 Mock 状态，不再死锁（`testing-r2-12`、`r2-13`）。
- `panictest` 不再把已恢复并打印的 panic 判为崩溃（`testing-r2-15`）。
- `devtools.Recorder` 的 Writer panic 后，丢失的事件计入 `Dropped`；丢失的上游汇总事件按所带数量计入（`devtools-r2-01`、`r2-02`）。
- 示例：`gemini-verify` 缺少流式用量时失败；`anthropic` 六个示例共用同一端点，失败时非零退出；`multi-agent-patterns` 拒绝无效的退款提议、同一申请改金额和缺少 `approved` 的审核输入（`examples-*`）。

### 破坏性变更（`tools`、`observability`、`llm/providers`）：自报中危不再采信，指标标签不含逐次数值，缓存区分客户端默认值

- **未登记工具自报的中危不再采信**（`tools-12`、`interfaces-r2-02`）：与自报低危一样回到“未声明”，非只读工具按高危裁决。此前自报中危可以通过 `MaxRiskLevel=medium` 的权限范围。默认授权对中危与未声明都放行，不受影响。
- **`AgentMetrics` 不再把数值当标签**（`observability-r2-02`）：请求计数与耗时去掉 `llm.tokens`、`memory.size`、`chain.steps` 标签，它们使每次调用都新增一条时间序列。token 数改由新计数器 `agent.llm.tokens.total` 累计。
- **模型缓存区分客户端默认值**（`llm-r2-02`）：内置提供商的 `CacheIdentity` 计入系统提示词、响应格式、温度、top-p、输出上限与推理配置的摘要。此前端点与模型相同、默认值不同的客户端会命中彼此的回答。没有配置这些默认值时身份不变。
- **Anthropic 只认宿主配置**（`llm-r2-06`）：不再经 SDK 读取进程环境中的 `ANTHROPIC_AUTH_TOKEN`、`ANTHROPIC_CUSTOM_HEADERS` 等变量。`ANTHROPIC_API_KEY`、`ANTHROPIC_BASE_URL`、`ANTHROPIC_MODEL` 照旧生效。

升级须知：

- 在 `MaxRiskLevel` 低于高危的范围内使用的工具，须用 `DispatchConfig.MetadataOverrides`（裸工具用 `Spec.ToolOverrides`）登记等级。
- 按上述三个标签聚合的看板与告警须改用 `agent.llm.tokens.total` 或 span 属性。
- 配置了上述默认值的客户端，已有缓存条目不再命中，由 TTL 清理。
- 依赖 `ANTHROPIC_CUSTOM_HEADERS` 的宿主改用 `llm.WithCustomHeaders`。

### 破坏性变更（`interfaces`、`memory`、`execution`）：回退通知可在新轮次之后重试

- **`RewindableMemory.Rewound` 与 `Memory.Rewound` 增加参数 `seq`**（`execution-r2-02`）：即 `session.Rewind`、`execution.RewindSession` 返回的回退事件序号。只作废在它之前开始的轮次。此前通知失败、会话又写入新轮次后再重试，会把新轮次的记忆与待处理任务一并作废。`seq` 不大于 `to` 时返回 `KindInvalidInput`。

升级须知：

- 直接调用 `Rewound` 的宿主传入 `session.Rewind` 的返回值；自定义实现须增加该参数，并忽略 `seq` 之后开始的轮次。
- 升级前写入的回退标记没有回退事件序号，不再拦截任务。升级前先处理完待处理的抽取任务，并等进行中的轮次结束。

### 修复（`core/durable`、`mcp/remote`、`a2a/remote`、`memory`）

- **恢复被拒绝后等待不再作废**（`mcp-r2-01`）：等待输入期间调用者的角色、会话 ID 或外发设置变了，恢复仍以 `durable.ErrOperationIntentChanged` 拒绝且不发送；换回原值后可以继续。此前第一次拒绝就把外层工具调用记为失败，人工输入与已完成的远端调用全部作废。规则在 `durable.Do`：`Resumable` 的操作遇到内层因意图不同拒绝回放时保持待处理，不计尝试；其他操作仍记为失败。
- **逐轮退回与一次退回的关系一致**：中间的取代者先随别的轮次退回而删除时，更早的关系改指仍存在的取代者，之后退回最终取代者时可以恢复。此前它一直保持失效。

### 修复（发版与开发流程）

- **自动发版**：旧提交迟到的运行不再顶替最新提交的运行；手动派发只认 `master` 上的 CI 记录；`### Breaking change` 标题与中文标题一样提升升版类型；`go.mod` 模块路径与主版本不符时不打 tag；汇总显示实际升版类型（`ci-r2-02`、`04`、`05`、`06`、`14`）。
- **发布说明**：tag 说明保留 Markdown 标题；Release 正文不再把代码中的 `f[T](x)` 改成链接（`ci-r2-07`、`ci-r2-08`）。
- **`scripts/create_release.sh`**：可在本仓库使用，此前因脚本路径与主分支名错误无法运行；拒绝未推送到 `origin/master` 的提交；推送失败后可直接重跑（`scripts-r2-01`、`04`、`05`、`06`）。
- **API 兼容检查**：把包移出稳定包清单也算不兼容，不能再借此绕过检查（`scripts-r2-02`）。
- **其他检查**：归档检查覆盖一次推送的全部提交；nightly 只重跑失败的包，失败 issue 只由 `master` 的运行开关；示例验证不再把未运行或 panic 的示例记为通过；缺少比较链接时归档脚本说明原因（`ci-r2-09`、`10`、`13`，`scripts-r2-03`，`scripts-05`）。

升级须知（贡献者）：

- `make lint`、`make lint-fix`、`make security` 使用与 CI 相同的固定版本，会替换 `$(go env GOPATH)/bin` 中版本不同的工具；可用 `GOLANGCI_LINT_VERSION`、`GOSEC_VERSION` 指定。
- `scripts/verify_all_examples.sh` 需要 `timeout` 或 `gtimeout`，都没有时直接失败。

## [0.84.0] - 2026-12-29

### CI：发布前校验 tag 指向的提交

- `release.yml` 新增 `gate` 作业（`scripts/check_release_commit.sh`）：tag 指向的提交须在 master 上且有 CI 通过的 push 运行，否则不运行后续步骤、不创建 GitHub Release。此前手推 `v*` tag 可绕过 CI 发版。手推 tag 时 CI 未跑完也会失败，待 CI 通过后重跑失败作业即可。
- 仓库设置同步收紧：`Validate PR` 与 `Security Scan` 成为合并必过项；`v*` tag 禁止修改与删除，发版出错改为发布下一个补丁版本并用 `retract` 撤回。
- 已推送的 tag 不会被撤回，仍可作为 Go 模块版本拉取；校验取自 tag 所在提交，早于本改动或改掉该校验的提交不受约束。

### 修复：不可信来源跨边界丢失，写操作绕过审批（独立分析）

读过不可信内容（网页、远端工具等）后，非只读工具须经审批。以下情形此前会丢失来源，写操作不经审批直接执行：

- 图节点读过不可信内容后，再调用内部运行子 Agent、子图或其他工具的工具；同一节点内再运行带 `SessionLog` 的 Agent 时，来源也没有写进会话日志。
- 用 `durable.Do` 包住的读取在回放时。来源现在写入操作记录的新字段 `OperationRecord.Taints`，回放、重试与返回已记录的失败时还原。
- 子图失败或暂停而外层继续执行；并行分支读过不可信内容后等待人工；`CompileDurable` 的路由函数内。
- 工具自标 `trust=untrusted` 的结果被 `Around` 或 `PostHook` 替换后。现在在新结果的副本上补回 `trust` 与 `source`。

行为变化：上述写操作现在会发起审批，未配置 Approver 时被拒绝。没有读过不可信内容的运行不受影响。

升级须知：

- 框架不处理旧数据。升级前写下的操作记录没有 `taints` 字段，回放时不还原来源；需要时由宿主在升级前跑完未完成的运行。
- 升级前暂停或失败、升级后继续的运行，此前未要求审批的写操作可能要求审批。

### CI：自动发版只以正式版本为基线（独立分析）

- 预发布 tag（如 `v1.0.0-rc.1`）不再被当作已发版，也不再作为升版基线。此前推送后，下一次自动发版会得到 `v1.0.1`，同一提交也无法转为正式版。
- 自上个 tag 起 `CHANGELOG.md` 新增 `### 破坏性变更` 条目、而提交标题只有 `fix:` 一类时，不再按补丁版本发布。
- 重跑失败的发版作业时，若该提交已随更高版本发布，不再补打更低的版本。

### 行为变更：`a2a/remote` 默认不向远端外发 `Principal`（独立分析，G-08 同类）

- 未设选项时，`a2a/remote.Tool` 不再向对端发送调用方 `Principal`（租户、角色、委派链），`PrincipalHeader` 请求头、请求与消息元数据、请求租户都为空，只设 `WithDelegationRole` 也不发送，与 `mcp/remote` 一致。需要外发时设置新增的 `WithPrincipalPropagation()`（完整外发，等同此前默认）或 `WithPrincipalFilter(fn)`；两者都设置时后者生效。
- 直接用 `Connect` 返回的客户端发出的请求不再附带请求 ctx 中的 `Principal`；需要时由宿主在传给 `Connect` 的 HTTP client 传输层设置 `PrincipalHeader`。
- 升级须知：对端按这些字段鉴权或划分租户的部署，须先加上 `WithPrincipalPropagation()`，否则请求可能被拒，或查不到此前按租户创建的任务。外发的 `Principal` 属于持久发送意图，升级前带 `Principal` 且未完成的持久发送，不加该选项恢复时返回 `KindConflict`。本地派生的 `contextId` 与消息 ID 不变。

### 修复：替代调用沿用原工具的重试策略（独立分析）

- 持久运行中，`PreSubstitute` 替换的调用此前按被替换工具的只读判定、宿主 `DurablePolicy` 与自声明策略决定能否重跑：只读工具换成写工具后，写入已生效但返回错误时，恢复会重复执行写入。现在策略与核对都取自实际执行的替代工具及其参数。
- 行为变化：替代工具为写工具且未声明重试策略时，失败后不再自动重跑，返回 `durable.ErrOperationAttention` 交宿主处理；替代工具为只读工具时可按默认策略重跑。

### 修复：`APITool` 便捷方法丢弃请求头（独立分析）

- `tools/http` 的 `Get`/`Post`/`Put`/`Delete`/`Patch` 传入的 `headers` 此前不会发出且不报错，现在随请求发送。
- 行为变化：直接调用 `Invoke` 时，`headers` 不是对象会返回参数错误，此前被忽略后照常发出请求。

## [0.83.0] - 2026-12-28

### 新增 `workflow.InheritInputOrigin`（设计审核）

- `workflow.Adapt` / `AdaptStream` 把所有节点输入标为上游，入口节点收到的用户原话因此在读过共享空间的会话里不被抽取为记忆。用 `InheritInputOrigin(runnable)` 包装后传入 `Adapt`，该节点沿用图调用方的来源；图本身运行在上游输出上时仍为上游，包括作为子图运行在另一个图的非首步。
- 行为变化：经 `tools.NewRunnableTool` / `NewRunnableToolFactory` 包装的 Runnable，输入标为 `session.InputOriginUpstream`（参数由模型生成，不是用户原话）；读过共享空间的会话不再从这类轮次抽取记忆。

### 修复：共享命名空间改为并行读取（设计审核）

- `Snapshot` 与 `memory_search` 并行读取各共享命名空间，此前逐个读取，与设计不符；合并顺序、单个空间失败只丢弃并计数、取消返回错误均不变。读取共享空间时存储、嵌入器或索引 panic 改为返回错误（`errors.As` 可取 `*errors.PanicError`）；读取基础快照时存储 panic 此前在独立协程里使进程崩溃，私有空间也受影响，现同样返回错误。取消前已有共享空间读取失败时，返回的错误同时匹配取消与该失败。配置向量索引时，各共享空间的查询嵌入请求会同时发出，自定义 `Embedder` 与索引须并发安全。无 API 变更。

### CI：CHANGELOG 归档改走 PR

- 发版不再直接向 master 推送归档提交（受分支保护拒绝，v0.82.2 的发布说明因此缺失）：tag 固定指向 CI 通过的提交，归档提交推到 `changelog/<tag>` 分支，由维护者按运行摘要里的链接开 PR；版本段尚未归档时，发布说明取 `[Unreleased]` 段。
- Lint 作业新增 `scripts/check_changelog_archive.sh`：新增的版本段的标题与条目数须与该 tag 处一致，避免归档 PR 晚合并时新条目混进已发布版本。
- 修复：tag 已推送、派发发布失败后只重跑失败作业，会再升一个版本或显示成功却没有 Release；现在沿用已有 tag，只补派发与归档。

## [0.82.2] - 2026-12-28

### 修复：`goagent_events_dropped_total` 恒为 0（代码审核）

- `observe.AsyncObserver` 现在在投递下一个事件前，把尚未上报的丢弃数作为一个 `events_dropped` 事件（`Dropped` 为增量，不带请求 context 值）交给 sink；此前它只累加内部 `Dropped()`，`ObserverMetrics` 放在它后面时 `goagent_events_dropped_total` 永远为 0。发生过丢弃时 sink 会多收到一个 `events_dropped` 事件；最后一个已投递事件之后的丢弃仍只能通过 `Dropped()` 读取。仅新增事件，无 API 变更。

### 测试：goroutine 泄漏检测（审计 E-05 ②）

- `workflow`、`core/durable`、`management`、`builder`、`tools` 五个包新增 `goleak_test.go`，用 `goleak.VerifyTestMain` 在包内测试结束后检查残留 goroutine；`go.mod` 新增 `go.uber.org/goleak v1.3.0`（仅测试使用，不进入生产构建）。
- 基线探测发现并修复：`builder` 测试里 6 处 `cache.NewSimpleCache` 未关闭（改用 `testSimpleCache`，`t.Cleanup` 关闭）；`tools` 的 `TestAPITool` 原访问外网（产生 HTTP/2 保活连接），改为 `httptest` 本地桩服务并补 404 错误路径，因此不再需要任何 goleak 忽略项。生产代码无改动。

### 新增请求段清单 `ContextConfig.RecordRequestManifest`（审计 E-05 ①）

- 开启后每个模型步在请求发出前向会话日志写一条 `request/manifest`（`constants.SessionEventRequestManifest`，数据 `session.RequestManifest`）：按连续同源合并的段（system、anchor、summary、history、memory、retrieval、prompt_context），只含消息数、字符数与估算 Token，不含正文；默认关闭，需要会话日志；会话视图与 `Validate` 兼容，持久续写与已完成轮次重放不重复写入；`session.Recorder` 新增 `RecordManifest`。
- 边界：崩溃发生在某步会话同步之后、清单写入之前时，续写不补记该步（尽力而为）；历史里与检索证据同文的消息会被归为 retrieval，空正文证据不参与匹配；`Chars` 只算正文而 `Tokens` 还含 tool call 与推理；清单事件在管理端历史（`HistoryVisible`）中可见。

### 新增只读共享命名空间 `memory.WithSharedNamespaces`（方案 C）

- 新增 `WithSharedNamespaces(ctx, shared ...[]string)` 与 `Memory.SharedReadErrors()`：召回可并入至多 4 个只读共享命名空间，写入、`Update`、`Forget`、访问追踪、图谱与抽取只作用于写命名空间；身份为（命名空间，ID）；共享记录在召回块标 `- [共享 …]`，不带置顶与来源。授权由宿主每次传入，快照恢复时与持久化读集求交；单个共享空间读失败只丢弃它并计数。
- 含共享读的会话此后的抽取只取用户消息（会话粘滞，含补偿与中止任务）；含共享读的轮次、以及读过共享空间的会话此后的轮次里 `memory_save`、`memory_replace`、`memory_forget` 返回 `KindInvalidInput`；`memory_search` 并入共享项（带 `namespace`、`shared`，不含 `id`）。`memory-recall/2` 快照编码、`MemoryTurnJob`、`Config` 不变，无共享时行为不变。仅新增 API，`check_api_compat.sh` 通过。
- 新增 `session.InputOriginUpstream`、`session.WithInputOrigin`、`session.InputOriginFrom` 与 `TurnStart.InputOrigin`、`builder.ModelCache.AllowSharedRead`：multiagent 交接/步骤与 `workflow.Adapt` 送入的输入自动标为上游，读过共享空间的会话抽取丢弃上游轮次；`EraseRequired` 下读过共享空间的轮次默认不缓存，宿主保证各实例都配 `OnErase` 后可设 `AllowSharedRead`。修复：没配 `OnErase` 的实例跑维护时不再提前注销别的实例登记的擦除。无标记的输入行为不变。
- 残余风险与回退注意见 `memory/README.md`「共享命名空间」。设计见 `docs/design/MEMORY_SHARED_NAMESPACES.md`。

### 新增 `memory.Memory.List`：管理端分页列表

- 新增 `List(ctx, ListOptions) (Page, error)`、`ListOptions`、`Page` 与常量 `DefaultMemoryListLimit`（50）、`MaxMemoryListLimit`（200）：按 `CreatedAt`、`ID` 降序分页列出当前命名空间的记录，支持 `Kinds` 与 `IncludeInvalid` 过滤。每页读自同一份快照；页间弱一致。游标绑定命名空间、作用域、过滤条件与排序版本，错用返回 `KindInvalidInput`。仅新增 API，不改变既有行为；共享命名空间的记录不列出。设计见 `docs/design/MEMORY_ADMIN.md`。

### 并行节点的 `Completion` 纳入计划摘要

- **破坏性（仅限非默认策略的在途运行）**：`workflow.DurableGraph` 的计划摘要现在包含并行节点的非零值 `Completion`。此前修改 `Completion` 不阻止恢复，恢复时会静默按新策略判定已保存的分支结果（例如 `CompleteAll` 改 `CompleteAny` 后，调用方取消时从未启动的分支被直接跳过），与「意图改变时以错误结束」的约定不一致。零值（`CompleteAll` + `BranchFailFast`）不进摘要，默认策略的计划摘要与此前逐字节一致，对应的在途运行不受影响。
- 迁移：使用非默认 `Completion` 且有在途运行的宿主，升级后这些运行会因计划不匹配被拒绝；用旧版本构造参数跑完，或声明 `MigrationCompatible` 规则（`FromVersion` 为当前版本，`FromPlan` 固定旧摘要，可由 `Manifest` 或 `store.Load` 取得）放行。需要改策略的在途运行同理。无 API 签名变化，`check_api_compat.sh` 通过。
- 测试：`TestDurableParallelCompletionChangeOnResume` 改为先断言未声明规则时被拒绝、声明规则后按新策略恢复；新增 `TestDurablePlanCoversNonZeroCompletionOnly`，用改动前实现算出的摘要固定「默认策略摘要不变」。

### 基于 `observe.Observer` 的 Prometheus 指标（O-04）

- 新增 `observability.ObserverMetrics` 与 `NewObserverMetrics(prometheus.Registerer)`：把已有的执行事件汇总成 `goagent_calls_total`、`goagent_call_duration_seconds`、`goagent_inflight`、`goagent_model_tokens_total`、`goagent_events_total`、`goagent_events_dropped_total`。注册表由宿主提供，重复注册返回错误；标签值有界（每个标签最多 128 个值，超出合并为 `other`），不含运行、会话与调用标识。仅新增 API。
- `GetMetrics` 与 `Record*` 函数保持不变：内核仍不调用它们，由宿主手动记录。

### gosec 成为阻断门禁（E-04）

- `pr.yml` 的 gosec 去掉 `-no-fail`：有告警即步骤失败，SARIF 仍上传（`if: always()`）。既有的唯一告警（`llm/providers/openai_stream.go` 的 G104）已处理：`strings.Builder.WriteString` 不会失败，显式丢弃返回值。master 分支保护（必过 `Test`、`Lint`、`Build`）已在仓库设置中配置，gosec 不在必过之列。

### 分支限额未匹配前缀可查询（G-12）、`internal/execscope` 补测试（E-03）与文档（D-10）

- 新增 `budget.Controller.UnmatchedLineage(ctx)`：返回 `Config.LineageLimits` 中没有任何已登记 Agent 调用匹配的前缀，供宿主在运行结束时发现拼写错误的 AgentID（此前无匹配的前缀静默不限制）。仅新增 API，不改变限额行为。
- `internal/execscope` 补直接测试，覆盖率 31.1% → 96.7%，并在 `scripts/coverage-gates.txt` 加门禁 94。
- 人工介入指南写明：持久图作为子图运行在 `Resumable` 操作内时，`ApprovalNodes` 暂停只以返回的 `WaitError` 告知宿主，父快照 `waiting=false`；`durable.Await` 则记入父快照（D-10）。

## [0.82.0] - 2026-12-25

### 修复与文档对齐（`llm`、`errors`、`scripts`、`docs`）：零值 `ProviderError` 防 panic、`MarkModelArgument` 不原地修改哨兵与文档/脚本一致性（K-19、E-06、E-01、E-02、G-10、G-14、K-08）

- **零值与 nil `llm.ProviderError` 调用 `Error()` / `Unwrap()` 不再 panic（K-19）**：`ProviderError.Error()` 在 `e == nil || e.Err == nil` 时返回 `"provider error"`，`Unwrap()` 在 `e == nil` 时返回 `nil`。
- **`errors.MarkModelArgument` 返回浅副本不原地修改共享哨兵（E-06）**：包级 `errors.MarkModelArgument(err)` 与 `(*errors.Error).MarkModelArgument()` 均返回 `ModelVisible = true` 的浅副本，避免污染共享哨兵错误或引发数据竞争。
- **脚本与文档一致性对齐（E-01、E-02、G-10、G-14、K-08）**：同步 `scripts/check_api_compat.sh` 与 `scripts/stable-packages.txt` 的稳定性策略提示，修正 `docs/API_STABILITY{,_CN}.md`、`docs/guides/BUILDER_API_REFERENCE{,_CN}.md`、`docs/guides/NATIVE_ORCHESTRATION{,_CN}.md` 与 `AGENTS.md` 中的过期引用，并在 `tools.Dispatcher.Invoke`、`multiagent.IsolateMember` 与 `builder.IdentityConfig.DurableScope` 补全契约注释。

### 修复与改进（`interfaces`、`tools`、`core/durable`、`core/session`、`core/taskspace`、`observability`）：P3 边界项加固（G-23、G-24、D-08、D-12、D-13、O-03）

- **`AuthorityBindingError` 归类为权限拒绝且非系统故障（G-23）**：`interfaces.AuthorityBindingError` 实现 `errors.Kinded`（`KindPermissionDenied`）与 `errors.Fault`（`false`），避免直接调用 `BindAuthority` 或 `multiagent` 隔离返回该错误时误计为 `internal` 系统故障。
- **持久上下文中非只读工具缺 `CallID` 直接拒绝（G-24）**：`tools.Dispatcher` 在 `durable.HasJournal(ctx)` 为真且工具非只读时，拒绝 `CallID == ""` 的调用（返回 `KindInvalidInput`），避免多次写调用共用同一父执行键导致下游去重吞写。
- **持久化目录 fsync、提交超时上限与命名锁文件清理（D-08、D-12、D-13）**：`core/durable.FileStore` 新建目录后 `fsync` 父目录；`core/taskspace` 脱离取消后的提交与确认重读套用 `constants.DurableCompletionSaveTimeout`；`core/session.FileStore.Delete` 逐个加锁并清理该会话的命名锁文件（`<digest(id)>.*.lock`）。
- **`TelemetryProvider` 与 `DistributedTracer` 显式衔接（O-03）**：`TelemetryProvider` 新增 `TracerProvider()` 访问器，`observability` 新增 `NewDistributedTracerWith(tp, propagator)` 支持无全局状态的显式注入，且默认 `DistributedTracer` 在未安装全局 propagator 时回退到 W3C `TraceContext`。

### 破坏性变更（稳定包 `interfaces`、`builder`、`builder/contextpolicy`、`execution`、`memory`、`utils/httpclient`）：Phase 4 记忆接口收缩、回退联动与请求级上下文预算（K-06、K-07、K-10、K-11、K-13、K-14、K-16）

- **`interfaces.LongTermMemory` 拆分可选接口 `MemoryCacheErasure` 与 `RewindableMemory`（K-06，稳定包 `interfaces` 破坏性变更）**：将 `NamespaceCacheVersions`、`EraseWithin`、`ErasesOnDelete` 从 `interfaces.LongTermMemory` 移入可选接口 `interfaces.MemoryCacheErasure`，并新增可选接口 `interfaces.RewindableMemory`（`Rewound(ctx, sessionID, to) error`）。`*memory.Memory` 同时实现三个接口，现有基于 `*memory.Memory` 的调用方无需修改；自定义记忆后端仅需实现 6 个核心方法即可接入 `builder.Build`（`ModelCache.Erase == EraseRequired` 时按需校验实现 `MemoryCacheErasure`）。迁移：直接调用 `LongTermMemory` 上缓存/擦除方法的调用方改为类型断言 `interfaces.MemoryCacheErasure`。
- **会话回退与长期记忆联动（K-10）**：`execution` 新增 `RewindSession(ctx, store, mem, sessionID, to, expected)` 与 `Scope.RewindSession(ctx, mem, to, expected)`，先执行 `session.Rewind` 再同步调用 `mem.Rewound`，防止宿主漏调导致被回退轮次的记忆继续召回。
- **请求级上下文预算（K-16）**：`builder/contextpolicy` 新增 `NewRequestBudget` / `RequestBudget`（支持总 `MaxTokens` 与按段 `SectionCaps`，按 `PromptContext -> Retrieval -> Memory -> 最早 History 原子组` 顺序裁剪，始终保留 system、目标锚点与最新输入，并输出 `ContextManifest`）；`builder.ContextConfig` 新增 `RequestBudget` 接入请求组装点，发生裁剪时发出 `context_budget_trimmed` 事件。
- **容量压测与文档边界明确（K-07、K-11、K-13）**：在 `memory/README.md` 补充 `TestStateBenchmarkReport` 实测容量边界（默认 `MaxStateBytes=8 MiB` 约承载 5,000 条带图谱记录/命名空间）；在 `builder/contextpolicy/README{,_CN}.md` 明确持久运行不做 `RequestError` 压缩恢复；在 `execution/README{,_CN}.md` 明确插件工具配合 `NewGovernedSpec` 的标准装配方式（先注册进宿主 `Registry`）。
- **修复缓存 HTTP 客户端并发修改数据竞争与跨调用串味（K-14）**：`utils/httpclient.GetOrCreateClient` 改为缓存底层 `*http.Transport` 连接池并为每次调用返回各自独立的 `*Client` 实例（同时保留 `Client` 读写锁保护），消除跨调用 `SetHeader`/`SetDebug` 串味及与在途 `R().Get()` 请求并发触发的数据竞争。

### 行为变更与新增（`mcp/remote`、`a2a/remote`、`builder`、`management/adapters`、`core/observe`、`core/durable`、`workflow`、`store/memory`）：Phase 3 治理、追踪与崩溃上限收尾（G-08、G-13、G-18、G-20、G-21、O-01、O-02、D-06、D-11）

- **MCP 默认不向远端外发 `Principal`（G-08，默认行为收紧）**：`mcp/remote.Tools` 默认不再将调用方 `Principal` 写入 CallTool `_meta`；需透传时由宿主显式启用 `WithPrincipalPropagation()` 或 `WithPrincipalFilter(fn)`。`PrincipalFromMeta` 文档明确标注 `_meta` 为未签名 JSON，仅在传输层已认证调用方时可信。
- **审批等待信息默认仅持久化 `intent_hash`（G-21，默认行为收紧）**：`management/adapters.NativeFactory` 的审批等待点 `Info` 默认不再持久化原始 `arguments`，仅记录 `kind`、`intent_hash`、`tool`、`reason`（及策略来源 `policy_id`/`policy_version`）；新增 `NativeFactory.RedactApprovalArgs` 供宿主显式开启并写入脱敏后的参数正文。
- **检索租户过滤强制开关（G-18）**：`builder.RetrievalConfig` 新增 `RequireTenantFilter bool`；启用且挂载 `Retriever` 时若未提供 `Filter`，`builder.Build` 以 `errors.KindInvalidConfig` 失败。
- **跨协议 W3C Trace 传播与检查点 Span Link（O-01）**：`mcp/remote`（`_meta`）与 `a2a/remote`（HTTP 头）出站自动注入 `traceparent`/`tracestate` 并提供 `ExtractTraceContext`；`core/durable.Snapshot` 持久化 `TraceParent`/`TraceState`，`core/durable.Runner` 与 `workflow.DurableGraph` 恢复检查点时自动为新 span 挂载指向原 trace 的 Span Link；`core/observe` 新增 `TraceParentFromContext`、`ExtractTraceContext`、`WithRemoteSpanLink`、`AddRemoteSpanLink`。
- **事件与 span 补齐关联字段（O-02）**：`core/observe.Event`、`NewLogObserver` 与 OTel span 属性新增 `SessionID`（自动取自执行域会话）、`WorkflowID`（`observe.WithWorkflowID`，持久图与子图保留根 `RunID` 同时独立记录图运行 ID）与 `CallID`（`tools.Dispatcher` 工具调用填充）。
- **步骤与节点崩溃尝试上限（D-06）**：`core/durable.Runner` 新增 `MaxStepAttempts`（`Snapshot.StepAttempts`）、`workflow.DurableConfig` 新增 `MaxNodeAttempts`（`graphState.NodeAttempts`，中断等待恢复不消耗次数），超限时停在 `durable.ErrOperationAttention` 防止毒消息无限重跑。
- **P3 细节加固（G-13、G-20、D-11）**：`builder` 配置快照克隆 `TrustedSources` 防止构建后外部改写；`builder/contextpolicy.Compaction` 渲染对话记录时转义默认及自定义 `Prompts` 的开闭标记防止记录区段被提前闭合；`store/memory.Store` 的 `Put`/`PutWithMetadata`/`Delete`/`Clear` 写入前检查 `ctx.Err()`。

### 修复与新增（`tools`、`core/observe`、`builder`）：非只读审批隔离、会话授权撤销代际与级联、默认授权兜底策略、单次策略来源追溯及宿主持久策略覆盖（G-05、G-07、G-09、G-16、G-17、G-19）

- **非只读调用不跨调用合并审批（G-05）**：`Pipeline` 审批合并键对非 `ReadOnly` 工具纳入 `CallID`（无 `CallID` 时不合并），杜绝同会话并发的两个相同写调用共享一次 `ApprovalAllowedOnce`；宿主确认 `ReadOnly: true` 的只读调用仍可合并审批。
- **会话授权跨实例一致、父级撤销级联子委派链与撤销代际防竞态复活（G-09、G-16）**：配置 `Pipeline.GrantStore` 时，可持久化授权的命中校验以 `GrantStore` 为准，另一实例撤销后立即失效；`RevokeGrants` 与 `Grants` 按委派链前缀匹配，撤销父主体同步清除其子委派链授权（不影响父链与兄弟链）；授权存储记录升级为 `goagent-grants-v2`（兼容平滑读取 `v1`），引入单调递增的 `RevokeGen`，`RevokeGrants` 在存储锁内总是递增落盘、`addGrants` 校验代际一致后才写入，杜绝审批与撤销并发时授权复活。
- **未配置授权策略时启用默认兜底策略（G-17）**：新增 `tools.DefaultAuthorizationProvider()`（策略 ID `goagent.default_authorization`，版本 `v1`），在 `DispatchConfig.Authorization == nil` 时自动兜底：对 `DangerHigh`、`DangerCritical`（含未登记的远端工具）返回 `AuthAsk`（无审批人即拒绝），未知风险等级返回 `AuthDeny`，其余返回 `AuthAllow`。宿主提供 `DispatchConfig.Authorization` 可整体替换默认策略；污点审批保持为内核不变量。
- **单次授权策略 ID 与版本记入事件与审批记录（G-19）**：`observe.Event` 新增 `PolicyID` / `PolicyVersion`（及 `observe.SetPolicy`、`NewLogObserver` 日志字段），`tools.ApprovalRequest` / `tools.ApprovalResult` 新增 `PolicyID` / `PolicyVersion`，单次 `Allow`/`Ask`/`Deny`、`AuthorityScope` 拒绝与 Layer 1 `tool_filtered` 事件及持久审批记录均保留策略来源。
- **宿主覆盖工具持久重试与对账策略（G-07）**：`tools.MetadataOverride` 新增可选字段 `DurablePolicy *DurablePolicyOverride`（`MaxAttempts`、`RetryFailed`、`RetryInterrupted`、`DisableReconcile`），优先于工具自声明的 `DurablePolicyProvider`、`DurableCallPolicyProvider` 与 `ReconcilableTool`（宿主 `WithReconciliation` 仍优先生效）。

### 修复（`core/durable`、`tools`、`core/budget`）：普通失败先查回执、写工具默认 fail-closed 与预算池原子提交及修订号 fencing（D-04、D-09）

- **普通失败记录在重试前先调 `Reconcile`（D-04）**：`durable.Do` 对 `status == "failed"` 且 `failure_kind != "not_resumable"` 的可恢复失败记录，同样在重试前先执行 `OperationPolicy.Reconcile`，避免外部副作用已落盘但执行返回业务/传输错误时重复执行。
- **持久运行中写工具默认 fail-closed（D-04）**：`tools.Dispatcher` 的默认持久策略仅对宿主确认 `ReadOnly: true` 的只读工具启用 `RetryFailed: true`；未实现 `DurablePolicyProvider` 或 `ReconcilableTool` 的写工具（含未确认只读的本地工具）默认 `RetryFailed: false`、`RetryInterrupted: false`，失败恢复交由宿主介入。实现 `ReconcilableTool` 且未自定义 `DurablePolicyProvider` 的写工具保持 `RetryFailed: true`，恢复时先查回执、仅在确认未落盘时重试。
- **预算池与运行账本同库原子提交与跨库修订号 fencing（D-09）**：`budget.Controller` 账本引入单调递增的 `Revision` 字段；当控制器与父 `Pool` 共用同一 `durable.Store` 时，两者通过 `SaveAll` 在单次事务中原子写入并联合校验租约；分属不同 `Store` 时，`Pool` 记录按运行维度的 `RunRevisions`，以 `durable.ErrLeaseLost` 拒绝旧持有者过期快照覆盖并在同修订号写入时按维度保守取 `max`，杜绝租约切换竞态导致预算池用量少计。

### 修复（`tools`、`builder`、`multiagent`）：不可信拒绝结果打污点、子 Agent 重放保留污点与交接 JSON 序列化

- **不可信工具非成功与拒绝结果打污点（G-02）**：不可信或远端工具已执行后返回的结果（含 `tools.Rejected`、参数错误、裸工具非成功结果与 `Reconcile` 找回的拒绝结果）同样打上 `trust=untrusted` 标签并记录污点，防止远端错误文本绕过污点审批；框架准入阶段直接拒绝的调用未执行工具，不产生污点。
- **子 Agent 工具结果持久重放保留污点（G-15）**：嵌套 Agent 与 `HandoffTools` 执行期间产生的污点来源集合按调用独立收集，随工具结果持久化到操作日志，换实例恢复重放时完整还原到父级状态（含成员业务失败路径与多层嵌套，并发兄弟互不串染）。
- **`HandoffPacket` 默认序列化为 JSON（K-02）**：`HandoffPacket` 实现 `String() string` 输出保留字段名的 JSON，避免默认 `DefaultInputSerializer` 退化为 Go 结构体打印格式。

### 修复（`tools/middleware`、`workflow`、`harness/env`）：禁止缓存包在 Dispatcher 外层、修复持久图根 RunID 冲突与会话级文件观察隔离

- **禁止在 Dispatcher 工具外层装配缓存中间件（G-01）**：`middleware.CachingMiddleware.Wrap` 检测到被包装工具由 `tools.Dispatcher` 治理（含穿透透明包装层）时在装配期以 `errors.KindInvalidConfig` panic，防止缓存命中绕过授权、撤销、污点审批与预算。迁移：先用 `middleware.Caching` 包装原始工具，再注册进 `Dispatcher`。
- **持久图不再覆盖父级根 RunID（D-02）**：`workflow.DurableGraph` 按 `observe.RunIDFromContext` → `usage.FromContext(ctx).RunID` → `budget.FromContext(ctx).Configuration().RootKey` → 图运行 ID 顺序确定根 RunID，修复持久子图内嵌 Agent 或顶层持久图带根预算时误报 `agent observation root conflict` / `agent budget root conflict` 的问题。
- **工作区文件观察与检查点按会话隔离（H-01）**：`harness/env.Observed` 与 `harness/env.Checkpointed` 改按 ctx 会话 ID（经 `tools.WithSessionID` / `execution.Scope` 绑定）分别记录读取版本与修改前快照，防止多会话共享装配下 `WriteFile` 丢失更新或 `Revert` 误撤其他会话改动；新增 `Observed.ForgetSession` 与 `Checkpointed.ChangesFor`。

### 修复（`tools`、`builder`、`workflow`、`llm/providers`）：审批后复查过期、未知风险上限收紧、插件钩子冲突校验、Gemini 断流重试与统一 PanicHook 上报

- **审批等待后复查 `AuthorityScope` 过期（G-04）**：`tools.Dispatcher` 在执行工具与预留工具预算前再次校验 `AuthorityScope`，审批等待或排队期间过期将直接以 `KindPermissionDenied` 拒绝且不消耗额度。
- **未确认风险等级的非只读工具受 `MaxRiskLevel` 保守约束（G-06）**：设置 `AuthorityScope.MaxRiskLevel` 时，未登记风险等级的非只读工具按 `DangerHigh` 裁决，不再放行通过 `MaxRiskLevel=low/medium`；需放行的低危工具须在 `MetadataOverrides` / `ToolOverrides` 中显式确认。
- **经 `plugin.Dispatch` 或 `Spec.Tools` 装配的 Dispatcher 钩子纳入冲突校验（K-12）**：`builder.Build` 自动从所有已治理工具提取对应 `Dispatcher.HookSpecs()` 并入钩子图校验，与 `Spec.Dispatcher` 行为一致。
- **Gemini 空响应/空流/断流归类为可重试网络错误（K-18）**：`llm/providers/gemini.go` 三处 `io.ErrUnexpectedEOF` 改经 `geminiProviderError` 包装，使 `llm.ClassifyError` 识别为可重试的 `ReasonNetwork`。
- **工具、Builder 与 Workflow 的 panic 统一触发 `core.WithPanicHook`（O-05）**：各包恢复 panic 时经 `internal/execscope` 通知上下文绑定的 `PanicHook`，不再静默漏报。

### 新增与修复（`workflow`、`builder`、`tools`、`multiagent`）：运行级污点跨图步骤与检查点传递（G-03）

- **跨步骤与全拓扑污点传递**：`workflow.Graph` 与 `workflow.DurableGraph`（覆盖 `Sequential`、`Loop`、`RouterSupervisor`、`IsolatedStep`、`ParallelStep` 与直接调 `Dispatcher` 的节点）通过运行级污点上下文跨步骤传递污点；并行兄弟分支运行期互不串染，汇聚时保守并入成功与落定失败分支的污点（忽略被取消分支）。
- **持久检查点与迁移保留污点**：持久图检查点与并行分支检查点持久化污点集合，审批暂停、中断恢复、并行重试、检查点迁移与嵌套持久子图（`AsChildRunnable`）重放均不丢污点；`workflow.GraphSnapshot[T]` 新增只读字段 `Taint []string` 供审批 UI 与 `WithBeforeApprove` 检查。旧版无 `taint` 字段的检查点向前兼容恢复。
- **行为变化**：图编排中上游步骤读取不可信内容后，下游步骤调用非只读工具将发起污点审批（无 `Approver` 时被拒并退回模型）。设计见 `docs/design/GRAPH_TAINT_G03.md`。

### 修复与改进（`builder`）：纯对话路径并入统一执行循环（K-01）

- **零工具 Agent 支持上下文压缩、循环扩展点与 `Handle`**：移除独立的纯对话分支，零工具对话与有工具循环统一执行同一路径（持久操作键统一为 `model/turn/<round>`）。零工具 Agent 现可直接配置 `Spec.Compaction`（含上下文超长自动压缩重试）、`PreStep`、`ResponseHooks`、`TurnStopping`、`PromptSections`、`PromptContexts` 以及 `Start`/`StartWithEvents`（`Handle`）。
- **客户端能力约束收窄**：仅依赖 `ModelRequest.Client` 签名的 `RequestHooks` 以及配置工具/`ReturnDirectTools`/`Offloads` 要求 `llm.ToolStreamClient`；其余循环扩展点与压缩对普通 `llm.Client` 同样生效。
- **零工具 `TurnStopping` 额度预留对齐**：零工具模式下 `TurnStopping` 续跑只需预留 1 步修订回答额度（有工具模式仍保留 2 步以容许一次工具调用与最终回答）。
- **记忆召回重试同步刷新**：统一循环在 `RequestError` 原样重试前按已采纳引用重新还原长期记忆，确保重试期间被 `Forget` 的记录不再发给模型。

### 行为变更（`builder`）：Agent 实例终身绑定单一会话且忙时直接报错（K-15）

- **终身会话绑定**：`ConfigurableAgent` 在构建时显式配置 `Identity.SessionID`（或从构建 `ctx` 继承会话 ID）即终身锁定该会话；未显式配置时在首次执行时锁定。后续调用传入不同会话 ID 直接返回 `errors.KindConflict`，杜绝跨会话串用进程内状态与污点。
- **忙时快速失败不排队**：实例正在执行轮次时，`Invoke`、`Stream`、`ExecuteStream`、`Start`/`StartWithEvents` 的并发调用不再排队等待 `executionGate`（也不消耗 `Loop.Timeout`），而是立即返回 `errors.KindConflict`。跨会话或并发执行请为每次会话/并发分支构建独立实例。

### 破坏性变更与文档补充（`multiagent`、`workflow`、`docs`）：`AgentStep` 显式隔离策略（G-11）与持久并行/Handle 边界说明（K-03、K-04）

- **`multiagent.AgentStep` 显式要求 `IsolationPolicy`（G-11，`multiagent` 实验包）**：签名由 `AgentStep(name, agent, in, out)` 调整为 `AgentStep(name, agent, policy IsolationPolicy, in, out)`。即使传入零值 `IsolationPolicy{}`，每次节点访问仍经 `IsolateMember` 将节点名追加到 `Principal.DelegationChain`（与 `HandoffTools` 保持一致）；继续叠加 `IsolatedStep` 计算动态 `scopeOf` 时不会重复追加委托链。
- **补充治理与拓扑边界文档（G-11、K-03、K-04）**：在 `docs/guides/MULTI_AGENT_PATTERNS{,_CN}.md` 增加 `AgentStep` 与 `HandoffTools` 治理差异表，并在 `workflow/README{,_CN}.md` 与 `docs/guides/AGENT_COMPOSITION{,_CN}.md` 明确持久并行 Agent 分支终态模型失败的恢复边界（K-03）及 `Handle` 仅作用于直接运行的 `ConfigurableAgent`（K-04）。

### 破坏性变更（`core/session`、`core/durable/leasestore`、`core/durable/storetest`、`management`）：会话锁返回可取消 `lockCtx` 与对话事件 fencing（D-05、D-01、D-03）

- **`core/session.Store.Lock` 签名升级（D-05）**：由 `Lock(ctx, id, name) (unlock func() error, err error)` 改为 `Lock(ctx, id, name) (lockCtx context.Context, unlock func() error, err error)`，与 `durable.Store.Lock` 语义完全对齐；`MemoryStore`、`FileStore`、`leasestore.SessionStore` 及 `management` / `testing/replay` 调用点同步更新。迁移：接收三返回值并向下游传递 `lockCtx`。
- **会话锁丢失取消旧执行者并删除 `NoLossCancel`（D-01）**：`leasestore.SessionStore.Lock` 统一登记本地有效期并在租约丢失时以 `durable.ErrLeaseLost` 取消 `lockCtx`，`session.DurableStore.Lock` 直接透传该 `lockCtx`；删除 `storetest.Leases.NoLossCancel`，会话支撑的 `DurableStore` 与原生 `durable.Store` 运行完全相同的租约丢失一致性套件。`management.Worker` 获取 `"management/execution"` 会话锁时以 `PersistTimeout` 限制等待获取时长，但令 `lockCtx` 跟随任务生命周期并在丢租约时取消运行。
- **对话事件写入带租约 token fencing（D-03）**：`leasestore.SessionStore.Lock` 将所持租约令牌绑定到 `lockCtx`，`Append` / `AppendAll` 自动校验并把会话租约并入 `EventBatch.Fences` 随后端事务原子校验；租约被接管后，旧持有者经 `Recorder.Append` 或 `Store.Append` 抢先写入对话事件（即使使用 `context.WithoutCancel(lockCtx)`）均返回 `durable.ErrLeaseLost`，不再污染会话历史或使新持有者遇到 `ErrSessionConflict`。`sessiontest.Run` 新增三项会话租约与对话 fencing 一致性用例。

## [0.81.0] - 2026-12-24

### 破坏性变更（`core/session`）：`Recorder.Sync` 增加污点参数

- 签名改为 `Sync(ctx, messages, tools, taint []string)`，无污点传 `nil`。
- `TurnStart`、`MessageData` 新增 `Taint` 字段（JSON `taint`，空时省略）；新增 `session.Taint(events)`，返回未撤销事件上的污点并集。

### 修复（`builder`）：只靠会话日志重放历史时污点丢失

- 问题：只配 `SessionLog`、未开 `Context.SessionState` 时，换一个 Agent 实例后历史中的不可信内容仍在请求里，污点为空，非只读工具不经审批执行。
- 修复：污点写进 `turn/start` 与消息事件，Builder 使用历史前并入当前状态。

行为变化：

- 此类会话在新实例上调用非 `ReadOnly` 工具会发起审批，没有 `Approver` 时被拒绝。
- 清除污点需要开新会话并换新实例，或回退到打污点之前并换新实例。未开启 `SessionState` 时，仍在运行的旧实例保留内存中的污点，并写进之后的事件。
- 多个会话共用一个 Agent 时，互相传染的污点现在会写进各自的日志，换实例也清不掉。
- 日志中的污点不按当前 `TrustedSources` 过滤。
- 旧会话以及旧版本写入的事件不带污点，不补记。

## [0.80.0] - 2026-12-23

### 修复（`management`）：遗留的命令不再卡住整个命令队列

命令指向的记录已不存在时（例如宿主直接改过存储），工作器每轮都停在这条命令上，之后的命令永远不执行。现在会话命令转入 `attention`、任务记录缺失的 `applying` 命令转为 `conflict`，队列继续处理，并通过 `Config.Report` 上报一次（`session_apply` / `recover`）。所属会话已删除的命令无法再重置，会保留在存储里。

已知边界：`commands` 中无法解码的文档仍会让整轮 poll 失败。

### 新增（`core/observe`）：tool 事件记录宿主确认

- `Event.HostConfirmed`（日志字段 `host_confirmed`）表示该工具的治理元数据来自宿主 `MetadataOverride`（放宽或收紧均算），而非工具自报，供审计追溯治理依据。工具自行发出的事件不带该字段。

### 修复（`builder`）：裸工具自称发事件不再关掉审计记录

- 问题：裸工具在元数据里声明 `EmitsEvents` 时，builder 不为它发 tool 事件，而它并未经过 Dispatcher，这次调用没有任何记录。
- 修复：只采信 Dispatcher 工具的 `EmitsEvents`。自行发事件的裸工具现在会多出一组 builder 事件。自写包装器包住 Dispatcher 工具而未实现 `TransparentWrapper` 时同样按裸工具处理，同一次调用会记两组事件；改用 `middleware.Wrap`。

### 破坏性变更（`builder`）：没有任何上限的回合须显式声明

- `MaxIterations` 与 `Timeout` 为 0、且 ctx 既无截止时间也无设了限额的预算时，带工具的 Agent 在回合入口返回 `errors.KindInvalidConfig`，不再只记告警。没有工具的 Agent 不进入工具循环，请求次数只受 `MaxRequestRecoveries` 与 `InterruptedModelResends` 限制，不受影响。
- 预算算作上限的条件：本运行或所挂预算池的 `MaxModelRequests` 或 `MaxReservedTokens` 非零，或设了 `DeadlineUnixMilli`。`MaxToolCalls`（被拒或无效的调用不扣额度）、`MaxAgentCalls` 与 `LineageLimits` 不算。新增 `budget.Controller.Bounded()` 返回该判定。
- 每个 Agent 单独判定：ctx 的截止时间和预算会传给子 Agent，父级的 `MaxIterations` 不继承。零值 `Loop` 的子 Agent 在只设了 `MaxIterations` 的父级下会在委派时失败。
- 迁移：设置 `Loop.MaxIterations` 或 `Loop.Timeout`，传入带截止时间或设了限额预算的 ctx；确需不限时设 `Loop.Unbounded: true`。

### 破坏性变更（`core/budget`）：按 Agent 分支限额

- `Config.LineageLimits` 与 `LineageLimit` 在根账本内按 AgentID 路径前缀限制模型请求、预留 token 与 Agent 调用数；超限返回 `ErrLineageBudgetExceeded`，计入 `IsBudgetStop`：子 Agent 撞到分支限额会结束整个运行，不会交还模型。
- `Controller.Configuration()` 返回的 `LineageLimits` 是副本，修改它不影响控制器。
- 破坏性：`budget.Config` 含切片字段后不可比较，内嵌它的 `management.Task` 同样如此；用 `==` 或用作 map 键的代码改用 `reflect.DeepEqual` 或 `Config.RootKey`。
- 分支 token 限额要求根 `MaxReservedTokens` 大于 0。首版不限制工具调用。
- 配置了 `LineageLimits` 的运行无法打开旧账本；未配置的运行不受影响。

### 破坏性变更（`tools`、`builder`、`interfaces`）：工具的只读与并发声明须经宿主确认

- 裸工具（未经 `Dispatcher.Tools()`）必须在新增的 `builder.Spec.ToolOverrides` 中确认 `ReadOnly`，否则 `Build` 失败；有副作用的工具改经 Dispatcher 接入。内置的只读工具（`read_context_result`、召回与记忆工具等）裸用时同样需要确认。
- 新增 `tools.MetadataOverride.Validate()`，拒绝无法识别的 `Danger`。
- 覆盖值整体替换工具自报的 `Danger`、`ReadOnly`、`PermissionScope`、`UntrustedOutput`、`ConcurrentSafe`。`MetadataOverride` 新增 `ConcurrentSafe`，`Danger` 必填；返回外部内容的工具须设 `UntrustedOutput`。
- Dispatcher 对没有覆盖项的本地工具不再采信自报的 `ReadOnly` 与 `ConcurrentSafe`。未确认时，污点后的调用转入审批，中断后的调用交宿主处理而不自动重试，同一轮不并发。迁移：在 `DispatchConfig.MetadataOverrides` 中确认。
- `tools.InvokeUngoverned` 最后一个参数改为 `MetadataOverride`；删除 `tools.UngovernedPolicy`、`builder.LoopConfig.AllowTaintedUngovernedCalls`、`interfaces.ToolMetadata.DurableCalls`。
- 持久 Agent 只接受 Dispatcher 返回的工具（可经 `middleware.Wrap` 包装）；自行声明日志能力的适配器与第三方包装器不再通过。
- 插件贡献的工具不能自行授权，由宿主在组装后填写覆盖项或使用 `plugin.Dispatch`。
- `tools.AuthorizeExposure` 新增第三个参数 `confirmed map[string]MetadataOverride`：裸工具在展示阶段与调用时按同一份元数据裁决，builder 传入 `Spec.ToolOverrides`。Dispatcher 工具（含经中间件包装的）不受它影响。迁移：直接调用方传入覆盖表或 `nil`。
- 未确认的工具只有自报 `DangerLow` 视为放宽并清除（与未声明等价）；自报中危及以上、或无法识别的等级保留，仍受 `MaxRiskLevel` 约束。空值按 `low` 处理；要按更高等级限制某个工具，在覆盖项中确认。
- `read_context_result`、召回与记忆检索等内置工具读取的是不可信内容，覆盖项须带 `UntrustedOutput: true`，否则污点会被清除。

### 破坏性变更（`tools/middleware`）：结果缓存只用于宿主列出的工具

- `Caching` 不再按工具自报的 `ReadOnly` 决定是否缓存；新增 `WithReadOnlyTools(names...)` 与 `CachingConfig.ReadOnlyTools`。未列出的工具每次都执行。
- 迁移：把原先依赖缓存的只读工具名传给 `WithReadOnlyTools`。

### 破坏性变更（`core/durable`）：租约丢失会取消持锁方的 context

- `Store.Lock` 改为返回 `(context.Context, func() error, error)`。确认丢失租约或本地有效期耗尽时，返回的 ctx 以 `ErrLeaseLost` 为原因取消；`Runner.Run`、`durable.Do` 与 `DurableGraph` 经新增的 `durable.JoinLeaseLost` 把它并入返回错误。
- 一致性套件 `storetest.Leases` 新增 `NoLossCancel`，租约丢失时不取消 `Lock` 返回 ctx 的实现（锁来自会话锁）设为 true。
- 迁移：实现方在锁不会丢失时原样返回传入的 ctx；调用方持锁期间改用返回的 ctx。完成记录仍须用 `context.WithoutCancel` 写入。
- `leasestore.Backend.RenewLeases` 改为返回 `(lost []Lease, err error)`，自定义后端须报告已不归自己的租约。
- `leasestore.Config.OpTimeout` 默认值改为 `min(3s, (LeaseTTL-2*RenewInterval)/2)`；`OpTimeout >= LeaseTTL-2*RenewInterval` 的配置（含 `RenewInterval >= LeaseTTL/2`）现在被 `New` 拒绝，以保证单次续租失败不会丢锁。
- 下游：`goagent-contrib` 的 `durable/pgstore`、`durable/gormstore` 须随本版本一起迁移。
- 范围：取消只传到配合 ctx 的执行体；忽略取消的代码仍会跑完当前步骤，其结果写入被 fencing 拒绝。`core/session` 的会话锁不在本次范围。

### 修复（`core/budget`）：超过 `MaxAgentCalls` 按预算停止处理

- 新增哨兵 `ErrAgentCallLimit`，并纳入 `IsBudgetStop`。
- 行为变化（分支限额的 `ErrLineageBudgetExceeded` 同样适用）：此前 handoff 与工具循环可能把该错误当作普通失败交还模型，现在会结束运行；management 任务记为 `budget_exhausted`。
- 单条调用链深度超过上限原先报 `KindInvalidInput`，现在同样返回该哨兵。

### 新增（`media/image`）：内置 MiniMax、OpenAI 兼容与 Google Imagen 文生图提供方

- 内容：`image.Generate` 按名称分发到已注册的提供方，可用 `image.Register` 增加或替换。默认端点、模型与超时在 `constants`（`OpenAIImageBaseURL`、`MiniMaxImageBaseURL`、各提供方默认模型与 `DefaultImageGenerationTimeout`），Google 端点复用 `GeminiBaseURL`。
- 分层：`media` 位于导入分层第 2 层。

## [0.79.2] - 2026-12-19

### 修复（`builder`）：Request 钩子增删或移动消息时，召回记录被遗忘后的持久恢复不再误报意图冲突

- 问题：工具循环中，一步请求采用的召回记录在恢复前全部被删除时，请求里不再有召回消息，意图中的召回占位只能按钩子执行前的位置插入。Request 钩子在召回前插入消息或移动召回消息后，位置对不上（召回正文仍有记录时意图按正文定位，不受影响），已完成的步骤恢复时报 `replay refused: operation intent or attempt policy changed`。
- 修复：这种情况下请求里仍发一条只有召回标题（`RecallPrefix()`）的消息，意图按正文找回它的位置。被删除的记录内容仍不发给模型；钩子改写召回正文时照旧报意图冲突。纯聊天路径不执行 Request 钩子，行为不变。
- 测试：`TestLongTermMemoryRequestHookOnRecallResume`（新增「开头插入消息」，「移到开头」改为恢复成功）、`TestLongTermMemoryDurableResumeDropsForgotten`。

## [0.79.1] - 2026-12-19

### 修复（`memory`、`builder/contextpolicy`）：`memory_search` 与 `recall_history` 声明只读，运行有污点后不再被拦截

- 问题：v0.78.0 起，记忆召回正文非空时给运行打 `source:memory` 污点（`TrustedSources` 默认为空），之后非只读工具需要审批。`memoryTool` 没有实现 `Descriptor`，`memory_search` 被当作非只读：经 Dispatcher 时没有审批人就退回模型，作为裸工具调用时直接报 `KindPermissionDenied`，配置了召回的 Agent 无法再检索记忆。
- 修复：`memory_search` 声明 `ReadOnly` 与 `UntrustedOutput`。它的结果与召回同样来自过去的对话，调用后运行带 `tool:memory_search` 污点；只用 `memory_search`、不配召回的宿主，此后调用写工具也需要审批。信任记忆的宿主用 `DispatchConfig.MetadataOverrides` 为 `memory_search` 登记覆盖项清除它。`memory_save`、`memory_replace`、`memory_forget` 仍不是只读。
- 同类问题：`recall_history`（`contextpolicy.RecallTool`）只读本会话日志，同样未声明只读，运行有污点后被拦截；现在声明 `ReadOnly`。它读回的是本会话历史，其中不可信的内容进入上下文时已经打过污点，不再声明 `UntrustedOutput`。
- 测试：`TestMemoryToolsTaintGovernance`、`TestRecallToolRunsAfterTaint`。

## [0.79.0] - 2026-12-19

### 破坏性变更（`workflow`、`builder`、`multiagent`、`core/state`、`interfaces`）：删除无调用方的导出 API

- 内容：删除以下符号及其测试。
  - `workflow`：`PlanExecutor`、`NewPlanExecutor`、`PlanConfig`、`Replanner`、`StepExecutor`、`StepExecutorFunc`、`StepOutput`、`StepFailure`、`PlanResult`、`PlanStopReason`（含 `PlanBudget`、`PlanNeedsReview`、`PlanReplanFailed`、`PlanStepFailed`、`PlanWritebackIncomplete`）、`PlanStoppedError`。
  - `builder`：`NewPlanStepExecutor`（`plan_step.go`），随之删除按步骤收窄工具的钩子逻辑；`builder` 不再导入 `workflow`，`workflow` 不再导入 `core/state`。
  - `multiagent`：`RouteHandoff`、`RolePolicy`，以及整个 `adversarial.go`（对抗评审：`AdversarialReviewer`、`AdversarialReviewConfig`、`NewAdversarialReview`、`ReviewVerdict` 及 `Verdict*` 常量、`ReviewIssue`、`ReviewResult`）；`HandoffPacket` 保留，交接工具参数 schema 不再含 `required_writes`。
  - `core/state`：`PlanWorkspace`、`NewPlanWorkspace`（及其全部方法）、`PlanStep`、`ReviewRecord`、`StepStatus` 及全部 `Step*` 常量、`UnifiedState.Workspace`、`GoalAnchor.RequiredWrites`。`GoalAnchor`、`Mechanical`、`NewUnifiedState` 保留。
  - `interfaces`：`ExternalAcceptanceProbe`，以及只为它服务的 `AcceptanceStatus`（含三个常量）、`AcceptanceRequest`、`AcceptanceResult`（整个 `probe.go`）。
- 迁移：内核不提供替代 API；动态规划改用 goagent-harness 的 `planning`，或由调用方自行实现。`UnifiedState` 序列化不再包含计划工作区。
- 旧数据：`UnifiedState` 反序列化按默认宽松模式忽略未知成员，旧版本写下的 `workspace` 与 `goal.required_writes` 不报错、被静默丢弃，下次写入不再带出；会话日志恢复同样如此。
- 原因：四个仓库（contrib、harness、examples、knowledge-assistant）核对结果为 0 处使用。测试：`TestUnifiedStateUnmarshalIgnoresLegacyWorkspace`。
- 同版本的 R1-1 引入会话 schema 版本：不含 `session/schema` 事件的旧日志在 builder 打开会话时被 `session.ErrSessionSchema` 拒绝，见下方「会话日志加 schema 版本」。

### 破坏性变更（`llm`、`core/session`、`builder`）：消息带外 Kind，锚点与摘要不再按正文前缀识别

- 内容：新增 `llm.Kind`（`KindNone`、`KindAnchor`、`KindSummary`）与 `llm.Message.Kind`。`Kind` 标 `json:"-"`，不进入 provider 请求体，也不进入模型请求的意图哈希。新增 `session.MessageData.Kind`（`json:"kind,omitzero"`），Kind 随会话日志写入，`Derive`、`Archived` 与 `history/rewrite` 内的消息都带回；`Recorder.Sync` 在消息只有 Kind 不同时也会重写。持久执行下，PreStep 钩子的结果经 journal 往返后回写 Kind，重放前后一致。
- 迁移：自行构造的锚点与摘要消息需要带 Kind 才会被识别，改用 `contextpolicy.AnchorMessage`、`contextpolicy.SummaryMessage`，见下一条。
- 原因：锚点与摘要此前靠正文前缀识别，用户输入同样的前缀即可冒充。

### 破坏性变更（`builder/contextpolicy`、`builder`）：`IsAnchor`、`IsSummary` 只认 Kind，删除 `CompactionPrompts.SummaryPrefix`

- 内容：
  - `IsAnchor`、`IsSummary` 要求 `user` 角色且 `Kind` 分别为 `KindAnchor`、`KindSummary`，不再检查前缀。用户原话以锚点或摘要前缀开头，不再被固定保留或排除在原话之外，压缩时按普通用户消息处理。
  - 删除 `CompactionPrompts.SummaryPrefix`（JSON 字段 `summary_prefix`），摘要前缀固定为常量 `SummaryPrefix`，只用于渲染。`Prompts` 参与 `Compaction` 的配置指纹，该字段带 `omitempty`，只有设置过非空 `summary_prefix` 的配置指纹会变，已持久化的指纹与新值不再匹配；未设置的配置指纹不变。
  - 新增 `SummaryMessage(body string) llm.Message`，生成带 `KindSummary` 的摘要消息；`AnchorMessage` 现在设置 `KindAnchor`。默认的 `KeepUserMessages` 不保留 `KindSummary` 的消息。
  - `builder`：`deriveHistory` 不再过滤历史中以 `RecallPrefix` 开头的 user 消息。`recallIntent` 先认召回消息在请求中的原位置（`slot.index`）；Request 钩子增删消息使位置偏移时，按正文从后往前找；召回正文被钩子改写、两处都找不到时，保留正文进入意图，恢复时报意图冲突，不按位置误删用户消息。
- 迁移：手写 `llm.UserMessage(contextpolicy.SummaryPrefix + ...)` 或 `llm.UserMessage(contextpolicy.AnchorPrefix + ...)` 的地方，改用 `SummaryMessage`、`AnchorMessage`；配置里设置了 `summary_prefix` 的删掉该字段。
- 原因：用户文本不应因前缀获得锚点或摘要的待遇。由 `TestKindDecidesAnchorAndSummary`、`TestSummaryMessageRoundTripsThroughCompaction`、`TestUserTextWithReservedPrefixIsNotPinned`、`TestRecallIntentLocatesRecall` 固定。

### 破坏性变更（`core/session`、`builder`、`memory`、`management`、`constants`）：会话日志加 schema 版本，旧格式日志被拒绝

- 内容：
  - 新增 `constants.SessionEventSchema`（`"session/schema"`，数据 `{"version":1}`）、`session.NewSchemaEvent`、`session.CheckSchema`、`session.ErrSessionSchema`。新会话首轮的 schema 事件与 `turn/start` 在同一次 `Append` 写入。
  - `CheckSchema` 扫描原始事件：有 schema 事件时版本必须等于当前版本；没有 schema 事件但含 `turn/start` 的是旧格式日志；没有 `turn/start` 的（新会话，可能只有 `management/session` 或 `boundary/snapshot`）通过。不看事件位置。
  - builder 打开会话的所有路径（含已完成轮次的重放与 durable 恢复）和 memory worker 读日志前都会检查，不通过返回 `ErrSessionSchema`。不迁移，不补写。
  - memory worker 遇到该错误直接把任务记为 failed，不重试。`renderTurn` 不再跳过以 `RecallPrefix` 开头的消息。
  - `management.HistoryVisible` 排除 schema 事件，按该类型查询历史返回 `ErrManagementForbidden`。`session.Validate` 要求 schema 数据的版本为正整数，且事件不带 `Surface`。
- 迁移：升级前写下的、含轮次的会话日志无法继续使用，调用方换用新的会话 ID，或清理旧日志。直接向日志写 `turn/start` 的外部代码（测试夹具、导入工具）须在同一次写入里带上 `session.NewSchemaEvent()`。contrib 的 pgstore 中查询历史的 SQL 过滤需要同步排除 `session/schema`，随下游升级落地。
- 旧数据：升级前入队、尚未处理的 memory 任务读到旧日志时记为 failed；旧日志里已经写入的召回块不再被过滤。
- 原因：Kind 等新字段只在新格式日志里可靠，旧日志不推断。由 `TestCheckSchema`、`TestSessionSchemaRejectsUnsupportedLog`、`TestSessionSchemaWrittenWithFirstTurnOnly`、`TestWorkerRejectsOldFormatJournal` 固定。

## [0.78.0] - 2026-12-18

### 破坏性变更（`builder`）：工具附加上下文并入 tool 消息并打污点

- 调用后钩子给结果追加的 `ToolOutput.AdditionalContext` 不再在一批工具结果之后作为 user 消息注入，改为以 `\n\n[工具附加上下文]\n- ...` 追加到产生它的那次调用的 tool 消息正文之后。offload 按含附加段的总长度判断，超限时附加段随结果一起落盘；`return_direct` 的答案只取工具正文。
- 附加上下文非空时运行带上污点 `source:tool-context`，此后调用非只读工具需要审批（顺序执行时包括同一批中之后的调用）。新增 `ContextSourceToolContext`，可列入 `ContextConfig.TrustedSources` 豁免。
- 迁移：依赖 user 角色附加消息的提示词或测试，改为读取对应 tool 消息；附加上下文来自宿主自有钩子且可信时，把 `ContextSourceToolContext` 列入 `TrustedSources`。带附加上下文的旧轮次请求内容变了：它们的持久执行记录不能按原请求重放，会话日志重放会报与记录不一致；没有附加上下文的记录不受影响。钩子给被拒或错误结果追加附加上下文时，tool 消息不再是纯 JSON，压缩不再为它生成错误签名。
- 原因：user 角色让钩子写入的内容与用户原话同权，钩子转述的工具内容可借此冒充用户指令。由 `TestToolAdditionalContext`、`TestReturnDirectExcludesAdditionalContext`、`TestOffloadIncludesAdditionalContext`、`TestReplayedToolKeepsAdditionalContextTaint` 固定。

### 破坏性变更（`builder`）：检索证据与长期记忆召回给运行打污点

- 检索证据非空时运行带上污点 `source:retrieval`，长期记忆召回正文非空时带上 `source:memory`；重放已完成轮次时按原执行判断（召回的记忆条目此后被删除也照样打），空结果不打。此后调用非 `ReadOnly` 工具：经 Dispatcher 的进入审批，没有 Approver 时被拒并退回模型；裸工具被拒，除非设置 `Loop.AllowTaintedUngovernedCalls`。
- 新增 `ContextConfig.TrustedSources []ContextSource`（`ContextSourceRetrieval`、`ContextSourceMemory`）：宿主列出信任的来源，这些来源不打污点；零值表示全部来源都打污点，`Build` 以 `KindInvalidConfig` 拒绝未知来源。
- 迁移：配置了检索或长期记忆、且模型会调用非只读工具的 Agent，要么为写工具配置 Approver，要么把确认可信的来源列入 `TrustedSources`。污点跨轮保留：开启 `SessionState` 时随会话状态持久化，失败轮次回滚时一并撤回；未开启时记在实例状态上，同一实例服务的后续会话都会带着它，每个会话应使用各自的 Agent。
- 原因：检索文档和记忆条目可能来自外部或用户输入，里面的指令能诱导模型调用写工具，而原实现只对工具输出打污点。由 `TestUntrustedContextGatesWriteTool`、`TestContextSourceTaint`、`TestContextTaintPersistsAcrossTurns`、`TestReplayedTurnKeepsContextTaint`、`TestTaintedRunAllowsReadOnlyTool`、`TestTrustedSourcesRejectsUnknownSource` 固定。

### 破坏性变更（`builder`）：检索证据改为请求期消息，并以 durable 操作记录

- 证据不再拼进用户消息，改为每次模型请求末尾一条单独的 user 角色消息：首行标明是不可信的文档内容，其后是 `{ref, id, source, content}` 的 JSON 数组。用户消息、对话历史和会话日志只保存原问题，后续轮次看不到之前的证据；工具循环的每一步都带同一份证据。
- 没有命中时不再发送「No relevant documents」文本，不发证据消息；`retrieval_sources` 等元数据和 `sources` 事件照常返回。
- 检索移到会话轮次打开之后执行。开启会话日志时检索失败会留下未结束的轮次，下一轮打开时补写中止，不进入历史。
- 配置 durable 日志时，检索结果记为操作 `retrieval/context`，意图为问题摘要与 `MaxDocuments`、`MaxContextRunes`：重放直接使用快照，不再调用检索器；同一执行键换了问题时，未开会话日志返回 `durable.ErrOperationIntentChanged`，开了会话日志则由会话日志先以冲突拒绝。证据全文随记录写入宿主的 durable store，保留期与隐私处理跟随该 store。
- 迁移：依赖证据出现在用户消息里的提示词或测试，改为读取请求末尾的证据消息。旧版本已完成的执行没有 `retrieval/context` 记录，在只读重放（`WithReplayOnly`）下返回 `durable.ErrReplayOnly`，不做兼容；模型请求意图随证据位置变化，旧记录同样不能重放。
- 原因：证据混在用户消息里，模型和下游都无法区分用户原话与文档内容，证据还会随历史进入后续轮次；检索结果不入日志时，重放会拿到与首次不同的证据。由 `TestRetrievedDocumentCannotForgeRequestStructure`、`TestRetrievedEvidenceStaysInItsTurn`、`TestRetrievalEvidenceDurableReplay`、`TestRetrievalFailureLeavesSessionUsable` 固定。

## [0.77.1] - 2026-12-17

### 修复（稳定包 `llm/providers`）：provider 导出 `ResolveReasoning`

v0.77.0 收口 provider 内部成员时删除了经嵌入提升的 `ResolveReasoning`，但 Agent 用量记录与 `llm.ValidateReasoningRequest` 仍按接口断言读取它：经 `WithReasoning` 配置的客户端默认推理参数不再进入用量记录的 `Reasoning`/`ReasoningConfigured`，请求前预检也看不到它（provider 发请求时仍会校验）。`OpenAIProvider`（含 MiniMax 等 OpenAI 兼容构造器）、`DeepSeekProvider`、`GeminiProvider`、`AnthropicProvider` 及 `DeepSeekStreamingProvider`、`GeminiStreamingProvider` 现在直接提供 `ResolveReasoning`：请求带推理配置时用请求的，否则返回客户端默认值的副本。

## [0.77.0] - 2026-12-17

### 破坏性变更（稳定包 `tools`）：`Pipeline.PruneGrants` 增加 ctx

- 签名由 `PruneGrants() int` 改为 `PruneGrants(ctx context.Context) int`。迁移：调用处传入 ctx（如 `p.PruneGrants(ctx)`）；回放或注入时钟时传入携带执行域时钟的 ctx。
- 原因：授权的签发与校验按执行域时钟（`execscope.Now`）计算，原实现用墙钟清理，回放或注入时钟时会提前清除仍有效的授权。由 `TestPipelinePruneGrantsUsesExecutionClock` 固定。

### 破坏性变更（稳定包 `llm/common`）：整包移入 `llm/internal/common`

- 迁移：外部不再导入 `github.com/kart-io/goagent/llm/common`。自定义 Provider 直接实现 `llm.Client`；判断错误能否重试用 `errors.IsRetryable` 与 `llm.ClassifyError`。各 Provider 不再导出这两个内部类型的字段与方法，见下一条。
- 原因：该包只被 `llm/providers` 使用，下游零引用；公开它会把 BaseProvider、重试与 HTTP 错误映射的实现细节冻结进 v1。

### 破坏性变更（稳定包 `llm/providers`）：provider 不再经嵌入导出内部类型的成员

- `OpenAIProvider`、`DeepSeekProvider`、`AnthropicProvider`、`GeminiProvider` 及其 Streaming 包装不再嵌入 `BaseProvider`、`ProviderCapabilities`，删除导出字段 `Config`、`BaseProvider`、`ProviderCapabilities` 与提升而来的 `GetModel`、`GetMaxTokens`、`GetTemperature`、`ResolveTemperature`、`GetTimeout`、`WithTimeout`、`GetTopP`、`MaxTokensValue`、`ApplyProviderDefaults`、`EnsureAPIKey`、`EnsureBaseURL`、`EnsureModel`、`ResolveReasoning`、`RejectReasoning`、`AddCapability`。保留 `ModelName`、`ProviderName`、`CacheIdentity`、`HasCapability`、`Capabilities`（`llm.CapabilityChecker` 与 Builder 缓存身份依赖）及各自原有的 `Provider`、`MaxTokens`。
- 迁移：`GeminiProvider` 新增 `EmbeddingModel()`，替代 `p.Config.EmbeddingModel`；其余配置由调用方在构造时自行持有。
- 原因：上一条内部化后，这些成员的类型无法在包外命名，却仍被提升到稳定类型上，内部实现的任何改动都会变成稳定 API 的破坏性变更。由 `TestProviderExportedMethodsExcludeInternalHelpers` 固定；`scripts/api-exposure.txt` 删除对应的两条 `identity` 登记。

### 破坏性变更（稳定包 `llm/providers`）：删除以配置结构为参数的构造器

- 迁移：`NewDeepSeekStreaming(config)` 改为 `NewDeepSeekStreamingWithOptions(opts...)`，`NewGeminiStreaming(config)` 改为 `NewGeminiStreamingWithOptions(opts...)`，`NewOllamaClientSimple(model)` 改为 `NewOllamaWithOptions(llm.WithModel(model))`。
- 原因：构造入口统一为 `*WithOptions` 一族，不再保留以 `*llm.LLMOptions` 为参数的第二套入口。

### 破坏性变更（稳定包 `core`）：Runnable 收缩与全局 panic 注册表改为 ctx 钩子
- 迁移：
  - `Runnable` 只保留 `Invoke` 和 `Stream`。`Batch`、`Pipe`、`WithConfig` 方法已删除，组合编排改用 `workflow.Graph`；批量调用由调用方自行循环。
  - 删除 `RunnableConfig`、`BaseRunnable`/`NewBaseRunnable`、`RunnablePipe`/`NewRunnablePipe`、`RunnableSequence`/`NewRunnableSequence`。自定义 Runnable 不再嵌入 `BaseRunnable`，直接实现 `Invoke` 和 `Stream`。
  - 删除 `PanicHandler`、`PanicMetricsCollector`、`PanicLogger`、`PanicHandlerRegistry`、`GlobalPanicHandlerRegistry`、`SetGlobalPanicHandler`、`SetGlobalMetricsCollector`、`SetGlobalPanicLogger`、`DefaultPanicHandler`、`NoOpMetricsCollector`、`NoOpPanicLogger`。需要指标或日志时，用 `core.WithPanicHook(ctx, func(ctx, core.PanicReport){...})` 在入口处挂钩子。
  - 恢复后的错误仍包装 `*errors.PanicError`，用 `errors.As` 读取 panic 值与调用栈。
  - `testing/panictest` 删除 `Recorder` 和 `Event`。
- 原因：
  - 全局注册表是进程级可变状态，违反“宿主拥有资源”，并发测试互相污染。钩子随 ctx 传递，不同 ctx 互不影响，ctx 上没有钩子时不会崩溃。
  - `Pipe` 把输出类型擦成 `any`，`Batch` 和 `WithConfig` 与 `workflow` 的编排能力重复。收缩后 `Runnable` 契约只剩执行与流式两个方法。

### 破坏性变更（稳定包 `core/middleware`）：删除七个内置中间件
- 迁移：删除 `NewRateLimiterMiddleware`、`NewCircuitBreakerMiddleware`、`NewValidationMiddleware`、`NewTransformMiddleware`、`NewAuthenticationMiddleware`、`NewDynamicPromptMiddleware`、`NewRandomDelayMiddleware` 及对应类型与 `ErrCircuitOpen`；保留 `NewLoggingMiddleware`、`NewStructuredLoggingMiddleware`、`NewTimingMiddleware`；其他策略由宿主自行实现 `middleware.Middleware`，工具调用限流用 `tools/middleware.RateLimit`。
- 原因：这些中间件没有下游使用方，稳定包只保留核心契约与日志、计时。

### 破坏性变更（稳定包 `builder`）：删除场景预设、快捷构造函数与 Initialize/Shutdown
- 迁移：`ConfigureForRAG`/`ConfigureForChatbot`/`ConfigureForAnalysis` 与 `QuickAgent`/`RAGAgent`/`ChatAgent` 改为显式 `builder.Spec` 加 `builder.Build`；检索设置 `Spec.Retriever` 与 `Spec.Retrieval`。`ConfigurableAgent.Initialize` 和 `Shutdown`（原本为空实现）已删除，`Build` 不再调用 Initialize，调用方去掉 `agent.Shutdown(ctx)`。
- 原因：预设把魔法参数写死在稳定 API 里；空生命周期方法暗示了不存在的资源。

### 破坏性变更（稳定包 `core/state`）：叙事平面改为内部实现
- 迁移：删除导出类型 `SessionNarrative` 与 `UnifiedState.Narrative()`；序列化格式不变；用 `UnifiedState.Anchor()` 读取锚点。
- 原因：该类型只被 `UnifiedState` 内部使用，没有外部调用方。

### 破坏性变更（稳定包规则）：API 稳定性政策改为 Clean Break
- 迁移：`docs/API_STABILITY.md` 与 `_CN` 删除“先 Deprecated 并保留一个次版本”，改为同一提交更新全部调用方、不留标记；新增第三方类型暴露表与 v1 后新增导出符号检查。
- 原因：与项目 Clean Break 原则统一，避免维护双轨。

### 破坏性变更（稳定包 `constants`）：删除 19 个无引用的常量
- 迁移：`DefaultAgentExecutionTimeout`、`DefaultAgentMaxIterations`、`DefaultApprovalTimeout`、`DefaultCompletionMaxTokens`、`DefaultDispatcherConcurrency`、`DefaultLLMTimeoutSeconds`、`DefaultOllamaTimeout`、`DefaultProviderMaxTokens`、`DefaultProviderTimeout`、`DefaultToolConcurrency`、`DefaultToolRetries`、`DefaultToolTimeout`、`DefaultToolTimeoutSeconds`、`MaxIdleConnsPerHost` 以及 `MarkerThought`、`MarkerAction`、`MarkerActionInput`、`MarkerObservation`、`MarkerFinalAnswer` 已删除，需要上限的调用方自行传显式值。
- 原因：框架已不再套用这些默认值，主仓与下游仓库均无引用；被删名字已登记到 `scripts/apicheck/retired_api.go`，不得重建。

### 变更（稳定包清单）：`llm/common` 与 `core/durable/migrate` 移出稳定清单
- 迁移：`llm/common` 已整包移至 `llm/internal/common`，外部不可再导入；`core/durable/migrate` 保留代码，改为实验性的一次性迁移工具，不再享有兼容承诺。稳定包由 26 个减为 24 个。
- 原因：前者是 provider 的内部实现，后者只用于一次性历史账本转换，均无下游使用，不应进入 v1 兼容承诺。

### 移除（非稳定包 `parsers`、`utils`、`store`）：零引用的存量代码

- `parsers` 整包删除。迁移：需要解析模型输出时自行实现，结构化输出用 `codec/json`。
- `utils/parser.go`（`ResponseParser*`）与 `utils/prompt.go`（`PromptBuilder`、`CommonPrompts`）删除；`utils/closer.go` 与 `utils/httpclient` 保留（goagent-contrib 仍在使用）。
- `store` 的 LangGraphStore 家族删除：`StoreValue`、`Option`、`WithClock`、`WithMaxEntries`、`LangGraphStore`、`StoreEvent`、`InMemoryLangGraphStore`、`StoreWithCache`。迁移：改用 `store.Value`、`store.Store`，内存实现用 `store/memory`（时钟注入用 `memory.WithClock`）。
- 原因：本仓与 goagent-contrib、goagent-harness、goagent-examples 均无使用者。

### 行为变更（稳定包 `llm/providers`，签名不变，升级前须核对）

- 工具的参数 schema 不是合法 JSON 对象时，Anthropic、OpenAI、Gemini 三个提供方统一返回 `KindInvalidInput` 错误。此前 Anthropic 与 OpenAI 会静默回落为空 schema，模型拿到的是与声明不符的工具。空 schema 与 `{}` 行为不变。

### 修复

- **`leasestore.Close`**：释放租约共用一份 `OpTimeout` 预算，并取消进行中的后台续租；此前对慢后端会按租约数累加而超出期限。预算用尽时未释放的租约靠 `LeaseTTL` 到期。
- **`tools.Pipeline` 会话授权**：`addGrants` 与 `RevokeGrants` 并发时，撤销之后内存里可能残留刚写入的授权，现按撤销计数丢弃。
- **`tools/middleware` 缓存**：`KeyFunc` 返回空键时本次调用不缓存。默认键函数在参数无法序列化时返回空键，此前会生成带时间戳、永远不会命中的键，缓存随调用次数增长；自定义 `KeyFunc` 返回空串时，不同参数此前会共用同一个缓存键。
- **`core/taskspace`**：补充提交阶段与取消的注释、取消场景测试与设计说明；行为不变。

## [0.76.0] - 2026-12-16

### 破坏性变更（实验性包）：`multiagent` 隔离配置只保留一份定义

- `Member` 的 `RoleScope`、`IsolateEnv`、`RevokeGrants` 三个字段改为内嵌 `IsolationPolicy`。读写 `m.RoleScope` 不变；字面量要改为 `Member{..., IsolationPolicy: multiagent.IsolationPolicy{RoleScope: ...}}`。
- `IsolateMember(ctx, member, pkt)` 改为 `IsolateMember(ctx, name, policy, delegated)`，原来只用到 `pkt.DelegatedScope`，现在直接传入。
- 原因：`HandoffTools` 成员与 `IsolatedStep` 节点各有一份相同的隔离字段，改一处容易漏另一处。

### 破坏性变更（稳定包 `builder/contextpolicy`）：`CompactionConfig.Annotate` 增加 ctx

- 签名由 `func(span []llm.Message) string` 改为 `func(ctx context.Context, span []llm.Message) string`，ctx 是本次运行的上下文。迁移：在函数参数前加 `ctx context.Context`（不用时写 `_ context.Context`）。
- 原因：附注需要读取按运行区分的宿主状态（例如任务级工作区的条目索引），原签名拿不到运行身份。持久重放复用日志中记录的附注，不调用 `Annotate`，由 `TestCompactionAnnotateNotCalledOnDurableReplay` 固定。

### 新增

- **`multiagent.IsolatedStep` 与 `IsolationPolicy`**：图节点可以单独收窄权限、追加委托链，并在节点的流关闭后吊销授权和拆除隔离环境，与 `HandoffTools` 成员一致。此前图拓扑的成员直接沿用调用方的全部权限；没有包装的 Step 行为不变。
- **任务级工作区 `core/taskspace` 与工具 `tools/taskspace`（实验性）**：按宿主给定的任务隔离 plan、note、finding、artifact 四类条目，存于宿主传入的 `durable.Store` 作用域；finding 与 artifact 写入后不可修改且须带引用。模型通过 `workspace_list`、`workspace_read`、`workspace_write` 访问（常量 `constants.ToolWorkspace*`；账本默认长度 `constants.DefaultTaskspaceLedgerSize`；note 正文上限 100000 字节；`taskspace.Config.MaxEntries` 限制单个任务的条目数，默认不限，超限新建返回 `KindRejected`，宿主写系统键不计入），宿主可在审批等写入前的步骤里用 `taskspace.CheckKey` 校验键，持久执行下崩溃重跑不会重复写入。设计见 [TASK_WORKSPACE.md](docs/design/TASK_WORKSPACE.md)，离线示例见 `examples/task-workspace`。
- **`tools.InvokeUngoverned`、`tools.UngovernedPolicy` 与 `builder.LoopConfig.AllowTaintedUngovernedCalls`**：不经 `Dispatcher` 的工具在调用时也做授权作用域复查和污点检查，设计见 [BARE_TOOL_CALL_GUARD.md](docs/design/BARE_TOOL_CALL_GUARD.md)。

### 行为变更（稳定包 `builder`，签名不变，升级前须核对）

以下变化只影响直接放进 `Spec.Tools`、没有注册到 `Dispatcher` 的裸工具：

- 调用前按 `AuthorityScope` 复查一次，含过期。工具交给模型之后作用域过期或收窄的，调用返回 `KindPermissionDenied`。
- 声明 `UntrustedOutput` 或结果带 `trust=untrusted` 标签的裸工具，成功结果会留下污点，并打上与 `Dispatcher` 相同的 `trust`、`tool` 标签（返回副本，不改工具原始结果）。此后 `Dispatcher` 里的高风险工具会进入审批。失败结果不留污点。
- 有污点后，不是只读的裸工具默认被拒绝，包括直接交给 Agent 的 `HandoffTools` 和作为工具嵌套的子 Agent。需要放行的宿主设置 `Loop.AllowTaintedUngovernedCalls`，污点照常记录。
- 声明 `Remote` 的裸工具按不可信、非只读处理，自报的 `ReadOnly` 不被采信。
- 裸工具的工具预算改在上述检查通过之后扣，被拒的调用不再消耗额度。
- builder 沿 `Unwrap` 链识别 `Dispatcher` 工具。宿主自写的工具包装须实现 `Unwrap() interfaces.Tool`（`middleware.Wrap` 已实现），否则里面的 `Dispatcher` 工具会按裸工具处理：多扣一次预算，有污点后被直接拒绝而不是进入审批。
- 并行执行同一批工具调用时，前一个不可信结果留下的污点会让同批后执行的非只读裸工具被拒，结果取决于执行顺序。需要稳定结果的宿主应把这类工具注册到 `Dispatcher`。

## [0.75.0] - 2026-12-14

### 审查报告遗留项收尾

- **OpenAI 兼容流式结束原因归一化**：`OpenAIProvider`（DeepSeek、MiniMax 复用同一流式路径）把兼容服务的非标准取值归一到 OpenAI 取值：`end_turn`/`stop_sequence`/`eos` → `stop`，`max_tokens` → `length`，`tool_use` → `tool_calls`，大小写与首尾空白差异一并消除；表外取值原样透传。
- **内联图片 data URI 上限**：由字节内容编码出的 data URI 超过 28 MiB 时返回 `KindInvalidInput`，不再把超大请求发给服务端；未声明受支持 MIME 列表、URL 原样转发的 OpenAI 兼容服务不受此限。
- **`tools.Pipeline.Approver` 契约**：审批等待信息会持久化并展示给审批人，可以携带待审的工具参数，但不得携带密钥。
- **`core/session.FileStore.Delete` 回收锁文件**：删除会话时在持锁状态下一并删除会话的 `.lock`（Windows 除外；`Lock(id, name)` 的具名锁文件不回收）；所有加锁方在拿到锁后复核文件身份，不一致则换新文件重试。
- **`core/durable/leasestore.Store.Close` 超时上报**：关闭超时且仍有持有者未解锁时，经 `Config.OnError` 以 `op = "close"` 上报一次。
- **`memory` 移除未使用的幂等键机制**：head 不再记录 `ops`；记忆写工具单次尝试且不自动重试，提交结果未知时交由宿主核对。

### 框架对齐、性能与测试基础设施加固（Batch 3）

- **内置只读工具补全元数据**：`builder/contextpolicy.Offload`（`read_context_result`）补齐 `ReadOnly: true` 与 `UntrustedOutput: true`；`tools/skill`（`load_skill`）与 `tools/compute`（`calculator`）补齐 `ReadOnly: true`，避免污点模式下误拦截。
- **`tools.FunctionTool` 与 `tools.StopError` 修复**：`WithArgsSchemaFromStruct` 递归生成数组 `items` 与嵌套结构体 `properties` 并修复 `json:",omitempty"` 空键名；`NewTypedFunctionTool` 参数解包失败返回 `*tools.ArgumentError`（`KindInvalidInput`）；`*tools.StopError` 实现 `ErrorKind() = KindRejected` 与 `Retryable() = false`。
- **`builder` 循环钩子**：`RequestErrorHook` 替换 `Messages` 或切换降级 `Client` 时重新执行 `RequestHooks`。
- **多 Provider 对齐与流式热路径优化**：`OpenAIProvider` 流式请求补齐 `WithTopP` 配置回退，工具调用参数拼接改用 `strings.Builder` 消除 $O(N^2)$ 分配；`GeminiProvider` 保留 `part.Thought` 到 `ReasoningContent` 并改用 `strings.Builder` 累积正文；`llm.StreamWriter.Close` 幂等且并发安全，`StreamReader.ReadAll` 在仅发 `Delta` 时正确累加内容；`AnthropicProvider` 与 `MiniMaxProvider` 挂载 `testing/llmtest` 契约套件。
- **内存边界、测试替身与时钟守卫**：`core/session.FileStore` 读位置缓存增加 4096 条有界上限；修复 `testing/mocks` 中 `MockStore.Get`、`MockStreamingLLMClient` 与 `MockTool.Invoke` 的并发竞争与死锁风险；`scripts/apicheck` 时钟守卫覆盖扩展至稳定包 `execution` 与 `mcp`。

### 安全、持久化与并发加固（Batch 1）

- **`tools.Dispatcher` 与 `tools.AuthorizeExposure` 内核级强制执行 `interfaces.AuthorityScope`**：无论是否配置外部 `DispatchConfig.Authorization`，均强制校验 `ExpiresAtUnix`（按 `execscope.Now(ctx)`）、`AllowsTool` 与 `AllowsDanger`，消除多租户与多 Agent 隔离链的 Fail-Open 绕过。
- **`tools/policy.Policy.Decide` 禁止将 `Deny` 降级为 `Ask`**：命中 `Deny` 规则限制前缀的命令即使含 shell 元字符或引号（如 `git push && true`、`git push "origin" main`），仍保持 `Deny`。
- **`tools.Dispatcher` / `tools.InputValidator` 沿 `Unwrap()` 链解包**：经 `tools/middleware.Wrap` 包装的工具不再静默丢失 `DurablePolicyProvider`、`DurableCallPolicyProvider`、`ReconcilableTool` 与 `ValidatableTool`。
- **`builder.ConfigurableAgent` 预算扣减防伪造**：通过内部不可伪造标记识别 `Dispatcher` 包装工具（兼容 `Unwrap()`），不再信任工具自报的 `ToolMetadata.DurableCalls` 跳过 `ReserveTool`。
- **`core/durable.Do`、`core/durable/leasestore` 与 `management/adapters`**：`Reconcile` / `MigrateIntent` 落盘前克隆副本并使用 `WithoutCancel` 保护；`leasestore.Close` 新增 `closing` 通道立即唤醒轮询 `acquire()` 并等待并发 `Close` 完成；`management/adapters` 的 `graph.Inspect` 将节点中断快照报告为 `"interrupted"` 以进入 `Attention` 核对。
- **后台协程 panic 恢复与 `harness/env.LocalExecutor` 隔离**：`builder.Handle.run` 与 `memory.Memory.flushAccess` 补齐宿主存储 panic 恢复；`LocalExecutor` 默认仅继承最小环境变量白名单（`PATH`/`LANG`/`LC_ALL`/`TZ`/`TMPDIR`），额外变量通过 `LocalExecutor.Env` 显式声明。依赖其他宿主变量的命令需要显式透传，例如 `git commit` 要 `HOME`（全局配置）或 `GIT_AUTHOR_*`/`GIT_COMMITTER_*`。

### 破坏性变更（Batch 2：v1.0.0 稳定包 API 冻结前清零）

- **`tools/toolargs` 隐藏 pre-v1.0 第三方类型 `*jsonschema.Resolved`**：移除 `toolargs.Validate(r *jsonschema.Resolved, args map[string]any)`，改为不透明类型 `toolargs.Schema`（`toolargs.Compile(raw)`、`(*Schema).Type()`、`(*Schema).Validate(args)`）；`scripts/exposurecheck` 同步扩展为拦截稳定包导出签名中的外部 `v0.x` 第三方依赖。
- **解除稳定包 `builder` 对实验包 `*memory.Memory` 的硬绑定**：`interfaces` 新增窄契约 `interfaces.LongTermMemory`（含 `MemoryTurnJob`、`MemoryNamespaceVersion`），`builder.ContextConfig.LongTermMemory` 类型由 `*memory.Memory` 改为 `interfaces.LongTermMemory`；`*memory.Memory` 直接实现该接口（现有传 `*memory.Memory` 的调用方无需改动），`scripts/api-exposure.txt` 移除 `memory.Memory` 冻结项。
- **`interfaces.ByteCache` 未命中哨兵迁入稳定包**：`interfaces` 新增 `interfaces.ErrCacheMiss`，`cache.ErrCacheMiss` 包装该哨兵，`builder/model_cache.go` 改用 `interfaces.ErrCacheMiss` 并移除对实验包 `cache` 的依赖。
- **`builder` 清理空壳预设并修复多 `Offloads` 钩子命名**：移除仅将参数写入 `Metadata` 的 `AnalysisAgent`、`WorkflowAgent`、`MonitoringAgent`、`ResearchAgent`；`QuickAgent`、`RAGAgent`、`ChatAgent` 新增 `ctx context.Context` 首参，`RAGAgent` 的 `retriever` 收敛为强类型 `interfaces.DocumentRetriever`；配置多个 `ContextConfig.Offloads` 时按 `offload`、`offload/1`... 派生唯一钩子名。
- **`errors.Wrap` / `errors.Wrapf` 返回 `error` 消除 typed-nil 陷阱**：新增包级 `errors.MarkModelArgument(err error) error`；需要直接设置 `*errors.Error` 字段（如 `Retry`）时构造 `&errors.Error{...}`。
- **`core/session.Store` 拆分可选 `BatchAppender`**：将零生产调用的 `AppendAll` 移出 `session.Store` 拆分为可选能力接口 `session.BatchAppender`（`MemoryStore` 与 `FileStore` 仍实现它）。
- **`core/budget.NewDurable` / `NewDurablePool` 延迟首次存储 I/O**：构造函数不再用不可取消的 `context.Background()` 访问存储，使 `execution.NewScope` 真正兑现纯内存构造契约；账本校验与落盘在首次带 `ctx` 的预算操作时执行。

## [0.74.0] - 2026-12-13

### 新增与优化

- **`builder.ConfigurableAgent.StartWithEvents`**：在保持 `Handle`（`Steer`/`Inject`/`Redirect`/`Followup`）在线控制的同时，通过回调函数接收全部实时流式 `AgentEvent`（内置回调 panic 保护）。
- **`core/session.Recorder` 增量派生与零分配比对**：历史未变时 `Sync` 不再分配内存（历史里有含非法 UTF-8 的消息时，这些消息每次比对仍要编码），`BenchmarkSessionHistory` 的“不变同步”在 100–10000 条消息下快约 70x–110x（追加与重写同步约 2x–70x，视存储而定）；`Replayed` 降至单趟 $O(N)$。
- **跨 Provider 契约与安全/并发加固**：统一 `GeminiProvider` 响应头超时语义并挂载 `testing/llmtest` 契约套件；加固 `core/durable.Do` 落盘失败隔离、`PreStop` 急停豁免、`Pipeline`/`spill`/`Caching`/`a2a` 多租户与委托链隔离、`Spec.Tools` 预算扣减、`ShellTool` 输出缓冲锁、`Handle` 无锁 I/O、`core/middleware` 懒清理与熔断双检、`contextpolicy.Offload` 分片锁、`management` 属主围栏与锁序、`scripts/check_api_compat.sh` fail-closed。

### 破坏性变更（稳定包与实验包 v1.0.0 冻结前清理）

- **解除稳定包对 `resty/v2` 与 `utils/httpclient` 的传递暴露**：从 `llm/common` 移除 `BaseProvider.NewHTTPClient`、`HTTPClientConfig` 与 `RestyResponseToHTTPError`（由 `llm/providers` 内部按需构造 HTTP 客户端），`llm/common` 不再依赖 `resty/v2` 或 `utils/httpclient`，`scripts/api-exposure.txt` 全部 `full` 冻结项清零。
- **`builder.ModelCache.Eraser()`**：返回类型由具名 `memory.EraseFunc` 改为等价标准函数签名 `func(ctx context.Context, ns []string, scope string) error`，解除 `scripts/api-exposure.txt` 对 `memory.EraseFunc` 的 `full` 冻结（可直接赋值给 `memory.Config.OnErase`，调用方无需改动）。
- **`llm` 清理**：删除零消费的 `llm.StreamOptions` 与 `llm.DefaultStreamOptions`；`llm.StreamWriter.Write` / `WriteChunk` 新增 `ctx context.Context` 首参以避免消费者取消后发送阻塞。
- **`tools.Dispatcher` 写工具默认中断策略收紧为 Fail-Closed**：未实现 `DurablePolicyProvider` 的工具默认 `RetryInterrupted` 改为按 `ToolMetadata.ReadOnly` 决定；非只读工具崩溃恢复不再自动重跑外部副作用，需显式声明 `ReadOnly: true`、`DurablePolicyProvider` 或 `ReconcilableTool`。

### 行为变更（签名不变，升级前须核对）

- **持久授权换了存储键，旧授权不迁移**：`GrantStore` 里的会话授权由 `goagent/grants/<session>` 改存到 `goagent/grants/default/<session>`（无租户）或 `goagent/grants/tenant/<租户哈希>/<session>`。升级后旧记录不再命中，用户需要重新审批；旧记录也不会被 `RevokeGrants` 清理，需要宿主自行删除。
- **`Pipeline.Grants` / `RevokeGrants` 按 ctx 里的 `Principal` 限域**：只处理该租户、主体与委托链下的授权；ctx 不带 `Principal` 时只处理无租户授权。宿主若用 `context.Background()` 在会话结束时吊销，租户下的授权不会被清除且不报错，须改为传入带 `Principal` 的 ctx。
- **授权、审批合并、工具缓存与 spill 目录都并入委托链或主体**：子 Agent 不再复用父 Agent 的会话授权；`tools/middleware` 缓存不再跨租户、主体、委托链共享；带 `Principal` 的调用把溢出结果写到新的 `v2.` 会话目录，升级前落盘的溢出文件对这些调用不可读。`a2a/remote` 工具派生的 `contextId` 与消息 ID 同样随租户与主体变化，升级前带 `Principal` 发起的远端任务升级后按不属于当前会话拒绝。
- **`multiagent.Member.CanHandoffTo` 区分 nil 与空切片**：nil 表示不限制，非 nil 的空切片（例如配置里的 `can_handoff_to: []`）表示禁止全部交接，嵌套交接返回 `ErrHandoffDenied`。此前两者都按不限制处理。
- **`AdversarialReviewer` 的持久执行键按轮次派生**：生成器与评审者改用 `round/<n>/generator|critic` 子键。升级前跑到一半的评审在升级后恢复时，已完成的轮次会重跑。
- **`tools.Dispatcher` 默认中断策略的迁移办法**：没有声明 `ReadOnly: true` 的只读工具在崩溃恢复后返回 `durable.ErrOperationAttention`（`management` 记为 `unknown_effect`）等待人工核对，不再自动续跑；给这类工具的 `ToolMetadata` 补上 `ReadOnly: true` 即可恢复原行为。只给确实没有副作用的工具加：这个标记同时让工具免于污点审批、可被缓存，且不能再声明写回门禁。
- **`GeminiProvider` 的调用不再有整体超时**：`Timeout` 只限制等待响应头的时间；非流式调用的响应体停滞时靠 ctx 取消，流式调用由 `StreamIdleTimeout` / `StreamTimeout` 限制。`llm/common.ConfigToOptions` 开始透传此前被丢弃的 `StreamIdleTimeout`、`StreamTimeout` 与 `ResponseFormat`。
- **其余**：未设置 `TemperatureSet` 时请求里的 `Temperature` 固定为 0，不再带上配置值；`execution.ConfigureSpec` 不再覆盖已设置的 `DurableScope`；`*tools.StopError` 不再作为工具错误反馈给模型，`HandoffTools` 会向上传播它；`ShellTool.ExecuteScript` 在白名单没有 `bash` 时改用 `sh`，命令结束后总会清理整个进程组；`core.Batch` 返回前等待全部 worker 结束，调用函数忽略 ctx 时取消后不再立即返回；`GetConfig` 返回副本；`budget.NewDurable` / `NewDurablePool` 出错时返回 nil；`workflow` 的 `CompleteAll` 并行里，已返回结果的分支不再因兄弟失败触发的取消而丢弃结果；`RunnablePipe.Invoke` 在两段都成功后 ctx 才取消时返回结果，不再返回取消错误；`spill.ReadTool` 声明 `ReadOnly` 与 `UntrustedOutput`，读回的溢出内容计入污点；熔断器半开状态只放行一个探测请求，`OnAfter` 收到带 `Error` 的响应时计为一次失败。

## [0.73.0] - 2026-12-13

### `memory/memeval`：召回诊断

| 变更 | 影响 |
|---|---|
| 逐题结果新增 `selection` | 长期记忆方案的每道题带出召回块的选择明细：每个候选的类型、字符数、是否入选与未入选原因，入选的记录另带来源会话数。召回正文与此前相同 |
| `Memory` 新增 `Stores`、`Reuse`，`Runner` 新增 `RecallOnly`；`scripts/memeval` 新增 `-keep`、`-reuse` | 灌入后的存储可以保留，之后换召回参数只跑召回，不再调用对话模型。灌完的对话再次运行时不重新灌入，灌入失败或被取消的对话目录随即删除、可以直接重跑。保留目录下另存一份按文本的嵌入缓存 |
| `scripts/memeval` 新增 `-dump-context`、`-recall-k`、`-recall-runes`、`-weights` | 把每题的上下文正文另存为 JSONL；召回条数、字符预算与打分系数可以从命令行指定 |

## [0.72.3] - 2026-12-13

### `memory`：抽取与社区摘要沿用输入的语言

| 变更 | 影响 |
|---|---|
| 抽取提示词以语言规则开头，JSON 新增 `language`（模型先写出对话所用的语言） | 记忆的 `content`、`keywords` 与关系的 `predicate`、`fact` 用对话原文的语言书写。此前提示词是中文且没规定输出语言，英文对话的记忆会被整次写成中文，用英文提问时难以召回。`predicate`、`fact` 只在 `Graph` 为真时输出。`language` 只用于约束模型，不落库；已有记录不重写。合并提示词未改，实测合并后的内容跟随输入的语言。`Config.Instructions` 排在提示词之后，其中的语言要求或其他语言的记忆示例可能盖过这条规则。同一用户换语言对话时，谓词会有两种语言的说法，排他关系不会跨语言互相失效 |
| 社区摘要的 JSON 新增 `language` | `name`、`summary` 用关系原文的语言书写。实测约 7% 的摘要回复不是合法 JSON，由已有的一次修正重试处理，多一次模型调用 |

## [0.72.2] - 2026-12-13

### 破坏性变更（实验性包）：`workflow/refund` 迁出至 `goagent-examples`

- 业务示范包 `github.com/kart-io/goagent/workflow/refund`（原属实验性包）已迁出至 [`github.com/kart-io/goagent-examples/workflow/refund`](https://github.com/kart-io/goagent-examples/tree/main/workflow/refund)。迁移时直接替换导入路径即可，导出 API 无变更。
- 文档同步：在 `docs/design/GOAGENT_POSITIONING.md` 与 `docs/API_STABILITY*.md` 中明确 `harness/env`（含一次性 `DockerExecutor`）与 `goagent-harness/sandbox` 的边界，以及 `memory`/`management` 在 v1.0 周期的双轨实验定位；按 L1 → L2 → L3 渐进路径重组 `README*.md` 与 `docs/README*.md`。

## [0.72.0] - 2026-12-12

本版本对 26 个稳定包无不兼容 API 变更。

### 新增与加固

- **统一结构化日志管线与 URL 脱敏**：`core/observe` 新增日志观察者绑定支持，`execution.Scope` 自动关联日志观察者；`core/middleware`、`tools/middleware`、`builder`、`observability` 与 `utils/httpclient` 统一结构化日志输出并补齐 URL 凭据脱敏。
- **`harness/env`（实验性包）`DockerExecutor` 容器安全加固与有界输出**：默认启用 `--network none`、`--cap-drop ALL`、`--security-opt no-new-privileges`，支持 `ReadOnlyRootFS`、`Runtime` 及 `Memory`/`CPUs`/`PIDsLimit` 配额，并实现默认 4 MiB 有界输出采集与截断标记（`Result.Truncated`）。

## [0.71.0] - 2026-12-12

### 破坏性变更：`memory` 新增 observation 与带极性的证据，`Remember` 校验依赖引用

新增记录类型 `KindObservation`（由多条记录巩固出的结论）与 `Record.Evidence`（`[]Evidence`，每条是一个 `RecordRef` 加极性 `Supports` 或 `Contradicts`）。本版本只有数据模型与级联，observation 由宿主经 `Remember` 写入；Worker 的抽取不产出它，记忆工具不能写它。设计见 [docs/design/MEMORY_G3_TIME_EVIDENCE.md](docs/design/MEMORY_G3_TIME_EVIDENCE.md) 第 6 节。

| 变更 | 影响 |
|---|---|
| 新增 `KindObservation` | 按 `Kind` 分支的调用方需处理新值；没有默认 TTL；没有写事件时间时按从 `ValidFrom` 起持续至今回落 |
| `Remember` 校验证据 | `Evidence` 只能写在 observation 上，observation 至少要有一条证据，极性须为 `supports` 或 `contradicts`，否则返回 `KindInvalidInput` |
| `Remember` 校验依赖引用 | `MergedFrom`、`ReflectedFrom`、`Evidence` 的每个引用都要指向本命名空间内的记录，实例号与正文版本一致，且记录未被擦除，否则返回 `KindInvalidInput`。已失效但未擦除的记录可以引用。此前悬空或过期的 `MergedFrom`、`ReflectedFrom` 会被原样写入 |
| `Remember` 拷贝 `MergedFrom`、`ReflectedFrom`、`Evidence` | 调用方在 `Remember` 返回后修改自己的切片，不再影响已写入的记录 |
| 证据被擦除时 observation 一并擦除 | 证据被 `Forget`，或因自己的依据被遗忘而级联擦除时，observation 清空正文并以 `underived` 失效，向量删除。不分极性 |
| 证据被回退时 observation 失效 | 证据因 `Rewound` 失效时，有效的 observation 以 `underived` 失效，保留正文 |

证据被 `Update` 改了正文、因 TTL 或容量淘汰过期、或被新记录取代时，observation 保持有效，引用仍指向写入时的版本。

**升级后不得回滚到旧版本。** 状态编码不升版本号，旧程序可以读到新数据，但它的级联不认 `Evidence`：在旧程序下遗忘一条证据，依赖它的 observation 正文会残留；旧程序也不认 `KindObservation`，涉及该记录的 `Update`、`Prune` 会报错。需要回滚时，先从升级前的备份恢复状态。

## [0.70.0] - 2026-12-12

### `memory`：Worker 自动抽取事件时间

| 变更 | 影响 |
|---|---|
| 抽取 JSON 的每条记忆新增 `occurred_from`、`occurred_to` | Worker 把它们解析为 `Occurred`（格式 `2006-01-02` 或 `2006-01-02 15:04`，按对话时间的时区）；格式或类型不对（`null` 视作未填）的只丢事件时间，记录照常写入；fact、skill 的结束时间只在与开始同一天时保留。`Config.Instructions` 里给了记忆示例的，可同步补上这两个字段 |
| 整理的合并更新继承事件时间 | 候选没有给事件时间时，新记录照抄被合并记录写明的 `Occurred`；被合并记录没有写明时不继承，新记录按自己的 `ValidFrom` 回落。合并进本任务的计划记录时，若计划记录已是持续状态（无终点），候选给出的单日闭区间不会覆盖它。否定旧记录时不继承 |

## [0.69.0] - 2026-12-11

### 破坏性变更：`memory` 记录带事件时间，召回可按时间过滤

`Record` 新增 `Occurred`（`Interval`，内容所述事情发生的时间），`Patch` 新增 `Occurred`，`Query` 新增 `Time`（`*TimeFilter`，按事件时间 `ByOccurred` 或获知时间 `ByLearned` 过滤）。设计见 [docs/design/MEMORY_G3_TIME_EVIDENCE.md](docs/design/MEMORY_G3_TIME_EVIDENCE.md)。

| 变更 | 影响 |
|---|---|
| `Remember`、`Update` 校验 `Occurred` | 只有终点没有起点、终点早于起点、或年份不在 1 到 9999 之间的写入返回 `KindInvalidInput` |
| `Remember`、`Update` 为 episode、reflection 补全终点 | 这两类记录只给起点时存为时间点（终点等于起点）；fact、skill 只给起点表示持续至今 |
| 召回行与 `memory_search` 结果展示事件时间 | 带事件时间的记录，召回行在时间后多出 ` 事件 <时间>`，工具结果多一个 `occurred` 字段；解析召回行格式的调用方需处理 |
| `memory_save`、`memory_replace` 的正文上限按带事件时间的行估算 | 工具可写入的正文上限减少一个固定长度（最长事件时间文本的长度），此前恰好卡在上限的正文会被拒绝 |
| `memory_replace` 与带 `replaces` 的写入继承事件时间 | 新记录没有写事件时间时，照抄被取代记录写明的 `Occurred`；被取代记录没有写明时不继承 |
| `Patch.Occurred` 只增 `Revision`，不增 `ContentRev` | 已被引用的记录改事件时间后，`Hydrate` 仍采用原引用，召回行按当前事件时间展示 |
| `Forget` 的擦除清空 `Occurred` | 被擦除的记录不再保留事件时间 |
| 反思记录的 `Occurred` 取依据情景事件时间的并集 | 依据的情景改了事件时间后，进行中的反思作废重做 |
| 带 `Time` 的召回，向量候选数由 `K*4` 增至 `K*16` | 向量后端的单次查询量增大；窗口外更相似的记录多于候选数时，窗口内的记录仍可能漏掉 |

没有写 `Occurred` 的记录（含升级前的全部数据）按类型回落：episode、reflection 视为发生在 `ValidFrom` 那一刻，fact、skill 视为从 `ValidFrom` 起持续至今。

状态编码不升版本号。升级后回滚到旧版本，旧程序写回状态时会丢弃全部 `Occurred`（不只是回滚期间写入的）；丢的是时间信息，不影响删除保证。

## [0.68.0] - 2026-12-11

### 破坏性变更：公共错误内核重塑、声明式 Builder Spec、确定性插件合成与类型安全持久等待

采用 Clean-Break（零兼容层）方案完成 6 个架构优化阶段及 `errors` 公共错误包重塑：

| 旧 | 新 |
|---|---|
| `errors` 上帝包（68 个 `Code*`、`*AgentError`、`zapcore`、`sentinels.go`、`llm.go`、`management.go`、47 个 `New*Error`） | 4 文件纯标准库内核（`kind.go` 12 个正交 `Kind`、`error.go` 5 个行为接口 + 极薄 `*Error`、`panic.go`、`redact.go`）；全部领域哨兵下沉到各自所属包（`core/budget`、`core/durable`、`core/session`、`cache`、`tools`、`workflow`、`memory`、`builder`、`management` 等） |
| 领域错误 `ErrorCode()` 方法 | 统一为 `ErrorKind() errors.Kind`（实现 `errors.Kinded`） |
| `builder.NewSimpleBuilder(client).With*(...).Build()` 链式 `AgentBuilder` | 纯声明式 `builder.Build(ctx, builder.Spec{...})` + Problem-Collector 全量聚合校验（`errors.Join`）；预设函数改为 `ConfigureForRAG(spec)` / `ConfigureForChatbot(spec)` / `ConfigureForAnalysis(spec)` |
| `execution.ConfigureBuilder`、`execution.NewGovernedBuilder` | `execution.ConfigureSpec`、`execution.NewGovernedSpec`；新增 `execution.FromContext`、`execution.MustFromContext` 与 `execution.Report` / `ErrorPolicy` 统一故障上报管道 |
| `plugin.Install(ctx, b, h, ...)` 原地修改可变 Builder | `plugin.Compose(ctx, host, hostSpec, opts...) (builder.Spec, error)`，严格保证 `Plugins（依赖顺序）→ Host Spec` 确定性覆盖 |
| `core/durable.AwaitInput` 无类型等待入口 | 泛型 `durable.WaitToken[T]`、`durable.Await[T]`、`durable.WithResumeValue[T]` 及 `durable.Run`（`Do` / `Call[T]`） |
| — | 实例级可控时钟 `interfaces.Clock`（注入 `core/budget`、`core/durable`、`execution.Scope`）与一等测试 Harness `testing/agenttest`、`core/session/sessiontest` |

### 破坏性变更：`builder.Spec` 配置分组，退役 `core.Callback`、`MockStreamClient`、中间件对象池与只返回固定结果的搜索引擎

| 旧 | 新 |
|---|---|
| `builder.Spec.Config`（`builder.AgentConfig`）、`builder.DefaultAgentConfig` | `Spec` 的 6 个分组：`Identity`（`IdentityConfig`：`AgentID`、`SessionID`、`DurableScope`、`TurnMigration`、`Logger`、`UsageHook`、`Verbose`）、`Loop`（`LoopConfig`）、`Model`（`ModelConfig`）、`Context`（`ContextConfig`）、`Hooks`（`HooksConfig`）、`Output`（`OutputConfig`）。迁移：`Config: builder.AgentConfig{MaxIterations: 5, Temperature: 0.3, TemperatureSet: true, SessionLog: log}` 改为 `Loop: builder.LoopConfig{MaxIterations: 5}, Model: builder.ModelConfig{Temperature: 0.3, TemperatureSet: true}, Context: builder.ContextConfig{SessionLog: log}`；各字段的零值语义不变（如 `Loop.MaxIterations`、`Loop.Timeout` 为 0 表示不限，`Loop.MaxRequestRecoveries` 为 0 表示不恢复） |
| `core.Callback`、`BaseCallback`、`CallbackManager`、`NotifyCallbacks` 及 `CostTrackingCallback`、`StdoutCallback`、`LoggingCallback`、`MetricsCallback`、`TracingCallback`；`Spec.Callbacks`；`Runnable.WithCallbacks` | 执行事件改用调用 ctx 上的 `observe.WithObserver(ctx, observer)`（只读）；模型用量改用 `Spec.Identity.UsageHook` 或 `budget.WithUsageHook`，按 `budget.UsageEvent.Model.Tokens` 自行累计 token 与成本；日志改用 `Identity.Logger`；原先在回调里返回错误拒绝结果的，最终输出改用 `Output.OutputValidators`，单次模型响应改用 `Hooks.ResponseHooks` |
| `llm.MockStreamClient`、`llm.NewMockStreamClient` | `testing/mocks.MockLLMClient` 或 `ScriptedClient` |
| `core/middleware` 的 `GetMiddlewareRequest`/`PutMiddlewareRequest`/`GetMiddlewareResponse`/`PutMiddlewareResponse` 对象池，`ImmutableMiddlewareChain`/`NewImmutableMiddlewareChain`、`FastMiddlewareChain`/`NewFastMiddlewareChain` | 直接构造请求与响应；中间件链只保留 `MiddlewareChain`；需从插件合成结果去掉某个中间件时用 `plugin.RemoveMiddleware(names...)` |
| `tools/search` 的 `NewGoogleSearchEngine`、`NewDuckDuckGoSearchEngine`（只返回固定结果的模拟实现） | 测试用 `NewMockSearchEngine()`；真实搜索由调用方实现 `search.SearchEngine`，多个引擎用 `NewAggregatedSearchEngine` / `NewAggregatedSearchEngineWithTimeout` 聚合 |

未设置 `Identity.SessionID` 且上下文没有 `tools.WithSessionID` 时，缺省会话 ID 由 `session-<纳秒时间戳>` 改为 `session-<UUID>`：此前取自执行时钟，宿主注入固定时钟（测试或回放）时多个 Agent 会拿到同一 ID，共用会话日志与会话级批准。

`plugin.Compose` 的 `ExcludeTools`、`RemoveHook`、`RemoveMiddleware` 中任何一个名字（包括空串）未命中所选插件的贡献时，返回 `KindNotFound`，一次列出全部未匹配项；此前静默忽略，拼错的名字会让宿主想禁用的工具或钩子照样生效。`RemoveHook` 须写完整名 `plugin/<插件名>/<钩子名>`；排除未被 `Only` 选中插件的贡献也会报错，迁移时删掉这类排除项。

`tools.Dispatcher` 在持久运行中遇到迟到的成功（工具已生效但调用方 ctx 已结束）时，若回执单元写回机械状态失败（如目标已被并发写为不可变单元），返回的错误同时包含取消原因与写回错误（`KindConflict` 等）；此前写回错误被丢弃，调用方只看到 `context canceled`。

`llm`：Anthropic 与原生 Gemini Provider 支持 `Message.Images`。Anthropic 接受 http(s) 地址与 base64 `data:` URI，Gemini 另接受 `gs://`；只有 `user` 消息可带图片。出站前按各家文档校验图片类型（Anthropic：jpeg、png、gif、webp；Gemini：png、jpeg、webp、heic、heif；Gemini 地址的类型取自 `ImagePart.MIME`，为空时按扩展名推断，含 .heic、.heif），并解码校验 base64 内容，不合规的部件返回 `KindInvalidInput`，不发出请求。单次请求的图片数量由 `builder.ImagePolicy.MaxImagesPerRequest` 限制，图片大小由宿主的 `ImageResolver` 控制。Gemini 不接受 gif：宿主的 `ImageResolver` 若返回 gif，须先转成 png 或 jpeg，否则本地即拒绝。Anthropic 的 base64 内容在解码校验后按标准编码重新转发。

`llm` 的 HTTP 状态码到错误类别只保留 `llm.ProviderError.ErrorKind` 一张表，`common.MapHTTPError` 与 `providers` 包装出的外层 `*errors.Error` 都取它的类别，`Retry` 也按 `ProviderError.Retryable` 设置，`errors.IsRetryable` 与 `common.IsRetryable` 对框架产生的错误结论一致；DeepSeek 的连接层错误改走同一包装（此前固定为 `KindInternal`，`Embed` 还会再包一层 `KindInternal` 并加上 `retrieval embedding failed` 前缀，现均去掉），`common.ExecuteWithRetry` 重试耗尽时返回的错误显式标记为可重试，供外层重试循环使用。行为变化：403 由 `KindInvalidConfig` 改为 `KindPermissionDenied`，404 由 `KindInternal` 改为 `KindNotFound`，5xx 由 `KindInternal`（不可重试）改为 `KindUnavailable`（可重试），其他未列出的状态仍为 `KindInternal`。删除无调用方的 `common.WithHTTPStatus`。`MapHTTPError` 的错误文本改为 `LLM request failed (<provider>/<model>)[: <detail>]` 与 `LLM rate limit exceeded (<provider>/<model>[, retry after Ns])`；`providers` 包装的错误文本带上 `<provider>/<model>`。`Retry-After` 头不论状态码都会记录（此前只认 429 与 503）。请求超时的错误文本不再写出 `after 0s`。依赖旧类别或旧文本做判断的宿主须同步调整。

`llm`：`OpenAIProvider` 出站前按 OpenAI 文档校验图片：只接受 http(s) 地址与 png、jpeg、webp、gif 的 base64 `data:` URI，类型不在表内、base64 损坏或地址协议不支持时返回 `KindInvalidInput`，不发出请求；`data:` URI 解码校验后按标准编码重组转发（类型转小写，缺省类型取 `ImagePart.MIME`，`base64` 以外的参数去掉）。Kimi、SiliconFlow、Ollama、MiniMax 等兼容预设接受的类型依模型而定，仍原样转发。

`llm/common`：删除 `ParseRetryAfter`，Retry-After 只保留 `RetryAfterDuration` 一个解析函数。`MapHTTPError` 的 429 错误文本此前用前者，缺失或无法解析时写出虚构的 `retry after 60s`，与 `ProviderError.RetryAfter`（为 0）不一致；现在两者同源，未给出等待时长时文本不带 `retry after`，给出时按 `time.Duration` 格式书写并四舍五入到秒（如 `retry after 2m0s`），不足 1 秒写作 `retry after 1s`。文本与 `ProviderError.RetryAfter` 由同一次取时计算。

`multiagent.HandoffTools` 构造时校验 `Member.CanHandoffTo`：名单中出现本集合以外的成员名返回 `KindInvalidConfig`；此前拼错的名字要到运行时才以 `ErrHandoffDenied` 暴露。

`builder.Build` 补齐构造期校验，并与其他配置错误合并后一次返回（`KindInvalidConfig`）：`Spec.Tools`（含 `Dispatcher` 提供的工具）中的 nil 工具（含 typed-nil）、空白工具名与重名工具；负的 `Loop.ParallelToolCalls`、`Loop.EmptyAnswerRetries`、`Model.MaxTokens`；`TemperatureSet` 为 true 时超出 [0, 2] 或为 NaN 的 `Model.Temperature`；未知的 `Output.OutputFormat`；`OutputFormatCustom` 配空白的 `CustomOutputPrompt`。此前这些值被静默接受，nil 工具要到运行时才 panic。`validateLimits` 一次报出全部越界项，不再只报第一个。

`builder.Build` 遇到 `Spec.Context.SessionLog` 与 `execution.Scope.SessionLog` 冲突时，与其他配置错误合并后一次返回（`KindInvalidConfig`），不再先单独返回冲突。

`core/session`：`FileStore` 从读位置缓存续读前，先核对缓存末行仍在原处且序号一致，否则重读整个文件。此前会话被删除、再经 `Fork` 重建为同样长度后，删除方和指向同一目录的其他实例都会从旧偏移续读，追加时报序号冲突；`MemoryStore.Append` 追加 0 条事件不再创建空会话，与 `FileStore` 一致，`sessiontest.Run` 新增这两项一致性用例。

`memory`：后台维护在预算池冻结时不再每轮递增 `RequestSeq` 并重写派生与任务状态。新增 `budget.Controller.Frozen(ctx)` 只读查询父池冻结状态，维护在落盘请求序号前先查；冻结结果与上次相同时不再写回。

文档同步：README、`docs/api`、`docs/guides`、包 README 与示例注释中残留的 `NewSimpleBuilder`、`With*` 链式方法、`plugin.Install`、`AgentConfig`、`Spec.Callbacks` 写法改为当前 API；插件指南中 `MaxRecoveries` 的生效规则改为与代码一致（宿主 `Loop.MaxRequestRecoveries` 为正值时始终优先）。

### 破坏性变更：`multiagent` 删除文本接力层，落地结构化交接（C4）、隔离（C5）与独立对抗评审（C3）

此前 `multiagent/text.go` 通过 `"[Agent]: Output"` 字符串拼接与首行文本做路由，混杂控制平面与叙事平面；`SupervisorTools` 参数写死 `{"task": string}`，子代理缺乏权限交集收窄、临时授权回收与独立评审红旗。

| 旧 | 新 |
|---|---|
| `multiagent.TextStep`、`TextNext`、`Conversation`、`Turn`、`CloneConversation`、`MergeTurns`、`TextOption`/`WithRender`/`WithLastTurns`（已删除） | 使用类型化状态搭配 `AgentStep`，或使用结构化 `HandoffPacket`（保留完整 `state.GoalAnchor`、工件、决策、否决路径与未决问题） |
| `multiagent.SupervisorTools`（`{"task": string}`） | `multiagent.HandoffTools`（接收结构化 `HandoffPacket`，`Member` 新增 `RoleScope`、`CanHandoffTo`、`RevokeGrants`、`IsolateEnv`；调用方角色与已访问链取自嵌套调用的上下文链，工具 schema 不再接受 `from_role`、`visited`、`max_hops`，传入即返回参数错误；成员链不重复即限定深度） |
| — | `multiagent.RouteHandoff` + `RolePolicy`（白名单拒绝 `ErrHandoffDenied`，A→B→A 回环与超出 `MaxHops` 标记 `HandoffEscalated` 并返回 `ErrHandoffEscalated`）与 `HandoffPacketFromLoopExhausted` |
| — | `multiagent.IsolateMember`（权限按 `ParentScope ∩ Member.RoleScope ∩ DelegatedScope` 收缩并追加 `DelegationChain`，退出或失败时自动回收 `RevokeGrants` 与环境句柄） |
| — | `multiagent.NewAdversarialReview` / `AdversarialReviewer`（构造强校验独立性来源，非平凡产出零问题标记 `VerdictSuspicious`，每轮向 `observe` 写 `issues_per_turn`）与 `StepMeta` / `TopologyMetadata` |

### 破坏性变更：时间读取统一走注入时钟，墙钟调用须显式标注

此前部分包混用 Scope 时钟与墙钟：预算截止已按控制器时钟判定，后台维护却按墙钟判断窗口；熔断器用 Scope 时钟记录失败时间、用墙钟计算恢复。注入固定时钟时，两边结论互相矛盾。

| 旧 | 新 |
|---|---|
| `store.StoreValue.IsExpired()` 内部读 `time.Now()` | `IsExpired(now time.Time)`，由调用方传入当前时间 |
| `store.NewInMemoryLangGraphStore()`、`store.NewStoreWithCache(backend, ttl)`、`store/memory.New()` 固定使用墙钟 | 增加可变参数选项：`store.WithClock`、`memory.WithClock` 注入 `interfaces.Clock`（nil 忽略，默认系统时钟）；`NewStoreWithCache` 把选项传给内部缓存，缓存时钟须与后端一致；时钟在持锁时读取，不得回调同一存储 |
| 根预算截止只返回包裹 `context.DeadlineExceeded` 的错误 | 新增哨兵 `budget.ErrDeadlineReached`（`KindTimeout`），仍可用 `errors.Is(err, context.DeadlineExceeded)` 匹配 |

- `memory` 后台维护改为按 `budget.ErrDeadlineReached` 判断预算窗口是否已过，不再自读墙钟比较截止时间。
- `core/middleware`：`CircuitBreakerMiddleware` 的半开判断、`TimingMiddleware` 的回退耗时计算改用 `execscope.Now(ctx)`，与记录时间用同一时钟。
- `llm/providers` 中 Anthropic、Gemini、OpenAI 流式分片的 `Timestamp` 改取 `execscope.Now(ctx)`。
- `scripts/apicheck` 时钟守卫扩展到 `llm`、`store`、`memory`，并同时检查 `time.Since`、`time.Until`；确属墙钟的调用（Retry-After 日期、外部请求耗时、单次超时计时、ctx 截止剩余时长等）以 `// wallclock: <原因>` 标注。

### 破坏性变更：错误统一分类，失败工件与模型、事件出口只带公开文本

`KindOf`、`IsKind`、`IsFault`、`IsRetryable`、`PublicMessage` 改由同一个分类器得出，规则见 [docs/design/ERROR_SEMANTICS.md](docs/design/ERROR_SEMANTICS.md)。持久化的失败工件、交给模型的工具失败反馈和流式错误事件不再携带 `err.Error()` 原文。

- 分类结论改变：含取消的 `Join` 中的故障分支不再被取消掩盖，`execution.Report` 会上报它；`Join(业务错误, 普通错误)` 的 `KindOf` 由业务 Kind 变为 `internal`，影响 `tools/skill` 加载错误分类与 `workflow` 计划冲突判定；唯一原因是取消的 Kind 节点降级为 `canceled`，其自身文本不对外。
- 同一节点同时实现 `Public` 与 `Fault` 时以 `Fault` 为准：`IsFault` 为 true 的公开错误由非故障变为故障，`PublicMessage` 仍返回其 `Public` 文本。故障错误的 `PublicMessage` 不再返回可见的 `ModelVisible` 文本。`PanicError` 的 Kind 固定为 `internal`。
- `core.FailureArtifact` 新增 `Expected`、`Retryable`（零值即不可重试故障）与 `Public`（`Message` 来自 `errors.PublicMessage` 的标记，零值时解码即把 `Message` 替换为 `"internal error"`，恢复错误也只给出它），`Message` 改为公开文本，`Err()` 返回的具体类型改变：以 `errors.As(*errors.Error)` 判断恢复错误的代码改用分类函数。升级前写入的检查点没有 `expected` 字段，恢复后一律按故障处理，包括原本是取消或业务拒绝的失败；其 `message` 是升级前的 `err.Error()` 原文，恢复后不再对外。
- `workflow` 持久并行的 `Merge` 收到的失败分支错误一律由工件重建，首次运行也不再携带哨兵身份与原文；节点整体失败的错误仍保留本进程原始错误。计划复核驳回记为 `rejected`、非故障；`PlanStep.Error` 只写公开文本。
- `builder` 的 `ToolErrorFeedback` 交给模型的文本改为 `工具执行失败（<kind>[，可重试]）[：<公开文本>]`；`ToolAttempt.Code` 可能出现 `canceled`、`internal`；流式 `error` 事件的 `AgentEvent.Message` 改为 `errors.PublicMessage(err)`，原错误仍在 `AgentEvent.Error`。
- `multiagent` 交接工具交给监督模型的成员失败 `message` 为公开文本。

### 破坏性变更：会话准备只在日志不一致时转入 attention，新增 `Service.ResetSession`

`management` Worker 处理新建会话与分叉命令时，源会话正在执行任务、会话锁被占和存储读写失败不再让会话转入 `attention`：命令保持 `pending`，按 `Limits.BuildRetryDelay` 不限次重试：等待源会话或会话锁时 `ErrorKind` 为 `session_busy`，不上报；存储读写失败时为 `application_retry`，经 `Config.Report`（kind `session_apply`）上报，同一命令从别的状态转入 `application_retry` 时上报一次，其后连续的存储失败不再重复上报。日志头、分叉哈希不一致，源会话或日志不存在，日志结构无效仍转入 `attention`。此前一次暂时故障就会让会话永久停在 `attention`，没有出口。

新增 `Service.ResetSession(ctx, actor, id)`（授权动作 `session.reset`）：宿主排除原因后把 `attention` 会话改回 `preparing`，重新入队它的会话命令并记 `reset` 审计。自定义 `Authorizer` 须放行或拒绝这个新动作。

### 新增：outbox 投递次数上限与 `dead` 终态

`management.Limits.DeliveryMaxAttempts`：0（默认）保持不限次重投；设了上限时，投递尝试次数（含结果未能保存的尝试）到上限后转入终态 `dead`，经 `Config.Report`（kind `outbox_dead`）上报，不再重投，也不再阻止任务回收。`Prune` 回收任务时连同它的 `done`、`dead` 投递记录一起删除，返回的计数新增 `outbox` 键。此前已确认的投递记录永远不被回收。投递被投递器关闭打断时不计入次数，下次运行照常投递。升级前任务已被回收、只剩 `done` 记录的投递不会被清理，需要时由宿主按 `management` 存储自行删除。

### 修复：未启动的 `management.Worker` 调用 `Shutdown` 不再阻塞

`Run` 之前调用 `Shutdown` 会一直等到 ctx 结束才返回。现在立即返回 nil，之后的 `Run` 返回 `ErrManagementConflict`。

### 修复：durable `Runner` 与持久并行分支在调用方取消后仍记下已完成的结果

`durable.Runner.Run` 的步骤返回后、`workflow` 持久并行分支落定后，完成态保存改用脱离取消的 context（上限 `constants.DurableCompletionSaveTimeout`）。此前调用方恰在步骤或分支返回时取消，完成记录写不进去，恢复时会重跑已生效的副作用。分支自身已成功、只是返回时调用方已取消的，按成功记录，不再当作中止丢弃；兄弟失败或成功数已够引起的取消仍按中止处理。

### 修复：`durable.Do` 超时后供应方吞掉 ctx 错误时不再按普通失败重跑

此前只有取消会看 `ctx.Err()`：`run` 返回时 ctx 已超时、但返回的错误不含 `context.DeadlineExceeded`（如供应方只返回“连接已关闭”）时，记录被记为 `execution`，声明 `RetryFailed` 的操作在下一次调用时直接重跑，计费、发货这类已发往对端的副作用可能重复执行。现在超时与取消对称：`run` 的错误包含 ctx 错误，或 `run` 返回时 ctx 已结束，都记为 `deadline` 或 `canceled`，只有 `Reconcile` 确认未生效或声明 `RetryInterrupted` 时才重跑。`run` 返回时 ctx 恰好结束的普通失败也按中断处理。升级前已写为 `execution` 的记录不会改写，仍可被 `RetryFailed` 重跑。

### 修复：计划步骤验收探针出错、循环耗尽的可重试判断、工具参数校验错误与 DeepSeek 嵌入模型

- `workflow.PlanExecutor`：没有 durable 日志时，验收探针出错的步骤记为失败并交给 `Replanner`，不再保持待执行。此前下一次 `Run` 会重新执行该步骤，副作用重复发生。这与无日志时步骤自身取消、超时的处理方式一致。有日志时仍算中断，下一次 `Run` 回放步骤结果后重新验收。
- `builder.LoopExhaustedError` 新增 `Retryable()`，始终返回 false。此前 `Code` 为 `KindRateLimited` 时，`errors.IsRetryable` 判为可重试：把 Agent 当工具调用时，交还模型的提示写着"可重试"，失败工件的 `Retryable` 也为 true，但原样重试只会再次耗尽循环。`errors.KindOf` 仍返回 `Code`。
- `tools.InputValidator`：类型、长度、范围、格式与枚举校验失败时，错误末尾带参数名（如 `parameter type validation failed: parameter must be string: query`），不含参数值。此前除枚举外都不带参数名，模型无法判断是哪个参数出错。
- DeepSeek `Embed` 请求使用 `llm.WithEmbeddingModel` 设置的模型，未设置时为 `deepseek-embedding`。此前模型名写死，该选项对 DeepSeek 不生效。嵌入请求的错误文本改写实际请求的嵌入模型，此前写的是聊天模型。
- `management/mcpserver` 向 MCP 客户端报告的服务端版本改为编译进来的 goagent 模块版本（取不到时为 `dev`），此前固定为 `1.0.0`。

### 破坏性变更：删除 `multiagent.RolePolicy.Scope`

`RouteHandoff` 从未读取这个字段，权限收窄由 `IsolateMember` 按成员的 `RoleScope`、父级授权与交接包的 `DelegatedScope` 完成。设置过该字段的调用方删去它即可；角色的默认权限改在 `Member.RoleScope` 上声明。

### 依赖：移除未使用的 `go.uber.org/zap` 与 `go.uber.org/multierr`

代码中已没有 `go.uber.org/zap` 与 `go.uber.org/multierr` 的导入，`go.mod` 删去这两项，`go.sum` 同时删去它们以及升级后不再用到的 `x/net`、`x/crypto`、`x/sys` 旧版本条目。`evaluation/frameworkbench` 与 `examples/logging/slogx` 两个子模块同步删去这两项的间接依赖条目。

### 修复：`harness/env.DockerExecutor` 拒绝以 `-` 开头的镜像名

镜像名作为位置参数传给 `docker create`、`docker image inspect` 与 `docker pull`，以 `-` 开头时可能被当作选项解析：`docker create` 会把 `--privileged` 这类镜像名当作容器选项生效，并把命令的第一个参数当成镜像。现在 `Run` 在调用 docker 前返回错误。

### 安全：`toolchain` 升到 go1.27.5，`golang.org/x/net` 升到 v0.64.0

修复 `govulncheck` 报告的 GO-2026-7037、GO-2026-7038、GO-2026-7039、GO-2026-7049、GO-2026-7051、GO-2026-7052，涉及标准库 `net/http`（含内部 HTTP/2）、`encoding/json`、`mime/multipart` 与 `golang.org/x/net`；调用链经过 `llm/providers` 的 HTTP 客户端、`codec/json`、`management/a2a`、`store` 与评测、回放工具。`x/net` v0.64.0 要求的 `golang.org/x/crypto` v0.60.0 与 `golang.org/x/sys` v0.50.0 随之升级。独立模块 `evaluation/frameworkbench` 的 `x/sys` 与 `examples/logging/slogx` 的 `x/crypto`、`x/net`、`x/sys` 间接依赖同步升级，否则其 `-mod=readonly` 测试无法通过。`toolchain` 只约束本模块自身的构建，下游二进制须用 go1.27.5 及以上编译。

### 新增：`durable.OperationRecord.Interrupted`

- `core/durable` 新增 `(*OperationRecord).Interrupted()`，判断记录是否在结果未知时停下：pending（等待内层操作的外层除外），或以 `canceled`、`deadline`、`effect_unknown` 失败。`Do` 重入时据此决定是否先核对再重跑，`management` 原生适配器校验核对范围也改用它，此前适配器另写一份中断类别清单，两处可能不一致。

### 变更：`a2a/remote.Connect` 的 Agent Card 请求不再携带 Principal

- `Connect` 获取 Agent Card 时不再发送 `PrincipalHeader`。此前这次请求带传给 `Connect` 的 ctx 中绑定的调用方 Principal，`WithPrincipalFilter` 管不到它，宿主只能另传不带 Principal 的 ctx。Agent Card 只用于能力发现，对端尚未校验，不需要调用方身份。依赖这次请求里的 Principal 做鉴权的对端改用宿主 HTTP client 携带的凭证。用 `Connect` 返回的客户端直接发出的请求不受影响，仍带请求 ctx 中的 Principal；经 `remote.Tool` 发出的请求仍按 `WithPrincipalFilter` 发送。

### 性能：`recall_history` 只读新增事件，`read_spill` 流式分页

- `contextpolicy.RecallConfig` 新增 `CacheBytes`。`RecallTool` 在调用之间缓存各会话日志，下一次调用只读上次之后追加的事件，并重读缓存的末事件，会话被删除或重建、末事件不同时重读整份日志。`CacheBytes` 限制所有会话缓存的事件数据总量，超出时淘汰最久未用的会话，单个会话超过上限时不缓存；上限只计事件数据，实际内存占用更大；负值被拒绝。`NewRecallTool` 默认缓存上限为新增常量 `constants.RecallHistoryCacheBytes`（16 MiB），`NewRecallToolConfig` 零值不缓存，与此前行为相同。2000 条消息的 `FileStore` 会话上，追加一条后再调用的耗时由约 15.6 ms 降到约 69 µs，每次分配由约 11.6 MB 降到约 124 KB。
- `session.FileStore` 读取缓存位置的末事件及其后时，从末行起点续读，不再从文件开头重扫。
- `read_spill` 逐行读取文件，内存中只保留返回的一页与当前行不超过 `MaxBytes` 的前缀，不再整份读入，也不再受 `env.LocalFS` 整文件读取上限（默认 256 MiB）约束；返回内容与此前逐字节一致。8 MiB 文件读 50 行，每次分配由约 16.8 MB 降到约 48 KB。读一页仍扫描到文件末尾以统计 `total_lines`。FIFO、目录等非普通文件在打开前即报错，不会阻塞。

### 新增：远程客户端可过滤外发 Principal，工具限流可按调用方 key 分桶

- `mcp/remote` 与 `a2a/remote` 新增 `WithPrincipalFilter(func(interfaces.Principal) (interfaces.Principal, bool))`。过滤函数收到应用 `WithDelegationRole` 之后的 Principal 副本，返回要发给远端的 Principal；返回 false 或没有主体的 Principal 时不发送。MCP 作用于 CallTool `_meta`；A2A 作用于 `PrincipalHeader` 请求头、请求与消息元数据和请求租户。不设置时行为不变，仍完整发送。
- `mcp/remote` `InputRequiredError` 新增 `PrincipalFiltered` 字段（JSON `principal_filtered`）。过滤函数无法序列化，带过滤的工具产生的检查点从 JSON 恢复后，`Continue` 不附带 Principal，避免恢复后把过滤前的身份发出去。
- `tools/middleware` 新增 `WithRateLimitKey(key)`，按调用方 key 各用一个令牌桶，与 `WithPerToolRateLimit` 同用时按调用方与工具分桶；key 为空的调用共用一个桶。桶数达到阈值（至少 1024，每次回收后取剩余桶数的两倍）时回收令牌已补满的桶，补满的桶与新建桶等价，回收不会重置限额；回收与取桶并发时，同一调用方最多多放行一个 burst。内存随一个补满窗口（`Burst/QPS`）内出现的 key 数增长。

### 破坏性变更：删除 `httpclient.CachingConfig`，`LocalFS` 读取上限可配置

- `utils/httpclient` 删除 `CachingConfig`。该类型不被任何代码读取：客户端缓存开关用 `SetCachingEnabled`，缓存键由 `Config` 的全部字段决定。引用它的调用方直接删除。
- `harness/env` 新增 `LocalFSOption` 与 `WithReadLimit(n)`，`NewLocalFS` 改为 `NewLocalFS(root, opts...)`。`ReadFile` 与 `IfVersion` 写入读取旧内容时的单文件上限默认仍为 256 MiB，可按需调大或调小；`n` 不为正数时 `NewLocalFS` 返回错误。已有调用不受影响，只有把 `NewLocalFS` 当作函数值使用、或赋给 `func(string) (*LocalFS, error)` 类型字段的代码需要调整。

### 破坏性变更：`TelemetryConfig` 删除未实现的指标与日志字段，`stdout` 追踪导出器改为报错

- `observability` `TelemetryConfig` 删除 `MetricsEnabled`、`MetricsExporter`、`MetricsEndpoint`、`MetricsInterval`、`LogsEnabled`、`LogsExporter`、`LogsEndpoint`。这些字段此前不影响导出：MeterProvider 只挂了无人读取的 ManualReader，日志字段没有实现。配置文件须删除对应键：宽容解码时它们被忽略，按约定用 `codec/json.Strict` 解码配置文件时残留的旧键会因未知字段报错。
- `TelemetryProvider` 不再创建 MeterProvider。`GetMeter` 改为取 OTel 全局 MeterProvider 的 Meter：宿主用 `otel.SetMeterProvider` 安装自己的 MeterProvider 后，`NewAgentMetrics` 记录的指标由它导出；未安装时为 no-op。此前 `AgentMetrics` 的数据写进无人读取的 Reader，从未导出。
- `TraceExporter: "stdout"` 返回 `KindInvalidConfig` 错误。此前静默改用 noop，span 被丢弃而调用方不知情。不导出时显式写 `"noop"`。未知导出器的错误类别同样由 `KindInternal` 改为 `KindInvalidConfig`，错误信息带上导出器名称；OTLP 导出器创建失败（含底层连接错误）仍为 `KindInternal`。

### 修复：`devtools.Recorder` Writer panic 时关闭自有文件，`testing/replay` 大整数比较与批量写入失败回滚

- `devtools` `Recorder`：宿主 Writer 在写入协程中 panic 时，按 `Path` 打开的自有文件仍会关闭，`Close` 返回 panic 错误。此前关闭自有文件只在写入循环正常结束后执行，panic 时被跳过，文件句柄泄漏。
- `testing/replay` 判定分歧时按精确值比较数字。此前先解码为 float64，超过 2^53 的不同整数（如 ID）被判为一致，分歧被漏掉。`1.0` 与 `1`、`1e2` 与 `100` 仍视为一致。
- `testing/replay` 重放用 durable Store 的 `SaveAll` 先检查全部写入，任一写入失败时快照、`Report` 条目与切换为实跑的状态都不变。此前失败只回滚快照，已处理写入留下的分歧条目与切换状态残留，之后的边界被误判为实跑。`Save` 失败时同样不再记下快照。

### 破坏性变更：OTLP 追踪导出默认走 TLS，`NewTelemetryProvider` 不再设置全局 Provider，跨服务 span 注入修正

- `observability` `TelemetryConfig` 新增 `TraceInsecure`。为 false 时 OTLP gRPC 导出使用 TLS，按系统证书池校验服务端，最低 TLS 1.2；为 true 时走明文。此前固定使用明文，无法连接要求 TLS 的 collector。`DefaultTelemetryConfig()` 指向本机 `localhost:4317`，`TraceInsecure` 默认为 true；自行构造 `TelemetryConfig`，或从 JSON/YAML 加载配置，且连接明文 collector 的调用方须显式设置 `TraceInsecure: true`（配置文件写 `trace_insecure: true`）。
- `observability` `NewTelemetryProvider` 不再调用 `otel.SetTracerProvider` 与 `otel.SetMeterProvider`，与 README 写明的契约一致：全局 Provider 由宿主决定。依赖它让包级函数（`StartAgentSpan` 等）导出 span 的宿主须自行调用 `otel.SetTracerProvider(provider)`。
- `observability` `CrossServiceTracer.TraceHTTPRequest` 与 `TraceMessage` 先创建 span 再注入载体。此前先注入后建 span，下游拿到的父 span 是调用方的 span，本次请求或消息的 span 在链路中断开。span 分别标为 client、producer，并记录 `service.name` 与 `messaging.destination.name`（此前 `serviceName`、`topic` 未使用）。
- `observability` `DistributedTracer` 每次调用时读取 OTel 全局 Tracer 与 propagator。此前在构造时取值，之后由宿主安装的 propagator 不生效，注入结果为空。

### 破坏性变更：管理面输入续跑绑定等待纪元，Outbox 投递器失去槽位即停止，A2A 繁忙改为可重试错误

- `management` 输入续跑：`Command` 新增 `WaitEpoch`，`ResumeTask` 记下等待点当时的纪元，worker 认领时纪元不符判为 `conflict`。回答被接受后运行再次停在同一等待点（中断 ID 与提示相同，`WaitPoint.ID` 不变）时换新纪元。此前两条针对同一轮等待的输入命令都处于待处理时，第一条被接受、运行重入同一等待点后，第二条会被当作新一轮的回答。回答被校验拒绝时仍是同一轮，纪元不变。升级前写下、没有 `WaitEpoch` 的待处理输入命令会判为 `conflict`，须重新提交。
- `management` `OutboxDispatcher.Run`：认领投递前在同一事务内核对槽位属主，槽位经 `RecoverOutboxSlot` 交给其他投递器后返回 `ErrManagementOwner`，不再认领新投递；认领槽位改用与 Worker 相同的持久化上下文，`ctx` 在认领提交期间取消时槽位仍能释放。此前失去槽位的投递器会一直继续投递。认领后到投递完成之间失去槽位的那一条仍可能被新属主再投一次，投递语义仍是至少一次。
- `management/a2a`：`ErrManagementBusy`、`ErrManagementActorBusy`、`ErrManagementUnavailable` 映射为 `a2a.ErrServerError`（JSON-RPC `-32000`），ErrorInfo 元数据带 `retryable: "true"`。此前统一映射为 `a2a.ErrInternalError`，客户端无法区分稍后重试与服务端故障。

### 破坏性变更：httpclient 默认只重试幂等方法；LocalFS 只读普通文件；插件启动 panic 回滚；管理面游标与并发取消修复

- `utils/httpclient`：客户端只在网络错误时重试 GET、HEAD、OPTIONS、TRACE、PUT、DELETE。此前 `DefaultConfig()`/`Default()` 的 3 次重试同样作用于 POST、PATCH，连接在服务端已处理请求后断开时会重复提交。依赖 POST 自动重试的宿主须自行加重试条件。
- `utils/httpclient`：`GetOrCreateClient` 的缓存最多保留 128 个客户端，超出时淘汰最早加入的，被淘汰的客户端不关闭。此前请求头随令牌轮换变化时缓存无上限增长。`SetCachingEnabled` 与并发查找不再有数据竞争。
- `harness/env` `LocalFS.ReadFile`：只读普通文件，目录、FIFO、设备等返回 error，单个文件超过 256 MiB 返回 error；打开后再次检查文件类型，ctx 已结束时不读取。此前读取无写端的 FIFO 会永久阻塞，读取超大文件会耗尽内存。`IfVersion` 写入读取旧内容时同样受此限制。
- `plugin` `Host.Start`：插件 `Start` panic 时转为 `errors.PanicError`，逆序停止已启动的插件，Host 进入已停止状态，插件持有的 `Env` 不能再提供资源。此前 panic 直接穿透，已启动的插件不被停止，`Env` 的启动窗口一直打开。
- `utils` `MultiCloser`：`Add` 与 `Close` 可并发调用；`Close` 只执行一次，之后返回 nil；`Close` 之后 `Add` 的 Closer 会被立即关闭。此前并发调用有数据竞争，重复 `Close` 会重复关闭各资源。
- `devtools` `Recorder`：Writer 失败后未写出的事件计入 `Stats().Dropped`。此前这些事件既不算写出也不算丢弃。
- `management` 构建重试：读取历史 attempt 分页时游标改用 `FormatCursor`，统一为 UTC。此前 attempt 创建时间带非 UTC 时区时游标格式与存储约定不一致。
- `management/a2a` `CancelTask`：幂等键由任务 ID 与修订号确定，同一修订上的并发取消请求共用一次取消结果。此前每次请求生成随机键，并发取消运行中的任务时只有一个成功，其余返回冲突。

### 破坏性变更：回写门禁按载荷判重，审批合并按主体隔离，结果缓存只服务只读且有作用域的调用，API 工具收紧网段与响应头

- `tools` 回写门禁：`state.WritebackReceipt` 新增 `PayloadDigest`（载荷规范 JSON 的 SHA-256 十六进制）。同一工具同一幂等键只有载荷相同时才裁决为 `noop`；换了载荷裁决为 `blocked`，违规项为 `idempotency_key`。此前新载荷被静默丢弃，模型却收到成功结果。升级前写下、没有 `PayloadDigest` 的回执，其幂等键的任何复用都判为 `blocked`。
- `tools` 审批合并：并发相同调用的合并键加入 `Principal` 的 `TenantID` 与 `Subject`。此前同一会话中不同主体的相同调用会沿用第一个主体的审批结果。
- `tools/middleware` 结果缓存：只缓存 `interfaces.DescribeTool` 声明 `ReadOnly` 的工具；既无会话 ID 也无 `CallerID` 的调用不走缓存。这两类调用直接执行，不计入 `GetStats()` 的命中或未命中。此前写工具的成功结果也会被缓存，重复调用不再执行；无作用域的调用方会共享结果。依赖缓存的宿主须给工具声明 `ReadOnly`，并在调用时提供会话或 `CallerID`。
- `tools/middleware` 调用日志：错误文本经 `errors.RedactURLError` 去掉 URL 中的用户信息、查询与片段后再记录，返回给调用方的错误不变。
- `tools/http` API 工具：未配置 baseURL 时，非公网拦截新增拒绝 192.0.0.0/24、198.18.0.0/15、240.0.0.0/4（原有 100.64.0.0/10），对 NAT64 与 6to4 内嵌地址同样生效。结果中的 `headers` 改为白名单，只保留 Cache-Control、Content-Disposition、Content-Encoding、Content-Language、Content-Length、Content-Type、Date、ETag、Expires、Last-Modified、Link、Location、Retry-After；`Set-Cookie` 等其他响应头不再交给模型。
- `tools` 输入校验器（`ValidateAndInvoke` 等）：字符串的 `minLength`/`maxLength` 按字符（Unicode 码点）计数，此前按字节计数，中文等多字节文本会被误判超长。
- 文档：`tools/policy` README 醒目说明放行规则放行全部参数（如 `go test -exec`），以及命令参数名与 `CommandArg` 不符时带 `Command` 的规则不会生效。

### 修复：`core/middleware` 日志中间件不再记录输入、输出与元数据的值

- `LoggingMiddleware` 原先用 `%v` 把 `Input`、`Metadata`、`Output` 原样写进日志，用户数据与凭据会随之落盘。现在请求行只写输入的类型与长度（字符串、切片、数组、map 与 chan 写长度，如 `string(len=22)`、`map[string]string(len=1)`，其余类型只写类型）和排序后的元数据键，响应行只写输出的类型与长度和耗时。
- 错误行经 `errors.RedactURLError` 去掉 URL 中的用户信息、查询与片段，其余错误文本仍原样记录；`OnError` 仍原样返回原错误。元数据键照常记录，不应携带敏感信息。
- 依赖旧日志内容排查问题的宿主，需要在自己的中间件里按需记录脱敏后的字段。

### 破坏性变更：退款服务回执由宿主签发，修订归档可回收临时文件，持久诊断按阻塞原因给出动作

- `refund.Service` 新增必填字段 `Issuer ReceiptIssuer`，回执由宿主在 Store 事务内签发，本包不再生成 `demo-refund-` 前缀的哈希回执。未设置 `Issuer` 时 `Service` 的所有方法返回 `KindInvalidConfig`。`Issuer` 返回错误或空回执时事务回滚，已有已提交回执的请求不再调用它。事务回滚会丢弃回执，`Issuer` 不能执行远程扣款等不可回滚的效果。升级时须给 `Service` 注入 `Issuer`。
- `revision.FileArchive` 新增 `PruneTemp(ctx, olderThan)`：删除崩溃遗留、修改时间早于 `olderThan` 的 `.revision-*.tmp` 发布临时文件，不触碰已发布对象；负数时长返回 `fs.ErrInvalid`。多进程共用归档时，写入超过该时长仍未完成的 `Put` 会失败而不发布，`olderThan` 须大于最长一次写入。对象已发布后删除临时文件失败不再报错，遗留文件交给 `PruneTemp`。
- `Runner.Diagnose` 与 `DurableGraph.Diagnose` 的 `blocked` 报告按障碍给出动作：`invalid_checkpoint` 改为 `restore_valid_checkpoint`，版本或计划不符仍为 `restore_matching_plan_or_migrate_checkpoint`，同时存在时两项都给出。此前结构损坏的检查点也提示去恢复匹配的计划。
- `DiagnoseOperations` 原样报告 `effect_unknown` 失败类别，此前显示为 `unknown`。
- 文档：并行节点的 `Completion` 不进入计划摘要，修改它不阻止恢复；恢复时按新策略判定已保存的分支结果，没有保存结果的分支（例如此前被取消的）会重跑，其外部效果须幂等。新增测试覆盖恢复前修改 `Completion` 的情形。执行治理指南的诊断状态表补上 `migratable`。
- 测试：`internal/processgroup` 补充 unix 用例，覆盖取消时杀掉整个进程组（含孙进程）以及未启动、已退出时 `Kill` 返回 `os.ErrProcessDone`。

### 破坏性变更：缓存键改用长度前缀，存储删除幂等、过期记录读时回收，`StoreWithCache` 不再关闭后端并支持条目上限

- `cache.CacheKeyGenerator.GenerateKey` 改为返回 `(string, error)`。参数无法序列化时返回 `KindInvalidInput`，不再静默生成只含 prompt 的键，避免参数不同的请求共用一个缓存条目。
- `GenerateKey` 与 `GenerateKeySimple` 对每个片段按 `长度:内容` 拼接后再哈希，`("a:b","c")` 与 `("a","b:c")` 不再得到同一个键。键值因此全部变化，升级后已有缓存条目不再命中。
- 文档：`SimpleCache` 默认不限条目数；`WithMaxEntries` 超出上限时按 `sync.Map` 遍历顺序淘汰，不是 LRU。
- `InMemoryLangGraphStore.Delete` 删除不存在或已过期的键返回 nil，不再返回 NotFound；只有删除有效记录才发 Watch 事件。`Store.Delete` 接口文档同步说明。
- `InMemoryLangGraphStore` 的 Get、List、ListWithPrefix、Search 读到业务 TTL 已过期的记录时就地删除，过期记录不再一直占用内存。回收前记录若已被重写则保留新值，回收不发 Watch 事件。过期记录按不存在处理：再次写入时版本从 1 开始，Update 回调拿到空记录，此前过期未回收的记录会延续旧版本号并把旧值交给回调。命名空间最后一个键被删除或回收后，空命名空间一并删除，按会话生成的命名空间不再只增不减。List 与 ListWithPrefix 按键排序返回。
- `StoreWithCache.Close` 只关闭包装器缓存，不再关闭后端；后端由宿主关闭。宿主原先依赖它连带关闭后端的，需要自行关闭。关闭后包装器的所有方法返回 `KindUnavailable`。
- 新增 `store.WithMaxEntries(n)`：`NewStoreWithCache` 的本地缓存超过 n 条时淘汰最早发布的条目，重新发布会移到队尾。`InMemoryLangGraphStore` 忽略该选项。缓存条目过期后的读取未命中会释放它占用的淘汰位置。
- `memory.Store.Namespaces()` 改为返回解码后的 `[][]string`，按逐段比较排序，根空间为 nil，结果是独立副本。原先返回长度前缀编码后的字符串。`memory.Store` 的 List 与 Search 结果按键排序。
- `decorator.NewWithMetadata` 的后端为 nil 或不实现 `store.MetadataWriter` 时，此后所有操作都返回 `KindInvalidConfig`。此前 Get 等读操作会因 nil 后端 panic，不支持的后端要到首次写入才报错。

### 修复：删除会话后读取位置缓存残留，持久 FileStore 崩溃留下的临时快照无人回收

- `session.FileStore.Delete` 删除会话文件后没有清掉该会话的读取位置缓存，删除过的会话越多，缓存越大。现在删除成功即移除缓存项。会话锁文件仍然保留，删掉它会和正在等锁的写者竞争。
- `durable.FileStore` 写快照时进程崩溃，会在根目录或作用域目录留下 `.checkpoint-*` 临时文件，此前从不回收。现在 `PruneRemoved(ctx, olderThan)` 回收墓碑的同时，删除修改时间早于 `olderThan` 的这类文件；写入超过这个时长仍未完成的，提交会失败而不是写入残缺快照。按 ID 的锁文件同样保留。
- 文档：`leasestore.Store.Lock` 返回的解锁函数释放租约失败时，经 `OnError` 报告并返回 nil，该 ID 在 `LeaseTTL` 到期前连本进程也拿不到锁；`Close` 超时返回后，等待持有者的 goroutine 会一直运行到它们全部解锁。
- 文档：`session.DurableStore` 的日志不压缩，每次持久操作约追加两个快照（实测 100 次 `durable.Do` 写入 200 个快照事件），首次 `Load` 读入整份日志；内存中每个 ID 只保留最新快照。
- 文档：预算池写入之后运行账本写入失败，与两次写之间崩溃一样只会多算，运行的下一次写入即纠正；该运行此后不再写入时，多算保留到池键轮换。

### 修复：长期记忆召回计数回绕、搜索查询不限长、任务提交后的索引失败被吞掉

- 召回的字符对倒排索引用 `uint16` 统计每条记录的命中数，查询与某条记录共有 65536 个以上字符对时计数回绕，完全匹配的记录反而被丢掉。计数改为 `uint32`。
- `memory_search` 工具的 `query` 不限长度，超长查询会放大召回开销。现在 schema 限定 1 到 2000：工具参数校验按 UTF-8 字节计 `maxLength`，中文约 666 字。超过时返回 `KindInvalidInput`。
- 抽取任务提交之后写向量索引失败时，错误被 Worker 吞掉，记录没有向量，任务已是 done，重新登记也会被当作重复，索引得不到补齐。现在 `ProcessPending` 返回这个错误，并登记索引修补，下一轮维护执行 `Reindex(false)` 补齐。
- 文档：`Remember` 返回 `ErrMemoryCommitUnknown` 时用同一个 ID 重试，得到 `KindConflict` 说明上一次已经提交；ID 留空时每次生成新 ID，重试可能写出重复记录。README 中 `Remember` 一行原先写的"写入或覆盖、先写索引再写正文"与实现不符，已更正。
- 文档：完成记录过了 `Retention.InvalidRetention` 被 `Prune` 删除后，回放再次登记同一任务会重新调用模型抽取；轮次之后发生过遗忘的任务仍按遗忘序号丢弃，被遗忘的内容不会学回。

### 修复：A2A 客户端跟随跨源重定向时把 principal 发给第三方

`a2a/remote.Connect` 给宿主 `http.Client` 装上 principal 传输层后，Go 默认跟随重定向，重定向后的请求同样经过这一层，带上 `X-GoAgent-Principal` 头；307/308 还会把带 principal 元数据的请求体原样重发。远端 Agent 或中间人返回指向其他源的重定向，就能拿到调用方身份。现在只跟随与发现地址同源（scheme、host、port 一致，省略的端口按 http 80、https 443 计）的重定向，跨源重定向返回 `KindInvalidConfig` 错误；宿主自己设置的 `CheckRedirect` 仍对同源重定向生效，未设置时沿用 10 次上限。依赖跨源重定向访问 Agent 的部署需改为直接配置最终地址。

### 修复：结构化解析按子串匹配字段名，ReAct 多行 Action Input 被截断，JSON 提取被前置括号带偏

- `StructuredOutputParser` 的字段名须位于行首（允许缩进、`- `/`1. `/`> ` 等列表或引用前缀与 `**` 加粗），`id` 不再命中 `paid: ...`。同一行内并列多个字段（`a: 1, b: 2`）的写法不再支持。
- `ReActOutputParser` 的 `Action Input` 跨多行时按括号配平取完整 JSON，不再只取第一行后降级为 `{"input":"{"}`；配平片段不是合法 JSON 时仍取该行文本。
- `JSONOutputParser` 依次尝试各个 `{`、`[` 起点，取第一段配平且合法的顶层 JSON，解码不进目标类型（如引用标记 `[1]`）时继续尝试后面的顶层片段，不拆出片段内部的子对象；未能取出合法 JSON 的起点最多尝试 16 个，括号密集的文本不会退化为平方复杂度。没有合法片段时沿用原有的严格/宽松行为。目标类型为 `any` 或 `[]any` 时 `[1]` 本身能解码，仍会被返回。

### 新增：`memory.Memory.Close` 等待后台访问写入，内置供应方缓存身份纳入 baseURL

- `memory.Memory` 新增 `Close`：等后台访问计数写完再返回，宿主退出前调用可避免丢失最后一批访问记录；关闭后召回照常可用但不再登记访问，重复调用无害，不关闭宿主传入的存储。构建器不会替宿主调用。召回按序号范围读取会话日志的部分（R-21 后半）未改：`session.Store` 只有 `Read(after)`，按范围读取需要新增存储方法，待单独决定。
- `common.BaseProvider` 新增 `CacheIdentity`，内置供应方的模型缓存身份由 `provider + baseURL + model` 组成（末尾 `/` 不影响），同名模型指向不同网关不再共用缓存。未配置模型时身份为空，回退为不缓存。嵌入 `BaseProvider` 却路由到其他后端的类型应自行声明身份。
- 升级影响：内置供应方的缓存键会变化一次，已有缓存条目在 TTL 到期前都不会命中。

### 修复：图片 data URI 整段解码再编码，摘要失败把供应方原文写进对话且不重试，Offload 在存储 I/O 期间持锁

- OpenAI 兼容与 Anthropic 发送 base64 data URI 图片时，标准编码（无换行、填充正确）的载荷以流式校验后原样转发，不再整段解码再重新编码。此前 13 MB 的载荷要额外分配约 38–52 MB。无填充、带换行或尾部比特非零的载荷仍规范化后发送，非法载荷照旧报错。Gemini 原生接口需要字节，仍然解码。
- `contextpolicy.Compaction` 生成摘要遇到可重试错误（限流、网络抖动等，按 `errors.IsRetryable` 判断）时再试一次，不可重试错误、预算停止与 ctx 结束不重试。仍失败时退化为省略说明，说明里只写错误类别（如 `摘要生成失败（unavailable），`），不再写供应方错误原文。此前原文会持久化进会话并发给模型，可能带地址与请求 ID。已持久化的旧省略说明不改写。
- `contextpolicy.Offload.Reduce` 只在读写引用表时持锁，`ResultStore` 的 `PutIfAbsent` 与 `Get` 移到锁外。此前一次执行的慢存储读写会让共享同一 `Offload` 的其他执行的 `Reduce`、`read_context_result` 与 `Stats` 全部排队等待。同一作用域的 `Release` 仍等进行中的 `Reduce` 写完再删除，不会留下 Release 之后写入的证据。

### 修复：Anthropic 流中途失败丢失用量，兼容网关重复函数名被拼接

- Anthropic 流在 HTTP 200 之后失败（SSE error 事件、读流错误、事件累计失败）时，终止块带上已累计的 `Usage`（`message_start` 报告的输入与缓存用量，以及已收到的输出用量）。此前失败块不含用量，已消耗的输入 token 不进预算与计费；OpenAI 兼容与 Gemini 流已经这样做。
- OpenAI 兼容原生工具流合并函数名分片时，若当前名称已是声明的工具名、新分片与它相同，且拼接结果不是声明的工具名，视为网关在每个分片中重复了完整名称，不再拼接。此前这类网关会得到 `lookuplookup`，工具调用因找不到工具失败。拼接结果本身是声明的工具名时仍按分片拼接。
- 文档：`common.ExecuteWithRetry` 与 `llm.WithEmbeddingRetries` 写明最后一次失败的错误仍标为可重试，外层再按 `errors.IsRetryable` 重试时请求数是两层次数之积。行为不变：仓库内没有对 Embed 错误做外层重试的循环，且默认不重试时唯一一次失败本就可重试。

### 修复：`core.Take` 多拉取一个元素，panic 处理器设为 nil 后崩溃，工具枚举比较 panic 与数值误拒

- `core.Take` 交出第 n 个元素后立即让上游停下。此前它会再向上游拉取一个元素后丢弃，上游每产出一个元素都要调用模型或读流时，多出一次调用；`n` 为 0 或负数时也会拉取一个。现在 `n ≤ 0` 不调用上游。上游无视停止信号继续推送时，Take 不再把元素转给已经 `break` 的下游循环（此前会触发 Go 运行时 panic）。
- `core.PanicHandlerRegistry` 的 `SetHandler`、`SetMetricsCollector`、`SetLogger` 传入 nil 接口值时恢复默认实现（`DefaultPanicHandler`、`NoOpMetricsCollector`、`NoOpPanicLogger`）；带类型的 nil 指针仍按原样存入。此前存入 nil 后，下一次 `HandlePanic` 在 recover 中再次 panic。
- `tools.InputValidator` 校验 `enum` 时，参数值为数组或对象不再 panic，按内容比较，`[]string`、`map[string]int` 这类调用方构造的值也能匹配；数值按值比较，不再要求 Go 类型相同：`int`、`int32`、`int64`、`float32` 与 schema 中的 `1`、`2.5` 能匹配，顶层 `json.Number` 按原文与枚举值精确比较，`NaN`、`Inf` 不匹配任何枚举。值为 null 时仍跳过枚举检查。

### 修复：存储搜索上限、NaN 元数据、执行器工作目录越界与 OTLP 连接泄漏

- `store.LangGraphStore.Search` 的 `limit` 必须大于 0，否则返回 `KindInvalidInput`。此前内存实现在 `limit` 为 0 时仍返回一条，为负数时 panic，很大时按上限预分配内存；结果顺序还随 map 遍历变化。现在按键排序后取前 `limit` 条，同样的数据每次返回同样的结果。原先传 0 或负数的调用方需改传正数。
- `store/memory.Store` 写入值为 NaN 的元数据（float32/float64，或实部、虚部含 NaN 的复数）时不再 panic。此前记录已被替换后才在建索引时崩溃，留下不完整的索引。NaN 不等于任何值，按这类字段过滤查不到记录，与此前不可索引的值一致。
- `harness/env.LocalExecutor` 与 `DockerExecutor` 解析 `Command.Dir` 的 `..` 与符号链接，落到工作区之外时返回 `ErrOutsideWorkspace`，不再执行命令。此前 `../..` 或指向外部的符号链接可以让命令在工作区外运行。根目录为空时报错，不再退化为宿主进程的当前目录。工作区内的符号链接目录现在按真实路径进入，落在根目录内的绝对路径也被接受，容器内 `-w` 也是真实路径对应的 `/workspace` 子目录。`DockerExecutor` 挂载解析符号链接后的绝对根目录；根目录含 `:` 时直接报错（`-v` 会把它误拆），不存在时报错而不是交给 docker 新建。
- `observability.TelemetryProvider.Shutdown` 关闭 OTLP 导出器使用的 gRPC 连接。此前连接经 `WithGRPCConn` 传入，导出器不负责关闭，每建一个 provider 泄漏一个连接。导出器创建失败时连接也会关闭。

### 修复：模型错误分类先看状态码，OpenAI 兼容流中途的错误可重试，Gemini 流受空闲与总时限约束

- `llm.ClassifyError` 只在没有状态码或状态码为 400、413、422 时按错误文本判断上下文超长。此前 429 或 5xx 的文本里出现 "too many tokens" 之类片段（如 Bedrock 限流经 OpenAI 兼容网关返回 "Too many tokens, please wait before trying again."）会被判为上下文超长：不重试，装配了压缩钩子时还会丢掉历史后重发。代价是：把上下文超长报成 5xx 的网关现在按服务端错误重试，不再触发压缩；这类网关需要压缩时，可在 `builder.Config.RequestErrorHooks` 中注册自己的钩子，按 `RequestFailure.Err` 判断后返回压缩过的消息重试。
- OpenAI 兼容流已开始后经 error 帧报告的失败（不带 HTTP 状态码）按 `code`、`type` 推出状态码：`server_error` 为 500、`rate_limit_exceeded` 为 429，可重试；`insufficient_quota` 为额度耗尽；`invalid_api_key` 为 401；`context_length_exceeded`、`invalid_request_error` 为 400；`model_not_found` 为 404。此前一律不可重试，与 Anthropic 不一致。只识别字符串形式的 `code`，数字 `code` 按 `type` 查表；未登记的类型仍为内部错误。
- Gemini 流式请求此前忽略 `llm.WithStreamIdleTimeout` 与 `llm.WithStreamTimeout`，上游停住时要等到总超时或调用方取消。现在与 OpenAI 兼容、Anthropic 流一致，超限以可重试的超时结束。
- 三类流的空闲计时不再包含等待调用方读取的时间。此前调用方每片读得比 `StreamIdleTimeout` 慢时，即使上游数据早已到达，流也会被报成“没有新数据”的可重试超时并可能被重发。

### 修复：`read_spill` 的输出不再被 spill 钩子再次落盘

此前 spill 钩子对 `read_spill` 的结果同样生效，默认配置下（单行上限 2000 字符、默认读 2000 行）`read_spill` 一次输出远超 `MaxBytes`，又被落成新的 spill 文件、只返回预览，模型不主动传很小的 `limit` 就读不到内容，反复落盘浪费回合。现在钩子跳过 `read_spill`，`read_spill` 的输出连同行号不超过 `MaxBytes`：再加一行就超出时停下，并在 `note` 中给出续读的 offset；单行就超出时截断这一行并以 `…` 结尾，该行其余部分读不到；`MaxBytes` 小到放不下行号与 `…`（约 11 字节）时仍返回这一行，输出略超上限。`ReadLimitLines` 为 0 时也受这一上限约束，不再一次读到文件末尾。

同时：落盘失败的 `note` 不再带错误原文（可能含宿主绝对路径）；会话目录以 `0700`、spill 文件以 `0600` 创建（此前为 `0755` 与 `0644`，已有目录与文件的权限不变）；生成预览与 `read_spill` 分行时不再把整段内容转成字符数组或行数组。

### 修复：spill 落盘不再覆盖已有文件

此前 `tools/spill` 按 `<session>/<tool>-<call ID>.txt` 命名并以覆盖方式写入。名字映射有损（`/`、`\`、`.` 与控制字符都替换为 `_`，工具名与 call ID 之间的 `-` 有歧义，空会话与 `default` 会话同目录），供应方跨轮复用 call ID（如每轮都从 `call_0` 开始）时也会同名；后一次落盘覆盖前一次，模型拿着先前的 `spill_path` 读到的是另一次调用的结果，并发落盘同一名字时多个调用拿到同一路径。现在落盘只创建不覆盖：原名已存在时改用 `<session>/<tool>-<call ID>-<16 位十六进制随机数>.txt`，随机后缀也已存在则返回错误、按写入失败退化为只给预览。每个路径段控制在 255 字节内：`<tool>-<call ID>` 部分超过 234 字节（为后缀与 `.txt` 预留空间）时截到字符边界并接上 16 位十六进制哈希，长名字碰撞后仍能落盘（会话目录名的规则见下一节）。`<tool>-<call ID>` 在 235–251 字节之间的名字此前原样落盘，现在改为截断加哈希的形式；更长的名字此前直接落盘失败。升级前的文件保持原名、照常可读，`spill_path` 以结果中返回的值为准。`harness/env.LocalFS` 以硬链接创建文件时，链接已建立后删除临时文件失败不再返回错误。

**部署限制**：只创建不覆盖依赖 `harness/env.LocalFS` 的硬链接发布，spill 目录须位于支持硬链接的文件系统。此前覆盖写用 rename，不需要硬链接；在 FAT/exFAT、部分 FUSE 或 SMB 挂载上，升级后每次落盘都会失败、只返回预览。

### 破坏性变更：`read_spill` 只能读本会话的落盘文件

此前 `read_spill` 能读 spill 目录下的任意相对路径，只拦截跳出目录的路径。同一个 Store 服务多个会话时，一个会话的模型拿到或猜到另一个会话的 `spill_path`（文件名由会话、工具名与 call ID 组成，call ID 常可预测），或写成 `<本会话>/../<其他会话>/...`，就能读到另一个会话的完整工具结果。现在 `read_spill` 从 ctx 取会话 ID（`tools.SessionIDFrom`，与落盘时相同），只接受 `<本会话目录>/<文件名>` 这一种写法；其他会话目录下的路径、带 `..` 或多余路径段的路径、不以 `.txt` 结尾、超长或含 `\` 与 NUL 的文件名、会话目录或文件是符号链接的路径、绝对路径以及不在会话目录下的文件，都以与文件不存在相同的文本拒绝；其他读取错误不再带出宿主绝对路径。

会话目录名改为按会话 ID 区分。此前 `/`、`\`、`.` 与控制字符替换为 `_` 后同名的会话（如 `a/b` 与 `a_b`）、空会话与 `default` 会话共用目录，仍能互读；在大小写不敏感或做 Unicode 规范化的文件系统上（默认配置的 APFS、NTFS、开启 casefold 的 ext4 等），`A` 与 `a`、预组合的 `é` 与 `e` 加组合重音也落到同一目录，同样能互读（已在 ext4 casefold 上复现）。现在每个会话的目录名为 `v1.<前缀>.<哈希>`：`v1.` 是目录规则的版本段；前缀为会话 ID 的 ASCII 字母转小写、数字与 `_`、`-` 保留、其他字符替换为 `_`，只为便于排查；哈希为原 ID 哈希的 32 位十六进制。任何会话 ID（包括空 ID 与合法的小写 ID）都不再原样作目录名。目录名只含小写 ASCII，大小写折叠与规范化不改变它，不同会话 ID 只有在 128 位哈希相同时才共用目录。按其他规则判定同名的文件系统（FAT 8.3 短名、会改写文件名的 SMB 与 FUSE 挂载）不在保证范围内；Windows 上会话目录名较长时可能超出路径长度上限，写入失败、只返回预览。需要在这类环境下隔离的宿主应为每个会话使用独立的 `Store` 目录。没有会话 ID 的调用共用同一个会话，会话之间的隔离要求宿主配置 `SessionID`。

**升级影响**：所有会话的目录都换成 `v1.` 开头的新名字，升级后任何会话都读不到升级前写的 spill 文件，包括目录名恰好等于某个会话 ID 的旧文件（如 `default/`、`a_b/`）：旧目录名不含 `.`，新目录名都含 `.`，两者不会相同。spill 文件是临时结果，未做迁移；升级前在模型上下文中拿到的旧 `spill_path` 会按不存在拒绝。旧文件仍占用磁盘：`Prune` 会按修改时间删掉旧文件，但不删目录；可在升级后删除 spill 根目录下名字不以 `v1.` 开头的条目，或在没有运行中的任务时清空整个 spill 目录。

### 破坏性变更：`tools/http` 未配置 baseURL 时只允许不含凭据的默认请求头，baseURL 非法时拒绝执行

此前 `APITool` 只在配置了 baseURL 时把请求限制在该主机。未配置 baseURL 时，请求发往模型给出的任意绝对 URL，默认请求头（`WithAuth` 设置的 `Authorization`、`WithHeader` 设置的 API key 或 Cookie）随之发往任意主机；baseURL 无法解析（如 `http://a b.com`）时被静默当作未配置，同样会把凭据头发给模型指定的主机。现在未配置 baseURL 时，默认请求头只允许 `User-Agent`、`Accept`、`Accept-Language` 与 `Accept-Encoding`（名字不区分大小写）；baseURL 必须是带主机的 `http` 或 `https` 绝对 URL（`api.example.com`、`api.example.com:8080`、`/v1`、`//api.example.com`、`http://:80`、`ftp://...` 都不合法）。不满足时 `NewAPITool` 与 `Build` 照常返回工具，但每次调用都返回 `errors.KindInvalidConfig` 错误、不发出请求，与上限配置非法时的处理相同。模型在单次调用参数里传的 `headers` 不受影响。

**升级影响**：未设 baseURL 且配置了白名单以外默认头的工具、baseURL 不是合法 http(s) 绝对 URL 的工具，升级后每次调用都失败。迁移：需要凭据的工具为目标主机配置 baseURL（多个主机各建一个工具）；不需要凭据的默认头改为由调用参数 `headers` 传入，或删去。

### 修复：`tools/http` 未配置 baseURL 时，非公网拦截装不上就拒绝执行

未配置 baseURL 的 `APITool` 靠替换传输层的 `DialContext` 拒绝连接回环、私网与云元数据地址。此前传输层不是 `*http.Transport` 时静默跳过拦截；传输层设置了 `DialTLSContext` 或 `DialTLS` 时，HTTPS 连接走 TLS 拨号、不经过 `DialContext`，拦截同样失效。`httpclient` 克隆 `http.DefaultTransport` 作为传输层，宿主给 `http.DefaultTransport` 设了 TLS 拨号时，这类工具可以连到内网地址（已用回环地址复现）。现在拨号检查装不上时，工具每次调用都返回 `errors.KindInvalidConfig` 错误、不发出请求。配置了 baseURL 或调用了 `WithPrivateNetwork()` 的工具不做拨号检查，不受影响。

**升级影响**：宿主给 `http.DefaultTransport` 设了 `DialTLSContext` 或 `DialTLS` 时，未配置 baseURL 且未开放内网的 `APITool` 升级后每次调用都失败。把 `http.DefaultTransport` 整个换成其他 `RoundTripper` 的宿主不受影响：httpclient 此时改用新建的标准传输层。迁移：为工具配置 baseURL，或在确认可以访问内网时使用 `WithPrivateNetwork()`。

### 修复：management 幂等记录按 Subject 隔离

此前 `Service` 的幂等记录只按租户、操作与 Idempotency-Key 定位，同租户的两个主体用同一个键时，后到者内容相同会直接取回前者的响应（例如前者创建的 Agent 或任务），内容不同则被判为冲突、无法提交。现在记录 id 与请求哈希都纳入 `Actor.Subject`：同一主体重试仍复用原响应、换内容仍冲突；其他主体用相同的键各自执行、互不可见。升级后旧记录不再命中：升级前已提交、在保留期内用原键重试的请求会按新请求再执行一次，宜在无在途重试时升级；旧记录按 `IdempotencyRetention` 由 `Prune` 清理（`task.*` 记录在任务结束前保留），保留期为 0 的旧记录需宿主自行删除 `idempotency` 类文档。

### 破坏性变更：A2A contextId 映射到按调用方隔离的管理会话，任务操作校验提交者

此前 `management/a2a` 把 contextId 当作已有的管理会话 ID：同租户的调用方拿到另一主体的会话 ID 就能往那个会话里续写；`tasks/get`、`tasks/cancel`、`tasks/resubscribe` 与接续 send 只校验租户与 agent，拿到他人的 taskId 就能读取或取消任务。现在 contextId 是调用方自选的对话键，由 `Service.ContextSession` 映射到会话：

- 会话 ID 由租户、Subject、AgentID 与 contextId 经长度前缀编码后取 sha256 确定，形如 `a2a.` 加 64 位十六进制。不同主体用同一个 contextId 各得一个会话，互不可见。会话记录新增 `context_id` 与 `owner` 字段。
- 首次使用时以 agent 已发布的版本建会话，并发请求只建成一个会话、一条 `create_session` 命令与一条审计记录。会话删除后，同一 contextId 再次发送会建一个新的空会话；会话已标为删除、尚未删净时，同一 contextId 的新消息返回冲突。
- 未传 contextId 时，服务端按调用方与消息 ID 派生 `ctx-` 开头的值（不随机生成，同一消息重试仍落到同一会话，幂等提交才能取回原任务）。contextId 超过 256 字节（`MaxContextIDBytes`）返回 `InvalidParams`。
- `tasks/get`、`tasks/cancel`、`tasks/resubscribe` 与接续 send 经 `Service.ContextTask` 读取任务：只有调用方自己提交、位于调用方经 contextId 建立的会话、且属于当前 agent 的任务可见，其余（他人提交的任务，包括他人经管理接口提交到本会话的任务；其他租户、其他 agent、经 HTTP API 或 MCP 建立的会话；不存在的任务）一律返回 task not found，不区分是否存在。
- 响应中的 contextId 为客户端传入的原值或派生值，不再等于会话 ID。
- HTTP API 与 MCP 的会话操作同样按会话 owner 隔离，见下节「管理接口按会话 owner 授权」。`ListSessions`、`GetSession` 的输出含 `context_id` 与 `owner`。
- 新增 API：`Service.ContextSession`、`Service.ContextTask`、`MaxContextIDBytes`、`Session.ContextID`、`Session.Owner`、`protocol.StartRequest.ContextID`（与 `SessionID` 互斥，同时设置返回 `ErrManagementInvalid`），以及供存储实现自测的 `storetest.RunInsertConformance`（并发重复 Insert 恰好一个成功，其余返回 `ErrManagementConflict`）。

**升级影响**：不需要 DDL，新字段写在会话文档的 JSON 里。经 HTTP API、MCP 或升级前经 A2A 建立的会话没有 `owner`，升级后不能再经 A2A 续写，其下任务经 A2A 访问返回 not found；把旧会话 ID 当 contextId 发来会新建一个映射会话。管理服务与 worker 必须一次性全部升级、不能新旧混跑：旧版本整体编码写回 `Session` 时会丢掉 `context_id` 与 `owner`，之后这段对话按不存在拒绝。客户端侧的 contextId 派生（W-G）须在服务端升级后再发布，否则旧服务端按会话 ID 查找派生值，返回 not found。

### 破坏性变更：管理接口按会话 owner 授权

此前 `ResourceRef` 不含会话的 owner，默认 `TenantAuthorizer` 只比较租户：同租户的其他主体经 HTTP API 或 MCP 仍可读取、列出、分叉、删除他人经 A2A 建立的会话，或往其中提交任务、读取和取消其中的任务。现在：

- `ResourceRef` 新增 `Owner`：资源为会话时取会话的 `owner`；资源挂在会话下（任务、审批、命令）时取所属会话的 `owner`，读不到所属会话时按不存在处理（fail-closed）。
- `TenantAuthorizer` 在租户一致之外要求 `Owner` 为空或等于 `Actor.Subject`，否则返回 `ErrManagementNotFound`，不暴露存在性。无主会话（`CreateSession` 建立的）`Owner` 为空，行为不变。自定义 `Authorizer` 自行决定如何使用 `Owner`。
- 列表接口跳过 `Authorize` 返回 `ErrManagementNotFound` 的项与所属会话已不存在的项，因此一页可能少于 `Limit` 条，甚至为空但仍带 `NextCursor`，翻页须以 `NextCursor` 为空判断结束；`Authorize` 的其他错误仍按 `ErrManagementForbidden` 拒绝整页。
- `ForkSession` 分叉出的会话继承源会话的 `owner`（`context_id` 不继承，经 A2A 仍不可见）。
- worker 恢复任务与执行审批决定时的复核同样带上会话 `owner`。

**升级影响**：不需要 DDL。依赖同租户其他主体代为管理 A2A 会话（如运维账号分叉、删除）的宿主，须在自己的 `Authorizer` 中放行这些主体。

### 破坏性变更：`a2a/remote.Tool` 不再接受模型给的 message_id 与 context_id，任务操作限于本会话

此前工具 schema 含 `message_id` 与 `context_id`，模型可以复用或伪造消息 ID、把消息发进任意对话；`get`、`cancel` 与带 `task_id` 的 `send` 直接按模型给的 taskId 调用远端，模型能查询、取消或接续同一主体下的任何任务。现在：

- schema 只剩 `action`、`task_id`、`input`；传 `message_id` 或 `context_id` 按未知参数拒绝。
- 消息 ID 为 `goagent-msg-` 加工具名、会话 ID（`tools.SessionIDFrom`）、`ToolInput.ExecutionKey` 与 `ToolInput.CallID` 经长度前缀编码后的 sha256：同一调用重试复用原 ID，换会话不碰撞。只用 CallID 不够：供应方可能每轮都从 `call_0` 开始，同一会话后一轮的发送会被远端当作前一轮的重试，返回旧任务。`Dispatcher` 在持久运行中为每次调用派生执行键，Builder 只在绑定日志时给 CallID 加轮次；没有日志、缺执行键或 CallID 时每次调用随机生成，这类发送被宿主重试时会重复发出。持久发送（`WithDurableInput`）缺 CallID 或执行键时拒绝；发送意图记录消息 ID 与 contextId，恢复时会话 ID 必须与暂停前相同，否则返回 `KindConflict`。Builder 默认每次构建生成新会话 ID，持久使用须设置稳定的 `Identity.SessionID` 或经 `tools.WithSessionID` 提供。接续输入的消息 ID 仍为 `<首条消息 ID>/input/<n>`。
- contextId 为 `goagent-ctx-` 加工具名与会话 ID 的 sha256：同一会话的发送落在同一远端对话，远端看不到本地会话 ID 原文。
- `get`、`cancel` 与带 `task_id` 的 `send` 先 `GetTask`，任务的 contextId 不等于本会话派生值时返回 `KindNotFound`，不发出取消或消息。
- 上下文没有会话 ID 时所有操作返回 `KindInvalidConfig`。Builder 默认为每个 Agent 生成会话 ID；直接经 `Dispatcher` 或 `Invoke` 调用的宿主须用 `tools.WithSessionID` 或执行 Scope 提供。

**升级影响**：goagent 自家的 `management/a2a` 服务端须先升级到上一节的 contextId 映射，否则旧服务端按会话 ID 查找派生 contextId，返回 not found。远端若不保留客户端传入的 contextId、改用自己分配的值，`get`、`cancel` 与接续 `send` 会一律按不存在拒绝。升级前在模型上下文中拿到的 taskId 属于旧 contextId，升级后无法再经本工具访问。升级前须让在 A2A 输入上暂停的持久运行全部结束：恢复时日志里的发送意图仍是模型给的 `message_id`、`context_id`，与派生值对不上；旧参数含 `message_id`，也会被严格解码拒绝。

### 修复：组合 Runnable、中间件与 Builder 不再把内层错误改判为 `internal`

此前 `Pipe`、`Sequence`（含 Stream 路径）、`core/middleware` 的认证、校验、输入与输出转换中间件，以及 `builder.Build` 的初始化、检索上下文失败，都用 `errors.Wrap(err, KindInternal, ...)` 包装内层错误。外层已分类节点决定结果，限流、权限、不可用、超时等错误因此一律成了不可重试的系统故障，对外文案变成 `internal error`。现在这些位置改用 `%w` 包装，`KindOf`、`IsRetryable`、`IsFault` 与 `PublicMessage` 取内层错误的分类；内层本就是未分类错误或 panic 时仍为 `internal`。按 `KindInternal` 判断、或把这些路径的错误断言为 `*errors.Error` 的调用方需改为判断具体 Kind。内层非故障错误的 `Message` 现在会作为公开文案透出，回调不应把敏感内容写进其中。

### 修复：中间件的拒绝按原因分类

此前认证失败、限流与熔断打开都返回 `KindInternal`，限流与熔断因此不可重试，认证失败被当成系统故障。现在 `core/middleware` 的 `AuthenticationMiddleware` 认证未通过返回 `KindPermissionDenied`，`RateLimiterMiddleware` 超限返回 `KindRateLimited`，`CircuitBreakerMiddleware` 打开时直接返回 `ErrCircuitOpen`（`KindUnavailable`）；`tools/middleware` 的 `RateLimitMiddleware` 拒绝时返回单层 `KindRateLimited` 错误（消息为 `rate limit exceeded for tool: <name>`，不再外包一层 `rate limit exceeded`），配置 `WithWaitTimeout` 时若等待期间调用方 context 结束，返回该 context 的错误且不计入拒绝数。限流与熔断错误现在可重试。`PublicMessage` 对认证失败与限流返回其消息文本（如 `authentication failed: unauthorized`），此前均为 `internal error`；熔断打开仍为系统故障，返回 `internal error`。按 `errors.IsKind(err, errors.KindInternal)` 判断这些拒绝的调用方需改为对应 Kind。

### 修复：Anthropic 流中途的 error 事件按错误类型分类

HTTP 200 之后经 SSE `error` 事件报告的错误，SDK 给出的状态码仍是 200，`ProviderError` 因此判为不可重试的内部错误，`overloaded_error` 等临时故障不会触发重试。现在 Anthropic 文档列出的错误类型都取同类错误在非流式响应中的状态码：`invalid_request_error` 400、`authentication_error` 401、`billing_error` 402、`permission_error` 403、`not_found_error` 404、`request_too_large` 413、`rate_limit_error` 429、`api_error` 500、`timeout_error` 504、`overloaded_error` 529。其中 429 与 5xx 归为限流与不可用并可重试；4xx 类此前一律判为内部错误，现在与同状态码的 HTTP 错误一致，分别归为输入无效、配置错误、权限拒绝、未找到（`request_too_large` 的 `ClassifyError` 原因为 `context_length`），均不重试。未登记的类型仍按内部错误处理。已有输出后 Builder 的 `RetryTransient` 仍不重试，不会重复输出；宿主开启 `ReplayablePartialOutput` 时按其约定重试。真实 HTTP 错误响应（状态码 ≥ 400）保留原状态码。

### 修复：已向调用方输出片段后，上下文超长不再压缩重试

配置 `Compaction` 时，Builder 的 `compaction/recover` 钩子在请求报上下文超长（`ShouldCompress`）后压缩消息并重试，但不检查失败的请求是否已经向调用方输出过片段：流中途报错时，已输出的文本无法撤回，重试又输出一遍，调用方收到重复内容。现在与 `RetryTransient` 一致，已输出片段时不压缩重试、直接返回原错误；宿主开启 `ReplayablePartialOutput` 时照常重试。

### 修复：模型按内容策略拒答归为业务拒绝

此前 Anthropic 的 `stop_reason=refusal`、Gemini 的提示词拦截（`PromptFeedback.BlockReason`）与策略类结束原因、Builder 工具回合收到的 `content_filter` 结束，以及记忆模型回复的 `content_filter` 结束，都返回 `KindInternal`，被当成系统故障，对外文案为 `internal error`；记忆路径还提示调大 MaxTokens。现在这些情况返回 `KindRejected`：非故障、不可重试，`PublicMessage` 返回错误消息，内容是拦截类别或结束原因，例如 `anthropic: request refused (category="cyber")`、`gemini: prompt blocked (SAFETY)`、`gemini: response blocked (finish="RECITATION")`、`模型输出被内容策略拦截：content_filter`。

- Gemini 按拒答处理的结束原因：SAFETY、RECITATION、BLOCKLIST、PROHIBITED_CONTENT、SPII、IMAGE_SAFETY、IMAGE_PROHIBITED_CONTENT、IMAGE_RECITATION、ESCALATION、MODEL_ARMOR、LANGUAGE（不支持的语言）。提示词拦截不论原因都按拒答处理。其余非 STOP 原因的消息由 `incomplete or blocked response` 改为 `incomplete response`。
- 仍为 `KindInternal`：输出被截断（Anthropic `max_tokens`、Gemini `MAX_TOKENS`、`length`）、输出格式缺陷、原因不明（Gemini OTHER、IMAGE_OTHER），以及 Gemini `PUP_LIMITED_DISABLED`（账号因违规被限制，需要运维处理）。
- RECITATION 重试时有时能通过，框架不自动重试，需要时由宿主重试。
- 拒答不再是故障，`execution` 的错误上报（`Errors.Report`）不再收到它们，`core.Failure` 记为 `Expected`。需要统计拒答的宿主对返回的错误用 `errors.KindOf` 判断 `KindRejected` 后自行计数；`observe` 事件的 `ErrorKind` 只区分 panic、取消、超时、等待等粗类，不含此 Kind。
- OpenAI 兼容与 DeepSeek 提供方仍把 `content_filter` 作为 `FinishReason` 正常返回，不转成错误；Builder 与记忆路径在读取回合时判定。直接调用提供方 `Complete`/`CompleteStream` 的宿主须自行检查 `FinishReason`。

按 `KindInternal` 判断或统计这些拒答的调用方，需改为判断 `KindRejected`。

### 变更：记忆任务遇到业务拒绝不再重试

此前记忆抽取任务的任何失败（预算窗口耗尽、预算池冻结、过期丢弃除外）都计一次尝试，达到 `JobAttempts` 才标记 failed。模型按内容策略拒答时，同一段对话每次重试都会再被拒，白白多调用 `JobAttempts-1` 次模型。现在任务处理结果的 `errors.KindOf` 为 `KindRejected` 时，计一次尝试后直接标记 failed，错误记在 `Job.Error`。

- 其余失败照旧按 `JobAttempts` 重试，包括冲突（`KindConflict`）、未分类的普通错误、非 JSON 回复与可重试错误。
- `errors.Join` 中同时有拒绝和系统故障时，`KindOf` 取故障，仍按故障重试。

### 变更：欠费（402）按额度耗尽处理，Gemini 无效 API key 按凭据错误处理

此前 HTTP 402（如 DeepSeek 余额不足、Anthropic `billing_error`）不在状态码映射表中，判为 `KindInternal`，`ClassifyError` 归为 `ReasonUnknown`，不建议切换提供方。Gemini 以 400 报告无效 API key（`google.rpc.ErrorInfo` 的 reason 为 `API_KEY_INVALID`），判为 `KindInvalidInput` 与 `ReasonBadRequest`，被当成请求本身有误。

- 402 一律判为 `KindRateLimited`：非故障、不可重试，`ClassifyError` 归为 `ReasonQuota` 并建议切换提供方（`ShouldFallback`），与 `QuotaExhausted` 一致；OpenAI 兼容、DeepSeek（含 Embed）、Anthropic、Gemini 与 `common.MapHTTPError` 同样生效。Anthropic 流中途以 SSE `error` 事件报告的 `billing_error` 取状态码 402，同样处理。
- 欠费不再是故障，`execution` 的错误上报（`Errors.Report`）不再收到它，`PublicMessage` 不再是 `internal error`：OpenAI 兼容、DeepSeek 与 Anthropic 返回错误消息（如 `模型请求失败 (deepseek/<model>)`），Gemini 返回 Kind 名 `rate_limited`。需要欠费告警的宿主对返回的错误按 `errors.KindOf` 为 `KindRateLimited` 或 `ClassifyError` 的 `ReasonQuota` 自行告警。
- Gemini 的 `API_KEY_INVALID` 改写为状态码 401：`ProviderError.StatusCode` 为 401，判为 `KindInvalidConfig`（故障、不可重试），`ClassifyError` 归为 `ReasonAuth` 并建议切换提供方。其他 400（含其他 ErrorInfo reason）不变。

按 `KindInternal` 识别欠费、或按 `KindInvalidInput`/状态码 400 识别 Gemini 无效 key 的调用方需相应调整。

### 修复：`errors.PublicMessage` 不再带出任何底层错误文本

此前非故障、且没有实现 `Public` 或 `ModelVisible` 的错误回落到 `err.Error()`。经 `fmt.Errorf` 包装的 `context.Canceled` 会把包装文字（地址、租户等）原样返回；`Message` 为空的 `*Error` 会带上底层原因的文本；`errors.Join` 与多个 `%w` 中只要有一支是取消，其他分支里的系统故障就被当成非故障，整段文本原样返回。这与 godoc「包装上下文与底层原因从不暴露」不符。

- 不再用任何 `Error()` 文本兜底。没有显式对外文案时返回 Kind 名：普通非故障错误如 `not_found`、`canceled`，`Message` 为空的 `*Error` 同样返回 Kind 名。原先返回 `context canceled` 的取消错误现在返回 `canceled`。
- 故障按整棵错误树判定：`errors.Join`、多个 `%w`、自定义 `Unwrap() []error` 中任一分支为系统故障，整体返回 `internal error`，优先于其他分支的 `Public`、`ModelVisible` 与业务 `Message`。每条分支由最先出现的已分类节点（`Public`、`ModelVisible`、`Fault`、`Kinded`、`context.Canceled`）决定，未分类的叶子与 `Unwrap()` 返回 nil 的未分类错误视为故障。
- `Public` 与 `ModelVisible` 仍返回其显式公开的文案。对外文案只取各分支的决定节点：外层已分类的节点不再被其下更深的 `Public`、`ModelVisible` 或 `*Error` 覆盖。例如外层为故障 `*Error`、内层实现 `Public` 时返回 `internal error`，外层为 `KindNotFound` 时返回 `not_found`。

### 变更：`memory_search` 的输出受 `RecallRunes` 限制

此前 `memory_search` 按 `k`（最大 50）返回完整正文，并附带关系与主题，输出没有上限。

- 记忆、关系、主题按顺序依次放入，各条目 JSON 编码后的字符数合计不超过 `memory.Config.RecallRunes`。外层键名、括号和逗号不计入，所以整个输出可能略超过这个值。与召回块共用这一额度，不新增配置。放不下的条目跳过，排在后面、更短的条目仍可放入。
- 记忆在前，占满额度时关系与主题返回空数组。`RecallRunes` 过小，或单条记录就超过额度时，结果为空，只带 `omitted`。
- 有条目没放下时，结果带 `omitted` 字段，值为跳过的条数；全部放入时不带这个字段。
- `memory_save`、`memory_replace` 拒绝按当前 `RecallRunes` 放不进召回块或单条 `memory_search` 结果的正文，返回 `KindInvalidInput`，不写入。此前这样的记录能写入，但模型永远读不到。分数的编码长度随宿主权重变化，检查按最长的编码计算，因此可写入的正文比实际能放下的最多短约 23 个字符。宿主经 `Remember`、`Update` 写入不受此限，可用 `Recall` 读取完整记录。

### 新增：模型响应后钩子 `Hooks.ResponseHooks`

- `builder.HooksConfig.ResponseHooks`（`[]HookRule[ResponseHook]`，阶段 `tools.StagePostModel`）在原生工具循环每次模型成功响应之后、执行工具调用或采纳答复之前运行。钩子拿到 `ModelResponse` 的只读副本，返回错误即以该错误中止运行：被拒响应不进入历史、会话日志与模型缓存，其工具调用不执行，已流出的文本不撤回。只支持 enforce 模式；`FailOpen` 出错时跳过并发出 `hook_fail_open`，不接受 `FailClosed`。与其他循环钩子一样要求 `llm.ToolStreamClient` 且配置了工具。
- 钩子须确定且无副作用：它同时决定模型缓存能否写入或复用某条响应，同一响应可能被检查两次；持久运行恢复时对回放的响应重新执行，规则收紧后旧运行恢复即被拒绝。
- `plugin.Contribution.ResponseHooks` 供插件贡献，合成后排在宿主钩子之前；`plugin.RemoveHook("plugin/<插件名>/<钩子名>")` 可去掉。
- 模型缓存：读取时若校验因调用 ctx 结束而失败，不再删除缓存项，也不发出 `model_cache_invalid`。
- 失败策略：钩子执行期间调用 ctx 已结束，或钩子返回取消/超时类错误时，`FailOpen` 不再跳过、`FailClosed`/`FailEscalate` 也不再转为裁决，原样返回钩子错误；builder 的循环钩子、模型缓存校验与 `tools.Dispatcher` 的 PreTool/PostTool 判定一致。此前 ctx 已结束但钩子返回其他错误时，tools 层会按策略降级放行。

### 新增：`a2a/remote` 与 `mcp/remote` 透传 `Principal` 委托链

此前经 `a2a/remote` 或 `mcp/remote` 调用远端 Agent/工具时，调用者 `Principal` 与 `DelegationChain` 未随请求透传，对端审计只能看到服务账号。

- `a2a/remote`：导出 `PrincipalMetaKey`（`"goagent.principal"`）、`PrincipalHeader`（`"X-GoAgent-Principal"`）、`WithDelegationRole`、`PrincipalFromMetadata` 与 `PrincipalFromHeader`。`Connect` 包装传输层（不修改调用方 `*http.Client`），当 ctx 存在有效 `Principal` 时写入 `X-GoAgent-Principal`；`Tool` 在 `send`/`cancel`/`get` 中填充 `Tenant`，在 `send`/`cancel` 的请求与消息 `Metadata` 写入 `Principal`（并在 `sendDurable` 意图中纳入 `principal`）。
- `mcp/remote`：导出 `PrincipalMetaKey`（`"goagent.principal"`）、`WithDelegationRole` 与 `PrincipalFromMeta`。`Invoke`、`invokeDurable` 续接轮次与 `InputRequiredError.Continue` 将 ctx 中的 `Principal`（含可选追加的委托角色）写入 `CallToolParams.Meta`。
- 验收测试覆盖两跳委托链路与 `tools.Dispatcher` 对未登记远端工具默认按 `DangerHigh` 处理、登记 `MetadataOverrides` 后按宿主值裁决的端到端行为。

### 新增：声明式断点兼容迁移策略

此前发版微调 Prompt 措辞、工具描述、解码阈值或升级工作流版本/状态结构后，挂起或待恢复的持久运行都会被一刀切拒绝对齐（`CodeStateValidation` 或 `ErrOperationIntentChanged`），只能人工丢弃。

- `core/durable`：`OperationPolicy` 新增 `MigrateIntent func(ctx, stored OperationRecord, newInputHash) (accept bool, err error)`，并在持锁路径内仅对 `completed` 记录调用，接受后升级 `InputHash`（`WithReplayOnly` 下只回放不写盘），未配置或返回 `false` 照旧以 `ErrOperationIntentChanged` 拒绝；导出 `durable.IntentHash(json.RawMessage)` 供调用方计算一致的 SHA-256 摘要。
- `workflow`：新增 `MigrationKind`（`MigrationCompatible` / `MigrationBreaking`）、`MigrationRule[T]`、`MigrationPolicy[T]` 与 `WithMigrationPolicy[T]`（`CompileDurable` 校验规则合法性）。`Run` 在持锁加载不匹配的旧检查点时按规则就地迁移并原子写回，无规则仍报 `CodeStateValidation`；`MigrationCompatible` 支持节点内挂起（审批或中断等待，`cp.Key != ""`）保留原执行键与子操作日志（经 `KeyPlan` 追踪原计划指纹，节点结束后切回新计划）；`MigrationBreaking` 支持 `NodeMap` 与 `TransformState`，但仅允许在节点边界（`cp.Key == ""`）执行；`Diagnose` 保持只读，对可迁移检查点报告 `Status: "migratable"` 与 `Actions: ["resume_to_migrate_checkpoint"]`。
- `builder`：新增 `ToolIntentDefinition`、`TurnIntent`、`TurnMigrationPolicy` 与 `WithTurnMigration`。`savedTurn` 增记结构指纹（`CoreHash` 锁定 Provider、Model、Reasoning、工具名与 Schema、消息角色骨架与非 system 消息；`PromptHash`/`ToolDescHash`/`ThresholdHash` 分别对应系统提示、工具描述与解码阈值），支持按 `AllowPromptWording`、`AllowToolDescription`、`AllowThresholdRelaxation` 声明式放行已完成的兼容微调回合，并支持 `PriorIntents` 精确匹配旧版无指纹日志；结构变更与非 `completed` 记录一律拒绝。

### 新增：Dispatcher 结构写回门禁

此前工具写外部系统或状态对象时，作用域、内容格式、引用对象是否存在、内容是否来自已验收结果都靠工具自己把关；同一写入被模型重复发出会再执行一次，写入后也没有回执与撤销句柄可查，计划“全部步骤完成”也不代表目标要求的对象都已写入。

- `tools.DispatchConfig.Writeback map[string]WritebackSpec`：宿主按工具名声明写回门禁，只能声明在合并 `MetadataOverrides` 后仍非只读的工具上，`NewDispatcher` 校验路径、`PayloadSchema`（必填）、引用、`AcceptedPaths`（首段须是输入绑定字段）、幂等键与 `UndoPath`（必填），以及与输出绑定的冲突（目标 Cell 不能同时由输出绑定写入，输出绑定不能写入回执作用域），错误为 `CodeInvalidConfig`。
- 执行前裁决：作用域与 `ResourceScopes[ScopeKey]` 不符、Payload 缺失或不符 schema、引用的 Cell 不存在、`AcceptedPaths` 的值不是从带 `Provenance.ReceiptRef` 的 Cell 注入、幂等键缺项、目标键为空或目标 Cell 不可变时为 `blocked`，以 `Rejected` 结果交给模型并列出违规项，工具不执行。同一工具同一幂等键已有回执，或目标 Cell 由门禁写入且值与 Payload 相同时为 `noop`，工具不执行。
- 执行后：成功结果在同一条 durable 记录中写入不可变回执 Cell（作用域 `state.WritebackScope`，键 `<工具>/<幂等键 SHA-256>`，值为 `state.WritebackReceipt`）与目标 Cell（`Provenance.ReceiptRef` 指向回执）。撤销句柄取结果中 `UndoPath` 处的字符串，缺失时裁决为 `applied_with_warnings`，回执 `UndoRef` 为空。
- 裁决随调用记录持久化，回放返回原裁决，不按变化后的状态重判；非回放时发 `writeback_<verdict>` 事件；`DispatchResult.Writeback *WritebackOutcome` 给出裁决、违规项、警告与回执。
- 同一 Dispatcher 内同幂等键或同目标的调用串行执行；跨进程去重仍由工具自身幂等或 harness `effects` 负责。经 `PreSubstitute` 替换的调用按实际执行工具的声明判定。
- 受门禁约束的调用须带 CallID，ctx 须绑定 `MechanicalState`，否则报 `CodeInvalidConfig`。
- `state.GoalAnchor.RequiredWrites []CellRef`：目标必须经门禁写入的对象，`GoalAnchor.Validate` 与设置了 `State` 的 `NewPlanExecutor` 拒绝 Scope 或 Key 为空的项。`workflow.PlanConfig.State` 设置后，全部步骤完成时若某个对象缺失，或其 `ReceiptRef` 没有指向写回作用域中以它为目标、由同一次调用产生的不可变回执，`Run` 以 `PlanWritebackIncomplete`（`writeback_incomplete`，`CodeStateValidation`）停止。

### 新增：计划执行器按 DAG 调度步骤，失败时只重规划失败步骤及其下游

此前中间步骤失败只能整份计划重来，已完成步骤的副作用会被再执行一次；`needs_review` 步骤的下游也不会被拦住。

- `state.PlanWorkspace.Replan(failedID, replacement)`、`ReplanScope(failedID)`：只替换失败步骤及其全部后代，范围外的步骤不能改动；范围内有步骤在 `needs_review` 下游时报 `CodeConflict`。`SyncBlocked()` 把 `needs_review` 步骤下游的待执行步骤标为 `blocked`，复核离开后恢复为 `pending`。
- `workflow.NewPlanExecutor(PlanConfig, steps)`：每批取就绪步骤经 `StepExecutor` 执行（`MaxConcurrency` 默认 1）；成功后若配置了 `ExternalAcceptanceProbe`，`Failed`/`Inconclusive` 记为 `needs_review`；失败步骤交给宿主注入的 `Replanner`，次数受 `MaxReplans` 限制（默认 0，不重规划）。停在未完成状态时返回 `*PlanStoppedError`（`needs_review`、`step_failed`、`replan_failed`、`budget`）；`PlanExecutor.Review` 记录复核后下一次 `Run` 继续。
- 持久：ctx 带 durable 日志时，计划状态写检查点，步骤按 `plan/step/<代次>/<id>/<attempt>`、重规划按 `plan/replan/<n>/<try>` 写 durable 记录；恢复时已完成步骤不重跑，初始计划或 `MaxReplans` 变化时拒绝续跑（`ErrOperationIntentChanged`）。有日志时步骤或重规划自身取消、超时算中断，是否重跑由 `PlanConfig.Policy` 决定（需 `RetryInterrupted` 且 `MaxAttempts` 有余量），零值 Policy 下返回 `ErrOperationAttention`；无日志时步骤记为失败交给 Replanner，重规划以 `replan_failed` 停止。待复核步骤的输出保留在 `PlanResult.Outputs`，探针 `OutcomeKey` 为步骤操作名。
- `builder.NewPlanStepExecutor(agent, input)`：每个步骤跑一次 Agent，模型只看到该步骤 `AllowedTools` 中的工具（空表示不提供工具，Agent 没有的工具报 `CodeInvalidInput`），白名单先于 Layer 1 授权与工具过滤器收窄；白名单只作用于这个 Agent，工具里嵌套调用的子 Agent 不受影响；预算沿用 ctx 上的 `budget.Controller`。

### 破坏性变更：共享预算池与冻结开关

此前预算只到单次运行：同一租户的多次运行各算各的，宿主无法限制合计用量，也没有办法让已在跑的运行立即停止消耗。

| 旧 | 新 |
|---|---|
| `budget.New(Config)` / `budget.NewDurable(Config, durable.Store)` | `New(Config, ...Option)` / `NewDurable(Config, durable.Store, ...Option)`；`WithParent(*Pool)` 挂接共享预算池 |
| — | `budget.PoolConfig`、`NewPool`、`NewDurablePool`、`Pool.Freeze`/`Unfreeze`/`Snapshot`、`PoolSnapshot`：池限额为累计额度，覆盖请求、预留 Token、工具调用与 Agent 调用；限额不持久化，宿主按时间窗口轮换 `Key` |
| — | 新增 `errors.ErrPoolBudgetExceeded`（`BUDGET_EXCEEDED`）、`errors.ErrBudgetFrozen` 与错误码 `errors.CodeBudgetFrozen`（`BUDGET_FROZEN`）、`errors.IsBudgetStop` |
| 只有 `ErrModelBudgetExceeded` 被当作预算停止 | 工具错误反馈、上下文压缩、`SupervisorTools` 成员失败按 `IsBudgetStop` 判断，池额度用完与池冻结同样上抛，不反馈给模型 |
| management 预算停止只有 `ErrorKind` `budget_exhausted` | 池冻结记为 `budget_frozen`；池额度用完仍为 `budget_exhausted` |
| `memory` 后台维护只认 `ErrModelBudgetExceeded` 为窗口耗尽 | 池额度用完同样按耗尽阻塞到换窗；池冻结记 `LastErrorCode` `budget_frozen`，不计失败次数，下一轮重试 |
| 持久账本只记 `Config` | 挂池的持久账本另记池键：恢复时换池、去掉池或池键轮换后续跑都报错；同一内存池上的 `RootKey` 不得重复 |

迁移：

1. 以 `budget.New`/`NewDurable` 作函数值使用（如赋给 `func(Config) (*Controller, error)` 类型）的代码改用新签名或包一层闭包；直接调用无需改动。
2. 以 `errors.Is(err, errors.ErrModelBudgetExceeded)` 判断“预算停止、不再重试”的代码改用 `errors.IsBudgetStop(err)`，否则池额度用完或冻结会被当作普通失败。
3. 按 `ErrorKind` 分类任务失败的宿主增加 `budget_frozen`。

### 破坏性变更：循环耗尽返回带调用记录的 LoopExhaustedError，PreStep 可停止循环

此前模型反复调用失败的工具直到 `MaxIterations` 耗尽时，宿主只拿到一段带最近一次失败文本的字符串，不知道试过哪些调用；钩子发现循环无进展时只能用 `Halt` 以一段答复“成功”结束。

| 旧 | 新 |
|---|---|
| 额度耗尽返回 `*errors.AgentError`（`CodeExecutionLimit`，component `builder`） | 返回 `*builder.LoopExhaustedError`：`Code` 为 `errors.KindRateLimited`，`errors.KindOf` 经 `ErrorKind()` 读到同一 Kind；另有 `Rounds`、`LastFailure` 与 `Attempts []ToolAttempt` |
| — | `ToolAttempt{Round, Tool, Args, Code}` 记录模型请求过的每个工具调用，含未执行的无效调用与额度不足而未执行的调用；`Args` 为键排序后的 JSON，截断到 200 字符，不进入 `Error()` |
| PreStep 只能 `Halt` 成功结束 | `PreStepResult.Stop`（原因）以 `Code` 为 `errors.KindRejected` 的 `*LoopExhaustedError` 失败结束，`Hook` 为发出者的 `HookSpec.Name`；与 `Halt` 同时设置报 `errors.KindInternal`；持久运行中随 PreStep 记录回放 |
| — | `ToolAttempt.Code` 区分调用结果：工具业务拒绝为 `errors.KindRejected`，参数非法或不是对象为 `errors.KindInvalidInput` |

迁移：

1. 以 `var ae *errors.AgentError; errors.As(err, &ae)` 识别额度耗尽的代码改为 `var ex *builder.LoopExhaustedError; errors.As(err, &ex)`，或用 `errors.IsKind(err, errors.KindRateLimited)`。
2. 解析耗尽错误文本、读取其 `Component`/`Operation` 的代码改读 `LoopExhaustedError` 的字段。
3. 用 `Halt` 表示“循环无进展、应当失败”的钩子改返回 `Stop`。

### 破坏性变更：并行分支结果显式化，完成策略可配置

此前并行节点任一分支失败就整体失败，Merge 只拿到成功结果；“部分成功也能继续”只能在分支里吞错误，失败原因既不进 Merge 也不进事件。Supervisor 的成员失败直接让整轮模型调用失败，模型没有机会换一个成员。

| 旧 | 新 |
|---|---|
| `ParallelConfig.Merge func(ctx, T, []T)` 只收成功结果 | `Merge func(ctx, T, []workflow.BranchResult[T])`：每个分支一项，按登记顺序；失败或被取消的分支带 `Err` 与 `Failure`（新增 `core.FailureArtifact`） |
| 任一分支失败即取消其余分支 | 新增 `ParallelConfig.Completion`：`CompleteAll`/`CompleteAny`/`CompleteQuorum`（`N`）× `BranchFailFast`/`BranchIsolate`，零值等同旧行为；任何策略下结果已定即取消其余分支 |
| 被取消分支的错误是 `context.Canceled` | `errors.ErrBranchCanceled`，错误码 `CONTEXT_CANCELED`；节点失败的错误只汇总真实失败的分支 |
| `branch_end` 不说明分支结局 | 失败或被取消的分支 `branch_end` 带 `StreamEvent.Failure`；从未派发的分支不发 `branch_start`/`branch_end` |
| 持久并行只保存成功分支，失败后恢复全部重跑未保存分支 | 检查点新增 `failures`、`attempt`、`failed`：同一次尝试内崩溃恢复不重跑已失败分支；节点失败后再次调用开始新尝试，保留成功结果，重跑失败与被取消分支，`Attempt` 加一 |
| `multiagent.ParallelConfig.Merge` 同为 `[]T` | 与 workflow 一致，并新增 `Completion` |
| `multiagent.MergeTurns(ctx, base, []Conversation)` | `MergeTurns(ctx, base, []workflow.BranchResult[Conversation])`；失败分支记为一轮，`Agent` 为分支名，`Output` 写明失败码与消息 |
| `SupervisorTools` 成员结果为 `AgentOutput.Result` 原文；成员失败使工具调用失败 | 结果为 `{"output": …}`；成员失败时返回 `{"output": null, "failure": {"branch","code","message","attempt"}}`，工具调用成功。等待、审批/关注、租约丢失、运行锁不可用、执行范围撤销、取消、panic、预算耗尽与会话工厂错误仍上抛；成员成功却返回 nil 输出报 `CodeInvalidOutput` |

迁移：

1. 自定义 Merge 改签名，用 `r.Value` 取值；保持零值 `Completion` 时所有结果都成功，可直接忽略 `r.Err`。
2. 设了 Any 或 Quorum 的 Merge 必须检查 `r.Err`，并把部分失败写进输出状态。
3. 判断“被取消”的代码改用 `errors.Is(err, agentErrors.ErrBranchCanceled)`，不要匹配 `context.Canceled`。
4. 按 `branch_start` 数分支的消费者改为不假设每个分支都有事件。
5. Supervisor 的提示词与解析逻辑改读 `output` 字段，并说明 `failure` 出现时如何处理。
6. 升级前未完成的持久并行检查点缺少 `attempt`，恢复时报 `corrupt parallel checkpoint`；这类运行在旧版本上跑完，或丢弃后重新开始。持久日志里已记录的 Supervisor 成员结果是旧格式，同样不要跨版本恢复。

### 破坏性变更：读过不可信内容后，非只读工具调用需要审批

此前工具结果的 `Labels` 没有读取方，`UnifiedState` 的污点集合也没有调用方：Agent 读了网页或邮件后，其中夹带的指令可以直接驱动写操作，授权提供方也不知道这次运行读过什么。现在 Dispatcher 记录不可信来源，并在污点存在时为每次非只读工具调用单独发起审批。

| 旧 | 新 |
|---|---|
| 工具结果 `Labels` 只是保留字段 | `trust=untrusted` 使本次运行带上污点；Dispatcher 在不可信工具的结果上设置 `trust`、`tool` 标签（作用于副本） |
| 没有声明输出不可信的方式 | `ToolMetadata.UntrustedOutput`（工具自报，只能标为不可信）；`MetadataOverride.UntrustedOutput` 与其他字段一起整体替换自报值；未登记的 `Remote` 工具按不可信处理；内置搜索工具（只读）与 HTTP API 工具声明为不可信 |
| 调用非只读工具只看授权与 Pipeline 钩子 | 污点非空时另加一次不带 Grant 的审批：授权 Allow 不能取消，已有的“本会话允许”不覆盖；没有 Approver 时返回 `requires approval but no approver is available` 退回模型 |
| `AuthRequest` 不含来源信息 | 新增 `AuthRequest.TaintedBy`，Layer 1 与 Layer 2 都会填写 |
| 审批合并键为“会话 + 工具 + 参数” | 加入发起 Ask 的钩子集合，污点前后的同参调用不再共用一次答复 |
| Builder 只绑定机械平面 | 每次执行经 `state.WithUnifiedState` 绑定整份状态（新增 `WithUnifiedState`/`UnifiedStateFrom`）；嵌套 Agent 继承外层污点，返回时（含失败）交回 |

迁移：

1. 自定义工具从系统外取回内容时，`WithMetadata(interfaces.ToolMetadata{UntrustedOutput: true})`，或在结果里设置 `Labels{"trust": "untrusted", "source": "<来源>"}`。
2. 确认可信的远程工具或内置工具，在 `DispatchConfig.MetadataOverrides` 里登记，不设 `UntrustedOutput`。
3. 读取外部内容后还要调用写工具的 Agent 需要配置 `Pipeline.Approver`；不希望经审批的工具要声明 `ReadOnly`（且确实只读）。
4. 授权提供方要更严时按 `AuthRequest.TaintedBy` 直接返回 Deny。
5. 污点不随运行结束清空；需要重新开始的会话换一份新的 `UnifiedState`。
6. 污点记在状态上：同一个 Agent 服务多个会话时，任一会话读到的不可信内容会让所有会话的非只读调用都要审批，每个会话应使用各自的 Agent（各自的 `UnifiedState`）。
7. 升级前已写入持久日志的不可信结果不带 `trust` 标签，回放时不产生污点；升级前未完成的持久运行不要在新版本上恢复，或接受这段窗口内不跟踪污点。

### 破坏性变更：Agent 状态统一为 `UnifiedState`

此前 Agent 状态是 `map` 式的 `AgentState`（或泛型 `TypedState`），机械参数、叙事与计划混在一起，压缩会话时机械参数可能被模型复述后的值替换。现在状态固定为 `*state.UnifiedState`：叙事平面（目标锚点）、机械平面（带来源与版本的权威参数）、工作区平面（计划 DAG）。每次执行把机械平面绑定到 ctx，工具用 `state.MechanicalStateFrom(ctx)` 读写；压缩只改对话历史，不改机械平面。

| 旧 | 新 |
|---|---|
| `builder.NewAgentBuilder[S](client)`、`AgentBuilder[S]`、`ConfigurableAgent[S]` | `builder.NewSimpleBuilder(client)`，返回非泛型 `*AgentBuilder`，`Build` 得到 `*ConfigurableAgent` |
| `SimpleAgentBuilder`、`SimpleAgent` 别名 | `*AgentBuilder`、`*ConfigurableAgent` |
| `execution.ConfigureBuilder[S](b, scope, id)` | `execution.ConfigureBuilder(b, scope, id)`，接收与返回 `*builder.AgentBuilder` |
| `AgentOutput.State`、`GetState()` 返回状态类型 `S` | 返回 `*state.UnifiedState` |
| `WithState(core.NewAgentState())`、`WithState(customState)` | `WithState(state.NewUnifiedState(state.GoalAnchor{...}))`；不调用时默认空锚点 |
| `state.State`、`state.AgentState`、`NewAgentState`/`NewAgentStateWithData`、`state.TypedState`、`StateSchema`、`FieldSchema`、`FieldType*`、`SchemaRegistry`/`GlobalSchemaRegistry`、`StateEnvelope`、`core.State`、`core.AgentState`、`core.NewAgentState` | 删除；权威参数用 `Mechanical.SetCell`/`RequireFresh`，业务上下文用 `WithMetadata` |
| 自定义状态类型（嵌入 `*core.AgentState`） | 目标写入 `GoalAnchor`，租户、用户等写入 `WithMetadata` |
| `mocks.MockState`、`testing/mocks/mock_state.go` | 删除；`MockStore` 移到 `mock_store.go` |
| `MiddlewareRequest.State`/`MiddlewareResponse.State` 为 `state.State` | 为 `*state.UnifiedState`；中间件读取的业务上下文改从 `MiddlewareRequest.Metadata` 取 |
| 中间件写入状态的 `last_response`、`last_timestamp` | 删除 |
| `GetMetrics()["state_size"]` | `GetMetrics()["mechanical_cells"]`（机械单元数） |
| `ChatAgent`、`AnalysisAgent`、`WorkflowAgent`、`MonitoringAgent`、`ResearchAgent` 把参数写入状态 | 写入元数据：`user_name`、`data_source`（另有 `data_source_type`）、`workflows`、`check_interval`、`sources`（另有 `sources_count`）；预设写入的状态键全部删除 |
| `WithSessionState` 按状态类型的 `MarshalJSON`/`UnmarshalJSON` 编码 | 编码为 `UnifiedState` JSON 并原地恢复，`GetState` 与工具看到的始终是同一对象；恢复出的单元值是通用 JSON 类型 |
| ctx 已经通过 `state.WithMechanicalState` 绑定机械状态时，执行照常进行 | 宿主经 `WithMechanicalState` 或 `WithUnifiedState` 绑定的返回 `CodeInvalidConfig`，不静默替换；外层 Agent 绑定的由嵌套 Agent 用自己的状态遮蔽 |

迁移：

1. 把 `NewAgentBuilder[...]` 换成 `NewSimpleBuilder`，删除类型参数。
2. 删除 `WithState(core.NewAgentState())`；需要目标时用 `WithState(state.NewUnifiedState(anchor))`。
3. 原来放进状态的业务字段改用 `WithMetadata`，中间件从 `req.Metadata` 读取；工具依赖的权威参数写成机械单元。
4. 宿主不要再在执行 ctx 上调用 `state.WithMechanicalState` 或 `state.WithUnifiedState`，改为 `WithState` 传入状态。

### 破坏性变更：执行范围绑定主体与权限

此前主体与权限范围用 `WithPrincipal`、`WithAuthorityScope` 写入 ctx，任何拿到 ctx 的代码都能换成别的身份或更宽的权限；治理装配也不知道这次运行替谁执行。现在只能经 `interfaces.BindAuthority` 写入：第一次绑定为根，之后只能收窄，放宽直接报错；`execution.Scope` 从配置写入身份，治理装配要求必须有身份。

| 旧 | 新 |
|---|---|
| `interfaces.WithPrincipal(ctx, p)`、`interfaces.WithAuthorityScope(ctx, s)` | `ctx, err := interfaces.BindAuthority(ctx, p, s)`，处理错误；`p.Subject` 不能为空 |
| 在已有身份的 ctx 上覆盖为另一主体或更宽的权限 | 返回 `*interfaces.AuthorityBindingError`（`Field` 指出越界字段）；需要换身份时从宿主入口重新建根 ctx |
| `execution.Config` 无身份字段 | 新增 `Config.Principal`、`Config.Authority`，`Scope.Bind` 据此调用 `BindAuthority`；超出宿主已绑定范围时 `Bind` 返回 `CodeAccessDenied` |
| `execution.NewGovernedBuilder` 不要求身份 | 要求 `Config.Principal.Valid()`，否则 `CodeInvalidConfig` |

- 收窄规则：主体、租户、环境、Agent 版本不变；角色取子集；委托链只追加；允许列表不超出父列表；拒绝列表保留父级全部项；风险上限与过期时间不比父级宽；父级非空的资源范围不可改写。
- `NewScope` 仍不要求 `Principal`；只设置 `Authority` 或 `Principal` 的其他字段而 `Subject` 为空时报 `CodeInvalidConfig`。
- **修复**：`AuthorityScope.Narrow` 此前在三种情况下会放宽权限：子级可改写父级已设的资源范围；允许列表交集为空时变成“不限”；未知风险等级退回 `DangerLow`。现在保留父级资源范围；交集为空时保留原列表并把其中的工具全部加入拒绝列表；未知风险等级原样保留，按拒绝一切处理。
- 治理装配的模型请求与工具授权只接受该 Scope `Bind` 出的 ctx，在 `context.Background()` 上另建根绑定无法换身份。单独使用的 `tools.Dispatcher` 识别不了新建的根绑定，须由宿主在请求入口绑定。

迁移：

1. 把 `WithPrincipal`/`WithAuthorityScope` 调用合并为一次 `BindAuthority` 并处理错误。
2. 使用 `NewGovernedBuilder` 的宿主在 `execution.Config` 中填入 `Principal`（需要时一并填 `Authority`）。
3. 依赖 `Narrow` 旧行为（交集为空即不限、子级改写资源范围）的调用方，改为在父级显式放开对应权限。

### 破坏性变更：审批写入运行日志，会话授权可持久化

此前审批在工具日志之外进行：进程在批准后、工具执行前崩溃，恢复后会再问一次人；会话授权按 `Pre` 下标存在内存，重启即丢，调整钩子顺序会让授权挂到别的钩子上。现在每次调用的审批答复写成 `approval/<CallID>/<意图哈希前缀>` 持久操作，会话授权按 `HookSpec.Name` 记录，并可存进 `Pipeline.GrantStore`。

| 旧 | 新 |
|---|---|
| `Pipeline.Grants(sessionID) []string` | `Grants(ctx, sessionID) ([]string, error)`，同时列出 `GrantStore` 中未过期的授权 |
| `Pipeline.RevokeGrants(sessionID)` | `RevokeGrants(ctx, sessionID) error`，同时清空 `GrantStore` 中该会话的记录（直接覆盖，记录已损坏也能清除） |

新增与行为变化：

- 审批意图由工具名、`IntentVersion`、注入后的完整参数、绑定单元（Scope、Key、CallID、版本）、提出 Ask 的钩子名、`Principal` 的 Subject 与 TenantID 算出。运行带日志且调用有 `CallID` 时，同一意图恢复后回放答复，不再询问；任一项变化换新操作重新询问。并发重放同一审批只问一次。
- 只有人的明确答复（允许一次、允许本会话、拒绝）记为完成；无人可答与 `ApprovalTimeout` 超时记为失败，恢复后重新询问；这条失败记录写入出错时调用按存储错误失败。审批操作最多尝试 1000 次，用尽后调用返回 `durable.OperationError`，由宿主处理。
- 回放的"允许本会话"答复只放行本次调用，不再登记授权：吊销后恢复的调用不会复活授权或重置有效期。
- `Approver` 在可恢复操作内运行，可直接调用 `durable.AwaitInput` 暂停运行、恢复时取答复；`Approver` 接口不变。异步等待不受 `ApprovalTimeout` 约束。中断 Info 会持久化，不要放入参数明文或密钥。
- `Pipeline.GrantStore durable.Store`：非 nil 时会话授权按会话存一条快照，条目记录钩子名、Grant 摘要（`%T`、JSON 编码与 `Describe()`）、主体与过期时间。从存储恢复的授权只在钩子本次给出的 Grant 摘要相同、主体与租户一致时放行，不调用 `Matches`；没有 Principal、Grant 无法编码或编码为 `{}`/`null` 时只留内存。nil 时行为同前，只在内存。`GrantStore` 读写出错时调用失败，不放行；授权记录版本不符或无法解析时同样失败，用 `RevokeGrants` 清除。
- `SessionGrant` 持久化后只按摘要识别：授权范围必须全部编码在导出字段里，钩子只应提出与本次调用匹配的 Grant。
- 授权按钩子名匹配：**钩子改名会使其已有授权失效**，调整顺序不再影响授权归属。同一钩子同一 Grant 重复批准只记一条。
- PreHook 与 Guard 每次恢复都会重跑（准入在日志之外），有副作用的钩子须幂等。

迁移：

1. `p.Grants(sid)` 改为 `p.Grants(ctx, sid)` 并处理错误；`p.RevokeGrants(sid)` 改为 `p.RevokeGrants(ctx, sid)` 并处理错误。
2. 需要会话授权跨进程保留时，给 `Pipeline.GrantStore` 设一个按会话共享的 `durable.Store`（不要用按运行划分的日志 Store），并确保请求 ctx 经 `interfaces.BindAuthority` 绑定了主体。
3. 改名的钩子需要用户重新批准；改名前如需保留，先记下 `Grants` 列表告知用户。
4. 无需排空在途运行：工具日志的意图编码不变；旧版本没有审批记录，恢复时照旧重新询问一次。

### 破坏性变更：钩子统一由 `HookSpec` 声明

循环钩子与工具管道钩子此前各自注册：有的带身份、有的不带，名字、优先级、失败处理都没有统一约定，冲突只能在运行时暴露。现在每个钩子都以 `(tools.HookSpec, hook)` 注册，`HookSpec` 声明 `Name`、`Version`、`Stage`、`Mode`、`FailurePolicy`、`Priority`、`Writes`；`Build` 与 `NewDispatcher` 用 `tools.BuildHookGraph` 校验整张图。旧入口直接替换，不保留兼容层。

| 旧 | 新 |
|---|---|
| `WithPreStep(hook)` | `WithPreStep(tools.HookSpec{Name: "..."}, hook)` |
| `WithIdentifiedPreStep(identity, hook)` | `WithPreStep(tools.HookSpec{Name: "...", Version: "..."}, hook)`；原身份中的配置写进 `Version` |
| `WithRequestHook(hooks...)` | 每个钩子一次 `WithRequestHook(spec, hook)` |
| `WithRequestError(n, hooks...)` | `WithMaxRequestRecoveries(n)` 加每个钩子一次 `WithRequestError(spec, hook)`；上限默认仍为 3 |
| `WithTurnStopping(hooks...)` | 每个钩子一次 `WithTurnStopping(spec, hook)` |
| `tools.Pipeline.Pre []PreHook`、`Post []PostHook` | `Pre []tools.PreRule`、`Post []tools.PostRule`（`{Spec, Hook}`） |
| `plugin.PreStep{Identity, Hook}`、`Contribution` 中的各类钩子切片 | `builder.HookRule[H]{Spec, Hook}`，以 `Spec.Name` 代替 `Identity` |
| `core/middleware.ToolSelectorMiddleware`、`NewToolSelectorMiddleware`、`Metadata["selected_tools"]` | `builder.WithToolFilter(spec, hook)`；示例见 `examples/advanced/tool-selector` |

新增与行为变化：

- `builder.WithToolFilter(spec, ToolFilterHook)`：每次模型请求前收窄提供给模型的工具，后一个过滤器只看到前一个留下的工具；只改变模型可见工具，授权仍由 Dispatcher 负责；被去掉的工具发出 `tool_filtered` 事件，持久运行按步记录选择与理由并在恢复时回放。
- `Mode`：`monitor` 只记录（`hook_monitor` 事件）不生效，支持 ToolSelect 与 PreTool；`soft` 只用于 PreTool，把拒绝转为审批请求（`hook_soft`）。
- `FailurePolicy`：`FailOpen` 跳过失败的钩子并发出 `hook_fail_open`（上下文取消除外），各阶段均支持；`FailClosed`（拒绝调用）与 `FailEscalate`（交给审批）只用于 PreTool。未声明时错误照旧中止运行。
- `Build` 失败的情形：名字为空或在整个 Agent（含 Dispatcher 管道）内重复、同阶段两个钩子 `Writes` 同一处、阶段不支持所声明的模式或失败策略、`Stage` 与注册点不符、钩子为 nil。
- 同阶段钩子按 `Priority` 升序执行，相同时按注册顺序。
- 插件钩子改名为 `plugin/<名称>/<Spec.Name>`，版本为 `<插件版本>[/<Spec.Version>]`；只要所选插件提供了 `RequestErrors`，`Install` 就覆盖此前 `WithMaxRequestRecoveries` 的设置。
- 持久意图改为 `{"version":"goagent-loop-v1","hooks":["Name@Version", ...]}`（按执行顺序）。**升级前须排空在途持久运行**：升级后恢复旧运行以 `operation intent or attempt policy changed` 失败。

### 破坏性变更：工具能力声明统一为 `ToolMetadata`

工具的声明类能力此前分散在七个可选接口里，包装器漏转发任何一个都会让能力静默丢失（如 `WrappedTool` 只转发并发声明）。现在统一由 `interfaces.ToolMetadata` 描述、经 `interfaces.DescribedTool.Descriptor()` 声明，框架只通过 `interfaces.DescribeTool(tool)` 读取；未实现 `DescribedTool` 的工具元数据为零值。旧接口直接删除，不保留兼容层。

| 删除项 | 迁移 |
|---|---|
| `interfaces.ConcurrentCallTool`（`SupportsConcurrentCalls`） | `Descriptor()` 返回 `ConcurrentSafe: true` |
| `interfaces.ObservedCallTool`（`EmitsToolEvents`） | `EmitsEvents: true` |
| `interfaces.DurableCallTool`（`SupportsDurableCalls`） | `DurableCalls: true` |
| `interfaces.ArgumentErrorTool`（`ReturnsArgumentErrors`） | `ReturnArgErrors: true` |
| `tools.InterruptibleTool`（`InterruptibleVersion`） | `Interruptible: true` 且 `IntentVersion: "v1"`；缺版本时 Dispatcher 构造失败 |
| `tools.DurableIntentVersioner`（`DurableIntentVersion`） | `IntentVersion` |
| `tools.DispatchTimeoutProvider`（`DispatchTimeout`） | `Timeout`；负值在构造 Dispatcher 时报错 |
| `tools.(*FunctionToolBuilder).WithInterruptible(v)`、`(*FunctionTool).InterruptibleVersion` | `WithMetadata(interfaces.ToolMetadata{Interruptible: true, IntentVersion: v})` |
| `middleware.(*WrappedTool).SupportsConcurrentCalls`、`contextpolicy` 工具上的同名方法与 `(*Offload).DurableIntentVersion` | 由各自的 `Descriptor()` 给出 |

其他迁移要点：

- 基于 `tools.BaseTool` 的工具用 `WithMetadata` 声明，无需自己实现 `Descriptor`。
- 自定义包装器必须转发内层 `interfaces.DescribeTool(inner)`；只想追加能力时先取内层元数据再改字段，不要整体覆盖，否则会丢掉 `Interruptible`、`IntentVersion` 等声明。`middleware.Wrap` 已原样转发。
- `ToolMetadata.Version` 只用于观测与认证，不进入持久意图；改变回放语义用 `IntentVersion`。
- `tools.NewRunnableTool` 的工具不再声明 `DurableCalls`（此前把 `Resumable` 误报为可持久调用）；需要持久调用须经 `Dispatcher.Tools()`。
- `DurablePolicyProvider`、`DurableCallPolicyProvider`、`ValidatableTool`、`ReconcilableTool` 属于行为接口，保留不变。

### 破坏性变更：删除顶层 `middleware` 包

顶层 `github.com/kart-io/goagent/middleware`（experimental）的状态式实现通过 `Process(ctx, core.State)` 读写 `state["tools"]`，`builder` 从不读取这些键，与运行路径脱节。整包删除，不保留兼容层。

| 删除项 | 迁移 |
|---|---|
| `ObservabilityMiddleware` | Agent 运行事件用 `core/observe`（`observe.WithObserver`）；指标与追踪直接用 `observability.AgentMetrics`、`observability.AgentTracer` |
| `LLMToolSelectorMiddleware` | `builder.WithToolFilter`，见下方“钩子统一由 `HookSpec` 声明” |
| `DynamicPromptMiddleware` | `core/middleware.NewDynamicPromptMiddleware`，经 `builder.WithMiddleware` 挂载 |
| `ContextEnrichmentMiddleware`、`AdaptiveMiddleware`、`LLMToolEmulatorMiddleware` | 无替代；需要时在宿主侧实现 `core/middleware.Middleware` |

`examples/advanced/tool-selector` 改用 `builder.WithToolFilter` 重写；`examples/advanced/observability` 不再挂载中间件。

### 破坏性变更：工具授权改为 `AuthorizationProvider`

Layer 2 授权回调改为与 Layer 1 共用的 provider，能拿到主体、权限范围与合并覆盖表后的元数据；远程工具自报的风险等级不再被信任。

| 原用法 | 迁移 |
|---|---|
| `DispatchConfig.Authorize func(ctx, name string, in *interfaces.ToolInput) error` | `DispatchConfig.Authorization interfaces.AuthorizationProvider`；普通函数用 `interfaces.AuthorizationFunc(func(ctx, req interfaces.AuthRequest) (interfaces.AuthResult, error))` 适配 |
| 返回 `nil` 放行、返回错误拒绝 | 返回 `AuthResult{Decision: AuthAllow}` 放行、`AuthDeny` 拒绝；新增 `AuthAsk`，与 `PreHook` 的 Ask 合并为一次审批（不提供会话授权），没有 `Pipeline` 或审批人时按“需要审批但无审批人”拒绝 |
| 回调里的 `name`、`in.Args` | `req.Tool`、`req.Args`（绑定注入后的参数）；`req.Meta` 为合并覆盖表后的元数据 |
| 自行从 ctx 取调用者身份 | `req.Principal`、`req.Scope`，由宿主经 `interfaces.BindAuthority` 或 `execution.Config.Principal`、`Config.Authority` 写入 ctx |
| `execution.NewGovernedBuilder` 要求 `Authorize` | 改为要求 `Authorization` |

- provider 报错、空裁决或未知裁决一律以 `CodeAccessDenied` 中止，panic 以 `PanicError` 中止（失败即关闭）。日志中已完成的调用回放时不再询问。
- `Governance().AuthorizationConfigured` 改为反映 `Authorization` 是否配置。
- 新增 `ToolMetadata.Remote`，`mcp/remote` 与 `a2a/remote` 的工具自动设置。**行为变化**：`Remote` 且未登记的工具按 `DangerHigh`、非只读、无权限范围处理，按风险放行的 provider 会对这类工具改判。需要沿用原等级时在新增的 `DispatchConfig.MetadataOverrides map[string]tools.MetadataOverride{Danger, ReadOnly, PermissionScope}` 中登记；登记即整体替换三项自报值，对本地工具同样生效。未知工具名、非法风险等级在 `NewDispatcher` 报配置错误。`Descriptor()` 与 `Governance()` 给出合并后的值。

### 变更：工具授权在组装工具列表时先做一次（Layer 1）

- 新增 `tools.AuthorizeExposure(ctx, ts)`：对 `Dispatcher.Tools()` 返回的工具以 `Args == nil` 调用 `DispatchConfig.Authorization`，去掉 `AuthDeny` 的工具，`AuthAsk` 保留到调用时审批；provider 报错、panic 或未知裁决时整体失败（失败即关闭）。另有 `tools.ExposureAuthorized`、`tools.ExposureDenial`。
- builder 每步在工具过滤器之前执行它：被拒工具不进入模型可见列表，发 `tool_filtered` 事件（路径 `authorization/<工具名>`）；过滤器只在授权后的工具中选择。持久运行中结果与过滤器结果写进同一条 `loop/tools/<步>` 记录，恢复时沿用日志中的工具集。
- **行为变化**：只按参数裁决的 provider 须在 `req.Args == nil` 时放行，否则工具在组装阶段就被去掉，模型看不到。每轮模型请求前会对每个工具调用一次 provider。
- 启用授权的持久运行，工具选择记录的意图新增 `authorization` 标识，升级前在途的运行无法恢复。
- 被包装（如 `tools/middleware.Wrap`）的 Dispatcher 工具不做 Layer 1 裁决，调用时的 Layer 2 不受影响。

### 新增：工具参数绑定到机械状态

- `DispatchConfig.Bindings map[string]tools.ToolBinding`：宿主声明工具的哪些参数从 ctx 中的 `MechanicalState`（`state.WithMechanicalState` 绑定，`state.MechanicalStateFrom` 读取）注入（`InputBinding{Field, Cell, Producer}`），以及成功结果中哪些字段记为 Cell（`OutputBinding{Path, Cell, TTL, Immutable}`）。未登记的工具、字段不在 schema 顶层、坐标为空、重复绑定、负有效期、空路径段在 `NewDispatcher` 报 `CodeInvalidConfig`。
- 输入：被绑定字段从模型可见的 `ArgsSchema()` 中去掉；模型自填、Cell 缺失、来源工具不符或已过期都按参数错误返回给模型，不回退到模型生成的值。调用时 ctx 未绑定 `MechanicalState`，或有输出绑定的调用缺 `CallID`，报 `CodeInvalidConfig`。
- 输出：Cell 的 `Provenance` 记录来源工具、`CallID`、捕获时间与有效期，和工具结果写进同一条持久记录（`goagent_cells`），首次执行与回放都写回 `MechanicalState`；路径缺失发 `state_binding_missing` 事件；会覆盖已有不可变 Cell 的调用在执行前以业务拒绝返回。
- `ToolMetadata.RequiresFreshState` 生效：声明它的工具必须登记输入绑定，否则 `NewDispatcher` 报 `CodeInvalidConfig`；准入与审批之后、执行之前复核注入的 Cell，已删除、过期或被其他版本覆盖时以 `CodeConflict` 中止，工具不执行。

### 变更：`core/state` 三平面按 `(Scope, Key)` 定位，叙事平面类型化

`core/state/planes.go` 尚未进入任何发布版本，以下只影响直接依赖 master 的代码。

| 旧 | 新 |
|---|---|
| `MechanicalState.GetCell(key)`、`RequireFresh(key, ...)` | `GetCell(state.CellRef{Scope, Key})`、`RequireFresh(ref, ...)`；不同 Scope 的同名 Key 互不覆盖 |
| `StateCell` 只有 `Key` | 新增必填 `Scope`，`SetCell` 缺 Scope、Key、`ProducerTool` 或 `CallID` 时拒绝 |
| `MechanicalState` 的 JSON 为 `{key: cell}` | 按 Scope、Key 排序的数组；反序列化拒绝缺坐标、缺来源或重复的单元 |
| `UnifiedState.Anchor` 字段 | `Anchor()`；完整叙事平面用 `Narrative()`（`SessionNarrative{Anchor, LedgerSeq}`） |
| `UnifiedState` 上的 `Get`/`Set`/`Update`/`Snapshot`/`Delete`/`Clear`/`Keys`/`Size` | 删除，三平面不再实现 `state.State` 键值接口 |
| `UnifiedState.Clone()` 返回 `state.State` | 返回 `*UnifiedState` |

新增：

- `UnifiedState.AdvanceLedger(seq)` 推进已消费的 Ledger 序号，回退返回 `CodeConflict`；`AddTaint`/`TaintedBy` 记录只增不减的污点标签。
- 计划步骤新增 `needs_review` 状态：下游保持阻塞，只能经 `PlanWorkspace.Review(id, ReviewRecord)` 带审阅人、结论与证据引用解除；重新规划不能删除或改写已完成与待审阅的步骤，也不能伪造审阅记录。
- 存在（传递）依赖关系的两个步骤不能同时处于 running。

### 修复：上下文策略在长任务中丢失关键信息

- `contextpolicy.OffloadConfig` 新增 `MaxFinalRestoreTokens`：final 轮此前把全部卸载结果原样还原，长任务累计内容会超出模型上下文。设置后按最近优先还原，超出预算的结果保留首尾、中间标注省略字数。0（默认）保持原行为，身份不变；设置后身份随之变化，旧 durable 运行须用原配置恢复。
- `Compaction` 不再压缩目标锚点：用 `contextpolicy.AnchorMessage(state.GoalAnchor)` 生成的消息原样保留，不计入 `KeepTokens`，也不交给摘要模型。
- 无摘要模型（或摘要失败）时的省略说明保留工具错误签名：工具名、参数键、错误码与错误信息前 200 字，相同错误合并计数，最多列 20 种。

### 新增：工具事件携带 `IntentID`，重试与回放可归并为同一次调用

- `observe.Event` 新增 `IntentID`；`observe.SetIntentID(ctx, id)` 在生命周期开始后补记意图，写进结束事件。
- `tools.Dispatcher` 在审批改写参数后、进入 durable 前，把意图的 SHA-256 十六进制写入工具事件，与 durable 日志的 `InputHash` 同值。
- 同一 `CallID` 的每次执行（失败重试或完成后回放）`IntentID` 相同、`SpanID` 不同；只有从日志交付的那次 `Replayed` 为真。

## [0.67.1] - 2026-11-27

### 修复

- `management/storetest`：`RunHistoryConformance` 检查读取方原样返回事件的 `Surface` 与 `Time`。此前没有用例覆盖，PostgreSQL 实现丢掉了 `Surface`，调用方读不到遮蔽区间。

## [0.67.0] - 2026-11-27

### 新增

- `management`：存储端口的通用规则移入核心，后端实现只需要读写数据。
  - `ReconciliationStore`（`ReconciliationReader` + `RecordReconciliation`）是核对记录的写端口；`NormalizeReconciliation` 与 `SameReconciliation` 给出存储形式和幂等判等规则，`memstore.Reconciliations` 是进程内实现。
  - `HistoryVisible`、`HistoryHiddenPrefix`、`FilterHistory` 给出业务历史的可见规则和分页形状；`SessionHistory` 在任意 `session.Store` 上实现 `HistoryReader`。
  - `FormatCursor` / `ParseCursor` 统一 `Query.Cursor` 的格式。
  - `management/storetest` 新增 `RunHistoryConformance` 与 `RunReconciliationConformance`，`RunListConformance` 新增非法游标用例。

### 变更

- `memstore.History` 成为 `management.SessionHistory` 的别名。会话还没有日志时返回空页而不是 `ErrSessionNotFound`，limit 为负返回 `ErrManagementInvalid`，与 PostgreSQL 实现一致。

## [0.66.0] - 2026-11-27

### 新增

- `core/durable/leasestore`：基于租约的 `durable.Store` 与 `session.Store` 引擎，不含 SQL 和驱动依赖。进程内闸门、租约令牌、续约、补偿与关闭在引擎里，读写经调用方实现的 `Backend` / `SessionBackend`；`leasestore/backendtest` 是后端的一致性测试。

## [0.65.0] - 2026-11-27

### 新增

- `management`：`Limits.KindWorkers`（`RunnerKind` → 槽数）在 `Workers` 之外为某类任务另留专用槽。该类任务先占专用槽，占满后溢出到共享槽；其他类型的任务不能占用。用于一类任务被另一类任务同步等待的宿主：等待方占满共享槽时，被等待的任务仍有槽可跑。
- `core/session`：可选接口 `Deleter`（`Delete(ctx, id)`）删除会话及其全部事件，会话不存在时同样成功；`MemoryStore` 与 `FileStore` 已实现，`sessiontest.Run` 对实现了它的 Store 追加删除用例。
- `management`：`Service.DeleteSession` 删除没有任务记录的 Session 及其会话日志与会话命令（授权动作 `session.delete`）。还有任务记录、待处理命令或未就绪的分叉时返回 `ErrManagementConflict`，日志后端未实现 `session.Deleter` 时返回 `ErrManagementUnsupported`。删除途中会话状态为新增的 `deleting`，失败后重复调用即可完成。
- `management`：`Limits.ActorWorkers` 限制同一 Actor（租户 + Subject）同时占用的共享槽数，超出的任务留在队列，其他 Actor 的任务照常启动；专用槽不计入。0 表示不限。
- `management`：`Limits.ActorPending` 限制同一 Actor 的未完成任务数，与 `MaxPending` 在提交时一并计数；超出时 `SubmitTask` 返回新增的 `ErrManagementActorBusy`（`httpapi` 为 429 `actor_busy`），其他 Actor 不受影响。0 表示不限。

## [0.64.1] - 2026-11-26

### 修复

- `llm/providers`：MiniMax（OpenAI 兼容协议）缺省把思维链以 `<think>…</think>` 内联在 `content` 中，此前 goagent 把它当作答案文本写进 `Content` 与 `Delta`，`ReasoningContent` 为空。现在 `NewMiniMaxWithOptions` 的每个 chat/completions 请求都带 `reasoning_split: true`，思维改由 `reasoning_content` 返回并写入 `ReasoningContent`；`Reasoning{Effort:"none"}` 关闭 thinking 时同样发送，不影响结果。多轮工具调用沿用把上一轮 `ReasoningContent` 作为 `reasoning_content` 回传的做法，MiniMax-M3 实测会读取。

## [0.64.0] - 2026-11-26

### 新增

- `builder`：`UserInput{Text, Images}`（或其指针）可作为 `ExecuteStream` 的输入，在用户消息上附带图片引用；引用写入历史与会话日志（`TurnStart.Images`），轮次身份为（文本、图片）。
- `builder`：`WithImageResolver(ImageResolver, ImagePolicy)` 只在出站模型请求里把图片引用解析为 URL，重放与模型缓存命中不调用；`ImageRequest.TurnAge` 按会话轮次计；`ErrImageUnavailable` 降级为占位文本，其他错误按请求错误处理；`ImagePolicy` 提供 `Identity`（进入缓存键）、`KeepRecentTurns`、`MaxImagesPerRequest` 与 `Placeholder`。没有 URL 且无法解析的图片在写日志前以 `CodeInvalidInput` 拒绝。
- `llm`：`ImagePart` 增加 `Ref`、`MIME`、`SHA256`；URL 为空的图片部件在各 Provider 出站前被拒绝。`OpenAIProvider` 与 MiniMax 声明视觉能力并发送图片，Kimi、SiliconFlow、Ollama 预设照常转发、是否接受取决于模型，Anthropic、原生 Gemini 与 DeepSeek 拒绝。
- `builder/contextpolicy`：`CompactionConfig.ImageTokens`（0 取 `constants.DefaultImageTokens`，1500）把图片计入压缩估算；摘要转写以 `[图片 <ref>]` 保留图片位置，摘要请求不携带图片。
- `management/adapters`：native 适配器把含 `images` 键的 JSON 对象任务输入严格解码为 `builder.UserInput`（图片项只允许 `ref`、`mime`、`sha256`，`ref` 必填，`url` 与未知键被拒）；其他输入行为不变。

### 文档

- `BUILDER_API_REFERENCE` 中英文新增「用户消息附带图片」一节。

## [0.63.1] - 2026-11-25

### 修复

- `llm/providers`：go-openai 升至 v1.44.0 后，OpenAI 兼容服务对流式请求回了 JSON、HTML 等非 SSE 内容时，仍报告“上游返回的不是 SSE 事件流”。v1.42.0 起 SDK 对这类响应只返回 `io.EOF`，此前升级会让它退化为 `unexpected EOF`，与连接中断无法区分；现在由 HTTP 层嗅探响应体首个非空行判定。空响应体与截断的 SSE 仍按 `unexpected EOF` 报告。
- `llm/providers`：OpenAI 推理模型此前无法使用：go-openai 在发送前就拒绝 `max_tokens` 与默认温度 0.7。现在按模型名改写请求，覆盖所有 OpenAI 兼容 Provider。`o1`/`o3`/`o4`/`gpt-5` 系列与 SDK 列出的 7 个 gpt-6 型号改发 `max_completion_tokens`。`o1`/`o3`/`o4`/`gpt-5` 不发 `temperature`、`top_p`；gpt-6 在推理强度不是 `none` 时同样不发。显式设置的温度与 `TopP` 对这些模型不再生效。gpt-6 开启推理时调用工具，SDK 返回 `ErrReasoningToolsRequireResponses`（须走 Responses API），请求不发出，且不可重试。
- `llm/providers`：Gemini 关闭 genai 默认开启的 `AutomaticContinuation`。以 `CONTINUATION` 结束的响应按未完成报错，与 `RetryOptions.Attempts=1` 一致（一次调用对应一次上游请求），不再在一次调用内追加计费请求，绕过请求预算与中断重发策略。

### 工程

- 依赖：go-openai v1.41.2 → v1.44.0，genai v1.77.0 → v1.79.1。genai v1.78.0 起不再在空候选（`"candidates":[null]`）上 panic，坏 JSON 帧返回 SDK 的解析错误，两种情况都在启动时或以 error 事件报出。genai 新增的自动续传已关闭，见“修复”。

## [0.63.0] - 2026-11-25

### 破坏性变更：删除弃用期已满的 API

以下 API 在 v0.56.0、v0.60.0 或 v0.62.0 标记弃用，弃用后均至少保留了一个次版本，主模块之外的 contrib、examples、harness、oncall-agent、k8s-agent 均未使用，本版删除。删除后核心模块不再依赖 `github.com/kart-io/logger`；`scripts/api-exposure.txt` 同步移除 `cache.Cache`、`cache.CacheStats`，`cache.Cache` 不再经稳定包暴露。

| 删除项 | 弃用版本 | 迁移 |
|---|---|---|
| `tools/middleware.WithCache`、`CachingConfig.Cache` | v0.62.0 | `WithResultCache(c)`、`CachingConfig{Store: c}`；任何 `cache.Cache` 都满足 `ResultCache` |
| `tools/middleware.WithLogger`、`WithCacheLogger`、`WithRateLimitLogger`，`CachingConfig.Logger`、`RateLimitConfig.Logger` | v0.56.0 | `WithContextLogger`、`WithCacheContextLogger`、`WithRateLimitContextLogger` 与 `ContextLogger` 字段，传 `*slog.Logger` |
| `core.Logger`、`core.NewLoggingCallback` | v0.56.0 | `core.NewContextLoggingCallback(logger, verbose)`，`*slog.Logger` 直接满足 `logging.Logger` |
| `llm/common.RetryConfig.MaxAttempts`（JSON `max_attempts`） | v0.60.0 | `Retries`：重试次数，不含首次尝试，`MaxAttempts: n` 改为 `Retries: n-1`；配置文件里的 `max_attempts` 不再生效 |
| `builder.AgentConfig.ResendInterruptedModel`、`AgentBuilder.WithInterruptedModelResend()` | v0.60.0 | `WithInterruptedModelResends(2)` 或 `InterruptedModelResends: 2`，记录相同的持久策略 |

## [0.62.3] - 2026-11-24

### 修复

- `llm/providers`：`NewMiniMaxWithOptions` 接受客户端级 `llm.WithReasoning` 默认值。此前单次请求可设推理，构造时却以“does not support explicit reasoning”拒绝同样的配置。
- `llm/common`：`ExecuteWithRetry` 不再读取环境变量 `GO_TEST_MODE` 与 context 键 `"test_retry_delay"`，重试延迟只取自 `RetryConfig`；此前在生产环境设置了 `GO_TEST_MODE=true` 的宿主进程，对限流 API 的退避会被压成约 10ms。

### 文档

- `docs/guides` 中 24 份原先只有中文的指南补齐英文主文件，中文版改名为 `_CN` 后缀，站内中文文档的链接同步指向 `_CN`。
- 修正指南与代码不符之处：`llm.WithTimeout` 未设置时不设超时（Ollama 同样）；内置 Provider 枚举为 9 个（含 `ProviderMiniMax`）；常量迁移表实为 47 项；插件指南不再提已删除的 Runnable 注册表。
- 16 个稳定包补齐中英文 README（`README.md` 与 `README_CN.md`）：builder/contextpolicy、core/budget、core/durable、core/logging、core/middleware、core/observe、core/state、core/usage、execution、llm/common、llm/providers、mcp/remote、tools/middleware、tools/policy、tools/spill、tools/toolargs。
- 修正指南：`read_context_result` 每页上限由 `ReadPageRunes` 决定，为 0 时一次读到末尾；`NewOllamaClientSimple` 未设超时即不设超时。

## [0.62.2] - 2026-11-24

### 安全

- `github.com/klauspost/compress` 由 v1.18.0 升到 v1.20.5，修复 GO-2026-6865（两块帧解码 panic）与 GO-2026-5841。`memory` 的状态快照编解码会调用受影响的 zstd 路径，构造的快照可使进程崩溃。
- `go.mod` 的 `toolchain` 由 go1.27.3 升到 go1.27.4，修复标准库 `net/http` 的 GO-2026-6859；HTTP 客户端、管理面 handler 与 MCP、A2A 适配都会调用受影响路径。`toolchain` 只约束本模块自身的构建，下游二进制须用 go1.27.4 及以上编译。

### 工程

- CI 的 Lint 任务新增 `govulncheck`：代码实际调用到的已知漏洞会使构建失败。

## [0.62.1] - 2026-11-24

### 修复

- `interfaces.Document.String()` 的内容预览改为截取前 50 个字符，此前按 50 字节截断，会把中文等多字节文本切成无效 UTF-8。

### 工程

- 补齐 `interfaces`（`Document`、`TokenUsage` 方法）与 `llm`（能力判定、`ProviderError.ErrorCode`、`ValidateReasoningRequest`、流式/嵌入/格式选项）的测试，门槛分别由 0、64 上调到 90、86。
- 在包内补测 `builder/contextpolicy` 的 `RecallTool`（原先只由 `builder` 的测试间接覆盖，不计入本包）与 `mcp/remote` 的续接参数校验，门槛分别由 77、78 上调到 87、85。
- `coverage-gates.txt` 新增 `不计` 标记：契约测试套件（`*/storetest`、`sessiontest`、`*test`）、`testing/*` 与 `scripts/*` 移出整体分母，只报告不判定；整体覆盖率由 82.9% 变为 86.2%，门槛 80→84。
- PR 上只由 `ci.yml` 跑一次全量 `-race` 测试与覆盖率门禁并发表覆盖率评论，`pr.yml` 只保留兼容检查与安全扫描，打标签不再重跑全量测试；gofmt 检查移入 `ci.yml` 的 Lint 任务。Codecov 上传改为仅在配置了 `CODECOV_TOKEN` 时执行（此前无令牌上传一直被拒绝），并只上传 `coverage.out`。

## [0.62.0] - 2026-11-24

### 破坏性变更：constants 清理后纳入稳定包

`constants` 加入 `scripts/stable-packages.txt`，此后受稳定承诺约束；导出标识符改为英文 godoc。纳入前删除主模块与 contrib、examples、harness、oncall-agent 中都没有引用的 12 个常量：`RoleObservation`、`RoleFunctionCall`、`RoleHuman`、`KeyValue`、`Basic`、`ToolTypeFunction`、`MaxIdleConns`、`IdleConnTimeout`、`DefaultFrequencyPenalty`、`DefaultPresencePenalty`、`StatusFailed`、`StatusCompleted`。

迁移：改用原字面值（如 `constants.StatusFailed` 改为 `"failed"`、`constants.IdleConnTimeout` 改为 `90 * time.Second`）。

### 缓存契约迁入 interfaces（PR 需加 `breaking-change` 标签）

- 新增稳定接口 `interfaces.ByteCache`、`interfaces.TaggedCache`，S1/S2 一致性契约随之迁入。`cache.Bytes`、`cache.Tagged` 改为它们的别名，`builder.ModelCache.Cache` 的字面类型改为 `interfaces.ByteCache`。
- 类型完全相同，调用方与 contrib `cache/redis` 无需改动；`apidiff` 把命名类型改别名报为不兼容，属误报。

### 弃用

- `tools/middleware`：`WithCache` 与 `CachingConfig.Cache` 弃用，改用 `WithResultCache` 与 `CachingConfig.Store`。新接口 `ResultCache` 只含 `Get`/`Set`，任意 `cache.Cache` 都满足；两者都设置时 `Store` 优先。迁移：`WithCache(c)` 改为 `WithResultCache(c)`。

### 工程

- API 稳定性政策新增“传递暴露”：稳定包导出 API 引用的实验包类型按 `full`/`identity`/`alias` 三种模式冻结，登记在 `scripts/api-exposure.txt`，见 [API_STABILITY](docs/API_STABILITY_CN.md#传递暴露)。
- 新增 `scripts/exposurecheck`（嵌套模块，依赖 `golang.org/x/tools`，主模块不新增依赖），由 `check_api_compat.sh` 调用，补上 `apidiff` 看不到的实验接口新增方法、实验函数类型改签名、别名改指向与标准库类型互换；`make test-exposurecheck` 验证工具与登记表。
- 覆盖率门槛改由 `scripts/coverage-gates.txt` 声明，每个稳定包必须有门槛。包门槛改为精确匹配、不含子包，并按实测值收紧：整体 75→80，`builder` 75→89、`core/durable` 70→82、`core/budget` 75→87、`workflow` 75→84，其余稳定包首次设门槛；`-` 表示目标不得含可执行语句。PR 覆盖率评论改为读取检查生成的摘要表。

## [0.61.0] - 2026-11-23

### 记忆可靠性与引用装配

- 新增可选后台维护预算及逐物理请求准入，派生工作持久记录进度、技术重试与预算阻塞；新窗口不重置技术失败。
- 新增可选 `ContextLayout` 和无正文的 `ExplainSnapshot`；nil布局保持原有身份。零工具Agent新增引用化自动召回，旧轮次保持原请求意图。
- Memory写入格式升级 `/4`，可读 `/2`、`/3`。须停止旧写者后整体升级；回退恢复兼容备份并重放删除日志，不能只换旧二进制。详见[升级与恢复](docs/guides/MEMORY_RUNTIME_CN.md)。

### 修复

- `builder.AsRunnable` 在取消或消费者退出后等待事件生产者完成持久化与清理，避免调用已结束仍写入调用方日志存储。

## [0.60.1] - 2026-11-23

### 破坏性变更：远程入口要求配置任务预算

`Config.DefaultTaskBudget` 改为零值不限后，远程调用方（客户端提交的预算会被丢弃）默认就能提交模型请求、工具调用与时长都不受限的任务。`httpapi.New`、`a2a.New`、`mcpserver.New`/`NewHTTPHandler`（经 `protocol.New`）现在在 `DefaultTaskBudget` 为零值时返回 `ErrManagementInvalid`。

迁移：为 `Config.DefaultTaskBudget` 设置上限，要保持升级前的远程默认值传 `TaskBudget{MaxModelRequests: 100, MaxToolCalls: 1000, MaxAgentCalls: 1000, Timeout: 24*time.Hour}`；确需远程任务不限时设置 `Config.UnlimitedRemoteTaskBudget = true`。自建远程入口在构造时调用新增的 `Service.ValidateRemoteTaskBudget()`。

### 新增

- `builder`：带工具的 Agent 既未设置 `MaxIterations`、`Timeout`，ctx 也没有截止时间或预算时，首次执行回合经 `WithLogger`（未设置时为 `slog.Default()`）写一条警告，每个 Agent 一次；行为不变。

## [0.60.0] - 2026-11-20

### 破坏性变更：限额改由调用方配置

限额是宿主策略，框架写死后宿主无法表达“不限”或自己的约束（例如推理模型被 2000 token 截断、接入工具后第 10 轮被悄悄去工具、10000 行扫描静默漏掉审批与清理对象）。本版本按三类语义统一处理（PR 需加 `breaking-change` 标签）：

- **限额类**（次数上限、预算、迭代、超时、并发、分页、保留期、截断）：不配置或 0 = 不限制，负数报错。原先“0 = 用默认值”的字段直接改语义。
- **重试类**（模型请求恢复、中断重发、Embed 重试）：0 = 不重试，字段表示首次之后的重试/重发次数。
- **必需值与防滥用上限**（worker 数、轮询间隔、落盘超时、Anthropic `max_tokens`、入站请求大小、http/shell/skill 大小与深度）：0 = 合理默认，负数报错；防滥用上限另有显式“不限”常量。

不变（已持久化的协议值）：`tools.DispatchConfig.MaxAttempts` 默认 3、`RunnableToolConfig.MaxAttempts`/`multiagent.Member.MaxAttempts` 默认 3（写入日志、重放时校验，改默认会让升级前的等待中调用报 attempt policy changed）、durable 中断重放 3 次、去重窗口 256；执行闸门容量 1、单 worker 槽与全局 advisory lock（见 [management 已知限制](management/README.md#已知限制)）。`scripts/check_api_compat.sh` 相对 v0.59.2 无签名不兼容；变化全部是语义变化。

迁移表（字段 → 旧默认 → 新语义 → 要保持旧行为应传的值）：

| 字段 | 旧默认 | 新语义 | 保持旧行为 |
| --- | --- | --- | --- |
| `budget.Config.MaxAgentCalls` | 0 → 1000 | 0 = 不限 | `constants.DefaultMaxAgentCalls`（1000）；**在途账本必须传**，否则配置变化被拒绝 |
| `budget.Config.MaxModelRequests` | 0 报错（须 ≥1） | 0 = 不限，`Remaining` 返回 `BudgetUnlimited` | 原值 |
| `budget` 用量回调超时 | 固定 5s | `budget.WithUsageHookTimeout(ctx, d)`，0 = `constants.DefaultUsageHookTimeout`（5s），负数报错 | 不传 |
| `management.Config.Limits` | 全零 → 旧默认；部分设置时每个字段都必须为正 | 每个字段独立解释，见 [management 限额配置](management/README.md#限额配置) | `management.DefaultLimits()` |
| `Limits.MaxPageSize` | 200（且不得超过 200） | 0 = 不限；去掉 200 上限 | 200 |
| `Limits.MaxInputBytes` / `MaxOutputBytes` | 1 MiB / 4 MiB | 0 = 不限 | `1<<20` / `4<<20` |
| `Limits.MaxPending` | 10000 | 0 = 不限；有值时按租户分页计数 | 10000 |
| `Limits.IdempotencyRetention` / `TaskRetention` / `AuditRetention` | 30d / 90d / 180d | 0 = 永不清理（幂等记录 `ExpiresAt` 写零值） | `30*24h` / `90*24h` / `180*24h` |
| `Limits.DeliveryTimeout`（新） | 固定 5s | 0 = 只受 ctx 约束 | `5*time.Second` |
| `Limits.Workers`、`PollInterval`、`OutboxPollInterval`、`PersistTimeout`、`DeliveryBackoffMax`、`BuildRetryDelay`（后五个新增） | 4 / 20ms / 100ms / 5s / 256s / 1s | 必需值：0 = `constants.DefaultManagement*`，负数报错 | 不传 |
| 任务预算（`SubmitTaskRequest.Budget`、`Config.DefaultTaskBudget`，新） | 固定 100 次模型请求、1000 次工具调用、1000 次智能体调用、24h | 0 = 不限；计入幂等哈希，以 `management/v2` 持久化；v1 任务解码时补 `MaxAgentCalls=1000`；`SubmitTaskRequest.Budget` 只对进程内调用生效，httpapi `POST /v1/tasks` 丢弃请求体中的 `budget`，远程任务一律用 `DefaultTaskBudget` | `TaskBudget{MaxModelRequests: 100, MaxToolCalls: 1000, MaxAgentCalls: 1000, Timeout: 24*time.Hour}` |
| `httpapi`/`a2a`/`mcpserver` `MaxInputBytes` | 0 → 1 MiB，且不得超过 1 MiB | 防滥用上限：0 = `constants.DefaultManagementMaxRequestBytes`，`UnlimitedRequestBytes` 不限，可超过 1 MiB；mcpserver 工具参数同受此上限 | 不传 |
| `Store.List` / `History` 的 `limit` | 未写明 | 0 = 不限，由调用方分页；`management/storetest.RunListConformance` 校验 | 自定义 Store 跑一致性测试 |
| `builder` `MaxIterations` | 0 → 10 | 0 = 不限；“最后一轮去工具”只在设置上限时生效 | `WithMaxIterations(10)` |
| `builder` `Timeout` | 0 → 5min | 0 = 回合不限时 | `WithTimeout(5*time.Minute)` |
| `WithRequestError(maxRecoveries, ...)`、`plugin` `MaxRecoveries` | 0 → 3 | 0 = 不恢复；`WithCompaction` 的溢出后压缩重试同样计入，不再隐式开启 3 次 | `WithRequestError(3, hooks...)` |
| `WithInterruptedModelResend()` | 最多发送 3 次 | 弃用，行为不变；新增 `WithInterruptedModelResends(n)`，n 为重发次数，0 = 不重发 | `WithInterruptedModelResends(2)` |
| `WithPersistTimeout(d)`（新） | 固定 5s | 必需值：0 = 5s，负数报错 | 不传 |
| `RetrievalConfig.MaxDocuments` / `MaxContextRunes` | 0 → 4 / 12000 | 0 = 不限 | `RetrievalConfig{MaxDocuments: 4, MaxContextRunes: 12000}`（`NewRAGAgent` 仍用此值） |
| `contextpolicy.CompactionConfig.MaxTokens` | 0 → 100000 | 0 = 不主动压缩（溢出恢复仍压缩），此时 `KeepTokens` 必填 | `100000` |
| `CompactionConfig.MaxRenderedRunes`（新） | 固定 4000 | 0 = 摘要请求不截断单条消息 | `4000` |
| `contextpolicy.OffloadConfig.ReadPageRunes` | 0 → 1024，最大 16384 | 0 = 一页返回剩余全部；去掉 16384 上限 | `1024` |
| recall_history 上限 | 固定 100 条、每条截断 | `NewRecallToolConfig(store, RecallConfig{MaxLimit, MaxRunes})`，0 = 不限；`NewRecallTool` 保留原上限 | 继续用 `NewRecallTool` |
| 快捷构造（`NewChatAgent`、`NewRAGAgent` 等） | 10 轮 / 5min | 不变，显式套用旧值 | — |
| `tools.DispatchConfig.MaxConcurrency` | 0 → 4 | 0 = 不限 | `constants.DefaultDispatcherConcurrency`（4） |
| `tools.DispatchConfig.Timeout` | 0 → 30s | 0 = 不设截止时间；`DispatchTimeoutProvider` 返回 0 仍沿用 Dispatcher 超时 | `constants.DefaultToolTimeout`（30s） |
| `tools.Pipeline.ApprovalTimeout` | 0 → 10min | 0 = 只受 ctx 约束，负数在 `NewDispatcher` 报错 | `constants.DefaultApprovalTimeout` |
| `tools.RunnableToolConfig.MaxAttempts`（新）、`multiagent.Member.MaxAttempts`（新） | Resumable 时固定 3 次 | 已持久化的协议值，默认不变：总尝试次数（同 `DispatchConfig.MaxAttempts`），0 = 3，1 = 中断后不重入，负数报错 | 无需改动 |
| `tools.RunnableToolConfig.MaxDepth` | 0 → 8 | 防滥用上限：0 = `constants.DefaultRunnableToolMaxDepth`，新增 `UnlimitedRunnableDepth`，其他负数报错 | 不传 |
| `tools/http` 响应体、重定向 | 固定 10 MiB / 10 次 | 防滥用上限：`WithMaxResponseBytes`、`WithMaxRedirects`，0 = `constants.DefaultAPIToolMaxResponseBytes` / `DefaultAPIToolMaxRedirects`，`http.Unlimited` 不限 | 不传 |
| `tools/shell` 输出 | 固定 1 MiB | 防滥用上限：`WithMaxOutputBytes`，0 = `constants.DefaultShellMaxOutputBytes`，`shell.UnlimitedOutput` 不限 | 不传 |
| `tools/spill` 预览、单行截断、读取行数 | 固定 1500 / 2000 / 2000 | `spill.NewWithConfig(dir, Config{...})`，0 = 不截断 / 读到末尾；`spill.New` 保留旧预设 | 继续用 `spill.New` |
| `tools/middleware` 缓存 TTL / 容量 | 5min / 10000 | 0 = 不过期 / 不限；新增 `WithCacheMaxEntries` | `WithTTL(5*time.Minute)`、`WithCacheMaxEntries(constants.DefaultMiddlewareCacheCapacity)` |
| `cache.NewSimpleCache(ttl)` | ttl ≤ 0 → 5min | 0 = 不过期（清理每分钟一次）；`DefaultCacheConfig` 仍为 5min | `5*time.Minute` |
| `llm` `MaxTokens`（`DefaultClientConfig`、`DefaultLLMOptions`、`WithMaxTokens(0)`） | 发送 2000，provider 兜底 1000 | 0 = 不发送 `max_tokens` | `llm.WithMaxTokens(2000)` |
| Anthropic `max_tokens` | 2000 | 必需值：0 = `constants.DefaultClientMaxTokens`（2000），负数构造时报错 | 不传 |
| `llm` `Timeout` | 0 → 60s（provider 内 30s，Ollama 120s） | 0 = 不限时（Gemini 以 ctx 计时） | `llm.WithTimeout(60*time.Second)` |
| `common.RetryConfig` | `MaxAttempts` 0 → 3 | 新增 `Retries`（0 = 不重试）；`MaxAttempts` 弃用，> 0 时保留原义（负数仍为 3 次）；两者都 > 0 报错。**`MaxAttempts` 与 `Retries` 都为 0 时不再重试**（原先是 3 次尝试） | 继续只设 `MaxAttempts: 3`，或 `Retries: 2` |
| DeepSeek `Embed` 重试 | 固定 3 次尝试 | 新增 `WithEmbeddingRetries(n)`，0 = 不重试 | `llm.WithEmbeddingRetries(2)` |
| `core` `Batch` 并发（`BaseRunnable`、`RunnablePipe`、`RunnableSequence`） | 10 | 0 = 不限 | 设置 `MaxConcurrency: 10` |
| `core/flow` `AsRunnable` 条目上限 | 0 → 1024 | 0 = 不限 | `MaxItems: 1024` |

仓库内 `examples/` 中依赖客户端默认值的构造调用（含注释掉的参考代码与打印出的示例片段）已显式传入旧值（`llm.WithTimeout(60*time.Second)`，Ollama 为 120s；`llm.WithMaxTokens(2000)`，Anthropic 除外），原先调用 `NewOllamaClientSimple` 的位置改用 `NewOllamaWithOptions`，行为不变。`NewOllamaClientSimple` 只设置模型，不再带超时与 max_tokens，需要时改用 `NewOllamaWithOptions`。

外部仓库：goagent-harness、goagent-examples 依赖上述默认值的调用方须显式传入（随本版本发布跟进），contrib 的 pgstore 需跑 `storetest.RunListConformance` 并去掉 10001 行上限。

### 破坏性变更：Dispatcher 工具的并发声明跟随内层工具

`Dispatcher.Tools` 返回的包装工具此前一律声明 `SupportsConcurrentCalls() == true`，Builder 因此把写工具（shell、HTTP 写请求、业务写操作）与只读工具并行派发；同一轮的多个结果未知调用只能整体核对。现在包装工具只转述内层工具的声明，未声明的工具串行执行，串行轮次在第一个错误处停止。

迁移：可安全并发的工具实现 `SupportsConcurrentCalls() bool { return true }`。本版本为以下只读工具加了声明：`tools/compute` 的 `CalculatorTool` 与 `AdvancedCalculatorTool`（纯计算）、`contextpolicy` 的 recall 工具（只读会话日志）、`contextpolicy` 的 Offload 读取工具（加锁只读）、`tools/skill` 的加载工具（读写锁保护的目录只读）。子流程工具无法再包一层（会丢掉超时与持久策略），改用新增的 `tools.RunnableToolConfig.ConcurrentCalls` 与 `multiagent.Member.ConcurrentCalls` 声明，默认 false：需要成员或子调查同轮并行的 Supervisor 须显式打开。`tools/middleware.WrappedTool` 转发内层工具的声明。

### 新增

- `management/adapters`：原生运行时声明 `Capabilities.Reconcile`。结果未知或崩溃后尝试次数用尽的工具调用进入 attention，`Task.Operations` 列出这些调用（`tool/` 前缀、带 `ParentKey`）；宿主以 `ResumeTask{ReconciliationRef}` 续跑，`Reconcile` 要求恰好覆盖本轮未决调用（否则 `ErrManagementConflict`），结论统一适用：`applied` 取工具 `Reconcile` 的成功结果，取不到时为固定说明文字；`not_applied` 记为业务拒绝，不重跑。模型请求中断引起的 attention 没有 `Operations`，只能取消。见 [management 原生运行时的核对](management/README.md#原生运行时的核对)。
- `tools`：新增 `Reconciliation` 与 `WithReconciliation(ctx, r)`，Dispatcher 据此为列出的中断调用定案；新增 `DurableCallPolicyProvider`，工具可按校验后的参数声明单次调用的持久策略（结果只能取决于参数）。
- `core/durable`：新增 `errors.ErrEffectUnknown` 哨兵，运行函数返回 wrap 它的错误时记录为 `failed`/`effect_unknown`，按中断处理并返回 `*OperationError`；`OperationRecord` 与 `OperationError` 新增 `ParentKey`（升级前的记录为空）。内层操作需要宿主处理时外层记录保持 pending（`nested_attention`），不消耗尝试次数，恢复时重新进入内层。
- `management/adapters`：原生运行时审批等待的 `Wait.Info` 新增 `arguments`（工具调用参数）。
- `core/durable`：内层操作需要宿主处理时，外层记录无论是否 `Resumable` 都会在续跑时重新进入（只回放内层），不消耗尝试次数；`ParentKey` 序列化为 `parent_key`。
- `management`：`Task.Operations` 为历史记录，核对成功后不清空。
- `skills`（非破坏）：新增 `DiscoverFS(ctx, fsys, source, opts)`，可从 `embed.FS`、`os.Root.FS()` 等通用 `fs.FS` 发现技能，符号链接是否跟随由传入的 `fs.FS` 决定；新增 `DiscoverWithOptions` 与 `DiscoverOptions`（`MaxFileBytes`、`MaxTotalBytes`、`MaxFiles`、`MaxDescription`、`MaxDepth`，0 为默认，`skills.Unlimited` 为不限，其他负数报错），`Discover` 行为不变；新增 `Catalog.Select(names...)`（子目录与父目录共享句柄，仅父目录 `Close` 释放）与 `Catalog.Prompt()`（按名称排序列出 `name: description`，跳过 `DisableModelInvocation`）。

### 行为变化

- `management/adapters`：默认策略（`MaxAttempts` 3）的工具在原生运行时崩溃后由续跑的任务重新执行，此前本轮有 pending 或已取消的工具记录时 `Inspect` 直接返回 attention（`unconfirmed_tool`）。只在声明 `{MaxAttempts: 1}` 且工具自身 `Reconcile` 查不到结果时才进入 attention。崩溃后行为变化的工具：
  - 改为自动重跑（未声明策略，读或幂等）：`memory_search`、`tools/search` 的搜索工具、`tools/spill` 的 `read_spill`、`tools/compute` 计算器、`tools/skill` 的加载工具、`contextpolicy` 的 recall 与 Offload 读取工具、GET/HEAD 的 `tools/http`、`Resumable` 的 RunnableTool 与 Supervisor 成员，以及所有未声明策略的 `FunctionTool`/`BaseTool` 与自定义工具。**有副作用的自定义工具须声明 `DurableOperationPolicy() {MaxAttempts: 1}`（或按参数实现 `DurableCallPolicyProvider`），否则崩溃后会重复执行。**
  - 只执行一次、中断后交宿主核对：`tools/shell`、非 GET/HEAD 的 `tools/http`、`memory_save`/`memory_replace`/`memory_forget`（本版本新声明），以及已声明 `MaxAttempts: 1` 的 `a2a/remote`、非 `Resumable` 的 RunnableTool 与 Supervisor 成员（子智能体内层未决时核对作用于内层记录）。
  - `mcp/remote`：工具本身按默认策略重跑，但内层远程调用 `mcp/call/N` 只执行一次，中断后产生没有 `Operations` 的 attention，只能取消。
  - 可中断工具（`InterruptibleTool`）：仍为 `Resumable`、`MaxAttempts: 1`，崩溃留下的 pending 交宿主处理。
- `tools/shell`：命令一律只执行一次（`MaxAttempts` 1），中断后不再重跑，直接交宿主核对。`tools/http`：GET/HEAD 以外的方法只执行一次，GET/HEAD 仍按默认策略。升级前已写入日志、仍在等待中的此类调用会因持久策略变化（3 → 1）报 attempt policy changed。
- `management`：Attention 任务没有已接纳的恢复命令时，`CancelTask` 直接转为 `canceled`（保留 `ErrorKind` 与 `Operations`），此前被拒绝。被取消的轮次在下一轮整轮遮蔽，模型看不到。
- `management`：所有终态路径（直接取消 Queued/WaitingApproval/Attention、认领时取消、worker 收尾、构建阻塞时取消）都在同一事务内释放会话、作废待决审批并写恰好一条 `task.<state>` 投递；此前直接取消与认领时取消不写投递。
- `management`：投递器保存结果失败时经 `Config.Report`（`outbox_save`）上报并按 `DeliveryBackoffMax` 封顶的指数退避重试，不再退出 `Run`；接收端 panic 计为一次投递失败。投递重试仍无次数上限、无死信。
- `builder`：并行轮次中第一个失败是 attention 时，返回所有 attention 错误的合并，宿主能一次拿到全部未决调用。

## [0.59.2] - 2026-11-20

### 提交

本版本发布时 CHANGELOG 未记录条目，以下为发布提交：

- fix(management): 执行锁被旧租约占用时重排任务而非判失败

## [0.59.1] - 2026-11-20

### 提交

本版本发布时 CHANGELOG 未记录条目，以下为发布提交：

- fix(management): 取消运行时以 ctx.Err() 为准，任务记为已取消

## [0.59.0] - 2026-11-19

### 提交

本版本发布时 CHANGELOG 未记录条目，以下为发布提交：

- feat(management): 公开内存存储供宿主测试使用
- feat(management): 向原生宿主暴露实时 Agent 事件

## [0.58.0] - 2026-11-19

### 新增

- `llm`：OpenAI 兼容流式请求（含 DeepSeek）固定发送 `stream_options.include_usage`，one-api、未开 `drop_params` 的 LiteLLM 等严格网关会拒绝该字段。新增 `WithStreamUsage(enabled)` 与 `LLMOptions.DisableStreamUsage`，传 `false` 时不再发送 `stream_options`（此时流通常不带用量）；默认仍发送，`common.ConfigToOptions` 同步透传。

### 修复

- `llm/providers`：DeepSeek 显式推理配置此前一律返回 `CodeInvalidConfig`，调用方无法关闭思考。现在推理强度为 `none` 时发送 `thinking: {"type":"disabled"}`（覆盖 `Complete`、`CompleteStream` 与 `CompleteToolsStream`，不发送 `reasoning_effort`）；其余强度与 thinking budget 仍返回 `CodeInvalidConfig`，未配置推理时请求不变。

## [0.57.1] - 2026-11-19

### 修复

- `llm/providers`：MiniMax 的 OpenAI 兼容视觉接口只读 `max_completion_tokens`、忽略 `max_tokens`，带图片（`Message.Images`）的请求输出上限此前静默失效。现在 MiniMax 预设在请求含图片时改发 `max_completion_tokens`（不再发 `max_tokens`），覆盖 `Complete`、`CompleteStream` 与 `CompleteToolsStream`；纯文本请求与其他提供方不变。

## [0.57.0] - 2026-11-19

### 新增

- `llm`：新增 `WithHTTPClient(*http.Client)` 与 `LLMOptions.HTTPClient`，OpenAI 兼容族、DeepSeek、Anthropic、Gemini 的请求改走注入客户端的 `Transport`（为空时仍用 `http.DefaultTransport`）并沿用其 `CheckRedirect`，宿主据此接入出站安全策略（如 SSRF 防护）。超时与自定义请求头照常生效，`Timeout` 与 `Jar` 被忽略；注入客户端的配置不进入 `utils/httpclient` 的客户端缓存，每次新建。`common.ConfigToOptions` 同步透传该字段。
- `llm`：`Message` 新增 `Images []ImagePart`（`ImagePart.URL` 为 https 地址或 `data:` URI）。OpenAI 兼容族把文本与图片按多段内容发送；**行为变化**：Anthropic 与 Gemini 遇到带图片的消息返回 `CodeInvalidInput` 错误（`images not supported`），不再静默丢弃图片。
- `llm/providers`：新增 MiniMax 预设 `NewMiniMaxWithOptions`（`constants.ProviderMiniMax`，环境变量 `MINIMAX_API_KEY`/`MINIMAX_BASE_URL`/`MINIMAX_MODEL`，默认模型 `minimax-m2.7`），走 OpenAI 兼容协议，支持视觉与原生工具流。推理强度为 `none` 时，M3 系列改发 `thinking: {"type":"disabled"}`，M2.x 不接受该开关，`none` 被忽略（两者都不再发送 `reasoning_effort`）。
- `llm`：新增批量 embedding：`BatchEmbeddingClient.EmbedBatch(ctx, texts)` 一次请求返回按输入顺序排列的向量，`AsBatchEmbedder(client)` 在客户端无 embedding 能力或未实现时返回 nil；OpenAI 兼容族与 Gemini 已实现，`Embed` 改为经 `EmbedBatch` 处理单条。空列表、空文本、返回数量或索引不符均返回错误。新增 `WithEmbeddingDimensions(n)`（OpenAI 兼容族与 Gemini 的输出维度，0 不发送，负数在构造时报错），`ConfigToOptions` 同步透传 `EmbeddingDimensions`。

## [0.56.0] - 2026-11-19

### 新增

- `core/session`：新增 `Validate(events)` 与 `errors.ErrSessionInvalidLog`，校验会话日志的结构不变式（序号连续、已知类型可解码且消息角色相符、轮次开始与结束交替、中止轮次恰好撤销本轮、`Surface` 只出现在改写/退回/中止轮次上且只覆盖之前的事件），防止自定义 Store、Fork 或手写事件让推导出的历史悄悄变形。未知事件类型放行（不能带 `Surface`）；`sessiontest.Run` 对自定义 Store 读回的完整日志执行校验；Builder 不在每轮调用。`management.ForkSession` 在复制前校验源日志前缀，**行为变化**：只写 `turn/end` 而没有对应 `turn/start` 的自定义运行器，其会话不能再 Fork（返回 `ErrManagementInvalid`），须按 Builder 的格式写出完整轮次。
- 日志接口：新增稳定包 `core/logging`，定义与 `*slog.Logger` 方法签名一致的 `Logger`（`DebugContext`/`InfoContext`/`WarnContext`/`ErrorContext`），`*slog.Logger` 与 `*slogx.Logger` 可直接传入，库本身不依赖 slogx；`Default()` 每次调用读取 `slog.Default()` 并把来源记为调用方，`Discard()` 丢弃全部记录。`core/observe` 新增 `NewLogObserver`（每个事件写一条结构化记录，只含元数据、不带来源位置，不含输入输出与供应商错误文本；执行失败与 panic 为 Error，其他失败与模型重试为 Warn，结束、重放、等待为 Info，其余为 Debug）与 `AddObserver`（与已绑定观察者并存，各自隔离 panic）。`builder` 新增 `WithLogger`，把运行生命周期写入日志，Builder 的警告、回调失败与 `WithVerbose` 输出也写入它；嵌套 Agent 只由最外层记录。`core` 新增 `NewContextLoggingCallback`，`tools/middleware` 新增 `WithContextLogger`、`WithCacheContextLogger`、`WithRateLimitContextLogger`。接入 slogx（建议 v0.2.2 及以上）见 [宿主集成指南](docs/guides/HOST_INTEGRATION_CN.md#日志)。
- `builder`：`WithTools` 注册的普通工具此前不发 tool 观测事件（只有 Dispatcher 派发的工具发），宿主观察者与日志都看不到这类工具调用。现在 Builder 为它们发出 `tool_start`、`tool_end`、`tool_error`（panic 记为 `panic` 类别，照常上抛）。新增 `interfaces.ObservedCallTool`：`Dispatcher.Tools` 声明自己发出这些事件，Builder 不再重复；包装 Dispatcher 工具的包装器须转发它，否则每次调用记两次。

### 弃用

- `core.Logger`、`core.NewLoggingCallback`，`tools/middleware` 的 `WithLogger`、`WithCacheLogger`、`WithRateLimitLogger` 及 `CachingMiddleware.Logger`、`RateLimitMiddleware.Logger` 字段：改用 `core/logging.Logger` 及上述 `*ContextLogger` 替代。`kart-io/logger` 依赖在这些 API 删除后移除。

### 行为变化

- `tools/middleware.NewLoggingMiddleware()` 未传日志时不再自建 kart-io/logger 的 JSON 标准输出日志器，改写入 `slog.Default()`；`WithContextLogger(nil)` 关闭日志。`core/middleware.NewLoggingMiddleware(nil)` 由 `fmt.Println` 写标准输出改为 `slog.Default()` 的 Info 记录。Builder 的模型缓存警告与 `OnError` 回调失败改走 `WithLogger`（未设置时为 `slog.Default()`），回调失败不再写 stderr。缓存与限流中间件经已弃用字段写 kart-io/logger 时改用 `Debugw`/`Warnw` 键值形式。

### 修复

- `core/session`：推导活动事件（`Derive`、`DeriveMessages`、`Active`、`LastState`、`Archived`）时，每遇到一个中止轮次或退回都把当前整个视图克隆为检查点，分配随日志长度平方增长；Builder 每轮开启要推导两次。按每 10 轮一次中止的客服日志实测，5000 个事件每次推导分配 17MB，20000 个事件 260MB、51ms。现在视图记为保留序号的区间，检查点只复制区间，同样日志降为 0.54MB 与 3.7MB、0.8ms，结果与原实现一致（随机日志差分测试）。
- `tools`：管线钩子拿到的 `Call.Args` 与工具执行参数是同一个 map，审批人、PreHook、Guard、Around 改写它会让工具执行与审批过的参数不同的调用（批准 `ls`，实际执行改写后的命令）。现在 Dispatcher 在准入结束和工具体执行前比对参数，被改写即返回 `CodeInvalidOutput`，工具不执行。**行为变化**：此前静默生效的原地改写现在会报错；需要改参数的钩子请改用 `PreSubstitute`，替代调用会重新校验、授权并经过准入。

## [0.55.4] - 2026-11-18

### 新增

- API 稳定性政策：`scripts/stable-packages.txt` 列出承诺兼容的稳定包（builder、core 执行子包、workflow、llm、tools 治理子包、interfaces、errors、execution、mcp/remote），其余为实验性。稳定包的破坏性变更须先弃用并至少保留一个次版本；`scripts/check_api_compat.sh` 用 apidiff 与最近 tag 比较，PR 流水线中稳定包出现不兼容变更即失败，`breaking-change` 标签可放行。见 [API 稳定性政策](docs/API_STABILITY_CN.md)。
- 稳定包的包注释与导出声明的 godoc 改为英文，补齐 `builder`、`core`、`core/middleware`、`llm`、`llm/common`、`llm/providers`、`tools`、`tools/middleware` 缺失或被文件注释占用的包文档；实现注释与错误信息保持中文。

### 文档

- 面向用户的 13 篇入门/编排/接入指南、`docs/README.md` 索引与稳定包 README（`builder`、`core`、`core/session`、`core/durable/migrate`、`errors`、`interfaces`、`llm`、`tools`、`workflow`）改为英文主文件，中文版移至同目录 `_CN.md`。翻译时按代码订正了失实内容：Builder 默认值（`MaxTokens`、`Temperature` 默认不设置）、已删除的 `WithMemory`、迁到 `errors` 包的哨兵错误名、错误码数量（65）、`interfaces.ToolInput` 不存在的 `Context` 字段，以及 `ToolStreamClient` 实现方漏列的 Anthropic。
- 全量核对现行文档与代码（132 份），修正约 80 处失实：已删除 API 的残留引用（`WithMemory`、`MemoryManager`、`ToolInput.Context`、`NewCachedTool`、`core/checkpoint`、parsers 常量等）、迁到 `errors` 包后的哨兵短名、中间件错误流程与持久重跑判定、工具缓存作用域、Handle 输入持久化、Provider 列表漏 Anthropic、过时的发布状态，以及索引与文件表的遗漏。`workflow/refund` 存储缺失记录应返回 `errors.ErrRefundNotFound`。`llm.WithResponseFormat` 目前无内置 Provider 读取，文档已如实说明。

### 修复

- `llm/providers`：`llm.WithResponseFormat` / `WithJSONResponse` 自 `llm.Client` 收敛为流式接口后不再生效，所有提供方都不发送该设置，模型照常返回带说明文字的非 JSON 回复。现在 OpenAI 兼容提供方（含 DeepSeek、Kimi、SiliconFlow、Ollama）发送 `response_format`，Gemini 设置 `responseMimeType`（不支持的类型返回 `CodeInvalidInput`），Anthropic 没有 JSON 模式，构造时对非 `text` 返回 `CodeInvalidInput`。新增离线示例 `examples/llm/json-response`。

## [0.55.3] - 2026-11-18

### 提交

本版本发布时 CHANGELOG 未记录条目，以下为发布提交：

- fix(memory): memory_replace 只在用户表示信息已变化或记录有误时使用

## [0.55.2] - 2026-11-18

### 提交

本版本发布时 CHANGELOG 未记录条目，以下为发布提交：

- fix(memory): 召回块与 memory_search 显示到秒的生效时间

## [0.55.1] - 2026-11-17

### 提交

本版本发布时 CHANGELOG 未记录条目，以下为发布提交：

- fix(examples/memory): 隔离演示覆盖 memory_replace 工具

## [0.55.0] - 2026-11-17

### 新增

- `memory`：新增长期记忆工具 `memory_replace(id, content, ...)`。模型更正已有记忆时，新记录与旧记录的失效在同一提交中完成：旧记录以 `superseded` 失效、`SupersededBy` 指向新记录，新记录继承旧记录的 `Pinned`，与后台整理的取代一致。此前模型只能先 `memory_forget` 再 `memory_save`，钉住的核心记忆改写后不再钉住。旧记录不存在返回 `CodeStoreNotFound`，已失效返回 `CodeConflict`，均不写入新记录；抽取时与其他记忆工具一样跳过它的调用与结果。没有给 `memory_save` 加参数：真实客服示例中，DeepSeek 在 `memory_save` 多一个可选参数后把工具调用以 DSML 文本输出的比例由 1/16 升到 15/24。

### 修复

- `management`：`Worker.Run` 在认领槽位途中被取消时可能泄漏槽位。服务端已提交认领，本端却只拿到 `context canceled`，没有释放，之后的实例一直报"执行宿主已被占用"。现在认领与释放一样，不随调用方取消，最长 5 秒。
- `memory`：后台整理合并或否定钉住的记录时，取代它的新记录不再钉住，核心记忆随之从 `Pinned` 与每轮召回块中消失。现在取代者继承被取代记录的 `Pinned`。
- `llm/providers`：DeepSeek 偶尔不返回 tool_calls，而把工具调用以 `<｜DSML｜…>` 标记写进正文，工具不执行，标记文本却成为答案。现在 `CompleteToolsStream` 会暂存这段正文，正常结束时若整段是合法调用块、工具名都在本轮声明内，就还原为 `ToolCalls`，否则原样补发。本轮没有声明工具时（例如 builder 的最后一轮）不处理；这种情况应给成员留够轮数。
- `memory`：后台整理时，同一轮中后一条候选否定了前一条候选计划的记录，而该计划记录要取代某条已有记录时，提交空指针 panic，使宿主进程退出；任务未完成，重启后重试同一任务再次崩溃。现在已有记录改由否定者取代。
## [0.54.1] - 2026-11-16

### 修复

- `tools/search`：`AggregatedSearchEngine.Search` 在请求已取消时可能仍返回结果（结果与取消信号同时就绪时随机选中结果），现在一律返回取消错误。

## [0.54.0] - 2026-11-16

### 新增

- `memory.ValidateNamespace` 与 `memory.NormalizeVector`：导出命名空间校验与向量归一化，供外部 `memory.Index` 实现（如 contrib 的 pgvector）与 `MemoryIndex` 保持同样的校验与错误码。
- `memory/memorytest.RunIndex`：`memory.Index` 的一致性测试，外部实现用它验证维度、归一化、排序与并列（按 ID 字节序）等契约。
- `builder.WithModelCache(builder.ModelCache{...})`：模型调用缓存。以完整请求为键，含宿主经 `Scope` 声明的隔离身份、会话 ID、客户端与模型、采样参数、规范化的工具定义和长期记忆的版本；命中只省掉一次模型调用，会话日志、持久日志与工具执行照常。命中不占预算、不记账，turn 的 `Usage` 为零值；observe 结束事件带 `Cached` 标记，输出元数据增加 `model_cache_hits`，`model_calls` 只计真实调用。`ModelCache.Cache` 的类型为只收发字节的 `cache.Bytes`；写入缓存返回错误时发出 `model_cache_write_error`，并对同一键调用一次 `Delete`（超时的写入可能已在服务端生效）。`EraseOff` 下不输出"TTL 超过 EraseWithin"的构建期警告。使用方法、信任边界与删除承诺见[缓存指南](docs/guides/CACHING_GUIDE_CN.md#模型调用缓存)。
- `cache.Bytes`（`GetBytes`、`SetBytes`、`Delete`）：只收发字节的缓存接口，Redis 等外部缓存只能存字节，误用在编译期暴露。`SimpleCache` 已实现，其 `GetBytes` 遇到非 `[]byte` 的值返回 `CodeInvalidInput`。
- `cache.Tagged`（`SetTagged`、`DeleteTag`）：按标签批量删除的可选接口，`SimpleCache` 已实现。一致性契约分两条：S1（必须）`DeleteTag` 返回后，在它开始前已完成的 `SetTagged` 写入的带该标签条目不可读；S2（实现须写明）这些条目何时物理删除及回收上限。外部实现不要求事务或脚本，可用令牌或版本校验使旧写入在读取时失效（如 contrib 的 `cache/redis`）。
- `cache/cachetest.RunTagged`：`cache.Bytes` 与 `cache.Tagged` 的一致性测试，外部实现用它验证 S1 与多实例共享。
- `memory.Config.OnErase`（`memory.EraseFunc`）：`Forget`、`Rewound` 提交之后与 `Purge` 清理旧作用域时清除派生副本，失败由维护在 `EraseWithin` 内重做；配置时要求 `RetireGrace >= EraseWithin`。配套新增 `Memory.CacheVersion`、`Memory.EraseErrors`（累计提交后立即擦除失败的次数）、`Memory.ErasesOnDelete`、`Memory.EraseWithin`。`ModelCache.Eraser()` 返回可直接用作 `OnErase` 的回调，`ModelCache.DeleteSession` 供宿主在删除或回退会话后清除该会话的缓存条目。
- 长期记忆状态增加 `LastRewindSeq`，`Rewound` 提交时设置；只增字段，存储格式版本不变。升级注意：旧程序重写长期记忆的 head 会清零该字段，回退之后的缓存条目重新可达（物理删除仍然生效）；升级期间避免新旧程序同时服务带回退操作的命名空间。
- `memory.JobStats.InvalidTargets`：整理时模型的 update、invalidate 指向不存在的记忆、降级为新增的决定数，原先静默降级不计数；`Conflicts` 不含这类决定。只增字段，存储格式版本不变。

### 破坏性变更

- 删除整轮缓存 `core/middleware.CacheMiddleware`、`NewCacheMiddleware`、`NewCacheMiddlewareWithShards`，以及 `MiddlewareChain` 对 `Metadata["cached_response"]` 的特殊处理，不保留兼容层。原缓存以输入文本为键，会跨用户命中、同会话返回旧答案，命中时还不写会话日志。迁移：把 `WithMiddleware(middleware.NewCacheMiddleware(ttl))` 改为 `WithModelCache(builder.ModelCache{Cache: ..., TTL: ttl, Scope: ...})`；`Scope` 必须返回可信的隔离身份（配置了长期记忆时可省略）。
- 长期记忆不再与缓存互斥：旧的"与 `CacheMiddleware` 同时配置时 `Build` 返回配置错误"规则已删除。
- 删除只被它使用的 `constants.DefaultMiddlewareCacheShards`、`constants.MaxCacheShards`；`constants.DefaultMiddlewareCacheCapacity` 保留，归工具缓存中间件使用。
- `MonitoringAgent`、`ResearchAgent` 不再挂缓存中间件。
- `memory.Index` 契约变更：同一命名空间允许共存不同维度的向量，`Search` 只考虑与查询同维度的向量（原先维度不一致的 `Upsert` 与 `Search` 返回 `CodeInvalidInput`）。`MemoryIndex` 已按新契约实现；自定义 `Index` 实现需去掉维度一致检查，并可用新增的 `memorytest.RunIndex` 验证。原因：持久化索引换嵌入模型后，旧向量会使新向量一律被拒，`Reindex` 在写入阶段失败、清不掉旧键，索引无法恢复。迁移后新旧向量共存，召回按模型过滤，`Reindex` 收敛。

### 修复

- 长期记忆召回块按整段文本计量 `RecallRunes`：块头与行间换行也计入预算，`RecallBlock`/`Retrieve` 的结果不再超出配置值；预算容不下块头与任何一条时召回为空。原先按旧计量调好的预算需加上块头约 60 个字符。放不下的行被跳过、后面更短的行仍可写入，因此被省略的可能是中间任一条，包括过长的核心记忆。
  回放兼容性：召回协议版本不变，升级前写入持久日志的召回快照按新预算宽松还原，原先贴着预算的快照可能有若干行放不下，像已删除项一样丢弃；意图摘要按日志中的引用计算，不受影响。
- `cache.SimpleCache.GetStats().Sets` 累计 `Set` 与 `SetTagged` 的写入次数，原先恒为 0。

## [0.53.0] - 2026-11-13

### 新增

- `cache.WithMaxEntries(n)`：限制 `SimpleCache` 条目数，超出时先回收过期条目再淘汰其他条目。
- `tools/shell.ShellToolBuilder.WithEnv(names...)`：按名称把宿主环境变量透传给子进程。
- `contextpolicy.Compaction` 与 `builder.WithCompaction`：对话超过阈值时把较早的消息压缩成摘要（递归摘要，`Model` 为 nil 时只省略并说明），请求超出上下文时强制压缩一次后重试；自 goagent-harness 的 compaction 组件下沉，编码场景的逻辑经 `Keep`、`Annotate` 注入。设计见 [记忆系统设计](docs/design/MEMORY_DESIGN.md)。
- `memory` 长期记忆与 `builder.WithLongTermMemory`：记录按宿主经 `memory.WithNamespace` 绑定的命名空间隔离，正文存于 `durable.Store`、向量索引（`memory.Index`，内置 `MemoryIndex`）可重建；每轮第一次请求前召回相关记录与钉住的核心记忆，作为低信任用户消息插在输入前；每轮结束登记抽取任务，`Memory.Run` 异步抽取事实、经历与可复用做法，与相似旧记忆比较后新增、合并或使其失效（不删除），中止的轮次写教训，情景累计到阈值时反思；`Tools()` 提供 `memory_search`/`memory_save`/`memory_forget`。
- `memory` 时序知识图谱：`Config.Graph` 为真时抽取实体与关系。实体先按类型与名称（含别名）精确去重，其余按名称向量或字符对找出相似候选，由模型一次判定是否为同一对象（Graphiti）。关系带有效期，生效时间取对话发生的时间；排他谓词出现新客体时旧关系失效并指向新关系（不删除），迟到的旧事实写入即失效；`Edge.ValidAt` 查询某一时刻成立的关系。召回取种子实体若干跳内的关系，按 Personalized PageRank 排序（HippoRAG），放入召回块，`memory_search` 同时返回。`Config.Communities` 为真时用标签传播划分社区并为变化的社区写摘要，召回时附上相关社区的摘要。
- `memory/memeval` 与 `scripts/memeval`：在 LongMemEval 与 LOCOMO 上对比只看最近原文的基线与长期记忆、图谱、社区各配置，判定使用 LongMemEval 官方提示词，LOCOMO 另算词级 F1，并统计证据会话的召回率；支持按题型分层抽样、多轮重复与并发，报告 95% 区间、各轮范围与两两配对的符号检验。
- `Memory.Retrieve`：返回召回块及实际写入其中的记录、关系与社区，`Retrieval.Sessions()` 给出它们依据的会话；`RecallBlock` 基于它实现。
- 长期记忆记录的 `ValidFrom` 与召回块中的日期取对话发生的时间（轮次开始事件的时间），不再是 Worker 处理的时间；抽取时向模型给出对话时间，相对时间（昨天、上周）换算成具体日期再记下。记忆模型的回复不完整（finish_reason 不是 stop，如因长度截断）时报出原因并提示调大 MaxTokens，而不是笼统的 JSON 解析错误。回复不是合法 JSON 时把原回复与解析错误交回模型修正一次（温度为 0 时重试同一请求会得到同样的错误输出）。
- `contextpolicy.NewRecallTool`（`recall_history`）：取回本会话中被压缩或卸载换掉的原文；`session.Archived` 返回日志中被改写掉、仍未被撤销的消息。

### 破坏性变更

- 长期记忆的召回注入（[长期记忆的删除优先](docs/design/MEMORY_GOVERNANCE.md) G0）：被遗忘的记忆不再经会话历史或持久日志回到模型。
  - `WithLongTermMemory` 不再注册 PreStep。召回块在组装每步请求时插在运行上下文之前（原先在本轮输入之前），不进入会话历史，也不进入持久日志；持久日志只记引用（`memory/recall`、`memory/use/<步骤>`），模型请求的意图用引用子集的摘要代替召回正文。升级前开始、仍在进行的持久运行，恢复时可能因意图或会话同步不一致而失败。迁移：升级前让持久运行结束，或放弃后以新执行键重新开始。
  - 新增 `memory.TurnMemory`，记入 `session.TurnStart.Memory`。轮次内记忆工具的读写、抽取任务的命名空间都取自开始时的绑定，中止轮次的任务不再使用下一轮的命名空间；升级前没有绑定的中止轮次不再登记任务。恢复运行时宿主绑定了另一个命名空间，返回新的 `errors.ErrMemoryNamespaceChanged`。迁移：恢复时绑定与原运行相同的命名空间。
  - Request 钩子不得改写或移动召回消息（以 `memory.RecallPrefix` 开头的用户消息），否则持久运行恢复时意图不一致，返回 `CodeConflict`；删除召回消息不改变意图。迁移：调整钩子。由 `TestLongTermMemoryRequestHookChangingRecallBreaksResume` 覆盖。
  - 已知限制：召回仍只作用于原生工具流，未注册工具的纯聊天不召回，与升级前相同。
  - 长期记忆不能与 `middleware.CacheMiddleware` 同时使用，`Build` 返回配置错误：缓存按输入命中，会跨命名空间返回回答。迁移：去掉其中一个。
  - 配置长期记忆时，从会话日志推导历史会去掉以 `memory.RecallPrefix` 开头的用户消息（升级前写入历史的召回块）。
  - 抽取时跳过 `memory_search`、`memory_save`、`memory_forget` 的调用与结果，同一条消息里的普通正文照常保留。
  - `memory` 新增 `Snapshot`、`Hydrate`、`Ref`、`RecallProtocol`；`Retrieve` 改为 `Snapshot` 后立即 `Hydrate`，结果不变。
- `memory.Record.Source` 改为 `Sources []Source`：合并更新的记录同时依据旧记录与新轮次，单一来源会在回退新轮次时连带丢掉更早的事实。迁移：读取 `r.Source` 改为遍历 `r.Sources`，手动写入时设置 `Sources: []memory.Source{...}`；已存储的 JSON 中的 `source` 字段不再读取，需要来源时重新抽取。`Rewound` 现在会恢复只被退回记录取代的旧记录与旧关系。
- 长期记忆的存储改造（[长期记忆的删除优先](docs/design/MEMORY_GOVERNANCE.md) G1，设计见 [MEMORY_G1_STORAGE](docs/design/MEMORY_G1_STORAGE.md)）：遗忘、Purge 与并发写入不再互相覆盖，被删除的内容不会经并发写入、迟到的向量或重做的任务复活。
  - 存储：`Config.Store`、`Config.Graph`（接口）、`RecordStore`、`NewRecordStore`、`Graph`、`NewGraph` 删除。记录、图谱与抽取任务存于 `Config.Durable`（`durable.Store`，须实现 `durable.Scoped`，如 `durable.NewFileStore`、goagent-contrib 的 pgstore），每个命名空间一份 state，所有写入在锁内修改。`Config.Graph` 改为 `bool`。新增 `MaxStateBytes`（默认 8 MiB，删除类操作不受限）、`StateCacheBytes`、`TrackAccess`、`RollbackWindow`、`ReindexEvery`、`RetireGrace`。提交结果无法判断时返回 `errors.ErrMemoryCommitUnknown`。
  - `Remember` 只创建，ID 已存在时返回 `CodeConflict`；修改用新增的 `Update`（按 `Revision` 判重）。`Forget` 清空正文。`Purge` 把命名空间切换到新的空作用域，旧作用域由清理物理删除；迁移进行中返回 `CodeConflict`。
  - `Index` 增加 `IDs`、`Clear`（只清精确的命名空间）；索引键带记录版本与模型摘要，实体向量移入 `Index`。`Entity.Vector`、`Entity.EmbedModel`、`Record.EmbedModel` 删除，`Record` 增加 `InvalidReason`、`Incarnation`、`Revision`、`ContentRev`。
  - `TrackAccess` 默认关闭：新近性与 `MaxRecords` 淘汰改为按创建时间计。需要旧行为时开启。
  - 新增 `Config.Now`（时钟，nil 时为 `time.Now`，不影响 `Identity`）。`memory/memeval` 把它固定在每个对话最后一个会话的时间，同一份模型输出的两次评测召回相同；评测中所有记录的新近性因此相同，`scripts/memeval` 的 `-track-access` 不再起作用，已删除。
  - 任务：`Job` 增加 `Scope`、`TurnSeq` 与 `JobDropped` 状态，`Memory.Job` 按上下文的命名空间查找，完成的任务只保留键。跨越 Purge、登记之后发生过遗忘、或 state 超限的任务丢弃并计入 `DroppedJobs()`。Worker 持锁互斥，多实例时同一时刻只有一个在处理。
  - 新增 `Maintain`、`RunMaintenance`：完成 Purge 与 Forget 遗留的清理，定期补写向量。**不运行 Worker（`Run`/`ProcessPending`）的部署必须运行 `RunMaintenance`。**
  - `TurnMemory`、`Ref` 增加作用域与序号，召回协议改为 `/2`；G0 时期仍在进行的持久运行可以恢复（召回为空，意图不变），G1 的持久运行不能在回滚到 G0 后恢复。
  - 命名空间组件不能包含 NUL，也不应以 `#` 开头（索引使用 `#作用域` 子命名空间）。
  - 迁移步骤：
    1. 停止 Agent 流量与 Worker，让持久运行（含等待审批的）结束；备份旧 `store.Store` 与旧索引。
    2. 配置 `Durable`；需要数据回滚能力时设置 `RollbackWindow`（删除日志）。自定义 `Index` 实现 `IDs`、`Clear`。
    3. 调用 `Memory.MigrateFromStore(ctx, memory.MigrationSource{Store: old, Index: oldIndex}, namespaces, memory.MigrateOptions{ClearLegacy: true})`：两阶段提交，失败或冲突时处理后重跑，已迁移的命名空间不再导入。只迁入记录；没有取代者的失效记录视为已遗忘并清空正文；关系、实体、社区不迁入，由之后的抽取重建。旧任务不迁入，列在报告中（`Unlisted` 给出旧任务中出现、但不在清单里的命名空间），原样重新登记会被丢弃。
    4. 恢复流量，启动 Worker 或 `RunMaintenance`。
  - 回滚：代码回滚前让持久运行结束；数据从迁移前的备份恢复，再用 `Deletions` 中回滚窗口内的记录在旧存储上重放 Forget 与 Purge，最后 `Reindex(true)`。没有开启删除日志时，迁移后遗忘的内容会在回滚后重新出现。
- 长期记忆的派生与整理（[长期记忆的删除优先](docs/design/MEMORY_GOVERNANCE.md) G2，设计见 [MEMORY_G2_DERIVATION](docs/design/MEMORY_G2_DERIVATION.md)）：遗忘、改写与回退一条记录后，由它合并、反思出的记录，以及从它抽取的关系、实体名称和社区摘要不再留下被删的内容。
  - 关系：`Edge.Source` 删除，改为 `Sources`（由派生物化）；新增 `InvalidReason`（superseded、underived）与 `Derivations`（依据的记录、轮次、陈述与对话时间），`Fact` 取成立派生中最新的陈述。`Valid()`、`ValidAt()` 要求至少一条派生，G1 写入的关系不再有效，由 `Prune` 删除。迁移：读 `Edge.Source` 改读 `Sources`；图谱随新对话重建。
  - 实体：新增 `Names`（每个名称带来源）与 `Live`，`Aliases` 改为物化值，`ContentRev` 只随 `Name` 变化；来源被遗忘或回退的名称删除，名称全部删除时实体删除。G1 写入的实体不再使用。迁移：升级后运行 `Reindex(true)`。
  - 记录：新增 `MergedFrom`、`ReflectedFrom` 与失效原因 `ReasonUnderived`。合并或反思的依据被遗忘时正文清空；反思的依据被回退时反思失效、保留正文。按失效原因分支的调用方需处理新值。
  - 抽取格式：关系必须带 `from`（同一 JSON 中 `memories` 的下标），缺少合法 `from` 的关系丢弃。迁移：自定义 `Instructions` 中给出关系示例的按新格式修改。
  - Worker：一轮的全部写入（记录、合并与否定、关系、级联重算、任务完成）在一次提交中完成，5k 记录时每轮加锁时长之和由约 40ms 降到约 4ms。展示给模型的记录在整理期间被修改、或同一目标已被本轮前面的决定采用时，这条决定降级为新增（正文用候选原文，不合并），不再放弃；同一轮中相近的候选只产生一条记录。社区重写、反思与 `Prune` 在一批任务之后运行，出错时作为 Worker 的错误返回，不再使任务失败。
  - `Job` 新增 `Stats`（`JobStats`：写入的记录与关系、丢弃的关系、降级的整理决定），已完成的任务经 `Memory.Job` 返回，`Prune` 与完成记录一起删除。
  - `Rewound`：轮次有任何消息被遮蔽（回退点切开轮次，如"重新生成回答"）即整轮失效，来自被回退轮次的派生与名称来源删除；为可见部分补登抽取任务。每次调用都会提交（写回退标记），回退标记拦截回退时仍在进行、之后才登记或提交的轮次。`DroppedJobs` 改为在任务真正变为 dropped 时计数。
  - 社区指纹改为由成员、成员名称与事实关系的版本计算：升级后第一次同步重写全部社区摘要，需要模型调用。
  - 状态编码升为 `memory-state-blob/3`、`memory-head/3`：新程序能读 G1 的 `/2`，旧程序拒绝读取 `/3`。
  - 迁移步骤：停止 Worker，升级后运行 `Reindex(true)`，再启动 Worker；图谱与社区摘要随新对话与第一次同步重建。
  - 回滚：升级后写入过的 state 不能被旧程序读取；回滚代码前从升级前的备份恢复 state，再按 G1 的回滚步骤重放回滚窗口内的删除。

- `tools`：`WithMiddleware`/`MiddlewareTool` 移入 `tools/middleware`，改为 `middleware.Wrap(tool, middlewares...)` 与 `*middleware.WrappedTool`，用法不变。`tools` 根包不再导入 `tools/middleware`，只用 Builder 的程序不再链接其日志中间件带入的 OTLP/gRPC：`builder` 的依赖包由 394 个降到 183 个；`apicheck` 拒绝 `tools` 根包重新导入 `tools/middleware`。迁移：`tools.WithMiddleware(` 改为 `middleware.Wrap(`。
- `tools`：删除没有生产使用方、与 Dispatcher 平行的 `ToolExecutor`（`NewToolExecutor`、`ToolCallRequest`、`ToolResult`、`RetryPolicy`、`ExecutorOption` 及 `With*`）、`ToolGraph`/`ToolGraphBuilder`/`ToolNode`，以及三套工具结果缓存 `ToolCache`/`SimpleToolCache`/`MemoryToolCache`/`ShardedToolCache`、`CachedTool`/`NewCachedTool`、`NewHighPerformanceCache`/`NewLowMemoryCache` 与分片缓存选项；对应示例 `retry-jitter`、`optimization/02-cache-presets`、`advanced/parallel-execution` 一并删除。迁移：工具调用经 `tools.NewDispatcher`（并发、超时、持久回放与重试策略见 `DispatchConfig`），结果缓存用 `tools/middleware.Caching`。
- `core`：删除没有实现方的旧 Agent 契约 `Agent`、`BaseAgent`、`AgentExecutor`、`AgentInput`/`AgentOutput`/`AgentOptions`/`AgentStep`/`AgentToolCall`、`FastInvoker`/`TryInvokeFast`/`IsFastInvoker`、`DefaultAgentOptions` 与执行器选项（`BaseAgent.Invoke` 恒返回未实现）；`observability` 删除包装它的 `InstrumentedAgent`/`WrapAgent`。`Runnable`、`StreamRunnable`、`Callback`、`Generator` 不变。依赖它们的示例 `basic/01-simple-agent`、`basic/03-agent-with-memory`、`basic/09-deepseek-simple/invokefast`、`generator/` 一并删除。迁移：Agent 用 `builder` 构建并经 `AsRunnable()` 接入 `core.Runnable`。
- `interfaces`：删除没有实现与使用方的 `Store`、`ConversationMemory`、`ToolExecutor`、`ToolResult`；`memory` 删除同样无人使用的 `ConversationStore`。键值存储用 `store.Store`，对话历史用会话日志（`builder.WithSessionLog`）。
- `llm/cache`：整包删除。语义缓存键只含消息文本与模型名，不区分会话与用户，共用时会跨用户返回他人回答或被投毒，且仓库与扩展中没有使用方。需要时由宿主按租户/会话作用域实现。
- `tools/shell`：子进程只继承宿主的 `PATH`、`LANG`、`LC_ALL`、`TZ`、`TMPDIR`，不再继承全部环境；白名单中的 `cat` 等可读取 `/proc/self/environ`，此前宿主的 API key 会进入工具结果。需要其他变量时用 `WithEnv` 显式透传。
- `tools/middleware.Caching`：缓存键按会话（`tools.WithSessionID`）与 `ToolInput.CallerID` 隔离，自定义 `WithCacheKeyFunc` 只决定作用域内的键；默认缓存最多 `constants.DefaultMiddlewareCacheCapacity`（10000）条。此前不同会话或调用者以相同参数调用会命中彼此的结果，模型变换参数可使内存在 TTL 内无界增长。
- `core/durable`：超时（`failed/deadline`）与崩溃、取消一样按结果未知的中断处理：先经 `Reconcile` 核对，`RetryFailed` 不再直接重跑，需 `Reconcile` 确认未生效或声明 `RetryInterrupted`。此前工具已产生副作用但应答超过 `DispatchConfig.Timeout` 时，恢复会再执行一次。依赖“超时即重跑”的自定义策略需改为提供 `Reconcile` 或声明 `RetryInterrupted`；`tools.Dispatcher` 默认策略已声明 `RetryInterrupted`，Builder 的 `WithInterruptedModelResend` 现在也重发被运行截止时间或根预算截止打断的模型请求。

- `interfaces.ToolInput`：删除只写不读的 `Context` 字段，工具从 `Invoke(ctx, input)` 的 ctx 取得取消与请求范围的值。迁移：删除构造 `ToolInput` 时的 `Context: ctx`。
- `builder.Handle`：`Steer`、`SteerOnce`、`Inject`、`Followup`、`Redirect` 首个参数改为 `ctx context.Context`；持久运行中写入收件箱时调用方取消可提前返回（仍以 `DefaultInboxWriteTimeout` 为上限）。迁移：`h.Steer(msg)` 改为 `h.Steer(ctx, msg)`，其余同理。
- `tools/middleware.Logging`：默认不再记录工具参数与结果（常含用户数据与凭证），`WithoutInputLogging`/`WithoutOutputLogging` 改为 `WithInputLogging`/`WithOutputLogging` 显式开启。迁移：需要记录时加 `WithInputLogging()`、`WithOutputLogging()`；原来用 `Without*` 关闭的直接删除该选项。
- `a2a/remote.Connect`：只使用 Agent Card 中与发现地址同源（协议与主机相同）的接口，没有同源接口时返回错误；宿主 HTTP client 可能带凭证，此前远端 Agent Card 可把调用引向任意主机。接口部署在其他源时，由宿主校验 Agent Card 后用 `a2aclient.NewFromCard` 连接。
- `management.CreateSession`：指定的版本不是当前发布版本时，额外要求 `agent.publish` 权限；此前只有 `session.write` 权限即可让未发布的版本上线。
- `tools/http`：非公网地址检查按内嵌的 IPv4 判断 NAT64（`64:ff9b::/96`）与 6to4（`2002::/16`）地址，拒绝本地 NAT64（`64:ff9b:1::/48`）与 Teredo（`2001::/32`）；此前 `64:ff9b::a9fe:a9fe` 等地址可经 NAT64 网关访问元数据服务。
- `builder`：删除 `WithMemory`、`WithMaxConversationHistory`、`WithMemoryFailurePolicy`/`MemoryFailurePolicy`、`AgentConfig.MaxConversationHistory`/`MemoryFailurePolicy` 与 `constants.DefaultConversationHistory`。多轮历史只来自会话日志：此前同时配置时双写，Rewind 后旧记忆仍保留被撤销的轮次；旧路径固定使用 `WithSessionID`，请求经 `tools.WithSessionID` 指定的会话会读写同一份记忆而串会话。迁移：`WithMemory(m)` 改为 `WithSessionLog(session.NewMemoryStore())`（持久化用 `session.NewFileStore`）；`WithMaxConversationHistory(n)` 改为 `WithCompaction(contextpolicy.NewCompaction(...))`；删除 `WithMemoryFailurePolicy`，会话日志写入失败即本轮失败。`interfaces.MemoryManager` 与 `memory` 包随后被长期记忆替换，见下一条。
- `memory`、`interfaces`：删除 `interfaces.MemoryManager`/`Conversation`/`Case`，以及 `memory` 包原有的 `InMemoryManager`、`HierarchicalMemory`、`ShortTermMemory`、`LongTermMemory`、`MemoryConsolidator`、`InMemoryVectorStore`、`EmbeddingVectorStore`、`ChromaVectorStore`、`StoreOptions`、`MemoryType` 等全部类型，与 `constants` 中的 `VectorStoreType*`、`EmbedderProvider*`、`DefaultMemory*`。原实现长期层正文只在内存、重启后向量命中无法还原；TTL、Metadata、Priority 不生效；案例检索对任意查询全量命中且分数固定；空删除、负 limit 与重复 Shutdown 会 panic；没有命名空间，不同调用方互相覆盖与读取。迁移：对话历史见上一条；案例与长期事实改用 `memory.New(memory.Config{Durable: ...})` 的 `Remember`/`Recall`，读写前用 `memory.WithNamespace` 绑定可信身份；纯键值数据直接用 `store.Store`；外部向量库实现 `memory.Index`。
- `constants`：删除 376 个在本仓库与 harness/examples/contrib 代码、文档中均无引用的常量（如 `Status*`/`TaskState*`/`AgentState*`/`ConnectionState*` 状态词汇、多数 `ContentType*`、`DeepSeek*` 默认值、`store.go` 中的存储常量），`store.go` 文件随之删除。迁移：仍需要的值在调用方所属包内定义。
### 修复与验证

- `core/durable`、`tools`：`run` 或工具已成功返回而 ctx 恰好结束时，结果照常记为 completed 并返回 ctx 错误，恢复时回放而不再执行；此前成功结果被改记为 `failed/canceled`，默认策略下恢复会重复副作用（如重复付款）。非持久调用仍返回 ctx 错误。
- `builder.WithSessionState`：失败或中断的轮次对状态的修改不再泄漏到下一轮与会话日志；下一轮开始时回到该轮开始前的状态，日志中已有更新的状态时以日志为准。
- `core/session`：退回恢复的是退回位置当时的视图，退回到更早一次退回之前时，那次退回遮蔽的消息重新可见；此前被遮蔽的消息永久丢失。`BuildTrajectory` 的 `Turns` 不再计入被退回的轮次。
- `workflow.DurableGraph`：节点已成功返回而调用方恰好取消时，结果仍以独立的有界 ctx（`constants.DurableCompletionSaveTimeout`）写入检查点，恢复时不再重跑节点；此前节点的副作用会重复。
- `builder.WithSessionState`：重放已完成的持久轮次后，`GetState` 返回该轮结束时记录的状态；此前停在轮次开始前的状态。
- `tools/compute.CalculatorTool`：改为递归下降解析，耗时与表达式长度成正比，括号与一元负号嵌套超过 `constants.CalculatorMaxNesting` 时报错；此前每层括号重写整个字符串（O(n²)），且中间结果以 `%v` 回填，`1e+06` 这类科学计数法会被当成加法。幂运算先于一元负号，`-2^2` 为 -4（此前为 4）。

## [0.52.0] - 2026-11-10

### 新增

- 在核心仓库新增 `management/protocol`、`management/a2a`、`management/mcpserver`：A2A/HTTP/MCP 共用管理任务、身份、审批与取消；A2A 使用官方 JSON-RPC/SSE，MCP 提供 Agent 工具和显式长任务工具契约。
- `a2a/remote` 支持官方 Agent Card 发现与远端 Agent 工具调用；`mcp/remote` 新增可保存的输入检查点、有界人工输入回调和旧协议宿主处理器选项。详见[协议接入指南](docs/guides/PROTOCOL_ADAPTERS.md)。
- `mcp/remote.WithDurableInput`、`a2a/remote.WithDurableInput`：持久运行中远端要求输入时改为 durable 等待，接入 management 的等待与恢复流程；每次远端调用记入日志，恢复时回放已完成的调用，不重发不带状态的初始调用。`a2a/remote.Tool` 新增可变参数选项。
- `builder.WithSessionState`：配合 `WithSessionLog`，每轮结束时把状态编码进该轮的 `turn/end`（`session.TurnEnd.State`），开始一轮时从会话日志恢复，替代已删除的 `WithCheckpointer` 自动保存。编码格式由状态类型的 `MarshalJSON`/`UnmarshalJSON` 决定，未实现时 `Build` 返回 `INVALID_CONFIG`；`*core.AgentState` 新增这两个方法，恢复后的值为 JSON 通用类型（数字为 float64），需要保留原始类型时自定义状态类型。同一 Agent 服务多个会话时状态按会话隔离，没有记录的会话从构建时的状态开始；退回会话后状态随之退回。新增 `session.LastState`。`last_response`/`last_timestamp` 改在记录轮次结束之前写入状态。

### 破坏性变更

- `core`：删除没有使用方的旧执行模型 `Chain`/`BaseChain`/`ChainableAgent`、`Orchestrator`（`Execute` 恒返回未实现）、`PluginRegistry` 及类型适配器、`LifecycleManager`/`BaseLifecycle`、`TimeoutConfig`；`tools` 删除 `ToolRuntime`、`RuntimeToolAdapter` 及 `UserInfoTool`/`SavePreferenceTool`/`UpdateStateTool`，`ToolRuntime.StreamWriter` 的工具进度推送没有替代（框架的工具循环从未调用 `ExecuteWithRuntime`），工具需要的状态或存储在构造时注入。串联 Agent 改用 `workflow` 图或 `multiagent`。
- 持久化与人工介入只保留 `core/durable` + `core/session` 一套：删除 `core/checkpoint`、`core/execution`、`core/interrupt.go`（`InterruptManager` 等）与 `testing/testutil`；builder 删除 `WithCheckpointer`、`WithStore`、`WithAutoSaveEnabled`、`AgentConfig.EnableAutoSave`，`Shutdown` 不再保存状态，跨进程保留状态改用 `WithSessionState`；`core/middleware.MiddlewareRequest.Runtime`、`errors.NewStateCheckpointError`、`errors.CodeStateCheckpoint`（`STATE_CHECKPOINT`）与 `constants` 中只供 checkpoint 使用的 `CheckpointReplicationModeSync`/`CheckpointReplicationModeAsync`/`DefaultCheckpointHealthCheckInterval`/`DefaultCheckpointMaxFailoverAttempts` 一并删除。跨进程恢复改用 `WithSessionLog`/`WithDurableScope` 或 `workflow.CompileDurable`，人工介入见 [HITL 指南](docs/guides/HUMAN_IN_THE_LOOP.md)。
- `interfaces`：删除没有实现与使用方的 `Lifecycle`、`LifecycleAware`、`Reloadable`、`DependencyAware`、`LifecycleManager`、`LifecycleState`、`HealthStatus`/`HealthState` 及其构造函数（`interfaces/lifecycle.go`）。插件的启动、停止与依赖改用 `plugin.Starter`、`plugin.Dependent`。
- `builder`：删除只服务旧 Runtime 的泛型参数 `C` 与 `WithContext`：`AgentBuilder[C, S]`、`ConfigurableAgent[C, S]` 改为 `AgentBuilder[S]`、`ConfigurableAgent[S]`，`NewAgentBuilder[any, *core.AgentState]` 改为 `NewAgentBuilder[*core.AgentState]`。
- `tools/shell`：`CommonShellTools()` 不再预设 `find`、`git`、`curl`、`wget`（可经参数执行任意程序或写任意文件），需要时用 `NewShellTool` 显式列入并配合 `tools/policy`。调用方传入的 `timeout` 只能缩短构造时的超时；输出最多保留 1 MiB，结果新增 `truncated`；`command` 与管道命令中的换行按命令分隔符拒绝。新增 `ShellToolBuilder.WithRootDir` 把工作目录限制在指定目录内。
- `tools/http`：配置了 baseURL 的 `APITool` 拒绝其他 scheme/主机的绝对 URL 与跨主机重定向，避免默认请求头中的凭据发往第三方；响应体上限 10 MiB。需要访问多个主机时为每个主机各建一个工具，或不设 baseURL。未配置 baseURL 时默认拒绝连接回环、私网、链路本地与云元数据地址（按实际拨号 IP 判断，并且不走环境变量代理），需要访问内网时使用 `APIToolBuilder.WithPrivateNetwork()`。
- `builder`：未调用 `WithTemperature`/`WithMaxTokens` 时请求不再携带 0.7 与 2000，改由 LLM 客户端配置决定；`AgentConfig` 新增 `TemperatureSet`，移除 `constants.DefaultAgentMaxTokens`。依赖旧默认值的调用方显式调用这两个选项。
- `core/durable`：`RetryFailed` 只重跑结果已知的失败（普通失败、超时）；停在 pending 或因取消而失败的记录须由 `Reconcile` 核对未生效或声明 `RetryInterrupted` 才重跑。`Reconcile` 对这两种中断记录都先行核对（此前只核对 pending，取消后的记录无法对账续跑）。`tools.Dispatcher` 的默认策略与 Builder 循环扩展点（PreStep、TurnStopping、提示词上下文、收件箱等的日志记录）显式声明 `RetryInterrupted`，恢复行为不变；非幂等工具应通过 `DurableOperationPolicy` 提供 `Reconcile` 或去掉 `RetryInterrupted`。
- `core`：`ToChannel` 在 ctx 取消后只在消费方正在接收或缓冲有空位时送出取消错误块，否则直接关闭 channel，避免消费方放弃读取后 goroutine 永久阻塞；调用方应在 channel 关闭后检查 `ctx.Err()`。
- `core/middleware`：`TimingMiddleware.GetTimings` 只返回最近 `constants.DefaultTimingWindow`（1000）条记录，`GetAverageLatency` 仍按全部记录计算；`CacheMiddleware` 条目上限为 `constants.DefaultMiddlewareCacheCapacity`（10000），写满时先回收过期条目再淘汰最早过期的条目，读到过期条目时删除。

### 修复与验证

- `scripts/apicheck`：新增按路径前缀声明的导入分层表，非测试代码只能导入同层或更低层的包，未声明所在层的包本身即为一条发现；此前没有专门规则的 `tools`、`llm`、`workflow`、`memory`、`store` 等包的反向导入现在会被拒绝。分层见 [导入层级](docs/architecture/IMPORT_LAYERING.md)。
- `memory`：`HierarchicalMemory` 与 `LongTermMemory` 写入向量库时不再持有读写锁，改变条目所在层或向量索引的操作另以写锁串行，`Get`、`Search`、`GetByType`、`GetStats`、`VectorSearch` 不再被远端向量写入阻塞；交给向量库的元数据改为快照。
- `store`：`StoreWithCache` 不再在持锁时访问后端，缓存命中不被其他 key 的冷读或写入阻塞；冷读改以写入计数判断期间是否有写入，避免发布旧值。
- `memory`：`ChromaVectorStore` 的写入与删除改用读锁，可并发发出请求，仅 `Clear` 独占；`HierarchicalMemory.VectorSearch` 在锁外调用向量库检索。
- `tools/policy`：命令规则与会话授权把 `command` 与 `args` 数组连成词序列匹配（参数名由新增的 `Policy.ArgsArg` 指定，默认 `args`），拒绝规则 `git push` 对 `{command:"git", args:["push"]}` 生效，授权不再从子命令扩大到整个程序。
- 嵌套 Agent 在公共流式与 Handle 执行入口隔离会话日志轮次，避免未配置日志的子调用写入或结束父轮次；补充失败历史、持久恢复与独立子日志回归。
- 实库证据门禁拒绝关键子测试跳过、包级失败、损坏或未完成的事件流，并核对摘要统计；模块发现与版本探测共享有界启动时限。
- 普通流式聊天支持 `WithSessionLog`，原生管理适配器不再要求配置占位工具；历史、Fork、故障后的轮次处理和持久回放共用现有会话协议，保留纯聊天原有模型操作键。
- 管理 Worker 启动恢复分批排空未完成任务和命令，移除10000条截断，保留事务失败回滚与取消语义。
- 增加管理服务、HTTP、原生与 Graph 适配器的离线行为回归；覆盖率门禁新增 management 75%、adapters 75%、httpapi 80%。
- 新增 `make test-management` 和 `make compatibility-postgres`；实库门禁检查明确的关键场景通过事件，不能将跳过、仅子测试通过或失败后重跑视为同一次验收通过。

## [0.51.0] - 2026-11-08

### 新增

- 核心新增 `management`：统一 Agent 注册和配置发布、Session 创建与 Fork、Task 提交/取消/恢复、Approval 决定、持久 Worker/Outbox 以及按 Agent、Session、Task 查询运行和用量。宿主显式注入存储、认证授权和固定版本执行工厂。
- `management/adapters` 提供原生 Builder 与 Graph 适配；`management/httpapi` 提供标准库 HTTP Handler 和 OpenAPI。管理层复用 `execution.Scope`、durable 与 budget，核心不新增 PostgreSQL、contrib 或 Harness 依赖。

### 修复

- Agent 停用后拒绝通过 Fork 创建新 Session；重新启用可重试先前拒绝的请求，已成功请求的幂等重投仍返回原响应。

### 迁移与验证

- 通用管理入口由 contrib 迁入核心，直接使用 `github.com/kart-io/goagent/management`；领域错误使用 `errors.ErrManagement*`，JSON 使用 `codec/json`。不保留旧根包转发、错误别名或版本回退，详见[管理层迁移指南](docs/guides/MANAGEMENT_MIGRATION.md)。PostgreSQL 实现、数据库集成案例与可选 Harness 适配仍在 contrib。
- 已归档 20 组 HTTP 与数据库扩展案例、DeepSeek 与 Gemini 真实模型案例及验收可靠性修复。真实模型验证覆盖审批续跑、多轮会话、精确 Fork、版本绑定和实际用量；合成退款只写入隔离数据库。

## [0.50.0] - 2026-11-08

### Changed

- **破坏性**：共享常量和默认策略统一使用 `constants`，错误统一使用 `errors`；工作流起止、多 Agent 完成标记、会话事件及工具名称的旧入口已删除，不保留转发别名。调用方按[常量迁移指南](docs/guides/CONSTANTS_MIGRATION.md)更新导入和符号。
- **破坏性**：`tools.WithMiddleware` 只接受 `middleware.ToolMiddlewareFunc`，删除旧钩子生命周期；状态对象须显式传 `.Wrap`。日志按每次调用独立计时，不修改调用方参数，错误时保留部分结果。见[工具中间件指南](docs/guides/TOOL_MIDDLEWARE.md)。
- **破坏性**：子图审批统一使用 `workflow.WithResume` 和结构化 `ResumeRequest`，不再识别裸审批键；叶子中断及普通持久操作的原始输入仍由 `durable.WithResume` 提供。无载荷与显式 JSON `null` 保持区别。
- 在线持久操作只接受 operation-v2；旧 operation-v1 须显式离线迁移，不能删除账本后强行重跑。检查点故障切换后保持副库权威，不因主库重新健康自动切回。

### Added

- `core/durable/migrate.OperationsV1`：默认只读预览，显式 `Apply` 才按有序锁和原子 `SaveAll` 转换目标账本；保留身份、输入指纹、结果、次数及业务数据，不执行业务回调。提供[操作步骤和可执行示例](core/durable/migrate/README.md)。
- 退役接口与无效配置的 AST 门禁：覆盖别名、匿名嵌入、函数变量及接收者别名，防止旧入口回流；合法领域类型、现行 JSON facade 与崩溃恢复契约保持。
- 格式化业务错误统一使用现有 `Newf`/专用构造器并补齐分类和组件，保留合法 `%w` 错误链；治理检查覆盖 `fmt` 导入别名及 `%%w` 转义。
- 框架错误统一由 `errors` 包处理：清理68个历史哨兵，统一保留46个实际使用的对象，保持身份与文本并提供错误码；45处即时业务错误补齐分类及组件。旧领域错误入口删除，文案改为 `Message*`，已联动案例和扩展；详见错误处理迁移指南。
- 顶层 `constants` 包按领域集中维护共享常量与默认值；错误码、错误分类及提示由 `errors` 包按领域维护；共享协议常量的旧转发入口全部删除，直接使用 `constants`；`Provider` 具名类型及8个typed枚举一并迁入中央，精确值及其余常量类型保持不变。见[常量迁移指南](docs/guides/CONSTANTS_MIGRATION.md)；错误入口迁移到 `errors`，见错误处理迁移指南。导入检查约束常量包只依赖标准库。
- MiniMax 国内 Anthropic 有界回归入口与每周验证矩阵：最多三个请求、一次合成工具效果，验证精确参数、回执纠正及零新增请求重放，不生成报告文件。
- `scripts/stabilitysoak`：可配置时长的离线混合长稳验证，默认24小时；验证治理、会话、恢复、审批和取消，检查资源采样门槛并提供仅本机可读的内存状态。
- `durable.WithReplayOnly`：`Do` 仅回放已完成记录，缺记录或未完成时返回 `ErrReplayOnly`，不执行或核对新效果。

- `builder.WithOutputValidator`：不可被纠正额度跳过的最终输出验收，覆盖中间件、完成回调、工具直返、纯文本与持久回放；`core.StreamRunnable.WithFinalValidator`在外层完成回调后验收。
- `builder.WithDispatcher`、`execution.NewGovernedBuilder`及治理配置报告：统一工具集合，显式预算/期限/授权/有限准入与排队，并检查运行使用创建时的Scope.Bind。
- `workflow.DurableConfig.StateVersion/Components`、`DurableGraph.Manifest/CheckCompatibility`：恢复版本声明与只读批量升级检查，空声明保留旧计划摘要；不自动迁移或授权恢复。
- 长会话、大工具结果、共享/独立会话Go基准及离线治理恢复示例。兼容检查增加`-core-dir`，Makefile默认验证当前工作树。
- **迁移要求**：PreStep、RequestHook、TurnStopping、PromptSections/Contexts、SessionLog缺少原生工具流时，现在在BuildContext期拒绝，不能依赖静默忽略或运行期才报错。纯文本最终验收改用OutputValidator；WithDispatcher不能混用WithTools。详见[验收与治理指南](docs/guides/EXECUTION_ACCEPTANCE.md)。

- `codec` 包及子包 `codec/json`、`codec/yaml`：goagent 统一的数据格式编解码入口，所有 JSON、YAML 转换都经由它们，规则只在此定义一次；结构与 Kubernetes 一致（`k8s.io/apimachinery/pkg/util/json`、`sigs.k8s.io/yaml` 一种格式一个包，`runtime.Serializer` 按格式选择）。`json.Marshal`、`json.Unmarshal`、`yaml.Marshal`、`yaml.Unmarshal` 用于格式确定的场景，JSON 另有 `json.Encode`（每值一行）、`json.Decode`、`json.DecodeNext`、`json.NewDecoder`、`json.Valid`、`json.Compact`（与 v1 `json.Compact` 一样不改写字符串原文）；格式在运行时才确定时用 `codec.ByName`、`codec.ByExt` 取得 `Codec` 接口（`Name`、`Marshal`、`Unmarshal`），`codec.ReadFile(path, v, opts...)` 按扩展名读取文件；`codec.Convert(in, out)` 按 json 标签把 map 等通用值弱类型转换为结构体（原 `core` 插件桥直接使用 mapstructure），与 JSON 一致跳过 `json:"-"` 字段（mapstructure 原先会把输入中的键 `-` 赋给它）。
  - `codec/json` 的默认规则就是 v1 的全部默认选项（`encoding/json.DefaultOptionsV1()`，`GOEXPERIMENT=jsonv2` 下 v1 本身即 v2 加这组选项），编码字节、解码结果与错误都与 v1 相同：map 键排序，nil 切片与 map 编码为 `null`，转义 `<`、`>`、`&` 与 U+2028/U+2029，非法 UTF-8 替换为 U+FFFD；数字、布尔的 `omitempty` 仍省略零值，无导出字段的结构体（如 `errors.New` 的返回值）编码为 `{}`，`,string` 也作用于布尔与字符串字段，指针接收者的 `MarshalJSON` 只在值可寻址时调用，map 键不调用 `MarshalJSON`；解码到已有值时 `null` 保留原值，类型错误跳过该字段继续解码、返回第一个错误，语法错误不修改目标；解码容忍重复键，字段名按 `strings.EqualFold` 匹配，Go 数组接受任意长度的 JSON 数组，base64 忽略换行，时间按宽松 RFC 3339 解析；`time.Duration` 为整数纳秒。错误类型与 v1 相同：编码为 `UnsupportedValueError`、`UnsupportedTypeError`、`MarshalerError`，解码为 `SyntaxError`、`UnmarshalTypeError`、`InvalidUnmarshalError`。
  - `codec/yaml` 与 `sigs.k8s.io/yaml` 相同：解码先转为 JSON 再按 json 标签解码，编码先得到 JSON 再转为块风格 YAML，结构体无需 yaml 标签，`llm.LLMOptions` 的显式 `temperature: 0` 等自定义解码照常生效。按 YAML 1.2 解析，`y`、`no`、`on` 仍是字符串，形如日期的值保持原文，标量键转为字符串；只接受一个文档。编码按 JSON 词法单元构造 YAML 节点，不把 JSON 当 YAML 重新解析，含 DEL、C1 控制字符的字符串也能编码；`y`、`no`、`on` 等 YAML 1.1 布尔词、`<<` 与含制表符的字符串加双引号，PyYAML、`yaml.v2` 等 YAML 1.1 读取方不会误读。
  - `json.Strict` 用于配置文件：未知字段、重复键、非法 UTF-8 报错，字段名区分大小写，遇到第一个错误即停止并返回带 JSON 路径的 `SemanticError`，`time.Duration` 另接受 `30s`、`1m30s` 等字符串。
  - 其余代码只经 `codec` 及其子包拿结果：`codec/json` 提供类型 `RawMessage`（JSON 原文，公开 API 中原 `jsontext.Value` 均改为它，二者为同一类型）、`Number`、`Decoder`、v1 错误类型 `UnsupportedValueError`、`UnsupportedTypeError`、`MarshalerError`、`SyntaxError`、`UnmarshalTypeError`、`InvalidUnmarshalError`、`Strict` 的错误类型 `SemanticError`、`Option`，选项 `Strict`、`UseNumber`、`NoEscapeHTML`、`Indent`、`IndentPrefix`，YAML 函数也接受这些选项。`json.Encode` 复用编码器，逐行写事件的分配与复用单个编码器相同。
  - `scripts/apicheck` 检查除 `codec` 及其子包外的全部代码（含测试与 `examples/`）不导入 `encoding/json`、`encoding/json/v2`、`encoding/json/jsontext`、`encoding/xml`、YAML 库、mapstructure 及 sonic、json-iterator、go-json、easyjson、gjson、sjson、jsonparser、go-toml、BurntSushi/toml 等第三方格式库；`utils`、`cache` 可导入 `codec` 及其子包，`codec` 及其子包只相互依赖，不依赖 goagent 其他包。
- `llm.LLMOptions` 实现 `UnmarshalJSONFrom`，自定义解码沿用调用方的解码选项（如 `json.Strict` 的未知字段报错与时长字符串）。
- 可从配置文件加载的配置类型补齐 json 标签，字段名为 snake_case（如 `cache.CacheConfig` 的 `default_ttl`、`observability.TelemetryConfig` 的 `trace_endpoint`），函数、接口、Logger、Store 等不可加载的字段为 `json:"-"`；涉及 `cache`、`core`（`TimeoutConfig`、`InterruptConfig`、`LifecycleManagerConfig`、`RunnableConfig`、`RetryPolicy`）、`core/checkpoint`、`core/durable.OperationPolicy`、`core/execution`、`builder`（`RetrievalConfig`、`contextpolicy.OffloadConfig`）、`devtools`、`llm`、`llm/cache`、`llm/common`、`memory`、`observability`、`tools`、`tools/middleware`、`utils/httpclient`、`workflow.DurableConfig`。这些类型原先按 Go 字段名编码，自行用 JSON 编码过它们的调用方需改用新字段名；goagent 不持久化这些类型，意图指纹与持久记录不受影响。`builder.AgentConfig` 保持既有的 Go 字段名格式。
- `examples/skills/02-weather-skill` 改用 `codec.ReadFile`，主模块不再依赖 `gopkg.in/yaml.v3`。
- `json.Pretty`：两空格缩进的编码选项，`Marshal` 与 `Encode` 均可使用，替代各处的 `json.Indent("  ")`。
- `tools/toolargs`：`Parse` 解析模型给出的工具参数，float64 表示不了的数字保留为 `json.Number`；`Validate` 按原文精确校验 schema 的数值约束；`Float64`、`Compare`、`IsInteger` 供工具读取与比较 `json.Number`。
- `llm.ToolCall.ArgumentsObject`：解析 `Arguments` 并要求是 JSON 对象。

### Changed

- JSON 编解码全部改用标准库 `encoding/json/v2` 与 `encoding/json/jsontext`，最低 Go 版本升为 1.27.0，开发工具链为 Go 1.27.3。迁移保持既有编码结果：数字、布尔、指针、接口字段的 `omitempty` 改为 `omitzero`，结构体字段去掉 v1 中本就不生效的 `omitempty`；持久意图、事件、会话、工具结果等可能含 map 的编码按键排序；`time.Duration` 仍编码为整数纳秒；Dispatcher 日志回放的工具结果中数字仍为 `json.Number`。工具参数 Schema 把 `omitzero` 字段视为可选。
- `workflow.DurableGraph` 每个节点执行前保存的意图快照只更新位置与键，状态沿用上一次提交的原文，不再重新编码：每个节点少一次状态编码，8 节点图在内存存储上耗时与内存各降约 9%，`FileStore` 上内存降约 8%。从旧版本写入的检查点恢复时，意图快照保留原文，不再改写为当前版本的编码。
- 调用方自己直接调用 `encoding/json/v2` 时默认行为与 `codec/json` 不同：nil 切片与 map 编码为 `[]`、`{}`，不做 HTML 转义，拒绝非法 UTF-8 与重复键，字段名精确匹配，数字、布尔的 `omitempty` 不省略零值，拒绝编码无导出字段的结构体（含非 nil 的 `error` 字段），`,string` 不作用于布尔与字符串，遇到类型错误立即停止解码，错误为 `SemanticError`；编码含 `time.Duration` 字段的类型（如 `observe.Event`）会报 `no default representation`。与 goagent 交换数据时使用 `codec/json`；`json.RawMessage` 与 `jsontext.Value` 是同一类型，已有代码无需改动即可传入。
- 模型给出的工具参数中，float64 能精确表示的数字仍是 `float64`，大整数（如雪花 ID）与高精度小数改为 `json.Number`，校验、`Authorize`、审批、durable 意图、缓存键与执行看到同一个值；原先这类数字被舍入，类型化工具声明 `int64` 也会拿到错误的值。数字所在位置的 schema 用到 `anyOf`、`patternProperties`、元组 `items` 等无法精确判断的关键字时作为参数错误交还模型；舍入后才越界的合法值（如 `9007199254740993` 对 `multipleOf: 3`）会被保守拒绝。超出 float64 范围的数字（如 `1e400`）仍视为无效参数。
- `core/state` 深拷贝解码回原值的类型：结构体不再变成 map，`time.Time`、`uint64` 大数与 `json.Number` 保持原类型。

### Removed

- `tools.ToolCall` 兼容别名；使用 `ToolCallRequest`。删除旧 `core/execution` 流协议及 `core/streaming_alias.go`，使用现行泛型 `Runnable/StreamRunnable`。
- 通用缓存的 `InMemoryCache/LRUCache/MultiTierCache`、对应构造器及专属 `CacheEntry`；`CacheConfig` 删除无执行路径的 `Type/MaxSize/CleanupInterval`。`SimpleCache` 只提供自身 TTL 契约，不作为 LRU 或多级能力的等价替代。
- Runtime 无效配置和指标容器、Runnable 空重试配置，以及检查点的 `FailbackDelay` 与无调用切回方法。RuntimeManager 改为零参构造；模型恢复使用真实的 Builder `RequestError` 路径。完整接口清单见[兼容入口迁移指南](docs/guides/COMPATIBILITY_CLEANUP.md)。
- `utils/json` 包与 `github.com/bytedance/sonic` 依赖：改用 `codec/json`；`Marshal`、`Unmarshal`、`RawMessage`、`Number` 改用 `codec/json` 中的同名函数与类型，`MarshalIndent` 改用 `json.Marshal(v, json.Indent(...))`（缩进与前缀只能含空格与制表符），`Decode` 改用 `codec.Convert`，`Get`、`GetString` 等路径查询没有替代。

### Fixed

- 并发工具回放测试采用可取消的入场屏障，保留模型请求数、真实工具执行数和并发峰值断言，消除日志 I/O 耗时导致的时序性误报；生产执行逻辑不变。
- 存储、会话和缓存输入输出取得独立快照；Update 错误、panic 或复制失败不发布部分记录、版本和事件，业务绝对 TTL 与缓存淘汰期限独立维护。
- 修复 Runtime 注册表并发、状态读写锁活性、配置池重置、完成回调错误传播及取消边界；TypedState 保持数组、字节、时间和大整数的具体类型与精确值。
- 检查点提交与复制入队保持顺序，副库复制与切换共享屏障，旧任务不覆盖切换后的写入或复活已删除数据；会话首次写入中断可安全恢复。
- 工具缓存保留完整输出及所有权，注入资源不被默认工厂误创建或关闭；实际工具选择与请求模型成本统计接入真实执行路径。同步更新本仓示例和评测入口。
- Builder 构建时复制配置与元数据容器，后续配置不再追溯修改已有 Agent，记忆与检查点使用一致的会话身份。
- 旧 `ChainableAgent` 保留多节点之间的任务、会话与选项，标准调用使用节点的 `Invoke`；流式、批量、管道和配置副本接入同一链执行源。
- Runtime 工具的存储操作继承本次调用的上下文；偏好工具仅在明确不存在时创建记录，读取故障不再覆盖已有数据。
- 旧工具执行器检查空结果和失败状态，失败或业务拒绝不再满足依赖节点的成功条件；结果校验失败不自动重试。
- 会话日志记录 system 与工具定义的清空，跨轮导出不再保留已移除的配置。
- 旧工具执行器拒绝超时后的成功结果，且不自动重试已报告成功的迟到操作；执行前及退避期间响应父上下文取消。
- 会话日志的最后一个已完成持久轮次支持同执行键重建重放，不重复追加输入、消息或轮次；完成重放禁止创建新持久操作，最终输出验收仍生效。

- Anthropic 原生 `ProviderState` 续接时直接回放 `tool_use.input` 的 JSON 原文，避免 SDK 解码到 `any` 后再次舍入大整数与高精度小数；保留思考块签名。修复覆盖持久化后的实际续接分支。
- 同时传入 `json.Strict` 与 `json.UseNumber` 时，后一个选项的解码钩子不再覆盖前一个。
- `codec/yaml` 解码保留 float64 表示不了的数字原文，配合 `json.UseNumber` 可得到精确值。
- `json.Encode` 编码失败时不写出任何内容，逐行 JSON 不会留下半条记录。
- Gemini 回放时丢弃编码为 `{}` 的 part（含空 `thoughtSignature`、`partMetadata`），避免请求被拒。
- Anthropic 回放历史工具调用时发送参数原文，大整数不再被改写。Gemini SDK 构造请求时自行经 float64 转换，仍会丢精度。

### 升级须知

- 本版本包含公开 API 删除和配置收敛，按 0.x 约定升级 minor；请先完成[接口迁移](docs/guides/COMPATIBILITY_CLEANUP.md)，严格配置解码会拒绝已删除的键。
- 有 operation-v1 账本时，先停写、备份，在相同 Store/Scope 下提供明确身份清单，执行[离线迁移](core/durable/migrate/README.md)的预览、应用和复核后再恢复写入。迁移不是在线兼容开关，也不替代宿主授权、业务版本校验或外部效果核对。
- 已构建的 Agent 现在持有配置快照；修改 Builder 后需重新构建才能应用新配置。状态、存储及嵌套业务对象仍按引用共享，跨会话使用独立 Builder。
- 直接使用旧 `ToolExecutor` 的工具须显式返回 `Success=true` 表示成功；空结果和普通失败结果会报告错误，业务拒绝不再解锁依赖节点。
- goagent 经 `codec/json` 编码持久数据，与 v1 逐字节一致，调用方放入持久状态的自定义类型（含带 `omitempty` 的数字、布尔字段）编码结果也不变；JSON 编码保持不代表账本版本兼容，operation-v1 须按上述步骤迁移，现行 v2 仍须通过原身份及业务版本校验才能恢复。回归测试覆盖 HTML 转义、非法 UTF-8、`omitempty` 与 nil 的编码。
- 按 map 读取数值参数的工具：大整数与高精度小数现在是 `json.Number`，`args["x"].(float64)` 会取值失败，改用 `toolargs.Float64(args["x"])`；需要精确值时直接使用 `json.Number`。类型化工具（`tools.NewTypedFunctionTool`）无需改动。

## [0.49.0] - 2026-11-05

### Added

- `make test-frameworkbench`、`make test-contracts`、`make compatibility`：独立评测只读依赖、公共执行契约和本地关联仓库验证入口。跨仓验证包含嵌套模块，使用临时 modfile 及受控 GOFLAGS 覆盖测试和子构建的依赖，保留通过、失败及跳过证据；Unix 上取消、SIGTERM 和超时会清理同进程组后代。
- 业务接入与故障恢复验收指南，记录本地退款及 PostgreSQL 接管、重启与同步提交的验证结果，明确真实业务接口仍需测试环境验收。

### Fixed

- `llm.Complete`（及 `llm.Chat`）：请求已取消或超时时不再调用提供方；取消与读流关闭/终态同时就绪时返回上下文错误，不再随机报告 `io.ErrUnexpectedEOF` 或成功；提供方返回 nil 流时直接失败，不再挂起到调用方超时。
- `tools/shell`：Unix 上超时或取消时结束同进程组后代，修复子进程持有输出管道使超时失效、并在超时后继续产生效果的问题；父命令结束后的输出等待有界，保留退出码、部分输出、`ExitError` 和上下文错误链。Shell、执行环境与跨仓验证器复用内部进程组机制。

### Changed

- 开发工具链统一为 `go.mod` 声明的 Go 1.26.10，最低版本仍为 Go 1.26.0；Makefile 清除陈旧 GOROOT，CI 按模块声明选择工具链。独立 frameworkbench 同步依赖并纳入 CI 契约检查。
- 整体覆盖率门槛由 45% 提高为 75%，新增 `multiagent` ≥85% 门槛；既有核心和 Provider 阈值不变。

## [0.48.1] - 2026-11-05

### Fixed

- Gemini 流式响应中不含任何字段的 part（如 Gemini 3 收尾帧的空文本）不再写入原生状态；此前带工具调用的下一轮回放会被 API 以 `required oneof field 'data' must have one initialized field` 拒绝。只带 `thoughtSignature` 的 part 仍原样保留。

## [0.48.0] - 2026-11-05

### Added

- 新增 `multiagent` 包：`Sequential`、`Loop`、`RouterSupervisor` 图构造器返回未编译的 `workflow.Graph`，由宿主选择 `Compile` 或 `CompileDurable`；`ParallelStep`、`AddStep`、`GuardRoute` 供手写组合流程复用；`SupervisorTools` 把成员 Agent 包装为模型工具；文本接力层 `Conversation`、`TextStep`、`TextNext`、`CloneConversation`、`MergeTurns`。路由无效时可转入 `Fallback`，错误满足 `errors.Is(err, multiagent.ErrInvalidRoute)`。与 v0.17 删除的旧 `multiagent` 同名，但 API 与语义不兼容，旧代码不能直接迁移。见[多 Agent 预置模式](docs/guides/MULTI_AGENT_PATTERNS.md)与离线示例 `examples/multi-agent-patterns`。
- 新增 `testing/mocks.ScriptedClient`：实现 `llm.ToolStreamClient` 的脚本化模型替身，按顺序匹配“请求断言 → 回复”，可回复结构化工具调用，收到额外请求时报错，并提供深拷贝的请求历史与按规则的匹配次数。
- `scripts/apicheck` 新增规则：基础与执行机制包禁止导入 `multiagent`，`multiagent` 禁止导入 `execution` 与 `plugin`。
- `workflow/refund.Service` 新增可选 `OnRegister` 钩子：`Register` 新插入申请后在同一事务内调用，可写入争议判定等与申请同生共灭的记录；返回错误时整个事务回滚，重复登记不调用，为 nil 时行为不变。

## [0.47.1] - 2026-11-04

### Added

- 覆盖率门禁增加 `core/durable`、`core/budget`、`workflow`、`builder` 模块阈值，按语句数加权统计；`make coverage` 与 CI 使用相同检查器，缺少关键数据时失败。检查脚本兼容 macOS 系统 Bash，可显式传入 profile 路径。

### Fixed

- 默认模型断言隔离 `ANTHROPIC_MODEL`，避免宿主模型配置使离线测试失败；模拟 Docker 的 Unix 测试不再依赖 macOS 缺少的 `setsid` 命令。

## [0.47.0] - 2026-11-04

### Added

- `workflow.ResumeRequest`、`DurableGraph.Resume` 与 `WithResumeHandler`：在已保存的审批暂停处接收人工输入，由宿主校验并更新业务状态；修改与放行原子落盘后继续执行。`RunRequest.Resume` 与 `workflow.WithResume` 分别支持 Runnable 入口和嵌套子图；无效输入保持等待，已消费的恢复键不能重复应用修改。新增 HITL 指南及离线通过/拒绝/编辑示例。
- `durable.AwaitInput`：工作流节点、并行分支与声明可中断的工具可以在执行中途等待人工输入，从检查点恢复；首次持久化的输入固定，非法 JSON 或校验失败时保持等待。`GraphSnapshot.Interrupts`、`ChildContinuation.Interrupts` 给出中断键，`Resume` 同时接受审批键与中断键。工具经 `FunctionToolBuilder.WithInterruptible(version)` 或 `tools.InterruptibleTool` 显式开启。`validate` panic 时按拒绝处理，panic 值不持久化，经新增的 `WaitError.Cause` 或 `ResumeRejectedError` 链可取得 `*errors.PanicError`。

### Changed

- 持久图节点返回中断等待时记为暂停而非失败；并行节点中分支等待不再取消兄弟分支。迁移：依赖“节点返回 `*durable.WaitError` 即失败”的宿主需改为处理 `ErrApprovalRequired` 与 `Snapshot.Interrupts`；已有工具开启中断时须提升版本，并等进行中的运行结束后再切换。`Interrupts` 非空时须用 `Interrupts[i].Key` 回应，不要用 `Key` 或 `ChildContinuation.ApprovalKey`（此时为空）。

### Fixed

- `core.InterruptManager` 不再忽略检查点保存错误：保存失败时释放中断 ID，不发布中断、不等待人工响应，也不执行后续业务。该管理器的等待状态仍限于进程内，跨进程恢复使用持久图。
- PR 导入分层检查移除已删除的 `--strict` 参数，避免在运行测试前失败。
- Makefile 按库项目执行 `go build ./...`，跨平台目标仅检查编译；`make run` 默认运行离线宿主示例，可通过 `EXAMPLE` 指定示例，CI 同时验证这两个入口。删除依赖不存在的统一应用二进制的安装、容器和初始化目标，迁移见开发指南。
- 中英文 README、Builder 与执行契约文档移除旧同步入口和本地 MCP 工具箱的过期能力描述；快速入门补齐 v0.43–v0.46 的迁移清单，开发指南同步 Go 与 lint 工具版本。

## [0.46.0] - 2026-11-04

### Added

- `interfaces.RetrievalRequest`（`Query`、`TopK`、`Filter`）与可选接口 `interfaces.RequestRetriever`，用于按租户、权限等元数据过滤检索结果。`builder.RetrievalConfig.Filter` 按请求（通常从 ctx）生成过滤条件：检索器未实现 `RequestRetriever` 时 `Build` 返回配置错误，`Filter` 返回错误或空条件时本次执行失败且不调用模型，不会退回无过滤检索。

## [0.45.0] - 2026-11-04

### Changed

- **破坏性**：`llm/cache.EmbeddingProvider` 只保留 `Embed`，删除 `cache.OpenAIEmbeddingProvider`、`cache.OpenAIEmbeddingConfig` 以及 `MockEmbeddingProvider` 的 `EmbedBatch`、`Dimension`。语义缓存只调用 `Embed`，自带的 OpenAI 实现与 `providers.OpenAIProvider.Embed` 重复。`OpenAIProvider.Embed` 改为使用 `llm.WithEmbeddingModel` 指定的模型，未指定时仍为 `text-embedding-ada-002`。迁移：`cache.NewOpenAIEmbeddingProvider(&cache.OpenAIEmbeddingConfig{APIKey: k, BaseURL: u, Model: m})` 改为 `providers.NewOpenAIWithOptions(llm.WithAPIKey(k), llm.WithBaseURL(u), llm.WithEmbeddingModel(m))`；注意原实现默认 `text-embedding-3-small`，新默认为 `text-embedding-ada-002`，两者向量不兼容，已有缓存需按原模型显式指定或清空重建。

## [0.44.0] - 2026-11-04

### Changed

- **破坏性**：核心向量统一为 `[]float32`，涉及 `llm.EmbeddingClient.Embed`（OpenAI、Gemini、DeepSeek 实现）、`memory.TextEmbedder`、`memory.VectorStore.Add/Search`、`memory.SearchResult.Embedding`、`interfaces.Document.Embedding` 与 `interfaces.Case.Embedding`。上游 SDK、`memory.MemoryEntry`、`SimpleVectorStore`、语义缓存与 contrib `retrieval.Embedder` 本就是 float32，原先 `StoreTyped` 一次写入要在 float32 与 float64 间转换四次；现在去掉了这些转换，`memory.SimpleEmbeddingModel` 等 `EmbeddingModel` 也能直接传给 `WithEmbedder`。迁移：自定义 embedder 与 `memory.VectorStore` 实现把签名中的 `[]float64` 改为 `[]float32`；构造 `Document`/`Case` 时向量字面量改为 `[]float32{...}`；需要 float64 计算的调用方自行逐元素转换。JSON 序列化格式不变。

## [0.43.1] - 2026-11-04

### Fixed

- `llm/providers`：`WithCustomHeaders` 对 OpenAI、Kimi、SiliconFlow、Ollama、Anthropic 与 Gemini 不生效，只有 DeepSeek 带上了自定义请求头；其中 Kimi、SiliconFlow、Ollama 与 Anthropic 是 0.43.0 改用 SDK 时丢失的。现在所有内置 Provider 都会发送，并覆盖 SDK 设置的同名头。只认 `x-api-key` 的 Anthropic 网关可用它补发该头。

## [0.43.0] - 2026-11-04

### Fixed

- `llm/providers`：OpenAI 兼容服务（含 DeepSeek、Kimi、SiliconFlow、Ollama）的上游对流式请求回了以换行结尾的普通 JSON（如代理不支持 SSE）时，go-openai 返回内含空 `*openai.APIError` 的错误，构造 `ProviderError` 时解引用导致读流 goroutine panic、进程退出。现在报告"上游返回的不是 SSE 事件流"。
- `builder`：`WithInputSerializer` 只作用于已删除的同步路径，`AsRunnable`、`ExecuteStream` 与 `Start` 一直用 `fmt.Sprint` 序列化输入，用它做脱敏时原文仍会发给模型并写入记忆。现在所有入口都经过配置的序列化器；传入 nil 时 Build 报错。
- `core/checkpoint`：`InMemorySaver.Save` 保存的是调用方对象的引用。Builder 每轮传入同一个运行时状态，之后的修改会改写已保存的检查点，历史中各版本也都指向同一对象。现在保存时复制一份。

### Changed

- **破坏性**：`llm.Client` 只保留 `CompleteStream` 与 `Provider`；`llm.StreamClient` 并入 `llm.Client`，`ToolStreamClient` 改为内嵌 `Client`。同步与流式两套实现各自处理参数、错误与用量，Builder 早已只走流式路径。新增 `llm.Complete(ctx, client, req)` 与 `llm.Chat(ctx, client, messages)` 收集流为完整响应：只有无错误的终止块算完成，流在终止块前关闭返回 `io.ErrUnexpectedEOF`。迁移：`client.Complete(ctx, req)` 改为 `llm.Complete(ctx, client, req)`，`client.Chat(ctx, msgs)` 改为 `llm.Chat(ctx, client, msgs)`，`ChatStream(ctx, msgs)` 改为 `CompleteStream(ctx, &llm.CompletionRequest{Messages: msgs})`；自定义客户端实现 `CompleteStream`，只有同步实现时把结果作为一个 `Done` 块返回。
- **破坏性**：`llm/cache.CachedLLMClient` 与 `evaluation.BudgetClient` 改为实现 `CompleteStream`。缓存命中返回一个 `FinishReason` 为 `cache_hit` 的完整块，未命中时转发上游流，只缓存成功终止的回答；预算客户端在整条流结束前持有锁，按终止块的用量计账，调用方放弃读取时必须取消 ctx。
- **破坏性**：`builder` 未配置 `WithCheckpointer` 时不再创建 `checkpoint.NewInMemorySaver()`。该实例为每个 Agent 私有，`Initialize` 时必然为空，却在每轮自动保存时快照全部状态并无上限地追加历史。依赖默认检查点器的代码改为显式 `WithCheckpointer(checkpoint.NewInMemorySaver())`；`runtime.State` 本身在进程内跨轮保留，不受影响。
- **破坏性**：Builder 配置工具时要求 `llm.ToolStreamClient`，不满足时 `Build` 返回 `INVALID_CONFIG`，不再等到执行时才失败。迁移：工具场景的自定义客户端补上 `CompleteToolsStream`。Builder 回调的 `OnLLMEnd` 只由已删除的同步路径调用，现在不再触发；用量与结束通知改用 `OnEnd` 或 `WithUsageHook`。
- **破坏性**：`testing/mocks.MockLLMClient` 实现 `llm.ToolStreamClient`，可直接交给 Builder；`MockStreamingLLMClient.Stream(ctx, req) <-chan llm.StreamChunk` 改为标准的 `CompleteStream`，按 `SetStreamChunks` 发送增量，最后是终止块。
- **破坏性**：`AnthropicProvider` 改用官方 SDK `github.com/anthropics/anthropic-sdk-go/v2`，实现 `StreamClient` 与 `ToolStreamClient`，可用于 `AsRunnable` 与原生工具循环；思考块经 `ProviderState` 回放。迁移：SDK 发送 API 版本 `2026-10-21`，该版本拒绝 `temperature`、`top_p`、`top_k`，Anthropic 请求不再携带温度与 top_p（Claude 4.7 及之后的模型本就只接受默认值，更早的模型将失去非默认温度）；默认模型由 `claude-3-5-sonnet-20241022` 改为 `claude-opus-5-5`；不再内置 3 次重试，改用 `WithRequestError(n, builder.RetryTransient(n, backoff))`；API Key 改以 `Authorization: Bearer` 发送；删除 `AnthropicRequest`、`AnthropicMessage`、`AnthropicResponse` 等手写协议类型与只服务于它们的常量（`AnthropicAPIVersion`、`AnthropicMessagesPath`、`HeaderAnthropicVersion`、`SSEDataPrefix` 等）。
- **破坏性**：Kimi、SiliconFlow、Ollama 改为 `OpenAIProvider` 的预设，删除各自手写的 HTTP 客户端，从而支持结构化流、原生工具流与 `AsRunnable`。`NewKimiWithOptions`、`NewSiliconFlowWithOptions`、`NewOllamaWithOptions`、`NewOllamaClientSimple` 改为返回 `*OpenAIProvider`（`KimiClient`、`SiliconFlowClient`、`OllamaClient` 删除），`Provider()` 仍返回各自身份；预设不声明 Embedding、视觉与 JSON 模式，不接受显式推理配置。迁移：Ollama 改走 `/v1` 兼容端点，默认地址变为 `http://localhost:11434/v1`，自定义 `OLLAMA_BASE_URL` 须补上 `/v1`；`ListModels()` 改为 `ListModels(ctx)`，读取 `/models`。

### Removed

- **破坏性**：`interfaces` 中无使用方的旧协议与推理类型：`Agent`、`Runnable`、`Input`、`Output`、`Message`、`StreamChunk`、`Plan`、`Step`、`State`，`Checkpointer`、`Checkpoint`、`CheckpointMetadata`，`ReasoningPattern` 及 `Reasoning*`、`ThoughtNode`、`ProgramCode`、`SkeletonPoint`、`ReasoningStrategy` 与 `Strategy*` 常量。迁移：`interfaces.Agent/Runnable` 改用 `core.Runnable[I, O]` 或 Builder 的 `AsRunnable`（残留用法会编译失败）；检查点改用 `core/checkpoint.Checkpointer`，持久执行用 `core/durable`；推理策略已在 v0.17.0 删除，无替代。
- **破坏性**：`memory.Embedder` 与 `llm.BatchEmbeddingClient`、`llm.CapabilityBatchEmbedding`：没有使用方，也没有 Provider 实现批量接口。迁移：单条向量用 `llm.EmbeddingClient`，`memory.WithEmbedder` 接收 `memory.TextEmbedder`。
- **破坏性**：`errors` 中随 `planning`、`multiagent` 包遗留的错误码 `PLANNING_FAILED`、`PLAN_VALIDATION`、`PLAN_EXECUTION_FAILED`、`PLAN_NOT_FOUND`、`MULTIAGENT_REGISTRATION`、`MULTIAGENT_CONSENSUS`、`MULTIAGENT_MESSAGE` 及对应的 `NewPlan*Error`、`NewPlanningError`、`NewMultiAgent*Error`。迁移：宿主需要时在自身包内定义错误码，用 `errors.New(code, msg)` 构造。
- **破坏性**：Cohere 与 HuggingFace Provider（`NewCohereWithOptions`、`NewHuggingFaceWithOptions`、`ProviderCohere`、`ProviderHuggingFace` 及其环境变量、默认值常量）与 `examples/llm/cohere`、`examples/llm/huggingface`，连同只服务于它们的 `common.MessagesToPrompt`、`common.DefaultPromptFormatter`。二者只有同步实现，无法用于 `AsRunnable` 与原生工具循环，下游没有使用方。迁移：服务提供 OpenAI 兼容端点时用 `NewOpenAIWithOptions(llm.WithBaseURL(...))`；检索重排的 `CohereReranker` 在 goagent-contrib，不受影响。
- **破坏性**：进程内工具箱 `mcp/core`、`mcp/toolbox`、`mcp/tools` 及 `examples/mcp`，连同 `tools.ValidateToolSchema`、`tools.ValidateInputWithSchema`。它不经 MCP 协议，`MCPTool` 也无法转换为 `interfaces.Tool` 交给 Agent，注册、权限与调用历史与 `tools.Registry`、`tools.Dispatcher`/`Pipeline` 重复。迁移：工具实现 `interfaces.Tool`（或用 `tools.NewFunctionTool`）经 `builder.WithTools` 注册，权限与审批用 `tools.Pipeline` 与 `tools/policy`；HTTP 请求用 `tools/http`；连接 MCP 服务器用 `mcp/remote`。
- **破坏性**：`ConfigurableAgent.Execute` 与 `ExecuteWithTools`，以及只服务于它们的同步处理器、基于单个 prompt 的旧工具循环和 `ExecuteStream` 中的旧工具选择路径。`Execute` 不执行工具，与 `AsRunnable` 语义不同；两条入口还各自绕开了持久日志、根预算、`WithOffload` 与 `WithReturnDirectTools`，只能在运行时报错拦截。迁移：改用 `agent.AsRunnable().Invoke(ctx, input)`，它会执行已配置的工具，需确认工具副作用与预算；中间件、`errorHandler`、`OnError`、`OnEnd` 照常经过。
- **破坏性**：`llm.ToolCallingClient`、`llm.TokenStreamingClient`、`HasToolCalling`、`HasTokenStreaming`、`AsToolCaller`、`llm.ToolCallResponse`、`llm.ToolChunk`，`llm/common` 的 `ToolCall`、`ToolCallResponse`、`ToolChunk`，以及 OpenAI、DeepSeek、Gemini、Anthropic Provider 的 `GenerateWithTools`、`StreamWithTools` 和字符串流 `Stream(ctx, prompt)`（`DeepSeekStreamingProvider`、`GeminiStreamingProvider` 上的同名方法随之消失）。`llm.FullClient` 改为组合 `ToolStreamClient`。迁移：能力探测用 `HasToolStreaming`/`AsToolStreamClient`；工具调用用 `CompleteToolsStream`，完整的 `ToolCalls` 只在成功终止块中出现；字符串流改用 `CompleteStream` 读取 `Delta`，并检查块上的 `Error`。
- `scripts/apicheck` 的 `-mode migration` 与 `-strict`：它只按名字匹配 `interfaces.Agent/Runnable` 与 `Execute/ExecuteWithTools`，这些 API 已全部删除，残留调用由编译器报出。`examples/llm/gemini-verify` 的默认套件随之由 `legacy` 改名为 `provider`，改测 `CompleteStream` 与 `CompleteToolsStream`。
- **破坏性**：内置 Provider 的 `Complete`、`Chat`、`ChatStream`、`IsAvailable`，`llm.HasStreaming`、`llm.AsStreamClient`，DeepSeek 手写协议类型（`DeepSeekRequest`、`DeepSeekResponse`、`DeepSeekMessage` 等）。同步 `Complete` 是流式路径之外的第二套请求实现，参数是其子集；`IsAvailable` 会发一次计费的最小补全，OpenAI 兼容预设还固定用 `gpt-3.5-turbo` 探测，对 Ollama 等服务必然失败。迁移：完整响应用 `llm.Complete`；检查 Ollama 等兼容端点是否可达用 `OpenAIProvider.ListModels(ctx)`（读取 `/models`，不计费）。`testing/mocks` 与 `llm.MockStreamClient` 一并去掉这些方法，`mocks.MockLLMClient.Complete` 保留为脚本化响应的来源。

## [0.42.1] - 2026-11-04

### Fixed

- `llm`：额度耗尽不再按限流重试。服务端常以 429 报告额度或套餐用量耗尽，原先 `RetryTransient` 照常退避重发，直到用尽重试次数；MiniMax 实测每次请求为此白等数分钟。`ProviderError` 增加 `QuotaExhausted`，此时 `Retryable` 为 false，`ClassifyError` 归为新的 `ReasonQuota`（`ShouldFallback` 为 true）。OpenAI 兼容服务按 `insufficient_quota` 与 MiniMax 的用量上限（错误码 2056）识别。

## [0.42.0] - 2026-11-03

### Added

- `builder`：`WithReplayablePartialOutput` 声明调用方只使用最终结果或能丢弃中途输出。开启后模型请求输出了部分内容再失败时，`RetryTransient` 照常重发。DeepSeek 过载时常先输出几个字节再停住，原先这类失败一律不重试，`Invoke` 调用也是如此。

### Fixed

- `builder` 测试：已输出内容后不重试的用例原先用了不可重试的错误，没有真正覆盖这条规则，改用 503。

## [0.41.0] - 2026-11-03

### Added

- `llm`：`WithStreamIdleTimeout` 与 `WithStreamTimeout` 限制流式响应的空闲间隔与总时长，超过时中断并报告可重试的超时，`RetryTransient` 会重发尚未输出文本的请求。服务端过载时流常在首包后停住或一点点地发，原先只有等响应头的超时（`WithTimeout`），之后可以无限期等待；DeepSeek 实测单次请求被拖到 3～5 分钟，正常为数秒。默认不限制，目前作用于 OpenAI 兼容的工具流（含 DeepSeek）。

## [0.40.0] - 2026-11-03

### Added

- `builder`：`PromptScope` 增加 `Final` 与 `Deadline`，`ModelRequest` 增加 `Final`。最后一次请求不再提供工具，`PromptContext` 现在可以据此告诉模型直接作答、说明未完成的部分，也能按剩余时间提示收尾；Request 钩子可以按步骤调整推理强度。`PromptSection` 计算时二者为零值。

## [0.39.1] - 2026-11-03

### Fixed

- `llm/providers`：OpenAI 兼容的原生工具流（含 DeepSeek）在结束帧前断开时，返回的 `io.ErrUnexpectedEOF` 现在包成 `ProviderError`，`ClassifyError` 判为可重试，`RetryTransient` 会重发尚未输出文本的请求。原先它被归为未知错误，直接中止运行。`errors.Is(err, io.ErrUnexpectedEOF)` 仍成立。
- `builder`：`WithTimeout`（默认 5 分钟）到期时，`AsRunnable().Invoke` 与 `ExecuteStream` 有时报告 `io.ErrUnexpectedEOF` 而不是超时，调用方无法判断该调大超时。原因有两处：终态事件与已结束的执行 ctx 竞争而被随机丢弃；提供方在 ctx 结束后不发终态直接关闭流时，被当成连接中断。现在终态事件按调用方的 ctx 投递，流在 ctx 结束后关闭时返回 ctx 的错误。

## [0.39.0] - 2026-11-03

### Added

- `builder`：`WithToolErrorFeedback` 把可恢复的工具失败作为业务拒绝交给模型，不再中止运行，默认关闭。覆盖本轮未提供的工具、参数不是 JSON 对象（持久运行中同样生效），以及工具返回 error（仅非持久运行：失败结果不入日志，恢复时会重新执行）。运行 ctx 已结束、预算耗尽、panic 与持久等待仍中止。
- `builder`：`Stopping.Blocked`，本轮由 TurnStopping 发起的续跑次数，不含 Steer 唤醒。验证类钩子据此限制重试，用户 Steer 后仍会执行。

### Changed

- `builder`：TurnStopping 只在续跑后还剩至少一步带工具的请求时执行。原先倒数第二步也会续跑，但下一步不提供工具，模型无法按反馈修改。额度不足、没有询问钩子就结束时，结果元数据记 `turn_stopping_skipped: true`，宿主可据此识别未经确认的答复。

### Fixed

- `tools/policy`：带 Command 的拒绝与询问规则不再能被绕过。原先命令含 `;&|$` 或引号时一律不匹配带 Command 的规则，与整工具放行规则同时存在时 `git push && true` 会被放行；`/usr/bin/git push` 也不匹配 `git push`。现在拒绝与询问规则按首词文件名比较，命令无法判断时至少裁决为 Ask。放行规则仍精确匹配。

## [0.38.1] - 2026-11-03

### Fixed

- `harness/env`：`DockerExecutor` 超时或取消落在容器创建期间时不再留下容器。原先 `docker run` 被中断后守护进程仍会建好容器，随后的删除找不到它。现在先创建再启动，创建不随 ctx 取消（上限 1 分钟），镜像不在本地时先拉取；容器没能启动时退出码仍与 `docker run` 一致（127、126）。

## [0.37.0] - 2026-11-02

### Added

- `builder`：`Handle.SteerOnce` 按键去重。持久运行中键与输入原子落盘，投递方崩溃后重投、输入已被领取或进程已重启都不会产生第二条。
- `core/durable`：`Inbox.AppendOnce`。
- `builder`：`WithInterruptedModelResend` 让持久运行恢复时重发被进程停止或崩溃打断的模型请求，同一回合最多 3 次。默认不开启，因为可能重复计费；每次重发各占一份预算，额度不足时不发送。
- `core/durable`：`OperationPolicy.RetryInterrupted` 和 `OperationAttempt`。

### Changed

- `core/durable`：操作执行中 ctx 被取消时，失败分类一律记为 `canceled`，不再取决于函数返回的错误是否包含 `context.Canceled`。

## [0.36.1] - 2026-11-02

### Fixed

- `builder`：在工具里运行的子 Agent 继承父 Agent 的 ctx，会领取父 `Handle` 的 `Steer`、`Inject` 输入并被唤醒多跑一轮，父 Agent 收不到这些输入。
- `builder`：父 `Handle` 的 Followup 轮次中，工具里运行的子 Agent 会继承父 Agent 上一轮的对话。权限更窄的子 Agent 因此能看到父 Agent 的内容。

## [0.36.0] - 2026-11-02

### Added

- `durable.Store.SaveAll`：把多个 ID 的快照作为一次原子写入。`durable.FileStore` 用提交日志实现，提交点之后崩溃也会前滚。
- `session.Store.AppendAll`：把多个会话的追加作为一次原子提交，任一序号不匹配时都不写入。
- `durable.OpenInbox`：保存运行中输入的持久收件箱。
- `core/durable/storetest` 与 `core/session/sessiontest` 增加批量写入的一致性用例。

### Changed

- **破坏性变更**：`durable.Store` 和 `session.Store` 接口各增加一个方法，自定义实现须提供 `SaveAll` 或 `AppendAll`。写入前可用 `durable.ValidateWrites`、`session.ValidateBatches` 检查参数，再用上述一致性用例验证。
- **破坏性变更**：持久运行中的 `Handle` 输入方法在写入持久收件箱后才返回，写入失败时返回错误，宿主要处理这个错误。
- **破坏性变更**：用同一执行键再次 `Start` 时，`Handle` 会恢复未领取的输入，并按记录的批次继续 Followup 轮次。原来由宿主重建 Followup 的代码要删除重复提交，否则同一批输入会多处理一次。

### Fixed

- `builder.Handle`：持久运行中，入队成功的输入在被领取前随进程退出而丢失；已领取的 Followup 批次在下一轮完成前崩溃也会丢失。

## [0.35.0] - 2026-11-02

### Changed

- **破坏性变更**：`mcp/tools.ReadFileTool` 实现了 Schema 中已声明的 `encoding` 参数：未知编码返回 `INVALID_INPUT`，内容不符合编码（含默认的 `utf-8`）返回 `ENCODING_ERROR`。原来读取二进制文件会成功，但内容在 JSON 序列化时被静默损坏。读取二进制文件请不要使用此工具。
- **破坏性变更**：图的节点取消后，`workflow` 会等节点结束才返回，因此节点必须响应取消并关闭流；忽略取消的节点会阻塞图，直到它自行结束。
- `core/middleware`：某个中间件的 `OnBefore` 失败且链终止时，已进入的中间件会收到 `OnError`，可经 `RequestFromContext` 收尾。原来它们得不到任何通知。

### Fixed

- `workflow`：经 `Adapt` 的节点被取消后，图不等节点结束就返回，`AddParallel` 失败时兄弟分支的清理和副作用会发生在图返回之后。
- `ObservabilityMiddleware`：靠后的中间件 `OnBefore` 失败时，span 不结束、活跃计数不归还。

## [0.34.0] - 2026-11-02

### Changed

- **破坏性变更**：最低 Go 版本升至 1.26.0，CI 同步使用 Go 1.26。修复 `golang.org/x/net` 漏洞所需的版本要求 Go 1.26；构建时请使用 Go 1.26.10 或更高版本，以包含标准库的安全修复。
- 升级依赖以修复 `govulncheck` 报告的漏洞：OpenTelemetry 1.38 → 1.47、`google.golang.org/grpc` 1.76 → 1.85、`golang.org/x/net` 0.47 → 0.62、`golang.org/x/text` 0.31 → 0.43、`golang.org/x/crypto` 0.44 → 0.58、`golang.org/x/sys` 0.41 → 0.49。
- **破坏性变更**：`mcp/tools.ShellExecuteTool` 不再返回 `Success: true` 的占位结果，改为返回 `NOT_SUPPORTED` 错误。它从未执行过命令；需要执行命令请使用带白名单的 `tools/shell`。
- **破坏性变更**：`BooleanOutputParser` 改为按整词匹配，无法判定的文本返回错误，而不再因子串命中给出结果。例如 `nothing` 原来返回 `false`，现在报错。
- `mcp/tools.WriteFileTool` 拒绝未知的 `mode`，原来会按覆盖写处理。
- `middleware.ObservabilityMiddleware` 的 `error.type` 指标标签改用错误码或错误类型，不再使用错误消息，依赖原标签值的看板需要调整。
- `builder` 与 `llm/providers` 的两条错误信息改为小写开头（`agent usage requires ...`、`gemini does not support reasoning effort ...`），以符合 staticcheck ST1005。按完整文本匹配这两条错误的调用方需同步调整。

### Added

- `core/middleware.RequestFromContext`：`OnError` 可取得当前请求，用于收尾保存在 `Metadata` 中的状态。
- `mcp/tools.JSONParseTool` 实现了 Schema 中已声明的 `path` 参数，支持 `$.a.b[0]`，结果写入 `value`。

### Fixed

- `ObservabilityMiddleware`：handler 失败时 span 不结束、活跃计数不归还；`RecordToolCall`、`RecordLLMCall` 把错误记到调用方的父 span 上。
- `BooleanOutputParser`：`incorrect`、`不是` 被判为 `true`。
- `JSONOutputParser`：字符串值中的括号导致提取错误；`T` 为接口类型时 `GetFormatInstructions` panic。
- `ListOutputParser`：吃掉 `3D printing`、`1.5 apples` 开头的内容；逗号分隔的 `1, 2, 3` 丢失首项。
- `StructuredOutputParser`：无法解析到非字符串字段，现在按 `FieldSchema.Type` 转换，失败返回 `ErrTypeConversion`。
- `mcp/tools`：`list_directory` 对 `.` 或隐藏目录递归时返回空结果；`search_files` 的 `max_results` 与 `http_request` 的 `timeout` 忽略 Go 整数。
- `LLMToolEmulatorMiddleware`：工具名缺失时 panic；`SetEmulateAll` 存在数据竞争。
- `ContextEnrichmentMiddleware`：同步富化器的 panic 未被捕获、`Timeout` 未生效，且结果写入与异步富化器存在数据竞争。
- `AdaptiveMiddleware`：`Metrics` 读写存在数据竞争；成功率从 0 起步导致规则在启动时误触发。
- `DynamicPromptMiddleware`：没有基础提示词时结果带前导空行。

## [0.33.0] - 2026-11-01

### Added

- 多 Agent 身份与 Token 归属：`AgentBuilder.WithAgentID` 标识角色；`budget.Controller` 新增 `RegisterAgent`、`ReserveAttributed`、`RecordEvidence`、`Attribution`，可按调用查询 Self、Inclusive 与 Root 用量。三者不可重复相加，见[多 Agent 指南](docs/guides/MULTI_AGENT_USAGE.md)。
- `budget.Config.MaxAgentCalls`：限制保存的调用节点数量。为 0 时取 `DefaultMaxAgentCalls`（1000），负值拒绝。
- Token 用量钩子：`AgentBuilder.WithUsageHook` 与 `budget.WithUsageHook`，无需实现 Observer 即可获取单次用量和累计统计。
- `core/usage` 包：`Evidence`、`ModelEvidence`、`Fields` 标明 Provider 实际报告了哪些字段，`Owner`、`Invocation` 表示调用归属。
- `interfaces.TokenUsage` 新增 `ReasoningTokens`、`ToolUsePromptTokens`；`TotalTokens` 保留 Provider 上报值，不再由子类相加推算。
- 推理配置：`usage.ReasoningConfig`、`llm.WithReasoning`、`AgentBuilder.WithReasoning`，由 `llm.ValidateReasoningRequest` 校验。OpenAI、DeepSeek、Gemini 实现了校验，其余 Provider 拒绝该配置。
- `Handle.PendingInputs`：返回尚未被执行循环领取的输入快照，不消费输入。

### Changed

- **破坏性变更**：预算持久记录格式由 `goagent-model-budget-v1` 改为 `goagent-model-budget`，加载旧记录会返回 `unsupported budget record format`，不提供自动转换。迁移：让使用 `budget.NewDurable` 的进行中运行在升级前结束，或继续用原版本恢复它们；不要靠清理日志或更换键绕过，否则已发生的用量和副作用会丢失。
- 绑定预算的 Builder 会自动建立调用身份，未设置 `WithAgentID` 时为 `anonymous`。
- 设置了 `AgentID` 或用量钩子且带工具的 Agent，如果客户端未实现 `llm.ToolStreamClient` 会直接报错，避免漏记工具选择请求。完整计量请使用 `ExecuteStream`、`AsRunnable` 或 `Start`。

### Fixed

- `Handle` 在取消时会等待本轮执行真正结束后才报告完成，`Wait` 与结束后的 `PendingInputs` 不再早于工具和清理逻辑返回。

## [0.32.2] - 2026-10-31

### Fixed

- 修复显式 `temperature=0` 在配置复制、Builder、请求序列化和 Provider 发送时被默认温度覆盖或省略的问题。支持 `TemperatureSet` 区分显式零与缺省；内置 9 个 Provider 保留零值，未设置请求继续使用原有回落规则。

## [0.32.1] - 2026-10-31

只改文档，代码与 v0.32.0 相同。

### Added

- 设计文档与实施计划：ACP（Agent Client Protocol）Agent 端（`docs/superpowers/specs/2026-10-31-acp-agent-design.md`、`docs/superpowers/plans/2026-10-31-acp-agent.md`）。实现在 contrib 的 [`goagent-contrib/acp`](https://github.com/kart-io/goagent-contrib/tree/master/acp) 模块，当前版本 `acp/v0.1.1`，变更见其 [CHANGELOG](https://github.com/kart-io/goagent-contrib/blob/master/acp/CHANGELOG.md)。

## [0.32.0] - 2026-10-31

### Added

- `plugin` 包：Agent 能力包。插件返回工具、提示词片段、循环钩子、中间件与回调；`Host` 按依赖顺序启停持有资源的插件，启动失败时回滚，经 `Env.Provide`/`plugin.Lookup` 共享资源；`plugin.Install` 校验冲突后装进任意 `AgentBuilder`，支持 `Only` 与 `Dispatch`。插件 PreStep 的持久身份含插件名与版本。插件名不得含 `/`、`@` 或 `.`。

### Removed

- `core.Plugin`、`core.BasePlugin`、`core.EnhancedPluginRegistry`、`core.GlobalEnhancedPluginRegistry`、`core.PluginConfig`、`core.Container`、`core.ResolveTyped`：插件提供的 `DynamicRunnable` 无法被 Agent 使用。迁移：把插件改为实现 `plugin.Plugin`，`GetTools` 返回的能力改为 `Contribution.Tools` 中的 `interfaces.Tool`，`Init`/`Start`/`Stop` 改为 `plugin.Starter`，`Container.Register` 改为在 `Start` 中 `env.Provide`，`ResolveTyped` 改为 `plugin.Lookup`，`GetMiddleware` 改为 `Contribution.Middleware`；`GetAgents` 无对应项（需要时用 `tools.NewRunnableTool` 包装为工具）；`interfaces.DependencyAware` 声明的依赖改为 `plugin.Dependent.Requires`；`PluginConfig.Config` 改为由插件构造函数接收类型化配置；不再支持同名多版本注册（`GetPlugin(name, version)`、`GetLatestPlugin`），Host 内插件名唯一。`core.PluginRegistry` 等 Runnable 注册表不变。

## [0.31.0] - 2026-10-31

### Removed

- `core.PluginConfig` 的 `Name`、`Version`、`Dependencies`、`Enabled` 字段与 `core.PluginDependency` 类型：注册中心从未读取它们。名称与版本取自 `Plugin.Name()`、`Plugin.Version()`，启动顺序依赖用 `interfaces.DependencyAware` 声明；迁移时删除这些字段的赋值即可。

## [0.30.1] - 2026-10-31

### Fixed

- 非流式请求（`Complete`、`Chat`、`GenerateWithTools`）的失败不带 `*llm.ProviderError`，`llm.ClassifyError` 对所有 Provider 都返回 `unknown`。OpenAI、DeepSeek、Anthropic、Cohere、HuggingFace、Ollama、Kimi、SiliconFlow 现在都给 HTTP 非 2xx 响应附上状态码与 `Retry-After`，连接错误也会附上。错误码不变，错误文本末尾多出原因（如 `HTTP 429`）。
- 新增 `common.WithHTTPStatus` 与 `common.RetryAfterDuration`，`common.MapHTTPError` 返回的错误也带上 `ProviderError`。

## [0.30.0] - 2026-10-31

### Fixed

- `tools/shell`：`ExecuteScript`、`ExecutePipeline` 传入的参数此前被丢弃，只执行了不带参数的 `bash`；`timeout` 只接受 float64，Go 调用方传 int 时被忽略。`ExecutePipeline` 经 `bash -c` 执行，现拒绝含 shell 元字符的命令，避免参数绕过白名单。
- `core/middleware.CircuitBreakerMiddleware`：成功不清零失败计数；打开期间自身的拒绝被计为失败并推迟半开，持续有请求时熔断器不再恢复。
- `core/middleware.CacheMiddleware`：挂在 Builder 上时从不写入缓存。
- `middleware.ObservabilityMiddleware`：`OnAfter` 不结束 span，span 不会导出。处理器出错时链只调用 `OnError`，该次 span 仍无法结束。
- `utils/httpclient.SetDefault` 在首次 `Default()` 之前调用时被覆盖；`Default`、`SetDefault`、`ResetDefault` 改为并发安全。
- `testing/mocks.MockTool` 的 `Schema()` 改名为 `ArgsSchema()`，此前不满足 `interfaces.Tool`。
- Ollama 未设置超时时应使用 120 秒，此前比较的默认值不对，实际为 60 秒。

### Removed

- **破坏性**：`parsers.OutputParser` 的 `ParseWithPrompt`（忽略 prompt，内置解析器上恒返回 NOT_IMPLEMENTED）。
- **破坏性**：占位实现 `core/middleware.RetryMiddleware`（不重试，只包装错误）与 `llm.NewClientWithOptions`（恒返回错误）及 `llm/factory.go`、`llm/examples.go`；模型请求重试用 `WithRequestError(n, builder.RetryTransient(n, backoff))`，客户端用 `llm/providers` 的构造函数。
- **破坏性**：不生效的选项：llm 的 `WithProxy`、`WithRetryCount`、`WithRetryDelay`、`WithRateLimiting`、`WithCache`、`WithStreamingEnabled`、`WithOrganizationID` 及 `LLMOptions` 对应字段；builder 的 `WithTelemetry`、`WithCommunicator`、`WithStreamingEnabled`、`WithSaveInterval` 及 `AgentConfig.EnableStreaming`、`SaveInterval`。
- 过时的脚本 `check-release.sh`、`verify_option_pattern.sh`、`verify_error_refactoring.sh`；导入检查中针对已删除 `agents/` 目录的规则。

### Changed

- 按当前代码重写过时的文档与示例说明。

## [0.29.1] - 2026-10-31

### Fixed

- 会话日志：持久运行在工具结果记入日志之后中断，以同一执行键恢复时，回放的对话被当作截断，记为 `history/rewrite` 并重复追加已记录的消息。从 `Fork` 出的会话继续持久运行时同样出现。

### Added

- `session.Recorder.Replayed`：对话是否等于某个事件处日志推导的对话，供恢复时跳过回放到已记录位置的同步。
- 从分叉点继续持久运行的用法与测试，见 `core/session/README.md`。

## [0.29.0] - 2026-10-31

### Added

- `builder.RetryTransient(retries, backoff)`：原样重试暂时性失败（429、5xx、连接错误）的 RequestError 组件，行为同原 `WithModelRetry`：已输出文本后不重试，优先按 `Retry-After` 等待，不越过截止时间。
- `RequestFailure.Emitted`：失败的请求已向消费者输出内容。

### Changed

- RequestError 钩子在模型回合操作内询问：原样重试在同一条回合记录内进行，持久运行中也生效；替换消息或客户端仍只在非持久运行中生效，持久运行中以错误结束（此前持久运行不询问钩子）。没有工具的流式回答同样询问钩子，只支持原样重试。

### Removed

- **破坏性**：`builder.WithModelRetry` 与 `AgentConfig.ModelRetries`、`ModelRetryBackoff`。迁移：`WithModelRetry(n, backoff)` 改为 `WithRequestError(n, builder.RetryTransient(n, backoff))`。

## [0.28.0] - 2026-10-31

### Added

- `builder.WithOffload(offload)`：把 `contextpolicy.Offload` 装为带身份的 PreStep，超长的工具结果换成引用、经读取工具分页读回，最后一次请求前还原原文。持久运行恢复时 PreStep 的结果被回放，Builder 用回放的对话重建引用表，读取不受影响。
- `builder.WithIdentifiedPreStep(identity, hook)`：身份进入 PreStep 记录的意图，配置改变后恢复旧的持久运行在请求模型前失败，而不是回放按旧配置算出的结果。
- `builder.Step.Final`：本步是最后一次模型请求。
- `contextpolicy.Offload` 的 `Reduce`、`Track`、`Identity`；实例按结果作用域区分引用表，可供多次执行共享。

### Removed

- **破坏性**：`contextpolicy.Policy`、`Descriptor`、`Turn`、`Factory`、`ToolProvider`、`FinalTurnRestorer`、`StatsProvider`、`Releaser`，`builder.WithContextPolicies`、`WithPolicyToolAdapter`，以及旧 `builder.WithContextPolicy`、`ContextPolicy`、`HistorySummaryConfig`。迁移见 `docs/guides/CONTEXT_POLICY.md`：结果卸载用 `WithOffload`（读取工具与业务工具一起注册），历史摘要用 goagent-harness `preset` 的 `compaction` 组件，自定义策略改写为 `WithIdentifiedPreStep`。
- 元数据 `context_offloaded_results`、`policy.<id>.*`、`summary_calls`；改用 `Offload.Stats()`。

### Changed

- **破坏性**：Offload 的引用增加 `stored` 字段（证据的键与摘要），默认 Version 改为 `v3`；用旧版本记录、尚未结束的持久运行须在升级前结束。

## [0.27.0] - 2026-10-31

### 宿主接入与开销

- 新增 BuildContext，向初始化存储与回调传递宿主上下文并检查取消；Build 保持原入口行为。
- 新增顶层 execution.Scope 和 ConfigureBuilder，统一运行、会话、日志、预算、期限及观察装配，并检查上下文冲突；新增离线示例与接入指南。
- 预算账本改为类型化深复制，持久读取前跳过无用内存复制；持久格式、锁及同步保存语义保持一致，新增隔离性与分配回归测试。
- 新增离线执行探针与固定账本微基准，保存三模式实测原始数据及测量边界。

### 执行可靠性与治理

- 初始化严格传播检查点Exists/Load及状态类型错误；新增 `WithMemoryFailurePolicy`，默认尽力、可选严格，所有入口共用记忆错误处理与结构化观察，取消直接stderr记忆错误输出。
- Pipe/Sequence统一流终态与取消，空Sequence恒等；显式父回调生效，Batch逐输入Invoke并保留有序部分结果。父子重复副作用回调及依赖子自定义Batch的调用方须按扩展契约迁移。
- 根预算新增保守Token预留、工具调用次数与绝对截止时间；宿主提供版本化TokenEstimator，未知用量不补零，预留不退款。零值新字段保持旧日志及completed模型意图兼容，配置漂移拒绝恢复。
- Runner/持久图新增只读Diagnose，报告等待、完成、版本障碍与结果未知，显式操作记录提供失败证据，不自动恢复副作用。
- Dispatcher独立准入/执行并发和有界排队，新增ErrDispatcherBusy；审批不再占用执行槽，需限制审批量的宿主应显式配置MaxAdmissionConcurrency。排队/准入暂停单次Timeout，校验授权日志执行累计计时。
- 新增固定worker的有界AsyncObserver和可取消Close、丢弃统计；Pipeline新增GrantTTL和PruneGrants，过期授权不会继续生效。
- 补齐OpenAI、DeepSeek、Gemini工具流、未知usage和停止消费后取消契约测试；新增扩展/治理文档与发布验收清单。

### Removed

- **破坏性**：Preset 与编码工具迁至独立模块 `github.com/kart-io/goagent-harness`：`harness/preset` 改为新模块的 `preset`，`tools/coding` 改为新模块的同名路径；两个工程 Agent 示例随之迁出。不保留转发兼容层。配置格式、Builder 与循环扩展点不变，`harness/env`、`tools/policy`、`tools/spill` 留在核心。当前为本地拆分，发布本版本前须先发布新模块，迁移与发布顺序见 `docs/guides/HARNESS_MIGRATION.md`。

### Fixed

- `TestOnResultReplayOrderAfterConcurrentRun` 使用同步屏障等待首批并发调用全部进入工具体，消除磁盘与调度延迟导致的峰值断言偶发失败；保留并发上限与恢复交付顺序的验证。

- `harness/env.LocalFS` 的条件写入改为同进程所有实例按真实路径协调，删除也参与同一协调；修复并发创建时偶发误报悬空链接。Unix 本地文件写入改为同目录临时文件同步后原子发布，避免覆盖过程中读到截断内容；`CreateIfAbsent` 使用硬链接发布，避免覆盖抢先创建的文件。明确 `IfVersion` 不协调直接写入或其他进程，替换会更换 inode，发布后同步失败须重新读取确认；已取消的写入和删除不再改动文件。

## [0.26.0] - 2026-10-31

### Added

- `core/session/sessiontest`：`session.Store` 实现的一致性测试（比较并交换与并发追加、事件往返、按字节序列出、分叉、锁），并以 `session.DurableStore` 视图运行 `core/durable/storetest`；`Options.Leases` 为租约后端另跑接管与写入隔离用例。`FileStore` 与 `MemoryStore` 改用它测试。
- `session.DurableLockName`：`DurableStore` 为快照加锁所用的名称，供以租约实现锁的 `Store` 在追加快照时校验持有者。

## [0.25.0] - 2026-10-31

### Added

- `testing/replay`：把会话日志中的持久运行转为回归测试（cut-point replay）。`Replayer.Prepare` 返回重放一轮所需的 ctx（执行键与只读原日志的 durable 存储）和该轮之前的会话副本；`Cut` 选中的边界及之后实跑，`Live` 选中的边界单独实跑，实跑结果与记录不同之后的边界一律实跑；`Report` 给出每个边界的处理方式、记录值与实跑值。

### Fixed

- 会话日志 `turn/start` 中的执行键改为宿主传入的执行键：此前记录的是 DurableScope 派生之后的内部键，按它恢复或重放会再派生一次，找不到记录。

## [0.24.0] - 2026-10-31

### Added

- `core/session`：追加写的会话事件日志。`DeriveMessages` 从日志推导模型历史（`history/rewrite` 替换区间内的消息，`session/rewind` 与中止的轮次撤销区间内的事件）；`FileStore`（每个会话一个 JSONL 文件，按行原子追加，忽略写入中崩溃留下的不完整行）与 `MemoryStore`，`Append` 按期望序号做比较并交换；`Rewind`、`Fork`。
- `session.DurableStore`：以会话日志实现 `durable.Store`，持久操作的快照作为 `boundary/snapshot` 事件写入同一份日志，通过 durable 的存储一致性测试。
- 轨迹导出：`session.BuildTrajectory` 给出模型最终看到的对话、system 提示词、工具定义与工具调用统计，`WriteOpenAI`（OpenAI 微调格式）、`WriteShareGPT`（LLaMA-Factory 的 sharegpt 格式）。
- `builder.WithSessionLog`：原生工具流的历史从会话日志推导，每次模型请求前记录与日志不同的对话；中断的轮次在持久运行以同一执行键恢复时续写，否则记为中止、不进入历史。

### Changed

- 自动发版规则：推送到 master 时只有 `fix`、`perf`、`refactor` 发补丁版本，`feat` 发 minor；`docs`、`test`、`chore`、`ci`、`style`、`build` 不再单独发版，随下一次发版一起发布。需要单独发版时，手动运行 Auto Tag and Release 并指定版本类型。
- 提交作用域可以含任意字符（如 `fix(llm/common):`），此前只识别小写字母，带斜杠、数字或连字符的提交被漏判。
- 破坏性变更除标题中的 `type!:` 外，也识别正文中以 `BREAKING CHANGE:` 开头的行；0.x 阶段仍只升 minor。

## [0.23.1] - 2026-10-31

库代码与 0.23.0 相同。

### Fixed

- PR 流水线的覆盖率评论步骤缺少 `pull-requests: write` 权限而报 403；来自 fork 的 PR 令牌只读，改为跳过评论，报告同时写入 job summary。

### Changed

- 整体覆盖率统计（`scripts/check_coverage.sh` 与 PR 评论）不再计入 `examples/` 下没有测试的示例程序。
- 只测试 `llm/common` 的 6 个用例从 `llm/providers` 移回 `llm/common`。
- CHANGELOG 中 0.23.0 的条目此前列在 Unreleased 下，已归入 0.23.0。

## [0.23.0] - 2026-10-30

### Added

- Agent 句柄：`ConfigurableAgent.Start(ctx, input)` 返回 `*Handle`，运行中可 `Steer`（下一步追加，结束前唤醒续跑）、`Inject`（下一步追加，不唤醒）、`Redirect`（取消进行中的模型请求，保留已流出的文本后重新请求；工具执行中或持久运行中降级为 Steer）、`Followup`（本轮结束后续接对话开始新一轮）、`Interrupt`，`Wait` 取得结果；轮次结束后再追加输入返回 `ErrHandleDone`。只支持原生工具流。
- 循环扩展点（原生工具流）：`WithPreStep`（改写消息或不请求模型直接结束）、`WithRequestHook`（替换客户端或调整参数）、`WithRequestError`（按错误分类重试、压缩或回退，单步恢复次数有上限）、`WithTurnStopping`（返回 user 消息续跑）。
- 提示词组装：`WithPromptSections` 追加到 system 且同一轮内字节不变；`WithPromptContexts` 每步重算，附在请求末尾、不进入之后的历史。
- 持久运行中 PreStep、TurnStopping、提示词段落与上下文、收件箱输入按步骤记入日志，恢复时回放；RequestError 钩子与 Redirect 只在非持久运行中生效。
- `llm.ClassifyError`：把模型请求错误分为限流、服务端、网络、超出上下文、鉴权、不存在、请求错误、取消，并给出 `Retryable`、`ShouldCompress`、`ShouldFallback` 提示。
- `harness/preset` 的 `claude-code-hooks` 组件支持 `UserPromptSubmit`（阻止或补充用户输入）、`Stop`（阻止结束并续跑，提供 `stop_hook_active`）、`SessionStart`（每个会话一次，输出进入 system）。
- `harness/preset` 的 `plan-mode` 组件：计划模式中只能调用只读工具，`exit_plan_mode` 提交计划并经审批后退出，`enter_plan_mode` 进入；模式从对话中恢复，切换不改变 system 前缀。
- `harness/preset` 的 `compaction` 组件：对话超过阈值时用 `Host.CompactionModel` 把较早的消息压缩为摘要，请求因超出上下文失败时压缩后重试。
- `preset.Configure` 把装配结果（系统提示词、工具、循环扩展点）交给 Builder；`Assembly.Loop` 与 `Assembler.AddPreStep`/`AddRequestError`/`AddTurnStopping`/`AddPromptSection`/`AddPromptContext` 供组件贡献循环扩展点。
- `builder.Step.Inputs`（本步新收到的用户输入条数）、`builder.Stopping.Continued`（本轮已续跑次数）。

### Changed

- `builder.PromptScope.SessionID` 改为与工具调用一致的会话 ID：宿主在 ctx 中声明的会话优先（此前总是 `WithSessionID` 的值）。
- `claude-code-hooks` 的 `path` 文件中的 `UserPromptSubmit`、`Stop`、`SessionStart` 钩子此前被忽略，现在生效，并同样计入授权摘要：已授权的项目若文件中含这些钩子，需要重新授权。

## [0.22.0] - 2026-10-30

### Added

- `harness/preset`：声明式自定义 Agent。一个 preset 由组件行组成，`preset.Load` 按 内置 → 用户 → 项目 → 本地 → 宿主 叠加并严格校验，`preset.Build` 装配出系统提示词、经 Pipeline 的工具、工作区与装配清单 `Manifest`。
  - 合并：preset 与组件按 id 合并，同 id 整行替换并保留位置，`remove`/`replace`/`locked` 显式表达删除、换实现与锁定；`Set.Dump()` 标注每行来源、覆盖与删除。
  - 信任：权限上限 `limits` 只由可信层声明；项目层与本地层的扩权项（超出上限、`allow` 规则、替换或删除可信层组件、宿主进程、秘密引用）须经 `TrustStore` 授权，否则 `Build` 返回 `*TrustRequiredError`；授权绑定项目根目录与扩权项摘要。提供 `FileTrustStore`、`MemoryTrustStore`。
  - 内置组件 `persona`、`instructions`、`workspace`、`coding-tools`、`permissions`、`spill`；`preset.Register` 注册自定义组件，秘密经 `preset.Secret` 引用。
  - 沙箱模式（read-only / workspace-write / danger-full-access）是对执行环境的要求，执行器做不到即 Build 失败；没有规则匹配的调用一律需要审批。
- `tools/spill`：超长工具结果写入宿主目录，提供 `read_spill` 分段读取；写入失败时只返回预览不报错，`Prune` 清理过期文件。
- `harness/env`：`DockerExecutor.ReadOnly` 以只读方式挂载工作区，`Capabilities.ReadOnlyRoot`；`env.ReadOnly` 包装器拒绝写入与删除（`ErrReadOnly`）。
- `coding.Workspace.ProjectInstructionsFrom` 读取指定的项目说明文件。
- `harness/preset` 的 `mcp` 组件：stdio 与 streamable-http 两种传输，工具名为 `mcp__<组件 id>__<工具名>`（可用 `aliases` 改名、`tools` 取子集），环境变量与请求头可引用秘密（`preset.Value`），stdio 服务只继承少量宿主环境变量；远端错误结果交给模型，持久运行中不重跑中断的 MCP 调用；服务信息与工具摘要记入装配清单。
- `harness/preset` 的 `claude-code-hooks` 组件：兼容 Claude Code 的 `PreToolUse`/`PostToolUse` 命令钩子（stdin JSON、退出码 2 阻止、`permissionDecision`/`decision`/`additionalContext`），裁决按 deny > ask > allow 与权限规则一起聚合；编码工具以 Claude Code 的名称出现。`path` 指向的工作区文件属于不可信内容，其中的命令需要授权，文件改动后授权失效。
- `harness/preset` 的 `skills` 组件：读取 `SKILL.md` 技能目录，提示词列出名称与描述，`load_skill` 读取说明与技能目录内的文件。
- `harness/preset` 的 `subagent` 组件：把任务交给另一个 preset 装配的子 Agent，由 `Host.RunAgent`（或 `preset.BuilderRunner`）运行；子 Agent 的调用同样经过父 Agent 的钩子与守卫、沙箱不宽于父 Agent，`toolFilter` 在初始化前生效，引用有环与超过 `maxDepth` 时报错。
- `preset.Spec` 新增 `Resolve`（Build 时从工作区补全配置，补全内容计入授权摘要）、`References`（引用的其他 preset）、`FilterTools`（子 Agent 工具过滤）；`Assembler` 新增 `AfterPublish`、`Depth`。
- `Assembly.PinManifest`：持久运行首次执行时把装配清单摘要写入日志，恢复时不一致返回 `preset.ErrManifestChanged`。
- `mcp/remote.Tools` 新增选项 `WithToolName`（改名或跳过工具）、`WithToolErrorsAsRejected`（远端错误结果作为 `tools.Rejected`）、`WithDurablePolicy`（声明持久日志策略）；不传选项时行为不变。

### Fixed

- `mcp/remote` 的工具返回错误结果时，错误信息为 `<nil>`：服务端把错误放在文本内容中，此前只读取了 `GetError()`。

### Changed

- **破坏性**：删除 `coding.SpillHook` 与 `coding.SpillDir`，改用 `tools/spill`。溢出文件不再写入工作区的 `.goagent/spill/`，而是写入宿主目录，模型用 `read_spill` 而非 `read_file` 读取。迁移：`coding.SpillHook(ws, n)` 改为 `store, _ := spill.New(dir, n)`，把 `store.Hook()` 加入 `Pipeline.Post`、`store.ReadTool()` 注册为工具。

- **破坏性**：`tools.Pipeline` 的调用前钩子全部执行，裁决按 Stop > Deny > Substitute > Ask > Allow 聚合，与钩子顺序无关；此前第一个非 Allow 的裁决生效，获批的 Ask 之后其他钩子的 Deny 不再执行。
  - 多个 Deny 的反馈以 `; ` 合并交给模型；多个 Substitute 视为错误。
  - 多个 Ask 合并为一次审批，`ApprovalRequest.Reason` 为各钩子理由以 `; ` 合并；只有每个提出 Ask 的钩子都给出 `SessionGrant` 时才提供"本会话允许"。
  - 会话授权按钩子分别记录，一个钩子的授权不再满足另一个钩子的 Ask。
  - 迁移：依赖"前面的钩子放行后，后面的钩子不再执行"的宿主，需在后面的钩子里自行判断。
- **破坏性**：`tools/policy` 在所有匹配的规则中取最严格的裁决（Deny > Ask > Allow），与规则顺序无关，`Default` 只在没有规则匹配时使用；此前取第一条匹配的规则。`coding.DefaultPolicy()` 的规则互不重叠，行为不变。迁移：靠"先写 allow 特例、再写 ask/deny 通配"实现例外的规则需改为让通配规则不覆盖该例外（例如改用更窄的 `Command` 前缀）。

## [0.21.0] - 2026-10-30

### Added

- `tools.Pipeline`（`DispatchConfig.Pipeline`）：Dispatcher 对参数合法的调用依次执行调用前钩子 → 审批 → 守卫 → 执行包装 → 工具 → 调用后钩子，对任何工具生效。
  - `PreHook` 裁决 `PreAllow`/`PreDeny`（以 `tools.Rejected` 把反馈交给模型修订）/`PreAsk`/`PreStop`（以 `*StopError` 终止运行）/`PreSubstitute`（改为执行另一个已注册工具，按其 Schema、自定义校验与 `Authorize` 检查后重新经过准入，结果元数据记录替代关系）。管线不改写参数。
  - `Approver` 结果为闭合集合 `AllowedOnce`/`AllowedSession`/`Rejected`/`Cancelled`/`Unavailable`，没有审批人或超时（`ApprovalTimeout` 默认 10 分钟，迟到的批准不算数）按拒绝处理。`PreAsk` 可附带 `SessionGrant`，"本会话允许"后放行同会话中匹配的调用；会话由 `tools.WithSessionID` 声明，Builder 以 `WithSessionID` 自动设置；没有会话 ID 时会话级批准按单次批准处理。同一会话中工具与参数相同的并发审批请求只询问一次，发起询问的调用被取消时其余调用重新询问。
  - `Guard` 只能拒绝，在审批之后执行，人的批准也无法越过；`Around` 洋葱式包住工具执行；`PostHook` 可替换结果或追加 `AdditionalContext`。
  - 准入阶段（调用前钩子、审批、守卫）在操作日志之外执行：终止、取消与审批出错不留记录、不消耗尝试次数；拒绝结果与执行结果一样写入日志，回放已完成的调用不再询问。单次 `Timeout` 约束校验、授权、日志读写、执行包装、工具与调用后钩子，在准入阶段暂停计时；等待审批时占用并发槽位。
- `interfaces.ToolOutput` 新增 `AdditionalContext`（Builder 在本批工具结果之后作为一条 user 消息注入）与预留的 `Labels`（数据来源与可信度标签，目前不传播）。
- `harness/env`：执行环境能力接口 `FileSystem`（工作区相对路径、条件写入 `WriteIntent`）与 `Executor`（含 `Capabilities`）。实现 `LocalFS`（每次操作重新解析并限定路径）、`LocalExecutor`（Unix 上按进程组清理）、`DockerExecutor`（断网一次性容器，超时删除）；包装器 `Observed`（先读后改）与 `Checkpointed`（改动记录与回滚）。
- `tools/policy`：按工具名与命令前缀裁决 Allow/Ask/Deny 的规则，`Policy.Hook()` 作为调用前钩子；会话批准收窄为命令前缀（`CommandGrant`），列入 `SessionTools` 的工具可整工具批准（`ToolGrant`），含 shell 控制符的命令只能单次批准。
- `tools/coding`：编码 Agent 工作区工具 `read_file`、`write_file`、`edit_file`、`multi_edit`、`glob`、`grep`、`run_command`、`git_status`/`git_diff`/`git_log`/`git_commit`、`todo_write`，经 `env.FileSystem` 与 `env.Executor` 访问工作区。`coding.DefaultPolicy()` 放行读写、命令与提交需审批；`WithLinter` 在写入后检查，失败时撤销写入并把输出交给模型；`SpillHook` 把超长结果写入 `.goagent/spill/`，模型只看到预览与路径；`Workspace.Changes()`/`Revert()` 回滚；`ProjectInstructions()` 读取 AGENTS.md 与 CLAUDE.md。写入类工具拒绝 `.git` 目录，git 工具关闭 fsmonitor、hooks 与外部 diff。示例见 `examples/tools/09-coding-agent`。

### Changed

- Builder 默认 `SessionID` 改为 `session-<纳秒时间戳>`，此前精确到秒，同一秒内创建的 Agent 会共享会话级批准与记忆会话。

## [0.20.0] - 2026-10-30

### Changed

- **破坏性**：`errors.AgentError` 删除导出字段 `Stack`，改为方法 `StackFrames()`。构造时只记录程序计数器，调用 `StackFrames`/`FormatStack` 时才解析；`New` 约从 960ns、656B、3 次分配降到 170ns、32B、1 次分配，`Wrap` 加 `Error()` 约从 1.8µs、18 次分配降到 540ns、11 次分配；结果逃逸到堆上时 `New` 为约 230ns、2 次分配。迁移：`err.Stack` 改为 `err.StackFrames()`。
- **破坏性**：`errors.GetCode(nil)` 返回空字符串，此前返回 `CodeInternal`，使 `IsCode(nil, CodeInternal)` 为 true。依赖 nil 得到 `CodeInternal` 的调用方需先判断 `err != nil`。
- `New`/`Wrap` 不再预先分配 `Context`，未写入时为 nil；`GetContext` 与读取 `Context` 不受影响。
- `ErrorWithRetry`/`ErrorWithDuration` 返回附带信息的副本，不再修改传入的错误；错误链上已有 `*AgentError` 时沿用其错误码，此前被包装后的错误码一律为 `CodeInternal`。

### Fixed

- `Wrap(nil, ...)` 及以 cause 为参数的辅助函数（如 `NewLLMRequestError(p, m, nil)`）在链式调用 `With*` 时 panic；现 `With*`、`Error`、`Unwrap`、`Is`、`Format`、`LogValue` 等方法对 nil 的 `*AgentError` 安全，nil 进 nil 出。
- `mcp/toolbox` 的 `ExecuteWithRetry` 在工具每次都以 `Success=false` 返回而不报错时，`ChainOutputParser.Parse`/`ParseWithPrompt` 未配置解析器时，`ReActOutputParser.ParseWithRetry` 的 `maxRetries <= 0` 时，返回值为 nil 的 `*AgentError`：`err != nil` 成立但没有原因，调用 `Error()` 会 panic；现返回带原因的错误。
- `NewRetrievalEmbeddingError`、`NewParserError`、`NewParserInvalidJSONError` 的内容预览按字节截断，会把中文等多字节字符切成非法 UTF-8；现按字符截断。

## [0.19.0] - 2026-10-30

### Added

- `memory.WithEmbedder` 与 `memory.TextEmbedder`：为 `HierarchicalMemory` 配置嵌入生成后，`Store`/`StoreTyped` 写入的短期与长期记忆立即生成向量并写入向量存储，可被 `VectorSearch` 检索。接受任何实现 `Embed(ctx, text) ([]float64, error)` 的类型，如 `llm.EmbeddingClient`（目前为 `OpenAIProvider`，固定使用 text-embedding-ada-002，1536 维，向量存储维度须一致）。`string`、`[]byte`、`fmt.Stringer` 直接取文本，其余类型取 JSON 序列化结果；nil、空文本或无法序列化的内容不生成向量，条目照常写入。嵌入生成失败返回 `CodeRetrievalEmbedding` 错误，条目不写入。未配置时行为不变。

### Fixed

- DeepSeek 流式请求超过超时（默认 60 秒）被截断：`CompleteStream`/`ChatStream`/`CompleteToolsStream`/`Stream`/`StreamWithTools` 与 `DeepSeekStreamingProvider.StreamWithMetadata` 的超时现只限制等待响应头，流开始后不再计时。
- DeepSeek `Stream`、`StreamWithTools`、`StreamWithMetadata` 无法解析真实 SSE 响应（`data: ...`），且要读完整个响应才产出首块；现改走与 OpenAI 相同的原生 SSE 流，边收边产出。
- 宿主替换 `http.DefaultTransport`（otelhttp、httpmock 等）后 OpenAI/DeepSeek 首次请求 panic；现每次请求使用当时的 `http.DefaultTransport`。等待响应头超时的错误满足 `net.Error` 且 `Timeout()` 为 true。
- OpenAI `Stream`、`StreamWithTools` 请求阶段的错误丢失状态码与 `Retry-After`；现可通过 `errors.As` 取得 `*llm.ProviderError`。
- `HierarchicalMemory.VectorSearch` 并发调用时在读锁下写共享条目的 `Metadata`，可导致 `fatal error: concurrent map writes`；现返回条目副本，相似度写在副本的 `Metadata["similarity_score"]`。
- `VectorSearch` 的 `threshold` 参数此前不生效；现丢弃相似度低于 `threshold` 的结果。
- `WithShortTermCapacity` 此前不生效（短期记忆总以容量 100 构造）。
- 短期条目因容量淘汰、`Forget` 或访问晋升离开时，向量存储残留孤儿向量或误删长期条目的向量；现每个 ID 只保留一个向量：另一层仍持有带向量的同 ID 条目时恢复为它的向量，否则删除。
- `utils/httpclient.GetOrCreateClient` 的缓存键只含 BaseURL 与 Headers，超时、重试等配置不同的客户端被复用为先创建者，例如两个地址与请求头相同但 `WithTimeout` 不同的 DeepSeek Provider，非流式请求共用先创建者的超时；现缓存键包含 `Config` 的全部字段。
- `HierarchicalMemory.Get` 在读锁下更新访问计数并晋升条目，并发 `Get` 同一 key 存在数据竞争；现改持写锁。

### Changed

- DeepSeek `Stream`、`StreamWithTools`、`StreamWithMetadata` 不再自动重试（此前请求阶段最多发 3 次，包括 429 与超时），由调用方控制重试。
- DeepSeek `StreamWithMetadata` 请求阶段的 429 错误码由 `LLM_RATE_LIMIT` 改为 `LLM_REQUEST`，状态码与 `Retry-After` 通过 `*llm.ProviderError` 提供。
- DeepSeek `StreamWithTools`：`tool_call` 块在流正常结束后按工具调用 index 顺序发出，排在所有 `content`/`tool_name`/`tool_args` 之后；参数为空的工具调用不再被丢弃；流在 `finish_reason` 前中断时发出 `error` 块（`io.ErrUnexpectedEOF`）；返回通道缓冲由 100 改为 1；请求不再显式携带 `tool_choice: "auto"`。
- DeepSeek `StreamWithMetadata` 现在发送 `WithSystemPrompt` 设置的 system 消息并携带 `stream_options.include_usage`；正常结束时一定发出 `finish` 块，流中断时以 `error` 块结束。
- 流式方法在流开始后只受 ctx 控制：消费者不再读取时必须取消 ctx，否则 goroutine 与连接不会释放。
- `LongTermMemory.Store`（含 `StoreTyped` 的长期类型与 `Consolidate`）改为先写向量、成功后才写入条目：向量写入失败时返回错误且不留下条目，`Consolidate` 失败的条目保留在短期记忆中。
- `VectorSearch` 返回条目副本，修改返回值不再影响已存储的记忆；同 ID 同时存在于短期与长期时，优先返回持有向量的那一个。

### Known Issues

- `Stream`（返回 `<-chan string`）在流中断或解码失败时只打印日志并关闭通道，调用方无法区分正常结束与中断；需要区分时使用 `CompleteStream`/`ChatStream`。

## [0.18.0] - 2026-10-30

### Added

- `memory.AsVectorStore`：把 `InMemoryVectorStore`、`ChromaVectorStore` 等 `SimpleVectorStore` 适配为 `HierarchicalMemory` 需要的 `VectorStore`。此前包内没有任何实现满足该接口，分层记忆无法接入内置向量存储。元数据不随向量保存，搜索结果只含 ID 与相似度。

### Fixed

- OpenAI Provider 应用 `llm.WithTimeout`（未设置时为 60 秒），此前完全忽略该配置。超时用于限制等待响应开始的时间：非流式请求整体受限，流式请求在首块到达后不再受限，长回复不会被截断。
- `llm.WithTimeout` 对正数时长向上取整到秒，此前不足 1 秒的值被截断为 0 而当作未设置。

### Changed

- OpenAI 非流式请求超过 60 秒（或所设超时）会返回错误，此前没有时限；耗时较长的推理模型请求需用 `llm.WithTimeout` 调大。

## [0.17.2] - 2026-10-30

### Fixed

- 示例中的 `llm.WithTimeout(30)` 等整数写法实为纳秒，按整秒保存后为 0，被当作未设置而回退到默认超时；改为 `30*time.Second` 等（`examples/basic/05-provider-consistency`、`09-deepseek-simple`、`examples/llm/huggingface`，以及 `llm/providers` 的测试）。

### Removed

- `scripts/migrate-to-registry.sh`：会把代码改写为导入不存在的 `llm/registry` 与 `contrib/llm-providers`，执行后无法编译。

### Documentation

- 删除或改写仍在介绍 v0.17.0 已删除包的文档（推理预设、toolkits、stream、reflection、Redis 检查点等），迁到 goagent-contrib 的包注明新导入路径。
- `PROVIDER_BEST_PRACTICES.md` 按实际 API 重写：直接使用 `providers.NewXxxWithOptions`，不存在按名称查找 Provider 的注册表。
- `USER_GUIDE.md` 按当前 API 重写；`LLM_PROVIDERS.md`、`CORE_API.md`、`LLM_API.md`、`tools/README.md`、`memory/README.md`、`mcp/README.md`、各示例 README 等文档中不存在的 API（`WithConfig`、Builder Agent 的 `Invoke`、`providers.WithXxx`、`tools.ToolInput`、`IsLLMError` 等）改为实际 API。所有代码块逐块编译检查，签名清单与示意片段除外。
- 配置了工具的示例改用 `ExecuteWithTools`：`Execute` 只调用一次模型，不执行工具。
- 注明 OpenAI Provider 不读取 `llm.WithTimeout`，需用 ctx 截止时间控制超时；`memory.HierarchicalMemory` 需要应用提供 `memory.VectorStore` 实现。
- 修复 64 处失效的相对链接（带日期的评测记录除外）。

## [0.17.1] - 2026-10-30

只改文档与发布流程，代码与 v0.17.0 相同。

- 发布说明中的仓库内相对链接改写为指向对应 tag 的完整地址，v0.17.0 说明里的定位文档链接此前在 Release 页面上无法打开。
- 本文件去掉从未发布的 `[1.0.0]` 标签（改为“初始提取”）、重复的 `[Unreleased]` 计划列表与失效的尾部链接。
- 设计文档记录 contrib `durable/pgstore/v0.1.1`：作用域墓碑事务改为强制同步提交，并补测获取租约结果不确定时的清理。

## [0.17.0] - 2026-10-30

按定位决策收敛为可恢复编排内核，删除外围模块。主模块 `go.mod` 由 125 行降到 81 行，不再依赖 aiplatform、cohere、qdrant、google api、gorm 系列、pgx、lib/pq、mysql、go-sqlite3（cgo）、nats、goquery、pdf、viper、go-redis。删除的代码保留在 `v0.16.1`，需要时可从该版本恢复。

### Breaking

| 删除的包 | 去向 |
| --- | --- |
| `retrieval` | 迁到 [`goagent-contrib/retrieval`](https://github.com/kart-io/goagent-contrib/tree/master/retrieval)（BM25、混合检索、重排、内存向量库、RAG、OpenAI/HuggingFace 嵌入）；Qdrant、Cohere（嵌入与重排）、Vertex AI 分别在子模块 `retrieval/qdrant`、`retrieval/cohere`、`retrieval/vertexai`。`NewEmbedder` 使用 Cohere 或 Vertex AI 前须空导入对应子包，未导入时返回指明导入路径的错误，`GetSupportedProviders` 不再包含这两项 |
| `document` | 迁到 [`goagent-contrib/document`](https://github.com/kart-io/goagent-contrib/tree/master/document)；`PDFLoader` 在子模块 `document/pdf`（`pdf.NewPDFLoader`） |
| `tools/practical` | 迁到 [`goagent-contrib/tools/practical`](https://github.com/kart-io/goagent-contrib/tree/master/tools/practical)；`DatabaseQueryTool` 在子模块 `tools/database`（`database.NewDatabaseQueryTool`） |
| `agents`、`agents/{base,cot,tot,got,sot,pot,metacot,react,executor,specialized}`、`performance` | 推理策略整体删除。改用原生工具循环 `builder.NewAgentBuilder(...).Build()` 与 `AsRunnable()`，多步流程用 `workflow` Graph；Shell/HTTP 等专用 Agent 改为把 `tools/shell`、`tools/http` 交给原生工具循环 |
| Builder 推理工厂：`CoTAgent`、`QuickCoTAgent`、`ReActAgent`、`QuickReActAgent`、`ToTAgent`、`QuickToTAgent`、`GoTAgent`、`GoTAgentForSlowAPI`、`QuickGoTAgent`、`SoTAgent`、`QuickSoTAgent`、`PoTAgent`、`QuickPoTAgent`、`MetaCoTAgent`、`QuickMetaCoTAgent`、`SupervisorAgent`、`AgentExecutor`、`BuildReasoningAgent` 及 `WithChainOfThought`、`WithZeroShotCoT`、`WithFewShotCoT`、`WithReAct`、`WithTreeOfThought`、`WithBeamSearchToT`、`WithMonteCarloToT`、`WithGraphOfThought`、`WithSkeletonOfThought`、`WithProgramOfThought`、`WithMetaCoT` | 同上 |
| `multiagent`、`distributed` | 进程内子 Agent 用 `tools.NewRunnableToolFactory` 包装，支持持久续跑；跨主机调度不自建，需要时适配 Temporal 等工作流系统。断路器见 `core/middleware` |
| `stream` | 使用 `core.StreamRunnable` 与 Builder 的原生流 |
| `store/postgres`、`store/redis`、`store/factory`、`store/adapters`、`options` | 存储后端由宿主实现 `store.Store`；持久恢复的多实例存储使用 [`goagent-contrib/durable/pgstore`](https://github.com/kart-io/goagent-contrib/tree/master/durable/pgstore) |
| `core/checkpoint` 的 `RedisCheckpointer`、`RedisCheckpointerConfig`、`NewRedisCheckpointer`、`NewRedisCheckpointerFromClient`、`DefaultRedisCheckpointerConfig` | 实现 `checkpoint.Checkpointer`；进程内使用 `checkpoint.NewInMemorySaver` |
| `reflection`、`planning`、`prompt`、`toolkits`、`tools/plugingen` | 删除，无替代 |

同时删除依赖上述包的测试（`integration` 真实服务测试、`testing/test_token_usage.go`、`tools/toolkits_integration_test.go`）与示例（推理策略、multiagent、RAG、文件/网页工具、流式等 40 余个示例目录）。GitHub Release 不再附带 plugingen 二进制。导入检查器删除推理工厂的兼容例外。

## [0.16.1] - 2026-10-30

### Fixed

- v0.16.0 的发布工作流在 Go 1.25 下失败，未创建 GitHub Release：`builder` 的 panic 测试断言调用栈含 `builder.panicTool.`，而 Go 1.25 把返回闭包的 `panicTool` 内联后帧名为 `Test….funcN.panicTool.1`；改为匹配 `panicTool.`。功能代码与 v0.16.0 相同，v0.16.0 的变更与迁移说明见下文。
- golangci-lint v2.6.2 的 errcheck：`core/lifecycle_manager.go` 的 `AgentError.WithContext` 与 `tools/dispatcher.go` 的 `Settle` 显式丢弃返回值，行为不变。

## [0.16.0] - 2026-10-30

### Breaking

- 持久操作记录升级为 `goagent-operation-v2`：新增 `waiting` 状态、`Continuation`、`Reconciled` 字段。v1 记录仍可读取并按原语义处理，写入一律为 v2；直接读取日志文件、按版本号 `goagent-operation-v1` 过滤的宿主代码需同时接受 v2。降级到旧版本后无法读取 v2 记录，回滚前须结束进行中的持久运行。
- OpenAI、DeepSeek、Gemini 原生流的请求错误现在包装为 `*llm.ProviderError`（错误文本不变）。OpenAI/DeepSeek 仍在外层包一层 `AgentError`；Gemini 原样返回的 `genai.APIError` 改为经 `ProviderError` 包装，按具体类型断言的代码需改用 `errors.As`。OpenAI 客户端的 HTTP 层多一层只读包装，用来截取 `Retry-After`。
- 同轮工具并发改为显式开启：`WithParallelToolCalls` 默认 0，小于 2 时按顺序执行，与 master 一致；n>=2 时最多 n 个并发，不另设上限传 `math.MaxInt`。本分支早先的“默认并发”已撤回。迁移：依赖同轮并发的代码显式设置 `WithParallelToolCalls(n)`；原先为关闭并发而设置的 `WithParallelToolCalls(1)` 可以删除。并发时执行先后不保证与模型顺序一致（`Dispatcher.MaxConcurrency=1` 也一样），结果仍按模型顺序交还，某个调用失败不取消其他调用。
- `contextpolicy.ResultStore` 新增 `Release(ctx, runKey)`，自定义实现须补齐：删除该运行的全部证据，运行不存在时返回 nil。Builder 为非持久执行自动生成的结果作用域在执行结束后经新增的 `contextpolicy.Releaser`（`Offload` 已实现）自动释放；宿主经 `WithResultScope` 提供作用域（包括持久执行）时由宿主在运行不再恢复后调用 `Release`。没有持久日志时 Builder 不再用执行键作结果作用域，改用临时作用域。释放后该运行键不可复用：迟到的 `PutIfAbsent` 返回 `contextpolicy.ErrReleased`。`NewDurableResultStore` 的底层存储实现新增的 `durable.Scoped`（`durable.FileStore` 已实现）时才支持 `Release`：每次运行的证据写入独立作用域，`Release` 整体删除并留下一个墓碑以拒绝迟到写入（包括本机其他进程）；持久证据布局随之改为 `scopes/` 子目录，升级前写入的证据不再可读，进行中的持久运行须在升级前结束。读取证据不再加锁，读取不存在的引用不产生文件。已释放运行的 `Get` 返回 `contextpolicy.ErrReleased`（内存版与持久版一致，此前为 `os.ErrNotExist`），持久版 `Release` 写下墓碑后、删除证据前崩溃时，再次 `Release` 之前也读不到残留证据；`ErrReleased` 与 `durable.ErrScopeRemoved` 的文本改为“拒绝读写”。`durable.FileStore` 作用域的 `Load` 在墓碑存在时返回 `durable.ErrScopeRemoved`，仍不加锁、不产生文件；墓碑经 `PruneReleased`/`PruneRemoved` 回收后（残留证据一并删除）`Get` 返回 `os.ErrNotExist`。按 `os.ErrNotExist` 判断“已释放”的调用方需同时识别 `ErrReleased`。
- `contextpolicy.ResultStore` 新增 `PruneReleased(ctx, olderThan)`，`durable.Scoped` 新增 `PruneRemoved(ctx, olderThan)`，自定义实现须补齐：回收释放时间早于 `olderThan` 的墓碑（内存版按释放时间，`FileStore` 按墓碑文件 mtime，并在闸门排他锁内删除崩溃残留目录），重复 `Release` 不刷新释放时间。阈值内的迟到写入仍被拒绝；墓碑回收后该运行键迟到的写入会成功并可能留下残留，宿主应把 `olderThan` 设得大于最长的重试或恢复窗口并定期调用。`FileStore` 加锁后核对闸门仍是路径上的当前文件，回收删除闸门不破坏写入与释放的互斥。
- panic 统一转为 `*errors.PanicError`（`github.com/kart-io/goagent/errors`），可用 `errors.As` 取 `Value` 与 `Stack`。错误文本改为“<位置> 发生 panic”，例如 `工具 "op" 发生 panic`、`工具 "op" 的授权回调 发生 panic`、`工具 "op" 的结果回调 发生 panic`、`持久操作 发生 panic`，替代 `tool "op" panicked`、`operation panicked` 等；按旧文本匹配的代码需改用 `errors.As`。Dispatcher 与持久操作的错误文本仍不含 panic 值，`RunnableTool` 保持在文本中附带 panic 值。
- 同步 `Execute` 不再向调用方抛出中间件链（中间件、模型客户端）内的 panic，改为返回 `*errors.PanicError`，并先经过 errorHandler 与 `OnError`。errorHandler、`OnError`、`OnEnd`、`OnStart`（`Build`/`Initialize`）、`OnShutdown`（`Shutdown`）自身的 panic 同样转为该错误返回，但不再交给 errorHandler 或任何回调，也不再调用剩余回调。非流式客户端的 `ExecuteWithTools` 旧工具循环中（工具、模型、检索、记忆）的 panic 也转为该错误，与该循环的普通错误一样不经过 errorHandler 与回调；`ExecuteStream` 启动 goroutine 前（如持久能力检查）的 panic 转为返回的错误并释放执行权。迁移：调用方原先用 `recover` 接住这类 panic 的，改为检查返回的错误并用 `errors.As` 识别。
- core Runnable 层（`safeInvoke`/`RunnableFunc`、`core.StreamRunnable`、`TypedToDynamicAdapter`、`LifecycleManager` 的 Init/Start/Stop/HealthCheck）经 `PanicHandlerRegistry.HandlePanic` 得到的错误，现在总能用 `errors.As` 取到 `*errors.PanicError`（Op 为 `<component>.<operation>`），`observe.ErrorKind` 因此返回 `panic` 而非 `execution`。`DefaultPanicHandler` 仍返回同文本的 `*AgentError`（CodeInternal），其 `Cause` 改为该 `PanicError`，`Unwrap` 不再为 nil；自定义 `PanicHandler` 的接口不变、仍被调用并决定错误文本，返回值不含 `PanicError` 时由 registry 包装补上，因此不能再对结果做 `err.(*AgentError)` 等具体类型断言，需改用 `errors.As`；handler 返回 nil 时改为返回该 `PanicError`，不再吞掉 panic。传给 handler 与 logger 的调用栈来自该 `PanicError`；panic 值已是 `*PanicError` 时沿用它最初的调用栈。`core.StreamRunnable` 的 `OnStart`、`OnEnd`、`OnError` 自身 panic 时返回 `*PanicError`，不再调用剩余回调，也不再交给 `OnError`；此前 `OnError` 的 panic 会直接抛出使进程退出，`OnStart`/`OnEnd` 的 panic 还会再交给各回调的 `OnError`。执行源的 panic 仍交给 `OnError`。同样的语义（回调自身 panic 时返回 `*PanicError` 替代原结果，不再调用剩余回调，也不交给 `OnError`）扩展到所有调用 `core.Callback` 的位置：`RunnableFunc`、`BaseAgent`、`BaseChain`（`OnChainStart`/`OnChainEnd`/`OnChainError`，含 `Stream`）、`CallbackManager`（`OnStart`/`OnEnd`/`OnError`/`TriggerCallbacks`）、`retrieval.BaseRetriever`、`document` 各加载器，以及 ReAct、SoT、GoT、MetaCoT、PoT、ToT 与 `BaseReasoningAgent` 的回调（含 `OnLLM*`、`OnTool*`、`OnAgentFinish`）；此前这些位置的回调 panic 直接抛给调用方，`BaseChain.Stream` 中会使进程退出。`OnError`、`OnChainError`、`OnChainEnd` 等返回值被忽略的回调，其 panic 现在同样替代原错误返回；`BaseAgent.Invoke` 中 `OnAgentFinish` 的 panic 不再被 `ErrNotImplemented` 掩盖，`BaseChain.Stream` 中 `OnChainEnd` 的 panic 作为最终块的错误。新增 `core.NotifyCallbacks` 与 `CallbackManager.NotifyError` 供自定义组件复用这一语义。`LifecycleManager.HealthCheckAll` 中 HealthCheck panic 时，`HealthStatus.Message` 改为 `PanicError` 的文本（如 `lifecycle_manager.health_check 发生 panic`），`Details` 改为 `{"error_kind": "panic", "panic_op": <Op>}`，与 handler 无关；不再含 panic 值与调用栈（此前默认 handler 带 `panic_value`/`stack_trace`、自定义 handler 为空），二者由 `PanicLogger`/`PanicMetricsCollector` 接收。

### Added

- `durable.Store` 的文档写明完整契约（等锁并保留 ctx 错误、不可重入、长时间持锁与同时持有多个 ID、持锁写入、原子持久写入且全部字段原样保存、`Load` 读到最近一次成功写入且成功时非 nil、不存在时返回 `os.ErrNotExist`），`durable.Scoped` 写明 `RemoveScope` 返回时不保证进行中的持锁者已结束、重复调用不刷新墓碑时间。新增哨兵错误 `durable.ErrLockUnavailable` 与 `durable.ErrLeaseLost`：`FileStore` 在 ctx 结束前未获得运行锁或作用域闸门时，返回同时包装 `ErrLockUnavailable` 和 ctx 错误的错误，`errors.Is(err, context.DeadlineExceeded)` 等判断不受影响；错误文本由裸的 ctx 错误（如 `context deadline exceeded`）改为 `持久运行锁不可用: <ctx 错误>`。新增一致性测试包 `core/durable/storetest`：自定义 Store 用 `storetest.Run` 在同一后端的两个实例上验证上述契约中可在通用环境检验的部分（不含长时间持锁、进程退出后释放与 `ErrLeaseLost`），以及跨实例审批续跑与持久操作回放；`FileStore` 已接入。以租约实现锁的后端可设置 `storetest.Options.Leases`（TTL 与 `Expire`、`Crash` 两个钩子），额外验证崩溃后接管、续约维持长时间持锁、接管后旧持有者写入返回 `ErrLeaseLost`（含同一进程内的旧持有者）、过期但未被接管时仍可写入。
- `tools.Rejected(message, data)` 与 `tools.RejectedResult`：业务拒绝作为工具结果交给模型，经 Dispatcher 持久执行时记为已完成、恢复时只回放；此前 Dispatcher 把任何 `Success=false` 结果当作失败并中止执行。直接返回工具收到业务拒绝时不作为答案，继续下一轮。业务拒绝只认 `Rejected` 构造的结果：`Result` 是包外无法构造的类型（JSON 编码仍为 `{"error":"rejected","message":...,"data":...}`），透传上游 JSON 的工具拿到同形状的 map 按普通失败处理；Dispatcher 日志在 `ToolOutput` 之外以 `goagent_rejected` 字段标记拒绝，回放时据此重建。迁移：按 `Result.(map[string]any)` 读取拒绝内容的代码改用 `tools.RejectedResult` 取 message，或对 `Result` 做 JSON 编码；此前写入、没有该标记的拒绝记录回放时按普通失败处理，进行中的持久运行须在升级前结束。
- `tools.ReconcilableTool`：执行中断、结果未知的调用在重跑前按原执行键核对，已生效则补记为完成而不再执行。`durable.OperationPolicy` 新增 `Reconcile` 与 `Resumable`。
- Builder 新增 `WithModelRetry(n, backoff)`（默认 0，不重试）：原生流路径在 429、5xx、连接错误时于同一回合内重试，已输出文本后不重试；优先按 `Retry-After` 等待，不越过截止时间，`Retry-After` 超过 1 分钟时不等待、直接失败（等待期间持有回合的操作锁）；OpenAI/DeepSeek 的 `Retry-After` 无法解析时视为未给出、改用 backoff，此前按 60 秒处理；每次重试先占根预算（预算键为回合键派生的 `retry/N`），计入 `new_model_invocations`，不计入 `model_calls` 与 `MaxIterations`；持久日志仍为一条回合记录，配置不进入意图。新增观测事件 `model_retry`。
- `llm.ProviderError`（`StatusCode`、`RetryAfter`、`Retryable()`）。`Retryable` 对没有状态码的错误按白名单判断：网络超时、连接被拒绝或重置、连接意外关闭（EOF）、DNS 暂时失败可重试；证书与 TLS 错误、域名不存在、不支持的协议等不重试（`*url.Error` 总是实现 `net.Error`，不能据此认定为连接错误）。OpenAI/DeepSeek 截取 `Retry-After` 响应头，Gemini 读取 `google.rpc.RetryInfo`。
- 嵌套续跑：`RunnableToolConfig.Resumable`、`workflow.DurableGraph.AsChildRunnable`、`durable.WaitError`/`durable.Waits`、`durable.WithResume`/`ResumeInput`、`builder.WaitingError`/`builder.ErrWaiting`。子图审批暂停时父 Agent 以 `ErrWaiting` 结束，宿主按等待路径提供审批后用同一执行键再次调用即可续跑，已完成的模型回合与工具调用只回放。未被采纳的审批保持等待并标记 `Rejected`，`ChildContinuation.Reason` 给出原因类别：`approval_mismatch`（审批键不符，`workflow.ErrApprovalMismatch`）或 `before_approve`（`WithBeforeApprove` 的钩子返回错误，`*workflow.ApprovalRejectedError`）；检查点读写失败、钩子 panic、解锁失败等照常作为失败返回，不再被改写成未采纳的等待而丢失原始错误。等待只能由声明 `OperationPolicy.Resumable` 的持久操作承载：其他操作收到 `*durable.WaitError` 时记为失败（`FailureKind` 为 `not_resumable`）并返回 `durable.ErrWaitNotResumable`，此后返回 `OperationError`，不再记成永远无法续跑的等待；`durable.CanWait` 报告当前操作能否承载等待，`AsChildRunnable` 在不可续跑的操作内于执行任何节点前失败。`AsChildRunnable` 的检查点与节点内持久操作写在父操作日志的 Store（新增 `durable.JournalStore`）中，不使用 `DurableConfig.Store`，子图与父流程因此总是共用同一 Store，崩溃后续跑不会因子图 Store 不同（如进程内存）而从头重跑。观测的错误类别对等待记为 `waiting`。

- Builder 新增 `WithParallelToolCalls(n)`（默认 0 按顺序执行，n>=2 开启并发）与标记接口 `interfaces.ConcurrentCallTool`。

- Builder 新增 `WithEmptyAnswerRetries(n)`（默认 0，关闭时行为与日志不变）：模型以 stop 结束且无正文、无工具调用时，不追加空 assistant 消息，改为追加固定 user 消息重问；每次重问占用一次 MaxIterations 额度并消耗一次预算，持久模式下空回合按已完成记录、恢复时回放。超过次数或已是最后一轮仍按原方式报错。

- 新增 `tools.ArgumentErrorResult`，识别 Dispatcher 交还模型的参数错误结果。

- `DispatchConfig.OnResult` 在每次工具结果（首次执行、日志回放、交还模型的参数错误）后同步回调 `tools.DispatchResult`，宿主可在崩溃恢复后重建证据编号等状态；回调失败或 panic 中止本次调用，不影响日志。Builder 同轮并发执行时，回调经新增的 `tools.DeferResults` 推迟到整轮结束后按模型给出的顺序触发，首次执行与恢复回放顺序一致；宿主自行并发调用 `Invoke` 时顺序不确定，应从 `ExecutionKey` 派生编号。回调不受 `DispatchConfig.Timeout` 约束。

- 新增 `tools.DispatchTimeoutProvider` 与 `RunnableToolConfig.Timeout`，工具可声明经 Dispatcher 调用时的超时，子 Agent 不再受 30 秒默认值限制。

- 持久图新增 `workflow.WithBeforeApprove`（`CompileDurable` 增加可变参数 `opts ...DurableOption[T]`），`durable.Runner` 新增 `BeforeApprove`：在运行锁内、批准生效前核对外部数据，拒绝或 panic 时不改动检查点。

- 预算新增 `Controller.Remaining(ctx)`；nil 控制器返回 `budget.Unlimited`。

- 批量评测增加按预先声明任务契约选择直返/推理的模式，，原始答案标签不参与路由。

- 新增固定种子的 12 类批量评测、逐条结果持久化、默认与直返分组统计，以及千级执行边界和 SDK 协议回归；支持导入脱敏业务题集。

- Builder 新增显式 `WithReturnDirectTools`，单个终态工具成功后直接结束原生工具循环，省去模型总结请求；多工具保持常规循环，保留真实用量和完成处理。

- 新增可选 `llm.ToolStreamClient` 与 OpenAI 原生工具流，Builder 自动复用工具对话轮次直接回答，消除额外 READY/答案请求；去除流式请求中的重复系统提示，保留原生消息与工具调用 ID。

- 新增 `core.NewStreamRunnable` 与 Builder `AsRunnable()`，同步、流式、Batch 和 Pipe 绑定同一事件执行源，提供流式能力声明与类型化来源。
- 新增 `evaluation/agentbench`，提供请求预算、实际 SDK 协议检查、批量评测和历史失败记录。

- Builder retrieval integration via `interfaces.DocumentRetriever` and `WithRetriever`, with Unicode-safe evidence limits and numbered source metadata.
- OpenAI `CompleteStream` and `ChatStream` with structured deltas, terminal usage, and asynchronous error propagation.
- Real streaming agent support for structured and token-only clients, including upstream cancellation on reader close.

### Changed

- `observe.ErrorKind` 新增类别 `panic`：错误链中可用 `errors.As` 识别出 `*errors.PanicError` 时返回它，优先于其他类别；此前 panic 归为 `execution`。现有类别为 `canceled`、`deadline`、`waiting`、`attention`、`panic`、`execution`。panic 结束的观测仍为 `<类型>_error` 事件、span 状态为 Error（描述为 `panic`），Event 与 span 都不含 panic 值和调用栈。按 `ErrorKind == "execution"` 统计失败的观测方需同时计入 `panic`。

- `ExecuteStream`（及 `AsRunnable`）执行 goroutine 内的 panic（上下文策略、工具、中间件、检索、记忆、回调、模型客户端等）不再使进程退出：转为 `*errors.PanicError`，经 error 事件交给调用方，agent 观测以失败结束，调用方不再先收到 `io.ErrUnexpectedEOF`。模型调用的 panic 不再重新抛出，同样转为该错误。中间件链（中间件、模型、工具）内的 panic 在交给 errorHandler 与 `OnError` 前即转为该错误，与普通错误走同一路径。框架自己启动、会调用宿主代码的其他 goroutine 同样不再因 panic 使进程退出：有错误出口的转为 `*errors.PanicError` 交给该出口，没有的只交给全局 `PanicHandlerRegistry` 记录（指标与日志）。具体为：`BaseChain` 的步骤（`Invoke` 与 `Stream`，步骤 panic 时不论 `StopOnError` 都以 `failed` 终止本链并交给 `OnChainError`）、`BaseRunnable.Batch` 的 invoker、`RunnablePipe`/`RunnableSequence` 调用下游 `Stream`、`core.ToChannel` 的 Generator；`tools.ToolExecutor` 的工具与 errorHandler（作为该调用的错误结果，panic 不重试，顺序执行同样返回该错误）；`distributed.CircuitBreaker` 的 `OnStateChange`（只记录）；stream 包的 `Multiplexer`（`AddConsumer` 中 `OnStart` 的 panic 作为返回的错误、消费者不加入；`OnChunk`/`OnError` 的 panic 使该消费者停止接收，其他消费者照常，`Start` 返回这些 panic；`OnError`/`OnComplete` 的 panic 只记录；同一消费者的回调串行执行，任一回调 panic 后不再收到任何回调，包括已触发的 `OnError`/`OnComplete`。源结束（含 EOF）时 `Start` 不再等到 ctx 结束（默认流超时 5 分钟）才返回，而是在各消费者处理完已缓冲的数据与 `OnError`/`OnComplete` 后返回；`OnError`/`OnComplete` 改在该消费者自己的处理协程中、排在它已缓冲的数据块之后调用，此前在独立 goroutine 中触发，可能早于数据块；ctx 结束时不再处理缓冲数据，消费者收到 `OnError`(ctx 的错误) 与 `OnComplete` 后 `Start` 返回；被 `RemoveConsumer`/`Close` 移除的消费者不再收到结束回调，`Close` 也不再等待结束回调；`Start` 运行中 `AddConsumer` 加入的消费者从加入时起接收后续数据并照常收到 `OnError`/`OnComplete`，`Start` 等它处理完才返回，此前它没有处理协程，收不到数据块，只在独立 goroutine 中收到结束回调；源结束后（即使 `Start` 尚未返回）加入的消费者留给下一次 `Start`）、`StreamManager.Process`（handler panic 作为返回的错误，不再调用 `OnError`/`OnComplete`）与 `Transform`/`Filter`、`Writer` 的 `TransformFunc`、各流中间件与 `DataPipelineAgent`/`StreamingLLMAgent` 的处理 goroutine（作为流错误写出；`TransformMiddleware` 不再把转换函数同时设为 writer 的 `TransformFunc`，每个块只转换一次，转换 panic 的错误块因此能写出）、`TeeMiddleware` 的消费者（只记录，此后不再投递给它）、`MultiModeStream` 的 Callback 与 `FilterStream`/`TransformStream`（只记录，该模式或输出流随之结束）；以及检索（`EnsembleRetriever`、`HybridRetriever`）、`toolkits.ToolkitExecutor` 并行执行、MCP `StandardToolBox.ExecuteBatch` 与 `StandardExecutor.ExecuteWithTimeout`、`AggregatedSearchEngine`、`multiagent` 的并行/层级协作、共识投票与消息路由、`performance.AgentPool` 工厂与 `BatchExecutor`、`ContextEnrichmentMiddleware` 异步 enricher、`planning.AgentExecutor` 步骤、`reflection` 后台反思、`HierarchicalMemory` 后台整理、`devtools.Recorder` 的 Writer（由 `Close` 返回），`checkpoint.DistributedCheckpointer` 的异步复制与健康检查把后端 panic 按普通失败处理（复制忽略、记为不健康）。`core.InterruptManager` 的 `OnInterruptCreated`/`OnInterruptResolved` 钩子改在锁外调用，钩子内可以调用 manager 的方法（此前 `onResolved` 在持锁时调用，会死锁）；`onResolved` 在响应交给等待中的 `CreateInterrupt` 之前执行，`CreateInterrupt` 返回时它已执行完；`onResolved` 的 panic 由 `RespondToInterrupt` 作为 `*errors.PanicError` 返回，等待方照常收到响应，`onCreated` 的 panic 由 `CreateInterrupt` 返回并撤销该中断；中断的状态快照改在登记之前保存，中断对外可见时快照已经写入。`CancelInterrupt` 后 `CreateInterrupt` 返回 `CodeContextCanceled` 错误，此前返回 nil 响应与 nil 错误，`ExecuteWithInterrupts` 随即解引用 nil 而 panic；`CreateInterrupt` 无论收到响应、被取消、超时还是 ctx 结束，返回时都清理该中断的内部状态，`ListPendingInterrupts` 不再列出已失效的中断，之后的 `RespondToInterrupt` 返回 not found，等待方退出前已被接受的响应以该响应为准；重复响应同一中断返回 `CodeInvalidInput` 错误，不再覆盖响应并再次调用 `onResolved`；`onCreated` 执行期间到达的响应先暂存，`RespondToInterrupt` 立即返回，`onResolved` 由 `CreateInterrupt` 在 `onCreated` 完成后调用（其 panic 只记录），对同一中断 `onCreated` 一定先于 `onResolved` 完成，`onCreated` 内响应同一中断也不会死锁；`onCreated` panic 时期间暂存的响应随中断一起丢弃，不调用 `onResolved`。`CreateInterrupt` 传入的 ID 与尚未结束清理的中断重复时立即返回 `CodeAlreadyExists` 错误，不覆盖原中断的登记与状态快照、不调用 `onCreated`，此前会覆盖原登记，原等待方收不到响应只能等到超时；checkpointer 的 `Save` panic 时 `CreateInterrupt` 返回 `*errors.PanicError` 并释放占用的 ID；自动生成的中断 ID 改为 `interrupt_<UUID>`，此前由秒级时间戳与进程内计数器组成，进程在同一秒内重启后会重复，多个进程共用 checkpointer 时快照 key 冲突；已结束的中断的 ID 可以复用。需要在等待期间响应的调用方应预先设置 `Interrupt.ID`，`CreateInterrupt` 不回写传入对象。新增 `core.CallSafely`、`core.RecoverPanic`、`core.ReportPanic` 供自定义组件在调用宿主代码或自起 goroutine 时复用。

- `DispatchConfig.Timeout` 改为单次调用的默认超时，工具声明的超时替代它；计时从取得并发槽位开始，不再包含排队。需要限制排队加执行总耗时的调用方应在 ctx 上设置截止时间。
- 原生工具循环的结构化工具结果不再做 HTML 转义，`<`、`>`、`&` 原样交给模型与直接答案，也不带尾随换行。结果含这些字符且运行到一半的持久运行，恢复时后续模型回合的意图摘要会变化而被拒绝；升级前需排空这类运行。

- 直接返回工具遇到 Dispatcher 交还的参数错误时，不再中止，改为按普通工具结果交还模型改正并继续循环；最后一轮仍传错时按 MaxIterations 耗尽报错并附带参数错误。其他失败仍中止。

- 持久模式的无效工具计划按原因分别报错（缺少 ID、ID 重复、未提供的工具、参数不是 JSON 对象）并带工具名，替代统一的 `model returned invalid tool plan`；日志仍只记录失败类别。

- Builder 原生工具循环在已有工具结果且只剩最后一次请求时停止提供工具，将额度用于最终回答，避免无预算收尾的重复调用；应用评测提示区分原样返回和证据推理。

- 原生工具循环中的字符串结果直接传入工具正文，避免额外 JSON 引号/转义干扰模型原样输出；结构化结果继续使用 JSON。

- OpenAI 工具请求采用 `tools/tool_calls`，保留旧 `function_call` 响应兼容；支持并发工具分片合并、用量传递和流中错误。仅支持旧 `functions` 请求的服务需要升级端点。
- 自反思任务必须显式提供 `WithTaskExecutor`，不再返回模拟成功结果；各执行入口委派给同一真实执行器。
- GoT 非极简模式构图时，一轮扩展没有新增节点（LLM 失败、输出无法解析或全部被剪枝）即停止构图，不再对同一批候选反复调用 LLM 空转到 ctx 截止（无截止时间时永不返回，master 上已存在）；LLM 持续失败时 `Invoke` 在两次调用后返回该错误。构图期间 ctx 被取消时 `Invoke`、`InvokeFast`、`RunGenerator` 返回 ctx 错误，不再带着半张图继续执行。

- `RAGAgent` now uses supplied retrievers or vector stores. Unsupported non-nil inputs fail validation; nil preserves the prompt-only preset.
- `ConfigureForRAG` no longer caches answers implicitly or rewrites the question as context. Applications should configure caching explicitly when evidence freshness and session isolation are accounted for.
- ReAct `Stream` now emits intermediate reasoning/tool snapshots and one terminal chunk. `Invoke`, `InvokeFast`, `Stream`, and `RunGenerator` share the execution loop; consumers stopping early must cancel their context.

- 推理 Agent 的工具回调 panic、或工具返回 `*errors.PanicError` 时中止本次执行并以失败结束，不再写入 observation 继续调用模型（ReAct、CoT、ToT、MetaCoT）；各推理 Agent 的 `Stream` 与 GoT/SoT 并行 worker 在 goroutine 边界恢复宿主 panic 并转为 `*errors.PanicError`，不再使进程退出。
- `core.InterruptManager`：`RespondToInterrupt` 传入 nil 响应返回 `CodeInvalidInput`，此前在持锁时 panic 并永久占住锁、整个 manager 卡死；保存状态快照期间的 `CancelInterrupt` 不再被静默丢弃，`CreateInterrupt` 在保存完成后不再登记并返回 `CodeContextCanceled`；内部状态改为每个 ID 一个条目，所有加锁处统一 defer 解锁；已取消但等待方尚未退出的 ID 不可复用。
- `stream.Multiplexer` 被 `RemoveConsumer`/`Close` 移除的消费者不再收到缓冲数据与结束回调；错误计数改为原子操作，消除数据竞争；`AddConsumer` 改在锁外调用 `OnStart`，回调中可以调用 `Stats`/`Consumers`/`Close`。`TeeMiddleware` 对同一消费者按顺序串行回调，panic 后不再调用它。
- `tools.DeferResults`：推迟的调用改由 deliver 结束观测，结果回调失败时记为 `tool_error`，此前 invoke 返回时即按成功结束；`AsRunnable` 不再推迟，避免延迟的 `tool_end` 返回 `context canceled`；未 deliver 的调用在 `DeferResults` 的 ctx 结束时放弃交付并以该错误结束观测。
- 子进程测试统一设置截止时间：新增 `panictest.CombinedOutput`/`panictest.ChildTimeout`，超时即杀掉并回收子进程、输出可定位的错误，测试超时退出时不再遗留孤儿进程。
- panic 转成的错误文本不再包含 panic 值与调用栈：默认 `PanicHandler` 的 Message 固定为“panic 已恢复”，不再向 Context 写入 `panic_value`/`stack_trace`；`RunnableTool`、`durable.Runner` 与 `workflow.DurableGraph` 的批准前置校验改为返回 `*errors.PanicError`。panic 值与调用栈只能用 `errors.As` 取 `*errors.PanicError` 读取，按旧文本（`panic recovered`、文本含 panic 值）匹配的代码需改用 `errors.As`；自定义 handler 的错误文本同样不应包含二者。
- `CallbackManager`、`Container.Resolve`、`EnhancedPluginRegistry` 与 `PluginRegistry.Register` 改为在锁外调用宿主回调、工厂与插件方法，回调或工厂中增删回调、解析其他服务、访问注册表不再死锁；`CallbackManager` 本轮只通知复制下来的回调，增删从下一轮生效；`Container` 并发首次解析可能各调用一次工厂，先写入者胜出。
- `core.InterruptManager.CreateInterrupt` 传入 nil 中断返回 `CodeInvalidInput`，此前对 nil 解引用 panic。
- `core.InterruptManager.CancelInterrupt` 对不存在或已清理的 ID 返回 `CodeAgentNotFound`（与 `RespondToInterrupt` 一致），此前返回 nil，调用方无法区分是否真的取消。
- `mcp/remote` 的 stdio 互操作测试改用 `exec.CommandContext` 并设置 `WaitDelay`，超时后子进程被杀掉并回收。
- `ExecuteStream` 中工具执行失败时，终态 `error` 事件的 `Tool` 填为失败的工具名（工具选择路径与原生工具流的顺序、并发执行均适用），此前为空，消费者无法知道是哪个工具失败。
- 破坏性变更：`(*errors.AgentError).Error()` 不再输出 `Context`（此前追加 `(k=v, ...)`），避免 URL、模型参数、用户输入随错误文本进入日志、事件与模型输入；`*AgentError` 新增 `LogValue()` 实现 `slog.LogValuer`，结构化日志以 group 输出含 `context` 的全部字段；新增 `errors.RedactURL`，连接类错误与各工具、存储、通信组件写入 `url`/`endpoint` 前去掉 userinfo、query 与 fragment。按 `Error()` 文本匹配 Context 键值的代码需改用 `GetContext` 或 `LogValue`；`distributed.Coordinator` 不再因非 2xx 响应体含 `timeout` 等关键字而故障转移。
- `InputValidator` 的校验错误 Message 带上具体原因与参数名（如 `required parameter validation failed: required parameter is missing: query`），不含参数值，`Error()` 交还模型时仍可据此改正。
- `postgres.New` 连接失败时不再把 DSN 写入错误，Context 的 `endpoint` 改为由 pgx 解析出的 `host/dbname`，解析失败则不写，key=value 形式 DSN 中的密码不再进入 Context 与 `Error()`；`github.com/jackc/pgx/v5` 由间接依赖变为直接依赖。
- `specialized.HTTPAgent` 请求失败时，错误 Context 的 `url`、底层 `*url.Error` 进入错误文本的 URL 以及请求日志中的 `url` 均经 `errors.RedactURL` 去掉 userinfo、query 与 fragment，此前为原始 URL。
- 推理 Agent 的 LLM 降级分支不再吞掉 panic：LLM 调用返回 `*errors.PanicError`（回调或 LLM 客户端 panic 被恢复）时，SoT 加权聚合、GoT 思考扩展与 LLM 评分、CoT 工具结果后的再推理、MetaCoT 的问题分解/追问/综合/自我批评/改进不再退回默认答案、中性分或跳过该步，而是返回该错误、以失败结束且不再调用模型；`agents.HybridRouter` 中某个策略返回 `*PanicError` 时直接返回，不再投票或退回 fallback。普通 LLM 错误的降级行为不变。
- `workflow.DurableGraph` 中存储/序列化、检查点解码与分支路由的 panic 改为返回 `*errors.PanicError`（保留 panic 值与调用栈，可用 `errors.As` 识别），此前为丢弃 panic 信息的固定文本错误；错误文本由 `... panicked` 变为 `... 发生 panic`。
- `tools.ValidateInputWithSchema`（`mcp/toolbox.StandardToolBox.Validate` 使用）的校验错误 Message 带上字段名（如 `required field is missing: name`、`expected string: tags[1]`），不含参数值，此前字段名只在 Context，`Error()` 交还模型时无从知道是哪个字段。
- `InputValidator` 的自定义校验（`ValidatableTool.Validate`）返回非 `AgentError` 时，`Error()` 只给固定的 `tool custom validation failed: 校验未通过`，原文仅放在 Context 的 `validation_error`，此前原文（可能含参数值）直接拼进 Message；返回 `AgentError` 时取其 Message 与参数名。
- `distributed.Coordinator` 改为按错误类型决定故障转移：`context.DeadlineExceeded`、`net.Error` 超时、`ECONNREFUSED`/`ECONNRESET` 以及 Context `status_code` 为 502/503/504 时转移，调用方 ctx 已结束时不转移；此前靠匹配 `Error()` 文本，网关类状态码与 `Client.Timeout` 超时都不会转移，而仅文本含 `timeout` 等关键字的错误会被误转移。
- MetaCoT 搜索失败后回退为直接回答时，直接回答返回的 `*errors.PanicError` 不再被丢弃，本次执行以该错误失败；普通错误仍只留空答案。推理 Agent 与 `HybridRouter` 的降级分支统一用 `agents/base.IsPanic` 判断。
- `agents.SupervisorAgent` 子任务 goroutine 中路由器或子 Agent 直接 panic 时不再导致进程退出：panic 转为 `*errors.PanicError` 写入该任务的 `TaskResult`。
- `agents.SupervisorAgent.Invoke` 如实反映子任务结果，此前不论子任务是否失败都返回 nil 并计为成功：任一子任务结果含 `*errors.PanicError` 时返回这些错误（`errors.Join`，可用 `errors.As` 识别）；全部子任务失败时返回包装全部子任务错误的 `CodeAgentExecution`；部分失败仍返回汇总结果，`Status` 为 `partial`、`Metadata["tasks_failed"]` 为失败数，计入新增的 `partial_tasks` 指标而不计入 `successful_tasks`。返回错误时同时返回 `Status` 为 `failed` 的汇总输出。新增 `SupervisorConfig.FailOnAnyError`（默认 false），为 true 时任一子任务失败即返回错误。重试等待改为响应 ctx 取消，`*PanicError` 不再重试（即使匹配 `RetryableErrors`）。
- `core.InterruptManager.CancelInterrupt` 对已取消的中断返回 `CodeAgentNotFound`，此前同 ID 重复取消返回 nil；保存状态快照期间的首次取消仍然生效。
- `planning.AgentExecutor` 的可重试错误判断改为不区分大小写的子串匹配，此前只匹配前缀/后缀，`dial tcp ...: connection refused by peer`、`Service Unavailable` 等错误不会重试。
- `errors.RedactURL` 堵住绕过：逗号分隔的多地址（NATS 集群）逐段脱敏，query 中逗号之后的片段一并丢弃；密码含未转义 `/`、`?`、`#` 时丢弃 scheme 之后到最后一个 `@` 为止的内容（`host:port/path` 且路径含 `@` 的地址会被过度裁剪）；key=value 形式 DSN 只保留 `host`、`port`、`dbname`。凭据放在路径中的 URL（Slack webhook、Telegram bot）不处理。
- `*errors.AgentError` 实现 `zapcore.ObjectMarshaler`，zap 引擎（含 kart-io/logger 的 `Errorw(..., "error", err)`）以对象输出与 `LogValue` 相同的字段（含 `context`），此前只有 `Error()` 文本、Context 丢失；同时实现 `fmt.Formatter`，`%v`/`%s` 同 `Error()`，`%+v` 追加按键排序的 `context: k=v, ...`（`zap.Error` 的 `errorVerbose` 字段随之包含 Context）。zap 日志中该字段由字符串变为对象；`go.uber.org/zap` 由间接依赖变为直接依赖。
- 新增 `errors.RedactURLError`：返回把错误链上 `*url.Error` 的 URL 经 `RedactURL` 脱敏后的新错误，不修改原错误，`Unwrap` 仍得到原底层错误（如 `*net.OpError`），`errors.Is(context.DeadlineExceeded)`、`Timeout()` 与外层 `*AgentError` 的 Code 不受影响。`tools/practical` 的 `api_caller`（`auth.location=query` 时注入的 api key）与 `web_scraper`、`tools/http.APITool`、`mcp/tools.HTTPRequestTool`、`distributed.Client` 全部请求方法、`document.WebLoader`/`PDFLoader` 的传输与 URL 解析错误，在返回、写入 `ToolOutput.Error`/`ToolResult.Error` 或交给回调前统一脱敏，此前 resty/net/http 错误文本中的完整 URL（含 query 凭据）会经 observation 交给模型；`distributed.Client` 的 Debug 日志中的 `endpoint`/`url` 同样脱敏；`specialized.HTTPAgent` 改用该函数（不再就地改写底层 `*url.Error`），成功路径 `ToolCalls[].Input.url` 也脱敏。
- `utils/httpclient.NewClient` 创建的 resty 客户端改用对错误参数做 URL 脱敏的 logger，重试时的 `WARN RESTY ... Attempt` 日志不再打印 query 中的 api key 与 userinfo。`Config.Debug=true` 时 resty 以字符串打印的请求日志中，绝对 URL 与带 query/fragment 的请求 URI 同样经 `errors.RedactURL` 脱敏；请求与响应日志中的 `Authorization`、`Proxy-Authorization`、`Cookie`、`Set-Cookie` 及名称含 key/token/secret 的头替换为 `[REDACTED]`（只改日志副本，不影响实际请求）。
- `api_caller.ExecuteWithRuntime` 从 runtime state（键 `api_key_<url>`）读取的 api key 真正用于请求，此前写在重新解析出的参数副本上、`Execute` 又解析原始参数，注入从不生效；`credentials` 缺省时不再因写 nil map 而 panic。
- `executor.AgentExecutor` 的 `Execute` 与 `RunGenerator` 经 `core.CallSafely` 调用 `Memory.SaveContext`：SaveContext panic 或返回 `*errors.PanicError` 时本次执行失败，`Execute` 返回 Status 为 `failed` 的输出与该错误，`RunGenerator` 在成功输出之后再产出一条 `failed` 输出与该错误，此前 panic 直接崩溃调用方、PanicError 被当作普通错误吞掉；普通错误仍尽力而为、不影响结果。
- `tools/practical.WebScraperTool` 成功与失败结果中的 `url`，以及 `document.WebLoader` 回调的 `url`、`document.PDFLoader` 远程来源回调的 `source`，改为经 `errors.RedactURL` 脱敏，此前原样带出 userinfo 与 query 凭据；本地文件路径与文档 `Metadata["source"]`（数据）保持原值。
- `tools/practical.WebScraperTool` 以请求 URL 解析页面相对链接与图片时先去掉请求的 userinfo，只含 fragment 的自引用不再继承请求 query；此前 `links`/`images` 会带出 `user:pass@` 与 query 中的令牌。页面中的绝对链接保持原样。
### Deprecated

- `interfaces.Agent/Runnable` 为旧消息协议，新增编排统一使用 `core.Runnable[I,O]`；现有 API 保留迁移路径。
- 旧 `CrossEncoderReranker` 名称改为准确的 `LexicalOverlapReranker`，不代表实际交叉编码器推理。

⚠️ **Cache API Deprecation** - 简化缓存实现，减少过度设计

以下缓存函数已标记为 **Deprecated**，将在 v2.0.0 中移除：

- `cache.NewInMemoryCache()` - 请改用 `cache.NewSimpleCache()`
  - 理由：实现过于复杂，包含不必要的特性（maxSize、cleanupInterval 参数）
  - 迁移：将 `NewInMemoryCache(100, 5*time.Minute, 1*time.Minute)` 改为 `NewSimpleCache(5*time.Minute)`

- `cache.NewLRUCache()` - 请改用 `cache.NewSimpleCache()`
  - 理由：LRU 驱逐逻辑在实际场景中很少使用，SimpleCache 基于 TTL 的方式更简单有效
  - 迁移：将 `NewLRUCache(100, 5*time.Minute, 1*time.Minute)` 改为 `NewSimpleCache(5*time.Minute)`

- `cache.NewMultiTierCache()` - 请改用 `cache.NewSimpleCache()`
  - 理由：多级缓存在单进程应用中过于复杂，实际使用场景有限
  - 迁移：单进程应用使用 `NewSimpleCache()` 即可，分布式场景建议使用 Redis + 本地缓存方案

**向后兼容性**：所有 deprecated 函数在 v1.x 版本中仍然可用，不会影响现有代码。

**迁移指南**：
- 完整的迁移指南请参考 [`docs/guides/CACHING_GUIDE.md`](docs/guides/CACHING_GUIDE.md)
- 扫描工具：`go run tools/migrate-cache.go scan ./...`
- 自动迁移：`go run tools/migrate-cache.go replace ./...`

**相关变更**：
- 已将 `tools/middleware/caching.go` 从 `NewLRUCache` 迁移到 `NewSimpleCache` [commit: d7bd117]
- 已更新示例代码 `examples/integration/langchain-inspired/langchain_demo.go` 使用 `SimpleCache`
- 新增文档 `docs/guides/CACHING_GUIDE.md` - 详细的缓存使用指南
- 更新文档 `docs/guides/TOOL_MIDDLEWARE.md` - 推荐使用 `SimpleCache`

### Performance

- **utils/parser.go**: Pre-compile regular expressions to improve performance by 60-87%
  - Added 13 package-level pre-compiled regex variables
  - Optimized `RemoveMarkdown()` to avoid compiling 8 regexes on every call (85% faster)
  - Optimized `ExtractJSON()`, `ExtractList()`, `ExtractAllCodeBlocks()` methods (50-95% faster)
  - Added regex cache for dynamic patterns in `ExtractCodeBlock()`, `ExtractKeyValue()`, `ExtractSection()`
  - Reduced memory allocations by ~40-50%
  - Added comprehensive benchmark tests in `utils/parser_bench_test.go` (20 benchmarks)
  - Excellent concurrent performance: 2.5-9.6x speedup on 28-core CPU
  - Eliminated all staticcheck SA6000 warnings
  - See `/tmp/goagent-regex-analysis/performance_report.md` for detailed analysis

### Added - Advanced Reasoning Patterns

#### New Agent Types
- **Chain-of-Thought (CoT)** - Step-by-step reasoning with justification
  - Zero-shot and few-shot modes
  - Configurable reasoning depth
  - Self-verification support
  - Location: `agents/cot/`

- **Tree-of-Thought (ToT)** - Multi-path reasoning exploration
  - Multiple search strategies: DFS, BFS, Beam Search, MCTS
  - Configurable branching factor and depth
  - Thought evaluation and pruning
  - Parallel path exploration
  - Location: `agents/tot/`

- **Graph-of-Thought (GoT)** - DAG-based complex reasoning
  - Directed Acyclic Graph structure
  - Parallel node execution with topological sorting
  - Cycle detection
  - Multiple merge strategies (vote, weighted, LLM)
  - Location: `agents/got/`

- **Program-of-Thought (PoT)** - Code generation and execution
  - Multi-language support (Python, JavaScript, Go)
  - Safe mode with sandboxing
  - Code validation
  - Execution result capture
  - Location: `agents/pot/`

- **Skeleton-of-Thought (SoT)** - Fast long-form content generation
  - Skeleton generation and parallel elaboration
  - Dependency-aware scheduling
  - Multiple aggregation strategies (sequential, hierarchical, weighted)
  - Timeout control
  - Location: `agents/sot/`

- **Meta-CoT / Self-Ask** - Deep analysis with self-refinement
  - Automatic question decomposition
  - Recursive sub-question solving
  - Self-critique and improvement
  - Confidence estimation
  - Evidence collection and verification
  - Location: `agents/metacot/`

#### Builder API Extensions
- `WithChainOfThought()` - Create CoT agents
- `WithZeroShotCoT()` - Zero-shot CoT preset
- `WithFewShotCoT(examples)` - Few-shot CoT with examples
- `WithTreeOfThought()` - Create ToT agents
- `WithDFSToT()`, `WithBFSToT()` - Search strategy presets
- `WithBeamSearchToT(width, depth)` - Beam search configuration
- `WithMCTSToT(iterations)` - MCTS configuration
- `WithGraphOfThought()` - Create GoT agents
- `WithProgramOfThought()` - Create PoT agents
- `WithSkeletonOfThought()` - Create SoT agents
- `WithMetaCoT()` - Create Meta-CoT agents
- Location: `builder/reasoning_presets.go`

### Infrastructure

#### CI/CD
- **GitHub Actions Workflows**:
  - `ci.yml` - Continuous integration (test, lint, build)
  - `release.yml` - Automated releases on tag push
  - `pr.yml` - Pull request validation with coverage reporting
  - `nightly.yml` - Nightly builds and benchmarks
- **Automated Release Process**:
  - Multi-platform binary builds (Linux, macOS, Windows)
  - SHA256 checksum generation
  - Automatic GitHub Release creation
  - pkg.go.dev publication
- **Release Management**:
  - `scripts/create_release.sh` - Interactive release helper script
  - `.github/RELEASE.md` - Comprehensive release documentation
  - Pre-release support (alpha, beta, rc)

### Documentation

- **Comprehensive Agent Documentation** (`agents/README.md`):
  - Quick comparison table for all reasoning patterns
  - Decision tree for pattern selection
  - Detailed usage examples for each pattern
  - Configuration options reference
  - Performance comparison
  - Best practices guide
  - Testing instructions
- **Release Management Guide** (`.github/RELEASE.md`):
  - Semantic versioning guidelines
  - Step-by-step release process
  - Emergency hotfix procedures
  - Version compatibility matrix
  - Troubleshooting guide

### Changed

- **Import Layer Compliance**: Fixed Layer 1 import violations in `interfaces/` package
- **Test Suite**: Added comprehensive test coverage for all new reasoning patterns
- **Mock Implementations**: Improved test mocks for better interface compliance

### Fixed

- Import layering violations in `interfaces/memory.go` and `interfaces/tool.go`
- Test compilation errors in reasoning agent test files
- Mock setup issues in test suites

## 初始提取 - 2025-11-15

该段原标为 1.0.0，但项目从未发布 v1.0.0；内容对应首个 tag v0.0.1 之前的初始代码，其中多数模块已在 0.17.0 删除。

### Added - Core Framework

#### Phase 1: Foundation
- **State Management** - Thread-safe state management with `core/state.go`
- **Runtime & Context** - Runtime environment and context propagation
- **Store System** - Long-term storage with hierarchical namespaces
  - InMemoryStore implementation
  - RedisStore for distributed systems
  - PostgresStore for persistent storage
- **Checkpointer** - Session persistence and recovery
  - InMemoryCheckpointer
  - RedisCheckpointer for distributed checkpointing
  - DistributedCheckpointer with high availability

#### Phase 2: Middleware & Business Logic
- **Middleware Framework** - Extensible middleware architecture
- **Advanced Middleware**:
  - DynamicPromptMiddleware - Dynamic prompt enhancement
  - ToolSelectorMiddleware - Intelligent tool selection
  - RateLimiterMiddleware - Rate limiting protection
  - AuthenticationMiddleware - Identity verification
  - ValidationMiddleware - Input validation
  - TransformMiddleware - Data transformation
  - CircuitBreakerMiddleware - Circuit breaker pattern
  - CacheMiddleware - Response caching
- **LLM Abstraction** - Multi-provider LLM support
  - OpenAI integration
  - Google Gemini integration
  - DeepSeek integration
- **Memory Management** - Conversation and case-based memory

#### Phase 3: Advanced Features
- **Agent Builder** - Fluent API for agent construction
- **Pre-configured Agent Templates**:
  - QuickAgent - Simple agent creation
  - RAGAgent - Retrieval-augmented generation
  - ChatAgent - Conversational agents
  - AnalysisAgent - Data analysis (low temperature, high precision)
  - WorkflowAgent - Workflow orchestration
  - MonitoringAgent - System monitoring
  - ResearchAgent - Research and information gathering
- **Vector Database** - Memory-based vector storage and RAG retrieval
- **Tool System**:
  - Parallel tool execution with worker pool
  - Tool dependency graph with topological sorting
  - LRU cache with TTL support
  - Tool registry
- **Stream Processing**:
  - Stream manager with buffering
  - Stream multiplexing
  - Rate limiting for streams
  - Stream transformations

#### Enterprise Features
- **OpenTelemetry Integration**:
  - Distributed tracing with W3C Trace Context
  - Metrics collection
  - Agent-specific tracer API
  - HTTP and NATS carrier propagation
- **Multi-Agent Communication**:
  - MemoryCommunicator for local communication
  - NATSCommunicator for distributed systems
  - Message routing with pattern matching
  - Session management
- **Observability Middleware** - Integration with tracing and metrics

### Architecture

- **4-Layer Architecture**:
  - Layer 1: Foundation (interfaces, errors, cache, utils)
  - Layer 2: Business Logic (core, LLM, memory, storage)
  - Layer 3: Implementation (agents, tools, middleware)
  - Layer 4: Examples and Tests
- **Import Layering** - Strict import rules to prevent circular dependencies
- **Verification Tools** - Automated import layering verification script

### Documentation

- **User Guides**:
  - Quick Start Guide
  - LangChain Integration Guide
  - LLM Provider Documentation
  - Migration Guide
  - Production Deployment Guide
- **Architecture Documentation**:
  - Architecture Overview
  - Import Layering Rules
  - Import Verification Guide
- **Development Documentation**:
  - Testing Best Practices
  - Test Coverage Reports
  - Contributing Guidelines
- **Examples**:
  - Basic usage examples
  - Advanced patterns
  - Integration examples
  - Streaming examples
  - Observability examples
  - Multi-agent examples

### Testing

- **Test Coverage**: >80% overall coverage
- **Test Suites**:
  - Unit tests for all core components
  - Integration tests for complex workflows
  - Benchmark tests for performance
- **Testing Tools**:
  - Mock implementations for testing
  - Test helpers and utilities

### Performance

- Builder construction: ~100μs/op
- Agent execution: ~1ms/op (excluding LLM calls)
- Middleware overhead: <5%
- Parallel tool execution: Linear scaling to 100+ concurrent
- Cache hit rate: >90% with LRU
- OpenTelemetry overhead: <2% at 10% sampling
- NATS messaging: <1ms latency, 1000+ msg/s throughput

### Changed

- Refactored from goagent monolithic architecture
- Extracted pkg/agent as standalone framework
- Reorganized documentation structure
- Consolidated import layering rules

### Fixed

- Memory leaks in checkpointer implementations
- Race conditions in state management
- Import circular dependency issues
- Tool execution timeout handling

### Security

- Added authentication middleware
- Implemented rate limiting
- Added input validation middleware
- Secure context propagation in distributed tracing

## 版本说明

### 版本号

遵循[语义化版本](https://semver.org/lang/zh-CN/)。1.0 之前，破坏性变更只升次版本号（如 0.16 → 0.17）。

### 发布流程

1. 在本文件对应版本下记录变更
2. 合入 master 后由 Auto Tag 工作流按提交类型计算版本并打 tag
3. Release 工作流从本文件提取同名版本段落作为发布说明

---

[Unreleased]: https://github.com/kart-io/goagent/compare/v0.90.0...HEAD
[0.90.0]: https://github.com/kart-io/goagent/compare/v0.89.1...v0.90.0
[0.89.1]: https://github.com/kart-io/goagent/compare/v0.89.0...v0.89.1
[0.89.0]: https://github.com/kart-io/goagent/compare/v0.88.0...v0.89.0
[0.88.0]: https://github.com/kart-io/goagent/compare/v0.87.0...v0.88.0
[0.87.0]: https://github.com/kart-io/goagent/compare/v0.86.0...v0.87.0
[0.86.0]: https://github.com/kart-io/goagent/compare/v0.85.0...v0.86.0
[0.85.0]: https://github.com/kart-io/goagent/compare/v0.84.0...v0.85.0
[0.84.0]: https://github.com/kart-io/goagent/compare/v0.83.0...v0.84.0
[0.83.0]: https://github.com/kart-io/goagent/compare/v0.82.2...v0.83.0
[0.82.2]: https://github.com/kart-io/goagent/compare/v0.82.1...v0.82.2
[0.82.0]: https://github.com/kart-io/goagent/compare/v0.81.0...v0.82.0
[0.81.0]: https://github.com/kart-io/goagent/compare/v0.80.0...v0.81.0
[0.80.0]: https://github.com/kart-io/goagent/compare/v0.79.2...v0.80.0
[0.79.2]: https://github.com/kart-io/goagent/compare/v0.79.1...v0.79.2
[0.79.1]: https://github.com/kart-io/goagent/compare/v0.79.0...v0.79.1
[0.79.0]: https://github.com/kart-io/goagent/compare/v0.78.0...v0.79.0
[0.78.0]: https://github.com/kart-io/goagent/compare/v0.77.1...v0.78.0
[0.77.1]: https://github.com/kart-io/goagent/compare/v0.77.0...v0.77.1
[0.77.0]: https://github.com/kart-io/goagent/compare/v0.76.0...v0.77.0
[0.76.0]: https://github.com/kart-io/goagent/compare/v0.75.1...v0.76.0
[0.75.0]: https://github.com/kart-io/goagent/compare/v0.74.0...v0.75.0
[0.74.0]: https://github.com/kart-io/goagent/compare/v0.73.0...v0.74.0
[0.73.0]: https://github.com/kart-io/goagent/compare/v0.72.3...v0.73.0
[0.72.3]: https://github.com/kart-io/goagent/compare/v0.72.2...v0.72.3
[0.72.2]: https://github.com/kart-io/goagent/compare/v0.72.1...v0.72.2
[0.71.0]: https://github.com/kart-io/goagent/compare/v0.70.1...v0.71.0
[0.69.0]: https://github.com/kart-io/goagent/compare/v0.68.0...v0.69.0
[0.68.0]: https://github.com/kart-io/goagent/compare/v0.67.2...v0.68.0
[0.65.0]: https://github.com/kart-io/goagent/compare/v0.64.1...v0.65.0
[0.64.1]: https://github.com/kart-io/goagent/compare/v0.64.0...v0.64.1
[0.64.0]: https://github.com/kart-io/goagent/compare/v0.63.1...v0.64.0
[0.63.1]: https://github.com/kart-io/goagent/compare/v0.63.0...v0.63.1
[0.63.0]: https://github.com/kart-io/goagent/compare/v0.62.3...v0.63.0
[0.62.3]: https://github.com/kart-io/goagent/compare/v0.62.2...v0.62.3
[0.62.2]: https://github.com/kart-io/goagent/compare/v0.62.1...v0.62.2
[0.62.1]: https://github.com/kart-io/goagent/compare/v0.62.0...v0.62.1
[0.62.0]: https://github.com/kart-io/goagent/compare/v0.61.0...v0.62.0
[0.61.0]: https://github.com/kart-io/goagent/compare/v0.60.1...v0.61.0
[0.60.1]: https://github.com/kart-io/goagent/compare/v0.60.0...v0.60.1
[0.60.0]: https://github.com/kart-io/goagent/compare/v0.59.2...v0.60.0
[0.59.2]: https://github.com/kart-io/goagent/compare/v0.59.1...v0.59.2
[0.59.1]: https://github.com/kart-io/goagent/compare/v0.59.0...v0.59.1
[0.59.0]: https://github.com/kart-io/goagent/compare/v0.58.0...v0.59.0
[0.58.0]: https://github.com/kart-io/goagent/compare/v0.57.1...v0.58.0
[0.57.1]: https://github.com/kart-io/goagent/compare/v0.57.0...v0.57.1
[0.57.0]: https://github.com/kart-io/goagent/compare/v0.56.0...v0.57.0
[0.56.0]: https://github.com/kart-io/goagent/compare/v0.55.4...v0.56.0
[0.55.4]: https://github.com/kart-io/goagent/compare/v0.55.3...v0.55.4
[0.55.3]: https://github.com/kart-io/goagent/compare/v0.55.2...v0.55.3
[0.55.2]: https://github.com/kart-io/goagent/compare/v0.55.1...v0.55.2
[0.55.1]: https://github.com/kart-io/goagent/compare/v0.55.0...v0.55.1
[0.55.0]: https://github.com/kart-io/goagent/compare/v0.54.1...v0.55.0
[0.54.1]: https://github.com/kart-io/goagent/compare/v0.54.0...v0.54.1
[0.54.0]: https://github.com/kart-io/goagent/compare/v0.53.0...v0.54.0
[0.53.0]: https://github.com/kart-io/goagent/compare/v0.52.0...v0.53.0
[0.52.0]: https://github.com/kart-io/goagent/compare/v0.51.0...v0.52.0
[0.51.0]: https://github.com/kart-io/goagent/compare/v0.50.0...v0.51.0
[0.50.0]: https://github.com/kart-io/goagent/compare/v0.49.2...v0.50.0
[0.49.0]: https://github.com/kart-io/goagent/compare/v0.48.1...v0.49.0
[0.48.1]: https://github.com/kart-io/goagent/compare/v0.48.0...v0.48.1
[0.48.0]: https://github.com/kart-io/goagent/compare/v0.47.1...v0.48.0
[0.47.1]: https://github.com/kart-io/goagent/compare/v0.47.0...v0.47.1
[0.47.0]: https://github.com/kart-io/goagent/compare/v0.46.0...v0.47.0
[0.46.0]: https://github.com/kart-io/goagent/compare/v0.45.0...v0.46.0
[0.45.0]: https://github.com/kart-io/goagent/compare/v0.44.0...v0.45.0
[0.44.0]: https://github.com/kart-io/goagent/compare/v0.43.1...v0.44.0
[0.43.1]: https://github.com/kart-io/goagent/compare/v0.43.0...v0.43.1
[0.43.0]: https://github.com/kart-io/goagent/compare/v0.42.1...v0.43.0
[0.42.1]: https://github.com/kart-io/goagent/compare/v0.42.0...v0.42.1
[0.42.0]: https://github.com/kart-io/goagent/compare/v0.41.0...v0.42.0
[0.41.0]: https://github.com/kart-io/goagent/compare/v0.40.0...v0.41.0
[0.40.0]: https://github.com/kart-io/goagent/compare/v0.39.1...v0.40.0
[0.39.1]: https://github.com/kart-io/goagent/compare/v0.39.0...v0.39.1
[0.39.0]: https://github.com/kart-io/goagent/compare/v0.38.1...v0.39.0
[0.38.1]: https://github.com/kart-io/goagent/compare/v0.37.0...v0.38.1
[0.37.0]: https://github.com/kart-io/goagent/compare/v0.36.1...v0.37.0
[0.36.1]: https://github.com/kart-io/goagent/compare/v0.36.0...v0.36.1
[0.36.0]: https://github.com/kart-io/goagent/compare/v0.35.0...v0.36.0
[0.35.0]: https://github.com/kart-io/goagent/compare/v0.34.0...v0.35.0
[0.34.0]: https://github.com/kart-io/goagent/compare/v0.33.0...v0.34.0
[0.33.0]: https://github.com/kart-io/goagent/compare/v0.32.2...v0.33.0
[0.32.2]: https://github.com/kart-io/goagent/compare/v0.32.1...v0.32.2
[0.32.1]: https://github.com/kart-io/goagent/compare/v0.32.0...v0.32.1
[0.32.0]: https://github.com/kart-io/goagent/compare/v0.31.0...v0.32.0
[0.31.0]: https://github.com/kart-io/goagent/compare/v0.30.1...v0.31.0
[0.30.1]: https://github.com/kart-io/goagent/compare/v0.30.0...v0.30.1
[0.30.0]: https://github.com/kart-io/goagent/compare/v0.29.1...v0.30.0
[0.29.1]: https://github.com/kart-io/goagent/compare/v0.29.0...v0.29.1
[0.29.0]: https://github.com/kart-io/goagent/compare/v0.28.0...v0.29.0
[0.28.0]: https://github.com/kart-io/goagent/compare/v0.27.0...v0.28.0
[0.27.0]: https://github.com/kart-io/goagent/compare/v0.26.0...v0.27.0
[0.26.0]: https://github.com/kart-io/goagent/compare/v0.25.0...v0.26.0
[0.25.0]: https://github.com/kart-io/goagent/compare/v0.24.0...v0.25.0
[0.24.0]: https://github.com/kart-io/goagent/compare/v0.23.1...v0.24.0
[0.23.1]: https://github.com/kart-io/goagent/compare/v0.23.0...v0.23.1
[0.23.0]: https://github.com/kart-io/goagent/compare/v0.22.0...v0.23.0
[0.22.0]: https://github.com/kart-io/goagent/compare/v0.21.0...v0.22.0
[0.21.0]: https://github.com/kart-io/goagent/compare/v0.20.0...v0.21.0
[0.20.0]: https://github.com/kart-io/goagent/compare/v0.19.0...v0.20.0
[0.19.0]: https://github.com/kart-io/goagent/compare/v0.18.0...v0.19.0
[0.18.0]: https://github.com/kart-io/goagent/compare/v0.17.2...v0.18.0
[0.17.2]: https://github.com/kart-io/goagent/compare/v0.17.1...v0.17.2
[0.17.1]: https://github.com/kart-io/goagent/compare/v0.17.0...v0.17.1
[0.17.0]: https://github.com/kart-io/goagent/compare/v0.16.1...v0.17.0
[0.16.1]: https://github.com/kart-io/goagent/compare/v0.16.0...v0.16.1
[0.16.0]: https://github.com/kart-io/goagent/compare/v0.15.0...v0.16.0
