# harness Bug 审核（第二轮）

## 结论

- 盲审：P0×0、P1×0、P2×7、P3×6，共 13 条，全部**已复现**。
- 对比后：成立 17 条（P1×1、P2×8、P3×8）。两轮一致 10，第一轮独有·成立 4，第一轮独有·不成立 1（harness-13），未定 0，第二轮新增 3（`harness-r2-11`、`-12`、`-13`）。
- 对比中的更正：`harness-r2-01` 应取 P1；盲审“已排除”中的 `evalExisting` 死循环与 `rm -f` 失败两条排除有误，分别对应成立的 harness-02 与 harness-15（见对比表）。盲审原文未改动。
- 最重要的三条：
  1. `harness-r2-01`：`Checkpointed.Revert` 跟随工作区内的符号链接，覆盖一个从未登记过的文件，返回 nil 且记录清空。
  2. `harness-r2-05`：`DockerExecutor` 没能启动命令（守护进程不可达、网络不存在等）时返回 `ExitCode=1, err=nil`，调用方无法与命令自己退出 1 区分。
  3. `harness-r2-06`：镜像带 `ENTRYPOINT` 时 `Argv[0]` 不再是可执行文件，执行的是另一条命令。
- 盲审说明：阶段一只读了 `harness/env` 源码与测试、`internal/execscope`、`internal/processgroup`、`docs/design`、`docs/guides`、`docs/architecture`，以及第二轮 README（含进度表）。未查看第一轮报告、项目纪要与历史记忆；会话中没有出现钩子注入的历史标题。对 `docs/` 的检索排除了 `docs/reviews`，其中一行命中 `docs/design/archive/HARDCODING_AUDIT_AND_REFACTOR.md:165`，提到用守护进程的英文错误子串反推退出码（按硬编码问题记录），与 `harness-r2-10` 的位置相同；该条在看到这一行之前已由通读源码得出。
- 环境：darwin/arm64、go1.27.5、uid 501；真实 Docker 29.9.2（客户端）/28.4.0（服务端），只用本地已有镜像。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `harness/env/env.go` | 117 | 是 | 接口契约；`entryPath` 无问题 |
| `harness/env/localfs.go` | 391 | 是 | 09 |
| `harness/env/observed.go` | 141 | 是 | 11、12 |
| `harness/env/checkpoint.go` | 209 | 是 | 01、02、03、04、08、13 |
| `harness/env/readonly.go` | 14 | 是 | 无 |
| `harness/env/executor.go` | 387 | 是 | 05、06、07、10 |
| `harness/env/procgroup_unix.go` | 20 | 是 | 无 |
| `harness/env/procgroup_other.go` | 9 | 是 | 无（非 Unix 不清理进程组，注释与 README 只承诺 Unix） |

`harness` 下只有 `env` 一个包。测试文件按需阅读：`env_test.go`、`docker_unix_test.go`、`executor_dir_unix_test.go`、`localfs_atomic_test.go`、`localfs_read_unix_test.go`、`procgroup_unix_test.go`。

## 发现

复现测试：`/private/tmp/claude-501/s/907756126884/scratchpad/r2/harness/r2_test.go`，注入文件：同目录 `overlay.json`。

```bash
cd /Users/costalong/code/go/src/github.com/kart-io/goagent
D=/private/tmp/claude-501/s/907756126884/scratchpad/r2/harness
# 不需要 Docker 守护进程（TestR2DockerDaemonDown 只需要 docker 命令行）
GOWORK=off go test -overlay=$D/overlay.json -v ./harness/env/ \
  -run '^TestR2(Revert.*|PostPublish.*|Checkpointed.*|Walk.*|Forget.*|Observed.*|DockerDaemonDown)$'
# 需要 Docker 与本地镜像
R2_IMAGE=alpine:3.20 \
R2_ENTRYPOINT_IMAGE=docker.m.daocloud.io/otel/opentelemetry-collector-contrib:0.118.0 \
GOWORK=off go test -overlay=$D/overlay.json -run '^TestR2Docker' -v ./harness/env/
```

测试断言的是正确行为，当前代码下全部失败即为复现。

### harness-r2-01 `Revert` 跟随工作区内的符号链接，覆盖无关文件

