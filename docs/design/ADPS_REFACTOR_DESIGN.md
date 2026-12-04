# GoAgent 基于 ADPS 架构体系的清袱重构设计方案

状态：提案（评审修订版）　日期：2026-12-03　基线版本：`v0.67.2`（pre-v1.0，以 `scripts/check_api_compat.sh` 输出为准）　路线：主干分阶段清袱重构（放弃历史包袱，稳定包与实验包一律直接破坏，不保留兼容代码）

> 本文对照 ADPS（Agent 设计模式共同体）白皮书 v0.9 及核心工程概念体系，系统梳理 `goagent` 当前代码库的结构性缺失与历史包袱，提出在 `v1.0` 封版前的主干演进式重构设计方案与任务拆解。
>
> **兼容策略（2026-12-03 负责人决定）**：本次重构不保留任何兼容代码——不加 `// Deprecated:`、不留垫片、不设弃用期，旧入口在新契约就位的同一提交内删除。此决定覆盖 [API_STABILITY.md](../API_STABILITY.md) 的弃用期规则，仅适用于本方案范围内的改动。
>
> **评审修订（2026-12-03）**：修正 G3 与能力认证生命周期的混淆、三平面中叙事平面的缺失；拆分 `ToolMetadata.Version` 与持久意图版本（已改代码）；收窄 `ToolMetadata` 的收敛范围；修正 `Offload` final 轮方案；补齐机械状态持久化、审批幂等与主体绑定约束；Phase 2/3 每项任务补验收标准，Phase 4 拆出另行立项。
>
> **差距补充（2026-12-03）**：重新对照白皮书全部模式族，补入代码已核实的缺口——不可信内容污点传播、并行分支结果与部分失败披露、循环停滞与耗尽交接、Hook 灰度档位、G2 跨运行聚合池、M3 台账不变量与待复核状态、记忆信任状态与证据、交接路由约束、C3 评审红旗；修正 `HandoffPacket.Decisions`、写回门禁检查项与记忆状态混用的误读。不纳入与待核实项列于第 6 节。
>
> **定位约束（2026-12-03）**：任务归属以 [GOAGENT_POSITIONING.md](GOAGENT_POSITIONING.md) 为准。据此：评测运行器移出内核（harness `eval`）；T2.10 只留机制，判定规则归 harness `loop-detect`；T3.3 以单 Agent 基线为前置；G3 档位记录归 harness。

---

## 1. 背景与现状诊断

### 1.1 应当保留的高价值核心资产

`goagent` 在执行内核与工程可靠性底座方面已经积累了显著优势，重构必须完整复用这些已验证的底层能力，避免重复踩坑：

| 模块 | 核心资产 | 说明 |
| :--- | :--- | :--- |
| `core/durable` | 显式持久操作日志、Intent+Version 校验、`AwaitInput`、`leasestore` | 崩溃恢复与跨进程暂停/恢复的基础设施扎实 |
| `core/session` | 追加写会话事件日志、`Surface` 区间遮蔽与 `DeriveMessages` | 保证“模型可见即已记录”与无损历史投影 |
| `core/budget` | 根执行预算控制、保守预留、多 Agent 归因树（`AttributionReport`） | 防止重试/并发/子调用突破费用与配额边界 |
| `execution` | `Scope` 统一装配与 `NewGovernedBuilder` 绑定校验 | 强约束运行身份、期限与预算不丢失 |
| `llm/providers` | OpenAI / DeepSeek / Gemini / Anthropic / MiniMax 等流式与工具适配 | 已覆盖推理模型参数改写、思考链切分与自动续传屏蔽 |
| `tools.Dispatcher` | 统一执行路径、Schema 校验、并发/排队闸门、延迟结果回调 `DeferResults` | 工具并发与顺序交付语义清晰 |
| `memory` | 增量状态提交、时序图谱、失效/遗忘物理擦除与派生级联 | 长期记忆存储引擎和回退机制完备 |

### 1.2 代码实测发现的结构性缺失

对照 ADPS“7 个认知功能 × 6 种执行拓扑 + X1–X3 横切工程面 + 6 类工程契约”，`goagent` 当前存在以下核心缺失：

1. **缺失“三平面状态正交分离”与机械状态平面（Mechanical State Plane）**
   - ADPS 的三平面是 `SessionNarrative`（叙事：锚 Anchor + 账 Ledger + 集 Collection）、`SessionState`（机械参数：`scope + key + value + producer + provenance`）与 `Workspace`（任务 DAG 与节点状态），三者共享会话 ID 与事件时间线，但数据模型与读取方各自独立（见 ADPS `concepts/unified-session-state.md`、`anchor-ledger-collection.md`、`mechanical-state-plane.md`）。
   - `core/state/state.go`（`AgentState`）与 `core/state/typed_state.go`（`TypedState`）仅为通用 KV/Schema 内存容器，`builder/session_log.go` 的 `WithSessionState()` 仅在 `turn/end` 整包序列化状态。
   - **没有字段级 `Provenance`（来源坐标 `call_id`、`receipt_ref`、`valid_until`、单写者约束）**：在 `builder/tool_events.go` 中，所有工具参数均由模型自由生成、仅过 JSON Schema 校验，内核缺乏阻止模型在长上下文中转述篡改 ID、金额、版本号的通道。
   - **缺失独立 `GoalAnchor` 保护**：`builder/contextpolicy/compaction.go` 的 `KeepUserMessages` 仅保留首尾 user 消息，无法替代包含目标、non-goals、硬约束和验收标准的不可变 `GoalContract`。
2. **缺失类型化规划（A2）、进度台账（M3）与双尺度治理**
   - 运行模式在“完全自由的 ReAct 循环（`builder/tool_events.go`）”与“编译期静态有界图（`workflow/graph.go`、`workflow/durable.go`）”之间断层，内核缺少运行期 `PlanStep` DAG、局部 Replan 与机器可读的任务台账。
   - 治理集中在资源配额与单步工具准入（动作尺度），缺乏里程碑级的目标尺度治理（防长程目标漂移）、写前结构写回门禁（Structural Writeback Gate），且 `builder/output_validation.go` 失败后不触发局部重规划或补偿回滚。
3. **缺失一等主体身份（X3）与双层同源授权（Layer 1 + Layer 2）**
   - `management/auth.go` 有 `Actor{TenantID, Subject}`，但进入执行内核（`execution/scope.go`、`tools/pipeline.go`、`interfaces/tool.go`）后只剩孤立的 `RunID/SessionID/AgentID/CallerID`，缺少可传递、可收窄的 `Principal` 与委托链。
   - `tools/policy/policy.go` 仅作用于 Layer 2 调用拦截，**未打通 Layer 1 装配时/步级工具可见性过滤**。
   - 缺乏跨运行的域级/租户级累计爆炸半径控制（G2；单次运行层已有，见第 5 点），以及按 `authority_key = (agent_version, capability, scenario, resource_scope, environment)` 分档管理局部自治权的渐进承诺（G3：Shadow → Recommend → Bounded Execute → Expanded Execute → Frozen/Retired）。
   - 另有 ADPS **候选概念**“能力认证生命周期”（`draft → candidate → active`，认证对象是管线、Skill、工具封装或子流程，版本漂移后失效），它不是 G3，也不作用于整个 Agent。
4. **缺失记忆分层准入、M4 失败日记、M5 程序性记忆与反思/评测演进闭环**
   - **四类记忆发展不均衡**：工作与会话记忆（`core/session` + `contextpolicy`）与情景/语义记忆（`memory/` 的 `KindFact`/`KindEpisode` + 时序图谱）工程化较深；但**程序记忆（Procedural Memory）处于割裂与空白状态**——`memory.KindSkill` 仅保存一段自由文本（[memory/record.go](../../memory/record.go)），而 `skills/` 则是完全独立的静态只读目录加载器（[skills/catalog.go](../../skills/catalog.go)），两者既不连通，也缺乏触发条件、前置检查、依赖版本认证与回放验证。
   - **缺乏 M1 正交分层与准入门禁**：`builder/long_term_memory.go` 异步抽取结果和中止轮次的 `KindReflection` 直接入库参与在线召回，缺少 `candidate → accepted → retired` 准入审核门；`memory.Retention` 仅按总条数淘汰非 `Pinned` 记录，未保护低频高风险安全/合规规则。
   - **缺乏 M4 失败日记与 F3 经验回放**：缺少 `FailureEvent → CandidateDiagnosis → VerifiedLesson` 结构化闭环，也未建立从 `core/session` 轨迹离线合并并关联延迟结果后的经验发布链路。
   - **缺乏 M2 知识编译与完整证据链**：`builder/retrieval.go` 的 `RetrievalSource` 缺少文档版本、有效时间、作用域校验及选/丢理由 `RetrievalTrace`。
   - **X1/X2 反馈断链**：`core/observe/event.go` 缺少组件全版本指纹（`PromptVersion`、`ToolSchemaVersion`、`PolicyVersion`）、状态差异与外部回执；`evaluation/` 缺少业务级 `EvalContract`、外部验收探针（External Acceptance Probe）与双反馈时钟（延迟业务结果回链 Trace）。
   - **教训写入无信任状态（M4）**：`memory/worker.go` 的 `planLesson` 把模型生成的自由文本教训直接写成 `KindReflection` 参与召回，没有候选态和证据。
5. **执行链路的失败语义与信任传播缺口**
   - **不可信内容没有污点传播（P4/X3）**：`ToolOutput.Labels` 注释为“预留给来源/信任标签，尚未传播”，仓库内没有非测试读取方。上下文读入网页、邮件或远程 MCP 结果后，后续写操作的授权判定看不到这一事实。
   - **并行分支只有“全部成功”一种合并语义（R3/C1/C2）**：`workflow/parallel.go` 首个分支失败即取消其余分支，`Merge` 只在全部成功后执行；`workflow/durable_parallel.go` 在 `firstErr` 后停止派发；`multiagent` 的 Supervisor 成员只回传文本（`multiagent/supervisor_tools.go` 的 `encodeAgentResult`）。已完成分支的结果与失败原因都被丢弃，无法表达 Any/Quorum，也无法向调用方披露部分失败。
   - **循环没有停滞检测，耗尽时只给字符串（R4/F1/C4）**：`builder`、`core`、`tools` 中没有重复调用或无进展检测；`builder/tool_events.go` 的 `exhausted()` 只返回 `CodeExecutionLimit` 加最后一次失败文本，宿主拿不到尝试证据，也无法据此转交人工。
   - **Hook 没有灰度档位（A4/G4）**：`tools/pipeline.go` 的 Pre/Post Hook 一接入即生效，没有只记录不拦截的观察档；`PostHook` 只能替换结果，此时动作已经发生。
   - **G2 只有单次运行层**：`core/budget` 已有 `MaxModelRequests`、`MaxToolCalls`、`MaxAgentCalls`、`Deadline`，`RunnableTool` 有 `MaxDepth`（默认 8）；缺的是跨运行的主体/租户聚合池——`budget.Config.RootKey` 按运行划分，没有父池。
   - **M3 台账缺不变量与待复核状态**：`core/state/planes.go` 的 `StepStatus` 没有“待复核”，验证失败的步骤只能标 `failed`，随后可能被重试或被 Replan 重置。

### 1.3 必须清理的历史包袱与具体设计缺陷

1. **三套拦截与筛选机制割裂，封死每步最小工具集（A5）**：
   - `core/middleware`（`MiddlewareChain`）在 `builder/events.go` 外层整轮只跑一次；`core/middleware/advanced.go` 的 `ToolSelectorMiddleware` 把工具名写入 `request.Metadata["selected_tools"]`，由 `builder/tool_events.go:147` 读取，使整轮可见工具集静态锁死；`examples/integration/langchain-phase2` 也依赖该键。
   - 顶层 `middleware/` 包（如 `middleware/tool_selector_advanced.go`）基于 `Process(ctx, core.State)` 读写 `state["tools"]`，但 `builder/tool_events.go` 根本不读取 `state["tools"]`，两个包实际脱节；仓库内仅 `examples/advanced/observability` 与 `examples/advanced/tool-selector` 引用它。
   - 真正每步运行的 `builder/loop_hooks.go`（`PreStep` / `RequestHook`）将 `ModelRequest.Tools` 设为只读，没有步级动态工具裁剪入口。
2. **`interfaces.Tool` 依赖 11 个分散的运行时类型断言接口**：
   - `DurableCallTool`、`ArgumentErrorTool`、`ConcurrentCallTool`、`ObservedCallTool`、`ValidatableTool`、`InterruptibleTool`、`ReconcilableTool`、`DurablePolicyProvider`、`DurableCallPolicyProvider`、`DispatchTimeoutProvider`、`DurableIntentVersioner` 分散在 `interfaces/tool.go`、`tools/runnable_tool.go`、`tools/rejected.go` 等处，极易在包装器（Wrapper）中因漏转发而静默退化。
   - 其中只有**声明类**接口（前四个布尔声明，以及 `InterruptibleTool`、`DispatchTimeoutProvider`、`DurableIntentVersioner` 的值声明）可以收敛为数据；**行为类**接口（`ValidatableTool.Validate`、`ReconcilableTool.Reconcile`、依赖参数的 `DurableCallPolicy(args)`、返回结构体的 `DurableOperationPolicy`）承载逻辑，不能用字段替代。
3. **`Offload` 在 `final` 轮全量塞回原文引发上下文溢出隐患**：
   - `builder/contextpolicy/offload.go` 在 `final == true` 时把对话中全部卸载结果从 `ResultStore` 取回并覆盖 `out[i].Content`，若前序卸载体量较大，会在最后一轮直接打爆模型上下文窗口，进而触发 `Compaction.Recover` 把刚还原的内容再次抹成摘要。
4. **`tools.Pipeline` 的 `PreAsk` 与 `SessionGrant` 纯内存非持久**：
   - `tools/pipeline.go` 的 `grants` 存在 `sync.Map` 内存结构中，`PreAsk` 在 `durable.Do` 之外同步阻塞等待；进程重启后阻塞审批与会话授权全部丢失，与 `workflow.DurableGraph` 的持久化等待形成语义割裂。
5. **纯文本多 Agent 接力与无隔离封装**：
   - `multiagent/text.go` 通过 `"[Agent]: Output"` 字符串拼接历史、截取首行文本做路由，混杂控制平面与叙事平面；`multiagent/supervisor_tools.go` 参数写死 `{"task": string}`、结果压平为纯文本，丢失结构化工件、决策、否决路径与委托权限收缩。
6. **重放确定性过于刚性，缺少受控迁移与局部恢复通道**：
   - `builder/durable_turn.go`、`compaction.go`、`workflow/durable.go` 对配置与描述哈希执行一刀切校验，而 `core/durable/migrate` 仅支持停机离线格式转换，缺少在线兼容升级与断点局部重规划机制。

---

## 2. 重构原则与目标分层架构

### 2.1 执行策略（路线 A：pre-v1.0 主干清袱）

- **不留兼容代码**：
  - 新契约与删除旧入口放在同一提交：新接口就位、仓库内调用方（含 `examples/`、`contrib/`）全部改完、旧类型与旧接口一并删除，不经过 `// Deprecated:` 阶段，不写适配垫片或双读逻辑。
  - `experimental` 与 `stable` 包同等对待；涉及稳定包的 PR 一律加 `breaking-change` 标签（`pr.yml` 据此设置 `ALLOW_BREAKING=1`，`check_api_compat.sh` 只报告不失败），本地验证同样以 `ALLOW_BREAKING=1` 运行并把报告附在 PR 中。
  - 每个破坏性 PR 在 `CHANGELOG.md`“破坏性变更”下写迁移步骤（旧用法 → 新用法），这是下游唯一的迁移依据。
  - durable 日志不跨本次重构迁移：升级前须排空待恢复的运行；旧版本记录在新版本上按 `Intent changed` 明确拒绝，不做静默兼容。
  - **v1.0 影响**：v1.0 要求连续两个次版本稳定包无不兼容变更，计数从本方案最后一个破坏性 PR 之后的次版本开始。
- **新增导出 API 先有调用方**：没有弃用期意味着形状错了也能直接改，但新类型仍须在同一阶段内被内核真实调用（不只是测试），以免把未经使用的设计带进 v1.0。
- **ADPS 候选概念不进稳定包**：标记为“候选概念”或仅来自研讨会的条目（能力认证生命周期、推理资产化、双反馈时钟等）只在 experimental 包或 contrib 中落地。
- **问题驱动**：每项任务必须写明它修复的、可用测试复现的失败场景与验收标准（见第 5 节）；无法给出复现场景的模式不进入本方案。
- **严格遵守 [导入层级规范](../architecture/IMPORT_LAYERING.md)**：每项新增类型与接口按 0–7 层归属，保证 `bash scripts/verify_imports.sh` 始终为 `0 findings`。

### 2.2 目标四层正交架构

```mermaid
flowchart TD
    L4["演进与评测闭环层 (Layer 6-7，另行立项)<br/>management(G3 渐进承诺/G2 域限额) · evaluation(EvalContract)"]
    L3["编排与多 Agent 协作层 (Layer 4-6)<br/>execution(Scope+Principal) · multiagent(HandoffPacket/C5隔离/C3评审) · workflow(PlanDAG/WritebackGate)"]
    L2["受控执行与上下文层 (Layer 4-5)<br/>builder(统一HookSpec/A5工具过滤) · contextpolicy(Anchor保护/预算还原) · tools(双层授权/持久审批)"]
    L1["契约、状态与确定性底盘 (Layer 0-3)<br/>interfaces(Principal/ToolMetadata/Probe) · core/state(三平面) · core/durable · core/budget · core/session · core/observe · llm"]

    L4 --> L3
    L3 --> L2
    L2 --> L1
```

