# GoAgent 代码质量与工程治理专项改进报告

- 基线：`master` = `origin/master` = `2e565b2c`（v0.76.0）
- 工作分支：本地 `chore/quality-remediation`，全部改动未提交、未推送，未创建 PR、tag 或 Release，未改动仓库设置
- 轮次：第一轮只做不需审批的修复并写方案；第二轮按 owner 2026-12-17 的决定实施 CONC-102、V1 API 收缩（B0～B5）与 Phase 4 清理，GitHub 仓库设置暂缓
- 后续更新：正文记录 2026-12-17 当时的状态；2026-12-30 核对后的变化见第 9 节
- 依据：`docs/audit/CODE_QUALITY_AUDIT.md`（复审修订版）；每一项都先对照代码核实，再决定是否修改

## 1. 执行摘要

- 发布安全（STD-003）：`auto-tag` 改为由 CI 的 `workflow_run` 触发。只有 CI 成功、事件为 push、分支为 master、来自本仓库时才发版；tag 绑定 CI 实际测过的 `head_sha`。`release.yml` 的测试加上 `-race`，并限定只在 tag 上运行。
- 工具链：`make check` 原先永远通过，现已修复；`make fmt` 与 CI 改用同一标准（gofmt）；lint 豁免范围收窄；gosec、gotestsum 和 lint 安装脚本都固定了版本；nightly 新增 Docker 测试，并单独报告靠重试才通过的测试。
- 正确性：修复 9 项（GO-QUALITY-001、GO-QUALITY-004、CONC-101、CONC-103、CONC-105、TEST-001、TEST-010、TEST-011，以及 Phase 0/1 中顺带处理的 SA1012）。每项都先写出修复前失败的测试，修复后再用变异验证确认测试真能拦住问题。
- API 收缩（第二轮）：按 `docs/design/V1_API_CONTRACTION_PLAN.md` 第 9 节各问的推荐项实施 B0～B5，稳定包由 26 个减为 24 个；破坏性变更全部写入 CHANGELOG `[Unreleased]`，被删名字登记到 `scripts/apicheck/retired_api.go`。`ALLOW_BREAKING=1 check_api_compat.sh` 退出 0，apidiff 只报方案内的删除与签名变化。
- 存量清理（第二轮）：按 `docs/design/PHASE4_CLEANUP_ASSESSMENT.md` 的推荐项删除 `parsers`、`utils/parser.go`、`utils/prompt.go`、LangGraphStore 家族；`utils/closer.go` 与 `harness/env` 执行器在兄弟仓有生产使用者，保留。
- 遗留收口（第三轮）：provider 不再经嵌入导出 `llm/internal/common` 的成员；复审提出的 4 个 nit 已修；下游 go.work 编译对比与全量 `make coverage` 门槛已在本地跑过。详见 5.3 节与第 7 节。
- 未完成：下游（goagent-contrib、goagent-harness、goagent-examples）锁步升级需要推送，本轮不做，改动点见第 7 节；3 项 GitHub 仓库设置按 owner 决定暂缓。

## 2. 问题处理清单

