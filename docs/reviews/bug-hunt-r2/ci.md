# .github 与 Makefile Bug 审核（第二轮）

## 结论

- 盲审：P0 0、P1 1、P2 2、P3 12，共 15 条；存疑 1 条。证据级别见各条。
- 对比后：15 条全部保留，无降级。其中第二轮新增 12 条；与已有记录重合 3 条（13 与第一轮移交项一致，02、15 部分已有记录）。第一轮独有 1 条，机制成立但几乎无影响，不计数。
- 最重要的三条：
  1. `ci-r2-01`：推送文档支持的预发布 tag 后，下一次自动发版会直接发出未经指定的正式版（`v1.0.0-rc.1` 之后合入一个 `fix:` 即发 `v1.0.1`）。
  2. `ci-r2-02`：破坏性变更可以按 patch 版本自动发布，历史上已发生两次。
  3. `ci-r2-03`：重跑打 tag 前失败的作业，会在更高版本之后发布更低的版本。

审核方式：全部 workflow 与 Makefile 静态通读；从 yml 原样取出步骤脚本，在临时 git 仓库中运行（`gh` 为桩）；对 GitHub 只做 `gh` 只读查询。未触发任何 workflow、未打真实 tag、未推送、未改仓库设置。

盲审纪律说明（如实记录）：

- 核对历史版本时看到了 `git log` 的提交标题与个别提交正文，属于规程禁止的提交记录。`ci-r2-02` 的历史实例来自其中，机制本身由 workflow 代码得出。
- 读规程时看到了 README 进度表里其他目录的数量。
- 会话压缩后，钩子自动注入了一批 claude-mem 历史标题，其中提到 PR #82（清理废弃 tag 的说明）、必过检查与 tag 保护规则。注入发生在候选发现全部形成之后，未据此增删发现，也未调用 claude-mem。
- 未看第一轮报告与项目纪要。

复现脚本放在 `/private/tmp/claude-501/s/907756126884/scratchpad/r2/ci/`，均可直接运行，只写临时目录。草稿目录可能被系统清理，关键命令与输出已摘入正文。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `.github/workflows/auto-tag.yml` | 423 | 是 | 01、02、03、04、05、06、07、14 |
| `.github/workflows/release.yml` | 139 | 是 | 08，并涉及 15 |
| `.github/workflows/nightly.yml` | 183 | 是 | 09、10 |
| `.github/workflows/ci.yml` | 201 | 是 | 13 |
| `.github/workflows/pr.yml` | 73 | 是 | 无 |
| `.github/workflows/provider-contracts.yml` | 27 | 是 | 无 |
| `.github/workflows/provider-live.yml` | 46 | 是 | 无 |
| `.github/workflows/README.md` | 396 | 是 | 15 |
| `.github/RELEASE.md` | 295 | 是 | 15 |
| `.github/CODEOWNERS` | 29 | 是 | 无 |
| `.github/pull_request_template.md` | 11 | 是 | 无 |
| `.github/ISSUE_TEMPLATE/bug_report.yml` | 31 | 是 | 无 |
| `.github/ISSUE_TEMPLATE/feature_request.yml` | 21 | 是 | 无 |
| `.github/ISSUE_TEMPLATE/config.yml` | 5 | 是 | 无 |
| `Makefile` | 265 | 是 | 11、12 |

## 发现

01、03、05、07、14 及 04 的一部分由同一个脚本复现：

```bash
bash /private/tmp/claude-501/s/907756126884/scratchpad/r2/ci/repro_autotag.sh
```

### ci-r2-01 预发布 tag 之后，自动发版跳过正式版并绕过“v1 须手动指定”（P1，已复现）

