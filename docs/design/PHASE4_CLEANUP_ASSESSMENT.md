# Phase 4 存量清理评估

基线：`2e565b2c`（v0.76.0），分支 `chore/quality-remediation`。来源：`docs/audit/CODE_QUALITY_AUDIT.md` 的 ARCH-001 至 ARCH-010 与 P3 清单。

本文只做评估。没有修改任何 Go 代码，没有删除文件，没有提交。所有"可删"结论都等待 owner 批准。

## 0. 一个必须先纠正的前提

审计称 `utils` 与 `harness/env` 执行器"无调用方"。仓内成立，跨仓不成立：

- `goagent-contrib/tools/practical/{file_read,file_write,file_management,file_compression}.go` 导入 `goagent/utils`，调用 `utils.CloseQuietly` 共 11 处。
- `goagent-contrib/acp/session.go:75` 与 `goagent-harness/tools/coding/workspace.go:78` 使用 `env.LocalExecutor`。
- `gh search code` 只索引 kart-io/goagent 本身，没有返回上述本地存在的 contrib 与 harness 命中，所以远端搜索结果不能作为"无下游"的证据，本文以本地克隆为准。

## 1. ARCH-001/002/003/005 删除候选

核查命令（均在仓库根执行）：

```bash
/usr/bin/grep -rnE 'goagent/(utils|parsers|store|harness/env)\b' --include='*.go' .
# 兄弟仓：goagent-harness、goagent-contrib、goagent-examples 同样检索
GH_TOKEN=$KART_GH_TOKEN gh search code --owner kart-io <symbol>   # 无 403，索引不完整
```

不在 `scripts/stable-packages.txt` 的包：`utils`、`parsers`、`store`、`harness/env`（该文件按包精确匹配，不含子包）。因此删除不触发稳定 API 兼容检查，但对下游仍是破坏性变更。

| 符号 | 行数（非测试） | 引用证据 | 稳定包 | 删除影响 | 建议 |
|---|---|---|---|---|---|
| `parsers` 全包（`output_parser.go` 671、`parser_react.go` 154、`errors.go` 16） | 841 | 仓内与三个兄弟仓零导入；只出现在文档与未跟踪的 `coverage/coverage.html` | 否 | 需同步改 `scripts/apicheck/main.go` 的 layers 与禁止规则、`IMPORT_LAYERING.md`、`ARCHITECTURE.md`、`dependency-graph.md`、`CODE_READING_GUIDE_CN.md` | 可删（需 owner 批准） |
| `utils/closer.go`（`CloseQuietly`、`CloseWithLog`、`CloseWithError`、`CloserFunc`、`MultiCloser`） | 160 | 仓内无导入；`CloseQuietly` 被 contrib `tools/practical` 11 处调用，其余符号无引用 | 否 | contrib 该模块锁 v0.75.0，不受影响，下次升级 goagent 才会编译失败 | `CloseQuietly` 须确认（先迁移 contrib）；其余可删 |
| `utils/parser.go`（`ResponseParser*`） | 263 | 无引用 | 否 | 无 | 可删 |
| `utils/prompt.go`（`PromptBuilder`、`CommonPrompts`） | 213 | 无引用 | 否 | 无 | 可删 |
| `utils/httpclient` | - | `llm/providers/deepseek.go`、`tools/http/api_tool.go` 与 contrib 多处使用 | 否 | - | 保留（任务范围外） |
| `store/langgraph_store.go`（`StoreValue`、`Option`、`WithClock`、`WithMaxEntries`、`LangGraphStore`、`StoreEvent`、`InMemoryLangGraphStore`、`StoreWithCache`） | 850 | 仓内、三个兄弟仓与 gh 搜索均无外部使用；`store` 的实际使用者（`memory/*`、`store/memory`、`store/decorator`、`testing/mocks`、harness 的 `planning_memory_test.go`）只用 `store.Value`、`Store`、`MetadataWriter`、`NamespaceKey` | 否 | 同时删 5 个测试文件（共 1567 行）；`store/README.md` 与 `CHANGELOG.md` 对应段需处理；`store.go`（68）与 `namespace.go`（17）必须保留 | 可删（需 owner 批准） |
| `harness/env` 的 `LocalExecutor`、`DockerExecutor`（`executor.go` 387） | 387 | 生产使用：contrib `acp/session.go:75`、harness `tools/coding/workspace.go:78`；测试与示例：harness、examples/orchestration/acp | 否 | 删除会让 contrib/acp 与 goagent-harness 下次升级编译失败；`make test-docker` 与 README、HARNESS_CORE_DESIGN 等文档同时失效 | 保留 |

