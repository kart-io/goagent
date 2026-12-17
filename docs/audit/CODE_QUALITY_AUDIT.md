# GoAgent 全项目代码质量与工程规范审计报告

- 审计日期：2026-12-17
- 基准：`master` = `origin/master` = `2e565b2c`（v0.76.0）
- 环境：go1.27.5（GOTOOLCHAIN=auto），golangci-lint 2.15.0
- 方式：只读审计。未修改代码，未执行 `make fmt`、`lint-fix`、`mod-tidy`，未改 `go.mod`/`go.sum`，未提交。复现与变异测试均在临时副本或临时模块中进行。

## 1. 审计摘要

### 1.1 范围与角色

共 7 路独立审计：Go 工程、架构、并发与可靠性（两轮）、测试、规范与工程治理、API 与扩展性。主审负责交叉复核和关键证据抽查。报告完成后，由两个不沿用本报告结论的复审 agent 对照代码逐条复核，据此修正了等级、计数与措辞（见 5.7）。

### 1.2 检查执行情况

| 检查 | 结果 |
|---|---|
| `go vet ./...` | exit 0 |
| `bash scripts/verify_imports.sh` | 0 findings |
| `go test ./scripts/apicheck/` | ok |
| `golangci-lint run ./...` | 0 issues |
| `gofmt -l` | 空 |
| `go mod verify` / `go mod tidy -diff` | 通过 / 无差异 |
| `govulncheck ./...` | No vulnerabilities found |
| `go test -race -count=1 ./...`（`taskset` 排除故障核） | exit 0，82 个包 ok，无 DATA RACE，用时 208s |
| 覆盖率门禁（coveragecheck） | 整体 87.8%（门槛 84%），26 个稳定包全部达标 |
| API 兼容（以 v0.75.1 为基线，`ALLOW_BREAKING=1`） | 报出 `contextpolicy.CompactionConfig.Annotate` 增加 ctx 参数，CHANGELOG 已记录 |
| `GOOS=windows`、`GOOS=darwin GOARCH=arm64` 编译 | exit 0 |
| 独立 `staticcheck` 二进制 | 未验证：本机二进制由 go1.25 构建，与 go1.27 export data 不兼容；golangci-lint 内置的 staticcheck 已运行 |
| 分支保护、CI 历史 | 用 `gh api` 只读查询 |

说明：`check_api_compat.sh` 默认基线是最新 tag v0.76.0，与 HEAD 相同，对比没有意义，因此改用 v0.75.1 补跑。

### 1.3 总体评价

核心执行内核（durable、session、budget、tools Dispatcher/Pipeline、workflow）质量高：锁序一致、写者唯一、令牌隔离、崩溃恢复都有实证，变异测试也能捕获关键回归。全仓未发现 P0 与 P1。

主要风险集中在三处，均不是运行时正确性缺陷：

- 发布流程：发版不依赖 CI 结果，且已实际发生过一次。
- 稳定 API 面：历史接口和第三方 SDK 类型会在 v1 时被冻结。
- 未使用代码：若干包和文件在仓内没有生产调用方。

旧审查报告（基线 f43f7f83）的 10 个 P2 中，9 个已修复；R-06（会话命令失败后进入 attention 状态，等待人工处理）属于设计内行为。

### 1.4 是否适合继续生产级演进

适合。前提是先补上发布门禁，并在 v1.0 前收缩稳定 API 面。

## 2. 12 维度评分

