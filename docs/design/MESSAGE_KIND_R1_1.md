# R1-1：消息带外 Kind 与会话日志 schema 版本

状态：已按独立复审意见修订，owner 已于 2026-12-18 定稿待决问题（第 12 节）。来源：旧架构审计（基线 v0.77.1，原 `docs/reviews/GOAGENT_ARCHITECTURE_AUDIT.md`，见 git 历史） 的 R1-1、R2-5 与第 17 章决策。分支 `feat/r1-1-message-kind`，基线 v0.78.0。

## 1. 问题与目标

压缩与召回按消息正文前缀识别「目标锚点」「摘要」等特殊消息。用户输入以 `[任务目标锚点]\n` 开头会被当成锚点原样保留，以 `[此前对话的摘要]\n` 开头会被排除在用户原话之外（审计 CE-3，补丁 `t4-r1-1.patch` 已写出复现测试）。根因是身份靠内容声明，内容又可由用户控制。

目标：特殊消息的身份改由带外字段 `Kind` 承载；前缀常量只留给渲染。会话日志新增 schema 版本，旧格式日志恢复时显式报错，不迁移、不推断。

owner 已定、本文不再讨论的前提：

- 旧格式不识别，无迁移；新旧由 schema 版本区分，缺失或低于当前版本时恢复返回显式错误。
- schema 版本是新增概念，由 builder 写在会话首个事件，对所有 Store 实现生效，不复用 `core/session/file.go:29` 的 `fileVersion`（那是 FileStore 文件头格式版本）。
- `llm.Message.Kind` 标 `json:"-"`，持久化为 `session.MessageData` 的同级字段；provider 序列化与 intent 哈希看不到它。
- 零兼容层：不留 wrapper、别名、双轨。

## 2. 判断点清单（事实）

按「靠内容前缀或全文相等识别特殊消息」统计。

| # | 位置 | 判断 | 处置 |
|---|---|---|---|
| 1 | `builder/contextpolicy/compaction.go:476-478` `IsAnchor` | `HasPrefix(AnchorPrefix)` | 改读 Kind |
| 2 | `compaction.go:481-483` `IsSummary` | `HasPrefix(SummaryPrefix)` | 改读 Kind |
| 3 | `compaction.go:213-215` `c.isSummary` | `HasPrefix(c.summaryPrefix())`，前缀可由 `Prompts.SummaryPrefix` 覆盖 | 改读 Kind，删除该方法 |
| 4 | `compaction.go:156-166` 默认 `cfg.Keep` | 捕获前缀，传给 `KeepUserMessages` 的跳过函数 | 改读 Kind |
| 5 | `compaction.go:276` `compact` 中 `IsAnchor(m)` | 锚点不入压缩区间 | 随 1 |
| 6 | `compaction.go:285` 统计旧摘要数 | `c.isSummary` | 随 3 |
| 7 | `compaction.go:372-373` `omitted` | `IsSummary` + `SummaryBody` | 随 2；`SummaryBody(content string)`（`:487`）只剩渲染用途 |
| 8 | `compaction.go:502` `KeepUserMessages` | `!IsSummary(m)` | 随 2 |
| 9 | `compaction.go:541-542` `renderTranscript` | `c.isSummary` | 随 3 |
| 10 | `builder/memory_recall.go:91-107` `recallIntent` | `m.Content == slot.text` 以正文相等找召回消息 | 先认 `slot.index`，位移时按正文从后往前找，找不到保留正文（见 3.1） |
| 11 | `builder/contextpolicy/offload.go:162-168` `parse` | 正文前缀 `{"context_result"` 后做 JSON 解析与字段校验 | 先认 `KindContextResult` 再解析 JSON（原决定只做结构化解析，已更正，见第 12 节） |
| 12 | `builder/long_term_memory.go:51-63` `deriveHistory` | 过滤以 `recallPrefix` 开头的 user 消息 | 只删过滤分支，见下 |
| 13 | `memory/worker.go:1022` `renderTurn` | 跳过以 `RecallPrefix` 开头的事件 | 删除；worker 读日志前做 schema 检查（决定 4b） |

共 13 处：10 处改读 Kind（1-9、11）、1 处改为位置优先加正文兜底（10）、2 处删分支（12、13）。