- 位置：`.github/workflows/auto-tag.yml:142`（`git describe` 不排除预发布）、`:227`（截掉 `-rc.1` 后照常递增）、`:230-234`（v1 保护只看 `major = 0`）、`:105`（`git tag --contains` 把预发布 tag 当成已发版）。
- 触发条件：按 `.github/workflows/README.md:99-100` 或 `.github/RELEASE.md:84-85` 在 master 上推送预发布 tag，之后合入任一 `fix:` 或 `feat:`。
- 实际：
  - `v1.0.0-rc.1` 之后合入 `fix:`，自动发布正式版 `v1.0.1`，`v1.0.0` 从未发布，也没有人手动指定过 major。
  - `v0.84.0-rc.1` 之后合入 `fix:`，发布 `v0.84.1`，跳过 `v0.84.0`。
  - 想用手动派发把候选版本所在提交转正也不行，gate 判为“已发版”并跳过。
- 预期：预发布不作为升版基线，也不算已发版；进入 v1 只能手动指定（`:230` 注释）。
- 为何定 P1：触发步骤是文档给出的正常流程，结果是版本错误且已被模块代理缓存的正式版，无法撤回。目前仓库没有预发布 tag，尚未发生。
- 输出：

```text
 v1.0.0-rc.1 已推送，手动派发 minor 想把同一提交转正：
::notice::提交 ca396be7 已被 tag v1.0.0-rc.1 包含，无需重复发版。
  gate rc=0 proceed=false
 之后合入一个 fix:
  gate rc=0 proceed=true
  latest=v1.0.0-rc.1 bump=patch manual= -> new_tag=v1.0.1 rc=0
 （v0.84.0-rc.1 同样操作）
  latest=v0.84.0-rc.1 bump=patch manual= -> new_tag=v0.84.1 rc=0
```

- 修复方向：`describe` 与 `--contains` 都只认 `vX.Y.Z` 形式的正式 tag，预发布 tag 不参与基线。

### ci-r2-02 破坏性变更会按 patch 版本自动发布（P2，已确认）

- 位置：`.github/workflows/auto-tag.yml:172-183`。升版类型只看提交标题的 `!` 与正文行首的 `BREAKING CHANGE:`，不看 PR 的 `breaking-change` 标签，也不看 CHANGELOG 的“破坏性变更”标题；`pr.yml` 只检查标签与 CHANGELOG 相符，不检查提交标题。
- 触发条件：PR 带标签并写了 CHANGELOG，标题却是 `fix(x):` 或 `refactor(x):`。所有现有门禁都通过。
- 实际与预期：`docs/API_STABILITY.md:26` 承诺实验性包只在 minor 版本变更，实际会以 patch 发出。历史实例：

| 版本 | 提交 | 破坏性变更 |
|---|---|---|
| v0.60.0 → v0.60.1 | `9ce93365 fix(management): …` | CHANGELOG 新增“破坏性变更：远程入口要求配置任务预算” |
| v0.72.1 → v0.72.2 | `fb634e7a refactor(boundary): …` | CHANGELOG“破坏性变更（实验性包）：`workflow/refund` 迁出” |

- 核对命令：

```bash
cd /Users/costalong/code/go/src/github.com/kart-io/goagent
git diff v0.60.0 v0.60.1 -- CHANGELOG.md | grep '^+.*破坏'
git show v0.72.2:CHANGELOG.md | grep -m1 '破坏性变更'
```

- 修复方向：升版时若 `[Unreleased]` 含“破坏性变更”标题，至少按 minor 升；或在 PR 检查中要求标签与标题的 `!` 一致。

### ci-r2-03 重跑打 tag 前失败的作业，会在更高版本之后发布更低版本（P2，已复现）

- 位置：`.github/workflows/auto-tag.yml:139-142`，注释假定“这里已有 tag 才是重跑”。gate 的判断（`:88`、`:105`）只在首次运行时做，“Re-run failed jobs”沿用当时的 `proceed=true` 与 sha。
- 触发条件：提交甲的 `auto-tag` 作业在推 tag 前瞬时失败；随后乙合入并发布 `v0.84.0`（已含甲）；维护者对甲的运行点“Re-run failed jobs”。`.github/workflows/README.md:356` 建议瞬时失败时这样做。
- 实际：甲被打成 `v0.83.1` 并派发发布，时间晚于 `v0.84.0`，内容重复。预期：甲已被 `v0.84.0` 包含，应跳过。
- 输出：