---

## 3. 核心模块详细设计

### 3.1 一等主体身份与双层授权体系（Layer 0 & Layer 4–6）

#### 3.1.1 `interfaces` 新增主体与授权契约（Layer 0）
在 `interfaces/authority.go` 新增零外部依赖的基础契约（仅允许依赖标准库与 `constants`）：

```go
// Principal 表示可信执行主体（由宿主网关/运行时上下文注入，禁止从模型参数解析）。
type Principal struct {
	Subject         string   `json:"subject"`
	TenantID        string   `json:"tenant_id,omitempty"`
	Roles           []string `json:"roles,omitempty"`
	Environment     string   `json:"environment,omitempty"` // dev | staging | prod
	DelegationChain []string `json:"delegation_chain,omitempty"`
	AgentVersion    string   `json:"agent_version,omitempty"`
}

// AuthorityScope 描述单次运行或交接后的最小权限包络。
type AuthorityScope struct {
	AllowedTools   []string          `json:"allowed_tools,omitempty"`
	DeniedTools    []string          `json:"denied_tools,omitempty"`
	ResourceScopes map[string]string `json:"resource_scopes,omitempty"`
	MaxRiskLevel   string            `json:"max_risk_level,omitempty"`
	ExpiresAtUnix  int64             `json:"expires_at_unix,omitzero"`
}

// AuthDecision 表示双层授权裁决结果。
type AuthDecision string

const (
	AuthAllow AuthDecision = "allow"
	AuthDeny  AuthDecision = "deny"
	AuthAsk   AuthDecision = "ask"
)

type AuthRequest struct {
	Principal Principal
	Scope     AuthorityScope
	Tool      string
	Meta      ToolMetadata   // 宿主侧解析后的可信元数据，见下文“元数据可信来源”
	Args      map[string]any // Layer 1 装配过滤时为 nil；Layer 2 调用校验时非空
	TaintedBy []string       // 本次运行上下文已引入的不可信来源标签，只增不减
}

type AuthResult struct {
	Decision AuthDecision
	Reason   string
	PolicyID string
	PolicyVersion string
}

// AuthorizationProvider 同时承担 Layer 1（装配/步级过滤）与 Layer 2（调用前资源级复核）。
type AuthorizationProvider interface {
	AuthorizeTool(ctx context.Context, req AuthRequest) (AuthResult, error)
}
```

- **Layer 1 与 Layer 2 使用同一个 provider 实例**（ADPS A1 原文要求）；Layer 1 收窄后的工具集同时用于本轮调用校验。现状已满足（`builder/loop_hooks.go` 把本轮工具集传给 `validateDurableTurn`，未提供的工具调用被拒或回填错误），T2.2 改为步级过滤后须保持。
- **元数据可信来源**：`ToolMetadata` 中的 `Danger`、`PermissionScope`、`ReadOnly` 由工具实现自报，只能作为默认值。进入 `AuthRequest.Meta` 前须经宿主侧覆盖表（按工具名登记风险等级与权限范围）合并，覆盖表优先；未登记的远程工具（MCP、A2A）一律按 `DangerHigh` 处理，不信任对端声明。
- **污点传播（P4/X3）**：
  - 来源：宿主覆盖表为每个工具登记结果的信任级别，未登记的远程工具、网页抓取与检索类工具默认不可信；工具也可在 `ToolOutput.Labels` 中声明更细的来源标签，但只能追加污点，不能声明自己可信。
  - 传播：工具结果进入上下文时，Dispatcher 把不可信来源标签追加到 `UnifiedState` 的运行级污点集合（只增不减，运行内不清除），与工具结果写在同一条 durable 记录中，恢复后不丢失。
  - 裁决：Layer 2 收到非空 `TaintedBy` 时，对非只读工具默认返回 `AuthAsk`（宿主策略可改为 `AuthDeny`），只读工具不受影响。
  - 同一提交删除 `ToolOutput.Labels` 注释中的“尚未传播”。

#### 3.1.2 `execution.Scope` 强制绑定（Layer 6）
- 在 `execution/scope.go` 的 `Config` 中增加 `Principal interfaces.Principal`、`Authority interfaces.AuthorityScope` 与 `Authorizer interfaces.AuthorizationProvider`（在 `NewGovernedBuilder` 中设为必填校验项）。
- `Scope.Bind(ctx)` 将 `Principal` 与 `AuthorityScope` 注入 context 私有键，同步写入 `observe` 事件头与 `tools.Call` 上下文。Go 的 context 无法阻止子 context 用同一键遮盖，因此约束靠规则而非键本身：
  - 已绑定时再次 `Bind` 只允许收窄（新 `AuthorityScope` 必须是旧的子集，`DelegationChain` 只能追加），否则返回错误；
  - `tools.Dispatcher` 在调用入口复核当前权限是否为根绑定的子集，不符即拒绝。

---

### 3.2 声明式 `ToolMetadata` 与统一 `HookSpec` 流水线

#### 3.2.1 用 `ToolMetadata` 收敛声明类隐式能力接口（Layer 0 & Layer 4）
在 `interfaces/tool.go` 定义显式元数据结构体，通过单个可选接口 `DescribedTool`（`Descriptor() ToolMetadata`）收敛**声明类**能力接口；行为类接口（`ValidatableTool`、`ReconcilableTool`、`DurableCallPolicyProvider`、`DurablePolicyProvider`）保持为接口，不做收敛：

```go
type DangerLevel string

const (
	DangerLow      DangerLevel = "low"
	DangerMedium   DangerLevel = "medium"
	DangerHigh     DangerLevel = "high"
	DangerCritical DangerLevel = "critical"
)

type ToolMetadata struct {
	Version            string            `json:"version,omitempty"`        // 描述版本：供观测与认证，不参与重放
	IntentVersion      string            `json:"intent_version,omitempty"` // 持久意图版本：并入日志 intent，变更即拒绝旧记录
	ReadOnly           bool              `json:"read_only,omitzero"`
	Idempotent         bool              `json:"idempotent,omitzero"`
	ConcurrentSafe     bool              `json:"concurrent_safe,omitzero"`
	RequiresFreshState bool              `json:"requires_fresh_state,omitzero"` // 写前强制状态新鲜度检查
	EmitsEvents        bool              `json:"emits_events,omitzero"`
	DurableCalls       bool              `json:"durable_calls,omitzero"`
	ReturnArgErrors    bool              `json:"return_arg_errors,omitzero"`
	Interruptible      bool              `json:"interruptible,omitzero"`
	Danger             DangerLevel       `json:"danger_level,omitempty"`
	PermissionScope    string            `json:"permission_scope,omitempty"`
	RollbackStrategy   string            `json:"rollback_strategy,omitempty"`
	Timeout            time.Duration     `json:"timeout,omitzero"`
}
```

- **两种版本严格分开**：`Version` 只描述工具（observe 指纹、G3 授权记录引用），改动它不影响已记录调用的重放；`IntentVersion` 并入 durable intent，只在“旧记录按新语义重放会出错”时才改。二者混用会导致一次描述性升级就让所有待恢复调用报 `Intent changed`。（已在 Phase 1 代码中拆分，回归测试 `tools/interruptible_test.go` 的 `TestMetadataVersionDoesNotAffectDurableIntent`。）
- **清理策略**：直接删除 `ConcurrentCallTool`、`ObservedCallTool`、`DurableCallTool`、`ArgumentErrorTool`、`InterruptibleTool`（版本部分）、`DispatchTimeoutProvider`、`DurableIntentVersioner` 七个声明类接口，以及 Phase 1 中为折叠它们而写的 `interfaces.DescribeTool` 兼容逻辑；工具只通过 `Descriptor()` 声明能力，未实现 `DescribedTool` 的工具取零值元数据。`tools.Dispatcher`、`tools.NewRunnableTool`、`tools/middleware.Wrap` 只读取 `Descriptor()`，不再做任何类型断言回退。

#### 3.2.2 消灭 `middleware/` 双轨，统一为 `HookSpec` 流水线（Layer 2 & Layer 5）
1. **彻底删除顶层 `middleware/` 包**：移除与 `builder` 断联的 `LLMToolSelectorMiddleware`、`DynamicPromptMiddleware` 等状态式遗留实现；同步从 `scripts/apicheck/main.go` 移除该目录分层与示例引用。
2. **废除 `core/middleware/advanced.go` 的静态 `ToolSelectorMiddleware`**：不再通过 `request.Metadata["selected_tools"]` 在整轮前锁死工具集。
3. **升级 `builder/loop_hooks.go` 为显式 `HookSpec`（G4）**：
   - 定义 `HookSpec` 元信息：`Name`、`Stage`（`PreTurn | PreStep | ToolSelect | PreModel | ModelError | PreTool | PostTool | TurnStopping | PostTurn`）、`Priority`、`Reads []string`、`Writes []string`、`FailurePolicy`（`FailClosed | FailOpen | Escalate`）、`Mode`、`Owner`、`Version`。
   - **灰度档位 `Mode`（A4）**：`monitor`（只把裁决写入 `observe`，不拦截）→ `soft`（拒绝降级为审批）→ `enforce`（直接拒绝）。新规则先以 `monitor` 上线，核对误拦率后再升档；档位是 `HookSpec` 的数据字段，不为每个 Hook 单独写开关。
   - **阶段语义**：`PostTool` 发生在动作之后，只能校验、改写返回给模型的结果、写审计或触发补偿，不能阻止动作；需要阻止的规则必须挂在 `PreTool`。`BuildHookGraph()` 对挂在 `PostTool` 却声明 `FailClosed` 的 Hook 报错。
   - 新增 **`ToolFilterHook`（A5 最小工具集）**：允许在每步（`round`）准备模型请求前，基于当前 `PlanStep`、风险、环境动态收窄模型可见工具列表，**但只能从“已通过 `AuthorizationProvider` Layer 1 准入过滤”的集合中取子集**，并将过滤与拒绝原因记录到 `observe`。
   - 提供 `BuildHookGraph()` 静态检查能力，检测同阶段 `Writes` 冲突并导出可读控制顺序，供单测回归验证。

---

### 3.3 三平面状态模型与上下文安全治理

#### 3.3.1 `core/state` 引入三平面结构（Layer 1）
在 `core/state/planes.go` 新增结构化三平面状态 `UnifiedState`，取代 `AgentState` / `TypedState`；后两者在调用方（目前 13 个非测试文件）迁移完成的同一提交内删除，不保留过渡类型。三平面按 ADPS 原文对齐：读取方各不相同（推理读叙事投影、工具管线读机械参数、调度器读任务图），任何模块不得从另一平面推断自己的核心状态。

1. **叙事平面 `SessionNarrative` = 锚 + 账 + 集**：
   - **锚 `GoalAnchor`**：字段 `GoalID`、`Objective`、`NonGoals []string`、`HardConstraints []string`、`AcceptanceCriteria []string`、`CreatedAt`。创建后不可变（除非宿主显式发起目标变更记录新版本）；始终以最高优先级注入 Prompt 稳定前缀或独立锚点槽位，**绝不参与 `Compaction` 摘要压缩**。
   - **账 Ledger**：直接复用 `core/session` 追加写事件日志，关键步骤完成后追加结构化里程碑事件，不另建存储。
   - **集 Collection**：由 `builder/contextpolicy` 按当前步骤从 Ledger 投影生成的临时读取视图，不持久化。
   - 现有 `UnifiedState.Narrative map[string]any` 是无类型占位，应替换为只含 `GoalAnchor` 与 Ledger 游标的类型化结构（T1.5）。
2. **`MechanicalState`（机械状态平面 + Provenance）**：
   - 结构：`Cells map[string]StateCell`，其中：
     ```go
     type Provenance struct {
         ProducerTool string    `json:"producer_tool"`
         CallID       string    `json:"call_id"`
         ReceiptRef   string    `json:"receipt_ref,omitempty"`
         CapturedAt   time.Time `json:"captured_at"`
         ValidUntil   time.Time `json:"valid_until,omitzero"`
         Version      int64     `json:"version,omitzero"`
     }
     type StateCell struct {
         Scope      string     `json:"scope"` // 租户/会话/子 Agent 作用域，与 Key 共同构成坐标
         Key        string     `json:"key"`
         Value      any        `json:"value"`
         Provenance Provenance `json:"provenance"`
         Immutable  bool       `json:"immutable,omitzero"`
     }
     ```
   - 坐标：Cell 以 `(Scope, Key)` 唯一定位，现有实现缺 `Scope`，须补上（T1.5）；同一 Key 在不同租户或子 Agent 之间不得串用。
   - 机制：工具通过 `ToolBindingSpec` 声明输入坐标（字段名 → `(Scope, Key)`、预期生产工具）与输出坐标（回执路径 → `(Scope, Key)`、有效期、覆盖规则）。
     - 被绑定的输入字段**从模型可见 schema 中移除**，由 Dispatcher 在校验参数前注入；坐标找不到、来源不符或已过期时调用立即失败，不回退到模型生成。
     - 回执由 Dispatcher 按输出坐标解析成 Cell，工具实现不直接写 `MechanicalState`。
     - `RequiresFreshState == true` 的写操作执行前，校验关联 Cell 未过期且版本与来源匹配。
   - **持久化**：Cell 写入与产生它的工具结果放在同一条 durable 日志记录中，重放时从日志重建，不依赖 `WithSessionState` 在 `turn/end` 的整包序列化；否则崩溃恢复后 Provenance 丢失。
3. **`PlanWorkspace`（Workspace：任务 DAG 与进度台账 M3）**：
   - 保存 `Steps []PlanStep`（含 `ID`、`Title`、`DependsOn`、`AllowedTools`、`ExpectedOutputs`、`Verification`、`RollbackHint`、`Status`、`ArtifactRefs`、`Attempt`）。
   - **台账不变量（M3）**：有依赖关系的两个步骤不能同时 `running`；`completed` 步骤不能被 Replan 改回 `pending` 或被替换。
   - **新增状态 `needs_review`**：步骤的 `Verification` 失败时进入该状态，不自动重试，Replan 也不能把它重置为 `pending`；离开该状态必须附复核记录（复核者、结论、证据引用）。依赖它的下游步骤保持 `blocked`。

#### 3.3.2 修复 `builder/contextpolicy` 上下文溢出的设计缺陷（Layer 5）
- **修复 `Offload.Reduce(ctx, messages, true)`**：
  - 现状：final 轮已不再提供 `read_context_result`，引用在该轮不可读，所以 `offload.go:195` 才全量还原；问题在于还原量不受预算约束。
  - 修复：增加 `MaxFinalRestoreTokens`（默认取模型上下文剩余预算）；`final == true` 时按最近优先还原预算内条目，**超出预算的条目替换为内联的首尾截断原文**（标注省略的字符数），而不是保留引用——final 轮里引用和偏移指引都无法被读取，留下等于丢信息。
  - 截断结果只由对话内容与配置决定，保持 `Reduce` 现有的“同输入字节级一致”约束，以免破坏重放。
- **升级 `Compaction`**：
  - 保护 `GoalAnchor` 永不进入压缩 `span`；
  - `omitted()` 降级逻辑必须保留结构化错误签名（错误码、关键路径、行号、数值与被否决调用参数键），不再只保留工具名称与次数。

---

### 3.4 持久化审批（G1）、Plan 执行与结构写回门禁

#### 3.4.1 `tools.Pipeline` 审批与授权持久化（Layer 2 & Layer 4）
- **消除纯内存审批断点**：重构 `tools/pipeline.go`，支持配置 `GrantStore`（默认由 `durable.Store` 驱动，内存模式仅作无持久化测试用）。
- **`DurableIntent + ApprovalRecord` 绑定**：
  - `PreAsk` 在持久模式下不再仅阻塞进程内 goroutine；当 `Approver` 需要异步人工输入时，走 `durable.AwaitInput` 语义生成带 `IntentHash`（工具名 + 工具版本 + 规范化参数 + 资源范围 + 业务前置条件 `PreconditionVersion`）、`ExpiresAt` 与 `MaxUses: 1` 的审批请求。
  - `SessionGrant` 序列化落盘到 `durable.Store`（按 `SessionID + Principal.Subject + GrantDigest` 索引），进程重启后可恢复与统一吊销；恢复执行时复验 `ExpiresAt` 与关联 `MechanicalState` 版本，过期或状态变化则退回重审。
- **幂等与重放语义**：
  - 写入顺序固定为“审批记录 → 工具 intent → 工具结果”，审批记录与 intent 以 `IntentHash` 关联；
  - `MaxUses: 1` 的消费与 intent 首次写入在同一次存储提交中完成（条件写，按 `ApprovalID` 判重），崩溃后重试只读不再消费；
  - 重放一个已有 intent 记录的调用时不重新要求审批，也不再次消费；intent 未写入而审批已消费的半途状态，按审批记录恢复，不重复询问人工。