### 对 R-07、R-08、R-09 修复的影响

三项修复都在提交 `aecb4f47`：

- R-07（`LangGraphStore.Search` 的 limit 校验与排序）：修复只存在于 `InMemoryLangGraphStore.Search`。删除 LangGraphStore 家族后修复代码与对应测试 `search_limit_test.go` 一并消失，不需要另补；`store/memory.Store.Search` 没有 limit 参数，不受影响。
- R-08（`LocalExecutor` 的 `workDir` 约束）：执行器保留，修复保留，且下游 harness 与 contrib 依赖该约束，反而说明不能删。
- R-09（`store/memory` 的 NaN metadata panic）：在 `store/memory/memory.go`，不在删除范围，不受影响。
- R-40（`StoreWithCache.Close`，`70d39978`）：随 StoreWithCache 删除而消失。

### 顺带发现的文档与代码不符

- `harness/env/env.go:1-3` 的包注释称工具只依赖接口。实际 `tools/spill` 依赖具体的 `*env.LocalFS`，harness 与 contrib 依赖具体执行器。`harness/env` 还导入 `internal/processgroup`。这是 Go 代码注释，本轮不改，列入 owner 事项。
- `IMPORT_LAYERING.md` 中"harness/env 无内部依赖"已在本轮更正。
- `docs/architecture/current-state.md:140` 记录的"ARCHITECTURE 依赖图与代码不符"现已修复，该行不在本轮允许改动范围，需 owner 处理。

## 2. ARCH-004：PlanWorkspace 与 taskspace ClassPlan

结论：职责不同，不是重复，不需要迁移。

| | `core/state` `PlanWorkspace` | `core/taskspace` `ClassPlan` |
|---|---|---|
| 形态 | 带依赖的类型化步骤 DAG | 自由文本条目（`plan/todos`、`plan/approved`），上限 64KB |
| 不变量 | 已完成、待评审步骤不可被重规划重置或移除；依赖步骤不能同时运行 | 仅 `plan/approved` 为 System 键，模型不可写 |
| 所有者 | `workflow.PlanExecutor`，经 `builder/plan_step.go` 适配 | 宿主的 `durable.Store` 命名空间，按任务划分 |
| 持久化 | 有持久日志时存 `planState` 快照，步骤执行为持久操作 | 条目即存储，`Space.Release` 释放 |

证据：`go list` 显示 `core/taskspace` 只依赖 `core/durable`，与 `core/state` 无导入关系；`PlanWorkspace` 的创建与使用只在 `workflow/plan.go` 与 `builder/plan_step.go`。`TASK_WORKSPACE.md` 已写明"`planning.Plan` 不进 Space，避免两份真相"。边界已写入 `ARCHITECTURE.md` 新增小节"计划状态与任务工作区的边界"。

## 3. ARCH-006：四套重试实现