```text
[B] 只重跑失败作业不再经过 gate，旧提交在新版本之后打出更低的版本
  gate rc=0 proceed=true
  （甲的 auto-tag 作业在打 tag 前瞬时失败；随后乙合入并发版）
  tag --contains 甲: v0.84.0
  latest=v0.83.0 bump=patch manual= -> new_tag=v0.83.1 rc=0
```

- 修复方向：打 tag 前在 `auto-tag` 作业内再查一次是否已被正式 tag 包含。

### ci-r2-04 排队运行被顶替并非无害，最新提交可能不发版（P3，已确认）

- 位置：`.github/workflows/auto-tag.yml:29-33`（注释称“每次运行都重新取 master 最新提交判断”）、`:85-90`（实际只判断触发它的 sha，不等于最新提交就跳过）。
- 触发条件：一个 auto-tag 正在运行，最新提交乙的运行在排队；此时旧提交甲的 CI 才完成（或被重跑），甲的运行进入同一并发组并顶替乙。并发组在工作流级生效，早于 job 的 `if`，所以本应被 `if` 排除的运行也能顶替。
- 实际：乙的运行被取消，甲因不是最新提交而跳过，乙不会自动发版，直到下一次 push 或手动派发。排队中的手动派发同样会被顶替。预期见注释与 README“no change is lost”。
- 证据边界：甲运行的跳过已由脚本 `[E]` 复现（`gate rc=0 proceed=false`）；“同组只保留一个排队运行”取自 GitHub 文档语义，未在线演示。单次运行只有 25–50 秒，历史上没有 cancelled 记录。
- 修复方向：gate 放在并发组之外，只让 `auto-tag` 作业占用并发组。

### ci-r2-05 手动派发的 CI 检查缺少分支条件，会留下无法发布的 tag（P3，已复现）

- 位置：`.github/workflows/auto-tag.yml:100` 的查询没有 `branch=master`；`release.yml` 调用的 `scripts/check_release_commit.sh` 要求 `branch=master`。`.github/workflows/README.md` 的说明也是“master 上 CI 通过的 push”。
- 触发条件：某提交只在 `develop` 上跑过 CI（`ci.yml` 监听该分支），合并进 master 后以 `sha` 手动派发。
- 实际：gate 放行并推 tag，随后 release 拒绝，留下没有 Release 的正式 tag。预期：打 tag 前就拒绝。目前远端没有 `develop` 分支。
- 输出：

```text
[C] 手动派发 develop 上跑过 CI 的提交
  gate rc=0 proceed=true
  latest=v0.83.0 bump=patch manual= -> new_tag=v0.83.1 rc=0
::error::v0.83.1 指向的提交 … 没有 CI 通过的 push 运行，拒绝发布…
  release.yml gate rc=1
```

- 修复方向：查询补上 `branch=master`，或直接复用 `check_release_commit.sh`。

### ci-r2-06 v1 之后自动升到 v2.0.0，产出 go 工具无法使用的版本（P3，已复现）

- 位置：`.github/workflows/auto-tag.yml` 的“Calculate new version”步骤（`:230-234` 仅限制 0.x），`.github/workflows/README.md:40` 也写明 v1.0.0 → v2.0.0。
- 触发条件：进入 v1 后合入 `feat!:`，而模块路径没有改成 `/v2`。
- 实际：自动推送 `v2.0.0`，但 `go get` 拒绝；`release.yml:135-139` 的代理步骤是 `continue-on-error`，发布仍显示成功。预期：`docs/API_STABILITY.md:38` 要求破坏性版本使用 `/v2`。当前为 0.x，尚不可达，故定 P3。
- 复现与输出：