- 严重度 P2｜已复现（`TestR2RevertFollowsInnerLink`）
- 位置：`harness/env/checkpoint.go:197-198`；链接解析在 `harness/env/localfs.go:242`（`l.abs`）
- 触发：会话经 `Checkpointed` 改了 `a.txt`，之后命令把 `a.txt` 换成指向工作区内 `b.txt` 的链接（如 `ln -sf b.txt a.txt`），再调用 `Revert`。
- 路径：`Revert` 用登记的键 `a.txt` 调 `FileSystem.WriteFile` → `LocalFS.abs` 解析为 `b.txt` → rename 替换 `b.txt`。README 只说明了指向工作区**外**的链接会失败，工作区内没有拦截。
- 实际：`b.txt` 的内容变成 a 的原文，`a.txt` 仍是链接，返回 nil，`Changes()` 为空；`b.txt` 的原内容无处可查。预期：恢复 `a.txt` 本身，或对该文件报错并保留记录。

```
Revert err=<nil> changes=[] a.mode=Lrwxr-xr-x b="a原文"
expected: "b原文"  actual: "a原文"
```

- 修复方向：写回前用 `Resolve(rel)` 核对结果仍等于 `rel`，不等则报错并保留记录，或先删除链接再写。

### harness-r2-02 同一文件的大小写别名使 `Revert` 随机恢复成改动后的内容

- 严重度 P2｜已复现（`TestR2RevertCaseAlias`，macOS 默认的大小写不敏感卷）
- 位置：`harness/env/checkpoint.go:42-47`、`:194`；`harness/env/localfs.go:128` 的 `EvalSymlinks` 不规范大小写
- 触发：同一会话先写 `README.md` 再写 `readme.md`。
- 路径：两次写入得到两个键，第二个键记录的“原始内容”是第一次改动后的内容；`Revert` 按 map 顺序遍历，后写者胜出。
- 实际：50 次中有 43 次返回 nil 且 `Changes()` 为空，但内容不是 v0。预期：恢复到会话首次修改前。

```
Should be zero, but was 43   （50 次中 Revert 返回 nil 但内容不是 v0 的次数）
```

- 修复方向：`LocalFS.Resolve` 对已存在的条目取磁盘上的真实名称；或 `Checkpointed` 按写入先后逆序回滚。

### harness-r2-03 文件改成同名目录后，`Revert` 永远无法恢复原文件

- 严重度 P2｜已复现（`TestR2RevertFileReplacedByDir`）
- 位置：`harness/env/checkpoint.go:194-207`；目录由 `harness/env/localfs.go:286` 的 `MkdirAll` 创建
- 触发：经包装器 `Remove("config")`，再 `WriteFile("config/dev.yaml")`，然后 `Revert`。全程只用公开 API。
- 路径：回滚只删除文件 `config/dev.yaml`，不删除 `WriteFile` 顺带创建的目录 `config`；写回 `config` 时 `localfs.go:255-256` 报“is a directory”。首次回滚的结果与 map 顺序无关，再次调用也不会改变。
- 实际：连续 5 次 `Revert` 都失败，原内容只剩在内存里。临时绕过办法是先 `Remove("config")` 再 `Revert`。预期：回滚成功。

```
第 1 次 Revert: revert config: config is a directory, 剩余 [{config false}]
...
第 5 次 Revert: revert config: config is a directory, 剩余 [{config false}]
```

- 修复方向：先删除新建的文件，并清掉由写入创建的空父目录，再写回原有文件。

### harness-r2-04 写入“已发布但返回错误”时不留检查点，原始内容丢失

- 严重度 P2｜已复现（`TestR2PostPublishErrorLosesOriginal`）
- 位置：`harness/env/checkpoint.go:98-104`；错误来源 `harness/env/localfs.go:329-337`
- 触发：rename 成功后打开或同步父目录失败。父目录可写但不可读（0300）时必然发生，目录 `fsync` 的 I/O 错误同样如此。
- 路径：`FileSystem.WriteFile` 的 godoc 说明出错时文件可能已经更新，但 `Checkpointed` 把任何错误都当作未写入。改动不进 `Changes()`；下一次成功写入会把第一次改动后的内容当成原始状态。
- 说明：README 写了“写入失败不留记录”，但前提是没写进去；对已经发布的写入，这会让 `Changes` 与 `Revert` 都给出错误结果。