| 维度 | 分 | 依据 |
|---|---|---|
| Go 规范 | 8 | vet、lint、gofmt 全绿，时钟与 codec 守护有效；非稳定包大量中文 godoc（STD-005），测试代码豁免了 staticcheck |
| 可读性 | 8 | 主路径清晰；`management/worker.go` 有 1171 行 |
| 模块职责 | 7.5 | 内核分工清楚；utils、parsers、LangGraphStore、harness/env Executor、core/middleware 部分中间件无调用方；计划数据有两份 |
| 依赖边界 | 9 | 8 层单向导入 0 违规，无环 |
| 错误处理 | 8 | 统一 `errors.Kind`；provider 工具 schema 解析失败处理不一致（GO-QUALITY-001），observer 与后台访问记录的 panic 被静默吞掉 |
| 并发安全 | 8.5 | 4 个并发复现全部符合契约，锁序一致；只有 P3 级窄窗口 |
| 资源生命周期 | 8.5 | 流式 goroutine、Body、channel 都有退出路径；leasestore `Close` 在 ctx 到期后仍会等待释放租约 |
| API 设计 | 6.5 | Store、Client、Node、Observer 设计克制；`core.Runnable`、`core/middleware`、builder 预设、第三方 SDK 类型都在稳定面上 |
| 测试质量 | 7.5 | 有真实子进程崩溃测试和契约套件，变异多数能被捕获；白盒测试占多数，部分测试名不副实，integration 目标是空壳 |
| 工程治理 | 6 | CI 检查项齐全；发版不等 CI 且已实际发生，`lint-basic` 失效，`fmt` 与 CI 不一致，release 测试在 tag 之后才跑且不带 race |
| 文档一致性 | 7.5 | 中英文同步良好；ARCHITECTURE.md 依赖图有误，API_STABILITY 与 Clean Break 冲突 |
| 可维护性 | 7.5 | 分层与守护脚本强；死代码和四套重试实现增加认知负担 |

## 3. 规范执行情况

| 项 | 状态 | 说明 |
|---|---|---|
| 格式 | 部分符合 | CI 只查 gofmt；`make fmt` 用未固定版本的 gofumpt 和 gci，会改写已通过 gofmt 的文件（本机 gofumpt v0.10.0 列出 14 个，含 db37c531 调整过的文件） |
| 命名 | 已符合 | 稳定包 stutter 命中 0 |
| 注释 | 部分符合 | 稳定包 godoc 基本为英文（3–4 处中文，如 `core/failure.go:76`、`core/observe/log.go:61,118`、`core/logging/logging.go:63`）；非稳定包约 600 处中文导出 godoc（两次统计为 589 与 641，口径略有差异），`harness/env` 包注释为中文 |
| 错误 | 部分符合 | `.golangci.yml` 未启用 errorlint，临时启用后非测试代码命中约 9–15 处（随配置口径变化），多数是有意的手写错误树遍历；`core/durable/operation.go:477` 用 `%w` 包装了哨兵错误，但 `callErr` 用 `%v`，其错误链丢失 |
| Context | 部分符合 | ctx 基本在第一个参数，例外为 `management/service.go:183`、`management/query.go:14,82` 的泛型函数（`*Service` 在前）；`.golangci.yml` 未启用 contextcheck，临时启用后非测试命中约 17–21 处，如 `builder/handle.go:411`、leasestore 的 `release` |
| 并发 | 已符合 | CI 带 `-race`，本次全量 race 测试通过 |
| 依赖 | 已符合 | tidy 干净，无已知漏洞；resty 与标准库 HTTP 并存（P3） |
| API | 部分符合 | 有 apidiff 与 exposurecheck 守护；第三方类型暴露没有登记机制 |
| 测试 | 部分符合 | 门禁覆盖全部稳定包；`-tags=integration` 是空壳 |
| 文档 | 部分符合 | 双语同步；架构图与稳定性策略有错漏 |
| CI | 不符合（发布环节） | auto-tag 不依赖 CI，master 无分支保护 |

## 4. 模块审计