| 实现 | 位置 | 触发条件 | 退避 | 特有语义 |
|---|---|---|---|---|
| `ExecuteWithRetry` | `llm/common/base.go:273` | `common.IsRetryable` | 指数，1s 起、30s 封顶，加最多一半的随机抖动，溢出饱和 | 前后检查 ctx，最后一次错误标记 `Retry:true`；时钟与抖动可注入；仅 `deepseek.go:169` 使用 |
| `RetryTransient` | `builder/loop_hooks.go:158` | `llm.ClassifyError` 判定可重试（429、5xx、连接） | `500ms<<n`，8s 封顶，无抖动 | 已输出内容后不重试；尊重 `Retry-After`（上限 1 分钟）；等待将越过 ctx 期限则放弃；与 `Loop.MaxRequestRecoveries` 共享次数上限；睡眠由循环执行 |
| `retryIdempotentOnError` | `utils/httpclient/client.go:299` | 仅网络错误，仅幂等方法 | resty 内建，1s 至 5s | 不重试 POST、PATCH 与 HTTP 状态码 |
| `chatBackoff` | `memory/memeval/run.go:186` | `common.IsRetryable` | `2^n` 秒（2/4/8），无抖动，变量可注入 | 评测工具，共 4 次尝试 |

结论：不合并。

- 语义不同：builder 钩子要与 Retry-After、已输出内容、期限、循环次数上限协同，这些在 `llm/common` 里没有对应概念。
- 分层不允许：`utils/httpclient` 在第 1 层，不能导入第 2 层的 `llm/common`。
- 合并后只会得到一个带大量开关的重试函数，违反"不为灵活性加抽象"。

可做的小事（均为可选）：`memeval` 改用 `common.ExecuteWithRetry`，少一份退避代码；确认 DeepSeek 路径上 `ExecuteWithRetry` 与 httpclient 的重试不会叠加（POST 不被 httpclient 重试，所以目前不叠加，但这依赖 resty 配置，建议补一个测试固定下来）。重试退避的测试覆盖见 TEST-001。

## 4. ARCH-007：依赖图

已按 `go list -f '{{.ImportPath}}: {{join .Imports " "}}' ./...`（103 个包，`taskset -c 2,3,6-27`）重绘，并与 apicheck 的 `layers` 表核对。

主要更正：

- 删除不存在的 `builder --> memory` 与 `core --> state`。`core/state` 的唯一入边来自 `core/middleware`、`builder`、`tools`、`workflow`、`multiagent`、`builder/contextpolicy`。
- 补上 `builder --> workflow`、`builder --> core/state`、`tools --> core/state`、`tools --> core/taskspace`、`workflow --> core/state`、`management` 经 adapters 到 builder、tools、workflow、llm 的边、`execution --> session/llm`、`a2a/remote --> tools`。
- `dependency-graph.md`：基线改为 `2e565b2c`，新增 `core/taskspace` 行，`tools` 增加该依赖，`harness` 补 `errors`，仓库版本表更新，去掉"以本文为准"的告警。
- `IMPORT_LAYERING.md`：`harness/env` 的内部依赖说法与 `execution` 的依赖列表。

STD-006（稳定包清单与规则）只记录为"待 owner 在 V1 方案第 9 节第 10 问决策"，本轮未动 `API_STABILITY.md`。

## 5. ARCH-008：`ConfigurableAgent.Shutdown` 为空

事实：

- `builder/configurable_agent.go:273-277` 的 `Shutdown` 只有 `defer recoverPanic` 与 `return nil`。`Initialize`（第 48 行，被 `builder.go:236` 调用）只检查 ctx 非空且未取消。
- Agent 不持有可关闭资源：llmClient、tools、retriever、store 都由宿主创建与关闭，与"宿主拥有资源"的原则一致。
- 两者都不属于任何接口。
- 调用方：`builder/builder_test.go:347,523`、`multiagent/fixtures_test.go:78`、`goagent-harness/examples/planning-agent/internal/eval/live.go:131`。文档提及：`USER_GUIDE(_CN).md:390`（"Release Resources on Shutdown"）、`BUILDER_API_REFERENCE(_CN).md:227`。
- `builder` 是稳定包，两者在导出面上。`V1_API_CONTRACTION_PLAN.md` 没有涉及。

建议：按 Clean Break 同时删除 `Initialize` 与 `Shutdown`，并入 V1 收缩方案，同步改两份用户指南与 harness 示例。空 `Shutdown` 还会让读者误以为 Agent 有需要释放的资源，是误导而不是无害。需 owner 批准，且是稳定包破坏性变更，要走 `ALLOW_BREAKING=1` 与 CHANGELOG。