12 的依据：召回消息与检索证据是请求期消息，不写入会话日志与历史（`builder/loop_hooks.go:446-460`、`builder/events.go:251-267`）。这个过滤只服务于「升级前旧版本把召回块写进历史」的日志，schema 门禁让这类日志在恢复时被拒绝，分支成为死代码。`deriveHistory` 整体不能删：它还处理 `turnImages` 与 memory 为 nil 的情形，只删过滤分支，并清掉孤儿 `turnMemoryBinding.recallPrefix` 及 `long_term_memory.go:48` 的赋值。`builder/long_term_memory_test.go:154` 构造了旧格式历史，随之删除或改写。

13 不能只删分支：memory worker 直接读会话日志，不经过 builder 的 schema 门禁，升级前入队的任务仍可能读到带召回前缀的旧事件，删掉跳过会把召回文本当新记忆再抽取。决定 4b 已落地：worker 读日志前调用 `CheckSchema`，旧格式日志的任务直接记为 failed、不重试，再删除 `renderTurn` 的跳过。

另有两处不是身份判断，不动：`goagent-harness/preset/compaction.go:101-120,312` 在下游调用 `KeepUserMessages`、`IsSummary`（第 7 节）；工具附加上下文已在 v0.78.0 并入 tool 消息正文（`builder/tool_events.go:324-326`），无需 Kind。

## 3. Kind 设计

### 3.1 取值

```go
type Kind string

const (
    KindNone    Kind = ""        // 普通消息，零值
    KindAnchor  Kind = "anchor"  // 目标锚点
    KindSummary Kind = "summary" // 压缩摘要

    KindContextResult Kind = "context_result" // 离线工具结果引用（后补，见第 12 节）
)
```

初版只有会进入历史、并被压缩逻辑识别的前两种，离线引用的 `KindContextResult` 为后补。召回与检索证据是请求期消息，不加 Kind：源码核对结果是 `loop_hooks.go:~452` 的 `slot.index` 恰好指向召回消息；`events.go:~262` 的普通对话路径在 `text` 为空时不做内容匹配；只有 `durable_turn.go:~219` 的 intent 归一化走 `recallIntent` 的内容匹配。实现为 `slot.index` 优先：该位置上的消息正文等于召回正文时就是它，用户原文与召回同文时不会误删；Request 钩子增删消息使位置偏移时，按正文从后往前找（召回在本轮输入之后）；两处都找不到，说明钩子改写了召回，保留正文进入意图，恢复时报意图冲突。R1-3 若需要逐消息的来源再加取值。

### 3.2 放在哪个包

选项 A：`llm.Kind`。选项 B：新建 `core/contextseg`。

分层事实（`docs/architecture/IMPORT_LAYERING.md`）：`llm` 与 `core/session` 同在第 2 层；`core/contextseg` 按最长前缀会落到第 3 层，`llm` 不能向上依赖，字段类型无法来自它。要让 `llm.Message` 持有，`contextseg` 须在 `scripts/apicheck/main.go` 的 `layers` 里声明为第 2 层或更低。

| | A：`llm.Kind` | B：`core/contextseg` |
|---|---|---|
| 依赖方向 | `session` 与 `contextpolicy` 都已依赖 `llm`，无新边 | 需新增分层条目与规则测试 |
| 改动面 | 小 | 多一个包与一条分层规则 |
| 语义归属 | Kind 是消息属性 | 为未来段契约预留，目前无第二个用途 |

采用 A（已采纳推荐）。R1-3 真需要独立段契约时再抽，成本与现在搬一次相同。

### 3.3 Trust 字段

现在不加（已采纳推荐）：Kind 足以解决身份识别，污点来源由 R0-2 的运行级污点承担；R1-3 需要时再加，同样 `json:"-"` 存 `MessageData`。现在加会让无消费者的字段进入 schema 版本。

## 4. 产生点与 Kind

| 产生点 | 位置 | Kind |
|---|---|---|
| 压缩摘要 | `compaction.go:309` | `KindSummary` |
| 目标锚点 | `compaction.go:452-473` `AnchorMessage` | `KindAnchor` |
| 离线引用 | `builder/contextpolicy/offload.go` | `KindContextResult` |
| 其他（用户、助手、工具、系统、召回、证据） | 各处 | `KindNone` |

