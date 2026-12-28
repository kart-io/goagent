# scripts Bug 审核

## 结论

> 主会话复核（12-28-2026 22:47:53）：5 条全部成立，定级不变。已核对源码，并在另建的临时仓库重跑全部复现（macOS；scripts-03 的 `timeout` 用替身）。移交 `.github/workflows` 的 2 条仍为只读码结论，未复核、不计数。

P0×0、P1×0、P2×3、P3×2，存疑 0。

- **scripts-01（P2，已复现）**：`create_release.sh` 调用了不存在的 `./verify_imports.sh`，每次都停在导入层级检查，无法打 tag。
- **scripts-02（P2，已复现）**：删除整个稳定包并同时从 `stable-packages.txt` 去掉它时，`check_api_compat.sh` 报告“无不兼容 API 变更”并返回 0。
- **scripts-03（P2，已复现）**：`verify_all_examples.sh` 在没有 `timeout` 命令的机器上一个示例也不运行，却全部计入 Passed；有 `timeout` 时，也会把输出含 `not found` 等字样的 panic 计入 Passed。
- scripts-04（P3，已复现）：`create_release.sh` 用 `grep -oP` 取预发布序号，macOS 自带 grep 不支持，已有预发布 tag 时总是算成 1。
- scripts-05（P3，已复现）：`finalize_changelog.sh` 缺少比较链接时静默退出，写好的错误提示执行不到。

01、04 与 `doc/项目纪要-costa.md:26` 已记的“`scripts/create_release.sh` 过时”相关；那里没有写具体故障，因此仍在此列出。

## 逐文件记录

`git ls-files scripts` 共 50 个文件，全部通读。

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `scripts/README.md` | 29 | 是 | 无 |
| `scripts/api-exposure.txt` | 11 | 是 | 无 |
| `scripts/apicheck/clock_guard.go` | 156 | 是 | 无 |
| `scripts/apicheck/clock_guard_test.go` | 139 | 是 | 无 |
| `scripts/apicheck/constants_ownership.go` | 303 | 是 | 无 |
| `scripts/apicheck/constants_ownership_test.go` | 252 | 是 | 无 |
| `scripts/apicheck/main.go` | 350 | 是 | 无 |
| `scripts/apicheck/main_test.go` | 282 | 是 | 无 |
| `scripts/apicheck/retired_api.go` | 195 | 是 | 无 |
| `scripts/apicheck/retired_api_test.go` | 118 | 是 | 无 |
| `scripts/changelogcheck/archive_test.go` | 80 | 是 | 无 |
| `scripts/changelogcheck/breaking_test.go` | 73 | 是 | 无 |
| `scripts/changelogcheck/codeowners_test.go` | 44 | 是 | 无 |
| `scripts/changelogcheck/release_commit_test.go` | 82 | 是 | 无 |
| `scripts/check_api_compat.sh` | 52 | 是 | scripts-02 |
| `scripts/check_breaking_changelog.sh` | 18 | 是 | 无 |
| `scripts/check_changelog_archive.sh` | 46 | 是 | 无 |
| `scripts/check_coverage.sh` | 14 | 是 | 无 |
| `scripts/check_release_commit.sh` | 23 | 是 | 无 |
| `scripts/compatcheck/main.go` | 408 | 是 | 无 |
| `scripts/compatcheck/main_test.go` | 264 | 是 | 无 |
| `scripts/compatcheck/postgres.go` | 192 | 是 | 无 |
| `scripts/compatcheck/postgres_test.go` | 256 | 是 | 无 |
| `scripts/compatcheck/process_other.go` | 9 | 是 | 无 |
| `scripts/compatcheck/process_unix.go` | 10 | 是 | 无 |
| `scripts/compatcheck/process_unix_test.go` | 230 | 是 | 无 |
| `scripts/coverage-gates.txt` | 65 | 是 | 无 |
| `scripts/coveragecheck/main.go` | 296 | 是 | 无 |
| `scripts/coveragecheck/main_test.go` | 233 | 是 | 无 |
| `scripts/create_release.sh` | 190 | 是 | scripts-01、scripts-04 |
| `scripts/exposurecheck/go.mod` | 10 | 是 | 无 |
| `scripts/exposurecheck/go.sum` | 8 | 是 | 无 |
| `scripts/exposurecheck/main.go` | 670 | 是 | 无 |
| `scripts/exposurecheck/main_test.go` | 257 | 是 | 无 |
| `scripts/finalize_changelog.sh` | 43 | 是 | scripts-05 |
| `scripts/hitl_live.py` | 178 | 是 | 无 |
| `scripts/memeval/main.go` | 320 | 是 | 无 |
| `scripts/memeval/main_test.go` | 199 | 是 | 无 |
| `scripts/provider_live.sh` | 40 | 是 | 无 |
| `scripts/provider_regression.sh` | 8 | 是 | 无 |
| `scripts/stabilitysoak/main.go` | 262 | 是 | 无 |
| `scripts/stabilitysoak/main_test.go` | 128 | 是 | 无 |
| `scripts/stabilitysoak/status.go` | 99 | 是 | 无 |
| `scripts/stabilitysoak/workload.go` | 184 | 是 | 无 |
| `scripts/stable-packages.txt` | 27 | 是 | 无 |
| `scripts/test_verify_agent_acceptance.py` | 123 | 是 | 无 |
| `scripts/verify_agent_acceptance.py` | 126 | 是 | 无 |
| `scripts/verify_all_examples.sh` | 111 | 是 | scripts-03 |
| `scripts/verify_doc_examples.py` | 69 | 是 | 无 |
| `scripts/verify_imports.sh` | 5 | 是 | 无 |

