# GoAgent 逐目录 Bug 审核：第二轮报告与两轮对比

> **独立复核更正（12-30-2026）**：下述“全部修复”不准确，剩余与新发现的问题见 [RECHECK_REPORT.md](RECHECK_REPORT.md)。
>
> **修复状态（12-30-2026）**：5 个 P0、33 个 P1 已全部修复，P2/P3 已逐条处理，均已合入 master 并随 v0.89.0 发布。只有 `codec-02`、`codec-04` 留有写明的残余限制。正文保留审核时点（基线 `093f5ff1`）的结论，不随修复改写。
>
> | 范围 | PR | 方案与明细 |
> |---|---|---|
> | 第 1、2 批：P0、`tools-03`、`ci-r2-01/02/03` | #84 | [TAINT_BOUNDARY_FIX.md](../design/TAINT_BOUNDARY_FIX.md) |
> | 第 3 批：重复副作用、`harness-01` | #85 | [DUPLICATE_EFFECT_FIX.md](../design/DUPLICATE_EFFECT_FIX.md) |
> | 第 4、5 批：隔离与其余 P1 | #86 | [SESSION_ISOLATION_FIX.md](../design/SESSION_ISOLATION_FIX.md)、[P1_REST_FIX.md](../design/P1_REST_FIX.md) |
> | 第 6、7 批：P2/P3 | #86、#87、#89、#90 | [P2_P3_FIX.md](../design/P2_P3_FIX.md)、[逐条明细](p2-p3-fix/) |
> | 存疑项与已知限制 | #91、#93、#95 | [P2_P3_FIX.md](../design/P2_P3_FIX.md) 4.3–4.5 |

- 日期：2026-12-28
- 基线：`093f5ff1`（两轮相同；期间产品代码未改）
- 分支：`audit/per-directory-bug-hunt`（只新增文档）
- 分报告、规程与进度：[bug-hunt-r2/README.md](bug-hunt-r2/README.md)
- 第一轮：[BUG_HUNT_REPORT.md](BUG_HUNT_REPORT.md)。问题清单、数量与定级以本文为准

## 1. 结论

两轮合并去重后，共确认 **371 个问题**（审核时均未修复，现状见文首）：

| 级别 | 含义 | 第一轮 | 两轮合并 |
|---|---|---|---|
| P0 | 数据损坏、安全绕过或常规路径崩溃 | 4 | **5** |
| P1 | 可达场景下结果错误、重复副作用或泄漏 | 28 | **33** |
| P2 | 边界条件下出错 | 101 | 144 |
| P3 | 影响很小，含文档与注释错误 | 114 | 189 |
| 合计 | | 247 | **371** |

1. **第一轮的结论基本可靠**：247 条中 244 条成立，2 条被否定，1 条缺上游证据、暂不计入。
2. **5 个 P0 是同一类问题**：运行读过不可信内容后，写工具本应先审批，但“不可信”标记（污点）中途丢失，写操作直接执行。第二轮新增的 `builder-r2-12` 是另一条丢失路径，只修第一轮的 4 个不够。
3. **问题很可能还没有找完**：第二轮盲审没有发现第一轮的 1 个 P0 和 9 个 P1，又找到第一轮没有的 1 个 P0 和 6 个 P1。371 条不能当作全部。

建议先把 5 个 P0 作为一组修复，再按第 6 节的批次处理。

## 2. 两轮对比

| 第一轮 247 条的去向 | 数量 |
|---|---|
| 两轮一致 | 184 |
| 第二轮漏报，核实后成立 | 60 |
| 否定 | 2 |
| 未定 | 1 |

371 = 184 + 60 + 123 条新增 + 4 条拆分（`management-04`、`errors-04`、`observability-04`、`observability-09` 各拆成两条）。新增的 123 条包含第一轮存疑、本轮证实的问题，也包含第一轮没审的 CI 部分 15 条。

**否定与未定**

