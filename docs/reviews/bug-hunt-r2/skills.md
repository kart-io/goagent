# skills Bug 审核（第二轮）

## 结论

- 盲审：P0×0、P1×0、P2×4、P3×2，共 6 条，全部已复现；存疑 1 条。
- 对比后：成立 6 条（P2×4、P3×2）。两轮一致 5，第一轮独有·成立 0，不成立 0，未定 0；第二轮新增 1（`skills-r2-05`，第一轮列为存疑，本轮判定成立）。
- 最重要的 3 条：
  1. `skills-r2-01`：`DiscoverFS` 遇到 FIFO 永久阻塞，ctx、`Close`、`List` 都无法脱身。
  2. `skills-r2-02`：`DiscoverFS` 只调用一次 `ReadDir(n)`，合法的短批次会让技能和资源静默丢失。
  3. `skills-r2-03`：高优先级来源的 `SKILL.md` 是悬空链接时被当成“没有技能”，静默换成低优先级同名技能。

盲审说明：阶段一未打开 `docs/reviews/` 下其他报告、项目纪要或历史记忆。两处例外：一次 `git log --oneline -1` 显示了一行提交标题“复核第二轮 llm 审核报告”；规程 README 的进度表含其他目录的统计数字。两者都不含本目录的发现。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `skills/catalog.go` | 485 | 是 | r2-03、r2-05 |
| `skills/fs.go` | 101 | 是 | r2-01、r2-02、r2-06 |
| `skills/parse.go` | 164 | 是 | r2-04 |
| `skills/prompt.go` | 21 | 是 | 无 |

另读了本目录全部测试，以及 `codec/yaml`、`constants/skills.go`、`tools/skill/tool.go`、`management/adapters/archived.go`、`docs/guides/SKILLS_CN.md`，用于核实契约和调用链。

## 发现

复现文件：`/private/tmp/claude-501/s/907756126884/scratchpad/r2/skills/r2_test.go`，overlay 在同目录 `overlay.json`。在仓库根目录运行（所有 `TestR2*` 目前都应失败）：

```sh
GOWORK=off go test -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/skills/overlay.json -run '^TestR2' -v ./skills/
```

基线对照 `GOWORK=off go test -race ./skills/ ./tools/skill/` 通过。平台 darwin/arm64，go1.27.5。

### skills-r2-01 DiscoverFS 遇到 FIFO 永久阻塞，并锁死整个 Catalog

- 严重度：P2；证据：已复现
- 位置：`skills/fs.go:74`（先 `Open`，到 `:79` 才 `Stat`）；对照 `skills/catalog.go:395-397`
- 触发条件：用 `DiscoverFS(ctx, root.FS(), …)`（godoc 推荐用法），技能目录里有 FIFO。`ReadReference` 指名该文件，或 `SKILL.md` 本身是 FIFO。`load_skill` 的 `file` 参数由模型给出，直达 `ReadReference`。
- 实际：`fsys.Open` 以阻塞方式打开 FIFO，等待写入者。`ReadReference` 持有读锁（`catalog.go:303`），所以 `Close` 等写锁不返回；`Close` 排队后，新的 `List`/`Load` 也被挡住。ctx 超时无效。
- 预期：`docs/guides/SKILLS_CN.md`“文件边界”：“读取只允许普通文件；FIFO 不会等待写入者”。`Discover` 对同一目录立即返回 “regular file” 错误。
- 复现：`TestR2FSFifoBlocks`、`TestR2FSFifoManifestBlocksDiscovery`

```
ctx 已超时 1.8s，ReadReference 仍阻塞在 FIFO 的 open
Close 也被阻塞
Close 排队后 List 也被阻塞
ctx 已超时，DiscoverFS 仍阻塞
```

- 修复方向：`fsSource.readFile` 打开前先 `fs.Stat` 并拒绝非普通文件，打开后保留现有的 `Stat` 检查。检查与打开之间的替换竞态无法用通用 `fs.FS` 消除，应在 godoc 写明。