```
第一次写入 err=open .../d: permission denied 磁盘="第一次改动" Changes=[]
Revert 返回 nil；expected: "原文"  actual: "第一次改动"
```

- 修复方向：写入出错后重新读取比对，内容或权限已变就保留快照。

### harness-r2-05 `DockerExecutor` 未能启动命令时返回 nil error 与退出码 1

- 严重度 P2｜已复现（`TestR2DockerDaemonDown`、`TestR2DockerBadRuntime`，真实 docker）
- 位置：`harness/env/executor.go:207-209`、`:289-303`（创建与拉取失败）；`:212-218`、`:310-314`（启动失败但不含 “failed to create task”）
- 契约：`Executor`（`env.go`）规定只有命令未能启动或 ctx 结束时返回 error，README 相同。现有测试只把“找不到命令 127、不可执行 126”固定为 nil error，没有覆盖这里的情况。
- 触发：守护进程不可达、镜像拉取失败、`Network` 指向不存在的网络。
- 实际：`grep` 之类以退出码 1 表示“无匹配”的命令，会被误判为正常执行。对不存在的网络，`docker run` 返回 125，这里返回 1。

```
grep -r 密钥 .  →  exit=1 err=<nil> out=failed to connect to the docker API at unix:///nonexistent/docker.sock ...
Network=no-such-net → exit=1 err=<nil> out=Error response from daemon: failed to set up container networking: network no-such-net not found
```

- 修复方向：创建或拉取的非零退出一律转成 error（附输出）；启动后用 `docker inspect` 的 `State.StartedAt`、`State.Error` 判断命令是否真的运行过。

### harness-r2-06 镜像带 `ENTRYPOINT` 时 `Argv` 被当作入口程序的参数

- 严重度 P2｜已复现（`TestR2DockerEntrypoint`，真实 docker）
- 位置：`harness/env/executor.go:169-200`，没有传 `--entrypoint`
- 契约：`Command.Argv` 是“可执行文件及其参数”；`Image` 只要求“包含要执行的命令”。
- 触发：任何设置了 `ENTRYPOINT` 且不透传参数的镜像（工具类镜像很常见）。
- 实际：执行 `true` 得到入口程序的“未知命令”，退出 1、err 为 nil。预期：执行 `true`，退出 0。

```
exit=1 err=<nil> out=Error: unknown command "true" for "otelcol-contrib"
```

- 修复方向：传 `--entrypoint Argv[0]`，镜像名之后只跟 `Argv[1:]`；或在文档中要求镜像没有入口程序。

### harness-r2-07 `Dir` 不存在时 Docker 在宿主机工作区创建 root 所有的目录并照常执行

- 严重度 P2｜已复现（`TestR2DockerMissingDir`，真实 docker）
- 位置：`harness/env/executor.go:153`、`:173`；`workDir`（`:258-272`）对不存在的目录不报错
- 契约：类型 godoc 说明以当前用户的 uid:gid 运行“以免生成 root 所有的文件”。
- 触发：`Command.Dir` 写错或目录已被删除，工作区以读写方式挂载。
- 实际：`LocalExecutor` 报错；Docker 在挂载点里逐级创建 `no/such`（容器内属主 0:0，0755），命令在空目录里执行并退出 0，目录留在宿主机上。在 Linux 原生 Docker 上属主应为宿主机 root，普通用户无法在其中写入；这一点依据容器内属主推断，本机的 Docker 虚拟机会映射属主，没有直接验证。

```
local err=fork/exec /bin/pwd: no such file or directory; docker exit=0 err=<nil>
/workspace/no/such   drwxr-xr-x 2 0 0 .   drwxr-xr-x 3 0 0 ..
宿主机目录 stat err=<nil>
```

- 修复方向：`workDir` 确认目标存在且是目录，否则返回 error。

### harness-r2-08 `Checkpointed.Remove` 删不掉悬空、指向外部或指向目录的链接

- 严重度 P3｜已复现（`TestR2CheckpointedRemoveLinks`）
- 位置：`harness/env/checkpoint.go:118-121`，`snapshot`（`:48-57`）用跟随链接的 `Stat`
- 契约：README“`Remove`（含两个包装器）删除链接本身”。同一测试里 `LocalFS` 与 `Observed` 都能删除。

```
悬空:     link is a dangling symlink: path is outside the workspace
指向目录: link is a directory
指向外部: path is outside the workspace
```

