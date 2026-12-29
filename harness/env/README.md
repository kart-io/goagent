# harness/env — 执行环境能力接口

Agent 工具访问文件与执行命令的统一接口。工具只依赖接口，替换实现即可把全部工具整体迁移到容器或远程沙箱。

| 接口 | 作用 | 实现 |
|---|---|---|
| `FileSystem` | 工作区内的 `Resolve`/`Stat`/`ReadFile`/`WriteFile`/`Remove`/`Walk`，路径为相对工作区根目录、以 `/` 分隔 | `LocalFS` |
| `Executor` | 在工作区内执行命令，声明 `Capabilities`（Remote、Container、Network、ReadOnlyRoot） | `LocalExecutor`、`DockerExecutor` |

包装器（叠加在任意 `FileSystem` 上，`NewObserved`、`NewCheckpointed`、`ReadOnly` 构造）：

| 包装器 | 作用 |
|---|---|
| `Observed` | 先读后改（按 ctx 会话 ID 隔离）：修改已存在的文件前当前会话必须 `ReadFile` 过，写入以读到的版本为条件（`ErrNotObserved`、`ErrStale`），读过后文件被移走或删除也返回 `ErrStale` 并清除该记录，再次写入按新建处理；`Peek` 读取但不记录，`Forget` 清除全部会话记录，`ForgetSession` 清除当前会话记录；交接成员按自己的会话判断 |
| `Checkpointed` | 首次写入或删除前按会话保存原状态，`ChangesFor(ctx)` 列出当前会话改动，`Changes()` 列出全部会话改动并集，`Revert(ctx, paths...)` 回滚当前会话改动，`ForgetSession(ctx, paths...)` 接受改动并释放保存的原始内容（原始内容一直留在内存中，长期运行的宿主应在会话结束时调用）；交接成员的改动计入最外层委派方的会话 |
| `ReadOnly(fs)` | 写入与删除返回 `ErrReadOnly`，读取照常 |

## 约定

- **路径限定**：`LocalFS` 每次操作都重新解析路径并检查仍在工作区内，路径已被换成指向工作区外的符号链接时返回 `ErrOutsideWorkspace`；解析与打开之间仍有被替换的窗口，不能防御并发篡改工作区的进程。`Remove`（含两个包装器）删除链接本身。macOS 大小写不敏感的卷上，已存在的条目按磁盘上的大小写返回路径（`readme.md` 解析为 `README.md`），同一文件共用一把写入锁、一条观察记录和一条回滚记录。
- **条件写入**：`WriteIntent.CreateIfAbsent` 要求文件不存在（`ErrExists`），`IfVersion` 要求版本一致（`ErrStale`）。同进程所有 `LocalFS` 实例按解析后的绝对路径协调写入与删除，包括不同实例和重叠根目录。`IfVersion` 的检查与写入只对这些协作调用原子；直接 `os.WriteFile`、编辑器、命令执行器及其他进程不参与协调，版本比较只能发现检查前的修改。需要跨进程 CAS 时应使用提供该协调协议的 `FileSystem` 实现。
- **文件发布**：Unix 本地文件系统上，在目标同目录写临时文件、设置权限、同步并关闭后，以 rename 替换目标；`CreateIfAbsent` 通过硬链接原子发布，即使外部进程抢先创建目标也不会覆盖它。发布前失败不截断旧文件，已打开的读者仍可读完整旧版本；发布后同步父目录。目录同步等发布后操作失败时会返回 error，但新内容可能已经可见，应重新读取确认。新建的多层父目录不提供整棵目录树的断电持久性保证。底层文件系统须支持相应的 rename、硬链接和同步语义。
- **替换语义**：保留或显式设置权限位（`Perm` 为 0 时保留原权限，新文件为 0644），符号链接仍写入解析后的目标；替换更换 inode，其他硬链接仍指向旧内容，不保留原文件的所有者、属组、ACL 与扩展属性。
- **读取**：`LocalFS.ReadFile` 只读普通文件，目录、FIFO、设备等返回 error，不会阻塞在无写端的 FIFO 上；单个文件默认上限 256 MiB，可用 `NewLocalFS(root, env.WithReadLimit(n))` 调整（须为正数），超出返回 error。`IfVersion` 写入读取旧版本时同样受此限制。
- **遍历**：`LocalFS.Walk` 的起点不存在或不可读时返回 error；其下不可读的条目跳过，不影响其余结果。
- **版本**：内容的 SHA-256，内容相同则版本相同。
- **命令**：非零退出返回 `Result` 与 nil；未能启动或 ctx 结束才返回 error，`Result` 可带已产生的输出。`Command.Dir` 须是工作区内已存在的目录，否则返回 error，不会创建它。默认采集最多 4 MiB 合并输出（可通过 `MaxOutputBytes` 调整），超出后继续排空管道以免阻塞子进程，同时将 `Result.Truncated` 置为 true。
  - `LocalExecutor`：Unix 上命令在独立进程组运行，结束或超时后结束整个进程组（`setsid` 脱离进程组的进程除外）；命令退出后遗留的后台进程最多再等 1 秒输出。
  - `DockerExecutor`：一次性容器，工作区挂载到 `/workspace`，默认 `--network none`、`--cap-drop ALL`、`--security-opt no-new-privileges`，以宿主机 uid:gid 运行并设 `HOME=/tmp`，`Argv[0]` 覆盖镜像自带的 `ENTRYPOINT`；docker 自身失败（守护进程不可用、镜像拉取失败、网络或运行时无效）返回 error，找不到命令与不可执行仍是退出码 127、126；每次执行后删除容器及其匿名卷，删除失败时返回含容器名的 error（`Result` 仍是命令的结果）；容器不带 `--rm`，宿主进程崩溃时须自行清理名称以 `goagent-env-` 开头的容器；可选启用 `ReadOnlyRootFS`（`--read-only` + 有界 `--tmpfs /tmp:rw,noexec,nosuid`，注意 `noexec` 会阻止 `go test`/`go run` 等在 `/tmp` 直接执行临时二进制，需配合可执行临时目录或关闭该项）、`Runtime`（如 gVisor `runsc`）及 `Memory`/`CPUs`/`PIDsLimit` 配额。容器先创建再启动，创建不随 ctx 取消（上限 1 分钟），所以取消最多晚一次创建的时间返回；镜像不在本地时先拉取，拉取可以取消。`Image` 或选项值以 `-` 开头时直接报错，不调用 docker。
- **回滚**：`Checkpointed` 只记录经它写入的改动；写入报错且文件没有改动时不留记录，发布后才出错或无法确认是否已改动时保留记录，仍可回滚；新建后又删除的文件不再列入改动；被删除的符号链接恢复为普通文件，内容取目标在会话首次修改前的内容；目标悬空、在工作区外或不是可读普通文件的链接可以删除并列入改动，但 `Revert` 对它报错，须自行重建；原文件的位置变成目录时，回滚先删除其中由本会话新建的文件，目录为空才删除并写回原文件，还有其他内容时报错并保留；回滚经底层 `FileSystem`，因此同样受路径限定，文件或其父目录后来被换成符号链接（包括指向工作区内的）时，该文件回滚失败并保留记录，不会改写链接目标，其余文件照常。核对与写入之间仍有被替换的窗口。

## 测试

```bash
go test ./harness/env/
GOAGENT_ENV_DOCKER_IMAGE=alpine:3 go test -run Docker ./harness/env/
```