| 问题 ID | 原等级 | 当前状态 | 修改文件 | 测试结果 | 备注 |
|---|---|---|---|---|---|
| STD-003 | P2（高） | Fixed | `.github/workflows/auto-tag.yml`、`release.yml`、`.github/RELEASE.md`、`.github/workflows/README.md` | YAML 解析通过；changelog 分类脚本本地验证通过 | 未在真实 GitHub Actions 上运行；actionlint 未安装，未运行 |
| STD-001 | P2 | Fixed | `Makefile` | `make check` 退出 0 | `fmt` 改为 `gofmt -w .`，新增 `fmt-check` |
| STD-002 | P2 | Fixed | `Makefile` | 同上 | 删除 `lint-basic`；`check` 改为 fmt-check + vet + lint |
| STD-004 | P3 | Fixed | `.golangci.yml`，3 个测试文件 | lint 0 issues；相关包 `-race` 通过 | 3 处 SA1012 改为传值为 nil 的 ctx 变量 |
| STD-008 | P3 | Fixed | `pr.yml`、`nightly.yml`、`release.yml`、`Makefile` | YAML 解析通过 | gosec 固定 v2.30.0（仍带 `-no-fail`）；删除空跑的覆盖率上传；Publish 步骤改为请求 proxy.golang.org |
| TEST-006 | P3 | Fixed | `nightly.yml` | YAML 解析通过 | 保留重试，但重试才通过的测试会输出 `::warning::` 和报告 |
| TEST-007 | P2 | Fixed | `Makefile`、`nightly.yml` | `make test-docker` 通过（22s） | 删除空的 `test-integration`，新增 `test-docker` |
| GO-QUALITY-001 | P2 | Fixed | `llm/providers/tool_schema.go`（新增），`anthropic.go`、`openai.go`、`openai_stream.go`、`gemini.go` | `tool_schema_test.go` 通过 | 工具 schema 解析失败不再静默吞掉 |
| GO-QUALITY-004 | P3 | Fixed | `tools/middleware/caching.go` | `caching_unkeyable_test.go` 修复前 2 个用例失败，修复后通过 | 无法生成键时不再按时间戳键写缓存，直接跳过缓存 |
| CONC-101 | P2 | Fixed | `core/durable/leasestore/store.go` | `store_close_slow_test.go` 通过；变异验证有效 | 修复前 8 个租约关闭耗时 821ms，上限 220ms |
| CONC-103 | P2 | Fixed | `tools/pipeline.go`、`tools/pipeline_grants.go` | `pipeline_grants_race_test.go` `-race -count=3` 通过；变异验证有效 | 用单一撤销代际计数替代按会话分键的 map，避免无界增长 |
| CONC-105 | P2 | Fixed | `core/taskspace/store.go`（注释）、`taskspace_test.go` | `taskspace_cancel_test.go` 通过 | |
| TEST-001 | P2 | Fixed | `llm/common/base.go`（第二轮随包移至 `llm/internal/common`） | `retry_backoff_test.go` 通过；“退避不翻倍”变异被拦下 | executeWithRetry 注入 retryClock |
| TEST-010 | P3 | Fixed | 无实现改动 | `recorder_write_failure_test.go` 通过 | 只补测试 |
| TEST-011 | P3 | Fixed | `workflow/branch.go`（1 行注释） | `branch_panic_test.go` 通过 | 调用方都已 recover，此处 recover 用于防护未来新增的调用方，注释写明了这一点 |
| ARCH-007 | P2 | Fixed | `docs/architecture/ARCHITECTURE.md`、`dependency-graph.md`、`IMPORT_LAYERING.md` | 文档改动 | 依赖图按 `go list` 实际结果重绘 |
| CONC-102 | P2 | Fixed | `tools/pipeline_grants.go`、`pipeline_ttl_test.go`、EXECUTION_GOVERNANCE{,_CN}.md、TOOL_API.md | `TestPipelinePruneGrantsUsesExecutionClock` 通过，`-race -count=3` 通过，变异验证有效 | 第二轮：`PruneGrants(ctx)` 改用执行域时钟；兄弟仓无调用方 |
| API-001～006、API-010、API-011 | P2 | Fixed | 见第 6 节 | 全仓 `-race` 通过；panic hook 变异 4 项均被拦下 | 第二轮按方案 B0～B5 实施，与方案的偏差见第 6 节 |
| STD-006 | P2 | Fixed | `docs/API_STABILITY{,_CN}.md`、`.github/RELEASE.md`、`constants/README{,_CN}.md` | 文档改动 | 统一为 Clean Break，不再有 Deprecated 缓冲期 |
| ARCH-001/002/003/005 | P2 | Fixed | 删除 `parsers/`、`utils/parser.go`、`utils/prompt.go`、`store/langgraph_store.go` 及测试；`harness/env/env.go` 注释 | 全仓 `-race` 通过 | 第二轮按评估推荐项删除；`utils/closer.go`、`harness/env` 执行器有兄弟仓生产使用者，保留 |
| ARCH-008 / API-008 | P3 | Fixed | `builder/configurable_agent.go`、`builder.go` | builder `-race` 通过 | 并入 V1 B1：删除空实现的 `Initialize`/`Shutdown` |
| ARCH-004 | P3 | Fixed | `docs/architecture/ARCHITECTURE.md` | 文档改动 | 两者职责不同，补写了边界说明，不合并 |
| ARCH-006 | P3 | Deferred | — | — | 四套重试的语义不同，建议不合并 |
| ARCH-009 | P3 | Partially Fixed | `management/worker_finish_test.go`（新增） | 19 个状态迁移用例 + 所有者栅栏用例通过；4 处变异均被拦下 | 第二轮补齐 `finish` 测试；拆分本身未做 |
| ARCH-010 | P3 | Deferred | — | — | 保持现状 |
| CONC-001 | P3 | Deferred | — | — | 涉及契约变更 |
| CONC-002 / CONC-104 | P3 | Fixed | `core/durable/{errors,file_store}.go`、`core/internal/txnlog/txnlog.go`、`core/session/file.go` | `core/durable`、`core/session` 的 `commit_incomplete_test.go`，`-race` 通过 | 2026-12-30 补做：新增 `durable.ErrCommitIncomplete` |
| CONC-003 | P3 | Deferred | — | — | 正常崩溃只会留下无换行的残行，现有逻辑已能处理；对带换行的损坏静默截断可能丢失已确认的数据 |
| GO-QUALITY-002 | P3 | Deferred | — | — | observer 的 panic 隔离是设计行为，要加日志得先确定输出目标 |
| GO-QUALITY-003 | P3 | Deferred | — | — | 涉及 10 种响应类型，管理接口调用频率低 |
| GO-QUALITY-005 | P3 | Not Reproduced | — | — | 审计时已核实无实际风险 |
| GO-QUALITY-006 | P3 | Deferred | — | — | 仅风格问题 |
| API-007 | P3 | Deferred | — | — | 风格问题；稳定包中不存在 `GetMetrics() map[string]interface{}` |
| API-009 | P3 | Deferred | — | — | godoc 已写明行为 |
| STD-005 | P3 | Deferred | — | — | 风格问题（非稳定包中的中文 godoc） |
| STD-007 | P3 | Deferred | — | — | 依赖替换属于优化建议 |
| TEST-002 | P3 | Deferred | — | — | 改造白盒测试工作量大，需单独排期 |
| TEST-003/004/005/008 | P3 | Deferred | — | — | 优化建议 |
| TEST-009 | P3 | Deferred | — | — | 不处理 |
| CONC-004 / CONC-005 | P3 | Not Reproduced | — | — | 属于设计内行为 |