## 6. ARCH-009：`management/worker.go`（1171 行）

职责分段：

| 行范围 | 职责 |
|---|---|
| 22-110 | `Worker`、槽位、`capacity`、`admit`（专用与共享槽位）、`BeginShutdown`、`Shutdown` |
| 111-185 | `report`、`owner`（占用 `workers/__system/<slot>` 的所有权记录）、`RecoverWorkerSlot`、`RecoverOutboxSlot` |
| 185-372 | `Run`（ticker 循环）、`recover`（单事务把 Running、Canceling 任务放回 Queued 并带 RecoveryNeeded，把 applying 命令放回 pending，每批 200）、`poll`（读 pending、blocked 命令，所有权栅栏） |
| 372-475 | `forget`、`requireOwnerTx`、`retrySession`、`commandState`、`blockStart` |
| 476-722 | `start`（约 247 行，Queued 到 Running，命令到 applied 或 conflict） |
| 723-1005 | 结果记录、`execute`（约 222 行）、`confirmOutcome` |
| 1006-1171 | `WaitPoints`、`finish`（约 130 行，所有终态与等待态转换） |

状态转换（`finish`，按 outcome）：

| outcome | 条件 | 任务状态 | 其他 |
|---|---|---|---|
| canceled | - | Canceled | 命令 applied |
| completed | - | Succeeded | - |
| waiting | 有等待点 | WaitingInput 或 WaitingApproval | 创建 Approval 记录；CancelRequested 时转 canceled |
| waiting | 无等待点 | Attention，ErrorKind `unlocated_wait` | - |
| attention | - | Attention | - |
| interrupted | 正在停机 | Queued + RecoveryNeeded | 命令回 pending |
| interrupted | CancelRequested | Canceled | - |
| interrupted | 其他 | Attention，ErrorKind `interrupted` | - |
| 错误 | 停机且 canceled 或空结果 | Queued + RecoveryNeeded | - |
| 错误 | CancelRequested 且 canceled | Canceled | - |
| 错误 | 其他 | Failed，ErrorKind `execution` | - |

另有：已终态任务提前返回；被拒绝的等待答复使命令变 conflict（ErrorKind `validation_rejected`）。

现有测试覆盖了所有权栅栏、恢复分页、停机、槽位上限、终态只投递一次、取消与等待的竞争，但没有对 `finish` 做"outcome x 标志"的表驱动测试。

本轮不拆。若拆，同包内按文件移动、不改行为（不能拆子包，因为 `Service` 字段未导出）：`worker.go`（类型、`New`、`Run`、`Shutdown`、`recover`、`poll`）、`worker_slots.go`、`worker_command.go`、`worker_start.go`、`worker_execute.go`、`worker_finish.go`。

拆分前应先补的测试：对 `finish` 做表驱动，维度为 outcome、stopping、CancelRequested、runErr，断言 TaskState、RecoveryNeeded、命令状态、ErrorKind、Attempt.Outcome；再加等待变体（无等待点、审批创建 Approval、被拒答复转 conflict）与已终态幂等。

## 7. ARCH-010：google/uuid 与 crypto/rand.Text

`google/uuid` 是 `go.mod` 的直接依赖（v1.6.0），非测试文件 20 余处调用 `uuid.NewString()`；`crypto/rand.Text()` 7 处。