新增 `contextpolicy.SummaryMessage(body string) llm.Message`（设置 Kind 并拼渲染前缀），供下游替换手写的 `llm.UserMessage(contextpolicy.SummaryPrefix + ...)`。前缀常量 `SummaryPrefix`、`AnchorPrefix` 保留，仅用于渲染。

## 5. 持久化与 JSON 往返

`json:"-"` 的代价是：凡是把 `[]llm.Message` 经 JSON 往返的地方都会丢 Kind。全仓核对（对 `[]llm.Message` 带 json 标签字段的 grep 与各 Marshal 点）：

| 往返点 | 位置 | Kind 是否经过 | 处置 |
|---|---|---|---|
| `MessageData` | `core/session/event.go:73-76` | 是（会话日志） | 加同级 `Kind` 字段 |
| `RewriteData{Messages []MessageData}` | `event.go:98-100` | 经 `MessageData` | 随上 |
| `preStepOutcome{Messages []llm.Message}` | `builder/loop_hooks.go:331-335` | 是 | 见 5.1 |
| `savedTurn` 内嵌 `llm.StreamChunk` | `builder/model_call.go:72-80` | 助手输出，无 Kind | 无需处理 |
| 模型请求 intent / 哈希 | `model_call.go:470-478`、`durable_turn.go:218-228` | 需要看不到 Kind | 保持 `json:"-"` |
| 检索证据 | `retrieval.go:155-188` | 每次由快照重建，不带 Kind | 无需处理 |

### 5.1 durable 下 Kind 丢失（B1）

事实：`runPreStep`（`loop_hooks.go:339-366`）在有 journal 时经 `journaledIntent`（`:242-266`）记录 `loop/pre/%d`，该函数无条件 `json.Marshal`→`json.Unmarshal` 返回副本，首跑也是。压缩与 offload 都以 PreStep 钩子实现（`spec.go:92-146`）。推断：不处理的话，摘要与锚点经 journal 退化为普通 user 消息，durable 运行里的 Kind 全部丢失，T4 修复在 durable 下失效。

方案：`preStepOutcome` 加并行字段 `Kinds []llm.Kind`（标签 `json:"kinds,omitempty"`），与 `Messages` 按下标对齐。compute 返回前填充，`runPreStep` 在 `journaledIntent` 返回后统一把 `Kinds` 回写到 `Messages`（有无 journal 都执行，保持两条路径一致）。旧记录没有 `kinds` 字段时 Kind 缺省为空；这类记录属于升级前的日志，会话层的 schema 门禁已拒绝，不再另做兼容。

测试：durable 运行中压缩结果经 replay 后 Kind 不变（第 9 节）。该修复放进 U1。

### 5.2 同步改动

1. `core/session/recorder.go:174-180` `Sync` 的 `data(m)` 复制 `m.Kind`。
2. `core/session/event.go:167,174` `applyDerivedEvent` 两个分支，以及 `Archived`（`event.go:~229`，`Entry{Message: d.Message}` 当前不带 Kind），都把 `MessageData` 转 `Entry`。抽一个共享转换函数，三处共用，避免再漏。
3. `core/session/recorder.go` 的 `sameMessage` 在开头比较 Kind，再进入 `sameMessageFields`。`sameMessageFields` 不通过时会回退到 JSON 编码比较，而 `json:"-"` 的 Kind 在编码里不可见，所以 Kind 必须在回退之前单独比，否则仅 Kind 变化不触发重写。
4. `MessageData.Tool` 的标签是 `omitzero`（`event.go:75`），`Kind` 同样用 `json:"kind,omitzero"`。
5. `memory/memeval/system.go:311` 也调 `rec.Sync`，它的消息来自 `Derive`，Kind 已由 2 带回，无需改。

`Archived` 的判重经 JSON 序列化，Kind 不可见；决定不改判重，加一个最简单的测试固定行为。

## 6. schema 版本

### 6.1 事件设计

