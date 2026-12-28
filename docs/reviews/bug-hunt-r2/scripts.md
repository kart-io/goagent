# scripts Bug 审核（第二轮）

审核对象：`scripts/` 全部 Go 程序、Shell / Python 脚本与清单文件，基于 `5f8e38a9`（最近 tag `v0.83.0`）。环境：Darwin 25.6.0，go1.27.5 arm64，系统 Bash 3.2 与 BSD grep。

盲审说明：阶段一没有打开第一轮报告、纪要、提交详情或 claude-mem。会话启动时被动看到三条提交标题、README 进度表，以及钩子注入的 claude-mem 历史标题，其中没有 `scripts` 的具体发现，均未采用。

安全说明：脚本只在草稿目录的本地克隆中运行，`origin` 指向草稿目录内的裸仓库；没有访问真实远端，也没有请求模型接口。

## 结论

盲审：P0 0 项，P1 0 项，P2 3 项，P3 3 项；存疑 1 项（不计数）。

最重要的三项：

1. `scripts-r2-01`：文档推荐的 `create_release.sh` 引用了不存在的路径，任何参数都在层级检查处失败，不能完成发布。
2. `scripts-r2-02`：API 兼容门禁只按 HEAD 的稳定包清单过滤。同一 PR 删除清单行，再删包或改签名，门禁仍输出“无不兼容 API 变更”并返回 0。
3. `scripts-r2-03`：没有 `timeout` 命令时，`verify_all_examples.sh` 把所有示例记为通过，包括编译失败的示例。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `scripts/README.md` | 29 | 是 | 作为契约依据 |
| `scripts/create_release.sh` | 190 | 是 | r2-01、r2-04、r2-05、r2-06 |
| `scripts/check_api_compat.sh` | 52 | 是 | r2-02 |
| `scripts/verify_all_examples.sh` | 111 | 是 | r2-03 |
| `scripts/check_coverage.sh` | 14 | 是 | 无发现 |
| `scripts/provider_regression.sh` | 8 | 是 | 无发现 |
| `scripts/provider_live.sh` | 40 | 是 | 无发现（只读，未运行） |
| `scripts/check_changelog_archive.sh` | 46 | 是 | 无发现 |
| `scripts/check_breaking_changelog.sh` | 18 | 是 | 无发现 |
| `scripts/check_release_commit.sh` | 23 | 是 | 无发现 |
| `scripts/verify_imports.sh` | 5 | 是 | 无发现 |
| `scripts/finalize_changelog.sh` | 43 | 是 | 无计数发现，见“已排除” |
| `scripts/stable-packages.txt` | 27 | 是 | 无发现 |
| `scripts/api-exposure.txt` | 11 | 是 | 无发现 |
| `scripts/coverage-gates.txt` | 65 | 是 | 无发现 |
| `scripts/hitl_live.py` | 178 | 是 | 无发现（只读，未运行） |
| `scripts/verify_doc_examples.py` | 69 | 是 | 无计数发现，见“已排除” |
| `scripts/verify_agent_acceptance.py` | 126 | 是 | 无发现 |
| `scripts/test_verify_agent_acceptance.py` | 123 | 是 | 测试 |
| `scripts/apicheck/main.go` | 350 | 是 | 见“存疑” |
| `scripts/apicheck/clock_guard.go` | 156 | 是 | 无发现 |
| `scripts/apicheck/retired_api.go` | 195 | 是 | 无发现 |
| `scripts/apicheck/constants_ownership.go` | 303 | 是 | 无发现 |
| `scripts/exposurecheck/main.go` | 670 | 是 | 与 r2-02 同因，无独立发现 |
| `scripts/coveragecheck/main.go` | 296 | 是 | 无发现 |
| `scripts/compatcheck/main.go` | 408 | 是 | 无计数发现，见“已排除” |
| `scripts/compatcheck/postgres.go` | 192 | 是 | 无发现 |
| `scripts/compatcheck/process_unix.go` | 10 | 是 | 无发现 |
| `scripts/compatcheck/process_other.go` | 9 | 是 | 无发现 |
| `scripts/stabilitysoak/main.go` | 262 | 是 | 无发现 |
| `scripts/stabilitysoak/workload.go` | 184 | 是 | 无发现 |
| `scripts/stabilitysoak/status.go` | 99 | 是 | 无发现 |
| `scripts/memeval/main.go` | 320 | 是 | 无发现 |
| `scripts/exposurecheck/go.mod` | 10 | 是 | 无发现 |
| `scripts/exposurecheck/go.sum` | 8 | 否 | 校验和清单，未逐行读 |

