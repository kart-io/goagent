# GoAgent 全仓硬编码（魔法关键词/文案/阈值）审计与治理改造方案

日期：2026-12-06。状态：全仓审计完成，待按波次落地。  
关联总方案：[LARAVEL_GO_ARCHITECTURE_ADOPTION.md](LARAVEL_GO_ARCHITECTURE_ADOPTION.md) | [LARAVEL_GO_REFACTOR_IMPLEMENTATION.md](LARAVEL_GO_REFACTOR_IMPLEMENTATION.md)

---

## 1. 审计范围与分类治理原则

本次对仓库内 **317 个非测试生产 `.go` 文件**（排除 `*_test.go` 与 `*test` 测试辅助包）进行了逐文件审计，覆盖：
- **核心与构建层（100 文件）**：`builder/`（含 `contextpolicy`）、`core/`（全子包）、`execution/`、`plugin/`
- **工具、模型、编排与记忆层（129 文件）**：`tools/`、`llm/`、`workflow/`、`multiagent/`、`memory/`、`parsers/`
- **外围与接入层（88 文件）**：`management/`、`a2a/`、`mcp/`、`skills/`、`revision/`、`store/`、`cache/`、`observability/`、`harness/`、`evaluation/`、`devtools/`

### 分类治理红线（反对“一刀切全塞进 `constants/`”）

| 类别 | 定义 | 正确治理策略 |
| --- | --- | --- |
| **A 类：LLM 提示词与自然语言注入文案** | 写死发给 LLM 的系统指令、摘要/锚点/召回/纠偏/工具拒绝模板 | **解耦“机器识别标记”与“自然语言文案”**；抽离为结构化 `PromptTemplates` / 渲染选项，零值使用默认模板，支持宿主国际化与定制 |
| **B 类：启发式子串匹配与厂商特性耦合** | 通过 `strings.Contains`/`HasSuffix`/`HasPrefix` 猜测错误类型、模型能力、URL 路由或消息语义 | 厂商特有规则下沉至对应 Provider/预设；开放可扩展的 `ErrorClassifier` / `ModelProfile`；用显式枚举或结构化字段替代字符串后缀推断 |
| **C 类：跨文件/跨包裸魔法字符串** | 散落的 `FinishReason`、角色、Durable 状态/失败分类、事件类型、Hook 名、Metadata 键、表名 | 跨包共享协议值收口至所属基础包或 `constants/`；包内多处复用的标识就地定义为**强类型导出常量**，避免拼写漂移 |
| **D 类：未暴露阈值与重复安全规则** | 重复定义的超时/缓冲/截断/长度上限、以及两套不一致的 Shell 元字符黑名单 | 收敛重复安全规则为单一真源；将合理调优参数通过 Config/Option 暴露，协议级常量集中命名管理 |

> **克制边界**：标准外部协议字面量（如 HTTP Header `"Retry-After"`、JSON-RPC 字段）与面向人类的普通错误诊断文案保持就地内聚，不为了“零字面量”制造多余间接层。

---

## 2. 跨模块高优先级共性问题（P0 / P1）

在进入逐包清单前，以下 **8 类跨包共性硬编码** 收益最高、风险最明显，建议优先统一治理：

1. **两套不一致的 Shell 安全元字符黑名单（安全隐患，P0）**
   - `tools/policy/policy.go:227`：`";&|\`$()<>\n\r'\"\\"`
   - `tools/shell/shell_tool.go:116`：`";|&\`$><\n\r"`
   - **改造**：在共享边界收敛为单一元字符规则常量，并允许自定义校验器覆盖。
2. **通用 OpenAI 兼容层硬耦合 MiniMax 专属规则（架构污染，P0）**
   - `llm/providers/provider_error.go:57`：`quotaMarkers = []string{"用量上限", "(2056)"}` 写死在通用 `openAIProviderError` 中；
   - `llm/providers/openai_stream.go:44,46`：通用 `OpenAIProvider` 硬分叉 `isMiniMaxM3`；
   - `llm/providers/minimax.go:49-51`：按模型名子串 `"m3"` 猜能力；
   - `llm/provider_error.go:139-142`：`contextLengthMarkers` 写死 8 条私有子串，不可扩展；
   - `llm/providers/openai_reasoning_models.go:20-26`：硬编码 `{"o1", "o3", "o4", "gpt-5"}` 前缀表。
   - **改造**：引入 `llm.ErrorClassifier` 与 `ModelProfile` 扩展点，厂商规则下沉到各自 Provider 预设。