#### 3.4.2 探索—执行切换与 `StructuralWritebackGate`（`workflow` / `builder`）
- **探索到执行（A2）**：在 `builder` 中增加可选 `PlanStep` 驱动循环模式——先由探索阶段生成类型化 `PlanWorkspace`，随后仅调度前置依赖均 `completed` 的 `ready` 节点；步骤失败或证据不足时允许在预算内触发局部 Replan（已 `completed` 步骤不可被回退覆盖）。
- **结构写回门禁（`StructuralWritebackGate`）**：在 `tools.Dispatcher` 对非只读工具（`!Meta.ReadOnly`）或 `workflow` 状态提交前，提供标准门禁接口，按 ADPS `structural-writeback-gate.md` 的七项检查泛化为：
  1. 写入作用域存在、唯一且允许写入（与 `AuthorityScope.ResourceScopes` 对照）；
  2. 写入对象的类型与结构合法（按工具声明的输出 schema）；
  3. 引用闭包：写入内容引用的 ID 都能在 `MechanicalState` 或本次写入中找到；
  4. 用户在 `GoalAnchor` 中明确列举的对象全部进入写入计划，缺项即阻断；
  5. 写入内容是已验收结果的子集，不夹带未经 `Verification` 的内容；
  6. 存在真实增量，空变更短路返回 `NOOP`，不触发下游；
  7. 只经唯一写回通道（Dispatcher）提交，并生成回执与撤销句柄（`ReceiptRef`、`UndoRef`），回执按 3.3.1 写成 Cell。
  - 幂等键完备性作为第 7 项的前提检查。裁决枚举为 `APPLIED | APPLIED_WITH_WARNINGS | BLOCKED | NOOP`。
- **断点兼容迁移**：在 `workflow/durable.go` 与 `builder/durable_turn.go` 增加 `MigrationPolicy`，区分“兼容微调（如 Prompt 措辞优化、非结构性阈值放宽）”与“破坏性拓扑/Schema 变更”，允许宿主注册迁移器升级待恢复检查点，而不是统一粗暴报 `Intent changed`。

#### 3.4.3 并行分支结果与部分失败披露（`workflow` / `multiagent`，R3 / C1 / C2）
`workflow` 与 `multiagent` 共用一套分支结果语义，`multiagent` 直接复用 `workflow` 的类型，不另写一份：
- **分支结果**：`BranchResult[T]{Index int; Value T; Err error; Failure *FailureArtifact}`，`FailureArtifact{Branch, Code, Message, Attempt}` 可序列化，用于交接、审计与向调用方披露。
- **`Merge` 接收全部分支结果**：签名改为 `Merge(ctx, base T, results []BranchResult[T]) (T, error)`，同一提交删除旧签名；`workflow` 是稳定包，PR 走 `breaking-change` 标签。
- **完成策略写成数据**：`Completion{Mode: All | Any | Quorum; N int; OnBranchError: FailFast | Isolate}`。`FailFast` 保持现语义（首错取消其余）；`Isolate` 让其余分支跑完，由 `Mode` 判定整体成败。被取消分支的 `Err` 填取消原因，不留空。
- **部分失败必须披露**：整体成功但有失败分支时，返回值与 `observe` 事件都带失败分支列表；`multiagent` Supervisor 的成员结果改为结构化 `Outcome`（值 + `FailureArtifact`），不再只回传文本。
- **durable 恢复不重跑已完成分支**：每个分支结果单独写 durable 记录，恢复时只派发未完成分支。

#### 3.4.4 循环停滞检测与耗尽交接（`builder`，R4 / F1 / C4）
- **停止信号**：`HookSpec` 提供停止信号，Hook 发出后本轮不再调用模型，以 `LoopExhaustedError` 结束。“同签名第 K 次拒绝”“连续 N 轮无进展”等判定规则属策略，不内置，由 harness `loop-detect` 组件基于此信号实现（见[定位文档](GOAGENT_POSITIONING.md) 4.2）。
- **耗尽返回类型化错误**：`exhausted()` 改为返回 `*LoopExhaustedError{Code, Rounds, Attempts []ToolAttempt}`（`ToolAttempt` 含工具名、参数摘要、错误码、轮次），调用方用 `errors.As` 取证据。`builder` 不导入 `multiagent`；证据字段与 `HandoffPacket` 的 `RejectedPaths`、`OpenQuestions` 对齐，由 `multiagent` 层转成交接包，交给人工或上级 Agent。

---

### 3.5 结构化多 Agent 协作与隔离（`multiagent` & `a2a`）

彻底改造实验包 `multiagent`（Layer 6）：

1. **删除 `multiagent/text.go` 与纯字符串 `SupervisorTools`**：
   - 废除 `TextStep`、`TextNext`（首行字符串路由）及 `{"task": string}` 扁平文本工具封装。
2. **引入强类型交接合同 `HandoffPacket`（C4）**：
   ```go
   type ArtifactRef struct {
       ID, URI, Digest, MediaType string
   }
   type Decision struct {
       What     string        `json:"what"`
       Why      string        `json:"why"`
       Evidence []ArtifactRef `json:"evidence,omitempty"`
   }
   type HandoffPacket struct {
       HandoffID        string                    `json:"handoff_id"`
       Goal             string                    `json:"goal"`
       FromRole         string                    `json:"from_role"`
       ToRole           string                    `json:"to_role"`
       Artifacts        []ArtifactRef             `json:"artifacts,omitempty"`
       Decisions        []Decision                `json:"decisions,omitempty"`
       RejectedPaths    []string                  `json:"rejected_paths,omitempty"`
       OpenQuestions    []string                  `json:"open_questions,omitempty"`
       DelegatedScope   interfaces.AuthorityScope `json:"delegated_scope"`
       AcceptanceChecks []string                  `json:"acceptance_checks,omitempty"`
       NextRequired     []string                  `json:"next_required,omitempty"` // 接收方必须先完成的动作
       Visited          []string                  `json:"visited,omitempty"`       // 已经手的角色，按顺序
       MaxHops          int                       `json:"max_hops"`
   }
   ```
   - **交接路由约束**：每个角色声明 `CanHandoffTo []string` 白名单，目标不在白名单内即拒绝；`ToRole` 已在 `Visited` 中（A→B→A 回环）或 `len(Visited) >= MaxHops` 时不再转交，以独立状态 `escalated` 交给人工，与普通失败分开统计。
3. **子代理深度隔离（C5）**：
   - 子 Agent 仅接收经 `HandoffPacket` 投影的最小任务输入，严格不继承父历史；
   - 运行权限按 `ParentScope ∩ MemberRoleScope ∩ HandoffPacket.DelegatedScope` 自动取交集收缩，`DelegationChain` 追加子角色；
   - 支持注入独立的工作区/环境隔离（`harness/env` 隔离视图），任务结束或失败时回收临时 `SessionGrant` 与句柄。
4. **独立对抗评审原语（C3）**：
   - 提供 `AdversarialReview` 编排器，强制要求 `Critic` 与 `Generator` 拥有独立上下文投影、独立规则/数据源校验或不同模型客户端，输出结构化问题清单与阻断判定。
   - **独立性声明**：构造时必须声明独立性来源（不同模型客户端，或不同数据源/规则集）；两者共用同一模型客户端且未声明独立数据源时构造失败。
   - **红旗规则**：Critic 对非平凡产出返回零问题时，结果标记 `suspicious` 而非直接通过；每轮问题数写入 `observe`（`issues_per_turn`），用于发现走过场的评审。
5. **保留拓扑降阶语义**：`multiagent` 构建 `workflow.Graph` 时在节点元信息中保留 `DesignPattern`、`Role`、`Owner`、`Acceptance` 引用。

---

### 3.6 记忆分层重构与程序性记忆闭环（`memory` / `skills` / `retrieval`）

> **范围说明**：本节内容（M1/M2/M4/M5/F2/F3）全部落在 experimental 包，且依赖 Phase 2/3 的主体身份与三平面先稳定，拆出另行立项（原 Phase 4），此处保留为方向性设计，不在本方案验收范围内。

对照 ADPS 记忆模块总纲与 `M1`、`M2`、`M4`、`M5`、`F2`、`F3` 模式规范，重构现有 `memory/` 与 `skills/` 的边界与数据流，保留 `memory/` 已成熟的增量提交、物理擦除与时序图谱底座，补齐准入治理、失败日记与可认证的程序性记忆资产库：

#### 3.6.1 M1 正交分层、高风险硬保留与边界召回
1. **四个正交维度拆分**：在 `memory.Record` 中明确区分以下正交属性（不再混成单一标签）：
   - **作用域（Scope）**：`tenant / project / team / user / session / turn`，由可信身份绑定，内容进入热缓存或衍生索引时作用域不得扩大。
   - **功能类型（Kind）**：`working | episodic | semantic | procedural | meta`，其中 `meta` 用于系统运行与淘汰记录。
   - **访问成本层（Tier）**：`hot`（核心/工作集）、`warm`（当前活跃检索）、`cold`（归档/审计），通过分层预算装配 Working Set，防止低优先级历史挤占 `GoalAnchor` 与关键错误。
   - **信任状态（Trust）**：`candidate | accepted | rejected | retired`；晋级 `accepted` 必须附 `Evidence`（复现记录或人工审核引用）；新增 `ReviewedBy`、`RiskClass`（`normal | high_risk_rule`）与 `ReasonLog`。
   - **复验标记（`NeedsRevalidation`，M5）**：依赖版本漂移引起，是独立字段，与信任状态正交——已 `accepted` 的条目可以同时待复验，复验通过后清除标记，不经过 `candidate`。
2. **禁止“命中频次 = 正确率”与硬保留策略**：
   - `builder/long_term_memory.go` 异步抽取产物与 `memory/worker.go` `planLesson` 写入的教训**默认只进入 `candidate` 候选区**；在线生产召回默认仅检索 `accepted` 记忆（仅沙箱/影子路径可显式开启 `IncludeCandidates`）。
   - `memory.Prune` 淘汰策略中，标记为 `RiskClass == high_risk_rule`（如安全规范、合规限制、撤销名单）的条目受**硬保留保护**，不因长期未命中而被容量淘汰；所有 `Forget` / `Prune` 动作追加写入可审计的 `EvictionReasonLog`（含原因、操作者、时间）。
3. **高价值边界按需召回与 L1/L2/L3 引用分页**：
   - 将长期记忆召回收敛至高价值推理边界（会话首轮、规划开始前、关键状态切换/阶段边界），并在每层设置独立 Token 预算；L3（提炼结论/经验）只向上下文返回轻量摘要并保留指向 L2（会话日志/原始事实 ID）的溯源引用，严禁用记忆或 RAG 摘要替代 `MechanicalState` 权威真值。

#### 3.6.2 M2 知识编译与完整证据链
- **写入侧（知识编译）**：构建 `KnowledgeCompiler` 契约，保留 `SourceHash`、`ParserVersion`、`ChunkStrategy`、`ValidFrom / ValidTo`、`SupersededBy` 与原文偏移指针；材料更新时只重编译受影响单元并建立覆盖链，而非全量覆盖丢失历史版本。
- **检索侧（`builder/retrieval.go`）**：`RetrievalSource` 补齐 `Version`、`ValidFrom/ValidTo`、`Scope/ACL` 与保留的冲突提示（不把冲突证据压扁成单一结论），并生成 `RetrievalTrace`（记录 `selected`、`reranked_out`、`denied_by_scope`、`expired` 原因）。

#### 3.6.3 M4 失败日记与 F3 经验回放
1. **M4 三段式失败沉淀（禁止自评直接入库）**：
   - **`FailureEvent`（不可变事实）**：记录失败轮次、工具调用、错误码/签名、`Principal` 与环境版本快照。
   - **`CandidateDiagnosis`（待验证根因）**：由中止轮次诊断或离线分析生成，**仅作为候选**，不能直接用于指导未来生产决策。
   - **`VerifiedLesson`（已验证预防规则）**：必须经过“同类故障复现验证”或“人工审核确认”后方晋级，附带触发签名（如特定工具 + 参数模式 + 环境）与有效期限，在匹配场景主动注入预防警示。
2. **F3 经验回放通道**：基于 `core/session` 导出的轨迹构建离线合并与关联管道——对局部修复补丁去重合并、等待延迟业务结果回填（`OutcomeKey`）、经回归集回放验证有效后再发布至在线检索层。

#### 3.6.4 M5 程序性记忆 × F2 技能包 × 推理资产化闭环
打通目前割裂的 `memory.KindSkill` 与 `skills/` 包，将“程序记忆”从纯文本提升为**可触发、可验证、可认证、可淘汰的工程资产**：

```go
type ProceduralMode string
const (
    ProceduralInstruction ProceduralMode = "instruction" // SKILL.md 指令型：允许 Agent 处理例外
    ProceduralExecutable  ProceduralMode = "executable"  // 编译固化为代码/Workflow：确定性执行
)

type ProceduralSource string
const (
    SourceHuman          ProceduralSource = "human"          // 人工编写并经 Git/Review
    SourceAgentDistilled ProceduralSource = "agent_distilled" // Agent 从轨迹自动蒸馏（低初始信任）
    SourceRefined        ProceduralSource = "refined"
)

type ProceduralAsset struct {
    ID                 string            `json:"id"`
    Name               string            `json:"name"`
    Description        string            `json:"description"`
    Mode               ProceduralMode    `json:"mode"`
    Source             ProceduralSource  `json:"source"`
    Triggers           []string          `json:"triggers"`
    Preconditions      []string          `json:"preconditions"`
    Steps              []string          `json:"steps,omitempty"`       // instruction 模式
    WorkflowRef        string            `json:"workflow_ref,omitempty"` // executable 模式
    AcceptanceChecks   []string          `json:"acceptance_checks"`
    PermissionScope    interfaces.AuthorityScope `json:"permission_scope"`
    RollbackStrategy   string            `json:"rollback_strategy,omitempty"`
    DependencyVersions map[string]string `json:"dependency_versions"` // tool_name/schema/policy -> version
    Status             string            `json:"status"`              // candidate | active | needs_revalidation | retired
    UseCount           int64             `json:"use_count"`
    SuccessCount       int64             `json:"success_count"`
}
```

- **两级固化与推理资产化**：对高频、规则清晰且可枚举的低频判断（如固定数据发布、标准运维），在设计期经“知识 + 样例 + 模型 + 人工审阅”固化为 `executable` 资产，运行时只负责输入签名匹配、权限/参数校验与确定性执行，消除模型每次重选参数的风险；对需要保留例外判断的场景，使用人机同读的 `SKILL.md` + YAML frontmatter（`instruction` 模式），继续沿用 `skills/` 的三阶段渐进加载（`discover → activate → read reference`）。
- **自蒸馏隔离与依赖漂移自动失效**：
  - 从成功轨迹自动蒸馏出的程序资产（`SourceAgentDistilled`）**绝不直接投产**：必须先入 `candidate` 队列，在 Replay / Shadow 双轨对比中证明优于或等价于探索基线且经人工确认后才升为 `active`；
  - 资产绑定 `DependencyVersions`（所依赖的工具 Schema 版本、业务策略版本、宿主机接口版本）：任一依赖版本发生变更时，关联资产**自动退回 `needs_revalidation`**，禁止在依赖变化后继续静默调用；
  - 持续统计 `UseCount`、`SuccessCount` 与人工纠错率，低质量或长期过期资产转入 `retired` 退出活动集（保留撤销原因与回退版本）。

---

### 3.7 观测全链路与评测/授权闭环（`observe` / `evaluation` / `management`）

> 本节第 1 点（X1）与第 3 点中的 G2 聚合池属本方案范围；第 2 点与第 3 点其余内容随 3.6 一并拆出另行立项，此处仅保留设计约束。

1. **`core/observe` 全因果链（X1）**：
   - `observe.Event` 新增 `Versions`（`PromptVersion`、`ModelVersion`、`PolicyVersion`、`ToolSchemaVersion`）、`IntentID`、`ApprovalID`、`OutcomeKey` 与 `StateDeltaDigest`（延续敏感原文脱敏与 best-effort 非阻断原则，不将 X2 评分结论混入 X1 观测事实）。
   - 重试因果已有字段支撑（`TraceID/SpanID/ParentSpanID`、`Replayed`），缺的是验收：同一调用 durable 重试时 `IntentID` 相同、`SpanID` 不同、`Replayed` 正确，补表驱动测试锁定。
2. **`evaluation` 业务评测与外部验收探针（X2）**（归属已调整：运行器与发布门归 harness `eval`，内核只保留 `ExternalAcceptanceProbe` 接口与调用点，见[定位文档](GOAGENT_POSITIONING.md) 4.1；以下作为设计约束随之迁移）：
   - 在 `interfaces` 定义 `ExternalAcceptanceProbe`，支持对写后业务状态（如 DB 回读、HTTP 真实接口响应、文件 Diff 实质增量）进行消费端验收，挂载至 `Builder` 终态与 `Workflow` 提交门后；同时确保评测器与发布门置于受保护隔离边界，Agent 运行时不可改写评测规则或读取生产密钥。
   - 在 `evaluation/` 新增 `EvalContract` 运行器，支持 `Trials` 多次运行分布（统计 P0 极端失败而非仅平均值）、`ForbiddenOutcomes` 断言、技能组合共存冲突评测（防误触发/漏触发/能力退化）及 `DualFeedbackClock`（支持延迟业务结果通过 `OutcomeKey` 回链更新历史 Trace 的业务结论）。