| 编号 | 结论 | 依据 |
|---|---|---|
| [llm-05](bug-hunt-r2/llm.md) | 否定 | `llm/providers/gemini_native_test.go:148-156` 断言必须拒绝其他提供方的状态，是有意设计 |
| [harness-13](bug-hunt-r2/harness.md) | 否定 | `harness/env/README.md` 已写明替换文件时不保留所有者；可顺手补上“属组” |
| [llm-01](bug-hunt-r2/llm.md) | 未定 | 请求确实缺少 `content` 字段，但危害取决于上游是否拒绝，需用真实接口测试；若返回 400，应定 P1。12-30-2026 复核：已在 goagent #89 修复；MiniMax 实测返回 200，其他供应商未测，见 `docs/design/P2_P3_FIX.md` 4.7 |

**主要定级变化**

| 编号 | 变化 | 理由 |
|---|---|---|
| [multiagent-01](bug-hunt-r2/multiagent.md) | P1 → P2 | 触发前提是宿主改了提示词却没有按 godoc 提升 `Version` |
| [core-session-07](bug-hunt-r2/core-session.md) | P3 → P2 | 残余文件会使会话创建失败且不再重试 |
| [core-taskspace-01](bug-hunt-r2/core-taskspace.md) | P3 → P2 | 两个执行者会都认为自己认领成功 |
| [core-05](bug-hunt-r2/core.md) | P3 → P2 | 凭据会写进日志 |
| [interfaces-02](bug-hunt-r2/interfaces.md) | P3 → P2 | 已实测会改到库内数据并触发数据竞争 |
| [plugin-04](bug-hunt-r2/plugin.md) | P3 → P2 | 写入合成结果会改到宿主的配置 |
| [skills-04](bug-hunt-r2/skills.md) | P3 → P2 | 技能会静默缺失 |
| [tools-08](bug-hunt-r2/tools.md) | P3 → P2 | 子 Dispatcher 的结果回调会静默丢失 |

其余调整见各分报告的对比表。

## 3. 方法与限制

- **方式**：39 个目录各用一个独立会话逐文件通读。先不看第一轮结果独立审核，再逐条对比。
- **复核**：主会话核对了每份报告的关键源码，并重跑复现测试。测试用 `go test -overlay` 注入，没有写进仓库。
- **判断标准**：godoc、目录 README 与 `docs/` 中的契约；文档写明的取舍不算问题。

限制：

- **部分审核并非完全独立**：`utils` 有 6 条标题、`constants-01` 的内容事先暴露。多个会话还被自动注入了历史记忆的标题，但不含具体结论。
- **没有用真实上游验证**：`media-01` 依据 SDK 注释，`media-06` 依据官方弃用文档，`llm-01` 未定。
- **个别结论没有重跑或线上演示**：
  - `internal` 的 2 组测试、`revision-r2-02` 没有重跑。
  - `ci-r2-04`、`ci-r2-10` 只读过工作流，没有线上演示。
- **环境**：只在 macOS 上运行；没有跑仓库的全量测试。

## 4. P0：写操作绕过审批（5 条）

| 编号 | 归类 | 位置 | 触发 | 修复方向 |
|---|---|---|---|---|
| [internal-01](bug-hunt-r2/internal.md) | 一致 | `internal/execscope/scope.go:186-195` | 图节点先读不可信内容，再调用一个内部运行子 Agent 的工具，由子 Agent 写入 | `CurrentTaint` 合并各级父记录器的污点 |
| [core-durable-04](bug-hunt-r2/core-durable.md) | 第一轮独有 | `core/durable/operation.go:418-421` | `durable.Do` 包住不可信读取，读取完成后外层节点失败并重跑 | 把污点写进操作记录，回放时还原 |
| [workflow-02](bug-hunt-r2/workflow.md) | 一致 | `workflow/durable_parallel.go:223-226`、`:274-276` | 并行分支在 `durable.Do` 内读不可信内容，再等待人工，之后恢复 | 等待时按分支保存并上报污点，重入时还原 |
| [workflow-03](bug-hunt-r2/workflow.md) | 一致 | `workflow/execute.go:74`、`:80-98`；`workflow/durable.go:381`、`:392`、`:516-518` | 子图前面的节点读过不可信内容，后面的节点失败，父图容忍失败并继续 | 所有返回路径都上报累计污点 |
| [builder-r2-12](bug-hunt-r2/builder.md) | **新增** | `builder/configurable_agent.go:81`、`builder/session_log.go:67` | 同一图节点内先读不可信内容，再运行带 `SessionLog` 的 Agent；之后独立运行同一会话 | 两处改读 `CurrentTaint` |