## 3. 重要修复详情

### STD-003 发布门禁

原先 `auto-tag` 在每次 push 到 master 时都直接发版，不看 CI 结果。现在的规则：

1. 由 CI 的 `workflow_run` 触发，并且同时满足 `conclusion == success`、`event == push`、分支为 master、来源为本仓库。
2. tag 打在 CI 实际测过的 `head_sha` 上。如果 `head_sha` 已不是 master 的最新提交（中间又有新提交），本次跳过；如果该提交已被现有 tag 包含，也跳过，保证重复触发不会重复发版。
3. changelog 子提交只允许改动 `CHANGELOG.md`。推送被拒时，退回到直接给 CI 测过的提交打 tag。
4. 保留 `workflow_dispatch` 作为人工补发入口，并带校验。
5. 并发组为 `auto-tag`，`cancel-in-progress: false`。
6. 顺带修复一个已有 bug：changelog 分类的 `grep ... || echo` 只把 `echo` 的输出重定向进了文件，导致 `grep` 匹配到的提交没写入 changelog。

### CONC-101 租约存储关闭超时

`Close` 原先给每个租约单独一份 `OpTimeout`，租约越多，关闭越慢。现在所有租约共享一份 `OpTimeout` 预算，预算用尽后不再逐个释放，返回的错误会写明有几个租约未释放，并调用 `bgCancel`。测试断言：只有第 1 个租约被尝试释放，错误信息包含“释放预算用尽，7 个租约未释放”。