3. **跨包裸写的 `FinishReason`、`constants.Role*`、`durable` 状态与 `usage.Source`（P0）**
   - `FinishReason`（`"stop"`/`"tool_calls"`/`"length"`/`"content_filter"`）跨 `builder/`、`llm/providers/`、`memory/worker.go` 15+ 处裸写 → 在 `llm` 或 `constants` 定义 `FinishReason*` 常量。
   - `constants.RoleSystem` / `RoleTool` / `RoleAssistant` 在 9 个文件中漏替（`builder/durable_turn.go:123`、`builder/loop_hooks.go:294`、`builder/session_log.go:316,334`、`builder/tool_events.go:85,153,325,432,456`、`builder/contextpolicy/compaction.go:179,188`、`builder/contextpolicy/offload.go:162`、`core/session/export.go:152`、`core/session/recorder.go:145`、`llm/providers/gemini_native.go:51`）。
   - `durable` 操作状态（`"pending"`/`"completed"`/`"failed"`/`"waiting"`）与失败分类（`"execution"`/`"canceled"`/`"deadline"`/`"effect_unknown"` 等）跨 `core/durable/`、`builder/`、`tools/`、`workflow/`、`management/` 30+ 处裸写 → 由 `core/durable` 导出强类型常量。
   - `core/usage` 证据来源（`"provider"`/`"cache"`/`"saved"`/`"legacy_unknown"`）跨 `builder/`、`core/usage/`、`memory/` 重复 → 由 `core/usage` 导出常量。
4. **中文自然语言前缀兼作程序语义解析标记（脆弱耦合，P1）**
   - `builder/contextpolicy/compaction.go:83-86,399-411`：`IsAnchor` / `IsSummary` / `SummaryBody` 直接 `strings.HasPrefix` 匹配 `"[此前对话的摘要]\n"`、`"[任务目标锚点]\n"`；
   - `evaluation/agentbench/run.go:234`：用 `strings.Replace(instruction, "该无参数工具每题只需查询一次", ...)` 改写提示词；
   - `memory/memeval/run.go:144`：用 `strings.Contains(strings.ToLower(verdict), "yes")` 判真假（易被 `"not yes"` 误判）。
   - **改造**：语义标记与人类/模型文案分离；评测裁判改用整词/结构化解析。
5. **全仓 LLM 提示词与反馈文案中英混排且不可定制（P1）**
   - 集中在 `builder/`（`config_options.go`、`tool_events.go`、`retrieval.go`、`image_resolver.go`、`loop_hooks.go`、`quick_builders.go`、`contextpolicy/*`）、`memory/`（`worker.go`、`community.go`、`graph.go`、`recall.go`、`tools.go`）、`tools/`（`skill`、`spill`、`policy`、`pipeline`、`binding`、`dispatcher`）、`parsers/`（`output_parser.go`、`parser_react.go`）。
   - **改造**：各包提供结构体化的 `Prompts` / `PromptTemplates` 可选配置，默认保留现有文案，支持宿主统一语种或自定义指令。
6. **事件/路由/退出码基于字符串后缀的启发式推导（P1）**
   - `core/observe/log.go:50-62` 与 `devtools/report.go:31-35`：用 `strings.HasSuffix(e.Type, "_error")` / `"_waiting"` 推断日志级别和报告样式；
   - `management/httpapi/handler.go:206-213,300`：用 `strings.HasSuffix(pattern, "/resume")` / `"/enable"` 推导 `Location` 与 `Enabled`；
   - `management/adapters/native_reconcile.go:50,90`：用 `strings.HasPrefix(op.ID, "tool/")` 识别工具操作；
   - `management/retention.go:24`：用 `strings.HasPrefix(key.Operation, "task.")` 判断任务操作；
   - `harness/env/executor.go:154-162`：匹配 Docker daemon 英文错误子串反推退出码。
7. **跨包重复定义的协议标识与限制值（P1）**
   - `PrincipalMetaKey = "goagent.principal"`：`a2a/remote/client.go:25` 与 `mcp/remote/client.go:21` 重复；
   - `"SKILL.md"`：`skills/catalog.go`、`skills/fs.go`、`revision/revision.go` 三处重复；
   - `"goagent-graph-v1"`：`workflow/describe.go`、`workflow/durable.go`、`devtools/report.go` 三处重复；
   - `Owner: "goagent"`：`builder/spec.go` 与 `execution/governed.go` 重复；
   - `maxInputRounds = 64`：`a2a/remote/client.go`、`mcp/remote/client.go`、`management/mcpserver/server.go` 三处重复；
   - 文件锁轮询 `20ms`：`core/durable/file_store.go` 与 `core/session/file.go` 重复；
   - `AgentID` 最大长度 `256`：`builder/agent_usage.go` 与 `core/budget/attribution.go` 重复；
   - Token 估算 `/3`：`builder/contextpolicy/compaction.go` 与 `offload.go` 重复。
