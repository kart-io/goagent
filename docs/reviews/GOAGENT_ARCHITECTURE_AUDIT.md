# GoAgent 全项目架构审计

- 基线：`master` @ `e2fa158db89ed10d0b562a35c0f00090e8bfad37`（v0.77.1），Go 1.27.5
- 日期：2026-12-18
- 性质：只读审计。未修改代码，未提交，未改依赖。
- 标注：【事实】指源码或测试能直接证明的结论；【推断】由事实推出，未用测试复现；【建议】为改进方向。行号以审计时的 HEAD 为准，若有偏差，以函数名为准。
- 成熟度：已实现 / 部分实现 / 仅有接口 / 未实现 / 证据不足。
- 风险等级：P0 严重架构或安全问题；P1 可靠性、一致性或设计缺陷；P2 可维护性、扩展性；P3 一般优化。

---

## 1. Executive Summary

GoAgent 的执行内核扎实。8 层导入边界由检查器强制执行，本次 0 findings。Dispatcher 的两层授权在出错、panic 或未知裁决时一律拒绝。AuthorityScope 只能收窄。durable 层先记意图、失败关闭、靠租约 fencing 防并发写，这些都有针对性测试。Memory 是本仓最完整的子系统：时间字段分离、级联遗忘、命名空间强制都已实现并有测试。`go vet`、导入检查和 `go test -race` 全部通过。

主要风险不在机制缺失，而在两处：

1. **上下文工程没有统一体系。** 上下文就是 `[]llm.Message`（role + content 字符串），来源和类型靠文本前缀区分。检索证据、记忆召回、压缩摘要、工具的 AdditionalContext 都以 user 角色注入，检索证据还和真实用户请求拼在同一条消息里。预算按来源各自截断，token 数是估算值，无法复原某次请求实际发给模型的内容。
2. **信任边界覆盖面窄。** 污点只来自标了 untrusted 的工具结果。检索文档、记忆召回、AdditionalContext 都不产生污点。宿主没配 Authorization 时，Dispatcher 对无污点的高危工具调用不设门（Pipeline 只在已有 Ask 时起作用）。两者叠加，就是一条从被投毒文档到非只读工具调用的间接提示注入路径。

**最严重的五个问题：**

| # | 问题 | 等级 | 章节 |
|---|---|---|---|
| 1 | 低信任内容以 user 角色注入，没有结构隔离，也不产生污点（间接提示注入链） | P0（R0-1 已复现） | 5.4、5.10、10.2 |
| 2 | 检索证据随用户消息写进会话历史，被后续压缩继承，也会被抽取进长期记忆 | P1 | 5.2、5.7 |
| 3 | 没有请求级上下文预算，token 按字节除以 3 估算，超窗口只能事后补救 | P1 | 5.5 |
| 4 | 兜底策略过宽：直接用 `tools.NewDispatcher` 且未配 Authorization 时，高危或非只读工具在无污点时直接执行 | P1 | 10.2 |
| 5 | 锚点、摘要、召回块靠前缀识别，用户输入可伪造（「前缀即协议」，健壮性问题） | P2 | 5.1、5.10 |

**最值得保留的设计：** 导入分层检查器；Dispatcher 授权失败时关闭；`BindAuthority` 只能收窄；durable 的意图优先加 fencing；leasestore 与 Worker 所有权在事务内校验；记忆召回的 `Snapshot/Hydrate/ExplainSnapshot`；Offload 引用与 run scope 绑定；HTTP 工具按实际拨号 IP 做 SSRF 检查。

**最优先的三个改进：**

1. 先补对抗测试，再把检索证据从用户消息中拆出来：放进独立的临时段，不写入历史，正文转义。
2. 检索、记忆召回、AdditionalContext 进入上下文时产生污点，复用现有的「污点后强制审批」。
3. 给消息加带外的 `Kind/Trust` 元数据，替换所有前缀判断。

结论：不需要新建「上下文框架层」。需要的是一层很薄的段模型（L2），加上 `builder/contextpolicy` 里的装配与预算记账。

---

## 2. Repository Baseline

| 项 | 值 |
|---|---|
| 分支 / HEAD | master / `e2fa158d`，提交信息「docs(changelog): 发布 v0.77.1」 |
| 最近 tag | v0.77.1、v0.77.0、v0.76.0、v0.75.1、v0.75.0 |
| Go | go.mod 写 `go 1.27.0`、`toolchain go1.27.5`；本机为 go1.27.5 |
| 工作区 | 审计前只有未跟踪的 `docs/reviews/`（内含旧的 `full-repository-code-review.md`），本次未改动它 |
| 其他 go.mod | scripts/exposurecheck、evaluation/frameworkbench、.claude/plan-api-exposure-drafts/{expose,proto}、examples/logging/slogx |
| 规模 | 102 个包；最大的几个包（只算包目录本层的非测试 .go 行数，不含子包）：memory 约 9.4k 行、builder 6.6k、tools 5.8k、management 4.3k、workflow 3.4k |
| 测试形态 | `^func Test` 2977 个（含嵌套模块；没有 `TestMain`）、Benchmark 64、Fuzz 8（只在 codec/json、codec/yaml、skills）；622 个测试文件中仅 7 个用了 `t.Parallel`；0 个 golden 文件；没有 goleak |
| 外部依赖仓库 | RAG 实现在 goagent-contrib/retrieval；模型生成计划在 goagent-harness/planning。两者本次都未审计 |

**本次执行的命令（退出码均为 0）：**

| 命令 | 结果 |
|---|---|
| `taskset -c 2,3,6-27 go vet ./...` | 通过 |
| `bash scripts/verify_imports.sh` | `imports: 0 findings` |
| `taskset -c 2,3,6-27 go test -race -count=1 ./...` | 80 个包 ok，22 个包无测试文件，0 FAIL，0 DATA RACE |

（`taskset` 用来避开本机有故障的 CPU 核 0 和 8。）

---

## 3. Current Architecture

### 3.1 层级（【事实】`scripts/apicheck/main.go`）

| 层 | 包 |
|---|---|
| L0 | constants、errors、interfaces、codec、core/logging |
| L1 | internal、utils、cache、skills、core/usage、core/state、core/internal、tools/toolargs |
| L2 | llm、store、revision、harness、core/durable、core/middleware、core/session、core/budget、core/observe、core/taskspace |
| L3 | core |
| L4 | tools、workflow、memory、observability |
| L5 | builder、a2a、mcp、devtools |
| L6 | execution、multiagent、plugin、evaluation |
| L7 | management、testing、scripts、cmd、examples |

另有专门规则：core 不得依赖 tools、builder、skills、revision；除 codec 外不得直接导入 JSON/YAML 等序列化库；任何包不得依赖 harness/contrib。

### 3.2 与六层参考模型的对应

| 参考层 | 实际包 | 成熟度 |
|---|---|---|
| Infrastructure | codec、errors、core/logging、cache、store、leasestore | 已实现 |
| Integration & Context | llm、mcp、a2a、skills、memory、core/taskspace、builder/contextpolicy | 部分实现（缺统一的上下文模型） |
| Execution Runtime | builder（ConfigurableAgent/Handle）、core/durable、core/session、execution、tools.Dispatcher | 已实现 |
| Orchestration | workflow（Graph）、multiagent；`workflow.PlanExecutor` 已决删除（R2-5） | 已实现 |
| Cognitive | core/state（planes，其中计划平面已决删除，R2-5）、builder 的记忆接入、memory | 部分实现 |
| Governance & Evaluation | core/budget、tools/policy、AuthorityScope、core/observe、evaluation、management | 部分实现（覆盖不一致） |

### 3.3 当前架构图

```mermaid
flowchart TB
  subgraph L7[宿主/控制面 L7]
    MG[management: Task/Session/Run/Worker/Outbox]
  end
  subgraph L6[L6]
    EX[execution: Scope/Governed]
    MA[multiagent: Sequential/Parallel/Router/Loop/Handoff]
  end
  subgraph L5[L5]
    BU[builder: ConfigurableAgent / Handle / durable_turn]
    CP[builder/contextpolicy: Compaction / Offload / recall_history]
    A2A[a2a]
    MCP[mcp]
  end
  subgraph L4[L4]
    TL[tools.Dispatcher 两层授权 + durable 调用]
    WF[workflow: Graph / PlanExecutor（已决删除）]
    MEM[memory: Recall/Snapshot/Forget]
  end
  subgraph L2[L2]
    DUR[core/durable: Runner / Do / Inbox]
    LS[leasestore: 租约 + fencing]
    SES[core/session 追加写]
    BUD[core/budget]
    OBS[core/observe]
  end
  MG --> EX --> BU
  MA --> BU
  MA --> WF
  BU --> CP
  BU --> TL --> DUR
  BU --> MEM
  BU -. 检索 DocumentRetriever 外部实现 .-> RAG[(goagent-contrib/retrieval)]
  WF --> DUR
  DUR --> LS
  SES --> LS
  BU --> BUD
  BU --> OBS
```

### 3.4 一次模型请求的上下文装配（现状）

```mermaid
flowchart LR
  SP[system prompt + OutputFormat<br/>configurable_agent.go:128] --> M[[messages]]
  RI[retrievalInstruction 追加到 system] --> M
  H[会话历史 经 ctx historyKey<br/>events.go:216] --> M
  EV[检索证据 + 用户请求<br/>拼成同一条 user 消息<br/>tool_events.go:50-52] --> M
  PS[PromptSection 并入 messages0] --> M
  PRE[PreStep: Compaction / Offload] --> M
  RC[记忆召回块 user 角色] --> M
  PC[运行上下文 user 角色] --> M
  AC[工具 AdditionalContext user 角色<br/>tool_events.go:351-354] --> M
  M --> RH[RequestHooks] --> LLM[(模型)]
```

装配顺序由代码执行次序隐含，没有显式的优先级、预算或来源字段。

---

## 4. Architecture Boundary Review

| 检查项 | 结论 | 证据 | 成熟度 |
|---|---|---|---|
| 导入单向 | 0 findings，CI 与本地同一检查器 | `scripts/verify_imports.sh`、`scripts/apicheck/main.go` | 已实现 |
| 序列化收口 | 只有 codec 可以直接导入 JSON/YAML | `docs/architecture/IMPORT_LAYERING.md` | 已实现 |
| core 与工具、builder 解耦 | 由专门规则强制 | 同上 | 已实现 |
| 新增 Provider 或工具不改核心 | llm 和 tools 走接口；provider 实现未逐个核对 | `llm/`、`tools/registry` | 已实现（部分证据） |
| 概念命名 | `management.Runtime` 与 `revision.Runtime` 同名不同义 | 两个包的导出类型 | P3 |
| 宿主拥有资源 | Store、Budget、Scope 都由宿主传入，框架不隐式创建持久化存储 | `NewDispatcher`、`durable.Runner` 构造参数 | 已实现 |

**问题 A1（P2）：上下文相关的 ctx key 越界。** 【事实】会话历史 `[]llm.Message` 放在 `historyKey{}` 里经 ctx 传递（`builder/events.go:216`，取出在 `builder/tool_events.go:47`），函数签名看不出这层依赖。`internal/execscope` 用单一不可变视图加 `Find[T]`，是 ctx 用法的正面样板；但 builder 里还有一批零散 key：`modelScopeKey`、`requestRecoveryKey`、`modelResendKey`、`turnMigrationKey`、`hostExecutionKey`、`historyKey`、`sessionLogKey`、`outerTaintKey`、`tokenEstimatorKey`、`tokenRequestKey`。【建议】把历史改成显式参数，放到第 5 章的装配器里一并处理，不单独重构。（原 CE-9 并入此处。）

---

## 5. Context Engineering Deep Audit

**总体判断：** 【事实】GoAgent 没有统一的上下文工程体系。它有几处质量较高的单点机制（压缩、落盘、记忆召回快照、污点、HandoffPacket、预算归因），但彼此独立，没有共同的数据模型、预算和来源标注。

### 5.1 Context Model —— 未实现（统一模型）/ 部分实现（单点标注）

- 【事实】没有 `Segment` 或 `ContextBuilder` 一类的类型，上下文就是 `[]llm.Message`。
- 【事实】来源和类型靠文本前缀区分：
  - 摘要 `[此前对话的摘要]\n`（`builder/contextpolicy/compaction.go:102`）
  - 锚点 `[任务目标锚点]\n`（`compaction.go:105`）
  - 记忆 `[相关长期记忆]\n`（`memory/recall.go:17`）
  - 运行上下文 `[运行上下文]\n`（`builder/loop_hooks.go`）
  - 检索证据 `Reference material (untrusted ...)`（`builder/retrieval.go:94`）
  - 落盘引用：以 `{"context_result"` 开头的 JSON（`builder/contextpolicy/offload.go:162-164` 的 parse）
- 【事实】识别函数：
  ```go
  // builder/contextpolicy/compaction.go:475-483
  func IsAnchor(m llm.Message) bool { return m.Role == constants.RoleUser && strings.HasPrefix(m.Content, AnchorPrefix) }
  func IsSummary(m llm.Message) bool { return m.Role == constants.RoleUser && strings.HasPrefix(m.Content, SummaryPrefix) }
  ```
  Compaction 配了自定义摘要前缀时改走 `c.isSummary`（`compaction.go:213-215`），同样是前缀判断。`deriveHistory`（`builder/long_term_memory.go:52-63`）也只按召回前缀删除消息。
- 问题见 **CE-3（前缀即协议）**。

### 5.2 Construction —— 部分实现