- 修复方向：接口增加不跟随链接的状态查询，或对链接登记“不可恢复内容”的条目后放行删除。

### harness-r2-09 `LocalFS.Walk` 起点不存在或不可读时返回 nil

- 严重度 P3｜已复现（`TestR2WalkMissing`、`TestR2WalkUnreadableBase`）
- 位置：`harness/env/localfs.go:377-383`
- 路径：`filepath.WalkDir` 对起点的错误以 `fn(root, nil, err)` 传入，被“跳过不可读条目”的分支一并吞掉。注释只解释了遍历中的条目，不包括起点本身。
- 影响：搜索类工具会把写错的路径报告成“无匹配”（下游 `goagent-harness/tools/coding/search_tools.go:28` 直接返回 `Walk` 的错误，自身不检查）。

```
missing: err=<nil> n=0
unreadable: err=<nil> n=1
```

- 修复方向：`abs == base` 时返回该错误。

### harness-r2-10 命令输出含守护进程报错文字时退出码被改写

- 严重度 P3｜已复现（`TestR2DockerExitCodeSpoof`，真实 docker）
- 位置：`harness/env/executor.go:213-217`、`:310-322`
- 触发：命令已正常启动，自身以非零码退出，且输出含 `Error response from daemon: failed to create task for container`（例如查看 docker 日志、在容器里跑本仓库测试）。

```
命令 exit 3 → expected: 3  actual: 127
```

- 修复方向：只在容器从未启动过时才改写，判断方式同 05。

### harness-r2-11 `Forget`/`ForgetSession` 不规范路径，非规范写法静默无效

- 严重度 P3｜已复现（`TestR2ForgetNormalizes`）
- 位置：`harness/env/observed.go` 的 `Forget`、`ForgetSession`，直接 `delete(bucket, p)`
- 契约：“清除……指定路径的观察记录，之后修改须重新读取”。`ReadFile`、`WriteFile`、`Remove` 都接受 `./a.txt`、绝对路径与链接路径，只有这两个方法不接受，且没有返回值提示。
- 实际：`Forget("./a.txt")` 后仍可直接写入。写入仍以旧版本为条件，不会覆盖他人改动，所以取 P3。
- 修复方向：先 `Resolve`，失败时退回原字符串。

### harness-r2-12 `Observed` 把读过后被外部删除的文件重新创建，不返回 `ErrStale`

- 严重度 P3｜已复现（`TestR2ObservedDeletedAfterRead`）
- 位置：`harness/env/observed.go` 的 `WriteFile` 中 `fs.ErrNotExist` 分支，不看是否有观察记录
- 契约：“写入时以读到的版本做条件写入，读取后被外部或其他会话改动则返回 `ErrStale`”。底层 `LocalFS` 对 `IfVersion` 加文件缺失正是返回 `ErrStale`（`localfs.go:277-278`）。
- 触发：读取 `a.txt` 后，命令把它改名为 `b.txt`，再写 `a.txt`。
- 实际：返回 nil，旧路径被重新创建，与 `b.txt` 并存。经 `Observed.Remove` 删除的不受影响，因为记录已清除。
- 修复方向：有观察记录而文件缺失时返回 `ErrStale` 并清除记录。

### harness-r2-13 经链接修改目标后再删链接，回滚出的链接文件是改动后的内容

- 严重度 P3｜已复现（`TestR2RevertRemovedLinkContent`）
- 位置：`harness/env/checkpoint.go:87`（写入按目标登记）与 `:111`、`:118`（删除按链接登记）
- 触发：`WriteFile("link")` 把 v0 改成 v1，`Remove("link")`，`Revert`。
- 实际：`real.txt` 恢复为 v0，`link` 成为内容 v1 的普通文件。文档说明了链接会变成普通文件，但内容应是会话首次修改前的 v0。
- 修复方向：为链接做快照时，若目标已有登记则使用登记的原始内容。

## 存疑

无。

## 已排除

