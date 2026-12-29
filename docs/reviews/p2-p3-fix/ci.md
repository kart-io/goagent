# ci 组 P2/P3 修复明细

提交号为合入前 `p2/ci` 分支上的哈希。

## 1. 结果

| 编号 | 级别 | 结果 | 改法 | 提交 | 修复前的失败证据 |
|---|---|---|---|---|---|
| scripts-r2-01 | P2 | 已修 | 改用 `scripts/verify_imports.sh`，失败时显示其输出 | 2464eba1 | 发布用例在层级检查处失败（脚本路径不存在） |
| scripts-r2-02 | P2 | 已修 | 以基线与当前稳定包清单的并集检查，识别整包删除 | 51f5c247 | 删清单行后再改签名或删包，检查仍通过 |
| scripts-r2-03 | P2 | 已修 | 改用 `timeout` 或 `gtimeout`，都没有则退出 1；panic 先于配置错误判定 | 105f9e29 | 没有超时命令时不报缺少命令；含配置字样的 panic 与引用不存在的包未判为失败 |
| scripts-r2-04 | P3 | 已修 | 用 bash 参数展开取预发布序号 | 2464eba1 | 用例失败；BSD `grep` 不支持 `-P`（被 01 的失败部分掩盖） |
| scripts-r2-05 | P3 | 已修 | `main` 改 `master`；HEAD 不在 `origin/master` 上时拒绝 | 2464eba1 | 用例失败，没有出现预期的拒绝提示（同被 01 掩盖） |
| scripts-r2-06 | P3 | 已修 | 推送失败时删除刚建的本地 tag | 2464eba1 | 用例失败，重跑不能成功（同被 01 掩盖） |
| scripts-05 | P3 | 已修 | 找不到比较链接时不再提前退出，输出原因 | f9c67433 | 脚本无提示退出 1 |
| ci-r2-02 | P2 | 已修（中文标题部分已被前批 f5b58b4f 修掉） | 升版判断同时识别 `### Breaking change`，与 `check_breaking_changelog.sh` 一致 | 29862df2 | 英文标题的 fix 提交得到 `v0.3.2`，应为 `v0.4.0` |
| ci-r2-03 | P2 | 已被前批修掉 | 本次补回归测试 | cd56f6e2（仅测试） | 现状下测试即通过，没有失败证据 |
| ci-r2-04 | P3 | 已修 | 并发组加 `queue: max`，全部排队 | 64612850 | 断言失败：`Queue` 为空，即默认只留一个排队运行 |
| ci-r2-05 | P3 | 已修 | CI 查询加 `branch=master` | 833e4221 | 只在 develop 通过 CI 的提交得到 `proceed:true` |
| ci-r2-06 | P3 | 已修 | 打 tag 前核对 `go.mod` 的 `/vN` 后缀，不符即失败 | 4987e6d5 | 模块路径无 `/v2` 时仍输出 `new_tag:v2.0.0` |
| ci-r2-07 | P3 | 已修 | 自动发版与 `create_release.sh` 的 `git tag` 都加 `--cleanup=whitespace` | 7455f67c | tag 说明没有 `## 🚀 Features`；发布脚本的 `### 修复` 同样丢失 |
| ci-r2-08 | P3 | 已修 | 改写链接时跳过行内代码与围栏代码 | 46765894 | 测试失败，但旧命令的 GNU `sed -i` 在 macOS 上本身就报错；用等价 `sed` 跑真实 `CHANGELOG.md`，`NewAgentBuilder[S](client)` 被改成链接 |
| ci-r2-09 | P3 | 已修 | 去掉 `--` 之后的 `./...` | 41ea116a | 桩收到的参数在 `--` 后含 `./...` |
| ci-r2-10 | P3 | 已修 | 开、关 issue 的步骤都限定 `refs/heads/master` | 100a72da | 条件只有 `failure()`、`success()` |
| ci-r2-11 | P3 | 已修 | `&>` 改为 `>/dev/null 2>&1`；gosec 处改为版本比较 | 0e81847e | dash 下没有 mockgen 仍执行 `go generate` |
| ci-r2-12 | P3 | 已修 | golangci-lint 比完整版本；gosec 读二进制的模块版本 | 0e81847e | 本机为 2.6.2 时不重新安装。gosec 的旧失败同时受 11 影响 |
| ci-r2-13 | P3 | 已修 | push 以 `github.event.before` 为基线，不可用时退回 `HEAD^1` | 97e9c04e | 一次推送两个提交时漏检前一个 |
| ci-r2-14 | P3 | 已修 | 汇总取版本计算步骤的 `bump_type` | cd56f6e2 | 该步骤没有输出 `bump_type` |
| ci-r2-15 | P3 | 改文档 | 更正 `.github/RELEASE.md` 与 workflows README | 07810876、100a72da（nightly 产物） | 纯文档，无测试 |

## 2. 需拍板或推迟

没有推迟项。以下是需要知道的取舍：

- **ci-r2-04**：`queue: max` 依据 GitHub 官方文档，未在线上实测；排队上限 100。旧版 actionlint 可能不认识该键。
- **ci-r2-06**：进入 v1 后，破坏性变更会使自动发版失败，直到改模块路径，或手动派发较小的升版类型。目前是 0.x，不受影响。手动路径（`create_release.sh`、手推 tag）没有加这项核对。
- **ci-r2-12**：`make lint` 会把 `$(go env GOPATH)/bin` 里版本不同的 golangci-lint 换成 v2.15.0（先删后装，沿用原流程；断网时会失败且旧二进制已删）。本机现为 2.16.0，下次运行会被替换；想保留用 `make lint GOLANGCI_LINT_VERSION=v2.16.0`。
- **scripts-r2-02**：没有改 `exposurecheck`。删清单行已使门禁失败；只是在 `breaking-change` 报告模式下，不逐条列出被移出包的传递暴露。
- **tag 说明**：自动生成的说明末尾仍有 “Generated with Claude Code” 一行，是原有内容，未动。