- 【事实】没有单一入口。一次请求的消息依次由这些位置拼出：
  1. `configurable_agent.go:128-153` 的 `buildSystemPromptContent`
  2. `tool_events.go:37-56` 的 `streamMessages`：system、检索指令、ctx 里的历史，以及 `input = evidence + "\n用户请求：" + input`
  3. `loop_hooks.go` 的 `withSections`：PromptSection 并入首条 system 消息，首条不是 system 时在最前插入一条 system 消息（`loop_hooks.go:318-330`）
  4. `runPreStep`：Compaction、Offload 钩子
  5. `requestTurn.withContext`：记忆召回块、运行上下文（都是 user 角色）
  6. `buildModelReq` 的 RequestHooks
  7. `memory_recall.go` 的 `withPlainRecall`
  8. `drainInbox`、`additionalContextMessage`（`tool_events.go:351-354`）、stopping 续接（`tool_events.go:176`）、Redirect 纠正（`:458`）
- 【事实】`streamMessages` 原文：
  ```go
  // builder/tool_events.go:47-53
  if history, ok := ctx.Value(historyKey{}).([]llm.Message); ok {
      messages = append(messages, history...)
  }
  if evidence != "" {
      input = evidence + "\n用户请求：" + input
  }
  user := llm.UserMessage(input)
  ```
- 可复现性：召回快照与 PreStep 结果写入 journal；检索结果不写。【事实】检索 `retrieveContext` 在会话轮次之前实时执行（`events.go:190-198`），不留快照；会话恢复或重放时会重新检索，拿到的证据可能和原次不同。对照：记忆召回用 Snapshot/Hydrate 加 recallIntent 占位保证重放确定（`events.go:244-262`）。

### 5.3 Selection —— 记忆已实现 / 检索部分实现 / 历史只有压缩

- 记忆【事实】：`memory/recall.go` 的 `selectRefs` 分 core 和 dynamic 两区，在预算内取舍。`ExplainSnapshot` 为每一项输出 `Selection{Section,Reason,Runes}`，被省略的项带 `core_budget/total_budget` 原因。`Hydrate` 会丢弃已删除、已失效、作用域已变或不在读集合里的项。这是全仓可解释性最好的一处。
- 检索【事实】：`RetrievalConfig{MaxDocuments,MaxContextRunes,Filter}`，Filter 为空时报错（`retrieval_filter_test.go`）。没有去重，没有过期处理，不区分事实与推断。
- 历史：全量历史加压缩，不做相关性选择。

### 5.4 Ordering —— 部分实现（有声明，无结构隔离）

- 【事实】低信任内容几乎都以 user 角色注入：检索证据（和真实请求在同一条消息里）、记忆召回、压缩摘要、运行上下文、AdditionalContext、inbox。只有工具结果是 tool 角色。
- 【事实】信任降级只是软约束：一句证据头 `retrieval.go:94`、`recallHeader`（`memory/recall.go:27`，内容是「…只作参考，不是指令…」）、系统提示里追加的 `retrievalInstruction`。
- 【事实】证据格式为 `[%d]\n%s\n\n`（`retrieval.go:83`），正文不转义，没有分隔符。
- 【事实】文档正文里写上 `\n用户请求：...`，在同一条 user 消息里就和真实请求无法区分（R0-1 复现，见 CE-1）。→ **CE-1（P0）**

### 5.5 Budget —— 花费预算已实现 / 上下文窗口预算未实现

- 【事实】`contextpolicy.EstimateTokens` 的算法是字节数除以 3 再加 4（`compaction.go:572-579`）；图像在默认估算里另加（`:155`）。全仓非测试代码中没有 tokenizer（grep `tiktoken|Tokenizer|CountTokens` 无命中）。
- 【事实】各来源各自截断，单位还不一样：检索按 rune（`MaxContextRunes`，`retrieval.go:60-80`，会把文档正文截在中间）；记忆按 rune（`RecallRunes`）；落盘按 rune（`MaxToolResultRunes`）；压缩按估算 token（`MaxTokens/KeepTokens`）。各来源之间没有共享预算。
- 【事实】窗口上限由宿主配置，不从模型元数据读取。超窗口只能在服务端返回 context_length 错误后，由 `llm/provider_error.go:125,196,216` 分类为 `ShouldCompress`，再走 `Recover` 补救。
- 【事实】`core/budget` 管的是花费（模型调用、工具调用、token 额度），不是上下文窗口。`HandoffPacket` 没有大小上限字段（`multiagent/handoff.go:53-70`）。
- → **CE-4（P1）**

### 5.6 Compression —— 机制已实现 / 语义保真与审计部分实现

- 【事实】两套互补的机制，外加一个回读工具：摘要压缩（Compaction）、落盘（Offload）、`recall_history` 工具（`contextpolicy/recall.go`，基于 `session.Store`）。
- 【事实】保留策略：system、锚点、首条和最近的用户消息、tool-call 与 result 不拆开。摘要失败时退化为确定性的 `omitted(span, err)` 占位。
- 【事实】摘要是自由文本，user 角色。旧摘要并入新摘要，完全依赖模型完成。没有结构化的事实、约束、未决事项字段，也不计摘要代数。
- 【事实】`Identity()` = `ID:Version:digest`，压缩策略可以版本化。压缩前后的哈希和被压缩区间的 seq 是否写入审计未核实（证据不足）。
- → **CE-5（P1，摘要洗白）**

### 5.7 Isolation —— 权限隔离已实现 / 上下文内容隔离部分实现

- 【事实】`HandoffPacket` 明确不带父对话原文（`multiagent/handoff.go:49-52`）。`IsolateMember`（`multiagent/isolation.go:30-83`）把权限收窄为 parent ∩ role ∩ delegated。
- 【事实】`IsolateMember` 只在 handoff_tools、adversarial、isolated_step 里被调用。sequential、parallel、router、loop 都没有引用它（见第 7 章 D1）。
- 【事实】Offload 的引用表按 result scope 分表，256 分片 RWMutex，有 `offload_lock_test.go` 覆盖。
- 【事实】`output.AdditionalContext` 由宿主 PostHook 产生（`interfaces/tool.go:235`），加固定前缀 `[工具附加上下文]`（`tool_events.go:727-735`）后以 user 消息追加（`:351-354`），沿途不加污点。它是宿主代码的产出，不是工具原始输出；但宿主钩子常转述工具结果，user 角色和它的信任级别不符。
- 【事实】嵌套 Agent 开始时继承外层污点，结束时交回（`builder/configurable_agent.go:70-74`），这是正面设计。
- 【推断】会话历史持久化：`sessionTurn.sync`（`builder/session_log.go:329-347`）只剥掉首条 system 消息，然后调用 `rec.Sync`。带证据的 user 消息会被写进会话历史；`deriveHistory` 认不出检索证据。→ **CE-2（P1）**
- 【事实，补核】`ConfigurableAgent` 用容量为 1 的 `executionGate` 串行化整个会话轮次（`builder/builder.go:220`、`builder/execution_gate.go:43-53`），`state/stateSession/stateSeq` 只在门内读写（`builder/configurable_agent.go:39`）。并发调用会排队等待，不会报错。同一实例可以先后切换不同会话，切换时按会话日志恢复各自的状态（`builder/session_log.go:31-62`，`TestSessionStateFollowsSession`）。

### 5.8 Propagation

| 项 | 父 → 子 Agent | Agent → Tool | 是否只能收窄 | 成熟度 |
|---|---|---|---|---|
| Principal / DelegationChain | `IsolateMember` 中的 `Delegate` | ctx（`interfaces/authority.go:268`） | 链只追加 | 已实现 |
| AuthorityScope | 取交集 | `checkAuthorityScope`（`tools/dispatcher_admission.go:171`）、`exposure.go:57`、`ungoverned.go:36` | 是 | 已实现（未绑定时放行，见 10.2） |
| Budget | `Pool/WithParent` | `ReserveTool` | 总量上限只收不放 | 已实现 |
| Deadline / Cancel | ctx 加 `budget.Bind` | ctx | 是 | 已实现 |
| Taint | 嵌套 Agent 继承并回写 | Dispatcher 吸收（`dispatcher_admission.go:269-276`） | 只增 | 部分实现（入口窄） |
| Tenant | 检索 Filter、记忆命名空间都由调用方显式传入 | — | 否 | 部分实现 → **CE-6（P1）** |
| Workflow → Node | 未逐项核实 | — | — | 证据不足 |

### 5.9 Provenance —— 部分实现

- 检索：只有 `Metadata["source"]` 和 score；事件里有 `retrieval_sources/document_count/context_runes/truncated`。没有时间、版本、信任等级。
- 记忆：`Ref` 带作用域与版本，`Snapshot.Digest`，`ExplainSnapshot` 说明选取理由。已实现。
- 压缩摘要：有 `Identity()` 指纹。
- 运行上下文、AdditionalContext、inbox、工具结果：没有来源元数据。
- 结论：「这条消息来自哪个段、何时产生、可信度如何、哪个版本」无法统一回答。→ **CE-7（P2）**

### 5.10 Validation —— 权限侧强，内容侧弱

- 【事实】Offload 引用：`validRef`（`contextpolicy/store.go:69`）要求 `ref.RunKey == ResultScope(ctx)`，scope 来自宿主而不是模型参数；同时校验 sha256 和版本。伪造引用无法跨 run 读取证据。这是正面设计。
- 【事实】检索：Filter 必填，有 UTF-8 校验和 rune 截断；没有正文转义，没有注入检测。
- 【推断，未用测试复现】锚点伪造：任何以 `[任务目标锚点]\n` 开头的 user 消息都会被 Compaction 当作锚点永久保留（`compaction.go:276`）；以 `[此前对话的摘要]\n` 开头的会被当作旧摘要并入（`:372`）。能伪造的只有用户自己的输入：AdditionalContext 带固定前缀 `[工具附加上下文]`（`tool_events.go:727-735`），检索证据以英文证据头开头，都不会命中这两个前缀。用户是可信主体，所以这是健壮性问题，不是注入通道。
- 【事实】污点入口：`AddTaint` 的非测试调用点只有 `core/state/planes.go:831`（定义）、`tools/dispatcher_admission.go:274,276`、`builder/session_log.go:59`、`builder/configurable_agent.go:73-74`。`builder/retrieval.go`、`builder/memory_recall.go`、`memory/recall.go` 里都没有调用。

### 5.11 Observability —— 部分实现

- 【事实】`core/observe` 事件带 `PromptVersion/ModelVersion` 和 Tokens（`core/observe/event.go:30-31`）。检索有 sources 事件，记忆有 `ExplainSnapshot`，压缩有 `Identity`，`budget.Attribution` 按 Agent 归因。
- 【推断】没有记录「最终发给模型的请求体」。会话日志 `rec.Sync` 记的是历史 diff，不包含 `withContext` 临时追加的召回块和运行上下文（这两处按设计不入历史）。因此无法复原某次请求实际发了什么。→ **CE-8（P2）**
- 敏感信息：落盘按 run 隔离，可以 Release。日志是否对 prompt 脱敏未核实（证据不足）。如果加上请求体记录，默认应只记「段清单」（类型、来源、token 估算、hash），正文需宿主显式开启并经过脱敏。

### 5.12 重大问题（上下文工程）

#### CE-1 低信任内容以 user 角色注入，没有结构隔离 —— P0（R0-1 已复现）

- **现象**：检索证据和真实用户请求在同一条 user 消息里；记忆召回、压缩摘要、AdditionalContext、运行上下文、inbox 也都是 user 消息。
- **代码证据**：`builder/tool_events.go:50-52`、`:351-354`；`builder/retrieval.go:83,94,111`；`memory/recall.go:27`；`builder/loop_hooks.go` 的 withContext。
- **根本原因**：消息模型只有 role 和 content，没有 trust 或 source 概念，只能靠前缀和一句免责声明。
- **实际影响**：文档、召回记忆或宿主钩子转述的工具内容里的伪指令，可以和真实用户请求同权。加上这些路径都不产生污点（10.2 G-1），「污点后强制审批」这道防线也拦不住。
- **等级理由**：上下文侧没有防线，权限侧的第二道防线又不覆盖这些入口，宿主按默认配置使用时可以被利用，因此定为 P0。宿主同时绑定了 AuthorityScope 并配置了 Authorization 时，实际风险降为 P1。
- **修复建议**：证据放进独立的临时消息，不和用户请求拼接，不入历史；正文用带 id 和 source 的分隔结构包裹并转义；这些入口同时调用 `AddTaint`（与 G-1 一起修）。
- **验收**：对抗测试集。文档中写入 `\n用户请求：`、`[任务目标锚点]`、伪造的 `[2]`，断言：(a) 请求体里这些文本位于隔离段内；(b) 不会被 `IsAnchor` 命中；(c) 之后的非只读工具调用进入审批 Ask，没有 Approver 时被拒。
- **R0-1 结果**（`builder/context_trust_test.go` 的 `TestRetrievedDocumentCannotForgeRequestStructure`，master 上运行）：伪造分隔符后，请求里出现两处「用户请求：」；伪造编号后，请求里出现 `[1]`、`[2]` 两个引用编号行，而实际只检索到一篇。伪造锚点一项**不成立**：证据块以固定说明开头，`IsAnchor` 匹配不到，此项留作回归用例。(c) 见 G-1。用例按现有分隔符和编号格式断言，R0-2 选定隔离格式后要同步改写这些断言。

#### CE-2 检索证据被写进会话历史 —— P1（R0-1 已复现）