测试文件：`changelogcheck` 下四个 `_test.go` 已通读；`apicheck/main_test.go` 只读了相关片段；`apicheck` 其余测试、`exposurecheck`、`compatcheck`、`coveragecheck`、`memeval` 只查了用例名称，`stabilitysoak/main_test.go` 未读。

基线测试（通过）：

```bash
cd /Users/costalong/code/go/src/github.com/kart-io/goagent
GOWORK=off go test ./scripts/apicheck/ ./scripts/coveragecheck/ ./scripts/changelogcheck/
(cd scripts/exposurecheck && GOWORK=off go test ./...)
```

## 发现

以下 `D` 均指草稿目录 `/private/tmp/claude-501/s/907756126884/scratchpad/r2/scripts`。`$D/env.sh` 只固定 Go 工具链并把 `GOPROXY` 指向本机模块缓存。

### scripts-r2-01 `create_release.sh` 引用不存在的路径，发布流程必然失败

- 严重程度：P2。文档推荐的入口完全不可用；但它在打标签前失败，且自动打标签流程不依赖它，所以不定 P1。
- 证据级别：已复现
- 位置：`scripts/create_release.sh:4`、`scripts/create_release.sh:115`；使用说明在 `.github/workflows/README.md:340` 与 `scripts/README.md:27`
- 触发条件：以任何合法参数运行，且测试通过或选择忽略测试失败。
- 实际：第 4 行切到仓库根目录，第 115 行执行 `./verify_imports.sh`，而文件在 `scripts/verify_imports.sh`。输出被丢弃，用户只看到“Import layering verification failed”，退出码 1。
- 预期：层级检查通过时继续发布。

```bash
bash $D/release_repro.sh $D
```

```text
== 前提：层级检查本身通过
imports: 0 findings
verify_imports exit=0
ls: verify_imports.sh: No such file or directory
== 1 原脚本（非 main 分支答 y）
✓ All tests passed
ℹ Verifying import layering...
✗ Import layering verification failed
exit=1
```

（`make` 用返回 0 的替身，跳过耗时的全量测试。）

- 修复方向：改为 `./scripts/verify_imports.sh`，失败时保留原始输出。应与 r2-04 至 r2-06 一起修，因为这三项目前被本项挡住。

### scripts-r2-02 从稳定包清单删行后，兼容门禁漏报删包与改签名

- 严重程度：P2。门禁输出明确的错误结论；但必须在同一 PR 修改清单，评审时可见，所以不定 P1。
- 证据级别：已复现
- 位置：`scripts/check_api_compat.sh:11`、`:21-30`；`scripts/exposurecheck/main.go` 的 `run` 用同一份 HEAD 清单加载基线
- 触发条件：PR 从 `stable-packages.txt` 删除一个包，同时删除该包或做不兼容修改，且没有加 `breaking-change` 标签。
- 实际：两处原因。
  1. 过滤只用 HEAD 清单，基线版本中的稳定包一旦被移出就不再检查。
  2. apidiff 对整包删除输出 `- package <完整路径>: removed`，而 awk 只处理以 `- ./` 开头的行，因此即使清单正确也认不出整包删除。
- 预期：`docs/API_STABILITY.md` 的“Enforcement”写明稳定包有不兼容变更时失败，由 `breaking-change` 标签转为报告。清单头部只要求增删条目写 CHANGELOG，没有说可以绕过该检查。

```bash
bash $D/api_removed.sh $D/repo tools/spill
bash $D/api_demoted.sh $D/repo
```

```text
# 删除 tools/spill 整包与清单行
稳定包相对 v0.83.0 无不兼容 API 变更。
check_api_compat exit=0
--- apidiff 原始不兼容输出（package 行）：
- package github.com/kart-io/goagent/tools/spill: removed

# 同一签名变更，两种清单
== 清单保留
- ./tools/spill.New: changed from func(string, int) (*Store, error) to func(string, int, ...bool) (*Store, error)
exit=1
== 同一 PR 删除清单行
稳定包相对 v0.83.0 无不兼容 API 变更。
exit=0
```