### CONC-103 授权撤销竞态

撤销与内存登记并发执行时，已撤销的授权可能被写回内存。修复方法：在 `grantsMu` 保护下维护一个 `revokeGen` 代际计数，`addMemoryGrants` 登记前检查代际是否变化，变了就放弃登记。代价：并发撤销会让与之无关的会话丢掉这一次内存登记，但持久层仍以存储为准，不影响正确性。

### GO-QUALITY-004 缓存键退化

参数无法序列化时，默认键函数原先返回带 `UnixNano` 的键，每次调用都写入一条永远不会命中的缓存，属于无界写入。现在返回空键，`Wrap` 遇到空键就绕过缓存。自定义 `KeyFunc` 返回空字符串时也绕过缓存，godoc 已写明这一约定。

## 4. CI 与发布安全

- 已改：`auto-tag.yml`、`release.yml`、`pr.yml`（最小权限，upload-sarif 升到 v4）、`nightly.yml`。
- 第二轮：`ci.yml` 加顶层 `permissions: contents: read`；`nightly.yml` 加顶层 `contents: read`、`issues: write`（失败开 issue、成功关 issue）。不再依赖仓库默认 workflow 权限。
- `release.yml` 中 run 脚本里的 `${{ github.ref_name }}` 等表达式改为环境变量，避免注入脚本。
- 未验证：没有在真实 GitHub Actions 上运行；actionlint 未安装，未运行。没有为了测试门禁而向 master 推送故意失败的提交。
- 需要 owner 在 GitHub 上手动配置：
  1. master 分支保护：必过检查设为 Test、Lint、Build；禁止 force push。如果要保留 changelog 子提交，需要把 Actions 机器人加入绕过名单。
  2. 仓库默认 workflow 权限改为 read。
  3. 清理过期的 “Fix release notes” workflow 注册。
- 已知限制（独立复审提出，未改）：
  1. changelog 推送被拒时只输出 warning。
  2. tag 推送失败后用 dispatch 补发时，不会带上 changelog 子提交。

## 5. 测试结果

### 5.1 第一轮（第二轮改动之前）

全部在本机执行，测试用 `taskset -c 2,3,6-27` 绑核：

| 检查 | 结果 |
|---|---|
| `gofmt -l .` | 0，无输出 |
| `go vet ./...` | 0 |
| `golangci-lint run ./...` | 0 issues |
| `bash scripts/verify_imports.sh` | 0 findings |
| `go test ./scripts/apicheck/` | 通过 |
| `go test -race -count=1 ./...` | 退出 0；83 个有测试的包全部 ok，无 FAIL、无 DATA RACE |
| `bash scripts/check_api_compat.sh`（基线 v0.76.0，未设 `ALLOW_BREAKING`） | 退出 0，“稳定包相对 v0.76.0 无不兼容 API 变更” |
| `go mod verify` / `go mod tidy -diff` | 0 / 0 |
| `git diff --check` | 0 |
| 改动包 `-race -count=3`（leasestore、tools、tools/middleware 等 7 个包） | 通过 |
| `make test-docker` | 通过（22s） |
| 变异验证（预算分支、revokeGen 检查、退避翻倍、schema 吞错、缓存空键） | 所有变异都被测试拦下，源文件已按备份还原并用 cmp 确认一致 |

未执行：actionlint、真实 GitHub Actions 运行。

### 5.2 第二轮（全部改动之后，复审修正前的整树）

| 检查 | 结果 |
|---|---|
| `gofmt -l .` | 0，无输出 |
| `go vet ./...` | 0 |
| `golangci-lint run ./...` | 0 issues |
| `bash scripts/verify_imports.sh` | 0 findings |
| `go test ./scripts/...` | 通过 |
| `go test -race -count=1 ./...` | 退出 0；80 个有测试的包全部 ok（删除了 `parsers` 等包），无 FAIL、无 DATA RACE |
| `ALLOW_BREAKING=1 bash scripts/check_api_compat.sh`（基线 v0.76.0） | 退出 0；apidiff 只报第 6 节所列的删除与签名变化 |
| `go mod verify` / `go mod tidy -diff` | 0 / 0；`go.mod`、`go.sum` 未改 |
| `git diff --check` | 0 |
| workflows YAML 解析 | 全部通过 |
| 变异验证 | CONC-102 时钟、`finish` 状态迁移 4 处、panic hook 4 处（禁用、重复调用、改全局变量、丢 cause）均被拦下 |