3. **`management` 渐进承诺与域级爆炸半径（G3 + G2）**：
   - **G3 渐进承诺**：授权记录以 `authority_key = (agent_version, capability, scenario, resource_scope, environment)` 为键，不给整个 Agent 打“可信/不可信”标签；档位为 `shadow | recommend | bounded_execute | expanded_execute | frozen | retired`，晋级需对应证据（对照结果、采纳率、外部验收），事故、依赖版本变化或版本切换时自动后退。
   - **能力认证生命周期**（ADPS 候选概念，放 experimental）：对管线、Skill、工具封装、子流程按 `draft → candidate → active` 管理自动运行权，绑定版本、样例与证据，关联的 Model、Prompt、ToolSchema 或 Policy 版本变化时退回待认证；它是 G3 中“capability”维度的准入来源之一，不替代 G3。
   - **G2 分两层**：单次运行层已具备（`core/budget` 的 `MaxModelRequests`/`MaxToolCalls`/`MaxAgentCalls`/`Deadline` 与 `RunnableTool.MaxDepth`），不重做。缺的是跨运行聚合层：`budget.Config` 增加 `Parent`（按主体/租户共享的池），运行预留时两层同时预留、结算时同时扣减、任一层不足即拒绝；durable 重放按 intent 判重，不重复扣减；全局 Kill Switch 是 `Parent` 池的冻结开关。日风险配额等更细的域级策略随 G3 另行立项。

---

## 4. 仓库分层与清理影响检查

1. **分层合规性核验（对照 `IMPORT_LAYERING.md`）**：
   - `Principal`、`AuthorityScope`、`ToolMetadata`、`AuthorizationProvider`、`ExternalAcceptanceProbe` 放入 **Layer 0 `interfaces`**（仅依赖标准库与 `constants`），不会破坏任何下游导入约束。
   - `GoalAnchor`、`MechanicalState`、`PlanWorkspace` 放入 **Layer 1 `core/state`**，可被 `core/*`、`tools`、`workflow`、`builder` 直接导入，不造成反向依赖。这些类型目前只有测试在用，发版前须由 T2.3/T2.5/T3.1 的调用方驱动定型；若届时仍无调用方，移到 experimental 包。
   - 能力认证、`ProceduralAsset` 等候选概念只进入 experimental 包（`memory`、`skills`），不进入稳定包；G3 档位记录与 `EvalContract` 运行器不进内核，归 harness（见定位文档第 4 节）。
   - `HookSpec` 留在 `core` / `builder` 层，删除 `middleware/` 后消除了 Layer 5 孤立包。
   - `HandoffPacket` 与 C5/C3 编排留在 **Layer 6 `multiagent`**。
   - `BranchResult`、`FailureArtifact`、`Completion` 放 `workflow`，`multiagent` 复用；`LoopExhaustedError` 放 `builder`；运行级污点集合放 `core/state` 的 `UnifiedState`；`budget.Config.Parent` 留在 `core/budget`。
2. **明确删除或退役清单**：
   - 删除顶层 `middleware/` 包全部源码与单测，同步改写 `examples/advanced/observability`、`examples/advanced/tool-selector`（对应文档更新至 `CHANGELOG.md` 破坏性变更）。
   - 删除 `multiagent/text.go` 及对应测试。
   - 删除 `core/middleware/advanced.go` 中的 `ToolSelectorMiddleware`、`builder/tool_events.go:147` 对 `Metadata["selected_tools"]` 的读取，改写 `examples/integration/langchain-phase2` 使用 `ToolFilterHook`。
   - 删除七个声明类工具接口与 `interfaces.DescribeTool` 的折叠逻辑（见 3.2.1）。
   - 删除 `core/state` 的 `AgentState` / `TypedState`（见 3.3.1）。
   - 同步更新 `scripts/apicheck/main.go`（移除 `middleware` 分层与禁止规则、补充退役符号防回流）、`scripts/stable-packages.txt` 与 `scripts/api-exposure.txt`。

---

## 5. 分阶段实施任务分解（Task List）

每项任务写明**失败场景**（现状下可用测试复现的错误）与**验收**（合入前必须通过的检查）。所有任务通用验收：`go build ./...`（含 `examples/`、`contrib/`）、`go vet`、受影响包测试（按 `taskset -c 2,3,6-27` 运行）、`bash scripts/verify_imports.sh`、`ALLOW_BREAKING=1 bash scripts/check_api_compat.sh` 的报告附进 PR、`CHANGELOG.md` 写迁移步骤；`grep` 确认被替换的旧标识符在仓库中零引用。

### Phase 1：基础契约与三平面状态基座（T1.6 已提交至分支 `refactor/tool-metadata`（`edbb609f`）；T1.1–T1.5 随 T2.3 提交（`b9a4b91c`））

- [x] **T1.1**：在 `interfaces/` 定义 `Principal`、`AuthorityScope`、`AuthorizationProvider` 与 `ExternalAcceptanceProbe`，补全英文 godoc 与单测。
- [x] **T1.2**：在 `interfaces/` 与 `tools/` 定义 `ToolMetadata`、`DescribedTool` 与 `DescribeTool`，`BaseTool`、`FunctionTool`、`RunnableTool`、`tools/middleware.Wrap` 透传 `Descriptor()`；`Version` 与 `IntentVersion` 已拆分。
  - 折叠旧声明类接口的兼容代码已由 T1.6 删除。
- [x] **T1.3**：在 `core/state/` 实现 `UnifiedState`（`GoalAnchor`、`MechanicalState`、`PlanWorkspace`）及 JSON 编解码与不变量单测。
- [x] **T1.4**：扩展 `core/observe/event.go` 支持版本指纹、`IntentID`/`ApprovalID`/`OutcomeKey` 与 `StateDeltaDigest` 脱敏采集。
- [x] **T1.5**：按 3.3.1 修订 `core/state/planes.go`：`StateCell` 增加 `Scope`，`Narrative map[string]any` 换成只含 `GoalAnchor` 与 Ledger 游标的类型化结构。
  - 失败场景：两个子 Agent 写同名 Key 时互相覆盖；`Narrative` 可塞任意值，叙事平面边界无从校验。
  - 验收：同 Key 不同 Scope 的 Cell 并存且各自可读的表驱动测试；JSON 往返测试。
  - 同时补 3.3.1 的 `needs_review` 状态、台账不变量与运行级污点集合字段：验证失败进入 `needs_review` 后 Replan 重置被拒、无复核记录不能离开的测试；`completed` 改回 `pending` 被拒的测试。
  - 结果：已实现并写入 CHANGELOG，随 T2.3 一并提交。`MechanicalState` 以 `CellRef{Scope, Key}` 为键；同版本重写允许（重放幂等），版本回退与覆盖不可变 Cell 被拒。
- [x] **T1.6**：删除七个声明类工具接口与 `DescribeTool` 折叠逻辑，仓库内所有工具（含 `tools/` 内置工具、`mcp/remote`、`examples/`、`contrib/`）改为实现 `Descriptor()`。
  - 失败场景：包装器只转发 `Descriptor()` 而工具只实现旧接口时，能力声明在包装后静默丢失（当前靠折叠逻辑兜底，删掉兜底前必须先改完所有实现）。
  - 验收：七个接口名在仓库中零引用；每个内置工具经 `tools/middleware.Wrap` 包装前后 `Descriptor()` 相等的表驱动测试；durable、中断、并发相关既有测试全部通过。
  - 结果：代码与文档零引用（仅 CHANGELOG 迁移表保留旧名）；`DescribeTool` 只读 `Descriptor()`；`FunctionToolBuilder.WithInterruptible` 改为 `WithMetadata`；`RunnableTool` 不再误报 `DurableCalls`；`TestWrappedToolForwardsDescriptor` 覆盖包装前后相等；`go test ./...` 全过。
- [x] **T1.7**：X1 重试因果验收测试（3.7 第 1 点）。
  - 失败场景：durable 重试时若 `IntentID` 被重新生成，审计会把一次调用当成两次，且无法从事件判断哪次是重放。
  - 验收：同一调用重试后 `IntentID` 相同、`SpanID` 不同、`Replayed` 为真的表驱动测试；首次执行 `Replayed` 为假。
  - 结果：`observe.SetIntentID` 在审批改写参数后由 Dispatcher 写入，值与 durable `InputHash` 相同。`TestDispatcherRetryCausality` 区分两种情形：失败后重试是真实重新执行，两次 `Replayed` 都为假、工具执行两次；完成后回放第二次 `Replayed` 为真、工具只执行一次。两种情形 `IntentID` 都相同，`SpanID` 都不同。原验收里写的“重试后 `Replayed` 为真”只对回放成立。只提交了 T1.4 中 `IntentID` 这一项，T1.4 其余字段仍按上条约定等 T2.3/T2.6 再提交。

**Phase 1 发版风险**：以上新增导出类型落在稳定包（`interfaces`、`core/state`、`core/observe`），目前除 `DescribeTool` 外没有内核调用方。不留兼容代码意味着形状可随 Phase 2 直接调整，但不宜单独发版：建议 Phase 1 与 Phase 2 中首个使用这些类型的任务（T2.3、T2.6）合并提交，按真实用法定型。

### Phase 2：清除双轨拦截，落地双层授权与上下文修复

- [x] **T2.1**：清除双轨工具筛选（随 T2.2 提交，`79f3572b`）。
  - 内容：删除顶层 `middleware/`（experimental），改写 `examples/advanced/observability`、`examples/advanced/tool-selector`；与 T2.2 同一提交删除 `core/middleware/advanced.go` 的 `ToolSelectorMiddleware` 与 `builder/tool_events.go:147` 对 `selected_tools` 的读取，改写 `examples/integration/langchain-phase2`；同步 `scripts/apicheck/` 与 `docs/architecture/IMPORT_LAYERING.md`。
  - 失败场景：同时配置两套选择器时，`state["tools"]` 的结果被静默忽略，只有 `selected_tools` 生效。
  - 验收：`selected_tools`、`ToolSelectorMiddleware` 与顶层 `middleware` 包在仓库中零引用；examples 全部编译。
  - 进度：顶层 `middleware/` 已删除（`examples/advanced/tool-selector` 一并删除，新示例随 T2.2 的 `ToolFilterHook` 补上；`examples/advanced/observability` 不再挂中间件），apicheck 分层与 `IMPORT_LAYERING.md` 已同步。`ToolSelectorMiddleware` 与 `selected_tools` 已随 T2.2 删除，`examples/advanced/tool-selector` 已用 `WithToolFilter` 补回。
- [x] **T2.2**：在 `builder/` 实现统一 `HookSpec` 流水线与步级 `ToolFilterHook`（A5 动态最小工具集 + `HookGraph` 冲突检验）。
  - 失败场景：多步任务第 2 步需要的工具在整轮静态筛选时被裁掉，模型只能放弃或乱用替代工具。
  - 验收：两步任务每步可见工具集不同的测试；两个 Hook 声明冲突时 `Build` 报错的测试；`monitor` 档只记录不拦截、`soft` 档拒绝转审批的测试；`PostTool` 挂 `FailClosed` 时 `BuildHookGraph()` 报错的测试。
  - 实现计划（2026-12-03）：
    1. `tools/hookspec.go` 定义 `HookStage`、`FailurePolicy`、`HookMode`（零值为 `enforce`）、`HookSpec` 与 `BuildHookGraph(specs) (HookGraph, error)`。放在 `tools` 是因为 `PreTool`/`PostTool` 由 `tools.Pipeline` 执行，`builder` 已依赖 `tools`，不新建包。图检查三条：`Name` 非空且全局唯一；同阶段 `Writes` 重叠报错；`PostTool` 声明 `FailClosed` 报错。`HookGraph.Order(stage)` 按 `Priority`、注册序导出控制顺序。→ 验证：表驱动测试覆盖三条报错与顺序导出。
    2. `tools.Pipeline.Pre/Post` 改为 `[]PreRule{Spec, Hook}`、`[]PostRule{Spec, Hook}`，旧 `[]PreHook` 字段直接替换。`gate` 按 `Spec.Mode` 变换裁决：`monitor` 一律放行并 `observe.Emit` 原裁决（含 Stop、Substitute）；`soft` 把 Deny 改为不带 `Grant` 的 Ask。`NewDispatcher` 调 `BuildHookGraph` 校验 Pipeline 内的规则。→ 验证：monitor 不拦截且有事件、soft 走审批的测试。
    3. `builder` 的 `WithPreStep`、`WithRequestHook`、`WithRequestError`、`WithTurnStopping` 改为接收 `HookSpec` + 钩子；`WithIdentifiedPreStep` 删除，身份由 `Spec.Name`+`Spec.Version` 给出并进入 PreStep 意图。新增 `WithToolFilter(spec, ToolFilterHook)`，阶段为 `ToolSelect`，每步在 final 收窄前执行，只能返回入参工具集的子集（越界报错），收窄结果与原因写入 `observe`，在持久运行中记入日志。`Build` 合并 builder 与 Dispatcher Pipeline 的 spec 调 `BuildHookGraph`。→ 验证：两步任务每步可见工具不同；冲突声明 `Build` 报错。
    4. 同一提交删除 `core/middleware/advanced.go` 的 `ToolSelectorMiddleware`、`builder/tool_events.go` 对 `selected_tools` 的读取；`examples/integration/langchain-phase2` 改用 `WithToolFilter`；补回 `examples/advanced/tool-selector`。→ 验证：`selected_tools`、`ToolSelectorMiddleware` 零引用；`go build ./...`、全量测试、`verify_imports`、`check_api_compat`（预期只多出本任务的删除项）。
    5. CHANGELOG 写“破坏性变更：钩子统一由 `HookSpec` 声明”迁移表；稳定包 PR 加 breaking-change 标签。
  - 进度（2026-12-03）：五步已在工作区完成，待提交。`ToolFilter` 只支持 `enforce`/`monitor` 与 `FailOpen`，`soft`、`FailClosed`、`FailEscalate` 只用于 PreTool；循环钩子的持久意图为 `goagent-loop-v1` + 按执行顺序的 `Name@Version`，在途持久运行升级后无法恢复，已写入 CHANGELOG。验证：`go build`、`go vet`、全量测试、`verify_imports` 通过；`check_api_compat` 只多出本任务的签名变更与删除项（PR 须加 breaking-change 标签）。下游 goagent-contrib（acp、httpagent、management）、goagent-examples、goagent-harness（preset、eval/swebench、tools/coding）升级时需按迁移表改写。