### skills-r2-02 DiscoverFS 把一次短批次 ReadDir 当成完整目录

- 严重度：P2；证据：已复现
- 位置：`skills/fs.go:62-66`
- 触发条件：`fs.FS` 的 `ReadDir(n)` 返回少于 n 项且 `err == nil`。`fs.ReadDirFile` 的约定是“最多 n 项”，目录结束以 `io.EOF` 表示，所以分页实现（对象存储、远程目录等）合法。标准库的 `os`、`embed`、`fstest.MapFS` 会一次填满，不触发。
- 实际：只调用一次，其余条目丢弃，返回成功。技能缺失，`Load` 的 `Files` 缺项，条目上限也按不完整的数量计算。
- 预期：返回完整结果或报错；指南写明“超限返回错误，不静默截断”。
- 复现：`TestR2FSShortReadDirTruncates`，测试用的 FS 先通过了标准库 `fstest.TestFS`：

```
发现的技能：[alpha]          （应为 [alpha beta]）
alpha 的资源：[]             （应为 [a.md b.md]）
```

- 修复方向：循环读取，直到 `io.EOF`、空批次或超出 `remaining`。

### skills-r2-03 SKILL.md 为悬空链接时被静默跳过，低优先级同名技能顶替

- 严重度：P2；证据：已复现
- 位置：`skills/catalog.go:185-187`
- 触发条件：来源 A 的 `deploy/SKILL.md` 是目标缺失的符号链接（例如更新时目标被改名），来源 B 有同名技能。
- 实际：打开链接返回 `fs.ErrNotExist`，与“目录里没有 SKILL.md”走同一分支。`Discover` 成功，选中来源 B 的版本。没有来源 B 时，该技能无声消失。
- 预期：指南与 `Discover` 的 godoc：只有“无 SKILL.md 的目录”被跳过，“不可读的技能使整次发现失败”，同名保留第一个来源。这里的 `SKILL.md` 条目存在但不可读。
- 复现：`TestR2DanglingManifestFallsThrough`

```
预期发现失败，实际采用 "low priority"
```

- 修复方向：读 `SKILL.md` 得到 `ErrNotExist` 时，确认该条目确实不存在（`Root.Lstat`，或 FS 的目录列表）再跳过，否则返回错误。

### skills-r2-04 MaxFileBytes 同时改写 frontmatter 展开预算，收紧时误拒小文件

- 严重度：P2；证据：已复现
- 位置：`skills/parse.go:85`；预算算法见 `codec/yaml/mapping.go:15-24`（每个标量计 `6*字节数+16`）
- 触发条件：设置较小的 `MaxFileBytes`，而描述较长。
- 实际：文件上限被原样当作展开预算。737 字节的文件在 4096 字节上限下被拒，并使整次发现失败。描述 700 字符，低于默认的 1024。反方向，`Unlimited` 把预算提到约 2 GiB，默认会拒绝的别名放大输入被接受（100 KB 展开成 16.8 MB）；这一半可以辩称是调用方主动放开，不单独计数。
- 预期：`MaxFileBytes` 的 godoc 只说限制单个 SKILL.md 和引用文件的大小；指南把展开估算列为独立的 1 MiB 上限。
- 复现：`TestR2MaxFileBytesTightRejectsSmall`、`TestR2MaxFileBytesUnlimitedDropsAliasBudget`

```
文件 737 字节，上限 4096
skill s/demo/SKILL.md: invalid skill frontmatter: expanded YAML mapping exceeds byte budget
输入 100540 字节，展开元数据 16842752 字节仍被接受
```

- 修复方向：展开预算独立于文件上限，固定使用默认值；确需放开时另设选项。注意 `DecodeMapping` 还用同一个值限制输入长度，放开文件上限后大 frontmatter 会先撞到它。

### skills-r2-05 ReadReference("SKILL.md") 绕过正文快照