- 解析与打开之间被替换（TOCTOU）、直接 `os` 写入或其他进程不参与协调、替换后硬链接与属主丢失：`LocalFS` godoc 与 README 已写明。
- `evalExisting` 的 `continue` 死循环：需要 `Lstat` 成功、条目不是链接而 `EvalSymlinks` 持续返回不存在。逐一检查链接目标含 `..`、多级链接、链接环（返回非 `ErrNotExist`），没有找到能持续成立的输入。
- `LocalFS.Remove` 删除根目录或越界：`localfs.go:351-358` 两层检查，已有测试。
- 取消或超时泄漏容器：创建不随 ctx 取消，`defer rm -f` 在每条出口执行；已有测试覆盖创建期与运行期。创建超过 1 分钟是文档写明的上限。
- `rm -f` 失败被忽略：只在守护进程故障时发生，命令退出后 `--rm` 仍会删除容器。
- 命令退出后按 pid 结束进程组误杀：组内还有成员时组号不会被复用；组已空时返回 `ESRCH`，复用窗口极小。
- `limitedBuffer` 边界：等于上限不标记截断，超出继续排空，有测试；`bytes.Clone` 与锁避免了 `WaitDelay` 后的并发读写。
- 被信号结束的本地命令 `ExitCode` 为 -1：契约只要求非零。
- 会话 A 回滚会覆盖会话 B 的后续改动：godoc 与 `TestObservedAndCheckpointedSessionHelpers` 固定了“恢复到该会话首次修改前”。
- `Observed` 忽略调用方传入的 `CreateIfAbsent`/`IfVersion`：godoc 写明被观察记录取代。
- `LocalExecutor.Env` 覆盖 `PATH` 不影响查找 `Argv[0]`：文档只说追加给子进程，属 `os/exec` 的标准行为。
- 重启后 `Checkpointed` 记录丢失：没有承诺持久化。
- `Revert` 后留下空父目录：文档只承诺恢复文件；只有它阻碍恢复时才算问题，见 03。

## 移交

无。

## 与第一轮对比

阶段二补充复现：`/private/tmp/claude-501/s/907756126884/scratchpad/r2/harness/r2_phase2_test.go`（已加入同一个 `overlay.json`；两个文件都在时上文的命令仍可用）。

```bash
cd /Users/costalong/code/go/src/github.com/kart-io/goagent
R2_IMAGE=alpine:3.20 R2_VOLUME_IMAGE=redis:7-alpine GOWORK=off \
  go test -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/harness/overlay.json -run '^TestR2P2' -v ./harness/env/
```

除 `TestR2P2CrossSessionRevert` 只打印行为、不作断言外，其余断言都是正确行为，全部失败即为复现。空转用例放在子进程里，3 秒后结束；匿名卷用例会删除自己留下的卷。跑完后核对过：没有残留容器、匿名卷或临时工作区。