反证检查：只删包、保留清单行时，`exposurecheck` 加载 HEAD 失败，门禁会失败（提示误指暴露登记表）；`scripts/changelogcheck` 只核对 CODEOWNERS 与清单一致，不要求标签。

- 修复方向：过滤清单取基线与 HEAD 的并集，`exposurecheck` 加载基线时用基线清单；awk 增加对 `- package <路径>: removed` 的处理；清单行被删除本身也应报为不兼容。

### scripts-r2-03 缺少 `timeout` 时，`verify_all_examples.sh` 把编译失败记为通过

- 严重程度：P2
- 证据级别：已复现
- 位置：`scripts/verify_all_examples.sh:60`（`timeout` 调用）及其后的配置错误匹配分支
- 触发条件：系统没有 `timeout`。macOS 自带工具不含它，需要另装 coreutils。
- 实际：Shell 返回 127 和 `timeout: command not found`；输出命中配置错误正则中的 `not found`，被计入 `PASSED`。示例从未运行。
- 预期：`scripts/README.md:29` 说明脚本逐个运行示例。缺少依赖时应报错，不能给出通过数。

```bash
bash $D/examples_repro.sh $D
```

```text
== 有 timeout：/opt/homebrew/bin/timeout
Passed: 1
Failed: 2
| `examples/broken/main.go` | ❌ FAIL | Compilation/Runtime Error |
== 无 timeout（macOS 自带工具）
Passed: 3
Failed: 0
| `examples/broken/main.go` | ⚠️ CONFIG | Runtime config required |
scripts/verify_all_examples.sh: line 60: timeout: command not found
```

- 修复方向：开头检查 `timeout` / `gtimeout`，缺失即失败；配置错误正则去掉宽泛的 `not found`。

### scripts-r2-04 macOS 上预发布序号总是算成 1

- 严重程度：P3（目前被 r2-01 挡住）
- 证据级别：已复现
- 位置：`scripts/create_release.sh:63-64`
- 触发条件：使用 BSD grep，且该版本已有预发布标签。
- 实际：BSD grep 不支持 `-P`；管道末端的 `head` 返回 0，`set -e` 不生效，序号为空后加 1 得到 1。已有 `rc.1` 至 `rc.3` 时仍算出 `rc.1`，随后被“标签已存在”检查拒绝。
- 预期：得到 `rc.4`。

```text
# 已有 v9.9.9-rc.1、rc.2、rc.3
grep: invalid option -- P
Preparing to create tag: v9.9.9-rc.1
```

命令见 `release_repro.sh` 第 2 段。

- 修复方向：用参数展开 `${EXISTING_TAGS##*.}` 取序号。

### scripts-r2-05 发布前检查认错主分支，并放行未推送的提交

- 严重程度：P3（目前被 r2-01 挡住）
- 证据级别：已复现（仅修正 r2-01 的路径后）
- 位置：`scripts/create_release.sh:77`、`:96-98`
- 触发条件：在仓库实际主分支 `master` 上发布；本地有未推送提交。
- 实际：脚本要求 `main`，所以正确的 `master` 每次都告警，确认提示失去区分作用。`git pull` 在本地领先时成功，脚本输出“Up to date with origin”，随后把指向未推送提交的标签推到远端。
- 预期：`release.yml` 的 `check_release_commit.sh` 要求提交在 `origin/master` 上且 CI 成功。该门禁会拦住 Release，但已推送的 `v*` 标签按工作流文档不能删除，这个版本号就作废了。

```bash
bash $D/release_unpushed.sh $D   # 须先跑 release_repro.sh
```

```text
本地领先远端：1 个提交
⚠ Not on main branch (current: master)
✓ Up to date with origin
✓ Tag pushed to origin
exit=0
远端 master=5f8e38a9 远端标签指向=5817d240
```

- 修复方向：分支名改为 `master`；拉取后要求 `HEAD` 等于 `origin/master`，或直接复用 `check_release_commit.sh`。

### scripts-r2-06 推送标签失败后重跑被本地标签挡住