- [x] **T2.3**：升级 `tools/policy` 与 `tools/dispatcher.go`，打通 Layer 1/Layer 2 同一 provider、宿主侧元数据覆盖表、`ToolBindingSpec` 参数绑定与 `RequiresFreshState` 写前校验。
  - 失败场景：① MCP 远程工具自报 `DangerLow` 绕过审批；② 模型凭记忆填写过期的订单号写入。
  - 验收：两个场景各一条复现测试先失败后通过；被绑定字段不出现在模型可见 schema 的测试；崩溃后从 durable 日志重建 Cell 且 Provenance 完整的测试。
  - 实现计划（2026-12-04）：
    1. Layer 2 换成 provider：`DispatchConfig.Authorize` 删除，换成 `Authorization interfaces.AuthorizationProvider`，另加 `interfaces.AuthorizationFunc` 适配函数。`Principal` 与 `AuthorityScope` 经 `interfaces.PrincipalFrom`、`AuthorityScopeFrom` 从 ctx 取，只能由 `interfaces.BindAuthority` 写入（T1.4 未提交的 `observe.WithPrincipal` 并入此处，观测从同一键读取；T2.6 由 `execution.Scope` 写入）。授权点不变：参数校验后、日志判断前，`Meta` 为合并覆盖表后的元数据，`Args` 为绑定注入后的参数。`AuthDeny`、provider 报错、空或未知裁决一律中止（`CodeAccessDenied`，失败即关闭）；`AuthAsk` 交给准入阶段，作为一条不带 `Grant` 的 Ask 与 PreHook 的 Ask 合并审批（不提供会话授权）；没有 Pipeline 或审批人时按“需要审批但无审批人”拒绝。日志中已完成的调用不再询问；替代目标的 Ask 交给第二次 `gate`。→ 验证：deny 中止、ask 走审批、无审批人被拒、已完成调用回放不询问的表驱动测试。
    2. 宿主覆盖表：`DispatchConfig.MetadataOverrides map[string]MetadataOverride{Danger, PermissionScope, ReadOnly}`，登记即整体替换三项自报值；未知工具名、非法风险等级在 `NewDispatcher` 报配置错误。`ToolMetadata` 增加 `Remote`，由 `mcp/remote` 与 `a2a/remote` 的工具设置；`Remote` 且未登记的工具按 `DangerHigh`、非只读、无权限范围处理。`Descriptor()` 与 `Governance()` 给出合并后的值。→ 验证：失败场景 ① 的复现测试（远程工具自报 `DangerLow`、按风险要求审批的 provider 被绕过）先失败后通过；登记覆盖后按登记值裁决的测试。
    3. Layer 1：`tools.AuthorizeExposure(ctx, ts)` 对 `Dispatcher.Tools()` 返回的工具以 `Args == nil` 调同一 provider，去掉 `AuthDeny` 的工具（`AuthAsk` 保留，到 Layer 2 再审批）。builder 的 `filterTools` 在工具过滤器之前执行它，去掉的工具发 `tool_filtered`（路径 `authorization/<工具名>`）。持久运行中 Layer 1 的结果与过滤器结果写在同一条 `loop/tools/<步>` 记录里，意图加入 `authorization` 标识：模型轮意图包含工具定义，策略在恢复时变化若不落日志会让已完成的模型轮无法回放；Layer 2 在回放时仍会复核尚未完成的调用。被包装（如 `tools/middleware.Wrap`）的 Dispatcher 工具不在 Layer 1 覆盖范围内，写进 godoc。→ 验证：deny 工具不进入模型可见工具集、`ask` 工具保留的测试；持久运行恢复时沿用日志中的工具集。
       - 进度（2026-12-04）：已在工作区完成，待提交。`AuthorizeExposure` 与 Layer 2 共用 `Dispatcher.decide`（失败即关闭、panic 上报一致）；按参数裁决的 provider 须对 `Args == nil` 放行，`examples/llm/minimax-verify` 与 `evaluation/agentbench` 已按此改写。
    4. 参数绑定（与 3.3.1 的偏差：绑定由宿主在 `DispatchConfig.Bindings map[string]ToolBinding` 声明，而非工具自报——与覆盖表同理，坐标与预期来源属于宿主信任边界）：`ToolBinding{Inputs []InputBinding{Field, Cell state.CellRef, Producer}, Outputs []OutputBinding{Path, Cell, TTL, Immutable}}`。`MechanicalState` 经 `state.WithMechanicalState`/`MechanicalStateFrom` 从 ctx 取，声明了绑定而 ctx 无状态时报配置错误。
       - 输入：被绑定字段从模型可见 `ArgsSchema()` 的 `properties` 与 `required` 中去掉；日志意图与参数校验仍用完整 schema。模型自填被绑定字段、Cell 缺失、来源工具不符或已过期都是 `ArgumentError`（模型路径回给模型改正，不回退到模型生成的值）。注入在参数校验之前。
       - 输出：工具成功后在 `durable.Do` 闭包内按 `Path`（点分路径，读 `Result` 的 JSON 形式）生成 Cell：`Version` 为当前版本加一，`Provenance{ProducerTool, CallID, CapturedAt, ValidUntil = CapturedAt + TTL}`，与工具结果写进同一条日志记录（`journaledOutput` 增加 `goagent_cells`）。首次执行与回放都在解码后把这些 Cell 写回 `MechanicalState`，内容相同的 Cell 跳过（不可变 Cell 回放幂等）。路径缺失不写 Cell，发 `state_binding_missing` 事件；输出到已存在的不可变 Cell 在执行前拒绝。
       → 验证：失败场景 ② 的复现测试（模型凭记忆填写订单号被写入）先失败后通过；被绑定字段不出现在模型可见 schema 的测试；崩溃后用新的 `MechanicalState` 重放日志重建 Cell 且 Provenance 完整的测试。
       - 进度（2026-12-04）：已在工作区完成，待提交。补充约定：日志意图不含被绑定字段，已完成的调用在输入 Cell 过期后仍可回放（过期只对日志中已完成的 CallID 放行）；有输出绑定的调用必须带 `CallID`；`ReplaceWith` 替换后的结果与业务拒绝不产生 Cell；工具 `Reconcile` 取回的结果同样记录 Cell。恢复时宿主绑定运行开始时的 `MechanicalState`（通常为空），按序重放日志即重建。
    5. `RequiresFreshState`：声明它的工具必须有输入绑定，否则 `NewDispatcher` 报配置错误；执行前（准入与审批之后）复核注入的 Cell 仍在、未过期且版本未变，否则中止。→ 验证：审批等待期间 Cell 被新版本覆盖或过期后调用被拒的测试。
       - 进度（2026-12-04）：已在工作区完成，待提交。复核在执行槽位取得之后、`durable.Do` 之前，失效时以 `CodeConflict` 中止且不留日志记录，恢复后重新绑定与审批；“版本未变”按注入时的 `Version` 与 `CallID` 比较；`ReplaceWith` 替换后按目标工具的声明与注入值复核；日志中已完成的调用直接回放，不复核。
    6. 迁移全部 `Authorize` 调用方（`execution/governed.go` 改为要求 `Authorization`、`scripts/stabilitysoak`、`examples/llm/minimax-verify`、`examples/execution-governed`、`evaluation/agentbench`、相关测试）；`Governance().AuthorizationConfigured` 读 `Authorization`。CHANGELOG 写“破坏性变更：工具授权改为 `AuthorizationProvider`”迁移表，PR 加 breaking-change 标签。→ 验证：`Authorize` 字段零引用；通用验收全套。
       - 进度（2026-12-04）：已在工作区完成，待提交。调用方迁移随第 1 步完成，本步核对 `Authorize` 字段零引用，补 CHANGELOG 迁移表（含第 2 步的 `Remote` 与 `MetadataOverrides` 行为变化）；通用验收全套通过。T2.3 六步全部完成，已提交 `b9a4b91c`（连同 T1.1–T1.5）。
- [x] **T2.4**：将 `tools/pipeline.go` 的 `PreAsk` 审批等待与 `SessionGrant` 接入 `durable.Store`，按 3.4.1 的写入顺序与条件写落实单次消费。
  - 失败场景：① 进程在审批通过后、工具执行前崩溃，恢复后重复询问人工；② 重放已批准调用再次消费 `MaxUses: 1`，导致第二次正当调用被拒。
  - 验收：在“审批已写、intent 未写”与“intent 已写、结果未写”两个点注入崩溃的恢复测试；并发重放同一审批只消费一次的测试（`-race`）；持久化的会话授权按 `HookSpec.Name` 记录，调整钩子顺序后恢复的授权仍只匹配原钩子的测试（见 6.2）。
  - 实施方案（2026-12-04 调研，owner 选定 1a 2a 3a 4a）：
    - 现状：审批在 `Dispatcher.admit → Pipeline.gate → ask → approve` 中进行，位于 `tool/<CallID>` 日志之外；会话授权按 `preRules` 下标存在 `Pipeline.grants`（内存）；`durable.Store` 只有 `Lock/Load/Save/SaveAll`，没有条件写、List 与 Delete。
    - D1 审批记录：按调用写一条 durable 操作 `approval/<CallID>/<IntentHash 前缀>`，与 `tool/<CallID>` 同级。IntentHash 由工具名、`IntentVersion`、注入后的完整参数、绑定单元的 key 与版本、提出 Ask 的钩子名集合、`Principal.Subject` 与 `TenantID` 算出，与工具 intent 共用编码函数。先 `InspectOperation` 查已完成记录，有则直接采用；否则询问后写入，先写者胜。只有人的明确答复（允许一次、允许本会话、拒绝）记为完成，`ApprovalUnavailable` 与取消返回错误不落盘。`MaxUses: 1` 由“审批只绑定这一个 CallID”保证，不设计数器；状态、钩子集合或主体变化使哈希变化，换 id 重审。与 3.4.1 字面的偏差：不做跨存储 ID 的条件写，因为 `Store` 没有这个能力，硬做要改 `durable.Do` 或跨两个 ID 加锁。
    - D2 异步审批：Approver 在 `Resumable` 的审批操作内调用，可以直接调 `durable.AwaitInput` 让宿主暂停、恢复时取答复；`Approver` 接口不变。中断 Info 只放工具名、IntentHash、`Grant.Describe()` 与过期时间，不放参数明文。异步时 `ApprovalTimeout` 不起作用，过期由宿主以拒绝答复结束等待。并发合并遇到等待错误时，跟随者自己重新询问，不共享别人的续跑路径。
    - D3 会话授权：持久化（`HookSpec.Name`, Grant 的规范 JSON 摘要, `Describe()`, 过期时间, 主体）。恢复后只在“钩子本次提出的 Grant 与存档摘要相等”时放行，不调用 `Matches`：比内存语义窄，只会多问，不会放宽。按 SessionID 存一条快照，条目内带 Subject 与 TenantID；吊销写空快照；读时过滤过期，写时顺带清理；按（钩子名, 摘要）幂等。Principal 缺失或 Grant 无法序列化时只留内存。钩子改名使旧授权失效，写入迁移说明。
    - D4 授权存储：`Pipeline` 新增显式字段 `GrantStore durable.Store`，为 nil 时授权只在内存。不复用运行日志的 Store：会话跨运行，而日志 Store 常按运行划分。
    - 其余约束：PreHook 每次恢复都会重跑（准入在日志外），有副作用的钩子须幂等，写入 `Pipeline` 文档；替代调用的第二次 gate 用目标工具的 entry 与绑定单元算哈希。
  - 进度（2026-12-04）：已在工作区完成，待提交。与方案的差异：审批操作走 `durable.Do`（`Resumable`、`RetryFailed`、上限 1000 次），并发重放靠操作锁只问一次，未另做 `InspectOperation`；无人可答以失败记录落盘而非不落盘，效果相同（恢复后重问）。Grant 摘要为 `%T`、JSON 编码与 `Describe()` 的 sha256，编码失败或为 `{}`/`null` 时只留内存。`Grants`/`RevokeGrants` 改为带 ctx 并返回错误。超时与无人可答一样记为失败；回放的"允许本会话"只放行本次调用、不登记授权（吊销后不复活）；`RevokeGrants` 直接覆盖记录，损坏的记录也能清除，其余存储错误一律失败即关闭。验收测试在 `tools/approval_durable_test.go`：两个崩溃点、并发重放、无人可答与超时不入日志、意图变化（主体、租户、钩子集合、绑定单元版本）重新询问、`AwaitInput` 异步审批与并发等待、按钩子名匹配、持久授权匹配表、回放不复活授权、损坏记录可吊销、存储失败即关闭、登记幂等与过期清理。
- [x] **T2.5**：修复 `builder/contextpolicy/offload.go` final 轮还原，升级 `Compaction` 保护 `GoalAnchor` 与关键错误摘要。
  - 失败场景：长任务累计卸载内容超过上下文窗口，final 轮全量还原后请求被模型拒绝。
  - 验收：卸载总量超过 `MaxFinalRestoreTokens` 时输出不超预算、超出条目为首尾截断原文的测试；同输入两次 `Reduce` 字节一致；`Compaction` 后 `GoalAnchor` 原文仍在。
  - 进度：已实现。与 3.3.2 的偏差：`MaxFinalRestoreTokens` 默认 0 表示不限，而不是“模型上下文剩余预算”——builder 没有上下文窗口的概念，沿用 Compaction“上限由调用方定”的约定；预算须够每条结果留一个省略标记。锚点经 `contextpolicy.AnchorMessage` 进入对话，宿主负责注入；T3.1 落地后改由 `UnifiedState` 自动注入。
- [x] **T2.6**：升级 `execution/scope.go` 与 `execution/governed.go`，强制绑定 `Principal`、`AuthorizationProvider` 与三平面状态，实现 3.1.2 的只收窄规则。
  - 失败场景：工具实现内部用新 context 覆盖 `Principal`，以更高权限调用下游工具。
  - 验收：再次 `Bind` 扩大权限返回错误的测试；绕过 `Bind` 直接改 context 后 Dispatcher 入口拒绝的测试。
  - 进度：身份与权限已实现，三平面状态推迟到 T2.7/T3.1（依赖 `UnifiedState`）。`WithPrincipal`/`WithAuthorityScope` 删除，改为 `interfaces.BindAuthority`：私有键，首次绑定为根，之后只能收窄，放宽报 `AuthorityBindingError`，不自动取交集。顺带修复 `Narrow` 的三处放宽（改写父级资源范围、空交集变不限、未知风险等级降为 low）。与 3.1.2 的偏差：`Config` 只加 `Principal`、`Authority`，不加 `Authorizer`——授权提供方已在 `DispatchConfig.Authorization`，再放一份就有两个来源；`NewScope` 不要求 `Principal`，只有 `NewGovernedBuilder` 要求。"绕过 `Bind`"的拦截沿用治理装配已有的 Scope 标记检查：标记是未导出类型，`Bind` 只在绑定成功后写入，在 `context.Background()` 上自建根绑定没有标记，模型请求与授权都被拒，因此入口不另做身份复核。单独使用的 `tools.Dispatcher` 识别不了新建的根绑定，由宿主在入口绑定，已写入指南。
- [x] **T2.7**：13 个非测试文件从 `AgentState` / `TypedState` 迁移到 `UnifiedState`，同一提交删除这两个类型。
  - 失败场景：机械参数、叙事与计划混在同一个 `map` 里，Compaction 摘要会连带压掉机械参数，工具读到的是模型复述后的值。
  - 验收：两个类型在仓库中零引用；`Compaction` 后机械参数原值不变的测试。
  - 进度：`AgentState`、`TypedState`、`state.State`、`core.State` 与 `MockState` 删除，Builder 去掉类型参数，`NewSimpleBuilder` 为唯一构造函数，`NewAgentBuilder` 与 `SimpleAgentBuilder`/`SimpleAgent` 别名删除。`WithState` 接收 `*state.UnifiedState`，执行时把机械平面绑定到 ctx，宿主已绑定则返回 `CodeInvalidConfig`，外层 Agent 绑定的由嵌套 Agent 遮蔽；`WithSessionState` 原地恢复。中间件业务上下文改走 `MiddlewareRequest.Metadata`，`last_response`/`last_timestamp` 删除，指标 `state_size` 改为 `mechanical_cells`。与原方案的偏差：不新增 `WithGoal`，目标直接来自 `WithState` 的 `GoalAnchor`，避免目标有两个来源；快速构造函数（`ChatAgent` 等）的参数改写入元数据，不再写状态。验收测试：`builder/compaction_test.go` 的 `TestCompactionKeepsMechanicalState`。
  - 方案（2026-12-04 确认）：builder 去掉状态泛型，直接持有 `*state.UnifiedState`，不另设业务 KV。
    - 删除 `state.State` 接口、`AgentState`、`TypedState`/`StateSchema`、`core.State`/`core.AgentState` 别名、`mocks.MockState`。
    - `AgentBuilder[S]`/`ConfigurableAgent[S]` 改为非泛型 `AgentBuilder`/`ConfigurableAgent`；删除 `NewAgentBuilder[S]` 与 `SimpleAgentBuilder`/`SimpleAgent` 别名，唯一构造函数为 `NewSimpleBuilder`。`execution.ConfigureBuilder`、`plugin.Install` 随之去掉类型参数。
    - `WithState(*state.UnifiedState)`；未设置时为 `state.NewUnifiedState(state.GoalAnchor{})`。目标锚点由宿主经 `NewUnifiedState(anchor)` 给出，注入 Prompt 仍归 T3.1。
    - 每次执行把 `UnifiedState.Mechanical` 经 `state.WithMechanicalState` 绑到 ctx，Dispatcher 的参数绑定不再需要宿主手工接线；ctx 中已有宿主绑定的机械状态时报配置错误，避免两个来源；外层 Agent 绑定的（以私有键记录）由嵌套 Agent 遮蔽，供 Supervisor 成员与 Agent 作工具时使用。
    - `MiddlewareRequest.State`/`MiddlewareResponse.State` 类型改为 `*state.UnifiedState`；builder 不再写 `last_response`/`last_timestamp`（叙事进会话日志，不进状态）；`DynamicPromptMiddleware`、`RateLimiterMiddleware` 的业务键改从 `Metadata` 读。
    - 预设构造函数（`ChatAgent` 等）删除只写不读的状态键；`GetMetrics` 的 `state_size` 改为 `mechanical_cells`。
    - `WithSessionState` 序列化 `UnifiedState`（三平面与污点集合），不再要求状态类型实现编解码接口。
- [x] **T2.8**：按 3.1.1 实现污点传播，依赖 T2.3 的覆盖表与 T1.5 的污点集合字段。
  - 失败场景：模型读取一封含注入指令的邮件后调用写工具转账，授权层只看到正常参数，放行。
  - 验收：读取不可信来源后调用非只读工具得到 `AuthAsk` 的测试；只读工具不受影响的测试；未读不可信内容时行为不变的测试；崩溃恢复后污点仍在的测试；`ToolOutput.Labels` 有非测试读取方；本会话已有“本会话允许”授权时，污点出现后同一调用仍须审批的测试；污点出现前后的两个同参并发调用不共用一次审批的测试（`-race`）。
  - 现状（2026-12-04 核实）：`UnifiedState.AddTaint`/`TaintedBy` 已有且随 `WithSessionState` 持久化，但没有调用方；`AuthRequest` 无 `TaintedBy`；builder 只把 `Mechanical` 绑到 ctx，Dispatcher 拿不到污点集合；`ToolOutput.Labels` 无读取方；审批合并键为“会话 + 工具 + 参数”（`tools/pipeline.go` `approve`）；`authorizationAsk` 不带 `Grant`，会话授权覆盖不到它。
  - 方案（2026-12-04 owner 确认，四个取舍点均按推荐）：
    1. **信任来源**：`ToolMetadata` 增加 `UntrustedOutput`（工具自报，只能把自己标为不可信）；`MetadataOverride` 增加同名字段，与 `Danger` 等一起整体替换自报值，是宿主把工具改回可信的唯一途径；未登记的 `Remote` 工具按不可信处理。工具结果 `Labels["trust"] == "untrusted"` 时追加污点，可信工具也适用（只能加不能减）。污点标签为 `tool:<名称>`，结果带 `Labels["source"]` 时另加 `source:<值>`。
    2. **ctx 绑定**：`core/state` 增加 `WithUnifiedState`/`UnifiedStateFrom`，builder 在绑定机械状态的同一处绑定整份状态，宿主绑定与嵌套遮蔽规则与机械状态相同。未绑定状态时（单独使用 Dispatcher）不跟踪污点，写入指南。
    3. **传播与持久化**：Dispatcher 在 `durable.Do` 的执行体内把计算出的污点标签写入结果 `Labels`，随结果进入同一条日志记录；交付结果（首次执行与回放共用路径）时读取 `Labels` 调用 `AddTaint`。崩溃恢复靠回放日志重建，跨进程会话靠 `WithSessionState`。
    4. **裁决**：`AuthRequest` 增加 `TaintedBy`。Dispatcher 内置默认：污点非空且工具非只读时，追加一个独立的 `taintAsk`（不带 `Grant`），与 provider 的裁决合并——provider 返回 Deny 仍中止，返回 Allow 也不能撤销 `taintAsk`；不配 provider 时同样生效。没有审批人时按现有规则拒绝回模型。宿主要更严（直接 Deny）在 provider 里按 `TaintedBy` 判。6.2 提到的“独立 PreTool 钩子”不再采用：Dispatcher 已持有合并后的元数据，放在钩子里要求宿主手动挂载，漏挂即失效。
    5. **会话授权与合并键**：`taintAsk` 不带 `Grant`，`granted` 对它恒不命中，已有“本会话允许”也须再审批；审批合并键加入本次 Ask 的钩子集合，污点前后的同参调用不再共用一次审批。
    6. **生命周期**：污点随 `UnifiedState` 存在，不在每次运行开始时清空——之前读入的不可信内容仍在会话历史里；宿主换新状态即清除。
    7. 同一提交删除 `Labels` 注释里的“尚未传播”，CHANGELOG 记破坏性变更（读过不可信结果后，非只读工具调用需要审批）。
  - 进度：按上述方案实现。`tools/search`、`tools/http` 的工具声明 `UntrustedOutput`；Dispatcher 只在成功且未被拒绝的结果上打标签，作用于副本；Reconcile 找回的结果同样打标签；替代调用按目标工具检查。污点 Ask 的钩子名为 `" taint"`（前导空格，`HookSpec.Name` 不允许，不会与宿主钩子冲突）。builder 的宿主绑定检查同时覆盖 `WithMechanicalState` 与 `WithUnifiedState`。限制：`WithTools` 直接调用工具、不经 Dispatcher，不记录也不检查污点，需要污点治理的宿主用 `WithDispatcher`（已写入执行治理指南）。测试：`tools/taint_test.go`、`builder/session_state_test.go`（`TestExecuteRejectsHostBoundState`、`TestNestedAgentPropagatesTaint`）。