| 第一轮编号 | 第二轮编号 | 归类 | 核实依据 |
|---|---|---|---|
| harness-01 | harness-r2-01 | 两轮一致 | 取 **P1**（盲审为 P2）：第一轮还指出父目录被换成链接时会**删除**未登记的文件，`TestR2P2RevertSwappedDir` 独立复现（`other/new.txt` 消失、`Revert` 返回 nil）。被毁文件没有备份，调用方也得不到任何提示 |
| harness-02 | — | 第一轮独有·成立（P2） | `TestR2P2ResolveSpin`：`Lstat(/.vol/<dev>/<inode>/f)` 成功、`EvalSymlinks` 返回不存在，`localfs.go:141` 一直 `continue`；ctx 200ms 超时，3 秒未返回，CPU 3.109s。盲审考虑过这个循环但没找到输入，误列“已排除”。Linux 的 `/proc/<pid>/root` 情形本轮没有重跑 |
| harness-03 | harness-r2-04 | 两轮一致 | 同为 P2，根因与触发相同 |
| harness-04 | harness-r2-02 | 两轮一致 | 同为 P2。第一轮多出“条件写入失去原子性”，`TestR2P2CaseAliasCAS` 复现：同名 0/50、大小写别名 50/50 两个写入都成功 |
| harness-05 | harness-r2-03 | 两轮一致 | 同为 P2 |
| harness-06 | harness-r2-05 | 两轮一致 | 同为 P2 |
| harness-07 | harness-r2-06 | 两轮一致 | 同为 P2；两轮用了不同镜像 |
| harness-08 | — | 第一轮独有·成立（P2） | `executor.go:205` 的 `rm -f` 不带 `-v`；`TestR2P2DockerVolumeLeak` 用 `redis:7-alpine` 运行中超时，匿名卷残留 |
| harness-09 | harness-r2-07 | 两轮一致 | 同为 P2。本轮在宿主机共享目录里确认，目录确实留在宿主机工作区 |
| harness-10 | harness-r2-10 | 两轮一致 | 同为 P3。第一轮多出“输出被截断时误判”，`TestR2P2TruncatedStartFailure` 复现（预期 127，实际 125） |
| harness-11 | harness-r2-08 | 两轮一致 | 同为 P3 |
| harness-12 | harness-r2-09 | 两轮一致 | 同为 P3。更正盲审的影响描述：下游搜索工具先 `Stat` 起点（`goagent-harness/tools/coding/search_tools.go:103-111`），路径写错会报错，只有起点不可读时才会误报为无匹配 |
| harness-13 | — | 第一轮独有·不成立 | 现象属实（`TestR2P2GroupLost`：gid 12 变 20），但“未声明”不成立：`harness/env/README.md` 的“替换语义”写明替换“不保留原文件的所有者、ACL 与扩展属性”，按规程文档写明的取舍不算 bug。README 只写“所有者”，可顺手补上“属组”，并同步到 godoc |
| harness-14 | — | 第一轮独有·成立（P3） | `deleteOriginal` 只有 `checkpoint.go:129`、`:206` 两个调用点，没有“接受改动”的出口，快照（含完整原文件）随会话数累积 |
| harness-15 | — | 第一轮独有·成立（P3） | `executor.go:205` 丢弃 `rm` 的错误，与 `Run` 的 godoc“ctx 何时结束都不会留下容器”不符；`TestR2P2DockerRmFailure` 返回的只有 `context deadline exceeded`。盲审以 `--rm` 兜底为由排除有误：取消时命令仍在容器里运行，不会触发 `--rm` |
| — | harness-r2-11 | 第二轮新增（P3） | 第一轮列为“已排除”，理由是写入仍受版本保护、下游只传规范路径。本轮保留：godoc 明确“之后修改须重新读取”，实际没有生效且无提示；影响小，故为 P3 |
| — | harness-r2-12 | 第二轮新增（P3） | 查重三份文档，没有记录 |
| — | harness-r2-13 | 第二轮新增（P3） | 查重三份文档，没有记录；第一轮 harness-04 的同类根因（同一内容有两个键），但触发条件不同，与文件系统无关 |

第一轮存疑项：

1. **Windows 上每次写入可能都报错：仍存疑。** 代码依据加强了：`os.Open` 对应 `O_RDONLY`，Go 1.27.5 的 `syscall_windows.go:376` 只申请 `GENERIC_READ`，`File.Sync` 直接调用 `syscall.Fsync`（`internal/poll/fd_fsync_windows.go:15`），没有对目录的特殊处理；而 `FlushFileBuffers` 按微软文档要求写权限（凭记忆，未联网核对）。仍缺 Windows 上的运行结果。最短验证：在 Windows 上运行 `TestLocalFSWriteIntents`。
2. **跨会话回滚的语义：不成立。** 行为如第一轮所述（`TestR2P2CrossSessionRevert`：A 回滚得 v0，B 随后回滚得 vA），但 `checkpoint.go:166` 的 godoc 明确“恢复到该会话首次修改前的状态”，行为与之一致；`CHANGELOG.md:154` 说的是按会话分开记录。交错编辑同一文件时会连带撤销他人的改动，建议在 godoc 写明，是否改为拒绝属设计决定。

## 主会话复核

- 重跑两份复现测试，包括需要 Docker 与本地镜像的 8 个用例，结果与报告一致；跑完没有残留容器，卷总数不变。
- 已对读 `checkpoint.go` 全文，`localfs.go` 的 `abs`、`evalExisting`、`Remove`、`Walk`，`executor.go` 的创建、启动与清理，`observed.go` 的 `WriteFile`、`Forget`、`ForgetSession`。
- harness-01 取 P1：`Revert` 会删除或覆盖未登记的文件，返回 nil 且清空记录，原内容无从找回。
- harness-13 同意不成立：`harness/env/README.md:23` 已写明替换不保留所有者、ACL 与扩展属性；没有点名“属组”，修复时可补一个词。
- harness-14 只读码确认，没有复现测试。
- 统一口径：成立 17 条（P1×1、P2×8、P3×8），两轮一致 10，第一轮独有成立 4，否定 1，新增 3。