复审修正（README 稳定包数量、`workflow/durable_runnable.go` godoc、PRIORITY_CAPABILITIES 两份、migrate 中文 README）只改注释与文档，修正后对 `workflow` 复跑 gofmt 与 vet 为 0。

未执行：actionlint、真实 GitHub Actions 运行、全量 `make coverage`（只对 `llm/internal/common`、`core/durable/migrate` 跑了覆盖率门槛，均达标）、下游 go.work 编译对比。后两项已在第三轮补跑，见 5.3。

### 5.3 第三轮（遗留项处理之后的整树）

| 检查 | 结果 |
|---|---|
| `gofmt -l .` | 0，无输出（`store_close_slow_test.go` 字段对齐已按 gofmt 调整） |
| `go vet ./...` | 0 |
| `golangci-lint run ./...` | 0 issues |
| `bash scripts/verify_imports.sh` | 0 findings |
| `go test ./scripts/...` | 通过 |
| `taskset -c 2,3,6-27 go test -race -count=1 ./...` | 退出 0；80 个有测试的包全部 ok，无 FAIL、无 DATA RACE |
| 全量覆盖率：`go test -race -covermode=atomic -coverprofile=… ./...` + `scripts/check_coverage.sh` | 退出 0；整体 87.6%（门槛 84%），各包门槛全部通过。profile 写在临时目录，未改动仓库内 `coverage/` |
| `ALLOW_BREAKING=1 bash scripts/check_api_compat.sh` | 退出 0；新增的删除只有 provider 上原由嵌入提升的 `BaseProvider`、`Config`、`ProviderCapabilities` 等成员 |
| `go mod verify` | all modules verified |
| `git diff --check` | 0 |
| 变异验证 | 在 `providerCore` 里重新嵌入 `*common.ProviderCapabilities`，`TestProviderExportedMethodsExcludeInternalHelpers` 失败；恢复后通过 |
| 下游 go.work 编译对比（HEAD 与工作区各跑一次 `go vet`，共 63 个模块） | 见第 7 节；兄弟仓工作区无改动，contrib 的未跟踪文件 `durable/pgstore/memory_test.go` 为原有 |

说明：仓库内原有的 `coverage/coverage.out` 是第二轮之前生成的旧文件，直接 `make coverage-check` 会因 `llm/internal/common` 无数据而失败，所以改为重新生成 profile 后再检查。

未执行：actionlint（未安装，按约束不自行安装）、真实 GitHub Actions 运行。

## 6. API 收缩（第二轮已实施）

依据 `docs/design/V1_API_CONTRACTION_PLAN.md`，owner 对第 9 节 10 个问题均选推荐项（问题 6 选 3，问题 9 的下游升级需推送，本轮不做）。