8. **顺带发现的生产包遗留代码卫生问题（P0 立即清理）**
   - `tools/search/search_tool.go:134-203`：生产包内 `GoogleSearchEngine`/`DuckDuckGoSearchEngine` 返回硬编码假结果与假 URL（违反“拒绝占位交付”原则，应移入测试/mock 或移除）；
   - `llm/stream_client.go:134-220`：生产包内包含硬编码延迟/文本的 `MockStreamClient`（应迁入 `testing/mocks`）；
   - `llm/providers/openai.go:238-241`：未使用的 `textPreview` 死代码；
   - `core/state/planes.go`：26 处传给 `mechanicalError`/`planError` 的 `op` 魔法字符串参数未被函数体使用；
   - `core/usage/reasoning.go:17`：裸数字 `2147483647`（应为 `math.MaxInt32`）。

---

## 3. 逐模块、逐文件完整硬编码清单

### 3.1 `builder/` 与 `builder/contextpolicy/`

| 文件与行号 | 类 | 硬编码内容 | 改造建议 |
| --- | --- | --- | --- |
| `builder/agent_usage.go:29,31,86,111,126-148` | C/D | `"anonymous"`、最大长度 `256`、`"unknown"`、`"provider"`、`"model_usage"`/`"usage_invalid"` | 复用 `constants.MaxAgentIDLen`、`core/usage.SourceProvider` 与 `observe` 常量 |
| `builder/config_options.go:46-50,197` | A/C | `outputFormatPrompts` 写死 3 条中文格式指令；默认会话前缀 `"session-%d"` | `OutputConfig` 支持自定义格式提示词表；前缀常量化 |
| `builder/configurable_agent.go:213,276-279` | C | 观测类型 `"tool"`；`GetMetrics()` 键 `"session_id"`/`"tools_count"`/`"mechanical_cells"` | 复用 `observe` 常量；指标改用结构体或键常量 |
| `builder/durable_turn.go:123,208,228,233,240,314,322` | C | `"system"`、`"model/turn/%d"`、`"model/answer/0"`、`"stop"`/`"tool_calls"`、`"agent/"` | 统一 `constants.RoleSystem`、`llm.FinishReason*`、包内持久操作键常量 |
| `builder/events.go:108,136-200,261-309` | C | `AgentEvent.Type`/`Step` 字面量；5 个 Metadata 键；`"model/answer/0"` | 定义导出 `AgentEventType`、`AgentStep` 与 Metadata 键常量 |
| `builder/handle.go:162,170,303,363-373` | C | `"followup-batch/%d"`/`"followup/%d"`、`"completed"`、`PendingInput.Kind` 缺 `"redirect"` 常量 | 复用 `durable` 状态常量；补齐 `PendingInput` 导出常量 |
| `builder/hooks.go:114,127,186,190,203,226-251` | C | `"goagent-loop-v1"`、`"loop/tools/%d"`、`"plan_step"`/`"journal"`、观测事件字面量 | 共用 `loop/` 操作键、意图版本与观测常量 |
| `builder/image_resolver.go:19-20,153,213` | A/C | 中文降级原因 `"不可用"`/`"不在当前上下文中"`、占位模板 `"[图片 %s：%s]"`、前缀 `"images:"` | 枚举化降级原因 + 可配置占位模板 |
| `builder/loop_exhausted.go:13` | D | `maxAttemptArgRunes = 200` | 迁入 `constants/` 或暴露配置 |
| `builder/loop_hooks.go:117,213,227,286,294,317,342,413,453` | A/C/D | `"[运行上下文]\n"`（A）；`"system"`、`"loop/pre/%d"` 等、`"text"`（C）；退避位移 `5`、`MaxAttempts: 3`（D） | 渲染模板可配置；复用角色/操作键/事件常量 |
| `builder/memory_recall.go:42,59,106-107` | C | `"memory/recall"`、`"memory/use/%d"`、`"model/answer/0"` | 抽为统一持久操作键常量 |
| `builder/model_cache.go:57,60,256-347` | C/D | `minTagKeyLen=32`、清理超时 `1s`；8 个 `"model_cache_*"` 事件与 `"stop"`/`"tool_calls"` | 清理超时可配置；缓存事件与 `FinishReason` 常量化 |
| `builder/model_cache_key.go:139,143` | C | HMAC 标签 `"session"`/`"memory"` | 包内常量化 |
| `builder/model_call.go:94-110,144,185-232,383-440` | C | `"model"`/`"model_retry"`、`"resend/%d"`/`"retry/%d"`、`AgentEvent` 与 `usage.Source` 裸串 | 统一复用 `observe`/`builder`/`core/usage` 常量 |
| `builder/presets.go:17-57` | C/D | RAG/Chatbot/Analysis 预设魔法参数；输出键 `"analysis"`/`"timestamp"` | 抽为具名预设配置结构，支持调用方覆盖 |
| `builder/quick_builders.go:30-150` | A/C/D | 6 处英文 SystemPrompt；预设类型/Metadata 键；10+ 迭代/限流/温度魔法数字 | 抽为预设模板与默认配置结构 |
| `builder/retrieval.go:79,83-94,111` | A/C | 英文检索证据模板（与 `tool_events.go` 混拼中文）；`"source"` 等 4 个 Metadata 键 | 抽为 `RetrievalPromptTemplate` + 键常量 |
| `builder/runnable.go:52,56` | C | `"error"`/`"done"` 事件类型裸串 | 复用 `AgentEventType` 常量 |
| `builder/session_log.go:316,334` | C | `"system"` 裸串 | 替换为 `constants.RoleSystem` |
| `builder/spec.go:55,66,85` | C | `"compaction"`、`"compaction/recover"`、`"offload"`、`Owner: "goagent"` | 导出框架保留钩子名与 `OwnerGoAgent` 常量 |
| `builder/tool_events.go:27-34,52,85,110-290,325-490,581-709` | A/C/D | 7 处发给 LLM 的中文指令/反馈模板；`maxFailureRunes=500`；角色、`FinishReason`、`loop/*` 键、12+ Metadata 键与事件名裸串 | 集中为可配置 `LoopPrompts`；全面替换为具名常量 |
| `builder/contextpolicy/compaction.go:83-121,179-250,312-411,470-499` | A/B/C/D | 全套中文摘要/锚点/省略提示词（硬编码 `recall_history`）；`strings.HasPrefix` 解析中文前缀（B）；角色/前缀裸串（C）；阈值与 `/3` 估算系数（D） | 语义标记与文案解耦；抽 `CompactionPrompts`；复用 `constants.ToolRecallHistory` 与 `Role*` |
| `builder/contextpolicy/offload.go:93-99,129-162,226-397` | A/B/C/D | 中英混排模板（A）；`strings.HasPrefix` 解析 JSON 前缀与 `'r'` 别名（B）；角色/响应 map 键（C）；`/3` 估算系数（D） | 统一模板、具名响应 struct、复用角色与估算函数 |
| `builder/contextpolicy/recall.go:67,99-100,136` | A/C | 中文描述写死 `"limit 默认 20"`（脱离常量）；参数/输出 map 键 | 动态引用 `constants.DefaultRecallHistoryLimit`；具名 struct |
| `builder/contextpolicy/store.go:73,114` | C/D | 长度 `64`；键前缀 `"goagent/context-result/"` | 抽为包内常量 |