- 严重度：P3；证据：已复现
- 位置：`skills/catalog.go:302-330`（没有排除 `ManifestFile`；而 `resourceFiles` 在 `:480` 把它排除在资源之外）
- 触发条件：发现之后磁盘上的 `SKILL.md` 被修改，调用方或模型以 `file="SKILL.md"` 读取。
- 实际：返回磁盘上的新全文，与 `Load` 的正文和 `Metadata.Digest` 不符，且按 4 MiB 的引用上限读取。按 Digest 固定版本的宿主会把未固定的说明交给模型。
- 预期：指南：“元数据和正文是发现时的快照”，“需要更新正文时应重新 Discover”；只有资源是按需读取。
- 复现：`TestR2ManifestReferenceBypassesSnapshot`

```
"…\n---\nnew instructions" does not contain "old instructions"
```

- 修复方向：对根目录的 `SKILL.md` 返回缓存原文，或拒绝读取并提示使用 `Load`。

### skills-r2-06 DiscoverFS 改写 URL 形式的来源标签

- 严重度：P3；证据：已复现
- 位置：`skills/fs.go:38`
- 触发条件：`source` 含 `//` 或 `..`，例如 `embed://builtin`。
- 实际：`path.Join` 清理标签，`Metadata.Source` 变为 `embed:/builtin/demo/SKILL.md`。只影响追踪，不影响读取。
- 预期：godoc 写明格式是 `<source>/<name>/SKILL.md`。
- 复现：`TestR2SourceLabelMangled`
- 修复方向：直接拼接标签与 `path.Join(skill, ManifestFile)`，标签为空时省略分隔符。

## 存疑

- **S1 Select 子集经同根链接读到其他技能**：`DiscoverFS(root.FS())` 之后 `Select("alpha")`，若 `alpha/link -> ../beta/secret`，`ReadReference("alpha","link")` 返回 beta 的内容（`TestR2SelectCrossSkillLink` 实际输出 `data="beta-secret" err=<nil>`；`Discover` 拒绝同一链接）。行为已证实，但契约互相冲突：`Select` 的 godoc 说“cannot reach any other skill”，`DiscoverFS` 的 godoc 说链接由 fsys 决定、`os.Root.FS()` 只限制在根目录内。缺少哪一条优先的依据。最短验证：由维护者确认 `Select` 的隔离是否覆盖 `fs.FS` 来源；若覆盖则为 P2。

## 已排除

- 路径穿越：`catalog.go:309-322` 在清理前拒绝 `..`、绝对路径、反斜线、NUL；`Discover` 来源再由 `os.Root` 限制。`os.DirFS` 不设边界是写明的取舍。
- 目录在列举后被换成 FIFO 或链接：`openChild` 用 `name/.` 打开，FIFO 不阻塞；换成的链接仍受来源根目录约束。
- 句柄泄漏：错误、`ErrNotExist`、同名覆盖、数量超限各分支都会关闭子目录句柄或经 `c.Close()` 释放。
- 并发：`state` 由子集共享，读操作持读锁，元数据返回副本；没有嵌套读锁。`-race` 测试通过。
- 换行、BOM、UTF-8：摘要在去 BOM 之前计算；分隔符要求整行；非法 UTF-8 被拒；长度按字符计数，不截断，无切断多字节字符的问题。
- 提示词注入新行：名称受正则限制，描述经 `strings.Fields` 压成一行。
- YAML 1.1 布尔、重复键、合并键、`!!binary`、null：按指南拒绝。
- 一个坏技能使整次发现失败、Load 枚举失败时不返回正文、持有大量句柄、摘要不含资源：指南写明的取舍。
- `SkillMaxCount` 不能用选项放开：选项列表未承诺，指南写明最多 2000 个。
- 非 UTF-8 文件名使 `DiscoverFS` 失败：`fs.ValidPath` 是 `fs.FS` 自身的约定。

## 移交

无。

## 与第一轮对比

`skills/` 与 `codec/yaml/` 自基线 `093f5ff1` 起无改动，两轮审的是同一份代码。盲审发现未删改。