- 事件类型：`session/schema`，数据 `{"version": N}`，当前 `N = 1`。`HistoryVisible`（`management/history.go:13-20`）与 contrib pgstore 的 SQL 过滤同步排除该类型（决定 1b）。
- 常量归属：`constants/session.go` 新增 `SessionEventSchema`，调用方直接用它。实现没有 `core/session.TypeSchema`，也就没有向 `scripts/apicheck/constants_ownership.go` 登记：该表是禁止包重新声明事件常量的黑名单，不是白名单。
- 版本常量不导出，作为 `core/session` 内部值；`ErrSessionSchema`、`CheckSchema` 与 `NewSchemaEvent`（返回当前版本的 schema 事件，供写入首个 `turn/start` 的代码放进同一次 `Append`）导出。
- `Validate`（`core/session/validate.go`）：`surfaceRequired` 是 map，未登记的类型天然不能带 Surface，因此只需在 `eventRules` 加规则，要求数据能解析出正整数版本。

### 6.2 为什么不设位置约束（B2）

原稿假设 schema 事件是会话首事件，核对后不成立：

- `management/session.go:376-390` `applySession` 在 builder 之前写 `management/session` 为 seq 1，并校验 `events[0]`。
- durable 保存与管理层把 `boundary/snapshot` 写入同一日志（`core/session/durable.go:56,116`）。
- `Recorder.Events()`（`recorder.go:47-80` `absorb`）已过滤 snapshot，所以 builder 看到的事件序列与 Store 里的不同。

因此规则改为不看位置：

- `CheckSchema(events)` 扫描 `OpenRecorder` 返回的原始事件（不用 `Active`/`Derive`，Rewind 区间屏蔽不了它）。
- 存在 schema 事件：版本必须等于当前，否则 `ErrSessionSchema`（过低、过高都报）。
- 无 schema 事件且无 `turn/start`：新会话（日志可能只有 `management/session` 或 snapshot），允许开轮。
- 无 schema 事件但有 `turn/start`：旧格式日志，`ErrSessionSchema`。

写入：新会话开轮时，schema 事件与 `turn/start`（`builder/session_log.go:257-269`）放在同一次 `Append`，schema 在前，不会出现「有 schema 无轮次」或相反的半状态。并发首写由 `Recorder.Append` 的冲突循环处理（`recorder.go:102-125` 只容忍 snapshot，其他写入者的事件返回 `ErrSessionConflict`），沿用现有行为，不新增处理。

### 6.3 校验位置

`CheckSchema` 紧跟 `session.OpenRecorder`（`session_log.go:152`、`:156`），在 `openSessionTurn`（`:147-278`）的三条路径之前：`completedSessionTurn` 提前返回（`:165-189`）、恢复未完成 turn（`:191` 起）、其余新开轮。放得更晚，已完成轮次的重放路径会绕过校验。

### 6.4 各 Store 与 Fork

| Store | 影响 |
|---|---|
| `MemoryStore`、`FileStore`（`core/session/store.go`、`file.go`） | 无代码改动；schema 是普通事件。`FileStore` 的 `fileVersion`（`file.go:29`）与之无关 |
| `DurableStore`（`core/session/durable.go`） | 无代码改动 |
| `core/durable/leasestore` | 复核结论：`forkRange` 前缀复制，同下 |
| contrib | `../goagent-contrib` 下 `durable/gormstore/backend.go`、`durable/pgstore/backend.go` 含 `ForkSession`，`management/pgstore/store.go:238` 有 SQL 事件过滤，对 schema 事件的行为**未验证**，待 U6 核对并同步排除；本仓库只管接口 |

`Fork`：MemoryStore、FileStore 与 leasestore 都用 `forkRange` 做前缀复制；management 的 `ForkSeq` 取 `turn/end`，该点之前必然含 schema 事件；过小的 `upTo` 产生的无 schema 日志由下次 `CheckSchema` 报错兜底。决定不改任何 Store。

### 6.5 续写与副作用

- 有 schema 且版本匹配：照常续写。
- 无 schema 的已有轮次日志：`ErrSessionSchema`，不就地补写（补写即推断旧格式，违背已定决策）。调用方换会话 ID 或清掉旧日志，CHANGELOG 写明。
- 直接写 `turn/start` 的代码会被后续 builder 打开时拒绝：`management/offline_service_test.go:158,333`、`management/revision_test.go:58`、`memory/memeval/system.go:290-297`、`management/adapters/native_reconcile.go:33` 与 `testing/replay/replay.go:118` 读取事件。测试夹具已补 schema 事件。读取这些事件的 `management/adapters/native_reconcile.go` 与 `testing/replay/replay.go` 按事件类型 switch，只处理 `turn/start`、`turn/end`、`boundary/snapshot` 等已知类型，遇到 schema 事件直接忽略，已核实。非测试代码里直接写 `turn/start` 的只有 `builder/session_log.go` 与 `memory/memeval/system.go`，后者已在同一次 `Append` 带上 schema 事件。contrib 的写入路径仍待 U6。