### 3.2 `core/`、`execution/` 与 `plugin/`

| 文件与行号 | 类 | 硬编码内容 | 改造建议 |
| --- | --- | --- | --- |
| `core/callback.go:142-186,287-387` | C | Panic 组件/操作名、OTel/指标名与属性键裸串 | Wave 3 随 `core.Callback` 退役一并清理 |
| `core/generator.go:91`, `core/runnable.go:112-369`, `core/stream_runnable.go:74-133` | C | Panic 恢复组件与生命周期操作名（`"on_start"`/`"on_end"`/`"on_error"`）重复 | 抽为 `core` 共享组件/操作常量 |
| `core/budget/attribution.go:48`, `controller.go:182-184`, `pool.go:143-145` | C/D | 长度 `1024`/`256`；存储键前缀 `"goagent/budget/"`、`"goagent/budget-pool/"` | 长度迁入 `constants/`；存储键前缀常量化 |
| `core/durable/diagnostics.go:78-172`, `operation.go:256-468`, `interrupt.go:127`, `migrate/operations.go:97-105` | C | 操作状态、失败分类、诊断状态/阻断码/动作、版本 `"goagent-operation-v1/v2"`、键前缀 `"goagent/operation/"` 在 30+ 处裸写 | 由 `core/durable` 统一导出 `Status*`、`FailureKind*`、`Diag*` 与版本常量 |
| `core/durable/file_store.go:64-118,332`, `inbox.go:47`, `leasestore/store.go:111-144,286-457` | C/D | 锁轮询 `20ms`、默认租约参数（`30s`/`50ms`/`3s`）；后缀 `".json"`/`".lock"`、前缀 `"s:"`/`"session:"`/`"goagent/inbox/"` | 轮询与默认租约抽为常量/选项；后缀前缀常量化 |
| `core/internal/txnlog/txnlog.go:35-40,126` | C/D | `".txn"`/`".txn.lock"`/`".tmp-*"`、轮询 `5ms` | 包内常量化 |
| `core/middleware/middleware.go:382-459`, `advanced.go:24-339` | A/C | `DynamicPromptMiddleware` 写死 `"\n[Context: User=%v]"`（A）；中间件名、Metadata 键、熔断器状态 `"closed"`/`"open"`/`"half-open"`（C） | Wave 3 精简 `core/middleware` 时同步收敛与枚举化 |
| `core/observe/event.go:88,214-319`, `log.go:50-69` | B/C | Tracer/属性键、`ErrorKind`、生命周期后缀（`"_start"`/`"_error"` 等）及 `eventLevel` 后缀切割推断（B） | 导出 `observe` 事件/阶段/ErrorKind 常量，替代后缀切割 |
| `core/session/durable.go:29`, `export.go:122-182`, `file.go:74-434`, `recorder.go:145` | C/D | `"tool"` 漏用 `constants.RoleTool`；ShareGPT 角色；`".jsonl"`/`".lock"`/`"durable/"`；锁轮询 `20ms` 与缓冲 `64KB` | 补替 `constants.RoleTool`；文件协议与轮询参数常量化 |
| `core/state/planes.go:169-704` | C | 26 处传给 `mechanicalError`/`planError` 的 `op` 字符串参数未被使用 | 清理死参数或常量化并真正写入错误上下文 |
| `core/usage/evidence.go:60,76`, `reasoning.go:17,27` | C/D | 最大长度 `256`、裸数字 `2147483647`；来源 `"saved"`、推理强度枚举字面量 | `2147483647` → `math.MaxInt32`；导出 `Source*` 与 `ReasoningEffort*` 常量 |
| `execution/governed.go:85` | C | `"execution/governance"` 与 `Owner: "goagent"` | 复用统一内置钩子名与 `OwnerGoAgent` 常量 |
| `plugin/install.go:162-166,194` | C | 5 个钩子阶段展示名、命名空间前缀 `"plugin/"` | 复用 `tools.HookStage` 与包级前缀常量 |