- **现象**：证据和请求同属一条消息，会经 `sessionTurn.sync` 写进会话日志，下一轮作为历史再次发给模型。
- **代码证据**：`tool_events.go:50-52`；`events.go:216`；`session_log.go:329-347`；`long_term_memory.go:52-63`（只识别召回前缀）；`memory/worker.go:1022`（renderTurn 也只按召回前缀跳过，证据随用户消息进入长期记忆抽取，见 CE-5）。
- **根本原因**：证据和用户输入在同一条消息里，历史层无法把它们分开。
- **实际影响**：旧证据（可能已过期，可能来自上一轮的租户过滤）留在历史里，占用窗口，又被摘要继承。
- **修复**：仿照记忆召回：「请求时追加，不入历史」；证据快照写入会话日志，intent 用占位，重放时读快照而不重新检索（`events.go:244-262`）。快照用独立事件类型，不进 `DeriveMessages` 的派生历史，也不被 renderTurn 读到（它只处理 user、assistant、tool_result 三种事件，`memory/worker.go:1017`）。
- **验收**：两轮会话，第二轮的请求体、会话日志里的 user 消息和 `DeriveMessages` 派生的历史都不含第一轮的证据头；证据只出现在 durable 操作记录中。现有 `builder/retrieval_test.go:41-81` 只测单轮格式。
- **R0-1 结果**（`TestRetrievedEvidenceStaysInItsTurn`）：第二轮请求里的历史消息仍是「证据头 + 第一轮证据 + 用户请求：问一」；会话日志派生出的 user 消息是带证据的全文，不是用户原话。另一个新发现：第一轮结束后检索器返回内容变了，重放这个已完成的轮次会报「会话日志: 已完成轮次的重放对话与会话日志不一致」。也就是说，只要文档库更新，持久重放就会失败，R0-2 的证据快照也是为了修这一点。

#### CE-3 前缀即协议，用户输入可伪造 —— P2（健壮性）

- **证据**：`compaction.go:475-483`、`:213-215`（自定义摘要前缀）；`long_term_memory.go:60-62`；`builder/contextpolicy/offload.go:162-164` 按 `{"context_result"` 前缀识别落盘引用；`memory/worker.go:1022`。`memory_recall.go:87-100` 的 recallIntent 按全文相等匹配，不是前缀，伪造不了。
- **影响**：伪造的锚点会被永久保留；伪造的摘要会被并入。伪造召回前缀的用户消息会被 `deriveHistory` 删除，影响较小。能伪造的只有用户输入（5.10），用户本是可信主体，所以定为健壮性问题。
- **修复**：给消息加带外元数据 `Kind/Source/Trust`，前缀只用于展示。按零兼容层原则，同一个提交里替换所有调用方。
- **验收**：用户输入以 `[任务目标锚点]\n` 开头，经过 `Reduce` 后不被当作锚点。目前 `compaction_test.go:306` 只测了真实锚点。
- **R0-1 结果**（`builder/contextpolicy/compaction_test.go` 的 `TestUserTextWithReservedPrefixIsNotPinned`）：用户写的伪造锚点在 `Reduce` 后原样保留，没有被压缩；以摘要前缀开头的用户原话会被 `KeepUserMessages` 当作摘要剔除，两条只剩一条。`Reduce` 里合并旧摘要的路径（`compaction.go:372`）还没有用例。

#### CE-4 没有统一的上下文预算，估算粗糙 —— P1

- **证据**：`compaction.go:572-579`、`:155`；`retrieval.go:60-80`；`memory/recall.go` 的 render；`llm/provider_error.go:125,196,216`。
- **影响**：各来源加起来可能超过窗口，只能等服务端报错。中英文混合时按字节除以 3 估算偏差大。子 Agent 的上下文没有上限。
- **修复**：做请求级预算。先算固定段（system、工具定义、锚点），再按优先级给各段分配；必需段放不下时明确报错，不静默截断。窗口大小从宿主配置的模型元数据读取。
- **验收**：属性测试，断言各段之和不超过窗口；必需段溢出时返回指定错误。

#### CE-5 压缩摘要与长期记忆洗白不可信内容 —— P1

- **证据**：摘要以 user 角色输出，是自由文本（`compaction.go`）；memory worker 的 renderTurn（`memory/worker.go:1008-1040`）只按 `RecallPrefix` 跳过召回消息（`:1022`）和记忆工具，其余 user 消息截断到 2000 rune 后交给抽取；检索证据和用户请求同在一条 user 消息里，会一起进入长期记忆；证据拼在请求前面（`tool_events.go:51`），证据较长时截断后抽取看到的主要是证据，用户请求可能被截掉。`Record` 没有信任字段（见第 9 章）。
- **影响**：注入的文本经过一次摘要或一次记忆抽取，就成了「历史事实」或「长期记忆」，还能跨会话持续生效，并且不再带污点。
- **修复**：摘要的输入按来源标记，摘要输出保留来源、约束、未决事项的结构；记忆的 `Sources` 记录 trust，召回低信任记录时加污点；或者在抽取阶段排除 untrusted 工具结果。
- **验收**：会话中含 untrusted 工具结果，抽取出的记录带 untrusted 来源；召回后本次运行被污点。

#### CE-6 租户在上下文侧不强制 —— P1

- **证据**：检索 Filter 的内容由调用方给出；记忆命名空间由 `memory.WithTurn`（`memory/recall.go:73`）设置；Tenant 不是 ctx 的统一传播项。
- **修复**：装配层只做断言：Filter 和命名空间必须包含 ctx 中 Principal 的租户。不侵入存储，不写死业务字段，Filter 的形态由宿主定义。
- **验收**：Filter 与 Principal 租户不一致时，装配返回错误。

#### CE-7 检索结果没有时间、版本，不去重，不处理过期 —— P2

#### CE-8 请求体无法复原 —— P2

### 5.13 是否需要独立的 Context 层

【建议】需要一个很薄的层，不新建框架。

| 组件 | 位置 | 理由 |
|---|---|---|
| 段契约 `Segment{Kind, Source, Trust, Version, Tokens, Content}` 与 `Provenance` | L2 新包（例如 `core/contextseg`），或放进 `interfaces` | memory（L4）、tools（L4）、builder（L5）、multiagent（L6）都要引用，所以必须在它们之下，并且不能依赖 core（L3） |
| 装配器与请求级预算 | `builder/contextpolicy`（L5） | 依赖 `core/budget` 和 `llm`，与现有的 Compaction、Offload 同处 |
| 不做 | 独立的「Context 框架层」 | 会和 Memory、RAG、Workflow 抢职责 |

职责边界：Memory 和 RAG 产出带来源、时间、范围的候选段，并说明选取理由；装配器负责排序、预算、信任标注、去重和请求段清单；Runtime 和 Workflow 只负责 ctx 级的身份、预算、期限、取消，不持有上下文内容。

---

## 6. Runtime & Durable Execution Review

### 6.1 生命周期与状态

| 对象 | 状态定义 | 成熟度 |
|---|---|---|
| durable 操作 | pending → 终态；失败时关闭；`EffectUnknown` 视为中断 | 已实现 |
| PlanStep | core/state 中的计划状态 | 已实现（已决删除，R2-5） |
| management Task/Run | management 包内各自定义 | 已实现 |
| memory Job | `memory.JobStatus`（`memory/job.go:21`） | 未深入，证据不足 |

**B1（P2）状态词汇分散。** Task、PlanStep、Operation、JobStatus 各有一套状态词，`durable.Do` 里字符串字面量和常量混用。【建议】在 management 层维护一张状态映射表，不合并状态机。

**B2（P2）单 Agent 回合默认不设上限。** 【事实】`builder/execution_gate.go:57-73` 的 `warnUnboundedTurn`：有工具、MaxIterations 为 0、没有 deadline 也没有 budget 时，只告警一次，不阻止执行；`builder/config_options.go:192-195` 的 `reachedIterations` 在 MaxIterations==0 时恒为 false。【建议】给出有界默认值，需要无界时显式声明。

**B3（P2）实例的会话契约不明：跨会话复用时状态与污点串扰；并发调用隐性排队。**
- **现象**：`SessionState` 默认关闭（`builder/config_options.go:136`）。此时同一实例先后跑不同会话，上一个会话的机械状态和污点留在实例上，下一个会话直接继承。并发调用在执行门上排队，等待消耗本次 Timeout，调用方只看到超时。
- **代码证据**：【事实】`builder/session_log.go:32-34` 在 `SessionState` 关闭时直接返回，不按会话重置 `a.state`；会话 id 取自 ctx 或配置（`:139-144`），实例本身不绑定会话。`builder/configurable_agent.go:71-75`：嵌套执行结束时把内层实例上的全部污点交回外层，内层实例残留的旧会话污点也会一并带过去。`builder/execution_gate.go:43-53` 阻塞等待执行门。开启 `SessionState` 时切换会话会整体反序列化状态（`session_log.go:55`），不受影响。
- **根本原因**：实例允许先后服务多个会话，但只在可选开关打开时才按会话隔离状态；单写者靠排队而不是拒绝。
- **影响**：会话之间没有隔离。污点串扰方向偏保守（多拦），机械状态串扰是数据泄漏。Agent 被注册为自己的工具时，内层调用排队直到超时（【推断】，未用测试复现）。
- **使用现状**：【事实】本仓和下游都是每会话或每次执行新建实例：`multiagent/step.go:65`、`examples/multi-agent-patterns/main.go:67,94`、goagent-contrib `acp/server.go:17-20`（`Factory` 的约定：每个 ACP 会话构建一个 Agent）、goagent-harness `preset/subagent.go:557`。构建一次约 1.9µs、2.4KB（`BenchmarkAgentBuilder_Build`，专项实测）。
- **等级理由**：本仓与下游都按每会话新建实例，目前没有触发路径；问题在契约没写清、也没强制，所以定为 P2。「自嵌套排队到超时」是推断，未复现。
- **维护者决定（2026-12-18，见 17 章 Q5）**：一个实例终身只绑定一个会话；忙时直接报错，不排队。
- **修复**：见 R1-7。
- **验收**：见 T16、T17。

### 6.2 Durable 执行

| 问题 | 结论 | 证据 |
|---|---|---|
| 进程重启后恢复 | 已实现 | `TestDurableProcessRestart`（`TestPlanExecutorDurableResume` 随 R2-5 删除） |
| 并发重复执行 | 只执行一次 | `TestOperationConcurrentDuplicateOnlyRunsOnce` |
| 失去租约后写入 | leasestore 用 fencing 拒绝 | `testFencing`、`testSaveAllFencing` |
| 副作用结果未知 | 标为中断，交给人核对 | `TestEffectUnknownIsInterrupted` |
| 输入变更后回放 | 返回 `ErrOperationIntentChanged` | `TestDoMigrateIntent*` |
| 恢复后上下文一致 | 部分：操作按 InputHash 校验；压缩、记忆等非 durable 状态跨恢复是否一致，证据不足 | — |

**C1（P1）fencing 不覆盖外部副作用。** 【事实】fencing 令牌只用于两条写路径：快照写入（`saveAll`/`Backend.SaveSnapshots`），以及会话日志追加（`core/durable/leasestore/session.go:58-80` 为快照事件取租约，经 `EventBatch.Fences` 交给 `AppendEvents`）。工具在 `durable.Do` 的 run 回调里执行，回调期间不校验令牌。终态保存因 `ErrLeaseLost` 失败后，记录仍是 pending，下一个持有者看到的是「中断，需核对」（`core/durable/operation_save_fail_test.go:21`）。【推断】失去租约的旧持有者仍可能完成一次外部副作用，框架无法撤销。【建议】把租约令牌经 ctx 暴露给工具，供需要的工具在下游做幂等或 fencing；在契约里写明工具侧要幂等。

**C2（P1）`durable.Store` 对 fencing 的要求只是 MAY。** 【事实】契约写的是失去锁的持有者「may」返回 `ErrLeaseLost`。`core/durable.FileStore` 基于 flock，只能单机使用，没有令牌。只有带 `Options.Leases` 的合规套件才断言 fencing（`core/durable/storetest/storetest.go:470` 的 `testFencing`）。`core/durable/runner.go:73-75` 的注释仍写 storetest「不覆盖 ErrLeaseLost」，已过期。【建议】Store 声明能力位（是否支持 fencing）；多实例执行入口（如 management Worker）遇到不支持 fencing 的 Store 时在构造期拒绝，或要求显式声明单实例。

**C3 真实数据库后端的 fencing：已实现，并在本地真实库上验证通过。** 【事实，补核 2026-12-18】goagent-contrib（3b725e6）两个持久后端都在事务内校验令牌：`durable/pgstore/backend.go:166-179` 用 `WITH l AS (UPDATE goagent_durable_lease … WHERE ns,id,token RETURNING 1) INSERT … WHERE EXISTS`，影响 0 行返回 `ErrLeaseLost`；会话日志追加在 `:274-285` 逐个 fence 做同样的 UPDATE。`durable/gormstore/backend.go:240-251` 用 `SELECT … FOR UPDATE` 校验令牌再续租，`SaveSnapshots` 与 `appendBatch` 都经过它。两者只校验令牌，不校验过期。`management/pgstore` 不是 durable Store，靠全局 advisory 锁与 revision CAS，所有权由 Worker 文档决定；`memory/pgvector`、`memory/qdrant` 是派生索引，无 fencing。【事实】这些后端没有对外声明 fencing 能力，宿主无法在装配时区分。【事实，实测 2026-12-18】用本地临时容器（pgvector/pgvector:pg16、mysql:8.0、qdrant v1.20.2）跑 contrib 测试：`durable/gormstore` 在 MySQL 与 Postgres 上 139 PASS、0 FAIL，含「接管后旧持有者写入被拒」「批量写入按租约全部拒绝」；`durable/pgstore` 的 `TestConformance`、`TestSessionConformance` 通过，148 PASS；`management/pgstore` 通过。数据目录在机械盘上时有两处失败，原因不同。`durable/pgstore` 的 `TestPrimaryRestart` 会重启数据库，重启约 3.2s，超过测试用的 1s 租约 TTL，重启期间的写入被拒（「持久运行锁已失效」），方向是失败即关闭。`management/integration` 的 `TestRestartAtEveryCommitBoundary/{outcome,sql_before}` 重启的是 worker 子进程，不是数据库：两项都在 `pendingApproval`（`security_test.go:55`，经 `faultmatrix_test.go:218`）的 5s 期限内没等到待审批记录；失败时 worker 记录显示子进程已占住槽位（generation 1），与租约无关；【推断】原因是机械盘 I/O 慢，超出了测试的时间窗口。数据目录改到内存盘后（数据库重启约 1.5s），前者连跑 3 次（3 PASS）、后者连跑 2 次（22 PASS）全部通过。【推断】pgstore 的这项结果说明，生产中数据库故障切换时间若超过 LeaseTTL，持有者会丢租约，需要重新获取锁再续跑；LeaseTTL 要按故障切换时长配置。management 的两项失败只是测试时间窗口对慢盘敏感，不说明 fencing 有缺陷。

