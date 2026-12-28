# harness Bug 审核

## 结论

> 主会话复核（12-28-2026 22:36:41）：重跑复现 13 条（01–08、10–13、15），其中 07、08 用真实 docker，跑完无残留容器。09 未重跑，因为会在虚拟机里留下 root 目录；已读码确认 `workDir` 不检查目录是否存在。14 为读码确认。定级不变，存疑项未复核。

`harness/` 下只有 `harness/env` 一个包。非测试文件 8 个（1288 行）全部逐行读完，8 个测试文件也读过。

- 发现 15 条：P0×0、P1×1、P2×8、P3×6。14 条已复现，1 条已确认（harness-14）。存疑 2 条。
- 最重要的三条：
  1. **harness-01（P1）**：`Checkpointed.Revert` 会跟随改动之后才出现的符号链接，覆盖或删除不在改动记录里的其他工作区文件，并返回成功。
  2. **harness-02（P2）**：`evalExisting` 遇到“整条路径可 lstat、中间段不可 lstat”的路径会无限空转，占满一个核且不理会 ctx；macOS 与 Linux 都已复现，路径可由模型给出。
  3. **harness-06（P2）**：Docker 守护进程不可用、网络不存在等“命令根本没启动”的情况，返回 `ExitCode=1` 与 nil error，与用户命令自己以 1 退出无法区分。

基线：`go test -race -count=1 ./harness/env/` 通过。环境：darwin/arm64、go1.27.5、APFS（大小写不敏感）、Docker 28.4.0（Colima）。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `harness/env/env.go` | 117 | 是 | 无 |
| `harness/env/readonly.go` | 14 | 是 | 无 |
| `harness/env/checkpoint.go` | 209 | 是 | harness-01、03、04、05、11、14 |
| `harness/env/observed.go` | 141 | 是 | 无（受 harness-04 的条件写入影响） |
| `harness/env/localfs.go` | 391 | 是 | harness-02、04、12、13 |
| `harness/env/executor.go` | 387 | 是 | harness-06、07、08、09、10、15 |
| `harness/env/procgroup_unix.go` | 20 | 是 | 无 |
| `harness/env/procgroup_other.go` | 9 | 是 | 无 |

为核实另读了 `internal/processgroup`、`internal/execscope` 的会话 ID 部分、`tools/spill/spill.go` 的调用处，以及 goagent-harness 的 `tools/coding` 调用处。

## 发现

复现文件：`/private/tmp/claude-501/s/187260844782/scratchpad/harness/hunt_test.go`，注入方式：

```
go test -count=1 -v -overlay=/private/tmp/claude-501/s/187260844782/scratchpad/harness/overlay.json -run '^TestHuntXxx$' ./harness/env/
```

Docker 用例使用真实 docker 与本地已有镜像（harness-15 除外，用测试自带的假 docker 脚本）。

### harness-01 回滚跟随后来出现的符号链接，破坏未改动过的文件

- 严重度：P1　证据：已复现
- 位置：`harness/env/checkpoint.go:194-207`，经 `localfs.go:242`（写）与 `localfs.go:351`（删）
- 触发条件：文件经 `Checkpointed` 改动后，命令把该文件或其父目录换成指向工作区内另一处的符号链接，再调用 `Revert`。
- 实际：`Revert` 按记录的相对路径重新解析，跟随链接写入或删除。
  - `a.txt` 被换成 `a.txt -> b.txt`：`b.txt` 的内容被 `a.txt` 的旧内容覆盖，`a.txt` 仍是链接。
  - 新建过 `dir/new.txt`，`dir` 被换成 `dir -> other`：`other/new.txt` 被删除。
  - 两种情况都返回 nil，并清掉改动记录，被破坏的文件没有任何备份。
- 预期：godoc 写明只恢复“当前会话修改过的文件”。链接指向工作区外时已有测试要求拒绝（`TestCheckpointedEdgeCases`），指向工作区内时没有任何保护。
- 证据：`TestHuntRevertThroughSwappedLink`、`TestHuntRevertThroughSwappedDir`

```
Revert err=<nil> a.txt mode=Lrwxr-xr-x b.txt="a1"          （原为 "b-用户数据"）
Revert err=<nil> stat=stat .../other/new.txt: no such file or directory
```

- 说明：“命令对文件的修改不在记录内”只声明命令的改动不会被回滚，没有声明回滚会写到别的文件上。
- 修复方向：回滚前重新 `Resolve(rel)`，结果与记录的 rel 不同就报错并保留记录；或先删除链接本身再写回。