| 模块 | 结论 |
|---|---|
| core/durable | 优秀。旧报告 R-01 已用 `WithoutCancel` 加超时修复；并发 `Do` 同键只执行一次已实证；崩溃窗口有子进程测试。无 Store 时 `Do` 直接执行，godoc 已写明，属设计内行为 |
| core/durable/leasestore | 良好。fencing、gate、holders 正确；`Close` 在 ctx 到期后仍等待续租协程并逐个释放租约（CONC-101） |
| core/session | 优秀。CAS 冲突实证为 1 次成功、7 次冲突；缺写失败注入测试（TEST-010） |
| core/budget | 优秀。变异 `>=`→`>` 能被测试捕获 |
| tools（Dispatcher/Pipeline/writeback） | 良好。键锁排序去重；`PruneGrants` 用墙钟（CONC-102），revoke 与 add 可能有窄窗口（CONC-103，Probable） |
| workflow | 优秀。分支协调、durable 并行、panic 处理扎实 |
| llm/providers | 良好。流式生命周期正确；schema 解析失败处理不一致（GO-QUALITY-001） |
| llm/common | 一般。重试退避无测试保护（TEST-001）；`ExecuteWithRetry` 只有 deepseek 使用 |
| core（Runnable/middleware/panic） | API 历史包袱重（API-001/002）；`core/middleware` 包本身有生产调用方（builder、plugin），无调用方的是部分中间件；全局 panic 注册表能生效，但属于进程全局状态 |
| builder | 核心良好；预设、快捷入口与空的 `Shutdown` 应删除 |
| memory / store | memory 仅依赖 store 的少量符号；store 中 LangGraphStore 系列无调用方 |
| harness/env | Executor 与 Docker 实现无消费者，与包注释说法矛盾 |
| utils / parsers | 除 `utils/httpclient` 外仓内零引用，约 1500 行（utils 636 行、parsers 841 行） |
| management | 合格。旧报告 R-02、R-04 已修复；`worker.go` 过大 |
| 发布与 CI | 见 STD-003 |

## 5. 问题清单

### 5.1 P0

无。

### 5.2 P1

无。原报 P1 的 STD-003 经复审降为 P2（高），见下节。

### 5.3 P2

**STD-003 | P2（高）| Confirmed | 发布流程：发版不依赖 CI 结果**

- 模块：`.github/workflows`、仓库设置
- 文件与位置：
  - `.github/workflows/auto-tag.yml`：`on: push: branches: [master]`，没有 `needs`、`workflow_run`、`concurrency`
  - `.github/workflows/release.yml:45`：`go test -v -timeout 10m ./...`，没有 `-race`、lint、API 兼容检查。release 由 tag 触发，测试在 tag 已推送之后才跑，只能事后验证，不是发版门禁
- 表现：`master` 没有分支保护（`gh api repos/kart-io/goagent/branches/master/protection` 返回 404），规则集为空（`rules/branches/master` 与 `rulesets` 均返回 `[]`）。任何进入 master 的提交都会自动打 tag 并发布。
- 实证：
  - v0.75.1 指向提交 `3a8a1aaa`，该提交的 master CI 结论为 failure，失败步骤是 Lint job 的 “Check code formatting”（gofmt），Test 与 Build 通过；同一提交的 Auto Tag 与 Create Release 均成功。最近 30 次 master CI 中有 2 次失败，其中 1 次被打了版本号。
  - v0.76.0 指向的 `2e565b2c` 是 `github-actions[bot]` 推送的 changelog 提交，只有 Create Release 一项检查，没有 Test、Lint、Build 运行记录。原因未查明（可能是 GITHUB_TOKEN 推送不触发 workflow）。
- 影响：Go module proxy 永久缓存 tag，发错的版本无法撤回，只能 retract。同一机制会放行测试失败的版本。
- 等级说明：机制缺口已实证，但目前实际发生的只是格式检查失败的提交被发版，尚无测试失败的版本被发布，因此定为 P2（高），在技术债清单中仍列为必须处理。
- 修复方向：auto-tag 改为由 CI 成功的 `workflow_run` 触发，或配置 required checks 加分支保护；增加 concurrency 组；release.yml 补 `-race`。
- 是否需要测试：不需要代码测试；需要一次故意失败的 CI 来验证 tag 被阻断。

其余 P2：

降级说明：API 审计原报 API-001 至 API-004 为 P1。它们都是“v1 冻结风险”，没有错误行为，按审计纪律统一降为 P2 设计问题。