- `builder-r2-12` 违反 `docs/guides/EXECUTION_GOVERNANCE_CN.md:84`。试改 `internal-01` 后，它的复现测试仍然失败；而它的修法又依赖 `CurrentTaint`，两条应一起改。
- `workflow-02` 在内存图 `workflow/parallel.go:125-129` 有同样的遗漏（只读过代码），应一并处理。
- `workflow-03` 对应的设计文档自相矛盾，见第 8 节。

## 5. P1（33 条）

“归类”一列：**一致**表示两轮都发现，**第一轮独有**表示第二轮漏报但核实成立，**新增**表示第二轮首次发现。

### 5.1 重复副作用与结果误报（6 条）

| 编号 | 归类 | 触发场景与后果 | 修复方向 |
|---|---|---|---|
| [workflow-01](bug-hunt-r2/workflow.md) | 一致 | `CompleteQuorum` 加 `BranchFailFast` 时失败过多，已成功分支的结果被丢弃，重跑时再执行一次 | 只有“已够数”引起的取消才按中止处理 |
| [tools-01](bug-hunt-r2/tools.md) | 一致 | 配置了 Pipeline，工具成功返回时 ctx 已取消，成功被记为失败；允许重试的工具会重跑 | 保留已有结果；需先定此时是否执行 PostHook |
| [multiagent-02](bug-hunt-r2/multiagent.md) | 第一轮独有 | 工具已生效，但保存终态时存储失败一次；复现中退款执行 2 次且不报错 | 给存储失败加可识别的分类并上抛 |
| [mcp-02](bug-hunt-r2/mcp.md) | 第一轮独有 | 续接请求已执行但响应丢失，仍返回旧检查点；宿主再次续接，付款 2 次 | 请求发出后失败，不再返回可续接的检查点 |
| [mcp-06](bug-hunt-r2/mcp.md) | 第一轮独有 | 远端已执行但响应丢失，被记为普通失败并重试 | 传输错误默认标为 `ErrEffectUnknown` |
| [a2a-02](bug-hunt-r2/a2a.md) | 第一轮独有 | 对端已处理消息，但连接被重置，结果不明被记为确定失败 | 与 `mcp-06` 一并处理 |

### 5.2 无法恢复或任务卡死（7 条）

| 编号 | 归类 | 触发场景与后果 | 修复方向 |
|---|---|---|---|
| [management-01](bug-hunt-r2/management.md) | 一致 | 分叉失败后重试时源会话正忙，Worker 主循环一直等锁，所有会话停摆 | 取锁前先查占用，并给取锁加超时 |
| [management-sub-01](bug-hunt-r2/management-sub.md) | 一致 | `BuildGraph` 返回可重试错误，任务却直接终态失败 | 出错时只返回清理函数和错误 |
| [core-durable-01](bug-hunt-r2/core-durable.md) | 一致 | 步骤数据含多余空白或未转义的 `<`、`>`、`&`，保存后字节改变，续跑被拒 | 首次使用前就转成与落盘相同的形式 |
| [tools-02](bug-hunt-r2/tools.md) | 一致 | PreHook 换成 `MaxAttempts` 不同的工具，调用已成功但每次恢复都被拒 | 回放时沿用记录中的 `MaxAttempts` |
| [a2a-01](bug-hunt-r2/a2a.md) | 一致 | 恢复持久发送时归属查询失败一次，操作永久失败，人工输入没有发出 | 把归属检查移进首次发送的执行函数 |
| [memory-02](bug-hunt-r2/memory.md) | 第一轮独有 | 模型或存储短暂故障，任务零间隔用完重试次数，丢失这些轮次的记忆 | 持久记录下次重试时间，加有界退避 |
| [builder-r2-02](bug-hunt-r2/builder.md) | **新增** | 配置 `SessionLog` 的持久 Followup 轮中断后，无法用原执行键恢复，输入停在日志里 | 把本执行键派生的 `followup/N` 视为同一次运行 |

### 5.3 数据丢失、损坏或未按时擦除（7 条）