### harness-02 路径解析在部分路径上无限空转，不响应取消

- 严重度：P2　证据：已复现（macOS、Linux）
- 位置：`harness/env/localfs.go:127-142`，空转点是 141 行的 `continue`
- 触发条件：`EvalSymlinks(cur)` 返回 ErrNotExist，而 `Lstat(cur)` 成功且不是链接。代码假定这是“另一个写者刚创建”，立即重试；下列路径上该状态是永久的：
  - macOS：`/.vol/<dev>/<inode>/文件`，内核可直接访问，但 `/.vol/<dev>` 这一段 lstat 不到。
  - Linux：`/proc/<pid>/root/...`，目标进程在另一个挂载命名空间。Go 把 `root` 链接解析成本命名空间的 `/`，找不到文件；内核则能找到。
- 可达性：`abs` 接受绝对路径（110 行），越界检查在 117 行，排在 `evalExisting` 之后，所以越界路径也会先进入循环。`Resolve`、`Stat`、`ReadFile`、`WriteFile`、`Remove`、`Walk` 与两个执行器的 `Command.Dir`（`workDir` 270 行）都经过它。
- 实际与预期：应返回 `ErrOutsideWorkspace`；实际协程永不返回，占满一个核，ctx 超时无效。
- 证据：`TestHuntResolveSpin`。Linux 用交叉编译的测试二进制，在两个共享 PID 命名空间的临时 alpine 容器里运行，没有额外授权。

```
macOS: ReadFile(/.vol/16777230/138130754/f) 在 ctx 超时 200ms 后 3s 仍未返回，期间 CPU 3.092783s
Linux: ReadFile(/proc/1/root/only-a/d/f) 在 ctx 超时 200ms 后 3s 仍未返回，期间 CPU 3.140315s
```

- 严重度理由：后果重，但需要不常见的路径，故不定 P1。
- 修复方向：重试次数设上限，超出后返回错误。

### harness-03 发布后报错时原始内容丢失，之后的回滚恢复成错误内容

- 严重度：P2　证据：已复现
- 位置：`harness/env/checkpoint.go:98-104`；错误来自 `localfs.go:332-337`
- 触发条件：`LocalFS.WriteFile` 已 rename 成功，随后打开或同步目录失败。磁盘同步出错可触发；目录有写和执行权限但没有读权限（如 0300）时必然触发。
- 实际：`Checkpointed` 遇到任何 error 都不记录快照，而文件已是新内容。`Changes()` 为空，这次改动无法回滚；调用方重试写入时，快照取到的是第一次写入的内容，`Revert` 返回成功却恢复成 v2 而不是 v1。
- 预期：`env.go:63-64` 明确写着提交后也可能出错、“不能把任意 error 都视为未写入”，`Checkpointed` 没有遵守这一条。
- 证据：`TestHuntCheckpointPublishError`

```
err=open .../001/d: permission denied 磁盘="v2" Changes=[]
重试写 v3 后 Revert：expected "v1"，actual "v2"
```

- 修复方向：写入报错时重新读取，内容与快照不同（或无法确认）就保留快照。

### harness-04 大小写不敏感文件系统上，同一文件的不同写法被当作两个文件

- 严重度：P2　证据：已复现（APFS 默认配置）
- 位置：`harness/env/localfs.go:113-121`（解析不归一大小写）、`localfs.go:50-55`（锁按路径字符串分片）、`checkpoint.go:71,194`（记录按路径字符串，遍历 map 顺序随机）
- 触发条件：macOS 或 Windows 的默认文件系统上，用 `a.txt` 与 `A.txt` 访问同一文件。
- 实际：
  - 回滚：先写 `a.txt`（原内容 v1，写成 v2）再写 `A.txt`（写成 v3），产生两条原始记录。`Revert` 按随机顺序写回，40 次中 31 次恢复成 v2，且返回 nil。
  - 条件写入：两种写法落在不同的锁分片，两个带同一 `IfVersion` 的并发写入都成功，200 轮中 200 轮如此，其中一个更新丢失。同名对照组为 0/200。
- 预期：`LocalFS` 声明“同进程所有 LocalFS 实例按真实绝对路径协调”，`IfVersion` 在此范围内原子执行；`Revert` 应恢复到首次修改前。
- 证据：`TestHuntCaseAliasRevert`、`TestHuntCaseAliasCAS`

```
expected: map[string]int{"v1":40}   actual: map[string]int{"v1":9, "v2":31}
同版本两个条件写都成功的轮数: 同名 0/200, 大小写别名 200/200
```