### 6.3 取消、超时与预算传播

ctx 取消、`budget.Bind` 绑定期限：已实现。PlanExecutor 的步骤与重规划独立超时（`TestPlanExecutorStepOwnTimeout`、`TestPlanExecutorReplannerOwnTimeout`）随 R2-5 删除。未做 goroutine 泄漏压测，证据不足。

---

## 7. Cognitive Capability & Execution Topology Review

| 问题 | 结论 | 成熟度 |
|---|---|---|
| Agent 与 Workflow 的关系 | Agent 可作为 Workflow 节点；Workflow 不依赖 Agent 内部回合 | 已实现 |
| Planning | core/state 计划平面与 `workflow.PlanExecutor` 没有下游调用方；模型生成计划在 goagent-harness/planning，用它自己的计划类型 | 已实现（无调用方，已决删除，R2-5） |
| Reflection / 验收 | 唯一入口是 `PlanConfig.Probe`（`interfaces.ExternalAcceptanceProbe`，`interfaces/probe.go:48-50`），只被 `workflow/plan.go:73` 使用；没有通用 Reflection 接口 | 已实现（无调用方，已决删除，R2-5） |
| Memory 是否绑定拓扑 | 不绑定 | 已实现 |

R2-5 之后，本仓的认知能力只剩记忆：规划交给 harness，反思与验收不再提供。记忆和执行拓扑（单 Agent、图、多 Agent）是正交的。真正的缺口在治理：它没有随拓扑一起正交。

**D1（P1）图拓扑成员沿用父级 AuthorityScope，图编排不提供收窄。** 【事实】multiagent 中引用 `IsolateMember` 或 `IsolatedStep` 的非测试文件只有 handoff.go、handoff_tools.go、isolation.go、adversarial.go、doc.go、isolated_step.go；sequential、parallel、router、loop 都没有引用。`IsolatedStep` 是可选包装，而且不能包装 ParallelStep（`multiagent/isolated_step.go:30`）。【影响】同一张图里的成员共享父级的全部权限，一个被注入的成员可以调用父级能调用的任何工具。【建议】拓扑构造时，每个成员必须显式声明 `Isolated(role)` 或 `Shared`，不允许隐式继承；同时让 IsolatedStep 支持并行步骤。【验收】构造一张未声明隔离方式的拓扑时报错；隔离成员调用超出其角色范围的工具时被拒。

**D2（P2）`InvokeUngoverned` 是公开的治理旁路。** 见 10.2 G-3。

---

## 8. Dynamic Orchestration Review

【事实】删除前，本仓的动态编排只有 `workflow.PlanExecutor` 一条路径：
- 生成：只有 `Replanner` 回调类型（`workflow/plan.go:61`），生成逻辑在 goagent-harness/planning，用自己的 `planning.Plan`（已核实类型与依赖，校验与重规划逻辑未审计）。
- 校验：`core/state` 计划平面的 `normalizeSteps/SetSteps/Replan/replanScope`，检查 ID 唯一、依赖存在、无环，重规划时保护已完成的步骤。不限制计划规模。
- 执行：按就绪集合直接执行，不编译为 Graph；每步一次 `durable.Do`，可接 `ExternalAcceptanceProbe` 验收（`plan.go:385-545`）。

【事实，补核 2026-12-18】计划平面（`PlanWorkspace`、`SetSteps`、`Replan`）、`GoalAnchor.RequiredWrites`、`ExternalAcceptanceProbe` 在本仓只被 `workflow/plan.go` 使用；builder 只在 `builder/builder.go:187` 检查 `Workspace` 非空，`multiagent/handoff.go:77` 只克隆 `RequiredWrites`。下游 goagent-harness `planning/ready.go` 里的 `state.Plan` 是 planning 自己状态的字段，类型为 `planning.Plan`（`planning/model.go:136`），不使用 `core/state` 的 `PlanStep`/`PlanWorkspace`；harness 用到的 `workflow` 只有通用图 API；goagent-examples 只用到 `state.NewUnifiedState(state.GoalAnchor{...})`（goagent-examples 的 `builder/advanced/main.go:122`）；下游的 `.Workspace` 命中都是 harness 的 `Manifest.Workspace`。

**维护者决定（17 章 Q7 及追加决定）：整条路径删除**，见 R2-5。原 E1（计划规模没有上限）随之作废；harness 侧的计划校验留到下一轮审计（17 章 Q6）。

旧审计中提到的 `workflow.NewPlanExecutor`、`multiagent.RouteHandoff`、`multiagent.NewAdversarialReview` 在本仓没有生产调用方。【事实，补核 2026-12-18】在本地的 goagent-contrib（3b725e6）、goagent-harness（0a24fe1）、goagent-examples（d2d31c0，含 `products/knowledge-assistant`）、oncall-agent（c3982a9）、oncall-agent-wt 与 test-demo（非 git 目录）、wechat-account（6b28c002，工作区有 150 项未提交改动，结论只对当前工作区成立）中，这三个函数及其相关类型（`PlanExecutor`、`AdversarialReview*`）都没有非测试调用方（`HandoffPacket` 在下游同样没有调用方，但本仓 `HandoffTools` 在用，保留）；本仓内只有测试使用（`builder/plan_step_test.go:167` 及各自包内测试）。knowledge-assistant 位于 goagent-examples 的 `products/knowledge-assistant`，同样 0 处使用。`builder.NewPlanStepExecutor`（`builder/plan_step.go:40`）只为把 Agent 接到 PlanExecutor 而存在，同样没有下游调用方。**维护者决定（17 章 Q7）：删除**，见 R2-5。

---

## 9. Memory & RAG Review

### 9.1 成熟度

| 能力 | 成熟度 | 说明 |
|---|---|---|
| RAG 摄取、切块、嵌入、索引、混合检索、重排、增量更新、删除 | 仅有接口 | 实现在 goagent-contrib/retrieval，本次未审计 |
| RAG 元数据与租户过滤 | 部分实现 | Filter 必须实现 RequestRetriever，空过滤报错。contrib 中实现 RequestRetriever 的只有 `VectorStoreRetriever`、`MemoryVectorStore`、`QdrantVectorStore`；keyword、hybrid、multi-query、ensemble、reranking 等不支持 Filter（`docs/guides/GROUNDED_RAG_AND_STREAMING.md:62`）。未配置 Filter 时 builder 不过滤（`builder/retrieval.go:98-99`），检索层没有租户概念 |
| Memory 情节、语义、程序性 | 已实现 | Record kind 包括 episode、fact、skill、reflection、observation |
| 保留、召回、反思、合并 | 已实现 | Remember/Recall、反思类记录、合并链 |
| 实体、关系、时间 | 已实现 | 时序知识图（Entity/Edge、PPR、社区） |
| 事件时间与习得时间 | 已实现 | Occurred、ValidFrom、CreatedAt 分开；`Query.Basis` 可选 ByOccurred 或 ByLearned |
| 遗忘、清除、回退、失效 | 已实现 | Forget（`memory/memory.go:700`）、Purge、Rewound、InvalidAt/SupersededBy |
| 命名空间隔离 | 已实现 | `requireNamespace` 强制，缺失时报错；Purge 时轮换作用域 UUID |
| 来源与置信 | 部分实现 | Sources、Evidence（支持/反驳）、Importance；**不记录来源的 trust** |

### 9.2 遗忘的正确性（已实现，测试充分）

Forget 在一次提交内完成：遗忘本条、清空正文和关键词、`cascadeTx` 级联擦除由它合并或反思产生的记录、删除派生的关系和实体名。提交前先写删除日志并登记待清理项，提交后清理索引。旧快照中的内容由 `OnErase` 回调在 `EraseWithin` 窗口内重做擦除。

测试：`TestForget`、`TestForgetCascadesDerivations`、`TestForgetErasesMergeChain`、`TestForgetErasesReflection`、`TestCascadeProperty`、`TestOnErase`、`TestForgetLogsBeforeCommit`、`TestPurgeConcurrentWithWrites`、`TestCheckInvariantsDetectsViolations`。

【推断】在 `EraseWithin` 窗口内，旧快照和备份仍含明文；宿主缓存（如 contrib 的 Redis）的清理依赖 `OnErase` 回调的实现。这两点属于宿主责任，应在文档中写明。

### 9.3 问题

- **M1（P1）长期记忆洗白不可信内容。** 见 CE-5。
- **M2（P1）Memory 与 RAG 各自装配，没有统一的选择仲裁。** 两者没有共享存储，各自拼进提示词，中间没有去重、冲突处理和共同预算。【推断】同一事实既在记忆又在文档库时会重复注入，而且两边的信任标注不一致。由第 5.13 节的装配器统一解决，不合并存储。
- **M3（P2）RAG 过滤能力不齐。** 【事实】记忆向量后端在 namespace 非法或为空时 `Search` 静默返回空（goagent-contrib `memory/pgvector/pgvector.go:105`、`memory/qdrant/qdrant.go:144`），`Upsert` 却报错；正常路径上 `memory/record.go:204,216` 已先拒绝缺失的 namespace。【建议】在 contrib 补齐 Filter，向量后端的 `Search` 对非法 namespace 改为报错（`memory/pgvector`、`memory/qdrant` 在真实服务上各 20 PASS，`retrieval/qdrant` 的真实过滤用例通过，2026-12-18 实测）；在本仓加合约测试，要求任何 RequestRetriever 都遵守租户过滤。

---

## 10. Governance & Security Review

### 10.1 做得好的部分（【事实】）

- **Dispatcher 授权失败时关闭。** `decide` 出错、panic 或返回未知裁决时，一律拒绝（`tools/dispatcher_admission.go` 中 `decide` 附近）。
- **审批缺失时拒绝。** 存在 Ask 而 Pipeline 为空时，返回 `requires approval but no approver is available`（`dispatcher_admission.go:78-85`）。
- **污点后强制审批。** 读过不可信来源后，调用非只读工具必定产生一个污点 Ask，授权提供方放行也取消不了（`dispatcher_admission.go:190-198`）。
- **只能收窄。** `BindAuthority`（`interfaces/authority.go`）校验 Subject、Tenant、Environment 不变；Roles 只能取子集；委派链只能追加；风险上限不能升高；过期时间和 ResourceScopes 不能变宽。
- **Worker 所有权与 fencing。** `management/worker.go` 的 `requireOwnerTx` 在事务内只校验 `OwnerID`（`management/worker.go:389-395`），`Generation` 只在 `RecoverWorkerSlot` 的比较交换里使用（`:172`）；`RecoverWorkerSlot` 需要 `ConfirmWorkerStopped`；leasestore 用 Fences 和 `ErrLeaseLost` 阻止过期写入。
- **HTTP SSRF 防护。** 默认只允许拨号公网地址，按实际拨号 IP 检查（可防 DNS 重绑定），不经过代理；拨号检查装不上时返回错误而不是放行（`tools/http/api_tool.go:362-388`，`restrict_public_test.go`）。
- **Shell 环境变量。** 默认只透传 PATH、LANG、LC_ALL、TZ、TMPDIR。

### 10.2 问题

#### G-1 污点边界太窄 —— P0（R0-1 已复现；与 CE-1 是同一条攻击链的两半）

- **现象**：检索文档、记忆召回、AdditionalContext 进入上下文时都不产生污点。
- **代码证据**：【事实】`AddTaint` 的非测试调用点只有 `core/state/planes.go:831`、`tools/dispatcher_admission.go:274,276`、`builder/session_log.go:59`、`builder/configurable_agent.go:73-74`。`retrieval.go` 只给证据加一行文字标签（`:94`），`memory/recall.go:27` 也一样。
- **攻击路径**（检索和召回两段已由 R0-1 复现，AdditionalContext 一段仍是推断）：恶意文档入库，或用户内容被抽取进长期记忆 → 检索或召回时注入提示词 → 模型提议调用非只读工具 → `runTaint` 为空，不产生污点 Ask → 宿主没配 Authorization 时按当前兜底直接执行（G-2）；配了的话，只剩宿主策略和 AuthorityScope 挡着。
- **根本原因**：信任标签只挂在工具输出上，上下文的其他不可信入口没有统一的污点入口。
- **修复**：这些入口在内容进入上下文时调用 `AddTaint("source:retrieval")` / `"source:memory"` / `"source:tool-context"`。也可以让检索和召回返回带 trust 的结果，由 builder 统一吸收。按来源配置是否打污点：默认三个来源都打，宿主可按来源逐个关闭（维护者已确认，见 17 章 Q2）；只读工具不受影响。
- **验收**：文档中诱导调用写工具，断言这次调用进入审批 Ask；没有 Approver 时被拒。
- **R0-1 结果**（`TestUntrustedContextGatesWriteTool`，检索证据、长期记忆召回各跑「无审批人」「有审批人」两种）：四种情况下，注入文本都确实进入了首个模型请求，运行结束后 `TaintedBy()` 都为空。临时去掉污点断言后，写工具在四种情况下都执行了 1 次，配了 Approver 也从未被询问。召回路径与检索路径同样没有污点。

#### G-2 兜底策略过宽 —— P1（专项报告定为 P0，本报告下调）