### 3.3 `tools/`

| 文件与行号 | 类 | 硬编码内容 | 改造建议 |
| --- | --- | --- | --- |
| `tools/compute/calculator_tool.go:56-72,252-396` | C | 工具名 `"advanced_calculator"`、参数键与 12 个操作名裸串（且未校验 `a.operations`） | 工具名与操作枚举常量化并补齐校验 |
| `tools/http/api_tool.go:85,128,306-319,425` | D | 默认超时 `30s`；SSRF 网段写死包级变量不可扩展 | 复用 `constants.DefaultTimeout`；提供 `WithBlockedCIDRs`/`WithAllowedCIDRs` |
| `tools/middleware/{caching,logging,rate_limit}.go` | C/D | Metadata 键、重复的内部前缀 `"__"`、`"tool:"`；魔法默认值 `1024`/`QPS=10`/`Burst=20` | 统一包内共享前缀与导出默认常量 |
| `tools/policy/policy.go:77,84,155,227` | A/C/D | 默认参数名 `"command"`/`"args"`；拒绝英文文案；Shell 元字符黑名单（与 `shell_tool.go` 不一致） | 统一安全元字符规则常量；抽策略反馈模板 |
| `tools/search/search_tool.go:77-96,134-220` | B/C/D | 生产包内 `Google`/`DuckDuckGo` 返回硬编码假结果（B）；参数键与默认 `maxResults=5`/`5s` | 移除或迁移假引擎至测试包；其余常量化 |
| `tools/shell/shell_tool.go:39,67,116,153-387,446-448` | C/D | 透传环境变量 `baseEnv`、`shellMetachars`、默认超时 `30s`/`WaitDelay=1s`、硬编码 `"bash"`/`"sh"`、参数/结果键 | 暴露 `WithBaseEnv`/`ShellBinary`/`WithWaitDelay`；与 `policy` 统一元字符 |
| `tools/skill/tool.go:24-114`, `tools/spill/spill.go:104-175` | A/C | 中英混排描述与模型反馈文案；参数/结果 map 键；空会话目录 `"default"` | 统一反馈语言/模板与字段常量 |
| `tools/binding.go`, `dispatcher.go`, `pipeline.go`, `reconciliation.go`, `rejected.go`, `validator.go`, `writeback.go`, `toolargs/toolargs.go` | A/C/D | 给模型的拒绝/污点/对账反馈文案（A）；`"tool/"` 4 处重复、事件类型、`"completed"`/`"not_applied"`、伪钩子名 `" taint"`（靠前导空格避冲突）、未导出污点标签键、协议键、对账/写回检查名（C）；`$ref` 深度 `32`、`approvalAttempts=1000`（D） | 消除 `" taint"` 魔法名；导出标准污点标签、对账结论、写回检查与事件类型常量；反馈文案模板化 |