- 修复方向：对已存在的条目，用目录中的实际名字规范路径，再作为锁键与记录键。

### harness-05 文件变成同名目录后永久无法回滚

- 严重度：P2　证据：已复现
- 位置：`harness/env/checkpoint.go:194-207`
- 触发条件：全程只用 `Checkpointed`：删除文件 `config`，再写 `config/a.yaml`，然后 `Revert`。
- 实际：回滚删掉 `config/a.yaml`，但不删 `WriteFile` 顺带创建的目录 `config/`，写回 `config` 时报“is a directory”。重复调用结果相同，原文件始终恢复不了。
- 预期：两处改动都经它写入并有记录，应能恢复原文件。
- 证据：`TestHuntRevertFileBecameDir`

```
第 1 次 Revert err=revert config: config is a directory isDir=true Changes=[{config false}]
第 2 次、第 3 次相同
```

- 修复方向：先处理新建文件的删除，并记录和清理由写入创建的空目录，再写回原有文件。

### harness-06 Docker 命令没能启动时，被报告为命令以 1 退出

- 严重度：P2　证据：已复现（真实 docker）
- 位置：`harness/env/executor.go:207-209`（create 失败）、`213-217` 与 `310-314`（start 失败）
- 触发条件：守护进程不可用、运行时名无效、网络不存在等。
- 实际：返回 `Result{ExitCode: 1}` 与 nil error。
- 预期：`Executor` 契约（`env.go:99-100`）要求命令未能启动时返回 error。代码注释与测试把 126/127 对齐 `docker run`，属有意设计；但 `docker run` 对守护进程错误返回 125，此处是 1，两种约定都不满足。对 `grep`、`diff`、`test` 这类以 1 表示正常结果的命令，调用方会得出错误结论。
- 证据：`TestHuntDockerDaemonDown`、`TestHuntDockerBadOptions`

```
守护进程不可用: ExitCode=1 err=<nil> out=failed to connect to the docker API at unix:///nonexistent-goagent-hunt.sock; ...
network ExitCode=1 err=<nil> out=Error response from daemon: failed to set up container networking: network goagent-hunt-no-such-net not found
runtime ExitCode=1 err=<nil> out=Error response from daemon: unknown or invalid runtime name: nosuch
```

- 修复方向：create 失败一律返回 error；start 失败用 `docker inspect` 的容器状态判断是否真正启动过。

### harness-07 镜像带 ENTRYPOINT 时，Argv 不是被执行的命令

- 严重度：P2　证据：已复现（真实 docker）
- 位置：`harness/env/executor.go:199-200`
- 触发条件：镜像声明的 ENTRYPOINT 不是“原样执行参数”的脚本，例如以工具本身为入口的镜像。
- 实际：没有传 `--entrypoint`，Argv 成了入口程序的参数，请求的命令没有执行。
- 预期：`Command.Argv` 的契约是“可执行文件及其参数”；`Image` 的说明只要求镜像包含要执行的命令，没有提到 ENTRYPOINT 限制。
- 证据：`TestHuntDockerEntrypoint`，镜像 `victoriametrics/victoria-logs:v1.52.0`，Argv 为 `sh -c "echo ok"`

```
ExitCode=1 err=<nil> out=... unprocessed command-line args left: [sh -c echo ok]; ...
```

- 修复方向：传 `--entrypoint Argv[0]`，镜像名之后只放 `Argv[1:]`；或在 `Image` 文档中声明限制。

### harness-08 超时或取消后残留匿名卷

- 严重度：P2　证据：已复现（真实 docker）
- 位置：`harness/env/executor.go:205`
- 触发条件：镜像声明了 VOLUME（如 redis、postgres），运行或创建期间 ctx 结束。
- 实际：清理用 `docker rm -f`，没有 `-v`。正常结束时 `--rm` 会连同匿名卷一起删除，强制删除则不会，每次超时留下一个匿名卷，持续占用磁盘。
- 证据：`TestHuntDockerVolumeLeak`，镜像 `redis:7-alpine`；测试已删除自己留下的卷

```
运行中超时:   匿名卷 f3a862375089... 残留
创建期间超时: 匿名卷 40301f32d4c1... 残留
正常结束:     无残留
```

- 修复方向：改为 `docker rm -f -v`。

### harness-09 工作目录不存在时，Docker 执行器以 root 身份在工作区新建目录

