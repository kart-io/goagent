# 验证与迁移脚本

推荐入口：

- `make test-management`：无需数据库的管理状态机、HTTP 和适配器回归。
- `make compatibility-postgres`：在完整跨仓验证后检查关键实库恢复场景，要求 `GOAGENT_PGSTORE_DSN` 与本次专用测试容器 `GOAGENT_PGSTORE_CONTAINER`。测试会重启该容器并修改测试数据库配置，不能指向业务数据库。每模块默认15分钟，可用 `COMPAT_TIMEOUT` 覆盖；通用 `make compatibility` 仍默认5分钟。只读复核已有报告可运行 `go run ./scripts/compatcheck -verify-postgres-report REPORT_DIRECTORY`。

实库证据要求关键契约及其全部后代通过，相关模块的包和测试生命周期完整，日志统计与摘要一致。拒绝失败、损坏 JSON、跨模块测试事件及缺失终态；允许普通 Go 构建诊断、依赖构建输出、无测试文件的包级跳过，以及关键契约之外的辅助测试跳过。

- `verify_imports.sh`：AST 导入层级检查，扫描当前仓库真实模块路径。
- `provider_regression.sh [REPORT.jsonl]`：离线 Provider/Builder 契约与竞态回归，无自动重试。
- `go run ./scripts/compatcheck -root .. -out NEW_DIRECTORY`（或 `make compatibility`）：发现本地 goagent-harness、goagent-examples、goagent-contrib 的全部模块（含嵌套模块），通过临时 modfile 将本地模块绑定到当前源码，关闭外部 go.work，逐模块执行完整 race 测试。缺少仓库、定位错误或测试失败即失败；继续收集其他模块结果，不改下游依赖文件。输出原始 JSONL、核心依赖定位与 `summary.json`；其中跳过的测试必须另行验收。`-timeout` 默认 5 分钟，发现与版本探测共享一个启动时限，后续每个模块仍各有独立的总时限。启动阶段失败会直接报错退出，可能尚未生成摘要。

跨仓测试通过受控 `GOFLAGS` 把临时 modfile 传给测试内的 `go build/run`，包括含空格的路径；测试若主动清除环境或显式指定另一 modfile，则需单独核对其源码定位。Unix 上 Go 命令在独立进程组中运行，SIGINT、SIGTERM 与超时会清理同组后代并保留摘要；主动脱离进程组的程序不在此范围。非 Unix 平台沿用 Go `CommandContext` 的父进程取消，不声明进程树清理保证。
- `provider_live.sh minimax`：国内 Anthropic 有界回归，读取专用 `MINIMAX_CN_API_KEY`，最多三个请求，不生成报告。Gemini、DeepSeek、OpenAI 仍使用 `provider_live.sh gemini|deepseek|openai NEW_DIRECTORY`，见 [持续回归](../docs/guides/PROVIDER_REGRESSION_CN.md)。
- `go run ./scripts/stabilitysoak -duration 24h`：持续离线混合负载，临时存储自动清理，结果仅输出到终端。配置、状态查询和发布顺序见[稳定化验证](../docs/guides/STABILITY_VALIDATION_CN.md)。
- `go run ./scripts/memeval -format longmemeval|locomo -data FILE -sample N -repeats K`：在 LongMemEval、LOCOMO 上对比只看最近原文的基线与长期记忆、图谱、社区各配置，使用真实模型并产生费用，默认按题型分层抽 20 题、跑 1 轮；输出带置信区间与两两显著性检验的 Markdown 汇总，`-results` 另存逐题 JSONL。见[记忆系统设计](../docs/design/MEMORY_DESIGN.md)第 6 节。
- `hitl_live.py --live --out NEW_DIRECTORY`：Gemini / DeepSeek 的人工暂停、修改、跨进程恢复与拒绝验证，默认最多 6 次模型请求；`--review DIRECTORY` 仅离线复核保存结果。见 [HITL 评测](../evaluation/hitlbench/README.md)。

其他脚本：

- `check_coverage.sh [PROFILE] [SUMMARY_MD]`：默认读取 `coverage/coverage.out`；CI 或自定义文件可显式传入路径。由 `scripts/coveragecheck` 按语句数加权，逐条检查 `coverage-gates.txt` 中的门槛（`*` 为整体，`.go` 结尾为单文件，其余为精确包路径，不混入子包；百分比写 `-` 表示目标不得含可执行语句，写 `不计` 表示该包移出整体分母、只报告不判定，稳定包不能不计）；`stable-packages.txt` 中的稳定包缺门槛、门槛目标缺数据都会失败。传入 `SUMMARY_MD` 时另写出 Markdown 表，供 PR 评论使用。`make coverage` 生成报告并执行门禁，`make coverage-check PROFILE=文件` 只检查已有 profile。
- `check_api_compat.sh [BASE_REF]`：用固定版本的 `golang.org/x/exp/cmd/apidiff` 比较 BASE_REF（默认最近 tag）与工作区的导出 API，`stable-packages.txt` 所列稳定包出现不兼容变更即失败（以基线与当前清单的并集为准，删清单行或整包也算不兼容）；`ALLOW_BREAKING=1` 只报告。PR 流水线与目标分支比较，`ALLOW_BREAKING` 由 `breaking-change` 标签设置。同一脚本还运行 `exposurecheck`，按 `api-exposure.txt` 检查稳定包导出 API 传递暴露的非稳定类型：未登记或登记过期即失败（不受 `ALLOW_BREAKING` 影响），并报告 apidiff 看不到的实验接口新增方法、实验函数类型改签名、别名改指向与标准库类型互换。见 [API 稳定性政策](../docs/API_STABILITY_CN.md)。
- `check_breaking_changelog.sh BASE_REF`：BASE_REF 到 `HEAD` 之间 `CHANGELOG.md` 未新增以“破坏性变更”或 `Breaking change` 开头的标题即失败。PR 流水线仅在带 `breaking-change` 标签时运行；`changelogcheck/` 是它与 `.github/CODEOWNERS` 覆盖范围的测试。
- `exposurecheck/`：上述检查的实现，独立模块（依赖 `golang.org/x/tools/go/packages`，不进入主模块依赖图）；`make test-exposurecheck` 运行其测试并校验仓库登记表。
- `check_release_commit.sh TAG`：TAG 指向的提交不在 `origin/master` 上，或没有 CI 通过的 push 运行时失败；`release.yml` 在测试与创建 Release 之前运行。需要 `gh` 与环境变量 `REPO`（`owner/name`），测试在 `changelogcheck/`。
- `create_release.sh <version> [alpha|beta|rc]`：创建并推送发布 tag。`HEAD` 须已在 `origin/master` 上；推送失败时删除刚建的本地 tag，可直接重跑。测试在 `changelogcheck/`。
- `finalize_changelog.sh NEW_TAG PREV_TAG [DATE]`：把 `CHANGELOG.md` 的 `[Unreleased]` 条目归入 `## [x.y.z] - 日期` 并补比较链接；版本段已存在或 Unreleased 为空时不改文件（退出码 3）。`auto-tag.yml` 在 CI 通过后发版时调用：改动只含 `CHANGELOG.md`，提交落在已通过 CI 的提交之后，平时只需往 Unreleased 写条目。
- `verify_all_examples.sh`：以 5 秒超时逐个运行 `examples/` 下的 `package main` 程序并写出结果日志，需要 `timeout` 或 `gtimeout`，缺少时直接失败。