| ID | 模块 / 位置 | 问题 | 修复方向 |
|---|---|---|---|
| GO-QUALITY-001 | `llm/providers/anthropic.go:102`、`openai.go:319-339`、`gemini.go:383` | 工具 schema 解析失败时，Anthropic 与 OpenAI 静默回落为空 object，Gemini 返回错误。Dispatcher 注册时已做 `toolargs.Compile` 校验（`tools/dispatcher.go:232`），主路径受保护；绕过 Dispatcher 直接传 schema 时行为不一致 | 统一返回错误，补表驱动测试 |
| API-001 | `core/runnable.go:23`、`core/panic_handler.go:341-352` | `Runnable` 有 5 个方法，`Pipe` 把输出类型擦成 any；`SetGlobalPanicHandler` 等是进程全局可变状态，与“宿主拥有资源”原则冲突 | v1 前收缩为单方法；panic 配置改由 Scope 注入 |
| API-002 | `core/middleware/middleware.go:35`、`core/middleware/advanced.go` | `core/middleware` 包有生产调用方（builder、plugin），但其中的演示型中间件在稳定面上却无实际使用：DynamicPrompt、Authentication、CircuitBreaker、RandomDelay 零引用；RateLimiter、Validation、Transform 只被同样无调用方的 `builder/presets.go` 使用。限流与 `tools/middleware/rate_limit.go:110` 重复 | 稳定面只保留接口、Chain 与实际使用的中间件，其余删除 |
| API-003 | `builder/presets.go`、`builder/quick_builders.go` | 硬编码场景预设，无生产调用方，与声明式 `Spec` 重复 | 删除，同步修改 README 与 `docs/guides` 中引用它们的示例，改用 Spec 字面量 |
| API-004 | `mcp/remote/client.go:79,87,179` | 稳定签名直接暴露 go-sdk 的 `mcp.*` 类型；`core/observe`、`execution` 暴露 OTel `trace.Tracer`；第三方类型暴露没有登记机制 | mcp/remote 移出稳定名单或自建最小抽象；OTel 在 API_STABILITY 中显式承诺；扩展 exposurecheck |
| API-005 | `builder/spec.go:35`、`tools/dispatcher.go:28`、`execution/scope.go:46` | 同一开关在 `DispatchConfig.ReturnArgumentErrors` 与 `ToolMetadata.ReturnArgErrors` 上各声明一次，靠 `tools/dispatcher.go:646` 同步；`Config.Services any` 是无类型出口 | 合并重复开关，收窄 Services |
| API-006 | `interfaces/long_term_memory.go:32` 等 | `LongTermMemory` 9 个方法，是 builder 内部协议；`VectorStore` 本仓无实现；`DocumentRetriever` 与 `RequestRetriever` 并存 | 移出稳定包或拆小接口；评估两种 Retriever 的关系（`RequestRetriever` 目前是 `builder/retrieval.go:108` 以类型断言使用的可选扩展） |
| ARCH-001/002/003/005 | utils（除 httpclient）、parsers、store LangGraphStore 系列、harness/env Executor | 仓内无非测试引用（utils 仅 httpclient 有调用方） | 先确认外部仓库（goagent-harness、contrib）未引用，再删除 |
| ARCH-004（Probable） | `core/state/planes.go:309,341` 与 `core/taskspace` | 计划数据有进程内与持久化两份，无分工说明 | 写明职责边界或合并 |
| ARCH-006 | `llm/common/base.go:273`、`builder/loop_hooks.go:144,158`、`utils/httpclient/client.go:90,299`、`memory/memeval/run.go:186` | 四套重试实现 | 收敛到一套 |
| ARCH-007 / STD-006 | `docs/architecture/ARCHITECTURE.md`、`docs/API_STABILITY.md:32` | 依赖图画了不存在的 builder→memory；core→state 实际只来自 `core/middleware` 子包，根包 core 不导入 state；漏画 builder→workflow（`builder/plan_step.go:11`）、tools→state（`dependency-graph.md` 是准确的）；稳定性策略要求“先 Deprecated 保留一个 minor”，与 Clean Break 冲突，实际一直走 breaking-change 例外通道 | 改图；把破坏性变更规则改为常态规则 |
| TEST-001 | `llm/common/base_retry_test.go:130-190` | `ExponentialBackoff` 只断言首次间隔下限，`MaxDelayLimit` 只断言调用次数；变异“退避不翻倍”可存活（已在副本中实证） | 注入 sleeper，断言每次等待时长与上限；实现含随机抖动，断言须用上下界 |
| TEST-002（Probable） | builder、multiagent、memory 测试 | 白盒测试占绝对多数（builder 83 个文件中只有 1 个外部测试），`builder/builder_test.go` 约 70–80 处断言私有字段 | 改为通过请求记录观察行为 |
| TEST-007 | `Makefile` `test-integration`、`harness/env/env_test.go:320` | 仓内没有任何 `//go:build integration` 文件，`make test-integration` 等同 `make test`；CI 不设置 `GOAGENT_ENV_DOCKER_IMAGE`，Docker 超时清理测试从不在 CI 运行 | 加 nightly Docker 作业，或删除该目标与相关文档 |
| STD-001 | `Makefile` `fmt`、`.github/workflows/ci.yml` | `make fmt` 用 `@latest` 的 gofumpt 与 gci，会改写已通过 gofmt 的文件；CI 只查 gofmt，本地格式化结果与 CI 标准不一致 | 固定版本并纳入 CI，或只保留 gofmt |
| STD-002 | `Makefile` `lint-basic` | 使用 v1 参数 `--disable-all`，v2 下报 unknown flag（退出码 3），命令前缀 `-` 加 `2>/dev/null \|\| echo` 吞掉错误；`make check` 依赖它，因此永远通过 | 改为 `--default=none -E ...` 或删除；gofmt、goimports 在 v2 是 formatter，不能用 `--enable` 启用 |