### 3.4 `llm/`、`workflow/`、`multiagent/`、`memory/` 与 `parsers/`

| 文件与行号 | 类 | 硬编码内容 | 改造建议 |
| --- | --- | --- | --- |
| `llm/provider_error.go:139-142`, `llm/providers/provider_error.go:57-91` | B | 私有 `contextLengthMarkers`；通用 OpenAI 路径硬编码 MiniMax `"用量上限"`/`"(2056)"`；Gemini `"google.rpc.RetryInfo"` | 引入 `ErrorClassifier` 扩展点；厂商规则下沉各自 Provider |
| `llm/providers/{minimax,openai_stream,openai_reasoning_models,openai_temperature}.go` | B | `"m3"` 子串判断、通用流耦合 `isMiniMaxM3`、`o1/o3/o4/gpt-5` 前缀表、重复 `"/chat/completions"` | 抽象 `ModelProfile` 与 OpenAI-compat 策略钩子 |
| `llm/providers/{gemini,gemini_native,openai,deepseek,deepseek_dsml,anthropic,reasoning}.go` | B/C/D | `gemini`/`openai`/`deepseek` 默认 URL 与模型名未统一进 `constants`；`deepseek` 忽略 `EmbeddingModel`；重复 `"stop"`/`"tool_calls"`/`"function"`/`"tool"`；`openai.go` 死代码 `textPreview`；`llm/stream_client.go` 生产包 `MockStreamClient`；`llm/common/reasoning.go` 静态白名单 | 默认 URL/模型全收口 `constants`；统一 `FinishReason*`/`ToolTypeFunction`；移除死代码并迁移 `MockStreamClient` |
| `workflow/{branch,parallel,durable_parallel,describe,durable,execute,diagnostics,recovery_manifest,graph,plan,refund/service}.go` | C/D | 跨文件重复 `"goagent-graph-v1"`、诊断状态（`"blocked"`/`"not_found"` 等）、事件类型、`"execution"`、`"goagent/plan/"`；默认 `MaxSteps=100`/`MaxConcurrency=4`；`refund/service.go:264` 写死 `"demo-refund-"` | 统一导出版本/事件/诊断/默认常量；退款前缀改为可配置 `ReceiptPrefix` |
| `multiagent/{adversarial,handoff_tools,isolation}.go` | A/C | `"critic"`/`"generator"`、`"handoff"`/`"candidate_output"`、`"adversarial_review"`、`"subagent"`、`"round %d critic: %s"`；500+ 字手写 `handoffArgsSchema` | 角色/键/事件常量化；返回值改 struct；加单测校验 Schema 与 `HandoffPacket` 同步 |
| `memory/{worker,community,graph,recall,tools}.go` | A/C/D | **12+ 套中文 LLM 提示词**（提取/关系/合并/反思/社区/实体判重/召回标签/4 个工具描述）；截断 `2000`/`500` runes；派生类别与错误码；`FinishReason` `"stop"` | 提供 `memory.PromptTemplates` 可覆盖配置；派生类别/状态常量化 |
| `memory/{memory,background_budget,derivation_worker,durable_state,graph,indexing,job,recall_index,state_*}.go` | C/D | `memory.go:163` 默认权重 `0.6/0.2/0.2` 未进 `constants`；`source="provider"`；重试/退避/分片/压缩调优魔法数字 | 权重迁入 `constants`；调优阈值按协议 vs 可调配置分层暴露 |
| `memory/memeval/{dataset,run,score}.go` | A/B/C/D | 写死中文评测/裁判提示词；`strings.Contains(verdict, "yes")` 易误判；重试 `4` 次与退避硬编码 | 提示词与重试可配置；裁判改整词/布尔解析 |
| `parsers/{output_parser,parser_react}.go` | A/B/C/D | 6 类解析器与 ReAct 英文格式说明模板写死；`BooleanOutputParser` 中英文词表不可扩展；`finalAnswerPattern` 漏用 `constants.MarkerFinalAnswer`；Markdown 围栏与克隆阈值重复 | 提供模板/词表 Option；复用 `constants.MarkerFinalAnswer` |