| 批次 | 内容 | 与方案的偏差 |
|---|---|---|
| B0 | API_STABILITY{,_CN} 改为 Clean Break，新增第三方类型暴露表；`ReturnArgErrors` godoc 写明单一来源；`LongTermMemory` 标注实验性；`VectorStore` 写明实现方 | 第三方类型只做文档登记，未扩展 `exposurecheck`（问题 4 选 1） |
| B1 | 删 `core/middleware` 7 个中间件与 `ErrCircuitOpen`；删 builder presets、quick builders、`Initialize`/`Shutdown` | `SessionNarrative` 被 `UnifiedState` 内部及持久化格式使用，改为未导出类型，JSON 格式不变，同时删除 `UnifiedState.Narrative()` |
| B2 | `Runnable` 只留 `Invoke`/`Stream`；删 `BaseRunnable`、`RunnablePipe`、`RunnableSequence`、`RunnableConfig`；全局 panic 注册表改为 `core.WithPanicHook(ctx, ...)` | `CallSafely`/`ReportPanic` 保留原签名（无生产调用方）；`testing/panictest` 的 `Recorder`/`Event` 依赖全局收集器，一并删除；hook 自身 panic 不恢复，已写进 godoc |
| B3 | `llm/common` 移到 `llm/internal/common`；删 `NewDeepSeekStreaming`、`NewGeminiStreaming`、`NewOllamaClientSimple` | 方案写的 `internal/llmcommon` 违反分层，改放 `llm/internal/common` |
| B4 | 稳定清单移出 `llm/common`、`core/durable/migrate`（26→24） | coverage gate 未删：`llm/internal/common` 与 migrate 仍保留原门槛 |
| B5 | `constants` 删除 19 个本仓与兄弟仓均零引用的常量 | 无 |

provider 嵌入已收口（第三轮）：`OpenAIProvider`、`DeepSeekProvider`、`AnthropicProvider`、`GeminiProvider` 不再匿名嵌入 `common.BaseProvider` 与 `common.ProviderCapabilities`，改为私有具名字段 `providerCore`（`llm/providers/provider_core.go`），只转发 `ModelName`、`ProviderName`、`CacheIdentity`、`HasCapability`、`Capabilities`。MiniMax、Kimi、SiliconFlow、Ollama 返回 `*OpenAIProvider`，随之收口。`Config`、`GetModel`、`ResolveTemperature` 等内部辅助不再导出；Gemini 新增 `EmbeddingModel()` 替代原先读 `p.Config.EmbeddingModel` 的写法。`scripts/api-exposure.txt` 中两条 `identity` 登记已删除，`TestProviderExportedMethodsExcludeInternalHelpers` 防回退。CHANGELOG、开发指南、LLM_API、llm README 双语、CACHING_GUIDE 双语已同步。

## 7. 遗留问题

需要 owner 决定：

1. 3 项 GitHub 仓库设置（见第 4 节），owner 当时决定暂缓，现状见第 9 节。`auto-tag` 的 `workflow_run` 门禁要等本分支合入 master 后才生效。
2. 提交、推送与发版时机。

下游锁步升级（需推送，本轮未做；后续已完成，见第 9 节）。第三轮用临时 go.work 把兄弟仓 63 个模块分别接到 HEAD 与工作区跑 `go vet`，由通过变为失败的模块共 9 个，报错符号与下面清单一致，没有清单外的破坏：

- goagent-contrib：`retrieval/retriever.go` 去掉 `*core.BaseRunnable` 嵌入与 `Batch`/`Pipe`/`WithConfig`，`retrieval/runnable_contract_test.go` 相应断言删除；`tools/database` 与 `tools/practical` 下 9 个工具删除 `Batch`/`Pipe`/`WithConfig` 桩及其测试。
  - 编译对比：`retrieval` 及依赖它的 `retrieval/cohere`、`retrieval/qdrant`、`retrieval/vertexai`、`document`、`document/pdf` 报 `core.BaseRunnable`/`NewBaseRunnable`/`NewRunnablePipe`/`RunnableConfig` 未定义；`tools/database`、`tools/practical` 报 `RunnableConfig` 未定义。
- goagent-harness：删除 `a.Shutdown(...)`／`agent.Shutdown(...)`。编译对比报出 3 处：`preset/planning.go`、`examples/planning-agent/internal/eval/live.go`、`examples/planning-agent/internal/eval/live_planning.go`（第二轮扫描只记了 `live.go` 一处）。
- goagent-examples：`products/knowledge-assistant/internal/embed/gemini.go:34`、`orchestration/customer-service/memstore.go:153` 的 `p.Config.EmbeddingModel` 改为 `p.EmbeddingModel()`（provider 收口引入）。这 4 个 examples 模块在 HEAD 上已因自身依赖过旧编译失败（如缺 `workflow/refund`、`plugin.PreStep`、`durable.AwaitInput`），编译对比看不到这两处，是按源码检索确认的。
- oncall-agent：未发现受影响符号。
- `docs/guides/PRIORITY_CAPABILITIES*.md` 描述的检索器方法已改为 `Invoke`/`Stream`，contrib 升级后与实现一致。