## 7. 公共 API 变更

| 符号 | 变更 | 理由 |
|---|---|---|
| `llm.Message.Kind`、`llm.Kind` 及常量 | 新增 | 身份载体 |
| `session.MessageData.Kind` | 新增 | 持久化 |
| `session.ErrSessionSchema`、`CheckSchema`、`NewSchemaEvent`、`constants.SessionEventSchema` | 新增 | 版本门禁 |
| `contextpolicy.IsAnchor(m)`、`IsSummary(m)` | 签名不变，内部读 Kind | 调用方不动 |
| `contextpolicy.SummaryBody(content string)` | 签名不变；按固定前缀去前缀与附注 | 仅渲染 |
| `CompactionPrompts.SummaryPrefix` | 删除（决定 2a），前缀固定为常量；`Prompts` 参与 `Compaction` 指纹，该字段带 `omitempty`，只有设置过非空 `summary_prefix` 的配置指纹会变 | 前缀不再参与识别 |
| `contextpolicy.SummaryMessage` | 新增 | 下游构造摘要需设 Kind |
| `KeepUserMessages(span, limit, est, skip)` | 签名不变 | 内部改读 Kind |

下游使用点（grep 结果；contrib 与 examples 的引用未逐个打开确认）：

- `../goagent-harness/preset/compaction.go:101,109,113,120,312`：`KeepUserMessages`、`IsSummary` 调用，签名不变；`:120` 用内容比对对回原位，不涉及 Kind。
- harness 测试里手写 `llm.UserMessage(contextpolicy.SummaryPrefix + ...)` 的用例，需改用 `SummaryMessage`：`preset/compaction_test.go:83,91,147,215,249,271,272,282,289,301,309,371`、`compaction_stream_test.go:41`、`compaction_loop_test.go:40,65`、`taskspace_test.go:270`、`c_test.go:279,324`（`:309` 手写 `AnchorPrefix`）。
- `../goagent-harness/planning/agent_test.go:122`、`preset/README.md:296`、`CHANGELOG.md:13`：引用前缀文本。
- `../goagent-examples/products/knowledge-assistant/internal/chat/script.go:72`：对请求消息做 `RecallPrefix` 前缀判断。召回消息不加 Kind，这里保持前缀判断，不是 Kind 的消费者。
- `../goagent-examples/orchestration/customer-service/model.go:64`、`memory/extraction.go:40,43,65,402`、`memory/budget.go:81` 及对应测试：同属 `RecallPrefix` 使用，未逐个确认是识别还是渲染（**未验证**）。
- `../goagent-contrib`：未发现对这些符号的引用。

仓库内已更新的文档：`docs/guides/CONTEXT_POLICY*.md`、`builder/contextpolicy/README*.md`、`core/session/README*.md`、`docs/guides/BUILDER_API_REFERENCE*.md`、`memory/README.md`、`docs/design/MEMORY_GOVERNANCE.md`、`MEMORY_DESIGN.md`、`MEMORY_G1_STORAGE.md`。`CONTEXT_TRUST_R0_2.md`、`COMPACTION_MERGE.md`、`V1_API_CONTRACTION_PLAN.md` 经核对描述仍成立，未改。

破坏性变更记入 `CHANGELOG.md`，PR 打 breaking-change 标签。

## 8. R2-5 的顺序

R2-5 删除无调用方的导出 API，包括 `core/state` 计划平面。该状态在会话日志里：`turn/end` 的 `State` 字段（`core/session/event.go:64-66`）保存 `UnifiedState` 编码，其中含计划工作区（`core/state/planes.go:864-866`）。所以 R2-5 改变的是会话事件里的序列化格式，同一份日志格式变两次就要升两次版本。窗口问题是否成立取决于 `UnifiedState` 解码对缺失或多余计划字段是否严格。已核实：解码为默认宽松模式，旧版本的 `workspace` 与 `goal.required_writes` 被静默丢弃（`core/state/planes_test.go` 的 `TestUnifiedStateUnmarshalIgnoresLegacyWorkspace`），不会因此解码失败；按格式变更看，仍以同一次发版为准。

