# revision Bug 审核

审核基线：`374d2cf3`（`revision/` 工作区无未提交改动）。目录没有子目录，非测试文件共 2 个。

## 结论

> 主会话复核（12-28-2026 22:41:49）：1 条，已对照源码确认：新建归档目录后没有同步父目录；掉电后果没有实测。探测用例重跑全部通过。移交 `management/adapters` 的 1 条已并入 [management-sub.md](management-sub.md)，编号 management-sub-08。

P0×0、P1×0、P2×0、P3×1。

- `revision-01`（P3）：`Open` 新建归档目录后不同步父目录，掉电后可能整个归档目录丢失。总审计 D-08 已为 `core/durable`、`core/session` 修过同一问题，本包遗漏。
- 摘要覆盖范围、编码歧义、不可变性、并发发布和损坏检测都做了针对性探测，没有发现错误。
- 本包只有内容寻址归档，没有版本大小比较、激活或回滚逻辑；这些在 `management`，不属本次范围。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `revision/revision.go` | 301 | 是 | 无 |
| `revision/archive.go` | 339 | 是 | revision-01 |

测试文件 `revision_test.go`（385 行）、`archive_test.go`（455 行）也已读完，用于判断有意设计。

## 发现

### revision-01 `Open` 新建目录后未同步父目录，掉电可能丢失整个归档

- 严重度：P3
- 证据级别：已确认（缺少同步这一步的代码路径完整）。掉电丢失的后果没有实测，需要故障注入环境。
- 位置：`revision/archive.go:34`（`os.MkdirAll`），`revision/archive.go:316-326`（`syncDirectory` 只同步归档目录自身）
- 触发条件：`Open` 的目录（或其上级）原本不存在，由 `MkdirAll` 新建；随后 `Put` 返回成功；在文件系统自行落盘父目录之前掉电或系统崩溃。普通进程崩溃不受影响。
- 实际：
  1. `Open`（`archive.go:33-41`）调用 `MkdirAll` 后直接 `OpenRoot` 返回，没有同步父目录。
  2. `Put`（`archive.go:45-113`）同步临时文件（:85），`Link` 发布（:95），再同步归档目录（:109）后返回成功。
  3. 全程没有同步归档目录在父目录中的目录项。`fsync` 归档目录只保证它的内容，不保证父目录里指向它的条目；多级新建时每一级都是如此。
- 预期：`docs/guides/AGENT_REVISIONS_CN.md:33` 写明 `Put`“封存并持久保存”，返回成功后修订应能在掉电后按 ID 读取。否则管理层已持久化的 Version、Session 会引用不存在的归档。
- 对照：同类存储已经处理。`core/durable/file_store.go:50` 与 `core/session/file.go:82` 都调用 `mkdirAllSync`，逐级创建并同步父目录。总审计 D-08 标为已修复，但其模块清单只有这两个文件，不包含本包。
- 已尝试证伪：README 只要求“部署文件系统须支持硬链接和目录同步”，没有要求宿主预先创建并同步目录；上游 `management/adapters` 接收已打开的归档，也不会补同步。部分文件系统（例如常见的日志型文件系统）可能顺带落盘父目录项，所以实际发生概率低，定为 P3。
- 修复方向：`Open` 改为逐级创建并同步父目录，与 `mkdirAllSync` 行为一致。`IMPORT_LAYERING.md:50` 限制了本包可用的内部依赖，不能直接引用 `core`。

## 存疑

无。

## 已排除

探测代码在 `/private/tmp/claude-501/s/187260844782/scratchpad/revision/`（`probe_test.go`、`probe2_test.go`、`adapter_test.go`，经 `o.json` 注入）。