```text
$ bash /private/tmp/claude-501/s/907756126884/scratchpad/r2/ci/repro_v2_module.sh
New version: v2.0.0
$ go get github.com/kart-io/goagent@v1.4.0
rc=0
$ go get github.com/kart-io/goagent@v2.0.0
go: github.com/kart-io/goagent@v2.0.0: invalid version: module contains a go.mod file, so module path must match major version ("github.com/kart-io/goagent/v2")
rc=1
```

- 修复方向：主版本 ≥2 时核对 `go.mod` 路径后缀，不符就报错停下。

### ci-r2-07 tag 说明丢失全部标题（P3，已复现）

- 位置：`.github/workflows/auto-tag.yml:334`。`git tag -F` 默认清理以 `#` 开头的行，而说明内容是 Markdown。
- 触发条件：每次自动发版。
- 实际：`# Release Notes`、`## Features` 等标题全部消失，只剩条目和无从归类的 `_No new features_`。预期：保留生成的内容。
- 输出：`changelog.md 标题数: 7；tag 说明标题数: 0`。真实仓库可用 `git cat-file tag v0.83.0` 核对。
- 修复方向：加 `--cleanup=whitespace`。

### ci-r2-08 Release 正文把代码中的泛型调用改写成链接（P3，已复现）

- 位置：`.github/workflows/release.yml:120`，正则匹配任意 `](相对路径)`，不区分行内代码。
- 触发条件：版本说明中出现 `` `X[S](arg)` `` 或 `` `m[k](a)` ``。
- 实际：代码文本被破坏。已发布的 v0.68.0 正文中有两处。预期：只改写真正的 Markdown 链接。
- 复现与输出：