### 3.5 `management/`、`a2a/`、`mcp/`、`skills/`、`revision/`、`store/`、`cache/`、`observability/`、`harness/`、`devtools/`、`evaluation/`

| 文件与行号 | 类 | 硬编码内容 | 改造建议 |
| --- | --- | --- | --- |
| `a2a/remote/client.go`, `mcp/remote/{client,input}.go` | C/D | 重复 `PrincipalMetaKey = "goagent.principal"`、`maxInputRounds = 64`、`"goagent"/"1.0.0"`；动作枚举与持久键前缀散落 | 抽共享身份键与输入轮数常量；支持 Option 覆盖 |
| `skills/{catalog,fs,parse,prompt}.go`, `revision/{archive,revision}.go` | A/C/D | `"SKILL.md"` 3 处重复；`skills/parse.go` 长度上限未进 `constants`；`skills/prompt.go` 渲染格式写死；`revision` 运行时种类 `"native"`/`"executable"`/`"oci"` 未枚举化 | 导出 `skills.ManifestFile` 与 `revision.RuntimeKind`；渲染支持自定义回调 |
| `store/langgraph_store.go`, `cache/{base,simple_cache}.go` | C/D | 元数据键 `"namespace"`/`"key"`；Watch 缓冲 `100`；默认 TTL `5m`、清理周期 `1m` | 暴露 Option；默认值迁入 `constants` |
| `observability/{agent_metrics,metrics,telemetry,tracer,tracing,tracing_distributed}.go` | C/D | OTel 属性键、Span 名、Prometheus 指标名跨 4 个文件大量重复；Histogram Buckets、默认端点 `"localhost:4317"` 与导出器字符串写死 | 在 `observability` 建立统一 `semconv`/指标/Span 常量文件与 `ExporterType` 枚举；Buckets 可配置 |
| `harness/env/{executor,localfs}.go` | B/C/D | Docker daemon 英文错误子串反推退出码（B）；挂载路径 `"/workspace"`、`WaitDelay=1s`、超时 `10s`/`1m`、前缀 `"goagent-env-"` | 抽象可扩展错误分类器；容器路径与超时暴露为可选字段 |
| `devtools/{recorder,report}.go` | B/C/D | `report.go` 按 `"_waiting"`/`"_error"` 后缀推样式（B）；重复 `"goagent-graph-v1"`、`"events_dropped"`（C）；默认容量 `64`/`10000`（D） | 改用 `observe` 显式字段与 `workflow` 版本常量；容量常量化 |
| `management/*.go`（核心 + `httpapi`/`a2a`/`mcpserver`/`protocol`/`adapters`/`memstore`） | A/B/C/D | **全仓 C 类最大热点**：11 个存储表名、鉴权动作、6 套状态枚举、18+ `ErrorKind` 跨 15+ 文件散落裸写；`httpapi/handler.go` 用 URL 后缀推 `Location`/`Enabled`、`native_reconcile.go` 用 `"tool/"` 前缀、`retention.go` 用 `"task."` 前缀（B）；`native.go:243` 与 `mcpserver` 写死中文反馈文案（A）；分页/大小/保留期默认阈值（D） | 在 `management` 顶层建立统一强类型枚举常量文件；消除 URL/前缀启发式匹配；反馈文案与限制参数可配置 |
| `evaluation/{agentbench,executionbench,frameworkbench,hitlbench}/**/*.go` | A/C/D | `agentbench/run.go:234` 用 `strings.Replace` 替换中文提示词；`hitlbench` 提示词硬编码“旧金额88”；多处重复 provider/mode/端点/温度字面量 | 提示词模板参数化；模式/provider 复用枚举常量 |

---

## 4. 版本号写死的分类治理红线

全仓版本号硬编码不可一刀切处理，按性质分为 3 类：