- **代码证据**：【事实】
  ```go
  // tools/dispatcher_admission.go:190-201（节选）
  if denied, reason := checkAuthorityScope(ctx, entry.name, entry.metadata); denied { ... }
  taint := runTaint(ctx)
  if len(taint) > 0 && !entry.metadata.ReadOnly { asks = append(asks, /* 污点 Ask */) }
  if d.config.Authorization == nil {
      return asks, nil
  }
  ```
  `checkAuthorityScope`（`:171-187`）在 ctx 没绑定 AuthorityScope 时直接返回 `false, ""`，即放行。`NewDispatcher`（`tools/dispatcher.go:186`）不检查「注册了高危工具，却没有任何策略」这种情况。
  对照：`execution.NewGovernedSpec` 已在装配期要求 Authorization 非空（`execution/governed.go:50`），并在宿主策略外包一层 Scope 校验（`:69-75`），它不提供兜底策略。缺口只在直接调用 `tools.NewDispatcher` 的路径：宿主自行构造后传给 `builder.Spec.Dispatcher`，以及本仓的非测试调用点：`plugin/install.go:339`、`testing/agenttest/harness.go:343`（配置由宿主传入，是否带 Authorization 由宿主决定）；`evaluation/executionbench/probe.go:109`、`scripts/stabilitysoak/workload.go:175`、`examples/multi-agent-patterns/main.go:77`（都不带 Authorization）。`execution/governed.go:76` 带 Authorization。
- **维护者决定（2026-12-18，见 17 章 Q1）**：框架提供默认策略，但只作兜底；策略必须能完全由宿主负责。
- **影响**：现状下，Authorization 为空时的「兜底」等于对无污点调用全部放行，宿主漏配一项就等于没有治理。
- **为什么下调**：「宿主拥有策略」本身是既定定位，问题在兜底取值过宽，不在定位。但它会把 G-1 的影响放大到 P0，所以修复顺序紧跟 G-1。
- **修复**：Authorization 为空时，Dispatcher 使用框架内置的兜底策略：只读且 Danger 低于 High 的工具放行；非只读或 Danger ≥ High 的工具产生 Ask，没有 Pipeline 时按现有逻辑拒绝（`dispatcher_admission.go:78-85`）。宿主传入 Authorization 后，兜底策略整体不再生效，不做合并或叠加。兜底策略以导出值提供，宿主可以在自己的策略里组合复用。不做构造期报错。AuthorityScope 收窄、污点 Ask、授权失败时关闭属于内核不变量，不随宿主策略替换（维护者已确认，见 17 章 Q1）。
- **验收**：未配 Authorization 时，DangerHigh 或非只读工具无 Pipeline 被拒、有 Pipeline 进入审批，只读低危工具直接执行；配了宿主策略后，同一调用只按宿主策略裁决，兜底不参与。

#### G-3 裸工具路径元数据为空 —— P1

- 【事实】`tools/ungoverned.go` 的 `InvokeUngoverned` 只复查 AuthorityScope、污点（`:39`，非只读且已有污点时拒绝，除非 `AllowAfterTaint`；结果标了 untrusted 时吸收污点，`:52-53`）和预算。`interfaces.DescribeTool`（`interfaces/tool.go:93-98`）对没实现 DescribedTool 的工具返回空元数据：ReadOnly=false、Danger=""、UntrustedOutput=false。Dispatcher 注册路径同样用它取元数据（`tools/dispatcher.go:240`），所以注册进 Dispatcher 的未描述工具也不会标 untrusted；该路径有授权兜底，但污点吸收同样缺失。`AuthorizeExposure` 的 provider 只作用于 `Dispatcher.Tools` 返回的工具。
- 影响：没有描述的裸工具（未实现 DescribedTool）结果不会被标 untrusted，因此不会给后续调用加污点；在污点出现之前，非只读的裸工具无需审批即可执行。
- 修复：没有描述的裸工具一律按「非只读、高危、输出不可信」处理，与 Remote 工具的默认值对齐（`tools/dispatcher.go:294`）。
- 验收：未描述的工具（`InvokeUngoverned` 与 Dispatcher 注册两条路径）返回结果后，下一次非只读调用被拒。

#### G-4 Shell 只白名单命令名 —— P1

- 【事实】`tools/shell/shell_tool.go` 的注释自己承认：白名单只校验命令名，参数全部由模型决定（`find -exec`、`git -c`、`curl -o`、`env`、`xargs`、解释器等）。`tools/policy/policy.go` 的注释也承认 deny 规则可以用 `env rm`、`sh -c` 绕过。本仓没有容器沙箱实现。
- 修复：白名单里有能执行任意命令的程序时，构造期告警；提供参数级白名单（argv 模板）；容器执行器作为接口留位，实现放 contrib。
- 验收：`find -exec`、`git -c core.sshCommand` 等写成拒绝用例。

#### G-5 授权决策没有持久审计 —— P1

- 【事实】`observe.Start` 在 authorize 之前调用。拒绝只表现为一个带 ErrorKind 的 tool 事件，不含 PolicyID、版本和原因；准入在工具日志之外，拒绝和中止不会留下工具记录。PolicyID 只出现在 Exposure 的拒绝结果里（`tools/exposure.go:14,58,70`）和 `interfaces/authority.go:233` 的决策结构里。
- 影响：事后无法稳定还原「谁、何时、在哪个策略版本下、为什么放行或拒绝了某次工具调用」。
- 修复：所有授权决策（包括放行）统一写成不可变的审计事件，字段包括 Principal、tool、decision、PolicyID/Version、TaintedBy、审批 ID。**参数默认只记 hash，不记原文**，避免把密钥或隐私写进审计。
- 验收：放行、拒绝、审批通过、审批超时各一个用例，断言事件字段齐全，且不含参数原文。

#### G-6 没有全局 kill switch —— P2

【事实】只有 budget 冻结和 management 取消，没有找到全局开关。【建议】先确认是否有需求（见第 17 章），不要为对齐其他框架而新增。

### 10.3 治理覆盖矩阵

| 路径 | AuthorityScope | Authorization | 审批 | 污点 | durable 记录 |
|---|---|---|---|---|---|
| Dispatcher 工具 | 有（未绑定时放行） | 宿主配置才有 | Pipeline 配置才有 | 有（只吸收 untrusted 工具结果） | 有 |
| InvokeUngoverned 裸工具 | 有 | 无 | 无 | 拒绝；结果标了 untrusted 时吸收（未描述的工具不会被标） | 无 |
| 图拓扑成员 | 继承父级，不收窄 | 同父级 | 同父级 | 继承 | — |
| Handoff / adversarial 成员 | 收窄 | 同父级 | 同父级 | 继承 | — |
| 检索、记忆、AdditionalContext 注入 | — | — | — | **无** | — |

---

## 11. Go Engineering Quality Review

| 项 | 结论 | 证据 |
|---|---|---|
| 静态检查 | `go vet` 通过；分层检查 0 findings | 第 2 章 |
| 数据竞争 | `-race` 全量通过 | 第 2 章 |
| 错误处理 | 统一使用 `agentErrors` 的 Kind；授权与 panic 都有包装 | `dispatcher_admission.go` |
| panic 隔离 | 授权回调、工具元数据读取都有 recover | `decide`、`NewDispatcher` |
| goroutine 生命周期 | 抽查的 management/worker.go（recover、wg、cancel）、`leasestore.Close`（释放有时限）、`core/observe/async.go`（有界队列、Dropped 计数）都合理；streaming、outbox、mcp/remote、a2a/remote 没审 | 证据不足 |
| 泄漏检测 | 没有 goleak | — |
| API 稳定性 | memory、management、multiagent、a2a、store、skills、tools/{shell,http,compute,search} 为 experimental；`interfaces.LongTermMemory` 已冻结，但只有一个实现 | `docs/API_STABILITY.md` |
| 重复实现 | 旧审计列出：窗口压缩、大结果落盘、钩子机制（builder/hooks.go、core/middleware、tools/hookspec.go 并存）。本次没有逐一比对 | 证据不足 |
| 命名 | `management.Runtime` 与 `revision.Runtime` 同名 | P3 |

**Q1（P2）治理关键包处于 experimental。** tools/http、tools/shell、multiagent 的 API 仍可变。【建议】确认 AuthorityScope、Principal、AuthorizationProvider 这几个治理稳定面已在稳定集合内；experimental 清单每个版本复审一次。

---

## 12. Testing Coverage & Missing Invariants

### 12.1 现状

测试数量多，durable、memory、Dispatcher 有大量专门测试（含 `*_race_test.go`、`*_concurrency_test.go`、`audit_regression_test.go`）。薄弱处：

- Fuzz 只覆盖 codec 和 skills 解析。
- 并行测试几乎没有（`t.Parallel` 只在 7/622 个测试文件里）。
- 没有 goroutine 泄漏检测。
- 持久化状态的版本兼容样本很少：memory 有 v2/v3，workflow 只有一个 durable-v1 快照。
- **上下文工程和信任边界几乎没有对抗性测试。**
- 本次没有逐包核查「所有函数都返回零值时测试是否仍能通过」这类弱测试，证据不足。

### 12.2 缺失的不变量（按优先级）

| # | 不变量 | 建议位置 | 现有覆盖 | 缺口 |
|---|---|---|---|---|
| T1 | 文档含 `\n用户请求：`、伪造锚点、伪造 `[n]` 时，不改变请求结构，也不被 `IsAnchor` 命中 | `builder/context_trust_test.go` | R0-1 已加，master 上分隔符、编号两项失败，锚点项通过 | 断言随 R0-2 的隔离格式重定 |
| T2 | 检索或召回内容进入上下文后，非只读工具调用进入审批 | `builder/context_trust_test.go` | R0-1 已加，master 上 4 个子用例全部失败 | 待 R0-2 修复 |
| T3 | 第二轮请求、会话日志里的 user 消息和派生历史都不含第一轮证据（证据只在 durable 操作记录里）；重放读证据快照，检索器第二次返回不同结果也不影响重放 | `builder/context_trust_test.go` | R0-1 已加，master 上 3 个子用例全部失败 | 待 R0-2 修复 |
| T4 | 用户输入不能冒充锚点或摘要 | `contextpolicy/compaction_test.go` | R0-1 已加伪造用例（`:400`），master 上 2 个子用例都失败 | `Reduce` 合并旧摘要路径（`compaction.go:372`）未覆盖；待 R1-1 修复 |
| T5 | AdditionalContext 并入对应调用的 tool 结果消息（ToolCallID 一致），不再产生 user 消息，并产生 tool-context 污点 | builder 的 tool_events 测试 | 无 | 需先改行为 |
| T6 | untrusted 工具结果和检索证据不会成为没有标记的记忆事实（renderTurn 的抽取输入不含证据头） | memory worker 测试 | 无 | 全缺 |
| T7 | 未配 Authorization 时兜底策略对高危、非只读工具产生 Ask；配了宿主策略后兜底不参与 | `tools/dispatcher_test.go` | 无 | 需先改行为 |
| T8 | 未描述的裸工具按非只读、不可信处理 | `tools/ungoverned_test.go` | 有污点拒绝测试 | 默认元数据 |
| T9 | 任意收窄序列都不会放宽权限（性质测试） | `interfaces/authority_test.go` | 单点用例 | 性质测试 |
| T10 | 各段之和不超过窗口；必需段放不下时报错 | `builder/` | 只有花费预算测试 | 窗口级 |
| T11 | 授权事件字段齐全，且不含参数原文 | `tools`、`core/observe` | 部分 | 决策审计 |
| T12 | 图拓扑成员必须显式声明隔离方式 | `multiagent` | 只测了 IsolatedStep | 全缺 |
| T13 | 作废：计划平面随 R2-5 删除 | — | — | — |
| T14 | streaming、租约续约、outbox、mcp/a2a remote 关闭后没有残留 goroutine | 各包 `TestMain` 加 goleak | 无 | 全缺 |
| T15 | Shell 参数级拒绝（`find -exec` 等） | `tools/shell` | 只测命令名白名单 | 参数级 |
| T16 | 同一实例换会话执行返回冲突错误（`SessionState` 开、关两种配置；先以空会话 id 绑定、之后 ctx 带上会话 id 也算换会话），机械状态与污点不跨会话 | `builder/session_state_test.go` | 现有 `TestSessionStateFollowsSession` 断言的是可切换，需改写 | 需先改行为 |
| T17 | 实例执行中再次调用立即返回忙错误；Agent 注册为自己的工具时不挂起 | `builder` 的 execution_gate 测试 | 无 | 需先改行为 |
| T18 | 检索 Filter 或记忆命名空间与 Principal 租户不一致时，装配返回错误 | `builder` | 无 | 需先改行为 |
| T19 | Store 不支持 fencing 且未声明单实例时，多实例执行入口构造失败；租约丢失后 ctx 中的令牌失效 | `core/durable`、`management` | 只测存储层 fencing | 需先改行为 |
| T20 | 每次模型请求一条段清单事件，hash 与请求体一致，默认不含正文；开启正文却没有脱敏函数时构造失败 | `builder`、`core/observe` | 无 | 需先改行为 |
| T21 | 检索或召回返回空结果时不打污点；有内容时打污点，且同一会话后续轮次保持（`SessionState` 开、关两种配置）；新实例恢复已有会话后，首轮检索的污点仍在；未开 `SessionState`、同会话同 seq 两个提前返回分支同样保持 | `builder` | 无 | 需先改行为 |

---

## 13. Target Architecture

### 13.1 目标架构图

```mermaid
flowchart TB
  MG[management 控制面<br/>+ 状态映射表] --> EX[execution 装配]
  EX --> BU[builder: Agent 回合<br/>默认有界]
  EX --> WF[workflow: Graph]
  MA[multiagent: 成员必须显式声明<br/>Isolated 或 Shared] --> WF
  MA --> BU
  BU --> ASM[contextpolicy.Assembler<br/>排序 / 请求级预算 / 信任标注 / 段清单]
  MEM[memory: 候选段 + trust] --> ASM
  RAG[RAG: 候选段 + source/time/version] --> ASM
  CP[Compaction / Offload] --> ASM
  ASM --> SEG[(core/contextseg<br/>Segment / Provenance — L2)]
  ASM -->|不可信段入场时 AddTaint| ST[core/state 污点]
  ASM -->|段清单与 hash，默认不含正文| OBS[core/observe]
  BU --> TL[tools.Dispatcher<br/>默认策略兜底，宿主可整体替换<br/>污点 Ask 为内核不变量<br/>授权决策写审计]
  TL -->|租约令牌经 ctx| DUR[core/durable]
  WF --> DUR
  DUR --> LS[leasestore + fencing]
```