| 编号 | 归类 | 触发场景与后果 | 修复方向 |
|---|---|---|---|
| [harness-01](bug-hunt-r2/harness.md) | 一致 | 文件或父目录被换成指向别处的符号链接后回滚，覆盖或删除无关文件 | 回滚前重新解析路径，不一致就报错并保留记录 |
| [core-session-01](bug-hunt-r2/core-session.md) | 第一轮独有 | 同一步既压缩旧历史又有新消息，下次压缩后，这些新消息的原文没有接口能取回 | 把新增消息写成独立事件，或让 `Archived` 收集被替换的消息 |
| [memory-01](bug-hunt-r2/memory.md) | 一致 | 同一事实被取代两次后一次回退，最早的事实没有恢复，之后被物理删除 | 沿取代链跳过同样被退回的中间记录 |
| [memory-r2-02](bug-hunt-r2/memory.md) | **新增** | `Forget` 之后该命名空间没有新的写入，明文不会按 `EraseWithin` 擦除 | 登记待擦除的作用域，由 `Maintain` 到期压缩 |
| [builder-contextpolicy-01](bug-hunt-r2/builder-contextpolicy.md) | 一致 | 配置 `SessionLog` 与 `Offload` 时，上一轮的结果引用失效，后续轮次失败 | 写入会话前还原原文，或让作用域跟随会话 |
| [builder-contextpolicy-02](bug-hunt-r2/builder-contextpolicy.md) | 第一轮独有 | 工具执行期间收到 `Steer` 并触发压缩，模型还没看过的工具结果被压缩掉 | 压缩前先同步，并保护最近一组工具结果 |
| [builder-contextpolicy-04](bug-hunt-r2/builder-contextpolicy.md) | 一致 | 本轮追加用户消息且请求超出 `MaxTokens`，本轮问题被整组裁掉 | 由 Builder 传入本轮起点，从该处开始保护 |

### 5.4 授权、污点与隔离（7 条）

| 编号 | 归类 | 触发场景与后果 | 修复方向 |
|---|---|---|---|
| [tools-03](bug-hunt-r2/tools.md) | 一致 | 工具在结果上自标不可信，PostHook 替换结果后标记丢失，写工具跳过审批 | 在钩子之前记下标记，之后合并 |
| [tools-sub-01](bug-hunt-r2/tools-sub.md) | 一致 | 带路径的 `Deny`、`Ask` 规则（如 `./deploy.sh`）永不匹配，被更宽的 `Allow` 放行 | 原词与去掉路径后的词任一匹配即命中 |
| [tools-sub-17](bug-hunt-r2/tools-sub.md) | 第一轮独有 | 同一 `APITool` 服务两个会话，后者带着前者的 cookie 发请求 | 关闭 cookie jar |
| [builder-contextpolicy-03](bug-hunt-r2/builder-contextpolicy.md) | 一致 | 工具返回的外部文本伪装成结果引用，干扰其他证据或让运行失败 | 给引用加可信标记或签名 |
| [builder-r2-01](bug-hunt-r2/builder.md) | **新增** | 父 Agent 已有会话历史，工具内用 `child.Start(ctx, …)` 运行子 Agent，子 Agent 会收到父会话历史 | `Handle.run` 每轮都写入 `historyKey`，首轮写空值 |
| [builder-r2-03](bug-hunt-r2/builder.md) | **新增** | 父子 Agent 都配置 Offload，子 Agent 复用父级的临时作用域：证据不释放，工具调用 ID 相同时执行失败 | 嵌套执行生成并释放自己的作用域 |
| [multiagent-r2-01](bug-hunt-r2/multiagent.md) | **新增** | `HandoffTools` 的成员沿用父会话 ID：委派必定失败，或读到父对话并破坏父轮次 | 每次调用给成员绑定专用会话 ID |

### 5.5 大整数被改写（3 条）

都是把数字解码成 `float64` 造成的：超过 2^53 的整数会变成另一个数，而且不报错。

| 编号 | 归类 | 入口 | 修复方向 |
|---|---|---|---|
| [mcp-01](bug-hunt-r2/mcp.md) | 一致 | MCP 结构化结果、人工输入回应 | 恢复值用 `json.UseNumber`；结构化结果在 SDK 内已丢失精度，需另取原文或反馈上游 |
| [tools-sub-02](bug-hunt-r2/tools-sub.md) | 一致 | `APITool` 的 JSON 响应 | 用 `json.UseNumber`；依赖 `float64` 断言的调用方会受影响 |
| [llm-08](bug-hunt-r2/llm.md) | 一致 | DeepSeek 以文本写出的工具调用参数 | 保留原始 JSON |