- 严重程度：P3（目前被 r2-01 挡住）
- 证据级别：已复现（仅修正 r2-01 的路径后）
- 位置：`scripts/create_release.sh:137-140`、`:165-172`
- 触发条件：`git tag` 成功而 `git push` 因网络或权限失败，之后重跑。
- 实际：本地标签残留；远端恢复后重跑报“Tag v9.9.7 already exists”，远端实际没有该标签，脚本也不给恢复方法。
- 预期：能续推，或在推送失败时清理本次创建的本地标签。

```text
! [remote rejected] v9.9.7 -> v9.9.7 (pre-receive hook declined)
exit=1
-- 远端恢复后重跑
✗ Tag v9.9.7 already exists
exit=1
```

命令见 `release_repro.sh` 第 4 段。

- 修复方向：推送失败时删除本次新建的本地标签，或检测到“本地有、远端无、指向 HEAD”时直接续推。

## 存疑

- `apicheck` 对测试文件的导入规则是否漏扫。`scripts/apicheck/main.go` 的 `scan` 对 `_test.go` 只运行 `formatFindings`，而 `forbidden` 中 harness、contrib、pgx、management 等规则没有排除测试文件，`main_test.go` 还直接用测试文件名调用 `forbidden`。但 `TestScanChecksTestFilesForFormatLibsOnly` 的注释写明“分层规则仍只约束非测试代码”，更像有意取舍。缺少的证据：维护者是否要求 contrib / pgx 禁令覆盖测试。最短验证：确认意图后，在 `scan` 夹具中加一个导入 `github.com/jackc/pgx/v5` 的测试文件。

## 已排除

- `verify_all_examples.sh` 有失败仍返回 0：`scripts/README.md:29` 只承诺写出结果日志，没有 CI 或 Makefile 把它当门禁。
- `verify_all_examples.sh` 按空白拆分路径：`examples/` 下没有含空格的 Go 文件，当前不可达。
- `create_release.sh` 从管道输入时，说明部分的 `cat` 读完全部输入，最后的确认读到 EOF 后以 1 退出：脚本定位为交互工具，且在打标签前失败。
- `exposurecheck` 的 `allowMissing` 吞掉基线加载错误：同一脚本先由 apidiff 加载整个基线模块，基线损坏时已经失败。
- apidiff 把嵌入类型的方法变更记在被嵌入类型所在包名下，会被 awk 过滤：删除嵌入字段会另报稳定包字段变更；可达的模块内实验类型由 `exposurecheck` 登记和比较。
- 稳定包清单为空时放行：`grep -v` 无输出返回 1，在 `pipefail` 下脚本失败。
- 稳定包清单行尾注释使 awk 匹配失败：当前清单没有这种行，不可达。
- `coveragecheck` 的 `-` 门槛在目标没有数据时通过：无可执行语句的包本来就没有数据，与 `coverage-gates.txt` 中 `constants` 的用途一致。
- `compatcheck` 对零测试模块判通过：报告记录通过数与跳过项，实库模式另有场景清单校验，没有文档要求最少测试数。
- `stabilitysoak` 把休眠时间算入运行时长：时长用单调时钟，并有采样间隔检查。
- `finalize_changelog.sh` 失败时残留 `mktemp` 文件，成功后工作区文件权限变为 0600：Git 只记录可执行位，调用方是一次性 CI 环境，无可见后果。
- `hitl_live.py` 超时只终止直接子进程：运行的是预先编译的二进制，不是 `go run`；密钥经环境变量传入，日志写盘前已脱敏。
- `verify_doc_examples.py` 找不到示例时返回 0：输出会写明编译数量，文档没有承诺最少数量。
- `memeval` 只在全部完成后写结果：属于增强建议，不计。

## 移交

无。

## 与第一轮对比

以下在盲审结果写入后完成。上文的盲审发现与存疑没有改动，修正只记在本节。