```text
$ bash /private/tmp/claude-501/s/907756126884/scratchpad/r2/ci/repro_notes_links.sh
| `builder.NewAgentBuilder[S](https://github.com/kart-io/goagent/blob/v9.9.9/client)` | 见 [迁移](…/docs/a.md) |

$ gh release view v0.68.0 -R kart-io/goagent --json body --jq .body   # 节选
`builder.NewAgentBuilder[S](https://github.com/kart-io/goagent/blob/v0.68.0/client)`
`execution.ConfigureBuilder[S](https://github.com/kart-io/goagent/blob/v0.68.0/b, scope, id)`
```

- 修复方向：改写时跳过反引号内的内容。

### ci-r2-09 nightly 重跑失败测试时，会在全部包中重跑同名测试（P3，已复现）

- 位置：`.github/workflows/nightly.yml:55`。`--` 之后多了一个 `./...`；`--packages` 已指定包列表。
- 触发条件：任一测试首次失败触发重跑。
- 实际：重跑命令是 `go test -test.run=^TestRun$ … ./... x/a`，其他包里已通过的同名测试再次执行，并重新编译全部测试包。预期：注释写明只重试失败的测试。
- 复现与输出（gotestsum v1.13.0，与 workflow 相同）：

```text
$ bash /private/tmp/claude-501/s/907756126884/scratchpad/r2/ci/repro_rerun.sh
尾随参数='./...' rc=0 未失败的 b.TestRun 执行次数=2
exec: [go test -json -test.run=^TestRun$ -timeout 30m -parallel 4 -count 1 ./... x/a]
尾随参数='' rc=0 未失败的 b.TestRun 执行次数=1
exec: [go test -json -test.run=^TestRun$ -timeout 30m -parallel 4 -count 1 x/a]
```

- 修复方向：删除尾部的 `./...`。

### ci-r2-10 在任意分支手动运行 nightly，会关闭 master 的失败 issue（P3，已确认）

- 位置：`.github/workflows/nightly.yml:6`（`workflow_dispatch` 不限分支）→ `:150-183`（`success()` 即关闭所有带 `nightly-failure` 标签的 issue）。中间没有分支判断。
- 触发条件：nightly 在 master 失败并开了 issue；有人在修复分支上手动运行验证。
- 实际：分支通过即关闭 issue 并留言“问题已修复”，而 master 仍然失败。反过来，分支上失败也会以 nightly 名义开或更新 issue（`:108-148`）。预期：该 issue 反映 master 的每日构建。
- 修复方向：开、关 issue 的步骤限定 `github.ref == 'refs/heads/master'`。

### ci-r2-11 Makefile 使用 `&>`，在 `/bin/sh` 为 dash 的系统上判断恒为真（P3，已复现）

- 位置：`Makefile` 的 `mock`（`command -v mockgen &> /dev/null`）与 `security`（`! command -v gosec &> /dev/null`）；文件未设置 `SHELL`。
- 触发条件：在 Debian、Ubuntu 上运行 `make mock` 或 `make security`。dash 把 `&>` 解析为后台运行加清空重定向。
- 实际：没装 mockgen 也不提示安装，直接执行 `go generate`；gosec 已安装仍每次报“not found”并联网重装。
- 复现与输出：

```text
$ bash /private/tmp/claude-501/s/907756126884/scratchpad/r2/ci/repro_make_dash.sh
== mock，PATH 中没有 mockgen，SHELL=/bin/dash
[桩 go] generate ./...
== mock，PATH 中没有 mockgen，SHELL=/bin/bash
mockgen not found. Install with: …
== security，gosec 已安装，SHELL=/bin/dash
gosec not found. Installing...
[桩 go] install github.com/securego/gosec/v2/cmd/gosec@v2.30.0
== security，gosec 已安装，SHELL=/bin/bash
[桩 gosec] ./...
```

- 修复方向：改为 `>/dev/null 2>&1`。

### ci-r2-12 固定的 lint 工具版本不生效（P3，已复现）

- 位置：`Makefile:16-18` 称“版本固定，与 CI 一致”；`:158`、`:169` 只比较主版本是否为 2，`security` 只看 gosec 是否存在。
- 触发条件：本机已有任意 v2.x 的 golangci-lint。
- 实际：沿用旧版本且不提示，本地与 CI 结果可以不同。本机现装的正是 2.16.0，而固定值是 v2.15.0。
- 输出：`== lint，已装 2.0.1，固定版本 v2.15.0` 之后直接执行 `[桩 golangci-lint 2.0.1] run ./...`（脚本同 11）。
- 修复方向：比较完整版本号。

### ci-r2-13 一次推送多个提交时，归档检查漏掉前面的提交（P3，已复现）

- 位置：`.github/workflows/ci.yml:159`，固定以 `HEAD^1` 为基线。
- 触发条件：rebase 合并多提交 PR，或直接推送多个提交，且新增版本段的不是最后一个提交。仓库允许 rebase 合并。
- 实际：误并入已发布段落的条目不会被发现，之后的推送也不再检查该段（`.github/workflows/README.md:259`）。预期：README 写明 master 推送会检查本次变更新增的版本段。PR 阶段的检查使用合并提交，不受影响；漏检的是合并后的那一次。
- 复现与输出：

```text
$ bash /private/tmp/claude-501/s/907756126884/scratchpad/r2/ci/repro_archive_push.sh
基线 HEAD^1（ci.yml 现状）:
rc=0
基线 push 之前的提交:
rc=1
```

- 修复方向：push 事件用 `github.event.before` 作基线。

### ci-r2-14 发版汇总的 Bump Type 与实际升版不符（P3，已复现）

- 位置：`.github/workflows/auto-tag.yml:396`，取自动推断值，不取手动指定值，也不取 0.x 下降级后的值。
- 触发条件：手动指定升版类型，或 0.x 阶段合入 `feat!:`。
- 实际：手动选 minor、提交只有 `fix:` 时，tag 为 `v0.84.0`，汇总写 `patch`；0.x 的 `feat!:` 按 minor 升版，汇总写 `major`。
- 输出：`latest=v0.83.0 bump=patch manual=minor -> new_tag=v0.84.0`，汇总取值为 `patch`。
- 修复方向：由计算步骤输出最终类型供汇总使用。

### ci-r2-15 发版与工作流文档的多处说明与实际不符（P3，已确认）

| 位置 | 文档说法 | 实际 |
|---|---|---|
| `.github/RELEASE.md:95-103`、`.github/workflows/README.md:70-75` | 发布多平台二进制与 SHA256 | `release.yml` 没有构建或校验和步骤；v0.83.0 的 Release 附件数为 0 |
| `.github/RELEASE.md:59-60` | `git checkout main` | 默认分支是 `master`，没有 `main` |
| `.github/workflows/README.md:321`、`:373` | `./verify_imports.sh` | 根目录没有该文件，实际在 `scripts/` |
| `.github/workflows/README.md:141` | nightly 上传 coverage | nightly 不生成覆盖率 |
| `.github/RELEASE.md:169` | 支持最近 3 个 Go 主版本 | `go.mod` 要求 1.27.0，且 CI 只测一个版本 |

- 修复方向：改文档。

## 存疑

1. **fork 的运行也能顶替排队中的发版**：`auto-tag.yml` 的 `workflow_run` 按来源分支名 `master` 过滤，fork 从自己的 `master` 开 PR 时应能触发，并在 `if` 之前占用并发组。缺少的证据是线上事件记录。最短验证：在一次性测试仓库里从 fork 的 `master` 开 PR，看是否出现被跳过的 auto-tag 运行。成立则扩大 04 的触发面。

## 已排除

- **覆盖率评论不分页导致重复评论**（`ci.yml:107-112`）：默认按创建时间升序取 30 条，机器人评论在 PR 首次 CI 后即出现，正常落在第一页；不构成实际触发场景。
- **独立子模块不被 gosec、golangci-lint、govulncheck 扫描**：事实成立（gosec 日志中三个子模块的“Checking file”为 0），但文档没有承诺覆盖；三个子模块均有测试门禁（`ci.yml:60-66`），本地对它们运行 golangci-lint 均为 0 issues。
- **表达式注入与令牌权限**：用户可控内容均经 `env` 传入脚本；写权限只授予需要的作业。
- **`go list -m …@tag` 在主模块内必然失败**：发布日志显示执行成功。
- **跨平台构建损坏**：`make build-windows`、`build-darwin`、`build-linux` 均返回 0。
- **`make clean` 删除已跟踪文件**：`coverage/` 没有已跟踪文件。
- **`test-docker` 空跑**：nightly 日志中 `TestDockerExecutor` 系列有实际 PASS。
- **CODEOWNERS 指向无效账号**：只读接口返回 errors 为 0。
- **文档写明的取舍**：重跑通过不变红；非约定式提交不发版；provider-contracts 不参与发版门禁；API 兼容基线取最近 tag；版本已存在时报错。

## 移交

以下属于 `scripts` 目录，不计入本报告：

- `scripts/create_release.sh:77` 要求在 `main` 分支，本仓库是 `master`。
- `scripts/create_release.sh:115` 调用不存在的 `./verify_imports.sh`。
- `scripts/create_release.sh:63` 使用 `grep -oP`，macOS 自带的 grep 不支持。

## 与第一轮对比

第一轮没有单独审核本部分（`docs/reviews/BUG_HUNT_REPORT.md:34`），只有 `docs/reviews/bug-hunt/scripts.md:219-220` 的两条未复现疑点。因此本节同时与合并审计文档、项目纪要、`docs/audit/` 查重。

| 已有记录 | 第二轮编号 | 归类 | 核实依据 |
|---|---|---|---|
| scripts.md 移交 1：归档检查以 `HEAD^1` 为基线，多提交推送只比较最后一个 | ci-r2-13 | 两轮一致 | 第一轮只读码，本轮已复现（漏检 rc=0，正确基线 rc=1） |
| scripts.md 移交 2：归档分支合并并删除后重跑作业，会再次推出同名归档分支 | 无 | 第一轮独有·成立，不计数 | `auto-tag.yml:139` 得到已有 tag → 照常走归档步骤 → 仅以远端分支是否存在判断 → `finalize_changelog.sh:14` 在 tag 处的 CHANGELOG 中找不到该版本段，于是再次归档并推送。但完整重跑会被 gate 跳过，须对已成功的作业单独点重跑，后果只是多一个无用分支 |
| 纪要 12-28 16:36:30 ②：v0.82.2 含破坏性行为却按 patch 发布 | ci-r2-02 | 现象已有记录，机制为第二轮新增 | v0.82.2 是手动选择 patch；本条是自动推断不看标签与 CHANGELOG，v0.60.1、v0.72.2 为另外两例 |
| 纪要 12-28 19:20:57 ⑥：`.github/RELEASE.md` 过时；BUG_HUNT_REPORT.md:172：`workflows/README.md:340` 的手动脚本不可用 | ci-r2-15 | 部分已有记录 | 已有记录没有列出具体内容；`:340` 属于 scripts-01，本条未重复计入 |
| `create_release.sh` 的三处问题 | 移交 | 两轮一致 | 即 scripts-01 与 scripts-04，归 scripts 报告 |
| 审计 E-04、CODE_QUALITY_AUDIT 发布环节：发版不依赖 CI | 无 | 已修复 | 现由 `workflow_run` 加 gate 控制，release 也有校验 |
| 无 | ci-r2-01、03 至 12、14 | 第二轮新增 | 上述文档与纪要中没有对应记录或有意取舍 |

补充更正（不改动盲审正文）：

- 纪要 12-28 21:26:09 记录，ruleset 已禁止修改与删除 `refs/tags/v*`，且无人可绕过。所以 01、03、05 打错的 tag 不能删除，只能改发新版本并 `retract`。这支持 01 的 P1 定级。
- 纪要 12-28 12:37:50 记录，master 须经 PR 合入。13 的“直接推送多个提交”只剩管理员可做，主要触发途径是 rebase 合并。
- 纪要 12-28 17:18:08 记录过“tag 已推后只重跑失败作业会多打一个版本”，已由 `existing_tag` 修复。03 是另一种情况：tag 尚未推出就失败，修复没有覆盖。

## 主会话复核

- 结论：成立 15 条（P1×1、P2×2、P3×12），存疑 1 条（fork 的运行顶替排队中的发版，缺线上证据）。
- 重跑：6 个 `repro_*.sh` 先读过内容（只在临时仓库推 tag，`gh` 为桩），再全部重跑，结果与报告一致。
- 源码核对：01 至 07、14 对照 `auto-tag.yml` 的判断与版本计算步骤；10 对照 `nightly.yml` 的触发条件与开、关 issue 步骤，两处都没有分支判断。
- 历史实例核对：v0.60.0→v0.60.1 与 v0.72.1→v0.72.2 的 CHANGELOG 差异都新增了“破坏性变更”标题，区间内的代码提交分别是 `fix(management):` 与 `refactor(boundary):`，02 成立。`git cat-file tag v0.83.0` 的说明中没有任何 `#` 标题，07 在真实 tag 上成立。
- 01 定级 P1 同意：触发步骤是文档写明的预发布流程，版本 tag 受保护不能删除，发错后只能 `retract`。本仓库目前没有预发布 tag，尚未发生。
- 04、10 未在线上演示；04 的“同组只保留一个排队运行”依据 GitHub 文档语义，未实测。15 中 v0.83.0 附件数、08 中 v0.68.0 正文取自审核会话的查询，本次未重查。
- 对比计数：第一轮没有审核本部分，`scripts.md` 的移交 1 只是未复现的疑点。按统一口径（第一轮存疑转成立计入新增），13 计入新增，因此两轮一致 0、新增 15；其中 02、13、15 在已有记录中有部分线索。`scripts.md` 移交 2 机制成立但几乎没有影响，不计数。
- “没有预发布 tag”已核对：唯一带连字符的 tag 是归档用的 `archive/persistent-factual-memory`，不是预发布版本，也不在 master 上，目前不影响升版基线。但 `auto-tag.yml:142` 的 `git describe` 没有限定 `v*`，这类归档 tag 若打在 master 上同样会被当成基线，修 01 时应一并限定。