### 5.4 P3

| ID | 位置 | 问题 |
|---|---|---|
| GO-QUALITY-002 | `core/observe/log.go:64`、`core/observe/async.go:97`、`memory/access.go:122-134` | observer 的 panic（observe）与后台访问记录写入的 panic（memory/access）被静默吞掉，无计数 |
| GO-QUALITY-003 | `management/httpapi/handler.go:198-202` | 为取 id 序列化两次 |
| GO-QUALITY-004 | `tools/middleware/caching.go:276-278` | 序列化失败时用 UnixNano 作缓存键，等于不缓存 |
| GO-QUALITY-005 | `workflow/durable.go:120`、`management/session.go:413` 等 | 摘要与键场景忽略序列化错误（`management/session.go:413` 用的是 `encode`），经核实无实际风险 |
| GO-QUALITY-006 | `core/taskspace/store.go:223-229` | 在固定两次的循环内 defer unlock |
| CONC-001 | `tools/pipeline_approval.go:89` | 审批回调不响应 ctx 时 goroutine 会滞留 |
| CONC-002 / CONC-104 | durable file_store `Save`、`core/internal/txnlog` `Commit` | rename 已成功但目录 fsync 失败时返回普通错误，调用方无法区分“已提交” |
| CONC-003 | `core/session/file.go` scan | 撕裂尾行若含换行，会被当作中段损坏 |
| CONC-004 / CONC-005 | durable `.lock` 文件、`memory/access.go:151` | 设计内行为，记录备查 |
| CONC-101 | `core/durable/leasestore/store.go:488-526` `Close` | ctx 只约束“等持有者释放”一段；之后等待续租协程结束并逐个 `release`，每次用内部 `OpTimeout`（默认 3s），后端变慢时关停最多超出 deadline 约 OpTimeout × 剩余租约数 |
| CONC-102 | `tools/pipeline_grants.go:372` | `PruneGrants` 用墙钟，而授权过期按执行域时钟（`execscope.Now`）计算，回放时可能提前清除有效授权（主审已核实） |
| CONC-103（Probable） | `tools/pipeline_grants.go` | revoke 与并发 add 交错后，内存中可能残留授权 |
| API-007 | 稳定包约 125 处 `interface{}`（只算名单内的包；连同其下非稳定子包为 151 处） | 与 `any` 混用；`GetMetrics()` 返回 `map[string]interface{}` |
| API-008 / ARCH-008 | `builder/configurable_agent.go:273-277` | `Shutdown` 是空实现 |
| API-009 | `core/durable/operation.go:362-367` | 无 Store 时 `Do` 非持久执行，调用方从返回值无法区分；godoc 已写明，作为优化建议 |
| API-010 / API-011 | `core/state`、`llm/common`、`core/durable/migrate`、`llm/providers`、`constants` | 稳定边界偏宽，建议收窄 |
| STD-004 | `.golangci.yml` | observability/ 整目录豁免已无必要；测试代码豁免 staticcheck 隐藏了 3 处 SA1012（向 ctx 参数传 nil） |
| STD-005 | 非稳定包 | 约 600 处中文导出 godoc，包括 `harness/env/env.go:1` 的包注释 |
| STD-007 | `go.mod` | resty 只在 3 个文件使用，与标准库 HTTP 并存；`golang.org/x/text` 仅测试使用 |
| STD-008 | `pr.yml`、`nightly.yml`、`release.yml`、`Makefile` | gosec 用 `@master` 且 `-no-fail`；nightly 覆盖率上传永无产物；release 的 “Publish to Go pkg” 只执行 `go list -m`；`.PHONY` 不全；`go get -d` 已弃用、为空操作；nightly 的 gotestsum 与 Makefile `security` 目标的 gosec 用 `@latest` 安装，未固定版本 |
| TEST-003 | `testing/mocks/mock_llm.go:72-118,200-222` | MockLLMClient 忽略 ctx，无法模拟流中断与真实 ToolCalls |
| TEST-004 | 测试中 85 处 `time.Sleep` | 墙钟依赖，有不稳定风险（本次多轮运行未复现） |
| TEST-005 | `llm/providers`、`tools/http` 测试 | 秒级真实 sleep 拖慢套件 |
| TEST-006 | `.github/workflows/nightly.yml:36-55` | `--rerun-fails`（最多重试 2 次）掩盖不稳定测试 |
| TEST-008 | 覆盖率门禁 | memory、store 等非稳定包无独立门槛；observability 132 个测试中约 94 个只有 NoError/NotNil 类弱断言 |
| TEST-009 | `testing/replay`、`testing/llmtest` | replay 只被自身测试引用；契约套件只有 3 个子用例 |
| TEST-010 | `core/session` | 缺写失败注入测试 |
| ARCH-009 | `management/worker.go` | 1171 行 |
| ARCH-010 | ID 生成 | 同时使用 google/uuid 与 `crypto/rand.Text` |
| TEST-011 | `workflow/branch.go:132` | 禁用该 recover 后测试仍通过；复审补写 panic 分支用例，禁用与启用时都得到同样的 `PanicError`，因为调用方（`parallel.go:93`、`durable_parallel.go` 的 `runner.Invoke`、`plan.go:480`）均已 recover。它是对未来调用方的兜底，不是覆盖缺口；缺 `coordinate` 级别的 panic 测试。建议删除并写明由调用方负责，或补测试 |
| CONC-105 | `core/taskspace/store.go:298,301` | `Write` 用 `context.WithoutCancel` 调 `SaveAll` 与重读校验，是有意设计（提交结果未知时须重读确认）；写入本身由 txnlog 保证原子性。代价是调用方取消后写入仍可能阻塞在慢后端上，设计文档与测试均未说明。建议补注释与取消测试，或给提交加独立超时 |