- [x] **T2.9**：按 3.4.3 改造 `workflow/parallel.go`、`workflow/durable_parallel.go` 与 `multiagent` 并行/Supervisor 的分支结果语义（`breaking-change`）。
  - 失败场景：五路检索中一路超时，其余四路已成功的结果全部丢弃，整次运行失败；或恢复后已完成分支被重跑，副作用重复。
  - 验收：`All`/`Any`/`Quorum` × `FailFast`/`Isolate` 的表驱动测试；被取消分支 `Err` 非空；部分失败时返回值带失败分支列表；在一个分支完成后注入崩溃，恢复时该分支不再执行的测试；旧 `Merge` 签名零引用。
  - 现状（2026-12-04 核实）：`runParallel` 首错取消全部分支，全部成功才调 `Merge(ctx, base, []T)`；`runDurableParallel` 已按分支名把成功结果写入 `parallelCheckpoint.Outputs`，恢复只派发缺失分支，失败分支不记录、下次重跑；`durable.Waits` 汇总后上抛、不算失败。`multiagent.ParallelConfig` 复制一份 `Clone`/`Merge`，`MergeTurns` 是内置合并；`SupervisorTools` 把成员错误作为工具错误上抛，未开 `WithToolErrorFeedback` 时整次运行中止。`core.StreamEvent` 与 `observe.Event` 都没有失败分支字段。
  - 方案（2026-12-04 owner 确认，四个取舍点均按推荐 A）：
    1. **类型**：`FailureArtifact{Branch string; Code string; Message string; Attempt int}` 放在 `core`（`StreamEvent` 要带它，`core` 不能依赖 `workflow`）；`BranchResult[T]`、`Completion`、`CompletionMode`、`BranchErrorPolicy` 放在 `workflow`，`multiagent.ParallelConfig` 直接用这些类型。`Code` 取 `agentErrors` 错误码；被取消分支的错误为 `ErrBranchCanceled`（错误码 `CONTEXT_CANCELED`）。
    2. **签名**：`workflow.ParallelConfig[T]` 与 `multiagent.ParallelConfig[T]` 的 `Merge` 改为 `func(ctx, base T, results []BranchResult[T]) (T, error)`，增加 `Completion` 字段；结果按注册顺序、每个分支一项（含失败与被取消）。`MergeTurns` 改为新签名：成功分支照旧追加，失败分支追加一条注明分支名与失败原因的轮次。同一提交删除旧签名与全部调用。
    3. **完成策略**：零值为 `All + FailFast`，等同现语义。`N` 只对 `Quorum` 生效，须满足 `1 ≤ N ≤ 分支数`，构图时校验。整体成功条件：`All` 全部成功、`Any` 至少一个、`Quorum` 至少 `N` 个；不满足时返回汇总全部失败分支的错误，`Merge` 不调用。
    4. **披露**：分支失败发 `branch_end` 流事件并带 `Failure`；`observe` 的 branch 事件按错误类别结束；整体成功时失败列表由 `Merge` 写进返回值（见取舍点 1），节点事件不另加计数——逐分支的 `branch_end` 已足够，调用方按需累计。从未派发的分支不发事件。
    5. **durable**：`parallelCheckpoint` 增加 `Failures map[string]FailureArtifact`；旧检查点不兼容（实验期数据，CHANGELOG 说明）。`durable.Waits` 仍不算失败。
    6. **Supervisor**：见取舍点 4。工具结果统一编码为 `{"output": …}`，失败时为 `{"output": null, "failure": {…}}`，首次执行与日志回放文本一致。上抛的错误：`ctx` 已取消、`durable.Waits`、`PanicError`、预算耗尽、等待/审批/关注/租约丢失/锁不可用/范围撤销错误码，以及会话工厂错误。
    7. 同步 README（中英）、`workflow/README(_CN)`、多智能体指南（中英）、架构文档、示例与 CHANGELOG 破坏性变更段。
  - 进度：按上述方案实现。协调逻辑集中在 `workflow/branch.go` 的 `tally`/`coordinate`，内存与持久两条路径共用；持久检查点新增 `failures`、`attempt`（≥1）、`failed`，缺 `attempt` 的旧检查点按损坏拒绝。成员输出为 nil 报 `CodeInvalidOutput`。测试：`workflow/branch_test.go`（完成策略矩阵、配置校验）、`workflow/durable_parallel_test.go`（同一尝试内恢复不重跑、新尝试重跑失败分支）、`multiagent/supervisor_tools_test.go`（`TestSupervisorToolsMemberFailure`、`TestSupervisorToolsMemberFailureReplay`）、`multiagent/parallel_test.go`、`multiagent/text_test.go`。
  - 取舍点：
    1. **部分失败进入返回值的方式**：(A，推荐) 由 `Merge` 负责——它拿到全部 `BranchResult`，签名迫使调用方处理失败，`MergeTurns` 示范写法；框架另在流事件与 observe 事件披露。(B) 整体成功时框架额外返回一个携带失败列表的错误——调用方要区分“成功但带错误”，与现有 `(T, error)` 约定冲突。
    2. **`Any`/`Quorum` 的提前取消**：(A，推荐) 两种策略都在结果已定时取消剩余分支：达标后取消其余（对冲语义）；`FailFast` 下失败数使达标不可能时取消其余。被取消分支 `Err` 为取消原因、`Failure.Code=canceled`。(B) 达标后仍等全部分支跑完——省不了时间，只多拿结果。
    3. **durable 下失败分支是否重跑**：(A，推荐) 失败写入 `Failures`，同一次尝试内崩溃恢复不重跑；节点整体失败后再次调用视为新尝试，清空 `Failures` 重跑失败与被取消分支，`Attempt` 加一。(B) 失败不落盘，恢复一律重跑——失败分支若有副作用会重复执行。
    4. **Supervisor 成员失败**：(A，推荐) 成员失败作为工具成功结果回给模型，编码为 `{"output":…,"failure":{…}}`，模型可换成员或改写任务；中断、等待与取消照旧上抛。(B) 仍作为工具错误上抛，只在错误里附 `FailureArtifact`——未开 `WithToolErrorFeedback` 时一个成员失败仍中止整次运行。
- [x] **T2.10**：按 3.4.4 实现 `HookSpec` 停止信号与 `LoopExhaustedError`（依赖 T2.2）。
  - 失败场景：模型对同一参数反复调用失败的工具直到轮次耗尽，宿主只拿到一段字符串，不知道试过什么。
  - 验收：耗尽时 `errors.As` 取到 `Attempts` 且数量与实际调用一致的测试；Hook 发出停止信号后本轮不再调用模型的测试；未启用时行为不变。
  - 下游跟进（harness，不阻塞）：`loop-detect` 改用停止信号并以 `LoopExhaustedError` 结束。
  - 现状（2026-12-04 核对）：`builder/tool_events.go` 的 `exhausted()` 返回 `CodeExecutionLimit` 的 `*AgentError`，只带最近一次工具失败的文本；停止只有两条路：PreStep `Halt`（以给定答复**成功**结束，harness `loop-detect` 的 `HaltRepeats` 用它）与 `tools` 的 `PreStop`（单次工具调用粒度，返回 `*StopError`）。
  - 实现计划（owner 2026-12-04 选定全部推荐项 1A/2A/3A/4A）：
    1. `builder/loop_exhausted.go` 新增 `LoopExhaustedError{Code, Rounds, Hook, Reason, LastFailure, Attempts []ToolAttempt}` 与 `ToolAttempt{Round, Tool, Args, Code}`，实现 `ErrorCode()`，`GetCode` 照常可用；`Error()` 不含参数。→ 验证：`errors.As` 与 `GetCode` 的测试。
    2. `runToolEvents` 按模型请求顺序记录每个工具调用：成功为空码；`Rejected` 为新增 `CodeToolRejected`；参数错误 `CodeToolValidation`；其余失败 `CodeToolExecution`；经 `ToolErrorFeedback` 转换的错误取原错误码；未提供的工具 `CodeToolNotFound`、非对象参数 `CodeToolValidation`（未执行也记录）。持久恢复时工具结果回放，记录随循环重建，无需另行落盘。→ 验证：耗尽时 `Attempts` 数量与顺序与实际调用一致（含并发批次）。
    3. 全部 `exhausted()` 出口改返回 `*LoopExhaustedError`（`Code=CodeExecutionLimit`）；最终回答回合仍返回工具调用的包装保留。
    4. 停止信号：见取舍点 1。停止后本步不请求模型，返回 `Code=CodeLoopStopped` 的 `*LoopExhaustedError`，`Hook` 为发出者的 `Spec.Name`；持久运行中随该步 PreStep 记录回放。→ 验证：Hook 停止后模型请求数不变；恢复后同样停止；未注册停止时行为不变。
    5. 同步 CHANGELOG 破坏性变更、`docs/guides` 中英文档与 harness 跟进说明。
  - 取舍点：
    1. **停止信号的载体**：(A，推荐) `PreStepResult` 增加 `Stop string`（原因），与 `Halt` 互斥；PreStep 已按 `HookSpec` 注册、已入日志，`loop-detect` 已挂在这里。(B) 新增 `WithLoopGuard(spec, hook)` 阶段，钩子收到结构化 `Attempts`——多一个阶段与日志键。(C) 复用 `tools.PreStop` 并把 `*StopError` 转成 `LoopExhaustedError`——只能在工具调用时停，且混同治理停止与循环停止。
    2. **`Attempts` 的范围**：(A，推荐) 本次运行中模型请求的全部工具调用，含未执行的无效调用。(B) 只记实际执行的调用。
    3. **参数摘要**：(A，推荐) 规范化 JSON 截断到 200 字符，只在字段里，`Error()` 不输出。(B) 只存 SHA-256 摘要——不泄漏但宿主与上级 Agent 读不懂。(C) 两者都存。
    4. **钩子是否拿到 `Attempts`**：(A，推荐) 不给，`Step` 不变，钩子照旧读消息历史——不加未被要求的接口。(B) `Step` 增加只读 `Attempts`。
  - 进度：按上述方案实现。`builder/loop_exhausted.go` 定义类型与分类函数 `attemptCode`；`runToolEvents` 的五个耗尽出口都返回 `*LoopExhaustedError`。实现中补充一点：模型请求了但不会执行的调用同样记入 `Attempts`——额度不足以读取结果时记 `CodeExecutionLimit`，最终回答回合（不提供工具）仍返回工具调用时记 `CodeToolNotFound`。PreStep 日志记录新增 `hook` 字段（`omitempty`，旧记录可读）。测试：`builder/loop_exhausted_test.go`（顺序/并发/额度不足三种 `Attempts` 记录、`Stop` 各分支、持久回放不再调用钩子、工具与模型）。
- [x] **T2.11**：按 3.7 第 3 点为 `core/budget` 增加 `Parent` 聚合池与冻结开关。
  - 失败场景：同一租户并发启动多次运行，每次都在单次预算内，合计远超租户额度。
  - 验收：两次运行共享 `Parent` 时合计超额被拒的并发测试（`-race`）；durable 重放不重复扣减的测试；冻结后新预留全部拒绝、已在跑的运行在下一次预留时停止的测试。
  - 现状（2026-12-04 核对）：
    - `core/budget` 只有单次运行层。`Controller` 在一次 `transaction` 里锁运行记录（durable 时用 `Store.Lock`），校验持久的 `Config` 与内存一致，然后改账本。
    - 账本有四个维度：模型请求 `Entries`、预估 Token（`Estimate` 之和）、工具执行 `Tools`、Agent 调用 `AgentCalls`。
    - 预留从不退还：`RecordEvidence` 只记实际用量，不减预估。所以 3.7 说的“结算时同时扣减”在现有语义下就是两层同步记账，没有退款路径。
    - 重放判重靠预留键：同一键再次预留返回 `ErrReservationExists`，回放已完成的步骤不会再调用预留。
    - `New`/`NewDurable` 在包外有 9 处调用：management 3 处，evaluation、scripts、examples 共 6 处。
    - 有 5 处按 `ErrModelBudgetExceeded` 判定“预算耗尽、停止且不回给模型”：`builder/tool_events.go:507`、`builder/contextpolicy/compaction.go:221`、`multiagent/supervisor_tools.go:101`、`memory/background_budget.go:95`、`management/worker.go:865`。
  - 实现计划（owner 2026-12-04 选定全部推荐项 1A/2A/3A/4A/5A）：
    1. 新增 `core/budget/pool.go`，提供 `Pool` 与以下接口：
       - 构造：`PoolConfig{Key, MaxModelRequests, MaxReservedTokens, MaxToolCalls, MaxAgentCalls, TokenPolicyVersion}`，`NewPool(cfg)` 建内存池，`NewDurablePool(cfg, store)` 建持久池。
       - 冻结：`Freeze(ctx, reason)` 与 `Unfreeze(ctx)`，冻结状态持久化在池记录里。
       - 查询：`Snapshot(ctx)` 返回四维合计、运行数、冻结状态与原因。
       - 池记录的存储 ID 是 `sha256([Key, "budget-pool"])`。
       → 验证：构造参数校验与冻结往返的表驱动测试。
    2. 运行挂接池：见取舍点 1。约束如下：
       - 运行与池必须同为内存或同为持久，否则构造失败。
       - 池限 Token 时，运行的 `TokenPolicyVersion` 必须与池相同。
       - 运行账本持久化所挂的池键。恢复时换池或去掉池，按“预算配置或记录已变”拒绝。
    3. 带池运行的写事务：
       - 锁顺序：先锁运行，后锁池。池不反向取运行锁，所以不会死锁。
       - 运行层照旧校验并改账本，然后在池记录里把本运行的用量快照覆盖为改后的四维合计，再按池限额与冻结状态判定。
       - 写入顺序：先写池，后写运行。
       - 只读事务（`Remaining`、`Snapshot`）不写池。`Remaining` 返回两层余量的较小值，池冻结时返回 0。
       → 验证：两次运行共享池、`-race` 并发预留，合计超额被拒且池合计等于各运行账本之和。
    4. 判重与崩溃，见取舍点 3：
       - 池内用量是各运行快照之和，快照每次都由运行账本重新计算后覆盖写入。
       - 重放时运行层按键判重，没有新预留，池里也就没有新增。
       - 如果在“写池”和“写运行”之间崩溃，池会多算一次。该运行下一次事务会覆盖纠正；运行不再恢复时就保持多算，与运行层“崩溃不退还”的保守语义一致，不会少算。
       → 验证两个场景：
         - durable 重放同一组预留后，池合计不变。
         - 用会在第二次 `Save` 失败的 Store 模拟崩溃，恢复后池合计等于运行账本。
    5. 冻结与超额的错误：见取舍点 4。已在跑的运行在下一次预留（模型、工具或 Agent 注册）时收到错误；builder 不把它回给模型，以错误结束本次运行。
       → 验证：冻结后新运行和在跑运行的下一次预留都被拒，模型请求数不再增加；`Unfreeze` 后恢复预留。
    6. 同步文档：
       - `core/budget/README(_CN).md`；
       - `errors` 码表（中英）；
       - CHANGELOG 破坏性变更段：`New`/`NewDurable` 签名变更，用 breaking-change 标签。
  - 取舍点：
    1. **运行挂接池的方式**：
       - (A，推荐) `New(config, opts ...Option)`、`NewDurable(config, store, opts ...Option)`，新增 `WithParent(*Pool)`。
         - `Config` 不变，模型意图标识不受影响。
         - 现有 9 处调用源码不用改；签名变了，API 检查会报，按破坏性变更处理。
       - (B) `Config` 增加 `Parent string` 存池键，池句柄另经构造参数传入。池键会进入 `Config` 与意图标识，且两处要保持一致。
       - (C) `Config.Parent *Pool`，标 `json:"-"`。这破坏 `Config` 的可比较持久校验和意图标识。
    2. **池额度的语义**：
       - (A，推荐) 累计额度：池只增不减。按时间窗（如租户 + 日期）由宿主轮换池键，内核不含时间逻辑。
       - (B) 在途并发上限：运行结束要释放额度，而单次运行层从不释放，两层语义对不齐。
    3. **池的判重与存储**：
       - (A，推荐) 池记录按运行存四维用量快照，每次覆盖写入。
         - 判重完全复用运行层。
         - 记录大小随运行数增长，不随请求数增长。
       - (B) 池记录存全部 `(RootKey, 预留键)` 集合。四个维度的判重都要在池里再写一遍，记录随请求数增长。
    4. **冻结与池超额的错误形态**：
       - (A，推荐) 新增两个哨兵：`ErrPoolBudgetExceeded`（`CodeBudgetExceeded`）与 `ErrBudgetFrozen`（新码 `CodeBudgetFrozen`）。
         - 上述 5 处改用一个辅助函数 `agentErrors.IsBudgetStop(err)`，按身份匹配三个预算哨兵。
         - 宿主能分清是单次预算用完、租户额度用完，还是被冻结。
       - (B) 让新哨兵 `Is` 到 `ErrModelBudgetExceeded`，现有 5 处不用改。但这违反 `SentinelError` 的约定（不做类别 `Is`，各哨兵身份独立）。
       - (C) 全部复用 `ErrModelBudgetExceeded`。改动最少，但宿主分不清 Kill Switch 和额度耗尽。
    5. **池限额是否作为持久身份**：
       - (A，推荐) 不作为。池记录只存用量与冻结状态，每次判定用当前 `PoolConfig` 的限额，宿主可随时调整额度。调低后，已超出的部分不回滚，只拒绝新增。
       - (B) 像 `Config` 一样持久并比对。调额度只能换池键，等于把用量清零。
  - 进度：按上述方案实现，`core/budget/pool.go` 定义池，`Controller.transaction` 在写事务里结算到池。实现中定下三点：
    - “新的消耗”按运行账本在本次事务前后的四维用量判定，不按池里可能多算的快照判定。所以冻结拒绝一切有增长的写事务，包括登记新的 Agent 调用；只回填已有预留的用量照常成功。
    - memory 后台维护把 `ErrPoolBudgetExceeded` 当作窗口内额度耗尽；冻结不当作耗尽：派生记 `budget_frozen`、抽取任务保持待处理，均不计失败次数，下一轮重试。冻结是临时开关，不应把窗口阻塞到池键轮换，也不应把派生暂停或把任务置为失败。
    - management 任务记录：池冻结记 `ErrorKind` `budget_frozen`，其余预算停止仍为 `budget_exhausted`。
    - 内存池按 `RootKey` 区分运行，同一内存池上重复的 `RootKey` 构造时拒绝（内存账本各自独立，否则会互相覆盖池里的用量）；持久运行同 `RootKey` 共用账本，不受影响。持久运行恢复时池键必须一致，池键轮换后不能续跑，报错写明两个池键。

