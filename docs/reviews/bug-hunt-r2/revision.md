# revision Bug 审核（第二轮）

## 结论

- 盲审：P0×0、P1×0、P2×1、P3×1，共 2 条，均已复现；存疑 0 条；移交 1 条（`management/adapters`，含 3 个触发条件）。
- 对比后：成立 1 条（P3×1，即 r2-01 / revision-01）；两轮一致 1、第一轮独有成立 0、否定 0、未定 0、第二轮新增 0。盲审的 r2-02 事实可复现，但对比后撤回，不计入数量。
- 最重要的一条：`Open` 新建归档目录后不同步父目录，`Put` 返回成功的修订在断电后可能随整个目录消失（revision-r2-01）。

说明：本包只有内容寻址归档，没有发布、灰度比例或回滚状态机；发布的条件写入在 `management/agent.go:60-90`，只作为调用方核对，未作完整审核。
阶段一未查看第一轮结果，也未查询历史记忆；本会话没有收到钩子注入的历史标题。README 进度表中其他目录的数量统计属于规程文件内容，不含本目录结论。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `revision/revision.go` | 301 | 是 | 1 条（r2-02） |
| `revision/archive.go` | 339 | 是 | 1 条（r2-01） |
| `revision/README.md` | 30 | 是 | 契约依据 |
| `revision/revision_test.go`、`revision/archive_test.go` | 385、455 | 是 | 判断设计意图；`go test -race ./revision/` 通过 |

目录外为核实而读：`management/adapters/archived.go`、`management/revision.go`、`codec/json/json.go`、`skills/parse.go`、`docs/guides/AGENT_REVISIONS_CN.md` 全文；`management/worker.go`、`management/agent.go`、`skills/catalog.go` 仅读相关段落。

## 发现

### revision-r2-01 新建归档目录的目录项从未持久化，`Put` 成功后仍可能整体丢失

- 严重度：P2；证据：已复现（记录实际 fsync 目标；未做真实断电）。
- 位置：`revision/archive.go:34`（`MkdirAll` 后不同步父目录）、`revision/archive.go:109`、`316-326`（只同步归档目录自身）。
- 触发条件：`Open` 的目录（或其上级）尚不存在；`Put` 返回成功后，在操作系统自行回写父目录之前断电或内核崩溃。
- 路径：`Open` → `os.MkdirAll`（:34）新建一级或多级目录 → `Put` 同步临时文件（:85）、`Link`（:95）、`syncDirectory`（:109）只打开 `"."`（:317）→ 返回成功。包内只有 :85 与 :322 两处 `Sync`，没有任何一处覆盖父目录；调用方也没有得到需自行同步的提示。
- 实际：归档对象已落盘，但指向归档目录的目录项没有持久化保证，恢复后目录可能不存在，`Load` 返回 `ErrNotExist`，引用该修订的 Version、Session、Task 无法构建。
- 预期：README 写明“最后同步目录”，指南写明 `Put`“封存并持久保存”。仓库内同类代码都处理了这一点：`core/durable/file_store.go:478-512`、`core/session/file.go:455-476` 逐级同步新建目录的父目录，`core/internal/txnlog/txnlog.go:120-125` 同步父目录。
- 证伪尝试：部分文件系统（如 ext4 日志模式）在 fsync 新目录时会连带提交父目录项，属实现行为，README 只要求“支持硬链接和目录同步”，不能依赖。
- 复现：用草稿目录中的 Go 工具链副本给 `os.File.Sync` 加记录钩子，断言新建目录的父目录被同步过。

```bash
cd /Users/costalong/code/go/src/github.com/kart-io/goagent
D=/private/tmp/claude-501/s/907756126884/scratchpad/r2/revision
GOWORK=off GOROOT=$D/goroot GOTOOLCHAIN=local $D/goroot/bin/go test -count=1 -overlay=$D/overlay_sync.json -run '^TestR2NewArchiveDirParentSynced$' -v ./revision/
```

```
zz_r2_sync_test.go:36: 目录 data/archive 已 fsync=true
zz_r2_sync_test.go:36: 目录 data         已 fsync=false
zz_r2_sync_test.go:36: 目录 .            已 fsync=false
zz_r2_sync_test.go:39: Put 已返回成功，但新建归档目录的目录项从未持久化
--- FAIL: TestR2NewArchiveDirParentSynced (0.02s)
```