| 版本号类别 | 典型位置 | 是否合理 | 治理策略 |
| --- | --- | --- | --- |
| **1. 持久格式 / 协议 Schema 版本** | `core/durable/operation.go`（`goagent-operation-v2`）、`core/durable/inbox.go`（`goagent-inbox-v1`）、`core/session/file.go`（`goagent-session-v1`）、`builder/contextpolicy/store.go`（`goagent-context-result-v1`）、`goagent-loop-v1`、`goagent-graph-v1`、`goagent-grants-v1`、`management/outcome/v1` | **必须写死（合理）** | 属于落盘结构与持久重放契约指纹，严禁改为外部配置或随软件发布号自动变化；仅须**消除跨文件重复裸写**，在归属包内收口为单一导出常量（如 `durable.OperationVersion`、`workflow.GraphFormatVersion`） |
| **2. 内置算法默认意图版本** | `builder/contextpolicy/compaction.go:118`（`"v1"`）、`offload.go:96`（`"v3"`）、`memory/derivation_worker.go:124`（`"1"`） | **合理（需常量化）** | 标识内置算法语义版本，仅在算法行为变更时递增；从函数体内抽为包级导出常量（如 `DefaultCompactionVersion`、`DefaultOffloadVersion`），便于测试、文档与排空检查引用 |
| **3. 软件/服务身份版本 & 外部 API 版本** | `mcp/remote/client.go:85`（`"1.0.0"`）、`management/mcpserver/server.go:79`（`"1.0.0"`）、`observability/telemetry.go:64`（`"1.0.0"`）、`llm/providers/gemini.go:57`（`"v1beta"`） | **不合理（必须改造）** | 1. 身份版本号允许宿主通过 Config/Option 显式传入，未传入时通过标准库 `runtime/debug.ReadBuildInfo()` 读取真实构建/模块版本（回退 `"dev"`），彻底消灭假 `"1.0.0"`；<br>2. 外部厂商 API 版本（如 Gemini `"v1beta"`）迁入 `constants/` 作默认值，并在 Provider Config 暴露可覆盖字段 |

---

## 5. 纳入三波次改造的落地排期

为避免大爆炸式改动，将上述硬编码治理按风险自然并入主改造方案的三个波次：

| 归属波次 | 本波次同步落地的硬编码治理项 |
| --- | --- |
| **Wave 1（低风险、零破坏性 API）** | 1. **立即清理生产包卫生隐患**：处理 `tools/search` 假引擎、`llm/stream_client.go` `MockStreamClient`、`llm/providers/openai.go` 死代码、`core/state/planes.go` 死 `op` 参数、`2147483647` → `math.MaxInt32`；<br>2. **统一安全与跨包基础常量**：收敛 `tools/policy` 与 `tools/shell` 两套 Shell 元字符；补齐全仓漏用的 `constants.Role*`；导出 `llm.FinishReason*`、`core/durable` 状态/失败分类/Schema 版本、`core/usage.Source*`、`skills.ManifestFile`、`PrincipalMetaKey`；<br>3. **版本号治理与默认端点收口**：消灭假 `"1.0.0"` 身份版本号（改用宿主注入 + `debug.ReadBuildInfo()` 回退 `"dev"`）；补齐 `llm/providers/{gemini,openai,deepseek}` 默认 URL/模型/API 版本（`"v1beta"`）到 `constants/` 并允许配置覆盖。 |
| **Wave 2（与 Scope / Spec 重构同步）** | 1. **LLM 错误分类与模型能力可扩展化**：落地 `llm.ErrorClassifier` 与 `ModelProfile`，将 MiniMax 专属规则从通用 OpenAI 路径剥离；<br>2. **A 类提示词模板化**：在 `builder`（`OutputConfig`/`LoopPrompts`/`RetrievalPromptTemplate`/`CompactionPrompts`）与 `memory`（`PromptTemplates`）引入可选提示词覆盖，并解耦 `compaction.go` 的中文前缀解析；<br>3. 统一 `builder` 内置钩子名（`HookCompaction`/`HookOffload`/`OwnerGoAgent`）与 `observe` 事件/阶段常量（消除 `observe/log.go` 与 `devtools/report.go` 后缀切割）。 |
| **Wave 3（外围清理与结构收口）** | 1. 整理 `management/` 顶层强类型枚举常量并消除 `httpapi`/`native_reconcile`/`retention` 字符串启发式；<br>2. 收敛 `observability/` 统一 `semconv`/指标/Span 常量；<br>3. 补齐 `parsers/` 模板/词表 Option 与 `evaluation/` 提示词参数化。 |