### Phase 3：编排升级、写回门禁与 `multiagent` 重构

- [x] **T3.1**：在 `workflow/` 与 `builder/` 实现 `PlanStep` DAG 调度、运行期局部 Replan 与 `StructuralWritebackGate`（`APPLIED / BLOCKED / NOOP`）。
  - 失败场景：中间步骤失败后整份计划重来，已完成步骤的副作用被重复执行。
  - 验收：Replan 只替换失败节点及其下游、已完成节点不重跑的测试；`needs_review` 步骤的下游保持 `blocked` 的测试；写回门禁七项检查各至少一条阻断用例，`APPLIED`/`BLOCKED`/`NOOP` 各一条测试，`APPLIED` 结果带回执与撤销句柄。
  - 现状（2026-12-04 调研）：
    - 台账已有：`core/state/planes.go` 的 `PlanWorkspace` 校验环、未知依赖、`completed` 不可替换、`needs_review` 只能经 `Review` 离开；`ReadySteps` 只按依赖过滤，不会把下游标为 `blocked`。
    - 绑定与回执 Cell 已有：`tools.ToolBinding`（`tools/binding.go`，T2.3）把输出写成 Cell，与工具结果同一条 durable 记录。
    - 验证可复用 `interfaces.ExternalAcceptanceProbe`（`interfaces/probe.go`），`AcceptanceFailed` 即进入 `needs_review`。
    - 并行与隔离可复用 T2.9 的 `workflow.Completion`、`BranchResult`、`core.FailureArtifact`；`AddParallel` 的分支在构图时固定，不能直接承载运行期变化的 DAG。
    - 门禁缺的前置：输出 schema（只有 `ArgsSchema`）、参数到 `ResourceScopes` 的映射、写入内容中引用 ID 的声明、`GoalAnchor` 中必含对象、“已验收结果”集合、待写入与当前值的比较器、`UndoRef` 与幂等键声明。
    - harness `effects`（`goagent-harness/effects/effects.go`）是“决定与待办同提交、提交后异步执行”的外发队列，`Reconcile` 只返回 `applied bool`，不产生回执；内核 durable 意图日志是同步工具调用的记录。两者不重复，回执类型由内核定义，`effects` 映射过来（定位文档 4.4）。
  - 方案：拆为两个子任务，各自验收、各自提交。
    - **T3.1a DAG 调度与局部 Replan**：
      1. `PlanWorkspace.Replan(failedID, replacement)`：算出失败步骤及其全部后代，替换范围外的步骤须逐字不变，再走 `SetSteps` 已有的保护。
      2. `workflow` 新增计划执行器：每批取就绪步骤并行执行（复用 `Completion` 与并发上限），失败步骤记 `failed` 并交给宿主的 `Replanner`；验证失败记 `needs_review`，其下游标 `blocked`；`MaxReplans` 与预算哨兵限制重规划。
      3. `builder` 提供步骤执行适配器：每个步骤跑一次 Agent 循环，模型可见工具按 `AllowedTools` 收窄，预算共用同一个 `core/budget.Controller`。
      4. 持久：步骤结果按 `plan/step/<id>/<attempt>`、Replan 结果按 `plan/replan/<n>` 写 durable 记录，恢复时已完成步骤取回结果、不重跑。
      - 测试：Replan 只替换失败步骤及后代且已完成步骤只执行一次；替换范围外的步骤被拒；`needs_review` 下游为 `blocked` 且 Replan 不能重置；崩溃恢复不重跑已完成步骤；`MaxReplans` 用尽与预算耗尽时停止。
    - **T3.1b 结构写回门禁**：宿主在 `Dispatcher` 按工具声明 `WritebackSpec`，对非只读工具裁决七项检查；回执与撤销句柄写成 Cell 并随结果返回。方案见下方“T3.1b 方案”。
      - 测试：七项各一条阻断用例；`APPLIED`/`BLOCKED`/`NOOP` 各一条；`APPLIED` 带回执与撤销句柄；重放同一调用不重复写回。
  - 取舍点（T3.1a，owner 2026-12-04 全选推荐 A）：
    1. **计划执行器放哪层**：
       - (A，推荐) `workflow` 放通用执行器，按 `StepExecutor` 接口调步骤；`builder` 提供基于 Agent 循环的执行器。复用 T2.9 的并行与失败产物；`workflow` 增加一块导出面（增量）。
       - (B) 只在 `builder` 做“计划驱动循环模式”。改动集中，但并行、隔离与检查点要在 `builder` 再写一遍。
    2. **谁出新计划**：
       - (A，推荐) 宿主注入 `Replanner(ctx, failure, steps) ([]PlanStep, error)`，可由探索 Agent 实现；内核只校验与执行。
       - (B) 内核内置“让模型重规划”的提示词与调用。提示词进内核，违背 where-prompt-engineering-fits 的采纳结论。
    3. **验证由谁判定**：
       - (A，推荐) 复用 `ExternalAcceptanceProbe`：执行器在步骤成功后调用，`Failed` 记 `needs_review`，`Inconclusive` 记 `needs_review` 并带原因，探针缺省时步骤自报成功即 `completed`。
       - (B) `StepExecutor` 返回值自带验证结论。少一个依赖，但把验证交给执行方自评，与“外部回执优先”冲突。
    4. **Replan 次数上限**：
       - (A，推荐) 执行器配置 `MaxReplans`（默认 0 即不重规划，须显式开启），并计入持久意图；重规划的模型调用另走预算控制器。
       - (B) 只靠预算控制器限制。重规划不调模型（如宿主规则生成）时没有上限。
    5. **同批就绪步骤是否并行**：
       - (A，推荐) 默认串行（`MaxConcurrency` 1），宿主显式调大才并行；有依赖的步骤本就不会同批，台账已拒绝两者同时 `running`。
       - (B) 默认全部并行。吞吐高，但多数宿主的步骤共享工作目录或外部系统，默认并行易冲突。
  - 进度（2026-12-04）：T3.1a 已提交（96519791）；T3.1b 已实现，差异见 T3.1b 方案后的“T3.1b 实现与方案的差异”。T3.1a 实现与方案的差异：
    - durable 键：步骤为 `plan/step/<代次>/<id>/<attempt>`，代次是该步骤由第几次 Replan 产生（初始计划为 0）。Replan 可能产出与旧步骤同 ID 的新步骤，不带代次会命中旧记录。重规划为 `plan/replan/<n>/<try>`，`try` 是该次重规划因预算停止的次数，解冻后以新键重新调用 Replanner，而不是回放失败记录；探针 `OutcomeKey` 用步骤的操作名；计划状态另写检查点 `goagent/plan/<执行键>`，初始计划的摘要与 `MaxReplans` 是恢复时的意图。
    - 同批步骤固定按 `CompleteAll` + `BranchIsolate` 汇总：一个步骤失败不取消同批其他步骤，失败交给 Replan，不由完成策略决定。
    - `AllowedTools` 不经 `AuthorityScope.AllowedTools` 实现（它只对配置了 Authorization 的 Dispatcher 工具生效，且为空表示不限），改由 `builder.NewPlanStepExecutor` 在 ctx 上为该 Agent 实例放白名单，`filterTools` 按白名单 → Layer 1 授权 → 过滤钩子的顺序收窄，授权只审白名单内的工具，过滤钩子选白名单外的工具时报 `CodeInvalidOutput`；白名单计入工具选择的日志意图，只有计划步骤收窄时才改变意图格式，既有日志不受影响。
    - 预算无需额外接线：步骤 ctx 继承执行器 ctx，Agent 循环从 ctx 取同一个 `budget.Controller`。
    - 中断：有日志时步骤或重规划自身的取消、超时与 durable 回放一致地算中断，步骤保持待执行；无日志时副作用无从核对，步骤记为失败交给 Replan（避免单步超时反复重跑而永不重规划），重规划则以 `replan_failed` 停止。有日志时是否重跑由 `PlanConfig.Policy` 决定，执行器不另设默认值（零值 Policy 下返回 `ErrOperationAttention`，需 `RetryInterrupted` 且 `MaxAttempts` 有余量，或 `Policy.Reconcile` 确认副作用未发生）。
    - 复核：`needs_review` 步骤的输出保留在 `PlanResult.Outputs` 中，复核结论不是完成时删除。
    - 已知限制：预算停止时该步骤记为失败，解冻后只能经 Replan 继续；`MaxReplans` 为 0 时计划保持停止。持久运行中预算停止后崩溃或检查点存盘失败（`ReplanTry` 未落盘），回放得到的是 execution 失败，下一次 `Run` 以 `step_failed` 或 `replan_failed` 报告；存盘失败本身仍以 `PlanBudget` 返回，错误中带存盘错误。
  - T3.1b 方案（2026-12-04 调研，owner 已确认）：
    - 现状：
      - `Dispatcher.invoke` 的顺序为：预算 → 查工具 → 执行键 → 准入槽 → `bindInputs` → 参数校验 → Layer 1 授权 → `immutableConflict` → Pipeline 审批 → 执行槽 → `recheckFresh` → `durable.Do("tool/<CallID>")`，在闭包内执行工具并调用 `produceCells`，结果与 Cell 写进同一条记录 → `applyCells` → `absorbTaint`。
      - 已有的可复用部分：
        - 宿主侧声明：`DispatchConfig.Bindings`、`MetadataOverrides`，均在 `NewDispatcher` 校验。
        - 拒绝结果：`Rejected` 返回给模型，`immutableConflict` 已用这条路径。
        - Cell 落盘：`produceCells`/`applyCells` 按 CallID 与版本做到幂等。
        - 参数校验：`toolargs.Validate`。
        - 验收回执：`Provenance.ReceiptRef`，以及 `AcceptanceResult.ReceiptRef`（计划执行器已收进 `PlanStep.ArtifactRefs`）。
      - `ResourceScopes` 是“键 → 精确值”，空值表示不限。
      - `ToolMetadata` 只有 `Idempotent bool` 与自由文本 `RollbackStrategy`，不足以生成撤销句柄。
    - 声明：`DispatchConfig.Writeback map[string]WritebackSpec`，按工具名声明。只允许声明在合并治理覆盖后仍非只读的工具上，`NewDispatcher` 校验路径、schema 与相互冲突，例如目标 Cell 同时被输出绑定写入。
      ```go
      type WritebackSpec struct {
          // 写入作用域：参数路径给出资源值，须与 ResourceScopes[ScopeKey] 相等（检查 1）。
          ScopeKey, ScopePath string
          // 写入目标与内容：Target 的 Key 取自参数路径；Payload 是参数中要写入的内容（检查 2、6）。
          TargetScope, TargetKeyPath, PayloadPath string
          PayloadSchema string
          // 引用字段：Payload 内路径 → 须存在的 Cell 作用域（检查 3）。
          References []WritebackReference
          // 须来自已验收结果的字段：必须由输入绑定注入（检查 5）。
          AcceptedPaths []string
          // 幂等键：参数路径，缺任一即阻断（检查 7 的前提）。
          IdempotencyKey []string
          // 撤销句柄在工具结果中的路径（检查 7）。
          UndoPath string
      }
      ```
    - 七项检查的落点：
      - 执行前检查以下几项，任一不过即 `BLOCKED`，工具不执行：
        - 检查 1（作用域）。
        - 检查 2（按 `PayloadSchema` 校验的是待写入的参数内容，不是工具输出：输出在副作用发生后才有，事后阻断已无意义）。
        - 检查 3（引用闭包）。
        - 检查 5（已验收）。
        - 幂等键完备。
      - 检查 6：`Payload` 与目标 Cell 当前值规范化后相等，或该幂等键已有回执，则返回 `NOOP`，工具不执行，不写 Cell，结果中带已有回执。
      - 检查 7 在执行后完成：
        - Dispatcher 在 `produceCells` 同一批写入：回执 Cell（作用域 `writeback`，键为 `<工具>/<幂等键摘要>`，不可变）；目标 Cell（值为 Payload，`Provenance.ReceiptRef` 指向回执）。
        - 两者与工具结果同一条 durable 记录，不会出现“工具成功、回执丢失”。
      - 检查 4 见取舍点 3。
    - 位置与重放：门禁在 `durable.Do` 闭包内、调用工具之前执行。`BLOCKED`/`NOOP` 的裁决与 `APPLIED` 一样写进该调用的记录，恢复时回放原裁决，不按变化后的状态重判。这样模型在后续轮次看到的结果与日志一致。受门禁约束的调用必须带 CallID（回执来源），否则报 `CodeInvalidConfig`。
    - 并发：同一 Dispatcher 内按幂等键加锁，锁住从判定到 `applyCells` 的全过程，第二个同键调用看到回执后返回 `NOOP`。跨进程去重不在本任务内，由工具自身幂等或 harness `effects` 负责，写进指南。
    - 结果：`DispatchResult.Writeback *WritebackOutcome{Verdict, Violations []WritebackViolation{Check, Path, Reason}, Receipt *state.WritebackReceipt}`。`BLOCKED` 经 `Rejected` 交给模型，带违规项以便修正。每种裁决发 `writeback_<verdict>` 事件。
    - 回执类型 `state.WritebackReceipt{Tool, CallID, IdempotencyKey, Target CellRef, PreviousVersion, UndoRef, AppliedAt}` 放在 `core/state`（Layer 1），harness `effects` 直接映射，不另定义（定位文档 4.4）。
    - 兼容：`tools`、`core/state` 均只增不改。
    - 测试（表驱动，`tools` 包）：
      - 七项各一条阻断用例，检查 4 在其所在层。
      - `APPLIED` 带回执、撤销句柄、目标 Cell。
      - 同值写入为 `NOOP` 且工具未执行。
      - 同 CallID 回放不重复执行。
      - 不同 CallID 同幂等键为 `NOOP`。
      - 并发同键只执行一次。
      - `BLOCKED` 恢复后回放原裁决。
      - 声明错误在 `NewDispatcher` 报 `CodeInvalidConfig`。
  - 取舍点（T3.1b，owner 2026-12-04 全选推荐 A）：
    1. **`WritebackSpec` 由谁声明**：
       - (A，推荐) 宿主在 `DispatchConfig.Writeback` 声明。与 `Bindings`、`MetadataOverrides` 一致，属宿主信任边界，第三方工具或 MCP 工具无需改动。
       - (B) 工具在 `Descriptor` 中自带。声明随工具走，但工具可自行放宽作用域与幂等要求，与“治理由宿主决定”冲突。
    2. **`BLOCKED` 如何处置**：
       - (A，推荐) 作为 `Rejected` 结果交给模型，带违规项。模型可以修正参数重试，反复被拒由 T2.10 的停止信号与 `LoopExhaustedError` 兜底；宿主要中止可在 `OnResult` 中处理。
       - (B) 返回错误、中止本轮。更保守，但模型失去修正机会，一次参数错误就要人工介入。
    3. **检查 4（`GoalAnchor` 必含对象）在哪层判定**：现在 `GoalAnchor` 没有对应字段，需新增 `RequiredWrites []CellRef`（`core/state` 增量）。
       - (A，推荐) 计划层判定：`PlanExecutor` 在全部步骤完成后检查每个 `RequiredWrites` 都有经门禁写入的 Cell（实现改为核验回执本身，见“T3.1b 实现与方案的差异”），缺项即以新停止原因 `writeback_incomplete` 结束。单次工具调用通常只写一个对象，在调用层判定会把每次部分写入都拦下。
       - (B) 调用层判定：仅对批量写入工具，Payload 须覆盖目标作用域内的全部必含对象。只适用批量写入，逐个写入的工具无法表达。
    4. **检查 5（已验收）的依据**：
       - (A，推荐) `AcceptedPaths` 中的字段必须由输入绑定（T2.3）从 Cell 注入，且来源 Cell 的 `Provenance.ReceiptRef` 非空。内容出自已核验的状态，而不是模型生成；`ReceiptRef` 由宿主在验收通过后写入，或来自门禁写入的目标 Cell。纯声明式，可回放。
       - (B) 宿主注入判定函数 `Accepted(ctx, payload) error`。灵活，但规则藏在回调里，回放时须保证函数确定。
    5. **撤销句柄从哪来**：
       - (A，推荐) 工具在结果的 `UndoPath` 处返回，Dispatcher 只负责收进回执。只有工具知道如何撤销外部系统的写入；`UndoPath` 在声明时必填。
       - (B) Dispatcher 用目标 Cell 的旧版本生成。只能撤销 Cell 状态，撤销不了外部系统的副作用。
    6. **工具执行后未返回撤销句柄**：副作用已经发生，不能再阻断。
       - (A，推荐) 裁决记为 `APPLIED_WITH_WARNINGS`，回执的 `UndoRef` 为空并附警告，发 `writeback_applied_with_warnings` 事件。`APPLIED_WITH_WARNINGS` 只用于这一种情形。
       - (B) 不引入 `APPLIED_WITH_WARNINGS`，把结果改成失败。会让模型或宿主以为没写入，可能重复执行。
    7. **`workflow` 状态提交是否纳入本任务**：
       - (A，推荐) 不纳入。T3.1b 只覆盖 Dispatcher，需要门禁的状态提交改为经 Dispatcher 工具完成；`workflow` 侧门禁另立任务，待有调用方再做。
       - (B) 纳入。须在 `workflow` 再实现一套判定入口，现在没有调用方。
  - T3.1b 实现与方案的差异（2026-12-04）：
    - 前置条件：受门禁约束的调用必须带 CallID，ctx 必须绑定 `MechanicalState`，否则报 `CodeInvalidConfig`。没有 CallID 就没有回执来源与 durable 记录，不再设“无 CallID 直接判定”的分支。
    - 计划层核验回执本身（取代取舍点 3(A) 的“`ReceiptRef` 非空”）：`RequiredWrites` 的 Cell 须有 `ReceiptRef`，且它指向写回作用域中不可变、`Target` 为该 Cell、`CallID` 与该 Cell 相同的回执；只填 `ReceiptRef`、或带旧 `ReceiptRef` 被其他调用覆盖都不算门禁写入。`GoalAnchor.Validate` 与设置了 `State` 的 `NewPlanExecutor` 拒绝 Scope 或 Key 为空的项。
    - `NOOP` 只认门禁写过的目标：同幂等键已有回执，或目标 Cell 带 `ReceiptRef` 且值与 Payload 规范化后相等。宿主或输出绑定写入的同值 Cell 仍按 `APPLIED` 执行，否则外部系统从未被写过却被判为无需写入。
    - 检查 4 的计划层判定需要宿主给 `PlanConfig.State`（`*state.UnifiedState`）：执行器本身拿不到步骤 Agent 的状态。未设置时不检查。
    - 锁的范围：按幂等键与目标 Cell 两把键加锁，不同幂等键写同一目标也串行，避免两次写入读到同一旧版本。锁在执行槽之后获取，在 `applyCells` 后释放。
    - 替换工具：门禁按 `PreSubstitute` 实际执行的工具的声明判定，原工具的声明不随调用转移。
    - `PayloadSchema` 必填：没有 schema 无法完成检查 2。`UndoPath` 处的值须为字符串，其他类型按未返回处理，裁决为 `applied_with_warnings`。
    - 裁决值使用小写（`applied`、`applied_with_warnings`、`noop`、`blocked`），与事件名 `writeback_<verdict>` 一致。
    - 宿主 reconcile 确认副作用已发生时，只补写回执与目标 Cell，不补输出绑定的 Cell（宿主给出的结果不保证有绑定所需的字段）。