清单与读取代码的一致性：`TestRepositoryGatesAreEnforcedIndependently`（覆盖率门槛）和 `scripts/exposurecheck` 的全部测试（含暴露登记表校验）通过；`go test -count=1 ./scripts/...` 通过。

## 发现

### scripts-01 发布脚本总是停在导入层级检查

- 严重度：P2　证据级别：已复现
- 位置：`scripts/create_release.sh:115`
- 触发条件：按 `.github/workflows/README.md:340` 或 `scripts/README.md:27` 执行 `./scripts/create_release.sh <version>`，前面的检查全部通过。
- 路径：`:4` 切换到仓库根目录 → `:115` 执行 `./verify_imports.sh`。该脚本实际在 `scripts/verify_imports.sh`，命令返回 127，被 `if !` 当作检查失败；输出又被 `> /dev/null 2>&1` 丢弃。
- 实际：报 “Import layering verification failed” 并退出 1，单独运行层级检查却是通过的。

  ```text
  ✓ All tests passed
  ℹ Verifying import layering...
  ✗ Import layering verification failed
  exit=1
  $ bash scripts/verify_imports.sh
  layering ok
  ```

- 预期：`scripts/README.md:27` 写明该脚本“创建并推送发布 tag”。
- 影响：文档给出的手动发布入口完全不可用，提示还会误导人去查并不存在的层级问题。自动发版走 `auto-tag.yml`，不受影响。
- 复现：在草稿目录新建仓库，以本地裸仓库为 `origin`，`make test` 与 `scripts/verify_imports.sh` 都换成总是成功的替身，执行 `printf 'notes\n' | bash scripts/create_release.sh 1.2.3`。
- 修复方向：改为 `./scripts/verify_imports.sh`，失败时保留输出；如果手动发布已弃用，则删除脚本和两处文档。保留时还要处理 scripts-04，并把 `:77` 判断的 `main` 改为实际主分支 `master`（现在在 `master` 上发版会多出一次“不在 main”的确认）。

### scripts-02 删除整个稳定包时兼容检查通过

- 严重度：P2　证据级别：已复现
- 位置：`scripts/check_api_compat.sh:22-30`（清单只取自当前工作区，且 awk 只认 `- ./` 开头的行）
- 触发条件：同一个 PR 删除一个稳定包，并从 `scripts/stable-packages.txt` 去掉该条目。清单必须这样改，否则 `exposurecheck` 会因找不到包而失败。
- 路径：
  1. `:19` 的 apidiff 对整包删除输出 `- package <完整导入路径>: removed`（`golang.org/x/exp` 的 `apidiff.go` 中 `packageChange`）。
  2. `:25` 的 `/^- \.\//` 不匹配这一行，直接丢弃。
  3. `:22` 读的是已经去掉该包的清单，`exposurecheck`（`:35`）使用同一份清单，也不会比较它。
  4. `breaking.txt` 为空，`:41-43` 返回 0。
- 实际：只删一个函数会失败，删掉整个包反而通过。

  ```text
  ### 只删除 llm.New
  - ./llm.New: removed
  exit=1
  ### 删除整个 llm 包，清单未改
  github.com/kart-io/goagent/llm: -: no required module provides package ...
  exit=1
  ### 删除整个 llm 包，并从清单去掉
  稳定包相对 v0.1.0 无不兼容 API 变更。
  exit=0
  ### 同一场景下 apidiff 的原文
  - package github.com/kart-io/goagent/llm: removed
  ```

  包仍保留、但清空 API 并从清单去掉时，同样返回 0。