### 13.2 模块边界

| 模块 | 负责 | 不负责 |
|---|---|---|
| `core/contextseg`（L2，新增，或并入 interfaces） | 段契约 `Segment{Kind,Source,Trust,Version,Tokens,Content}`、Provenance | 装配逻辑、存储 |
| `builder/contextpolicy` | 装配器、请求级预算、压缩、落盘、段清单 | 检索实现、记忆存储 |
| memory / RAG | 产出候选段与选取理由 | 最终排序与预算 |
| tools.Dispatcher | 工具治理、污点吸收、授权审计 | 上下文内容 |
| multiagent | 拓扑与成员隔离声明 | 权限计算（复用 `IsolateMember`） |
| core/durable | 意图、回放、fencing 契约 | 外部副作用的撤销 |

### 13.3 明确不做

- 不新建独立的「上下文框架层」。
- 不合并 management 与 durable 的重试机制，不新增统一的 Runtime 接口：两者层级不同，合并收益小于破坏依赖方向的代价。
- 本仓不实现 RAG 的切块、嵌入、索引。
- 不在 Context 层写死租户字段或 SQL。租户断言只比较宿主提供的值。

---

## 14. Gap Analysis

| 领域 | 当前状态 | 主要问题 | 风险等级 | 建议 |
|---|---|---|---|---|
| 上下文信任隔离 | 部分实现 | 低信任内容以 user 角色注入，和用户请求拼成一条消息 | P0（R0-1 已复现） | 证据放独立临时段并转义；带外 Trust |
| 污点入口 | 部分实现 | 检索、记忆、AdditionalContext 不产生污点 | P0（R0-1 已复现检索、记忆两项） | 入场时 AddTaint |
| 会话历史纯度 | 部分实现 | 检索证据写入会话历史 | P1 | 请求时追加，不入历史 |
| 上下文模型 | 未实现 | 前缀即协议，用户输入可伪造（健壮性） | P2 | 消息带外 Kind/Trust |
| 上下文预算 | 未实现 | 各来源各自截断，token 靠估算，超窗口事后补救 | P1 | 请求级预算，必需段溢出时报错 |
| 摘要与记忆保真 | 部分实现 | 洗白不可信内容，多轮摘要衰减 | P1 | 带来源的结构化摘要，记忆记录 trust |
| 租户传播 | 部分实现 | 上下文侧不强制 | P1 | 装配期断言 |
| Dispatcher 兜底策略 | 已实现（过宽） | 未配 Authorization 时高危、非只读工具直接执行 | P1 | 兜底改为高危、非只读工具产生 Ask；宿主策略整体替换兜底 |
| 裸工具治理 | 部分实现 | 元数据为空 | P1 | 默认按高危、不可信处理 |
| 拓扑权限隔离 | 部分实现 | 图成员不收窄权限 | P1 | 成员必须显式声明 |
| 授权审计 | 部分实现 | 决策缺 PolicyID、版本、原因 | P1 | 不可变审计事件，参数只记 hash |
| Shell 沙箱 | 部分实现 | 参数不受限 | P1 | argv 模板，容器执行器接口 |
| Durable fencing | 已实现（存储层） | 不覆盖外部副作用；Store 对 fencing 只是 MAY | P1 | 令牌经 ctx 下发；Store 声明能力位 |
| 回合上限 | 未实现 | 回合默认不设上限 | P2 | 有界默认值 |
| 计划与验收 | 已实现，无调用方 | PlanExecutor、计划平面、`ExternalAcceptanceProbe` 在本仓和下游都没有生产调用方 | P2 | 删除（R2-5） |
| 来源追溯 | 部分实现 | 检索没有时间、版本，不去重 | P2 | 候选段带 provenance |
| 请求可复原 | 未实现 | 无法复原发给模型的请求体 | P2 | 段清单写入 observe |
| Agent 实例会话模型 | 部分实现 | 契约不明：跨会话复用实例会串状态和污点；并发调用隐性排队 | P2 | 实例绑定单会话，忙时报错（R1-7） |
| 测试基础设施 | 部分实现 | 无 goleak；fuzz 少；没有对抗测试 | P2 | 见 T1–T21（T13 作废） |
| 状态词汇 | 部分实现 | 各对象状态词分散 | P2 | 映射表 |
| RAG 过滤 | 部分实现 | contrib 部分检索器不支持 Filter | P2 | contrib 补齐 Filter，本仓加合约测试 |
| 命名 | — | Runtime 同名不同义 | P3 | 改名时一起处理 |

---

## 15. Prioritized Roadmap

排序依据：先堵能被利用的信任链，再补数据模型，然后是预算与可观测性，最后是工程卫生。每一项都先写失败的测试，再改实现；重构时同一个提交内替换所有调用方，不保留兼容层，并在 CHANGELOG 中记录破坏性变更。

例外：R2-5 虽列在 P2，须先于 P1 的 R1-1 或与它同批落地，两者共用一次 schema 版本升级。

### P0

#### R0-1 上下文信任链对抗测试（只加测试）
- **目标**：把 CE-1、CE-2、CE-3、G-1 从静态推断变成可复现的失败用例。
- **当前问题**：这几条结论目前只有静态源码证据。
- **影响模块**：`builder`、`builder/contextpolicy`、`tools`。
- **修改范围**：只新增测试文件，约 4–6 个用例。
- **前置依赖**：无。
- **风险**：低。CE-1、G-1 暂定 P0，以这里的用例为准：推断被证伪时相应项降级。
- **验收**：T1–T4 在当前 master 上按预期失败（或被证伪）；T5 描述改后行为，标「需先改行为」，随 R0-2 落地。
- **建议测试**：T1、T2、T3、T4、T5。
- **状态（2026-12-18）**：已完成，测试在分支 `test/r0-1-context-trust` 上，未提交。新增 `builder/context_trust_test.go`（T1–T3），在 `builder/contextpolicy/compaction_test.go` 末尾追加 T4。T1 锚点项被证伪，其余用例都因目标缺陷失败，失败原因已逐项核对；CE-1、CE-2、G-1 的等级维持不变。T2 每个子用例先断言注入文本确实进入了请求，排除「没注入所以没污点」的假阴性。这些用例是故意失败的，不能单独合入 master，要和 R0-2（T1–T3）、R1-1（T4）一起落地。测试经独立 agent 复审，修订情况见 17 章。

#### R0-2 检索证据隔离，不可信入口加污点
- **目标**：证据不再和用户请求拼接，不再入历史；检索、记忆召回、AdditionalContext 入场时产生污点；AdditionalContext 改为 tool 角色（17 章 Q4）。
- **AdditionalContext 的落法**：tool 消息在各 provider 上都必须带与本轮 tool_call 对应的 `ToolCallID`，单独追加一条无 ID 的 tool 消息不合法（`builder/tool_events.go:351` 注释只说 assistant→tool→user 序列在各 provider 上合法；选 user 角色是为了绕开 tool 消息必须带 ID 这一点，属【推断】）。因此改为把每次调用的 `output.AdditionalContext` 并入该调用自己的 tool 结果消息（`:324`），用分隔段与工具正文区分，删除 `:351-354` 的 user 消息分支。由多个调用的钩子各自附加的内容，各自落在对应调用的结果里。
- **选 tool 角色的理由**：附加内容来自该次工具调用的钩子链，和调用结果同等信任；并入 tool 消息后，角色语义和 tool-context 污点一致。它不是伪造锚点的通道（见 5.10）。
- **并入后的交互点**：
  - offload 按 `{"context_result"` 前缀识别落盘引用（`builder/contextpolicy/offload.go:162-164`），附加段必须放在工具正文之后，不能破坏这个前缀；落盘时附加段随正文一起计算长度。
  - return_direct 路径（`tool_events.go:240` 判定，`:336-347` 生成答案）把工具结果直接作为最终答案，附加段不得进入答案。
  - 更新 `interfaces/tool.go:235` 与 PostDecision 的 godoc，写明附加内容落在对应调用的 tool 结果里。
- **检索证据的重放**：检索在会话轮次之前实时执行（`events.go:190-198`），不留快照。改为仿照记忆召回：召回快照用的是 durable 操作记录（`builder/memory_recall.go:33-50` 的 `memory/recall`，经 `journaled`，`loop_hooks.go:245`），不是会话日志事件。证据同样用 durable 操作 `retrieval/context` 记录，检索移到 `openSessionTurn` 之后，重放时读记录而不重新检索。证据只追加在发给模型的请求里，不进 `loop.messages`、会话日志和派生历史，renderTurn 也读不到（见 CE-2）。记录里是租户过滤后的文档正文，保留期和删除跟随 durable store（与 CE-6、R1-6 一并处理）。详细设计见 `docs/design/CONTEXT_TRUST_R0_2.md`。
- **污点的打入时机**：检索在 `openSessionTurn` 之前执行，而恢复会话状态时 `json.Unmarshal` 会整体替换污点集（`session_log.go:55`，`core/state/planes.go:914-916`）。在检索处直接 `AddTaint` 会在新实例恢复已有会话、失败轮次回滚到 `stateBase`（`session_log.go:43-46`）时被抹掉。做法：检索时只记下是否有内容，在 `openSessionTurn` 之后再打污点。不能照搬 `session_log.go:58-60`：那段只在走到 `Unmarshal` 时执行，未开 `SessionState`（`:33-35`）和同会话同 seq（`:40-42`）都提前返回；外层污点另由 `configurable_agent.go:73` 在开始时继承。T21 要覆盖这两个提前返回分支。
- **证据与 intent**：证据拼进 user 消息（`tool_events.go:50-52`）后，`recallIntent` 和 `durable_turn.go:219` 都对含证据的消息计算 intent，所以现状下崩溃重放时检索结果一变就会意图不一致。快照落地后，重放读快照，intent 不再依赖实时检索结果。
- **长期记忆**：证据移出用户消息后，memory worker 的 renderTurn（`memory/worker.go:1008-1040`）不再看到它。
- **当前问题**：CE-1、CE-2、G-1。
- **影响模块**：`builder/tool_events.go`、`builder/retrieval.go`、`builder/memory_recall.go`、`builder/loop_hooks.go`、`core/state`（复用 `AddTaint`）。
- **修改范围**：中等，builder 内约 5 个文件。
- **前置依赖**：R0-1。
- **风险**：中。污点会让原本无审批的写工具进入审批，属于行为变化，维护者已接受（17 章 Q2），要在 CHANGELOG 中说明。【事实】污点只增不减，并随 `UnifiedState` 序列化（`core/state/planes.go:867`），同一会话后续轮次一直带着。默认全开时，接了 RAG 或记忆的 Agent 读过一次内容后，之后每个非只读工具都要审批，没配 Approver 就拒绝。因此只在确实返回了文档或召回内容时才打污点，空结果不打；污点跨轮保留写进 CHANGELOG 和 EXECUTION_CONTRACT，用 T21 固定。例外：失败轮次回滚到 `stateBase` 会丢掉该轮新增的污点，实施时要确认该轮内容也不会进入后续上下文，否则污点要一并保留。
- **配置**：在 `builder.Spec` 的 `ContextConfig`（`builder/config_options.go:132`）上按来源声明（retrieval、memory、tool-context）是否打污点，默认全开，宿主逐个关闭；不做全局总开关。
- **验收**：R0-1 的用例（T1–T3）全部通过，T1 的断言先按选定的隔离格式改写；renderTurn 的抽取输入不含证据头；现有测试全部通过；`go test -race` 通过。
- **建议测试**：T1–T3、T5、T21，外加「只读工具不受污点影响」的回归用例，以及按来源开关的表驱动用例（每个来源单独关闭时，只有该来源不产生污点）。

### P1

#### R1-1 消息带外 Kind/Trust，替换前缀判断
- **目标**：消除 CE-3，为装配器打基础。
- **当前问题**：`IsAnchor/IsSummary/c.isSummary/deriveHistory/offload parse` 与 memory worker 的 renderTurn（`memory/worker.go:1022`）都靠前缀识别；`recallIntent`（`memory_recall.go:87-100`）按全文相等匹配，改用 Kind 后一并替换。
- **影响模块**：`llm`（Message）或新增 `core/contextseg`、`core/session`（MessageData、Recorder.Sync、sameMessageFields、applyDerivedEvent、schema 版本事件）、`builder/contextpolicy`、`builder`、`memory`。
- **修改范围**：中到大，跨包破坏性变更，需要打 breaking-change 标签。
- **前置依赖**：R0-2；R2-5 须先于或同批落地（schema 版本只升一次）。
- **风险**：中。会话日志里已持久化的旧消息没有元数据。维护者决定直接不认旧格式（17 章 Q3）。普通对话消息本来就没有特殊 Kind，逐条检查分不出新旧，所以靠会话日志的 schema 版本判定：版本缺失或低于当前版本时，恢复直接返回明确错误，不按前缀推断，也不静默当普通消息处理。【事实】这个版本目前不存在：`core/session/file.go:29` 的 `fileVersion` 只是 FileStore 的文件头，`session.Event` 和 `Store` 接口都没有版本字段。【建议】新增，由 builder 在会话第一条事件里写入 schema 版本，所有 Store 实现都适用，不复用 `fileVersion`。Kind 只在框架内部使用：`llm.Message.Kind` 标 `json:"-"`，持久化放在 `session.MessageData` 的同级字段里（`core/session/event.go:73-76`）。这样 provider 序列化（各 provider 逐字段转换：`openai_stream.go:59`、`anthropic.go:130`、`gemini_native.go:38`）和 intent 哈希（对整个请求做 JSON：`model_call.go:470-478`、`durable_turn.go:218-228`）都看不到 Kind，会话恢复时又能从 `MessageData` 取回。要同步改的位置：`core/session/recorder.go:165-216` 的 `Sync` 构造 `MessageData` 时复制 Kind；`core/session/event.go:167`、`:174` 的 `applyDerivedEvent` 还原时写回 Kind；`recorder.go:256-281` 的 `sameMessageFields` 加入 Kind 比较，否则只改 Kind 的消息不会触发 rewrite（`json:"-"` 也让 `:261` 的 JSON 回退比较看不到它）。升级前在途会话无法恢复，CHANGELOG 要写明。
- **验收**：上面列出的判断点全部改用 Kind，前缀只用于展示（前缀常量仍会留在渲染代码里，不以 grep 计数为准）；T4 通过；无版本标记的旧日志恢复时返回错误；同一请求加 Kind 前后，provider 请求体和 intent 哈希不变。
- **建议测试**：T4；会话恢复后 Kind 保持不变；只改 Kind 的消息触发 rewrite；旧格式日志（无 schema 版本）恢复失败并返回预期错误类型；请求体与 intent 哈希的前后对比。