| 用途 | 来源 | 是否落盘 | 是否对外可见 |
|---|---|---|---|
| UUID：记录与提交 ID（`memory/memory.go:270`、`tools.go:135`、`state_head.go`、`durable_state.go`、`scope.go`、`migrate.go`） | uuid | 是，写入持久记录 | 是，经工具返回 |
| UUID：运行、调用与会话键（`builder/*`、`core/observe/event.go`、`tools/dispatcher_execute.go`） | uuid | 部分作为持久操作键 | 出现在事件中 |
| UUID：`management/service.go:65`（Meta.ID）、`worker.go:44`（worker ID）、`httpapi/handler.go:51`（X-Request-ID） | uuid | 是 | 是 |
| UUID：`llm/providers/deepseek_dsml.go:102`（`call_dsml_`+uuid） | uuid | 随会话 | 是（工具调用 ID） |
| rand.Text：`a2a/remote/client.go:363`（`goagent-msg-`+） | rand.Text | 否 | 是（发给远端） |
| rand.Text：`core/durable/leasestore/store.go:266`（租约 Token） | rand.Text | 是 | 否 |
| rand.Text：`codec/yaml/yaml.go:117`、`revision/archive.go:77`、`management/storetest/*` | rand.Text | 否 | 否 |

格式：uuid 为 36 字符带连字符；`rand.Text` 为 26 字符 base32，128 位熵。

结论：不统一，保持现状。

- 已落盘的 UUID 格式是既有持久格式，统一会让旧数据与新数据 ID 形态不一致，没有收益。
- rand.Text 的用途是令牌、临时名与内部标记，需要不可猜测，不需要 UUID 的标准格式。
- 唯一值得注意的是租约 Token 与 `a2a` 消息 ID 两处用不同风格，但互不交互。
- 如 owner 希望去掉 `google/uuid` 依赖，可用 `crypto/rand.Text` 替换，但是对已落盘格式的破坏性变更，不建议。

## 8. P3 分类

五类：A 确实存在且低成本可修；B 需要行为契约变更；C 仅风格；D 仅优化建议；E 不值得处理。依据均来自本轮读取的代码与审计文本。

| 编号 | 类 | 依据 | 建议 |
|---|---|---|---|
| GO-QUALITY-002 | A | `core/observe/log.go:64` 与 `async.go:97` 用 `recover()` 直接吞掉；`memory/access.go:122-134` 恢复后只复位状态，三处都没有计数或日志 | 观察者 panic 是被设计隔离的，补一个计数或 `slog.Warn` 即可，不改契约 |
| GO-QUALITY-003 | A | `handler.go:198-202` 为取 `id` 先 Marshal 再 Unmarshal，成本只在管理接口 | 直接用响应类型的 ID 字段，约 5 行 |
| GO-QUALITY-004 | A | `caching.go:276-278` 序列化失败返回含 `UnixNano` 的键，写入后永远不会命中，缓存表会无谓增长 | 失败时返回"不缓存"的第二个返回值，调用方跳过写入；需检查 `generateKey` 调用方 |
| GO-QUALITY-005 | E | `workflow/durable.go:120` 的摘要与 `session.go:413` 的 `encode` 忽略错误，输入是内部可序列化类型，审计自己也结论"无实际风险" | 不处理 |
| GO-QUALITY-006 | C | `core/taskspace/store.go:223-229` 在固定两次的循环里 defer，作用域错位但结果正确 | 抽成小函数，顺手做即可 |
| CONC-001 | B | `pipeline_approval.go:89` 审批回调不响应 ctx 就滞留，要加强就得规定回调必须响应 ctx | 在回调契约里写明并加超时；属契约变更 |
| CONC-002 / CONC-104 | B | rename 已成功但目录 fsync 失败，调用方拿到普通错误，无法区分"已提交" | 需要新增哨兵错误或返回值，属契约变更；先在文档写明语义 |
| CONC-003 | A | `core/session/file.go` 撕裂尾行含换行时被当作中段损坏 | 先写复现测试，再修扫描；影响恢复路径，需谨慎 |
| CONC-004 / CONC-005 | E | `.lock` 文件与 `access.go:151` 是设计内行为，审计只要求记录 | 不处理，保留文档说明 |
| API-007 | C | 稳定包约 125 处 `interface{}`，与 `any` 混用 | 机械替换风险低，但会扩大稳定包 diff；并入 V1 收缩方案一起做，不单独改。`GetMetrics()` 返回 `map[string]interface{}` 属 API 形态，归 V1 方案 |
| STD-005 | C | 非稳定包约 600 处中文导出 godoc，含 `harness/env/env.go:1` | 项目规范要求英文 godoc，但量大且价值低；只改将被保留的包，待删除的包不改 |
| STD-007 | D | resty 仅 3 处使用，`golang.org/x/text` 仅测试使用 | `x/text` 是否只被测试使用本轮未核对；resty 与标准库并存是历史决策，不动 |
| TEST-003 | D | `testing/mocks/mock_llm.go` 忽略 ctx，无法模拟流中断与真实 ToolCalls | 测试质量改进，按需要加选项，不作为缺陷 |
| TEST-004 | D | 85 处 `time.Sleep`，多轮运行未复现不稳定 | 出现不稳定时再注入时钟 |
| TEST-005 | D | `llm/providers`、`tools/http` 里秒级真实 sleep 拖慢测试 | 可对重试退避注入时钟，与 TEST-001 一起做 |
| TEST-006 | A | `nightly.yml` 的 `--rerun-fails` 掩盖不稳定测试 | Phase 1 已处理，此处仅记录 |
| TEST-008 | D | 非稳定包无独立覆盖率门槛，observability 约 94 个测试断言偏弱 | 给 memory、store 加门槛即可，弱断言按包逐步补 |
| TEST-009 | E | `testing/replay` 只被自身测试引用，契约套件只有 3 个子用例 | 若 `testing/replay` 后续并入 V1 方案再处理；单独不值得投入 |