- 预期：`docs/API_STABILITY_CN.md` “强制执行”一节规定与最近发布 tag 比较，“稳定包出现不兼容变更即失败”；`docs/design/V1_API_CONTRACTION_PLAN.md:274` 对 `llm/common` 整包移走的预期也是“stable 过滤后体现为 package removed”。
- 影响：PR 没有 `breaking-change` 标签也能通过，而 `check_breaking_changelog.sh` 只在有标签时运行，因此迁移说明也不再被强制。CHANGELOG 第 382 行的 `llm/common` 就是这类变更。剩下的防线只有评审时看到清单改动。
- 证伪：`scripts/changelogcheck` 只要求 CODEOWNERS 与清单一致，两处一起改即可通过；清单头部注释要求“增删条目……需在 CHANGELOG 中说明”，但没有检查执行它。
- 复现：在草稿目录建模块名相同的小仓库（`core`、`llm` 两个包），复制脚本与 `exposurecheck`，打 `v0.1.0` 后按上面几种情况修改，运行 `bash scripts/check_api_compat.sh v0.1.0`。apidiff 为真实版本，取自本机模块缓存。
- 修复方向：稳定包集合取基线清单与当前清单的并集，并识别 `- package <路径>: removed`。`exposurecheck` 的 HEAD 侧仍用当前清单。补一个整包删除的脚本测试。

### scripts-03 示例验证把没运行和 panic 的示例计为通过

- 严重度：P2　证据级别：已复现
- 位置：`scripts/verify_all_examples.sh:60`、`:82-87`
- 触发条件（任一）：
  - 机器上没有 `timeout`，例如未装 coreutils 的 macOS。
  - 示例异常退出，且输出含 `not found`、`connecting`、`refused` 等字样。
- 路径：`:60` 得到非 0 退出码 → `:82` 用宽泛的正则匹配整段输出 → 命中即 `PASSED++`（`:87`）。`panic` 的判断排在后面，执行不到。缺少 `timeout` 时，shell 自己的 `command not found` 就含 `not found`。
- 实际：五个可执行示例中，两个有编译错误，一个 panic，一个因目录含 `_test.go` 而运行失败。没有 `timeout` 时全部计为通过：

  ```text
  Total: 7
  Passed: 5
  Skipped: 2
  Failed: 0
  （日志）scripts/verify_all_examples.sh: line 60: timeout: command not found
  ```

  有 `timeout` 时，这个 panic 仍记为 “CONFIG ERROR (Acceptable)” 并计入 Passed：

  ```text
  panic: 工具 not found：注册表返回 nil
  goroutine 1 [running]:
  ```

- 预期：`scripts/README.md:29` 写明“以 5 秒超时逐个运行”；脚本注释说明该分支只针对“missing API key etc”，并另设了 PANIC 失败分支。
- 影响：汇总显示全部通过，实际可能什么都没运行。脚本只供手动使用，CI 不调用。
- 复现：在草稿目录建上述示例，用 `PATH=<只含 go 的目录>:/usr/bin:/bin /bin/bash scripts/verify_all_examples.sh` 运行。
- 修复方向：启动时检查 `timeout`（或 `gtimeout`），缺失即报错退出；先判断 panic，再判断配置错误；把 `not found` 收窄为具体的凭据提示。

### scripts-04 macOS 上预发布序号总是算成 1

- 严重度：P3　证据级别：已复现（需先绕过 scripts-01）
- 位置：`scripts/create_release.sh:63`
- 触发条件：`PATH` 中是 macOS 自带的 grep，且该版本已有预发布 tag。
- 路径：`grep -oP` 报 `invalid option -- P`；脚本只有 `set -e`，没有 `pipefail`，管道末尾的 `head` 返回 0，序号为空 → `:64` 算得 1 → `:137` 发现 tag 已存在并退出。
- 实际：已有 `rc.1`、`rc.2` 时：

  ```text
  grep: invalid option -- P
  ℹ Preparing to create tag: v1.3.0-rc.1
  ✗ Tag v1.3.0-rc.1 already exists
  ```

- 预期：得到 `v1.3.0-rc.3`（`:58` 注释 “Get next pre-release number”）。
- 影响：只能发第一个预发布版；会报错退出，不会打错 tag。目前被 scripts-01 挡住，修好 01 后才会显现。
- 复现：把 `:115` 的路径改对，建好两个 rc tag，执行 `PATH=/usr/bin:/bin /bin/bash <脚本> 1.3.0 rc`。
- 修复方向：改用参数展开 `${EXISTING_TAGS##*.}`。