- **不同内容同摘要、同内容不同摘要**：摘要覆盖 `Definition` 全部字段和全部文件（`revision.go:125-132`），用带字段名的 JSON 编码，没有拼接歧义。随机生成 1459 份有效配置（含转义、Unicode、数字写法、键序变化），得到 511 个摘要，与 511 种语义一一对应。
- **map 顺序影响摘要**：`codec/json` 默认使用 v1 规则，键排序。同一随机测试覆盖了键序打乱。
- **孤立代理项被替换成 U+FFFD 导致碰撞**：`Strict` 直接拒绝，`{"a":"\ud800"}` 报 `invalid surrogate pair`。
- **`-0`、`1.0` 与 `1` 摘要不同**：文档声明数字保留原文。
- **`Put` 成功但 `Load` 失败**：以下输入均能往返：`Tools` 为 `null`、对象或字符串；HTML 与 U+2028 字符；JSON 深度恰为 128；定义恰为 4 MiB；单文件 16 MiB；归档总量临界；10000 个文件；无文件。
- **`Tools` 可以不是数组**：godoc 只约束 `Config` 必须为对象、nil `Tools` 规范为 `[]`，没有承诺数组校验。
- **`Runtime.Image` 可为 `@sha256:<摘要>` 而没有镜像名**：满足 README 写明的后缀约束；镜像引用由宿主解析，不会绑定到错误摘要。
- **原地修改已发布修订**：用 `Link` 发布，目标存在即失败；输入与返回值都是深复制。
- **并发 `Put` 或 `PruneTemp` 产生半成品**：`-race` 下以 0 时长持续回收，同时 4 个协程写入，没有竞态。成功的 `Put` 都能读取，失败的都是临时文件被回收，目录内对象全部有效，无残留临时文件。
- **发布后同步失败却返回错误**：README 已声明，相同内容可安全重试；去重路径会重新同步目录（`archive.go:62`、`:103`）。
- **读取时文件被替换**：打开后用 `SameFile` 复核，并校验摘要与规范字节。
- **超深路径使封存变慢**：`validateFiles`（`revision.go:266`）对每一级祖先调用 `path.Dir`。1000 个约 4 KiB、2047 级的路径实测 `Seal` 用时 5.0 秒，期间不响应取消。这种路径不是实际会出现的输入，输入又来自可信宿主，按性能问题处理，不上报。

## 移交

### `management/adapters`：发布校验通过的修订可能永远无法构建（建议 P3，已复现）

- 位置：`management/adapters/archived.go:76-131`（`validateRevision`）与 `:186-234`（`Build` 的物化、发现阶段）。
- 触发条件：修订符合 `revision` 的限制，但超出物化或 `skills.Discover` 的限制。例如技能数超过 `constants.SkillMaxCount`（2000），或某个路径分量超过文件系统名称上限（常见为 255 字节）。`revision` 只限制整条路径 4096 字节，`TestSealEnforcesLimits` 明确接受单分量 4096 字节，所以归档本身不算错。
- 实际：保存与发布使用的 `Validate` 通过，`Build` 每次都失败，并且被包装成 `RetryableBuildError`（`archived.go:179`）。`management/worker.go:866-869` 据此把任务标为 `build_unavailable` 等待重试，而这个错误是确定性的。
- 预期：发布门禁应拒绝确定无法物化的修订，或不把确定性失败标为可重试。
- 输出（`TestProbeSealedButUnbuildable`，长文件名有省略）：

```
路径分量300字节
    Validate: <nil>
    Build: *management.RetryableBuildError 本次构建未执行任务，可安全重试：openat xxxx…
2001个技能
    Validate: <nil>
    Build: *management.RetryableBuildError 本次构建未执行任务，可安全重试：skill count limit exceeded
对照
    Validate: <nil>
    Build: *errors.joinError 已到达宿主 Build
```

- 未验证：没有启动真实 Worker 观察反复重试，该段依据代码与指南中“延迟重试”的说明。

## 验证记录

- `env -u GOROOT go test -race -count=1 ./revision/`：通过。
- 本次探测测试全部运行完成；`revision` 的探测没有失败项。