- 严重度：P2　证据：已复现（真实 docker）
- 位置：`harness/env/executor.go:173`、`256-272`
- 触发条件：`Command.Dir` 是工作区内不存在的路径，例如模型写错目录名。
- 实际：`workDir` 不检查目录是否存在。`LocalExecutor` 随后启动失败并返回 error；`DockerExecutor` 则由容器运行时创建该目录，命令在空目录里以 0 退出，工作区多出 root 所有的目录。
- 预期：类型说明称以当前用户运行“以免生成 root 所有的文件”；两个执行器对同一错误输入的结果也应一致。
- 证据：`TestHuntDockerMissingDir`

```
local err=fork/exec /bin/pwd: no such file or directory
docker ExitCode=0 err=<nil> out=501
/workspace/tpyo/sub
drwxr-xr-x 3 0 0 ... /workspace/tpyo
drwxr-xr-x 2 0 0 ... /workspace/tpyo/sub
```

- 验证边界：本机 Colima 没有共享测试目录，挂载源落在虚拟机内的真实目录上，属主据此观察；没有在原生 Linux 宿主上重跑。
- 修复方向：`workDir` 中 stat 目标，不存在或不是目录时返回 error。

### harness-10 启动失败的退出码靠匹配命令输出，会误判

- 严重度：P3　证据：已复现（真实 docker）
- 位置：`harness/env/executor.go:213-217`、`310-322`
- 触发条件与实际：
  - 命令正常运行并以 1 退出，但输出里含 docker 的那句报错（如查看日志、搜索源码）：退出码从 1 被改成 127。
  - `MaxOutputBytes` 较小，报错被截断：找不到命令时得到 125 而不是 127。
- 证据：`TestHuntDockerSpoof`（expected 1，actual 127）、`TestHuntDockerTruncatedStartFailure`（expected 127，actual 125）
- 说明：`docs/design/archive/HARDCODING_AUDIT_AND_REFACTOR.md:61` 从硬编码角度提过匹配英文子串，没有记录误改正常退出码的问题。
- 修复方向：与 harness-06 一并改为查询容器状态。

### harness-11 经 Checkpointed 无法删除部分符号链接

- 严重度：P3　证据：已复现
- 位置：`harness/env/checkpoint.go:118-121`，快照在 48 行用会跟随链接的 `Stat`
- 触发条件：删除悬空、指向工作区外或指向目录的符号链接。
- 实际：分别报“dangling symlink”“outside the workspace”“is a directory”，链接删不掉。同样的链接经 `LocalFS` 或 `Observed` 删除都成功。
- 预期：`LocalFS.Remove` 声明“路径是符号链接时删除链接”，已有测试 `TestLocalFSRemoveLink` 专门覆盖指向外部的链接。
- 证据：`TestHuntCheckpointRemoveLinks` 三个子用例均失败
- 修复方向：快照改为识别链接本身并记录其目标，回滚时重建链接。

### harness-12 Walk 起点不存在或不可读时返回 nil

- 严重度：P3　证据：已复现
- 位置：`harness/env/localfs.go:377-383`
- 触发条件：`Walk` 的起点不存在，或是无读权限的目录。
- 实际：起点本身的错误也被当作“不可读的条目”跳过，返回 nil。调用方无法区分“没有文件”与“目录不存在或读不了”。
- 预期：注释说明跳过是为了“不影响其余结果”，而起点出错时没有其余结果。
- 证据：`TestHuntWalkMissing`：`missing: err=<nil> n=0`、`locked: err=<nil> n=1`
- 影响范围：goagent-harness 在 `tools/coding/search_tools.go:107` 先 `Stat` 起点并把不存在报告为错误，但起点目录不可读时不会被挡住；直接使用 `Walk` 的调用方两种情况都受影响。
- 修复方向：`abs == base` 时返回该错误。

### harness-13 覆盖写入改变文件属组，未声明

- 严重度：P3　证据：已复现（属组）；属主变化为推断
- 位置：`harness/env/localfs.go:297-331`
- 触发条件：文件属组不同于新建文件的默认属组。
- 实际：rename 发布的新文件采用默认属组，但保留了原权限位。0640 的文件因此换了一组可读用户。以 root 运行时，同理属主会变成 root（未在 root 下实测）。
- 预期：类型文档列出了不保留的属性（inode、硬链接关系、扩展属性），没有列属主与属组。
- 证据：`TestHuntGroupLost`：expected gid `0xc`，actual `0x14`
- 修复方向：发布前尽力 chown 成原属主与属组，或在文档中补充声明。

### harness-14 Checkpointed 没有释放会话记录的途径