### scripts-05 缺少比较链接时静默失败

- 严重度：P3　证据级别：已复现
- 位置：`scripts/finalize_changelog.sh:25-29`
- 触发条件：CHANGELOG 有未发布条目，但没有 `[Unreleased]: https://…/compare/…` 链接行。
- 路径：`:5` 开启了 `set -euo pipefail`，`:25` 的 grep 无匹配返回 1，赋值语句随之失败，脚本立即退出，`:26-29` 执行不到。
- 实际：没有任何输出，只有 `exit=1`。
- 预期：在 stderr 输出“找不到 [Unreleased] 比较链接”。
- 影响：`auto-tag.yml:386-388` 会提示归档分支未推送并给出手工命令，但照着执行仍然静默失败，看不到原因。文件不会被改动，当前 CHANGELOG 有该链接（第 3095 行）。
- 复现：对只有 `[Unreleased]` 与 `[0.1.0]` 段、没有链接行的 CHANGELOG 执行 `bash scripts/finalize_changelog.sh v0.2.0 v0.1.0`。
- 修复方向：给 `:25` 的管道加 `|| true`，由后面的判断报错。

## 存疑

无。

## 已排除

| 怀疑 | 证伪理由 |
|---|---|
| `exposurecheck` 把基线的类型错误当作“包尚不存在”跳过（`exposurecheck/main.go:126-137`） | 单独看确实会跳过，但唯一的调用方先用 apidiff 加载基线，实测基线有类型错误时在那一步就退出 1 |
| `stable-packages.txt` 的行尾注释在两个读取方结果不同 | `coveragecheck` 会去掉行尾注释，`check_api_compat.sh` 不会；当前清单没有行尾注释 |
| `apicheck` 不检查测试文件中的层级违规 | `docs/architecture/IMPORT_LAYERING.md:5` 与 `TestScanChecksTestFilesForFormatLibsOnly` 声明测试文件只查格式库导入 |
| `apicheck` 不报 `var X = constants.Y` 式转发 | 规则与测试只针对常量，重建已迁移的旧名仍会被拦下 |
| `compatcheck` 把 `attr`、`artifacts` 事件判为未知（`postgres.go:161`） | goagent 与三个关联仓库的测试都没有使用 `Attr` 或 `ArtifactDir`；将来使用时会明确报错，不会漏判 |
| `coveragecheck` 接受 `NaN` 门槛 | 只有手工写入 `NaN` 才会出现，仓库门槛测试通过 |
| `verify_doc_examples.py` 误报带标题或含括号的链接 | 实测会误报，但抽查的入口文档没有带标题的链接，且只会多报、不会漏报 |
| `verify_agent_acceptance.py` 的 `splitlines()` 在 U+2028 处切断 JSON | 只读码未实测；即使发生也是解析失败，不会放行 |
| 冷缓存下编译超过 5 秒，编译错误被记为超时 | 用空的 `GOCACHE` 与多个标准库依赖实测，仍记为 FAIL |
| `verify_all_examples.sh` 有失败时仍返回 0 | README 只承诺写结果日志，没有约定退出码 |
| `finalize_changelog.sh` 的临时文件权限为 0600 | git 只记录可执行位，提交结果不受影响 |
| `check_changelog_archive.sh` 缺少 tag 时跳过 | 注释已声明，CI 使用完整历史 |

## 移交

均归 `.github/workflows`，只读码，未复现：

1. `ci.yml` 以 `HEAD^1` 为基线调用 `check_changelog_archive.sh`；一次 push 含多个提交时，只比较最后一个。
2. `auto-tag.yml`：归档分支合并并删除后若重跑该作业，tag 处的 CHANGELOG 仍有未归档条目，可能再次推出同名归档分支。

## 未验证

- 所有复现都在 macOS（arm64）上进行，没有在 Linux 上运行脚本。
- `provider_live.sh`、`hitl_live.py --live`、`memeval` 的真实模型路径，以及 `check_release_commit.sh` 对真实 GitHub 的调用，只读码。
- `compatcheck` 的实库检查只读码并运行单元测试，没有连接数据库。

## 复现文件

目录 `/private/tmp/claude-501/s/187260844782/scratchpad/scripts/`：`rel/`（01、04）、`api/`（02）、`ex/`（03）、`fin/`（05）。均为独立临时仓库或目录，不影响本仓库。