- 修复方向：`Open` 逐级创建缺失目录，每建一级同步其父目录，可复用现有两处实现的做法；同步失败时 `Open` 返回错误。

### revision-r2-02 限额之内的深路径使祖先检查按深度平方耗时，且不响应取消

- 严重度：P3；证据：已复现。
- 位置：`revision/revision.go:266-270`。
- 触发条件：`files` 含大量深层路径，但路径长度（≤4096）、文件数（≤10000）、归档大小（≤64 MiB）都合法。
- 路径：`Put`（`archive.go:54`）或 `Load`（`archive.go:237`）→ `Seal`（`revision.go:98`）→ `validateFiles` 对每个文件逐级 `path.Dir`；每级重新 `Clean` 并对整段前缀求哈希，单个文件的开销约为 路径长度 × 层数。`Seal` 不接收 ctx，`Put` 直到 :58 才再次检查。
- 实际：500 个 4086 字节、2040 层的空文件（约 2 MiB 路径）使 `Put` 耗时约 2.8 秒，200ms 的截止时间不起作用；同样长度和数量的单层路径只需约 8 毫秒。一次盲审探测中 1000 个深路径的 `Seal` 为 8.4 秒。期间持有读锁，`Close` 同样被阻塞；归档后每次 `Load`、`Verify` 都重复该开销。
- 预期：README 只把“已进行的文件系统调用或锁等待”列为不响应取消的情形，不含纯计算；包注释称“有界”。同文件的 `archive_test.go` 中 `TestFileArchiveLongJSONKeyWithArray` 说明这类放大是有意避免的。
- 复现：

```bash
GOWORK=off go test -count=1 -overlay=$D/overlay.json -run '^TestR2DeepPathsIgnoreDeadline$' -v ./revision/
```

```
zz_r2_test.go:79: 对照：500 个同长度单层路径 Seal 耗时 7.9805ms
zz_r2_test.go:85: 500 个深路径（约 2 MiB 路径字节）：耗时 2.757946166s，err=context deadline exceeded
zz_r2_test.go:87: 截止时间 200ms，Put 实际 2.757946166s 后才返回
--- FAIL: TestR2DeepPathsIgnoreDeadline (2.77s)
```

- 修复方向：限制路径层数，或记录已检查过的祖先并提前结束；只补 ctx 检查不能消除 `Verify` 的开销。

## 存疑

无。

## 已排除

- 指纹遗漏字段：`Seal` 对 `Definition` 全部字段和 `Files` 全部字节求摘要（`revision.go:125-132`）；`Runtime` 的 `omitempty` 字段由 `kind` 约束，不产生歧义。
- 指纹不稳定：映射按键排序；含 `<&>`、U+2028、NUL、转义斜线、代理对、`-0`、`1E+5` 的往返探测通过，孤立代理项被拒绝。
- 限额边界不一致（能 `Put` 不能 `Load`）：JSON 深度 128、定义恰为 4 MiB、单文件 16 MiB、文件数 10000、归档接近 64 MiB 的往返均通过；定义 4 MiB+1 被拒绝。
- 共享可变状态：输入、返回值与磁盘互相独立，现有测试已覆盖，且 `Put` 返回的是 `Seal` 的独立副本。
- 并发 `Put` 覆盖或读到半写对象：临时文件先同步，`Link` 不覆盖已有目标；同内容竞争者走 `ErrExist` 分支重新校验。
- 发布后同步失败返回错误：README 写明，相同内容可重试，重试走去重分支并再次同步目录。
- `PruneTemp` 删除在途临时文件：README 与 godoc 已写明；`Link` 返回错误，不会误报成功。
- `PruneTemp` 在归档目录改名或进程切换工作目录后漏删（怀疑 `DirEntry.Info` 按路径字符串 lstat）：不成立。go1.27.5 对 `os.Root` 打开的目录改用 `lstatat`（`os/file_unix.go:475-482`），`TestR2PruneTempAfterRename`、`TestR2PruneTempAfterChdir` 通过。
- 显式 `Tools: null` 与缺省 `Tools` 摘要不同：README 只承诺缺省值规范为 `[]`。
- OCI `Image` 只有 `@sha256:<摘要>` 而无镜像名仍通过：符合 README 字面规则；且宿主必须注册完全相同的 `Runtime` 才能加载，不会误选其他程序。