### 5.6 图像生成与发版（3 条）

| 编号 | 归类 | 触发场景与后果 | 修复方向 |
|---|---|---|---|
| [media-01](bug-hunt-r2/media.md) | 一致 | OpenAI 默认模型 `gpt-image-1` 的请求固定带上它不支持的 `response_format` | GPT 图像系列不发送该字段 |
| [media-06](bug-hunt-r2/media.md) | 第一轮独有 | Google 默认模型 `imagen-3.0-generate-002` 已关停 | 更换默认模型，并核对新模型的请求格式 |
| [ci-r2-01](bug-hunt-r2/ci.md) | **新增** | 推送 `v1.0.0-rc.1` 后合入任一 `fix:`，会自动发布正式版 `v1.0.1`，绕过“v1 须手动指定”。尚未发生 | 升版基线与“已发版”判断只认正式 tag |

**修复 `ci-r2-01` 之前，不要推送预发布 tag。** 误发的正式版会被模块代理缓存，无法撤回。

## 6. 建议修复顺序

| 批次 | 内容 | 主要风险与应对 |
|---|---|---|
| 1 | 5 个 P0，加 `tools-03` | 审批会变多：保留“无污点时不审批”的对照测试，并写入 CHANGELOG |
| 2 | `ci-r2-01`，以及 `ci-r2-02`（破坏性变更按 patch 发布）、`ci-r2-03`（重跑失败作业会发布更低版本） | 改动影响发版：先在临时仓库演练 |
| 3 | 重复副作用（5.1） | 原来自动重试的调用会改为等待人工：明确拒绝、连接未建立的情况仍按普通失败处理 |
| 4 | 隔离与停摆：5.4 其余 6 条、`management-01` | 依赖 cookie 保持登录或子 Agent 共享会话的宿主会受影响：在 CHANGELOG 写明迁移方式 |
| 5 | 其余 P1 | 涉及持久格式的改动可能使旧数据无法恢复：用旧格式样本做恢复测试 |
| 6 | P2，按目录成批处理 | 同一根因的条目合并修 |
| 7 | P3 与第 8 节的文档 | 风险低，随所在目录一起处理 |

每条修复前，先把分报告中的复现测试移入仓库并确认它失败，再改代码。

## 7. 需要拍板

五项均已决定并处理：第 2 项见 [TAINT_BOUNDARY_FIX.md](../design/TAINT_BOUNDARY_FIX.md) 第 7 节，第 3–5 项见 [P2_P3_FIX.md](../design/P2_P3_FIX.md) 第 4 节。以下为当时的问题。

1. **先修哪些**：建议从第 1 批开始。
2. **旧日志如何兼容（`core-durable-04`）**：旧记录没有污点字段。~~建议按“不可信”处理，代价是升级后会多出一些审批。~~建议已改为按“没有污点信息”处理，理由见[修复方案](../design/TAINT_BOUNDARY_FIX.md)第 7 节。
3. **工具自报“中危”是否采信（`tools-12`）**：现在未登记的非只读工具自报中危，就能通过 `MaxRiskLevel=medium`，与接口文档不符，但测试与 CHANGELOG 把它记为有意行为。建议按高危处理，代价是部分现有工具会被拦下。`interfaces-r2-02` 的改法取决于这个决定。
4. **`ANTHROPIC_CUSTOM_HEADERS` 是否继续生效（`llm-r2-06`）**：该环境变量的内容会发给显式配置的第三方端点。建议在自定义端点上忽略它。
5. **是否用真实密钥测试 `llm-01`**：需要向 OpenAI 兼容接口发一次请求，才能定级。

## 8. 过期或矛盾的文档

12-30-2026 复核：表中各文档与下列文档均已随修复更正，或改代码后说法已成立。例外是 `MULTI_AGENT_PATTERNS` 中英文两份（示例路径仍不存在，独立复核发现），以及 `MIDDLEWARE_API.md:61`，它本身正确，改的是与它矛盾的 `core/middleware` README。以下为审核时的问题。