### 5.5 待验证

原列的 TEST-011、CONC-105 已有确定结论，移入 P3。仍为 Probable 的有 ARCH-004、TEST-002、CONC-103。

### 5.6 旧报告（f43f7f83）复核

| ID | 状态 | 证据 |
|---|---|---|
| R-01 | 已修复 | `core/durable/runner.go:240-241`、`workflow/durable_parallel.go:192` |
| R-02 | 已修复 | `management/auth.go` 增加 Owner 与 sessionOwner |
| R-03 | 已修复 | `tools/spill/spill.go:101` |
| R-04 | 已修复 | `management/retention.go:89`，outbox 有 dead 状态 |
| R-05 | 已修复 | `llm/provider_error.go` `ClassifyError` |
| R-06 | 设计内行为 | `management/worker.go:343,453` 进入 attention，等待人工处理 |
| R-07 | 已修复 | `store/langgraph_store.go:276` |
| R-08 | 已修复 | `harness/env/executor.go:74` |
| R-09 | 已修复 | `store/memory/memory.go:422-436` |
| R-10 | 已修复 | `observability/telemetry.go:189,228` |

说明：旧报告原文在未跟踪的 `docs/reviews/` 中，复审只核对了上表证据行与所述修复对应，未逐条对照原问题描述。