## 移交

- **`management/adapters`（建议 P3，已复现）**：归档通过 `Seal` 和 `ArchivedFactory.ValidateRevision`，即通过保存与发布门禁，但 `Build` 物化时必然失败，且被标为 `RetryableBuildError`（`archived.go:178-180`），`worker.go:866-868` 据此恢复原命令并延迟重试，不能自行恢复。三个触发条件：
  1. 声明超过 2000 个技能：`Seal` 不限制，`skills/catalog.go:199` 拒绝。
  2. 单个路径分量超过文件系统上限（常见 255 字节）：`validPath` 只限制总长 4096。
  3. 仅大小写不同的两个文件，在不区分大小写的文件系统（macOS 默认）上物化：`O_EXCL` 报 `file exists`。

  复现：`GOWORK=off go test -count=1 -overlay=$D/overlay_adapters.json -run '^TestR2' -v ./management/adapters/`，三个测试均失败，输出分别为 `skill count limit exceeded`、`openat xxx…`（300 字节分量）、`openat README.md: file exists`，且 `Build 可重试=true`。

## 与第一轮对比

| 第一轮编号 | 第二轮编号 | 归类 | 核实依据 |
|---|---|---|---|
| revision-01（P3） | revision-r2-01（盲审 P2） | 两轮一致 | 取 **P3**：需要首次新建目录与断电两个条件同时出现，常见日志型文件系统多会顺带落盘；同类问题 D-08（`GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md:803-812`）也定为 P3，且只修了 `core/durable`、`core/session`，未覆盖本包。本轮补上了第一轮缺的动态证据：实际 fsync 目标中没有父目录 |
| 已排除项“超深路径使封存变慢” | revision-r2-02（盲审 P3） | 撤回，改列已排除 | 两轮测得的事实一致（第一轮 1000 个路径 5.0 秒，本轮 8.4 秒，均不响应取消），分歧只在是否算 bug。复核：仓库内非测试代码只有 `management/adapters/archived.go:91,100`、`management/revision.go:35` 调用 `Seal`/`Verify`，输入来自宿主已归档的修订，没有不可信入口；README 也没有承诺计算阶段响应取消。约 2000 层的路径没有实际场景，按规程第 4 条属于“可以更健壮” |

- 第一轮存疑项：无。
- 第二轮新增：无。
- 移交项查重：已由第一轮登记为 `management-sub-08`（P3），第二轮 `management-sub.md` 归为“第一轮独有·成立”。技能数与路径分量两个触发条件重复；仅大小写不同的文件名在 macOS 上冲突是同一问题的新触发条件，建议并入该条，不另计。
- 第一轮“已排除”中的其余各项与本轮核实结果没有冲突。其 1459 份随机配置测试和 `PruneTemp` 并发测试本轮没有重跑。

## 复现文件

目录 `/private/tmp/claude-501/s/907756126884/scratchpad/r2/revision/`：`sync_test.go`（r2-01，依赖 `goroot/` 中加了 `SyncHook` 的 Go 1.27.5 副本，改动仅在 `src/os/file_posix.go`）、`revision_r2_test.go`（r2-02 与 `PruneTemp` 排除项）、`adapters_test.go`（移交项）、`probe_test.go`（边界探测，用 `overlay_probe.json`，全部通过）。

## 主会话复核

- 重跑 r2-01（带 fsync 记录钩子的工具链副本，与原工具链仅 `src/os/file_posix.go` 不同）与移交项的三个测试，结果与报告一致；`./revision/` 现有测试加 `-race` 通过。r2-02 未重跑。
- 对读 `archive.go:33-42`、`:46-115`：只同步归档目录自身，`Open` 新建目录后没有同步父目录。未做真实断电测试，维持 P3。
- 同意撤回 r2-02：输入来自宿主自己的归档，README 未承诺计算阶段响应取消。
- 移交项的“仅大小写不同的文件名”已补记到 `management-sub-08`，不另计。
- 统一口径：成立 1 条（P3×1），两轮一致 1，第一轮独有成立 0，否定 0，新增 0。