| 文档 | 问题 | 相关编号 |
|---|---|---|
| `docs/design/GRAPH_TAINT_G03.md:123,135` | 与同一文档 `:17,142` 矛盾 | workflow-03 |
| `docs/guides/CACHING_GUIDE.md:16`、`CACHING_GUIDE_CN.md:16`、`cache/README.md:39` | 写 `ttl <= 0` 时取 5 分钟，实际永不过期 | cache-01 |
| `docs/guides/CONSTANTS_MIGRATION.md:102` 及中文版 | `DefaultModelResendAttempts` 实际不参与校验 | — |
| `docs/design/TASK_WORKSPACE.md:195` | 仍写“不另设提交超时” | — |
| `llm/providers/README.md:57` | 超时说明与代码不符 | — |
| `testing/README.md:413-417` | 示例不能编译 | testing-15 |
| `store/README.md` | 描述了不存在的接口和错误码 | store-03 |
| `scripts/README.md:27`、`.github/workflows/README.md:340` | 所述手动发版脚本不可用 | scripts-01 |

下列文档也有与代码或其他文档不一致的说明，具体见对应目录的分报告：
`docs/design/MEMORY_G2_DERIVATION.md:549`、`docs/design/MESSAGE_KIND_R1_1.md:275`、`docs/api/MIDDLEWARE_API.md:61`、`docs/api/TOOL_API.md:27`、`docs/guides/PROTOCOL_ADAPTERS.md:33`、`docs/guides/MULTI_AGENT_PATTERNS.md:9` 及中文版、`docs/guides/CACHING_GUIDE_CN.md:37`、`docs/guides/COMPATIBILITY_CLEANUP_CN.md:87`、`utils/httpclient/README.md:69`、`interfaces/README*.md:29`、`CHANGELOG.md:1972`。

## 附录：各目录数量

“一致”“独有”按第一轮编号计数，拆分的条目只计一次，所以少数行的三类之和比“成立”少 1 或 2。