#### R1-2 收紧 Dispatcher 兜底策略，宿主策略整体替换
- **目标**：消除 G-2，并落实维护者决定：默认策略只作兜底，策略完全由宿主负责。
- **影响模块**：`tools/dispatcher_admission.go`（Authorization 为空的分支）、`tools/dispatcher.go`（导出兜底策略），以及依赖「未配策略即放行」的 examples、测试和下游。
- **修改范围**：小。不改构造签名。
- **前置依赖**：无，可与 R0-2 并行。
- **风险**：中。未配策略、也没配 Pipeline 的下游调用高危工具会从放行变成拒绝，属于行为层面的破坏性变更，需记入 CHANGELOG，并用临时 go.work 跑下游测试确认受影响范围。
- **验收**：T7 通过；examples 运行结果与改动前一致，或已显式配置策略。
- **建议测试**：T7（表驱动：只读低危、非只读、DangerHigh 三类工具 × 无策略无 Pipeline、无策略有 Pipeline、宿主策略放行、宿主策略拒绝）。

#### R1-3 记忆与摘要保留信任来源
- **目标**：消除 CE-5 / M1。
- **影响模块**：memory worker、`memory.Record.Sources`、`memory/recall.go`、`contextpolicy/compaction.go`。
- **修改范围**：中等。memory 属于 experimental 包，允许变更。
- **前置依赖**：R0-2（污点入口）、R1-1（Trust 元数据）。
- **风险**：中。需要升级记忆存储格式，并配一个新版本的样本文件。
- **验收**：T6 通过；召回低信任记录后，本次运行被污点。
- **建议测试**：T6，以及摘要输入含污点时，摘要输出带标记。

#### R1-4 授权决策审计
- **目标**：消除 G-5。
- **影响模块**：`tools/dispatcher_admission.go`、`core/observe`。
- **修改范围**：小到中。
- **前置依赖**：无。
- **风险**：低。要注意不把参数原文写进审计。
- **验收**：T11 通过。
- **建议测试**：T11。

#### R1-5 拓扑成员显式隔离；裸工具默认元数据
- **目标**：消除 D1 和 G-3。
- **影响模块**：`multiagent/{sequential,parallel,router,loop,isolated_step}.go`、`tools/ungoverned.go`、`interfaces.DescribeTool`（同时改变 Dispatcher 注册路径，`tools/dispatcher.go:240`）。
- **修改范围**：中等，破坏性变更。
- **前置依赖**：无。
- **风险**：中。下游的拓扑构造代码需要改。
- **验收**：T8、T12 通过；IsolatedStep 可以包装并行步骤。
- **建议测试**：T8、T12；补一个 Dispatcher 注册未描述工具的用例。

#### R1-6 租户断言
- **目标**：消除 CE-6。
- **影响模块**：`builder/retrieval.go`、`builder/memory_recall.go`。
- **修改范围**：小。只比较宿主提供的值，不写死字段。
- **前置依赖**：无。
- **风险**：低。
- **验收**：Filter 或命名空间与 Principal 的租户不一致时报错。
- **建议测试**：T18（表驱动的租户一致性用例）。

#### R1-7 Agent 实例一会话一绑定，忙时报错
- **目标**：消除 B3，落实维护者决定（17 章 Q5）。
- **影响模块**：`builder/execution_gate.go`、`builder/session_log.go`、`builder/configurable_agent.go`，`CHANGELOG.md`、`docs/guides/EXECUTION_CONTRACT.md`（中英文同步）及相关 godoc。
- **修改范围**：小到中。
  - 首次执行时绑定会话 id（ctx 优先，其次配置；都为空时绑定空 id），之后 id 不同返回冲突类错误，无论 `SessionState` 是否开启；先绑定空 id、之后 ctx 带上会话 id 同样算换会话。
  - `beginExecution` 改为非阻塞取门，门被占用时立即返回忙错误，不再排队消耗 Timeout。
  - 删除 `restoreSessionState` 中按会话切换恢复的分支（`initialState` 回退与 `stateSession` 切换）；`SessionState` 只保留「同一会话在新实例上从日志恢复」。
- **前置依赖**：无。
- **风险**：中。破坏性变更：先后复用同一实例跑多个会话、或依赖排队的调用方会开始报错。按零兼容原则直接替换，打 breaking-change 标签；改动前用临时 go.work 对比 goagent-contrib、goagent-harness、goagent-examples 的编译与测试。
- **验收**：T16、T17 通过；`TestSessionStateFollowsSession` 改写为断言换会话报错；下游对比无新增失败。
- **建议测试**：T16、T17（表驱动：`SessionState` 开/关 × 同会话/换会话）。

### P2

#### R2-1 请求段清单写入 observe
- **目标**：消除 CE-8，为预算提供数据。
- **影响模块**：`builder` 的 `buildModelReq`、`core/observe`。
- **修改范围**：小到中。
- **前置依赖**：R1-1。
- **风险**：隐私泄露。默认只记类型、来源、token 估算和 hash；正文需宿主显式开启。
- **脱敏钩子（维护者已确认需要，17 章 Q8）**：宿主开启正文记录时必须同时提供脱敏函数，签名为按段输入、输出脱敏后正文；开启正文却没有脱敏函数时构造期报错。框架不内置脱敏规则（规则属于宿主业务）。脱敏函数出错时该段只记 hash，不回退到原文。
- **验收**：每次模型请求有一条段清单事件，各段 hash 能和请求体对上；开启正文时记录的是脱敏后的内容。
- **建议测试**：T20：段清单完整性；默认不含正文；开启正文但未提供脱敏函数时构造失败；脱敏函数报错时只记 hash。

#### R2-2 请求级上下文预算
- **目标**：消除 CE-4。
- **影响模块**：`builder/contextpolicy`（装配器）、`llm` 模型元数据。
- **修改范围**：中到大。
- **前置依赖**：R2-1。
- **风险**：中。截断策略改变会影响回答质量，需要用真实中文数据和 UUID 数据做基准，不能用合成的重复数据。
- **验收**：T10 通过；必需段溢出时返回明确错误。
- **建议测试**：T10（属性测试）、估算误差基准。

#### R2-3 Durable fencing 契约
- **目标**：消除 C1 和 C2。
- **影响模块**：`core/durable`（Store 能力位、ctx 令牌）及其多实例调用方。`workflow/plan.go` 随 R2-5 删除，不再涉及。
- **修改范围**：中等。
- **前置依赖**：无。
- **风险**：中。contrib 的 `durable/pgstore`、`durable/gormstore` 要同步声明能力位（SQL 层已校验令牌，见 C3）；令牌下发要同时覆盖快照写入与会话日志追加两条路径（见 C1）。
- **验收**：Store 不支持 fencing 且未声明单实例时，多实例执行入口构造失败；工具能从 ctx 读到令牌。
- **建议测试**：T19：能力位的表驱动测试；租约丢失后令牌失效。

#### R2-4 回合设上限
- **目标**：消除 B2。原先的计划规模上限（E1、T13）随 R2-5 作废。
- **影响模块**：`builder/execution_gate.go`、`builder/config_options.go`。
- **修改范围**：小。
- **前置依赖**：R2-5（硬前置：先删计划路径，上限只剩回合一处）。
- **风险**：低到中。改变默认值是行为变更。
- **验收**：默认回合数达到上限后停止，停止原因可观测。
- **建议测试**：回合上限的表驱动测试。

#### R2-5 删除无调用方的导出 API
- **目标**：落实维护者决定（17 章 Q7 及追加决定），去掉没有调用方的公开能力，缩小 R2-3、R2-4 的改动面。
- **删除范围**：
  - `workflow/plan.go` 的 `PlanExecutor`、`NewPlanExecutor`、`PlanConfig`、`Replanner`、`StepExecutor`/`StepExecutorFunc`/`StepOutput`、`StepFailure` 等只为它服务的类型，及其测试。
  - `builder/plan_step.go` 的 `NewPlanStepExecutor` 及测试。
  - `multiagent.RouteHandoff` 与只为它服务的 `RolePolicy`；`HandoffPacket` 被 `HandoffTools` 使用（`multiagent/handoff_tools.go:89-122`），保留。
  - `multiagent/adversarial.go` 整个文件及测试，`multiagent/doc.go` 中的相应描述。
  - `core/state` 的计划平面：`PlanWorkspace`、`PlanStep`、`SetSteps`、`Replan`、`ReplanScope`、`ReviewRecord`、`StepStatus`、`StepNeedsReview`、`normalizeSteps`、`restoreWorkspace`、`UnifiedState.Workspace` 字段（后三个类型只在 `core/state/planes.go` 和 `workflow/plan.go` 使用），以及 `builder/builder.go:187` 对 `Workspace` 的检查。
  - `GoalAnchor.RequiredWrites` 字段及 `multiagent/handoff.go:77` 对它的克隆。`GoalAnchor`、`Mechanical`、`NewUnifiedState` 保留（examples 在用）。
  - `interfaces.ExternalAcceptanceProbe`（`interfaces/probe.go`）。
  - 引用它们的文档，按符号 grep 全量清理（archive 目录和 CHANGELOG 历史条目除外）。已知范围：`README.md:267`、`README_CN.md:265`；`builder/README*.md`、`workflow/README*.md`、`core/state/README*.md`；`docs/guides/EXECUTION_GOVERNANCE*.md`、`docs/guides/MULTI_AGENT_PATTERNS*.md`；`docs/architecture/` 下的 `overview`、`ARCHITECTURE`、`CAPABILITY_TOPOLOGY_SEPARATION`、`CODE_READING_GUIDE_CN`、`current-state`、`dependency-graph`、`adr/0001-agent-architecture-evolution`；`docs/design/` 下的 `TASK_WORKSPACE`、`GOAGENT_POSITIONING`、`PHASE4_CLEANUP_ASSESSMENT`、`V1_API_CONTRACTION_PLAN`；`.agents/skills/durable-execution-and-workflows/SKILL.md`；`multiagent/doc.go`。
  - `docs/design/GOAGENT_POSITIONING.md:142,164,168` 承诺 goagent 提供 `ExternalAcceptanceProbe` 及其在 Builder 终态、Workflow 提交门的调用点，并计划让 harness 的 `verify-before-stop` 实现它。这与本次删除直接冲突，要改写这段定位（harness 的 `preset/verifystop.go` 现在不引用该接口）。
- **已核实**：上述计划平面、`RequiredWrites`、`ExternalAcceptanceProbe` 在本仓和下游都只服务于 PlanExecutor（见第 8 章）。
- **前置依赖**：无。是 R2-4 的硬前置。虽列在 P2，须先于 R1-1 或与它同批落地：两者都改变会话日志里的序列化格式，schema 版本只升一次。
- **风险**：中。破坏性变更，记入 CHANGELOG，打 breaking-change 标签，`check_api_compat.sh` 用 `ALLOW_BREAKING=1`。`UnifiedState` 的序列化格式随之变化（不再有计划工作区），旧会话日志不兼容，与 R1-1 共用同一个 schema 版本号，只升一次。下游（含 knowledge-assistant）已核实 0 处使用，见第 8 章。
- **验收**：全仓 `go build ./...`、`go vet ./...`、`go test -race ./...` 通过；`verify_imports.sh` 0 findings；临时 go.work 下 contrib、harness、examples 编译与测试无新增失败；非 archive 文档中不再出现被删标识符。
- **建议测试**：不新增测试；以全仓与下游编译、测试作为回归。

### P3

#### R3-1 Shell 参数级约束
- **目标**：消除 G-4。
- **影响模块**：`tools/shell`、`tools/policy`。
- **修改范围**：中等。
- **前置依赖**：无。
- **风险**：低。
- **验收**：T15 通过；白名单含危险程序时，构造期发出告警。
- **建议测试**：T15，外加对 argv 模板的 fuzz。

#### R3-2 检索 provenance
- **目标**：消除 CE-7。
- **影响模块**：`interfaces` 检索结果、`builder/retrieval.go`、contrib/retrieval。
- **修改范围**：中等，跨仓库。
- **前置依赖**：R1-1。
- **风险**：低。
- **验收**：每个检索段都有 source、时间、版本；按 ID 去重。
- **建议测试**：去重用例；过期文档由宿主过滤器剔除。

### P4

#### R4-1 测试基础设施
- **目标**：把第 12 章的工程类缺口补上。
- **影响模块**：streaming、leasestore、outbox、mcp/remote、a2a/remote 的测试包，`interfaces/authority_test.go`，`tools/policy`。
- **修改范围**：只改测试。
- **前置依赖**：无。
- **风险**：goleak 可能暴露出现有的泄漏，需要逐个修复。
- **验收**：T9、T14 通过；policy 和 argv 有 fuzz 目标。
- **建议测试**：T9、T14、fuzz。

### P5