其他遗留（第一轮记录，未变）：

第三轮已处理：

- 删除 `testing/mocks/mock_llm.go` 未使用的字段 `streamDelay`。
- 新增 `llm/internal/common/sleep_context_test.go`，覆盖 `sleepContext` 到时返回、零时长、ctx 已取消三种情况。
- 新增 `TestToolSchemaParsing_RejectsBeforeNetwork`：四家 provider 遇到非法工具 schema 时返回 `KindInvalidInput`，且测试服务端收到的请求数为 0。
- `store_close_slow_test.go` 的时间上界从 `20ms+2×opTimeout` 放宽到 `20ms+4×opTimeout`，仍远低于逐个释放 8 个租约所需的 `20ms+8×opTimeout`。

保留不改：

- 测试代码中约 370 处 errcheck 豁免：逐处改写收益低，留待专项。
- `tools/argument_error_test.go:703` 的 SA1012：测试就是要传 nil ctx，已在豁免中登记。
- gosec G104（`llm/providers/openai_stream.go:236`）是 `strings.Builder.WriteString` 的返回值，属误报。
- Gemini 对 `{}` schema 报错而另两家透传：第二轮复审判定为有意差异，本轮未改。
- 带 Subject 过滤的撤销也会递增代际：`tools/pipeline.go:241` 注明代际不按会话分键，以免随会话数增长，代价是并发撤销会丢弃无关会话的内存登记，属已记录的取舍。
- panic hook 自身 panic 在 `Stream` goroutine 中会终止进程：契约规定 hook 不得 panic，框架不恢复，godoc 已写明。

## 8. 最终 Git 状态

分支 `chore/quality-remediation`，HEAD 仍为 `2e565b2c`。`git diff --shortstat HEAD`：219 files changed, 1474 insertions(+), 13131 deletions(-)（`llm/common` 移到 `llm/internal/common` 在 diff 中表现为删除加未跟踪新增）。

未跟踪：

```text
core/durable/leasestore/store_close_slow_test.go
core/session/recorder_write_failure_test.go
core/taskspace/taskspace_cancel_test.go
docs/audit/
docs/design/PHASE4_CLEANUP_ASSESSMENT.md
docs/design/V1_API_CONTRACTION_PLAN.md
docs/reviews/
llm/internal/
llm/providers/provider_core.go
llm/providers/provider_core_test.go
llm/providers/tool_schema.go
llm/providers/tool_schema_test.go
management/worker_finish_test.go
tools/middleware/caching_unkeyable_test.go
tools/pipeline_grants_race_test.go
workflow/branch_panic_test.go
```

- 未执行 `git commit`、`git push`；未创建 PR、tag 或 Release；未改动仓库设置；`go.mod`、`go.sum` 无改动。
- `docs/reviews/` 在开工前就已存在，本轮未读取、未改动。

## 9. 后续更新（2026-12-30 核对）

| 事项 | 现状 |
|---|---|
| CONC-002 / CONC-104 | 已修复：`FileStore` 的写入已生效但后续步骤失败时，错误匹配 `durable.ErrCommitIncomplete` |
| master 分支保护 | 已启用，必过 Lint、Test、Build、Validate PR、Security Scan，对管理员不强制。是否禁止 force push 因权限不足未能查询 |
| 仓库默认 workflow 权限 | 因权限不足未能查询；各 workflow 已自行声明最小权限 |
| “Fix release notes” workflow | 文件已不在 master，注册仍为 active，需 owner 在 GitHub 上停用 |
| 下游锁步升级 | 已完成：goagent-harness 使用 v0.89.1，goagent-contrib 与 goagent-examples 使用 v0.89.0 |

第 2 节其余标为 Deferred 的 P3 项维持暂缓，ARCH-009 的 `management/worker.go` 拆分仍未做。