- [x] **T3.2**：在 `workflow/durable.go` 与 `builder/durable_turn.go` 引入声明式断点兼容迁移策略。
  - 失败场景：部署新版本后，旧版本挂起的运行因步骤结构变化无法恢复，只能人工丢弃。
  - 验收：用旧版本日志在新版本上按迁移规则恢复成功、无规则时明确拒绝的测试。
  - 现状（2026-12-04 核实）：
    - `workflow/durable.go`：`CompileDurable` 将 `Format/Version/Config/Nodes/Edges/Branches/Approvals/Parallel/StateVersion/Components` 哈希为 `d.plan`；`decodeCheckpoint` 要求 `Version` 与 `Plan` 完全相等，否则报 `CodeStateValidation`。节点内挂起（审批或 `Interrupts`）时 `cp.Key = graphDigest([id, d.plan, state.Node, cp.Next])` 非空，节点内子操作均挂在该键下。`Diagnose` 仅报 `version_mismatch`/`plan_mismatch`。
    - `builder/durable_turn.go` & `builder/model_call.go`：`readJournaledTurn` 将 `Provider`、完整 `llm.CompletionRequest`（含 System Prompt、MaxTokens 等）与工具 `{Name, Description, Schema}` 编入 `intent`；`core/durable.Do` 只持久化 `InputHash`（SHA-256），不存原始输入。部署时微调 Prompt 措辞、工具描述或放宽阈值，恢复即对已完成的 `model/turn/<n>` 报 `ErrOperationIntentChanged`。
    - `core/durable/migrate` 仅有离线 `OperationsV1` 格式转换，不参与在线恢复。
  - 方案（owner 2026-12-04 全选推荐 1A/2A/3A/4A）：
    1. `workflow` 图检查点迁移：新增 `MigrationPolicy[T]` 与 `WithMigrationPolicy[T]`（`DurableOption[T]`），按来源 `Version`（及可选 `FromPlan`）声明兼容级别（`MigrationCompatible` vs `MigrationBreaking`）与转换器（`NodeMap`、`TransformState`）。`Run` 持锁加载不匹配检查点时按规则就地迁移并写回；无规则明确拒绝；`Snapshot`/`Diagnose` 只读不写，在诊断结果中标明 `migratable`。
    2. `builder` 模型回合迁移：新增 `TurnMigrationPolicy` 与 `WithTurnMigration`，并在 `savedTurn` 记录结构指纹（`CoreHash` + `PromptHash`/`ToolDescHash`/`ThresholdHash`），区分兼容微调（Prompt 措辞、工具描述、非结构性阈值放宽）与破坏性变更（换模型/Provider/Reasoning、工具增删或 Schema 变更）；同时支持 `PriorIntents` 匹配旧版无结构指纹的日志。仅对已完成的回合放行。
    3. `core/durable` 最小增量：在 `OperationPolicy` 增加 `MigrateIntent` 回调与 `durable.IntentHash`，在 `durable.Do` 持锁路径内对已完成记录核验并升级 `InputHash`（`WithReplayOnly` 下只回放不写盘）。
  - 进度（2026-12-04）：已在工作区完成，待提交。纯增量改动，无破坏性 API 变更。测试：`core/durable/migration_test.go`、`workflow/migration_test.go`、`builder/turn_migration_test.go`；`go build ./...`、`go vet ./...`、`verify_imports.sh`（0 findings）与受影响包 `-race` 测试全部通过。
- [x] **T3.3**：重构 `multiagent/`（experimental）：删除 `text.go` 与旧字符串包装，实现 `HandoffPacket`、C5 子代理权限/上下文/环境隔离与回收、C3 独立对抗评审及拓扑降阶元信息保留。
  - 前置：goagent-examples 中至少一个场景已有单 Agent 基线（完成率、关键失败类型、延迟、成本、人工介入），见[定位文档](GOAGENT_POSITIONING.md) 4.3。现状见[评测基线](../evaluation/ADPS_BASELINE.md)：客服场景已有当前多成员拓扑的基线，单 Agent 对照未做（5.1）；owner 2026-12-04 确认在缺少 `feat/cs-memory` 基线分支情况下直接推进完整版 T3.3。
  - 失败场景：子 Agent 继承父 Agent 全部工具与权限；交接只传自由文本，目标与约束在交接中丢失。
  - 验收：子 Agent 权限为父的子集且退出后回收的测试；`HandoffPacket` 往返后 `GoalAnchor` 不变的测试。
  - 同时实现 3.5 的交接路由约束与 C3 红旗：白名单外目标被拒、A→B→A 回环与超出 `MaxHops` 进入 `escalated` 的测试；Critic 与 Generator 同客户端且未声明独立数据源时构造失败的测试；零问题评审被标 `suspicious` 的测试；`LoopExhaustedError` 转换为 `HandoffPacket` 的测试。
  - 进度（2026-12-04）：已在工作区完成，待提交。删除 `multiagent/text.go`、`multiagent/text_test.go`、`multiagent/supervisor_tools.go`、`multiagent/supervisor_tools_test.go`；新增 `multiagent/handoff.go`、`multiagent/isolation.go`、`multiagent/handoff_tools.go`、`multiagent/adversarial.go` 与 `StepMeta`/`TopologyMetadata`；同步迁移 `examples/multi-agent-patterns/main.go` 与 `management/adapters/native_reconcile_test.go`。测试：`multiagent/handoff_test.go`、`multiagent/adversarial_test.go`。
- [x] **T3.4**：升级 `a2a/remote` 与 `mcp/remote`，透传 `Principal` 委托链，元数据经宿主覆盖表合并后再使用。
  - 失败场景：远程调用在对端丢失调用者身份，审计只能看到服务账号。
  - 验收：两跳委托后对端看到完整 `DelegationChain` 的测试；未登记远程工具按 `DangerHigh` 处理的测试。
  - 进度（2026-12-04）：已在工作区完成，待提交。纯增量改动。`a2a/remote` 新增 `PrincipalMetaKey`/`PrincipalHeader`/`WithDelegationRole`/`PrincipalFromMetadata`/`PrincipalFromHeader`，经请求/消息 Metadata 与 HTTP 头透传（`sendDurable` 意图同步纳入 `principal`）；`mcp/remote` 新增 `PrincipalMetaKey`/`WithDelegationRole`/`PrincipalFromMeta`，经 `CallToolParams.Meta` 透传（含 `invokeDurable` 续接与 `InputRequiredError.Continue`）。验收测试：`a2a/remote/client_test.go` 与 `mcp/remote/client_test.go` 的 `TestTwoHopDelegationPropagatesPrincipalAndMetadataOverrides`。

### 另行立项：记忆分层、程序性记忆、外部验收与授权闭环（原 Phase 4）

这部分全部落在 experimental 包，依赖 Phase 2/3 定型后的主体身份与三平面，且多项属 ADPS 候选概念，不纳入本方案验收。立项时须为每项补上失败场景与验收，范围参考 3.6、3.7 第 2–3 点：

- 记忆：M1 正交分层与 `EvictionReasonLog`、准入状态机、M4 失败日记、F3 离线经验回放；M2 知识编译契约与 `RetrievalTrace`。
- 程序性记忆：M5 + F2（`ProceduralAsset` 两级固化、隔离试跑、依赖漂移转 `needs_revalidation`）。
- 评测：`EvalContract` 运行器与 Skill 组合共存评测在 harness `eval` 实现，任务集与基线在 goagent-examples；内核只做 `ExternalAcceptanceProbe` 调用点与 `OutcomeKey` 回链所需的事件字段。
- 授权：G3 渐进承诺（`authority_key` 分档授权记录与自动后退）、能力认证生命周期（候选概念）、G2 中比 `Parent` 聚合池更细的域级策略（日风险配额等）。
  - 归属：档位记录与晋级策略在 harness，存储后端在 contrib，内核只提供 `AuthorizationProvider` 判定点；晋级不得以“Eval 通过”为唯一证据，须有外部验收。

收尾时统一执行 `make build`、`bash scripts/verify_imports.sh`、`bash scripts/check_api_compat.sh`、`make test`、`make test-management`、`make coverage`，并同步 `CHANGELOG.md` 与中英文用户指南。

---

## 6. ADPS 对照：不纳入项与待核实项

### 6.1 明确不纳入

| ADPS 内容 | 不纳入理由 |
| --- | --- |
| 程序化工具调用 / CodeAct 沙箱 | 需要独立的代码执行隔离，超出本方案的内核范围；无现存问题驱动 |
| R2 复杂度分类器、R5 快慢双系统 | 属模型路由策略，可由宿主在 `HookSpec` 的 `PreModel` 阶段实现，内核不内置 |
| 可恢复澄清 | 已有 `durable.AwaitInput` 与 `core/durable/inbox.go` |
| 磁盘事实平面、Scratchpad 黑板 | 与三平面中的 `MechanicalState` / Ledger 重叠，另建会形成并行机制 |
| GUI 操作类动作 | 不属于 Go 库内核职责 |
| M2 知识编译流水线、能力认证生命周期、推理资产化、双反馈时钟 | 已归入“另行立项”，且多为候选概念，暂无复现场景 |
| 三类协作平面、Agent 三种权力 | 作为评审检查清单使用，不落成类型 |
| 完整 C6 事件契约 | 现有 `observe` 事件 + 3.4.3 的 `FailureArtifact` 已覆盖当前需要 |
| 写入冲突域 | 尚无可复现的并发写冲突；出现后再按机械状态的单写者约束补 |

### 6.2 待核实（立项前先读代码确认）

- ~~P1 工具筛选轨迹~~（已核实，关闭）：仓库内不存在 `tool_search` 延迟目录（`tools/search` 是网页搜索工具），`ToolFilterHook` 的 `selected / deferred / dropped / unavailable` 记录粒度由 T2.2 自行定义。另：ADPS 中 P1 是上下文分诊，工具逐步放开对应 P3 渐进发现与 A5。
- **harness `effects` 与内核 durable 意图日志**：两者都是“决定先落盘、提交后执行”。T3.1 定义写回回执前核对是否重复；回执类型只在 goagent 定义一次（定位文档 4.4）。
- ~~**`a2a/remote`、`mcp/remote` 内部**~~（2026-12-04 已核实）：两包均已通过 `Descriptor()` 声明 `ToolMetadata{Remote: true}`（`tools.Dispatcher` 对未登记 `Remote` 工具默认按 `DangerHigh`/非只读/不可信处理），但**均未透传 `Principal` 与 `DelegationChain`**——`a2a/remote` 的 `SendMessage`/`GetTask`/`CancelTask` 未写入 `Message.Metadata` 或请求头，`mcp/remote` 的 `CallTool` 未写入 `CallToolParams.Meta` 或传输头；T3.4 需补齐透传与端到端覆盖测试。
- ~~`builder/loop_hooks.go` 的 G1 细节与 `tools/policy` 规则表达力~~（已核实，关闭）：
  - G1 不在 `builder`：审批全部在 `tools.Pipeline.gate`（`tools/pipeline.go:400`），裁决合并为 Stop > Deny > Substitute > Ask，多个 Ask 合并成一次审批；`builder` 只接收宿主配好的 Dispatcher。
  - `policy.Rule` 只按工具名与命令前缀匹配，输入只有 `tools.Call`，看不到运行状态与工具元数据，**承载不了污点裁决**。污点做成独立的 `PreTool` 钩子：构造时传入 T2.3 的宿主覆盖表判断只读，运行时从 ctx 读 T2.6 绑定的污点集合，返回不带 `Grant` 的 `PreAsk`；`policy.Rule` 不扩展。（T2.8 改为 Dispatcher 内置，见 T2.8 方案第 4 点。）
  - `soft`/`monitor` 不需要改 `policy`：由 `HookSpec` 对钩子的 `PreDecision` 做一层变换（`soft` 把 Deny 改为不带 `Grant` 的 Ask；`monitor` 一律放行并写 `observe`，Stop、Substitute 也只记录）。
  - 两处须随任务修正：① 会话授权按钩子在 `Pre` 中的下标匹配（`hookGrant.hook`）。目前授权只存在 Pipeline 内存里，不构成绕过；T2.4 把授权写入 `durable.Store` 后，新版本调整钩子顺序会让旧授权落到别的钩子上，须改为按 `HookSpec.Name` 记录（T2.4）。② 并发审批合并键只有会话、工具与参数（`tools/pipeline.go:320`），污点出现前后的同参调用会共用一次未提示污点的审批，合并键须包含提出 Ask 的钩子集合（T2.8，已完成）。
- **M5 两级固化、X3 短时窄权凭证**：当前没有凭证签发与吊销能力，是否立项待 G3 方案确定后再议。