| | 方案 X：R2-5 先合并，与 R1-1 同一发布版本 | 方案 Y：同批同 PR |
|---|---|---|
| 版本号 | R1-1 一次引入 | 一次 |
| 评审 | 两个 PR 各自小，易审 | 单 PR 大，删除与新增混在一起 |
| 回滚 | 可单独回滚 | 整体回滚 |
| 风险 | 只含 R2-5 的版本若发布，状态格式已变而无版本可判别 | 无该窗口 |

采用 X（决定 3a）。推 master 即触发 auto-tag，「先合 master 但不发版」做不到，因此用堆叠 PR 落地：R2-5 的 PR 以 `feat/r1-1-message-kind` 为 base 单独评审、合入；R1-1 再以一个 PR 合入 master，一次发版。代价是 R2-5 不能脱离 R1-1 单独回滚。

## 9. 测试计划

全部表驱动（`[]struct{...}` + `t.Run`），测行为不测实现。

| 测试 | 位置 | 用例 |
|---|---|---|
| T4 | `builder/contextpolicy/compaction_test.go`（补丁已有） | 用户文本带 `AnchorPrefix` 不被钉住；带 `SummaryPrefix` 仍当原话保留 |
| 识别表 | 同上 | `{Kind: anchor/summary/none} x {前缀有/无}`：`IsAnchor`、`IsSummary` 只认 Kind |
| 摘要构造 | 同上 | `SummaryMessage` 经 `compact` 往返仍被认作摘要 |
| 会话往返 | `core/session` | 写入带 Kind 的消息，`Recorder` 重开后 `Derive` 与 `Archived` 的 Kind 都不变；`RewriteData` 内的消息同理 |
| 仅 Kind 变化 | `core/session` | 同内容仅 Kind 不同，`Sync` 触发重写；变异删掉 `sameMessage` 的 Kind 比较后用例失败 |
| durable 往返 | `builder` | durable 运行中压缩结果 replay 后摘要与锚点 Kind 不变；变异删掉 `Kinds` 回写后失败 |
| schema 恢复 | `core/session`、`builder` | 表：无 schema 且有 `turn/start` → `ErrSessionSchema`；无 schema 无 `turn/start`（仅 `management/session`/snapshot）→ 新会话通过；版本过低、过高 → 报错；schema 被 Rewind 到 0 之后 → 通过（扫原始事件）；已完成轮次重放路径同样被校验。Memory 与 File 两种 Store 都跑 |
| 同批写入 | `builder` | 新会话 schema 与 `turn/start` 在同一 `Append`，且 schema 在前；并发首写其一得 `ErrSessionConflict` |
| Validate | `core/session` | schema 版本非正整数被拒 |
| provider 与哈希不变 | `llm`、`builder` | 同一组消息设置与不设置 Kind：provider 请求体字节相同，intent 哈希相同 |
| Archived 判重 | `core/session` | 最简单用例：固定仅 Kind 不同的两条消息的现有判重行为 |
| 全仓 | | `verify_imports.sh` 0 findings；`check_api_compat.sh` 用 `ALLOW_BREAKING=1` |

验证命令按 CLAUDE.md：`verify_imports.sh`、`go vet ./...`、`go test -race ./...`（开发机需 `taskset -c 2,3,6-27`）、`make fmt`、`check_api_compat.sh`。

## 10. 实现单元

每个单元独立可审、可提交，编译与测试通过。

| 单元 | 范围 | 验证 |
|---|---|---|
| U0 | 前置：R2-5，不属本文 | R2-5 自己的验收 |
| U1 | `llm.Kind`、`session.MessageData.Kind`；`Sync`、共享 `MessageData→Entry` 转换（`applyDerivedEvent` 两分支与 `Archived`）、`sameMessage`；`preStepOutcome.Kinds` 与回写 | 会话往返、仅 Kind 变化、durable 往返、provider/哈希不变、Archived |
| U2 | `contextpolicy` 切到 Kind：`IsAnchor`、`IsSummary`、`c.isSummary`、`Keep`、`KeepUserMessages`、`renderTranscript`；`SummaryMessage`；`AnchorMessage` 设 Kind；删除 `CompactionPrompts.SummaryPrefix` | T4、识别表、摘要构造 |
| U3 | `recallIntent` 改为 `slot.index` 优先、正文兜底；`deriveHistory` 删过滤分支与孤儿字段；删旧格式测试 | `plain_recall_test.go`、`long_term_memory_test.go`、`durable_turn` intent 相关测试 |
| U4 | schema：事件类型与常量、`ErrSessionSchema`、`CheckSchema`、`Validate` 规则、`openSessionTurn` 校验与同批写入；测试夹具补 schema 事件；memory worker 读日志时做 schema 检查、删除 `renderTurn` 旧召回跳过 | schema 恢复、同批写入、Validate；Memory 与 File 各跑 |
| U5 | 文档与 CHANGELOG | `make check` |
| U6 | 下游升级（另仓，发版后）：harness 测试与 README、examples | 各仓测试，用临时 `go.work` 对比 |