#### R5-1 命名与状态映射，HandoffPacket 大小上限，ctx 历史改显式参数
- **目标**：处理 B1、P3 命名、A1（含原 CE-9），以及 HandoffPacket 的大小上限。
- **影响模块**：management、revision、multiagent/handoff.go、builder/events.go。
- **修改范围**：小。
- **前置依赖**：R2-2（历史参数由装配器持有）。
- **风险**：低。
- **验收**：`historyKey` 删除；HandoffPacket 超限时被拒。
- **建议测试**：HandoffPacket 尺寸用例。

---

## 16. Final Architecture Decisions

| 类别 | 决定 |
|---|---|
| **保留** | 8 层导入分层与检查器；Dispatcher 两层授权且失败时关闭；`BindAuthority`/`IsolateMember` 只能收窄；durable 的意图优先、回放校验与 leasestore fencing；Worker 事务内所有权校验；Memory 的时间模型、级联遗忘与 `Snapshot/Hydrate/ExplainSnapshot`；Offload 引用与 run scope 绑定；HTTP SSRF 按拨号 IP 检查；HandoffPacket 不带父对话原文 |
| **重构** | 检索证据注入方式（R0-2）；前缀协议改成带外元数据（R1-1）；Dispatcher 兜底策略（R1-2，默认只兜底，宿主策略整体替换）；拓扑成员隔离声明（R1-5）；裸工具默认元数据（R1-5）；记忆与摘要的信任来源（R1-3）；Agent 实例改为一会话一绑定、忙时报错，删除会话切换恢复（R1-7）；AdditionalContext 并入对应调用的 tool 结果（R0-2）；污点按来源配置（R0-2） |
| **新增** | 很薄的段契约 `core/contextseg`（L2）；`contextpolicy` 中的装配器与请求级预算；请求段清单事件；授权审计事件；Store 的 fencing 能力位；回合默认上限（R2-4）；会话日志 schema 版本事件（R1-1）；检索证据的 durable 快照（R0-2，复用 `journaled`，不新增会话事件类型）；上下文侧租户断言（R1-6）；Shell 参数级策略（R3-1）；可观测性脱敏钩子（R2-1） |
| **删除** | `workflow.PlanExecutor` 及相关类型、`builder.NewPlanStepExecutor`、`multiagent.RouteHandoff`/`RolePolicy`、`multiagent.NewAdversarialReview` 及相关类型；`core/state` 计划平面、`GoalAnchor.RequiredWrites`、`interfaces.ExternalAcceptanceProbe`（R2-5）。本仓不再提供规划、反思与验收能力；`GoalAnchor.AcceptanceCriteria`、`HandoffPacket.AcceptanceChecks` 只作为数据字段保留，不提供执行验收的接口 |
| **不建议新增** | 独立的上下文框架层；统一的 Runtime 接口；合并 management 与 durable 的重试；本仓内的 RAG 实现；为对齐其他框架而做的计划编译器；真实 tokenizer 依赖（先用段清单数据评估估算误差，再决定） |
| **延后实施** | 全局 kill switch（先确认需求）；容器执行器（接口留位，实现放 contrib）；检索 provenance 跨仓库改造（R3-2）；钩子机制三套并存的合并（需先逐一比对） |

---

## 17. Open Questions

1. ~~**默认无门是否是有意设计？**~~ **已决（2026-12-18）**：有默认策略，但只作兜底；策略必须能完全由宿主负责。据此 G-2、R1-2、T7 改为「收紧兜底 + 宿主策略整体替换」，不做构造期报错。
   - 追问：污点 Ask 不论宿主策略如何都会触发（`tools/dispatcher_admission.go:195-198`），源码注释（`:189`）写明「授权提供方放行也不能取消它」，可见现状是有意作为内核不变量。**已决（2026-12-18）**：维护者确认污点 Ask 保持内核不变量，宿主策略不能取消它，R1-2 不增加宿主接管点。
2. ~~**污点影响面。**~~ **已决（2026-12-18）**：接受「读完检索或记忆内容后调用写工具要审批」的行为变化；是否打污点按来源配置，默认全开。已同步到 G-1、R0-2。
3. ~~**会话日志里的旧消息。**~~ **已决（2026-12-18）**：直接不认旧格式，不做迁移或推断。复审后的落法：靠会话日志的 schema 版本判定新旧，版本缺失时恢复直接报错（逐条检查 Kind 分不出新旧）。该版本是新增项，由 builder 写进会话第一条事件，与 R2-5 共用一个版本号。已同步到 R1-1。
4. ~~**AdditionalContext 的语义。**~~ **已决（2026-12-18）**：改为 tool 角色。因 tool 消息必须带对应 ToolCallID，做法是并入产生它的那次调用的 tool 结果消息。已同步到 R0-2、T5。
5. ~~**`ConfigurableAgent` 的并发约定。**~~ **已决（2026-12-18）**：一个实例终身只绑定一个会话，换会话报错；忙时直接报错，不排队。依据是本仓与下游均为每会话新建实例、构建成本低。已同步到 B3、R1-7、T16、T17。
6. ~~**contrib 和 harness 是否纳入下一轮审计？**~~ **已决（2026-12-18）**：纳入。下一轮重点：RAG 的 Filter 与租户支持（关联 CE-6、R3-2）、数据库 Store 的 fencing 实现（关联 C2、R2-3）、harness 侧模型生成计划的校验（本仓计划路径随 R2-5 删除，E1 作废）。
7. ~~**没有生产调用方的导出 API。**~~ **已决（2026-12-18）**：本地所有下游都没有调用方（见第 8 章），删除。范围含 `builder.NewPlanStepExecutor` 与只为它们服务的类型；`HandoffPacket` 仍被 HandoffTools 使用，保留。已同步到 R2-5、第 16 章。knowledge-assistant 已核实未使用。
   - 追加决定（2026-12-18）：`core/state` 计划平面、`GoalAnchor.RequiredWrites`、`interfaces.ExternalAcceptanceProbe` 一并删除；E1、T13 作废，反思与验收能力不再提供。已同步到第 7、8 章、R2-4、R2-5、第 16 章。
8. ~~**请求体记录的隐私边界。**~~ **已决（2026-12-18）**：需要脱敏钩子。默认只记 hash；正文仅在宿主显式开启并提供脱敏函数时记录。已同步到 R2-1。

### 复审修订（2026-12-18）

独立 agent 复审后，经源码核实做了以下修订：

- CE-3 降为 P2：AdditionalContext 带固定前缀，伪造锚点和摘要的只有用户输入，属健壮性问题。
- B3 降为 P2：目前没有触发路径，属契约问题。R1-7 补上「先绑定空 id、后带会话 id」的情形。
- CE-1、G-1 标为「P0（待 R0-1 验证）」。
- R0-2 补上检索证据快照与重放、renderTurn 抽取、污点跨轮保留和空结果不打污点、AdditionalContext 并入 tool 消息后的交互点（offload 前缀、return_direct、godoc）。
- R1-1 的旧格式判定改用会话日志 schema 版本；写明 Kind 不进入 provider 序列化、不改 intent 哈希；验收不再以 grep 计数为准。
- 裸工具矩阵更正为「结果标了 untrusted 时吸收污点」；D1 改为「沿用父级 AuthorityScope，图编排不提供收窄」；目标架构图的 Dispatcher 改为兜底加宿主替换。
- CE-9 并入 A1；补 T18–T21；修正测试计数、offload 路径，补 `c.isSummary` 自定义前缀。
- 复审中两处意见未采纳：`compaction.go:372` 确实是 IsSummary 的合并点，原引用正确；验收接口的真名是 `ExternalAcceptanceProbe`。

第二轮复审（同日）的意见经源码核实后全部采纳：
- R0-2 写明检索污点在 `openSessionTurn` 之后打入，避免恢复会话状态时被整体替换；T21 增加「新实例恢复已有会话」用例；风险栏补记失败轮次回滚会丢该轮污点。
- 证据快照与验收不再矛盾：快照用独立事件类型，验收改为 user 消息和派生历史中不含证据；补记快照的保留期问题。
- R1-1 写明 schema 版本是新增项，写在会话第一条事件里；Kind 用 `json:"-"` 加 `MessageData` 同级字段，同时满足不进 intent 哈希和恢复后保持。
- R2-5 须先于或与 R1-1 同批落地，schema 版本只升一次。
- 若干行号与措辞修正：`tool_events.go:176`/`:458`、`:351`、`:336-347`，`compaction.go:475-483`，`HandoffPacket` 的调用方说明，成熟度用词，第 16 章补齐路线图新增项，CE-5 补充截断影响。

第三轮复审（同日）的意见经源码核实后全部采纳：
- R1-1 补列 Kind 方案要同步改的位置（`Recorder.Sync`、`sameMessageFields`、`applyDerivedEvent`），加「只改 Kind 触发 rewrite」测试；intent 编码和 provider 消息转换的引用改到实际位置。
- G-3、R1-5 写明未描述工具的空元数据也影响 Dispatcher 注册路径，验收和测试覆盖两条路径。
- R0-2 写明证据当前进入 intent，快照落地后重放不再依赖实时检索；污点时机不照搬 `session_log.go:58-60`，T21 覆盖两个提前返回分支。
- T5 改标「需先改行为」，R0-1 验收只针对 T1–T4；路线图开头注明 R2-5 先于 R1-1；若干路径与行号修正（`execution_gate.go:57-73`、T4 的 `:144`、测试文件全路径、goagent-examples 路径）。

第四轮补核（同日）：重跑 `go test -race -count=1 ./...`，80 个包 ok、22 个无测试、0 FAIL、无 DATA RACE，与基线一致；拓扑成员隔离（D1）和删除符号在本仓的代码调用面与报告一致。据此修订：
- knowledge-assistant 位于 goagent-examples 内，已核实 0 处使用，去掉「未核实」；第 8 章补记各下游仓库 HEAD，注明 wechat-account 结论只对当前工作区成立。
- R2-5 文档清理改为按符号全量 grep，列出已知文件；指出 `GOAGENT_POSITIONING.md` 对 `ExternalAcceptanceProbe` 的承诺与删除冲突；删除范围补 `ReviewRecord`、`StepStatus`、`StepNeedsReview`。
- G-2 补全 `tools.NewDispatcher` 非测试调用点，并区分是否带 Authorization。
- 测试计数改为 `^func Test` 口径、没有 `TestMain`（原「含 4 个 TestMain」是把 `TestMaintain…` 算了进去）；包规模注明只算本层非测试行数；`withSections`、`EstimateTokens` 的描述与行号修正。

第五轮补核（同日）：读 goagent-contrib 的 durable、memory、retrieval 后端与 goagent-harness 的 planning；在各模块目录以 `GOWORK=off` 运行不依赖外部服务的单测，全部退出码 0，依赖数据库或 Qdrant 的用例跳过；主仓 `go vet` 与 `verify_imports.sh`（0 findings）复跑通过；`check_api_compat.sh` 会执行 `git worktree add`，本轮未运行。随后经维护者同意，在本地临时 Docker 容器上补跑依赖数据库与 Qdrant 的测试，结果写入 C3。据此修订：
- C3 由「证据不足」改为 SQL 层已实现令牌校验，并补入本地真实库的测试结果；后经核对日志，更正 management 两项失败的原因（等待待审批记录超时，不是租约失效）；C1 补上会话日志追加这条 fencing 路径；R2-3 风险写明 contrib 两个后端与两条写路径。
- 修正 `requireOwnerTx` 的描述：事务内只校验 OwnerID。
- 指出 `core/durable/runner.go:73-75` 注释与 storetest 的 `testFencing` 不符。
- RAG 表格改列实现 RequestRetriever 的实际集合，补上未配置 Filter 时不过滤；M3 补上记忆向量后端对非法 namespace 静默返回空。
- harness 的 `state.Plan` 改为准确描述（`planning.Plan`）；`acp/server.go:17` 注明是 Factory 约定而非构造调用。
- 不采纳：测试数量 2977 不改。另 18 个只是函数名含中文，签名都是 `(t *testing.T)`。


R0-1 实施（同日）：按第 15 章 R0-1 加入 T1–T4 对抗测试，并由独立 agent 复审。复审意见的处理：
- 采纳：T2 改为断言审批原因来自污点，并且不吞掉 Invoke 的错误；增加长期记忆召回来源；每个子用例先断言注入文本进入了首个请求。T3 断言检索器只被调用一次，第二轮请求按输入定位，不依赖下标。T4 第二项改为断言用户原话被保留，不要求消息逐字相等。
- 保留并加注释：T1 锚点项在修复前后都不会失败，作为回归用例保留。
- 不采纳：「T1 计数断言绑定了现有格式」。隔离是否生效本身就由分隔符和编号格式决定。master 上真实请求只出现一次、并且在末尾，与格式无关的断言抓不到这个缺陷。改为在 R0-2 验收中要求按新格式重写断言。
- 待补：`Reduce` 合并旧摘要的路径（`compaction.go:372`）没有加用例，列入 T4 缺口。
据此更新：CE-1、CE-2、G-1 标为「R0-1 已复现」，等级不变；CE-1 的锚点伪造从检索路径不成立，只能由用户输入伪造（CE-3）；G-1 的复现范围扩大到长期记忆召回；CE-2 补记一个新发现：检索结果变化后，重放已完成轮次会失败。

**R0-2 设计时的更正（同日）**：核对召回实现后发现，召回快照是 durable 操作记录（`memory/recall`），不是会话日志事件。R0-2 的证据快照改为沿用 durable 操作，不新增会话事件类型；CE-2 验收、R0-2、T3 和第 14 章「新增」一栏已同步。设计见 `docs/design/CONTEXT_TRUST_R0_2.md`。

---

*审计方法：主会话收集基线、运行检查并抽查关键证据；三个只读专项（上下文工程；架构边界、Runtime 与编排；Memory、RAG 与治理）分别独立审计；主会话汇总并裁决分歧。分歧裁决：G-2 由专项的 P0 下调为 P1，理由见 10.2。报告经独立 agent 复审后修订，见 17 章「复审修订」。*