### 5.7 独立复审记录

报告完成后，由两个独立 agent 对照 `2e565b2c` 逐条复核。主要修正：

- STD-003 由 P1 降为 P2（高），补充 v0.76.0 所指提交无 CI 记录、release 测试在 tag 之后才跑。
- 第 3 节 errorlint、contextcheck 计数改为实测范围并注明临时启用；补充 ctx 参数位置的例外。
- API-007 计数口径、ARCH-001/002 行数、CONC-101 超时上界、CONC-102 行号、GO-QUALITY-002 归类、API-002/API-005/ARCH-007/STD-001/STD-008/TEST-008 措辞。
- TEST-011、CONC-105 由待验证转为 P3。
- 路线图 Phase 2 与技术债清单对齐。

复审未覆盖：变异测试结果重放、vet/race/覆盖率全量重跑、CONC-003/004/005 动态复现、API-010/011 的主观边界判断。

## 6. 测试与 CI 质量

### 6.1 测试

强项：

- 真实子进程崩溃窗口测试（durable、session）。
- 后端一致性套件 `storetest`、`sessiontest`。
- 变异测试能捕获 budget 边界、重复键检查，以及 5 处 recover 中的 4 处。
- 多轮 `-race -count=3/5` 运行未出现不稳定。
- 并发复现（scratchpad）：Pool 恰好放行 50、durable 工具共享账本恰好 30、同键 `Do` 只执行 1 次、session 并发追加 1 次成功 7 次冲突。

弱项：

- 白盒测试占多数，部分测试名不副实。
- 墙钟依赖多，只有 7 个文件使用 synctest。
- integration 目标是空壳，Docker 与 Postgres 实库测试不进 CI。
- observability 约 94 个测试没有有效断言。

覆盖率（`-covermode=atomic`）：整体 87.8%；余量较小的稳定包有 `core/budget` 87.8%（门槛 87%）、`llm/common` 83.2%（门槛 83%）、`tools/toolargs` 86.5%（门槛 86%）。

### 6.2 CI

强项：PR 上运行 verify_imports、race 测试、覆盖率门禁、golangci-lint、govulncheck、API 兼容检查与 provider 契约；覆盖率门槛按实测值设定并有棘轮规则。

盲区：

- 发版不依赖 CI（STD-003）。
- 没有 `go mod tidy -diff` 检查。
- 只在 ubuntu 上运行。
- 嵌套模块（evaluation/frameworkbench、examples/logging/slogx、scripts/exposurecheck）只跑测试，不跑 lint 与 vet。
- 测试代码豁免了 govet 与 staticcheck。

## 7. 技术债清单

### 7.1 必须处理

1. STD-003（P2 高）：发版门禁与分支保护。

### 7.2 应该处理

1. GO-QUALITY-001：统一 provider schema 解析错误处理。
2. API-001 至 API-006：v1.0 前收缩稳定 API 面。
3. ARCH-001/002/003/005：删除无调用方的包与代码（先确认外部仓库）。
4. ARCH-006：收敛重试实现。
5. TEST-001、TEST-007。
6. STD-001、STD-002：格式化与 lint 目标；STD-004 去除 lint 豁免。
7. ARCH-007、STD-006：修正文档。
8. CONC-101、CONC-102、CONC-105、TEST-010、TEST-011：P3 中有明确行为后果或缺测试的项，随 Phase 2 处理。

### 7.3 可暂留

- 其余 P3（CONC-103 为 Probable，先复现再决定）。
- R-06（设计内行为）。
- `management/worker.go` 拆分。
- 中文 godoc 逐步迁移。