依赖：U2、U3 之间不依赖 U1 以外的单元；U4 与 U1-U3 互相独立，可并行评审，但必须与 U1-U3 同一发布版本，保证 schema 版本只升一次。U3 范围小，可并入 U2。

## 11. 流程图

```mermaid
flowchart TD
    A[创建消息] --> B{产生点}
    B -->|压缩摘要| K1[Kind=summary]
    B -->|目标锚点| K2[Kind=anchor]
    B -->|其他消息| K0[Kind 为空]
    K1 --> J{durable 有 journal?}
    K2 --> J
    J -->|是| W[preStepOutcome Messages 加 Kinds 并行字段 往返后回写]
    J -->|否| S
    W --> S[Recorder.Sync]
    K0 --> S
    S --> M[MessageData.Kind 同级字段写入日志]
    M --> O[OpenRecorder 重新打开]
    O --> V{CheckSchema 扫原始事件}
    V -->|有 schema 但版本不符 / 无 schema 有 turn/start| E[ErrSessionSchema]
    V -->|版本正确 / 全新会话| D[applyDerivedEvent 与 Archived 还原 Message.Kind]
    D --> C[压缩与装配按 Kind 判断]
    C --> X[IsAnchor 钉住 / IsSummary 排除出原话]
    A --> R[召回与证据 只进请求 不落日志]
    R --> P[provider 序列化 json:- 不含 Kind]
```

## 12. 已采纳的推荐与待决问题

### 已采纳的推荐（复审同意，owner 无异议则按此实现）

- Kind 放 `llm`，不新建 `core/contextseg`（3.2）。
- 现在不加 Trust 字段（3.3）。
- 离线引用用 `llm.KindContextResult` 标识，`parse` 先认 Kind 再解析 JSON（`builder-contextpolicy-03`，提交 `fc202824`）。原决定是不加 Kind、只靠内容识别，理由是用户无法伪造 tool 角色；但工具正文可以来自外部，能伪造引用，因此改掉。
- 召回与证据不加 Kind，`recallIntent` 先认 `slot.index`，位移时按正文兜底（3.1）。
- `Fork` 不改任何 Store；`Archived` 判重不改，只加测试。

### owner 决定（2026-12-18）

1. **1b**：schema 事件类型名 `session/schema`；`HistoryVisible` 与 contrib pgstore 的 SQL 过滤同步排除，pgstore 改动随下游升级（U6）落地。
2. **2a**：删除 `CompactionPrompts.SummaryPrefix`，摘要前缀固定为常量；只有设置过 `summary_prefix` 的配置 `Compaction` 指纹会变，写入 CHANGELOG。
3. **3a**：R2-5 先于 R1-1 单独评审合入，以堆叠 PR 实现，与 R1-1 同一次发版（见第 8 节）。
4. **4b**：memory worker 读会话日志时同样调用 `CheckSchema`，旧格式日志的任务返回错误、不抽取；删除 `renderTurn`（`memory/worker.go:1022`）的旧召回跳过。旧日志的任务直接记为 failed、不重试（`finishJob` 遇到 `ErrSessionSchema` 直接置 failed），处理写入 CHANGELOG 迁移说明。

## 13. 已知限制

durable 恢复前召回记录被遗忘，且 Request 钩子在召回之前插入了消息时，恢复出的占位消息按钩子之前的 `slot.index` 放置，与首跑中占位消息的位置差一，意图不一致，恢复报意图冲突。这个行为在 master 上已存在，不是本次引入；不会产生错误数据，只拒绝恢复。
