# 审查问题独立复核报告（12-30-2026）

- 代码：goagent `3ac8cb77`、goagent-harness `28e5da91`、goagent-contrib `1c2f93b8`、goagent-examples `a63d6604`。
- 方法：7 个不带既有结论的新会话分模块逐条对照代码与测试，不采信文档里的修复标注；重点问题由主会话读码或重跑复现测试确认。只读，未改产品代码。
- 逐条明细：[recheck/](recheck/)（明细中的临时测试路径不入库）。

> **修复状态（12-30-2026 14:52:31）**
>
> **第一批已合并**：第 2 节 2 个 P1 与第 3 节前 7 个 P2。goagent [#99](https://github.com/kart-io/goagent/pull/99)（`2068f6a5`，随 v0.89.1 发布）、goagent-harness [#23](https://github.com/kart-io/goagent-harness/pull/23)（`b8115da0`）、goagent-contrib [#46](https://github.com/kart-io/goagent-contrib/pull/46)（`81edc5a6`）。
>
> **第二批已于 12-30-2026 合并，goagent 部分暂未发版**（条目在 CHANGELOG `[Unreleased]`，随下一版发布）：第 3 节其余 4 项与第 4 节。
> - goagent [#100](https://github.com/kart-io/goagent/pull/100)：运行时各项、自动发版缺口、归档分支重跑残留、文档。复查时另发现 DeepSeek 的 `aborted` 与 `insufficient_system_resource` 同类，一并按可重试错误处理。
> - goagent-harness [#24](https://github.com/kart-io/goagent-harness/pull/24)：依赖升级到 goagent v0.89.1（H-09）、`Approval.FullArgs` 携带完整参数（H-12）、README、govulncheck。
> - goagent-contrib [#47](https://github.com/kart-io/goagent-contrib/pull/47)、goagent-examples [#15](https://github.com/kart-io/goagent-examples/pull/15)：govulncheck。
>
> **未改**：
> - G-12 维持现状：分支按运行逐步产生，运行中无法区分“前缀拼错”与“该分支尚未执行”，中途告警会误报；由宿主在运行结束时调用 `UnmatchedLineage`。
> - H-09 剩余部分已完成：contrib `management/harness` 改用 harness `v0.1.2`（contrib#50），随 `management/harness/v0.6.0` 发布。
>
> **第三批已合并，并随 goagent v0.90.0、harness v0.1.2 发布**：第 6 节“无法确认”的 12 条。
>
> 全部报告的最终核对见第 8 节。以下正文保留复核时点的结论。

## 1. 结论

**没有全部解决。** 共 783 条，两轮重复报告的同一问题各计一条，存疑、移交与汇总表条目也计入。

| 范围 | 总数 | 已解决 | 部分解决 | 未解决 | 有意不改 | 不成立 | 无法确认 |
|---|---|---|---|---|---|---|---|
| [架构审计](recheck/arch.md) | 104 | 65 | 7 | 2 | 16 | 9 | 5 |
| [core 与运行时](recheck/core.md) | 105 | 88 | 4 | 1 | 3 | 7 | 2 |
| [llm 与支撑包](recheck/support.md) | 154 | 139 | 4 | 2 | 0 | 5 | 4 |
| [tools、mcp](recheck/tools.md) | 101 | 95 | 3 | 0 | 1 | 2 | 0 |
| [builder、多智能体](recheck/agents.md) | 113 | 105 | 3 | 0 | 2 | 2 | 1 |
| [memory、management](recheck/memmgmt.md) | 91 | 84 | 1 | 0 | 5 | 1 | 0 |
| [CI、脚本、评测](recheck/infra.md) | 115 | 109 | 1 | 2 | 0 | 3 | 0 |
| 合计 | 783 | 685 | 23 | 7 | 27 | 29 | 12 |

P0 均判为已解决。级别为复核建议，待用户确认。“确认”列：实测 = 主会话重跑复现；读码 = 主会话读码；未 = 只有复核会话的结论。

## 2. 建议 P1

| 问题 | 位置 | 来源 | 确认 |
|---|---|---|---|
| 后台子 Agent 重启或审批续跑后丢失主体、权限范围；重启后结果的污点也丢失。实测父运行禁止的 `write_file` 在重启后写入成功；读过不可信网页的结果不再触发审批；用普通 ctx 答复审批后续跑失败 | harness `background/background.go:73-86、448、734` | 审计 §14 列为未审风险，现确认成立 | 实测 |
| `api_caller` 跨调用共用 cookie，后一个用户带上前一个的登录态；`web_scraper` 的客户端写法相同（主会话未单独运行） | contrib `tools/practical/api_caller.go:34`、`web_scraper.go:30` | 新发现，tools-sub-17 只修了 goagent | 实测 |

## 3. P2

| 问题 | 位置 | 来源 | 确认 |
|---|---|---|---|
| 写工具已成功但结果无法编码（NaN 等），声明 `RetryFailed` 且允许多次尝试时恢复会重复执行 | `tools/dispatcher_durable.go:183-191` | core-durable-r2-02 | 实测 |
| `Reconcile` 找回结果时丢失执行期间的污点 | `core/durable/operation.go:443-458` | 新发现 | 实测 |
| 项目钩子授权后，Agent 改写被引用的脚本即可在沙箱外执行，不再要求授权 | harness `preset/trust.go:39`、`hooks.go` | 新发现 | 实测 |
| `api_caller` 缓存键不含认证与请求头，换用户命中他人响应（缓存默认关闭） | contrib `api_caller.go:442` | 新发现 | 实测 |
| 流式结束原因 `insufficient_system_resource` 被当作成功，参数恰为合法 JSON 时会执行工具；持久路径会拒绝 | `llm/providers/openai_stream.go:178`、`builder/tool_events.go:721` | 新发现 | 实测 |
| 写文件后、linter 完成前崩溃，变更日志缺记录，结束前验证被跳过 | harness `tools/coding/file_tools.go:131` | H-02 | 实测 |
| 记忆后端连续两轮失败时，较早一轮不再补登 | `builder/long_term_memory.go:92` | builder-02 | 读码 |
| 异步观察丢掉结束事件后 `goagent_inflight` 永久偏高 | `observability/observer_metrics.go:144` | observability-r2-05，修复时漏列 | 读码 |
| 生图接口 200 正文里的限流错误（OpenAI 兼容接口）与连接失败判为不可重试；MiniMax 限流已归类但仍不可重试 | `media/image/openai.go:98` | media-r2-02 | 实测 |
| 换实例后压缩删掉的引用编号会重新从 r1 分配 | `builder/contextpolicy/offload.go:205、306` | builder-contextpolicy-r2-04 | 读码 |
| README 称 `Rewound` 索引失败可用相同参数重试，实际须 `Reindex` | `memory/README.md:94` | memory-r2-06（行为属有意不改，文档不实） | 未 |

## 4. P3 与文档

- **行为（实测）**：Around 自带更短超时时丢弃迟到的成功（tools-01，原 P1）；升级后首次 `Prune` 提前删除旧失效关系（修复引入）；无 Subject 或无法编码的 Grant 不随其他实例撤销（G-09）；同一图节点内可绕过共享记忆写入限制。
- **行为（读码）**：provider 与 model 共用 128 个标签值（observability-r2-09）；Gemini 未防护跨主机重定向携带 API Key；开启 `ToolErrorFeedback` 后无法编码的结果仍结束回合；失去租约且保存超时时两个写入者可能都报成功（core-taskspace-01）；`memorytest` 持续冲突时不结束（memory-sub-09）；自动发版的升版缺口（ci-r2-02）；harness 仍依赖 goagent v0.82.1（H-09）。
- **行为（未经主会话复核）**：TraceID 换 Attempt 后断链（O-01）；预算前缀拼错不告警（G-12）；审批取不到完整参数（H-12）；归档分支重跑残留；govulncheck 只在 goagent CI 运行。
- **文档**：`docs/guides/MULTI_AGENT_PATTERNS{,_CN}.md:9`；`docs/api/TOOL_API.md:60`；`mcp/remote/README{,_CN}.md:77`；harness `README.md:11-12`；`multiagent/handoff.go` 的 `MaxHops` 无任何执行处；`API_STABILITY`、`ARCHITECTURE.md:108`（E-02）。

## 5. 已写明限制，不建议再改

- `mcp-01`：远端结果中超过 2^53 的整数由官方 SDK 解码时舍入。
- `llm-04`：自定义客户端不发结束标记就关闭通道，`StreamReader` 返回已收文本。
- `codec-04`：少数 `!!binary` 内容会多解码一次。

## 6. 无法确认的 12 条：逐条验证

按 12-30-2026 决定纳入修复范围。修复在 goagent#101（`a4d4bd79`）、goagent-harness#25（`80028d74`）、goagent-contrib#48（`bb427778`），**均已于 12-30-2026 合并**，goagent 与 harness 部分随 v0.90.0、v0.1.2 发布。

| # | 条目 | 状态 | 结论与证据 |
|---|---|---|---|
| 1 | Redis、pgvector、Qdrant 集成 | 已验证 | contrib CI 改用真实服务（含 Redis 主从与 Cluster），全部通过；Qdrant 测试原来不能连外部地址，已改（#48） |
| 2 | 真实模型与真实 MCP | 已验证（本地模型） | 官方 `server-everything` 2.5.1，stdio 与 Streamable HTTP：列工具、文本、图片、结构化内容、参数错误、人工输入续接、超时取消后继续调用、关闭均正常。**新发现并修复**：服务端每次结果 `_meta` 附带的自身信息（含内嵌图标）会进入模型上下文（#101）。真实模型按用户决定改用本地 Ollama 0.40.26：`gemma4:26b`、`glm-4.7-flash` 在 OpenAI 与 Anthropic 两种协议下，流式文本、无参工具且结果为空、真实 MCP 工具、精确参数（大整数、高精度小数）与持久重放（重放新增请求 0、效果 0）、取消全部通过，JSON 输出与 `nomic-embed-text` 嵌入也通过。`llama3.1:8b` 只有精确参数一项失败：绕过 goagent 直接请求 4 次，有 3 次模型自己改写了中文标签，goagent 按预期拒绝执行。云端供应商未测 |
| 3 | 性能基准与长稳 | 已验证（2 小时） | 全部基准能正常跑完（每项 200ms，只证明可运行，没有对比基线）；2 小时长稳通过：18785 个周期，请求与效果都是 37570，没有重复或丢失；堆采样峰值 5MiB、goroutine 采样峰值 12，第 1 小时后不再增长。未跑脚本默认的 24 小时 |
| 4 | 掉电持久性 | 已验证 | Linux 虚拟机上用 dm-log-writes 在每次块写入处截断并重新挂载：ext4（默认、writeback）、xfs、btrfs 共约 10266 个状态，已确认的写入无丢失、无不一致。覆盖 durable、session、revision 文件存储与 LocalFS。**新发现并修复**：`LocalFS.Remove` 删除后不同步目录，掉电后文件会恢复（#101）。未覆盖真实硬件、macOS、Windows |
| 5 | harness 沙箱内部实现 | 已审查并修复 | 见 #25。升级影响：远端须重装 `sandbox-runner` 并更新 `RunnerSHA256`；Landlock 一律报告 `partial`。SSH 写入和删除原先不同步磁盘，已修复（远端 coreutils 须 8.24 以上；验证了同步的调用顺序，没有做远端掉电测试）。未验证 Landlock ABI 6+ 与 amd64 实际执行 |
| 6 | 空字符串工具参数 | 未复现，保持现状 | Anthropic 协议的空参数已按 `{}` 处理；OpenAI 协议收到空串时仍拒绝。Ollama 的三个工具模型对无参工具都返回 `{}`，但 Ollama 自己会统一格式，不能证明云端供应商不发空串；没有证据前不放宽，以免把残缺的调用当成无参执行 |
| 7 | Anthropic 空工具结果 | 已修复 | #101；Ollama 的 Anthropic 兼容接口接受（它对原写法也接受），未用真实 Anthropic 密钥验证 |
| 8 | Kimi 流内错误类型 | 已修复 | #101；未用真实 Kimi 密钥验证 |
| 9 | 默认模型可用性 | 已核对文档 | 各默认模型名均能在官方文档或模型页查到；`gemini-embedding-001` 最早 2028-05-14 停用。只证明名称存在，没有逐个用密钥调用。Ollama 默认模型 `llama2` 不支持工具，用默认值运行带工具的 Agent 会收到 400（用同样不支持工具的 `gemma3:12b` 实测），已改为 `llama3.1`（#101） |
| 10、11 | `processgroup.Kill` 编号复用 | 已修复 | #101 |
| 12 | Windows 上 LocalFS 目录同步 | 已修复 | #101，新增 Windows CI 作业，另修复 Windows 上文件存储的并发问题 |

其他：contrib pgstore 测试偶发超时一次（`sessiontest.go:478`），随后 6 次通过，原因未查明。

## 7. 复核中的偏差

架构组运行 examples 测试时，`TestGeminiLive` 因环境里有 `GEMINI_API_KEY` 向 Gemini 发出两次请求，均因密钥无效被拒，没有生成内容。

## 8. 全部报告的最终核对（12-30-2026）

按合并后的 goagent `a4d4bd79`、goagent-harness `80028d74`、goagent-contrib `bb427778` 核对。

| 报告 | 结果 |
|---|---|
| 架构审计、两轮逐目录 Bug 审核（`docs/reviews/`，共 783 条） | P0、P1、P2 中没有待修的缺陷。复核时的 23 条部分解决、7 条未解决与 12 条无法确认，除下列剩余项外都已修复或验证 |
| 代码质量审计（`docs/audit/`，v0.76.0，不在 783 条内） | 无 P0/P1；P2 全部标为已修（采信其修复报告，本次未逐条重测）；P3 有 19 个编号暂缓、1 个部分完成 |
| 硬编码审计（`docs/design/archive/`，不在 783 条内） | 属改进方案。只核对了第 2 节 8 类优先项：大部分已落地；第 3 节逐文件清单未核对 |

**剩余项**

- H-09 已完成：contrib `management/harness` 已改用 harness `v0.1.2`，标签 `management/harness/v0.6.0` 于 01-01-2027 推送。
- 维持现状：G-12；第 5 节 3 条限制；空字符串工具参数；27 条有意不改。
- 代码质量审计 P3 暂缓：ARCH-006、ARCH-010、CONC-001、CONC-002、CONC-104、CONC-003、GO-QUALITY-002、GO-QUALITY-003、GO-QUALITY-006、API-007、API-009、STD-005、STD-007、TEST-002、TEST-003、TEST-004、TEST-005、TEST-008、TEST-009。ARCH-009 只补了测试，`management/worker.go` 未拆分（现 1370 行）。其中只有 CONC-002/104 影响调用方判断：文件已提交、但目录同步失败时返回普通错误，调用方会以为没写入；已在 [goagent#102](https://github.com/kart-io/goagent/pull/102) 修复（新增 `durable.ErrCommitIncomplete`，已合并）。
- 硬编码审计未落地：`memory/memeval/run.go:160` 用包含 `yes` 判对错，“not yes”会误判（已在 [goagent#102](https://github.com/kart-io/goagent/pull/102) 改为整词解析，已合并）；`evaluation/agentbench/run.go:235` 靠替换中文句子改提示词；`management/retention.go:24` 靠前缀识别操作；`PrincipalMetaKey`、`maxInputRounds` 在 a2a 与 mcp 各有一份；提示词模板只在上下文压缩处可定制。
- contrib CI 的 Redis Cluster 作业（#48 新增）可能偶发失败：合并后首次运行时 57004 端口的容器启动即退出，日志随 `--rm` 删除。推断是所用端口在 Linux 临时端口范围内、又走 host 网络，被其他连接占用。本地占用总线端口可复现启动即退出，但 CI 当时的日志已丢失，不能直接证实。已在 [contrib#49](https://github.com/kart-io/goagent-contrib/pull/49) 把端口移到 32768 以下并保留容器日志，CI 通过，已合并。
- 未验证：真实 Anthropic、Kimi 等云端供应商；真实硬件、macOS、Windows 的掉电；24 小时长稳；pgstore 测试偶发超时一次的原因。

**旧报告中已过时的说法**：`docs/audit/CODE_QUALITY_REMEDIATION_REPORT.md` 称 master 分支保护暂缓，实际已启用（必过 Lint、Test、Build、Validate PR、Security Scan，管理员不受限）；所列下游升级也已完成。`Fix release notes` 工作流文件已不在 master，但注册仍在；仓库默认 workflow 权限因账号权限不足无法查询。