## 8. 路线图

| Phase | 目标 | 模块 / 范围 | 风险 | 验收标准 | 优先级 |
|---|---|---|---|---|---|
| 0 发布安全 | 未通过 CI 的提交不能发版 | auto-tag.yml、release.yml、分支保护 | 低，需 owner 修改仓库设置 | 故意制造一次 CI 失败，确认不生成 tag；release 带 `-race` | 最高 |
| 1 工具链一致 | 本地与 CI 结论一致 | Makefile（fmt、lint-basic、test-integration、.PHONY）、.golangci.yml 豁免、CI 增加 tidy 与 darwin 构建 | 低 | `make check` 能真实失败；`make fmt` 后 `gofmt -l` 为空；去豁免后新增问题清零 | 高 |
| 2 正确性收口 | 修复已确认的 P2/P3 行为问题，复核 Probable 项 | GO-QUALITY-001、CONC-101/102/105、TEST-001、TEST-010/011；CONC-103 先复现再决定 | 中，provider 行为有变化 | 每项有先失败后通过的测试；全量 race 测试通过 | 高 |
| 3 稳定面收缩（v1 前） | 稳定包只保留经得起冻结的 API | core.Runnable、core/middleware、builder 预设、mcp/remote、interfaces、llm/common、core/durable/migrate | 高，破坏性变更，需 breaking-change 标签、CHANGELOG 与下游同步 | apidiff 只报计划内变更；下游用临时 go.work 编译通过；API_STABILITY 改为 Clean Break 规则 | 中高 |
| 4 存量清理 | 删除无调用方代码，统一重复实现 | utils、parsers、store LangGraph 系列、harness/env Executor、四套重试、计划数据两份、ARCHITECTURE 依赖图、中文 godoc | 中，需先确认外部仓库 | 删除后 contrib 与 harness 编译通过；文档依赖图与 apicheck 一致 | 中 |

## 9. 最终结论

1. 质量水平：内核达到成熟水平，分层、并发、持久化与恢复都有实证，无 P0、P1。短板在工程治理与 API 面，不在运行时正确性。
2. 是否达到成熟开源框架要求：代码与测试基本达到；发布流程与 API 稳定性承诺尚未达到，这两项是 v1.0 的前置条件。
3. 优先解决的五个问题：
   1. 发版不依赖 CI（STD-003）。
   2. 稳定 API 面中的历史接口与第三方类型（API-001 至 API-004）。
   3. provider 工具 schema 解析处理不一致（GO-QUALITY-001）。
   4. Makefile 与 CI 工具链不一致，含空壳 integration 目标（STD-001、STD-002、TEST-007）。
   5. 无调用方代码与四套重试（ARCH-001 至 ARCH-006）。
4. 不需要重构的模块：core/durable（含 leasestore 主体）、core/session、core/budget、core/observe、core/usage、tools Dispatcher/Pipeline、workflow、multiagent、execution、management 主体、plugin、revision、skills、errors、codec、constants。
5. 需要治理的模块：CI 与 Makefile、core（Runnable、middleware、panic 全局状态）、builder 预设、mcp/remote 稳定性定位、llm/common、store、utils、parsers、harness/env、文档（ARCHITECTURE、API_STABILITY）。
6. 是否建议专项治理：建议，范围限定在 Phase 0、Phase 1（发布与工具链，成本低、收益确定）和 Phase 3（v1 前稳定面收缩）。内核无需重构，保持现有设计方向。

## 10. 未覆盖与局限

- 独立 staticcheck 未运行成功（版本不兼容），已由 golangci-lint 内置 staticcheck 代替。
- 架构类“零引用”结论只覆盖本仓库，未核实 goagent-harness、contrib 等外部仓库。
- CONC-101 至 CONC-104 为静态推断，未动态复现；CONC-105 由复审静态确认。
- 未测试 Postgres 等真实后端。
- 分支保护只查询了 master。
- gofumpt 的 14 个文件差异可能含版本因素（本机 gofumpt v0.10.0 由 go1.25 构建），属部分验证。