| 目录 | 分报告 | 成立 | P0 | P1 | P2 | P3 | 一致 | 第一轮独有 | 新增 |
|---|---|---|---|---|---|---|---|---|---|
| `core/durable`（含子目录） | [core-durable](bug-hunt-r2/core-durable.md) | 8 | 1 | 1 | 2 | 4 | 2 | 2 | 4 |
| `core/session`（含子目录）、`core/internal/txnlog` | [core-session](bug-hunt-r2/core-session.md) | 12 |  | 1 | 7 | 4 | 6 | 4 | 2 |
| `tools`（仅根包） | [tools](bug-hunt-r2/tools.md) | 16 |  | 3 | 8 | 5 | 8 | 4 | 4 |
| `builder`（仅根包） | [builder](bug-hunt-r2/builder.md) | 17 | 1 | 3 | 3 | 10 | 3 | 4 | 10 |
| `memory`（仅根包） | [memory](bug-hunt-r2/memory.md) | 11 |  | 3 | 6 | 2 | 4 | 2 | 5 |
| `management`（仅根包） | [management](bug-hunt-r2/management.md) | 14 |  | 1 | 9 | 4 | 5 | 3 | 5 |
| `workflow` | [workflow](bug-hunt-r2/workflow.md) | 8 | 2 | 1 | 2 | 3 | 7 |  | 1 |
| `internal` | [internal](bug-hunt-r2/internal.md) | 3 | 1 |  | 1 | 1 | 2 |  | 1 |
| `core/budget` | [core-budget](bug-hunt-r2/core-budget.md) | 6 |  |  | 1 | 5 | 4 | 1 | 1 |
| `builder/contextpolicy` | [builder-contextpolicy](bug-hunt-r2/builder-contextpolicy.md) | 14 |  | 4 | 4 | 6 | 8 | 1 | 5 |
| `core` 根包及 `flow`、`logging`、`middleware`、`observe`、`state`、`usage` | [core](bug-hunt-r2/core.md) | 8 |  |  | 2 | 6 | 3 | 2 | 3 |
| `tools` 的全部子目录 | [tools-sub](bug-hunt-r2/tools-sub.md) | 26 |  | 3 | 9 | 14 | 12 | 5 | 9 |
| `management` 的全部子目录 | [management-sub](bug-hunt-r2/management-sub.md) | 14 |  | 1 | 7 | 6 | 6 | 2 | 6 |
| `llm`（含子目录） | [llm](bug-hunt-r2/llm.md) | 14 |  | 1 | 8 | 5 | 7 | 2 | 5 |
| `multiagent` | [multiagent](bug-hunt-r2/multiagent.md) | 11 |  | 2 | 6 | 3 |  | 5 | 6 |
| `mcp` | [mcp](bug-hunt-r2/mcp.md) | 9 |  | 3 | 3 | 3 | 2 | 4 | 3 |
| `a2a` | [a2a](bug-hunt-r2/a2a.md) | 4 |  | 2 | 1 | 1 | 2 | 1 | 1 |
| `harness` | [harness](bug-hunt-r2/harness.md) | 17 |  | 1 | 8 | 8 | 10 | 4 | 3 |
| `execution` | [execution](bug-hunt-r2/execution.md) | 4 |  |  | 2 | 2 | 2 |  | 2 |
| `plugin` | [plugin](bug-hunt-r2/plugin.md) | 6 |  |  | 3 | 3 | 3 | 2 | 1 |
| `skills` | [skills](bug-hunt-r2/skills.md) | 6 |  |  | 4 | 2 | 5 |  | 1 |
| `store` | [store](bug-hunt-r2/store.md) | 3 |  |  | 1 | 2 | 3 |  |  |
| `media` | [media](bug-hunt-r2/media.md) | 8 |  | 2 | 2 | 4 | 5 | 1 | 2 |
| `core/taskspace` | [core-taskspace](bug-hunt-r2/core-taskspace.md) | 4 |  |  | 1 | 3 | 2 | 1 | 1 |
| `memory/memeval`、`memory/memorytest` | [memory-sub](bug-hunt-r2/memory-sub.md) | 12 |  |  | 5 | 7 | 8 | 1 | 3 |
| `cache` | [cache](bug-hunt-r2/cache.md) | 4 |  |  |  | 4 | 3 |  | 1 |
| `codec` | [codec](bug-hunt-r2/codec.md) | 13 |  |  | 4 | 9 | 10 | 2 | 1 |
| `errors` | [errors](bug-hunt-r2/errors.md) | 10 |  |  | 5 | 5 | 3 | 1 | 5 |
| `interfaces` | [interfaces](bug-hunt-r2/interfaces.md) | 3 |  |  | 1 | 2 | 2 |  | 1 |
| `observability` | [observability](bug-hunt-r2/observability.md) | 16 |  |  | 6 | 10 | 10 | 1 | 3 |
| `revision` | [revision](bug-hunt-r2/revision.md) | 1 |  |  |  | 1 | 1 |  |  |
| `utils` | [utils](bug-hunt-r2/utils.md) | 9 |  |  | 4 | 5 | 7 |  | 2 |
| `testing` | [testing](bug-hunt-r2/testing.md) | 17 |  |  | 9 | 8 | 14 | 1 | 2 |
| `evaluation` | [evaluation](bug-hunt-r2/evaluation.md) | 9 |  |  | 2 | 7 | 4 | 1 | 4 |
| `scripts` | [scripts](bug-hunt-r2/scripts.md) | 7 |  |  | 3 | 4 | 4 | 1 | 2 |
| `.github/workflows`、`Makefile`（第一轮未审） | [ci](bug-hunt-r2/ci.md) | 15 |  | 1 | 2 | 12 |  |  | 15 |
| `devtools` | [devtools](bug-hunt-r2/devtools.md) | 2 |  |  |  | 2 | 2 |  |  |
| `constants` | [constants](bug-hunt-r2/constants.md) | 3 |  |  |  | 3 | 3 |  |  |
| `examples` | [examples](bug-hunt-r2/examples.md) | 7 |  |  | 3 | 4 | 2 | 2 | 3 |
| **合计** | 39 | 371 | 5 | 33 | 144 | 189 | 184 | 60 | 123 |

第一轮的 P2 清单见[第一轮报告附录 B](BUG_HUNT_REPORT.md)；两轮合并后的 P2、P3 条目与证据见各分报告。