| 第一轮编号 | 第二轮编号 | 归类 | 核实依据 |
|---|---|---|---|
| skills-01（P2） | r2-01（P2） | 两轮一致 | `skills/fs.go:74` 先打开后检查；两个 FIFO 测试均失败，`Discover` 对照立即拒绝。取 P2：需要受信来源里存在 FIFO |
| skills-02（P2） | r2-03（P2） | 两轮一致 | `skills/catalog.go:185-187`；测试得到低优先级版本且无错误。取 P2 |
| skills-03（P2） | r2-04（P2） | 两轮一致 | `skills/catalog.go:226` → `skills/parse.go:85` → `codec/yaml/mapping.go`；本轮用 737 字节文件、4096 上限独立复现。取 P2。本轮另记录了 `Unlimited` 使展开预算同步放宽。第一轮建议“文件上限更大时放宽预算”，会保留这一现象，修复时需明确取舍 |
| skills-04（P3） | r2-02（P2） | 两轮一致 | `skills/fs.go:62` 只调用一次。建议取 P2：`DiscoverFS` 的契约就是接受通用 `fs.FS`，测试用 FS 通过了 `fstest.TestFS`，后果是技能静默缺失，符合“边界条件下出错”。第一轮指出没有标准库实现会触发，本轮同样未找到；若只按现有实现的可达性计，则为 P3 |
| skills-05（P3） | r2-06（P3） | 两轮一致 | `skills/fs.go:38`；`embed://builtin` 变为 `embed:/builtin`。取 P3 |

### 第二轮新增

- `skills-r2-05`（P3）：第一轮已发现该行为，因契约依据不足列为存疑，见下。

查重：`BUG_HUNT_REPORT.md` 只列 skills-01 至 05；`GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md`（含 §10）和 `doc/项目纪要-costa.md` 没有关于 r2-05 的推迟或取舍记录。

### 第一轮存疑项

- **`ReadReference(name, "SKILL.md")` 返回磁盘当前内容**：成立，即 `skills-r2-05`，P3。补充的契约依据：
  1. 指南把正文与“资源”分成两类，只有资源按需读取；`skills/catalog.go:480` 把根目录的 `SKILL.md` 排除在资源列表之外，说明它不是资源。
  2. `tools/skill/tool.go:24` 说明 `file` 用于读取“技能目录里的其他文件”。
  3. `Metadata.Digest` 覆盖的正是 `SKILL.md` 全文，同一 Catalog 却能返回与该摘要不符的全文。

本轮存疑项 S1（`Select` 子集经同根链接读到其他技能）第一轮未提及，仍存疑，不计入数量。

## 主会话复核

- 重跑全部 `TestR2*`，结果与报告一致：均失败，即行为已复现，其中 `TestR2SelectCrossSkillLink` 对应存疑项 S1，不计数。
- 已对读源码：`fs.go:74` 先打开后检查，而 `catalog.go:397` 用 `O_NONBLOCK`（r2-01）；`fs.go:62` 只读一批（r2-02）；`catalog.go:185` 对任何 `ErrNotExist` 都跳过（r2-03）；`parse.go:85` 把文件上限当展开预算（r2-04）；`ReadReference` 没有排除 `SKILL.md`（r2-05）；`fs.go:38` 用 `path.Join` 处理标签（r2-06）。
- 契约引文已核对：`docs/guides/SKILLS_CN.md:49`、`:54`、`:57`、`:79`、`:81`、`:83`。
- `r2-02` 采纳 P2（第一轮为 P3）：输入是合法的 `fs.FS`，后果是技能静默缺失，违反“不静默截断”。限制是两轮都没找到会触发它的标准库实现，只影响自定义 `fs.FS`。
- S1 仍存疑：`Select` 与 `DiscoverFS` 的 godoc 冲突，需维护者确认以哪条为准；若隔离应覆盖 `fs.FS` 来源，则为 P2。
- 统一口径：成立 6 条（P2×4、P3×2），两轮一致 5，第一轮独有 0，否定 0，新增 1（`r2-05`，第一轮存疑转成立）。