## 9. 需要 owner 批准的事项

1. `parsers` 包（841 行）：零引用。
   - 选项 A：删除，并同步改 `scripts/apicheck/main.go`、IMPORT_LAYERING 与架构文档。
   - 选项 B：保留。
   - 推荐 A。
2. `utils/closer|parser|prompt`（636 行）：
   - 选项 A：先把 contrib `tools/practical` 的 `CloseQuietly` 迁到本地实现，再删整组。
   - 选项 B：只删 `parser.go` 与 `prompt.go`，保留 `closer.go`。
   - 选项 C：全部保留。
   - 推荐 B，等 contrib 迁移完成后再删 `closer.go`。
3. `store/langgraph_store.go` 家族（850 行加 5 个测试文件）：
   - 选项 A：删除并清理 README 与 CHANGELOG 相关段落。
   - 选项 B：保留。
   - 推荐 A，仓内与兄弟仓均无使用者，R-07 与 R-40 的代码随之消失，R-09 不受影响。
4. `harness/env` 的 `LocalExecutor` 与 `DockerExecutor`：
   - 选项 A：保留（生产使用者为 contrib/acp 与 goagent-harness）。
   - 选项 B：删除，并让两个下游同步迁移。
   - 推荐 A，同时修正 `env.go:1-3` 的包注释（需要一次 Go 注释改动，本轮未做）。
5. 重试实现（ARCH-006）：
   - 选项 A：保持四套，`memeval` 可选改用 `common.ExecuteWithRetry`。
   - 选项 B：合并成一个。
   - 推荐 A。
6. `ConfigurableAgent.Initialize` 与 `Shutdown`（ARCH-008，稳定包破坏性变更）：
   - 选项 A：并入 V1 方案一起删除。
   - 选项 B：保留并在文档写明空操作。
   - 推荐 A。
7. `management/worker.go` 拆分（ARCH-009）：
   - 选项 A：先补 `finish` 表驱动测试，下一轮再按文件拆分。
   - 选项 B：不拆。
   - 推荐 A。
8. uuid 与 rand.Text（ARCH-010）：
   - 选项 A：保持现状。
   - 选项 B：统一到 rand.Text。
   - 推荐 A。
9. 更新 `docs/architecture/current-state.md:140` 中已不成立的"依赖图与代码不符"记录（不在本轮可改文件内）：推荐在本分支一并改。
10. STD-006：沿用"待 owner 在 V1 方案第 9 节第 10 问决策"，本轮不动。