| 第一轮编号 | 第二轮编号 | 归类 | 核实依据 |
|---|---|---|---|
| scripts-01（P2） | scripts-r2-01（P2） | 两轮一致 | `create_release.sh:115` 指向仓库根目录下不存在的文件，本轮用真实层级检查复现。取 P2：打标签前失败，自动发版不受影响 |
| scripts-02（P2） | scripts-r2-02（P2） | 两轮一致 | 整包删除与“保留包但移出清单”两种情况都复现为退出 0。取 P2：清单改动在评审中可见。`docs/design/V1_API_CONTRACTION_PLAN.md:274` 预期过滤后能看到整包删除，进一步支持成立 |
| scripts-03（P2） | scripts-r2-03（P2） | 两轮一致 | 缺 `timeout` 的情况两轮一致。第一轮还指出有 `timeout` 时，含 `not found` 的 panic 也计入通过；盲审未单独列出该分支，本轮补测成立（输出见下）。取 P2 |
| scripts-04（P3） | scripts-r2-04（P3） | 两轮一致 | BSD grep 不支持 `-P`，已有 rc.1 至 rc.3 时算出 rc.1。取 P3：随后被“标签已存在”拦下，不会打错标签 |
| scripts-05（P3） | 无 | 第一轮独有·成立 | 本轮复现：缺少 `[Unreleased]` 比较链接时，`finalize_changelog.sh:25` 的赋值在 `pipefail` 下失败并退出 1，无任何输出，`:26-29` 的提示执行不到。维持 P3：不改文件，当前 CHANGELOG 有该链接 |
| 无 | scripts-r2-05（P3） | 第二轮新增 | 第一轮只在 scripts-01 的修复方向中提到 `main` 判断，没有单独编号，也没有提到放行未推送提交 |
| 无 | scripts-r2-06（P3） | 第二轮新增 | 第一轮未提及 |

补充复现命令与输出：

```bash
bash $D/phase2.sh $D
```

```text
== 05 缺比较链接
exit=1
== 03 panic 含 not found
Passed: 1
Failed: 0
| `examples/p/main.go` | ⚠️ CONFIG | Runtime config required |
panic: 订单 not found
```

对比后的数量：P0 0 项，P1 0 项，P2 3 项，P3 4 项（盲审 3 项加第一轮的 scripts-05）；没有被否定或未定的第一轮发现。

第一轮存疑项：无，因此没有需要给出结论的条目。

本轮存疑的结论：`apicheck` 对测试文件的规则属于有意取舍。`docs/architecture/IMPORT_LAYERING.md:5` 写明“测试文件只检查格式库导入”，该项转为排除。

新增两项的查重：`docs/reviews/BUG_HUNT_REPORT.md` 与 `GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md` 没有相同条目；`doc/项目纪要-costa.md:28` 笼统记有“`scripts/create_release.sh` 过时”，归在“待修”，没有具体故障，也不是推迟或取舍，因此保留。r2-05、r2-06 与该条目及 scripts-01 相关，适合一并处理：修好脚本，或删除脚本和两处文档入口。

## 复现文件

均在 `/private/tmp/claude-501/s/907756126884/scratchpad/r2/scripts/`，依赖同目录的 `env.sh` 与本地克隆 `repo/`：

- `release_repro.sh`：r2-01、r2-04、r2-06
- `release_unpushed.sh`：r2-05，须先运行 `release_repro.sh`
- `api_removed.sh`、`api_demoted.sh`：r2-02
- `examples_repro.sh`：r2-03
- `phase2.sh`：第一轮 scripts-03 的 panic 分支与 scripts-05

全部在 macOS 上运行，没有在 Linux 上验证。

## 主会话复核

- 结论：成立 7 条（P2×3、P3×4），存疑 0。两轮一致 4、第一轮独有成立 1、否定 0、新增 2。
- 重跑：六个复现脚本先读过再执行，输出与报告一致。推送只发往草稿目录内的假远端，没有触及真实仓库。
- 源码核对：`create_release.sh:115` 的路径、`:64` 的 `grep -oP`、`:77` 的 `main`、`:96-98` 拉取后不比较远端、打标签与推送之间没有回滚；`check_api_compat.sh` 只用 HEAD 清单且 awk 只认 `- ./` 开头的行；`verify_all_examples.sh` 的配置错误正则含 `not found`，且先于 `panic` 判断。
- scripts-r2-04、r2-05、r2-06 目前被 r2-01 挡在后面，要一起修，否则修好路径后才暴露。
- 全部在 macOS 上运行，没有在 Linux 上验证。