- 严重度：P3　证据：已确认
- 位置：`harness/env/checkpoint.go:33,65-83`
- 代码路径：`WriteFile`（103 行）与 `Remove`（126 行）经 `setOriginal` 把整个原文件内容存进 `originals[session]`；删除记录的 `deleteOriginal` 只有两个调用点，即 `Remove` 新建过的文件（129 行）与 `Revert` 成功（206 行）。没有“接受改动并丢弃快照”的方法。
- 实际：长期运行且按会话隔离的装配里，已结束会话的原文件内容一直留在内存，唯一的释放方式是撤销改动。`Observed` 有对应的 `ForgetSession`。
- 上游核对：单装配服务多会话是受支持的用法（合并审计 H-01）。单个文件最大可到读取上限 256 MiB。
- 修复方向：增加按会话丢弃记录的方法。

### harness-15 删除容器失败时不报告

- 严重度：P3　证据：已复现（假 docker 脚本）
- 位置：`harness/env/executor.go:202-206`
- 触发条件：ctx 结束时 `docker rm -f` 失败或超过 10 秒，例如守护进程繁忙。
- 实际：错误被丢弃，`Run` 只返回 ctx 错误，容器继续存在，调用方无从得知，也拿不到容器名。
- 预期：`Run` 的文档承诺“ctx 何时结束都不会留下容器”。
- 证据：`TestHuntDockerRmFailure`：`err=context deadline exceeded 残留=[goagent-env-d09e03bd079f]`（假脚本的状态文件，不是真实容器）
- 修复方向：把清理失败与容器名合并进返回的 error。

## 存疑

1. **Windows 上每次写入可能都报错**（`localfs.go:332-337`）。`dir.Sync()` 在 Windows 上对只读打开的目录句柄预计会失败，那样文件已写入却总是返回 error，再叠加 harness-03，`Checkpointed` 不会有任何记录。文档只承诺 Unix 行为，但 Makefile 的 `build-all` 会检查 Windows 编译。缺的证据：没有 Windows 环境。最短验证：在 Windows 上运行 `TestLocalFSWriteIntents`。
2. **跨会话回滚的语义**（`checkpoint.go:166-209`）。A 把 v0 改成 vA，B 再改成 vB，A 回滚得到 v0，B 的改动消失；B 随后回滚得到 vA，A 已撤销的内容又出现（`TestHuntCrossSessionRevert` 有输出）。这符合 `Revert` 的 godoc，但 CHANGELOG 第 154 行称按会话隔离是为了防止“`Revert` 误撤其他会话改动”。缺的证据：维护者的意图。最短验证：确认 A 先回滚时是否应因文件已被他人改动而拒绝。

## 已排除

- 路径逃逸（`..`、外部绝对路径、外部链接、悬空链接）：`abs` 与 `Remove` 都会拒绝，已有测试覆盖；解析与打开之间的竞态是文档声明的限制。
- 绕过 `ReadOnly`：写入与删除都被覆盖，叠加 `Observed`、`Checkpointed` 后仍返回 `ErrReadOnly`。
- 读取上限为 MaxInt64 时溢出：已用先读满再探测一个字节的方式处理。
- 临时文件残留或权限过宽：`CreateTemp` 初始为 0600，各错误路径都有 defer 删除；只有进程被强杀时残留。
- 覆盖只读（0444）文件：rename 发布的固有行为，权限位保持不变。
- 本机命令的进程组残留：正常退出和超时后都会结束整个进程组；setsid 脱离是文档声明的限制。
- 输出过多导致命令阻塞：超出上限的数据继续读取并丢弃，已有测试覆盖。
- 宿主环境变量泄漏给子进程：只传白名单与显式声明的变量；`environ()` 返回非 nil 切片，为空时也不会继承全部环境。
- `LocalExecutor.Env` 里的 `PATH` 不影响可执行文件查找：字段只承诺传给子进程，是 `os/exec` 的标准行为。
- Docker 参数注入：镜像名、网络等选项拒绝 `-` 开头，命令位于镜像名之后，根目录拒绝冒号。
- ctx 取消后 `docker create` 仍继续：有意设计，CHANGELOG 已声明上限 1 分钟。
- `Observed.Forget` 不规范化路径：传入 `./a.txt` 时不生效，但写入仍受版本条件保护，下游传的都是规范路径。
- `Checkpointed` 包在 `Observed` 外层会使先读后改失效：测试与下游都是 `Observed` 在外层，godoc 也按此描述。
- 回滚后留下空目录：文档只承诺处理文件；导致原文件无法恢复的情形已单列为 harness-05。

## 移交

无。
