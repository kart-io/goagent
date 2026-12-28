# skills Bug 审核

范围：`skills/` 全部非测试 `.go` 文件（该目录没有子目录）。`skills/` 与 `codec/yaml/` 自基线 `093f5ff1` 起未改动。运行环境：darwin/arm64，go1.27.5。

## 结论

> 主会话复核（12-28-2026 22:36:41）：5 条均重跑复现并对照源码，定级不变。存疑项未复核。

P0×0、P1×0、P2×3、P3×2，均已复现；存疑 1。

最重要的三条：

1. `DiscoverFS` 遇到 FIFO 会永久阻塞，ctx 超时无效，`Close` 也随之卡住（skills-01）。
2. `SKILL.md` 是悬空符号链接时，技能被静默跳过，并改用低优先级来源的同名技能（skills-02）。
3. `MaxFileBytes` 同时被当作 frontmatter 展开预算，远小于上限的合法文件也会让整次发现失败（skills-03）。

本包没有签名、锁文件、解包、依赖解析、版本比较、停用或热更新功能，这些风险点不适用。没有发现路径穿越或放宽本地治理的问题。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `skills/catalog.go` | 485 | 是 | skills-02、skills-03、skills-04 |
| `skills/fs.go` | 101 | 是 | skills-01、skills-04、skills-05 |
| `skills/parse.go` | 164 | 是 | skills-03 |
| `skills/prompt.go` | 21 | 是 | 无 |

全部 6 个测试文件、`docs/guides/SKILLS_CN.md`、`codec/yaml/mapping.go` 已读，用于核对约定。

## 发现

复现测试：`/private/tmp/claude-501/s/187260844782/scratchpad/skills/bug_test.go`，在仓库根目录执行：

```sh
go test -overlay=/private/tmp/claude-501/s/187260844782/scratchpad/skills/o.json -run '^TestBug' -v ./skills/
```

草稿目录是临时的，下面每条都附了关键步骤。

### skills-01 DiscoverFS 遇到 FIFO 永久阻塞，ctx 与 Close 都无法解除

- 严重度：P2　证据：已复现
- 位置：`skills/fs.go:74`（`fsSource.readFile`）
- 触发条件：用 `DiscoverFS(ctx, root.FS(), …)` 加载，技能目录内的 `SKILL.md` 或被读取的引用文件是 FIFO，且没有写入者。`os.Root.FS()` 是 godoc 明确列出的来源。`os.DirFS` 同样直接调用 `os.Open`，按代码推断结果相同，未单独运行。
- 路径：`Catalog.ReadReference`（`catalog.go:323`）或 `discoverSkill`（`catalog.go:221`）→ `fsSource.readFile` → `fsys.Open`。打开 FIFO 时即阻塞，走不到 `readLimited` 的普通文件检查（`catalog.go:423`）。
- 预期：与 `Discover` 一样返回 “must be a regular file”。`rootSource` 为此专门使用 `O_NONBLOCK`（`catalog.go:395-397`），指南也写明“读取只允许普通文件；FIFO 不会等待写入者”。
- 实际：调用不返回，协程泄漏。`ReadReference` 阻塞时一直持有读锁，`Close` 拿不到写锁也卡住；写锁排队后，`List`、`Load` 等新的读锁请求按 `sync.RWMutex` 语义也会等待。
- 输出（ctx 超时为 200ms，等待 2 秒以上）：

```
Discover: skill content must be a regular file
ctx 超时后 ReadReference 仍阻塞
Close 也被阻塞
ctx 超时后 DiscoverFS 仍阻塞
--- FAIL: TestBugFIFOInFS (6.03s)
```

- 修复方向：打开前先 `fs.Stat`，拒绝非普通文件，打开后保留现有检查。检查与打开之间仍有替换窗口；来源是 `os.Root` 时，应引导调用方使用 `Discover`。

### skills-02 SKILL.md 为悬空符号链接时静默跳过，并回退到低优先级同名技能

- 严重度：P2　证据：已复现
- 位置：`skills/catalog.go:185`
- 触发条件：技能目录存在，`SKILL.md` 是指向缺失文件的符号链接（例如部署不完整）。
- 路径：`Discover` → `discoverSkill` → `readFile` 返回 `fs.ErrNotExist` → `catalog.go:185-187` 当作“没有 SKILL.md”跳过。
- 预期：报错。指南规定只有“无 SKILL.md 的目录”被跳过，“不可读的技能使整次发现失败，包含被覆盖的技能”。
- 实际：不返回错误。有多个来源时，高优先级技能消失，改用后面来源的同名技能，调用方无从得知。
- 复现：第一个来源放 `demo/SKILL.md -> missing.md`，第二个来源放正常的 `demo`：

```
无错误，使用了 "low priority"
--- FAIL: TestBugDanglingManifest (0.01s)
```

- 修复方向：返回 `ErrNotExist` 时，检查技能目录中是否存在名为 `SKILL.md` 的目录项（不跟随链接），存在则报错。

### skills-03 MaxFileBytes 被复用为 frontmatter 展开预算，合法小文件被拒绝

- 严重度：P2　证据：已复现
- 位置：`skills/catalog.go:226`、`skills/parse.go:85`
- 触发条件：调用方把 `MaxFileBytes` 设得比默认值小，且 frontmatter 的估算大小超过它。
- 路径：`discoverSkill` 把 `l.docBytes` 传给 `parse`，`parse` 又把它作为 `yaml.DecodeMapping` 的 `maxBytes`。后者按每个标量 `6*字节数+16` 估算（`codec/yaml/mapping.go`），所以文本型 frontmatter 实际只能用到上限的约六分之一。
- 预期：`MaxFileBytes` 只限制单个文件的字节数（godoc 与指南的定义）；指南把 frontmatter 展开预算列为另一项、固定 1 MiB 的上限。
- 实际：3106 字节的文件，描述为 1024 个汉字（未超过默认上限），在 16 KiB 上限下被拒绝，整次发现失败。错误只提到 YAML 预算，看不出与 `MaxFileBytes` 有关：

```
file=3106 MaxFileBytes=0 err=<nil>
file=3106 MaxFileBytes=16384 err=skill s/demo/SKILL.md: invalid skill frontmatter: expanded YAML mapping exceeds byte budget
file=3106 MaxFileBytes=32768 err=<nil>
--- FAIL: TestBugMaxFileBytesFrontmatter (0.00s)
```

- 修复方向：展开预算与文件上限分开，至少取 `constants.SkillMaxDocumentBytes`，仅在文件上限更大时放宽。

### skills-04 目录只读一次，遇到合法的短读会静默截断

- 严重度：P3　证据：已复现（使用自定义 `fs.FS`；未找到会触发的标准库实现）
- 位置：`skills/fs.go:62`；`skills/catalog.go:415` 写法相同，但 `os.File` 会读满 n 项，不受影响
- 触发条件：传给 `DiscoverFS` 的 `fs.FS` 分页返回目录项。`fs.ReadDirFile` 只承诺 “at most n”，要求调用方读到 `io.EOF` 为止，所以这种实现是合法的。
- 预期：返回全部条目或报错；指南写明“超限返回错误，不静默截断”。
- 实际：只处理第一页，其余技能和资源文件消失，没有错误。复现用的 FS 每次最多返回 2 项，根目录有 3 个技能，技能 `a` 有 3 个资源文件：

```
实际 3 个技能，发现 2；a 的 Files=[a.md] err=<nil>
静默截断
--- FAIL: TestBugShortReadDir (0.00s)
```

- 修复方向：循环 `ReadDir`，直到 `io.EOF` 或超过剩余额度。

### skills-05 Source 标签中的 URL 被 path.Join 改写

- 严重度：P3　证据：已复现
- 位置：`skills/fs.go:38`
- 触发条件：`DiscoverFS` 的 `source` 含连续斜线，例如 URL。
- 预期：`Metadata.Source` 为 `"<source>/<name>/SKILL.md"`（godoc，`fs.go:16`）。
- 实际：`path.Join` 会清理整个字符串，传入 `https://example.com/skills` 得到：

```
Source="https:/example.com/skills/a/SKILL.md"
--- FAIL: TestBugSourceLabel (0.00s)
```

- 影响：`Source` 仅用于追踪，不影响读取。
- 修复方向：标签原样保留，用字符串拼接加上 `/<name>/SKILL.md`。

## 存疑

- **`ReadReference(name, "SKILL.md")` 返回磁盘当前内容，而非发现时的快照。** 已运行确认：发现后替换文件，`Load` 返回 `old`，`ReadReference` 返回 `replaced`。按 `Metadata.Digest` 固定版本的宿主，可能因此把摘要未覆盖的说明交给模型（`load_skill` 的 `file` 参数可到达）。缺的是契约依据：指南说正文是快照、更新须重新 Discover，又说资源内容按需读取，没有说明 `SKILL.md` 经引用接口读取时算哪一种。最短验证步骤：由维护者确认语义；若应为快照，则需拒绝该路径或返回缓存原文。

## 已排除

- 日期形式的 `metadata.version`（如 `2026-01-15`）被改写成时间格式：实测保持原文，`codec/yaml` 的 `keepScalarText` 已处理。
- `ReadReference` 路径穿越：`..`、绝对路径、反斜线、NUL 在归一化前被拒绝，越界链接由 `os.Root` 拒绝，已有测试覆盖。
- `os.DirFS` 会跟随越界链接：godoc 与指南已声明由调用方负责。
- 发现时目录被换成符号链接：`os.Root` 仍限制在来源根目录内，技能名还须与目录名一致。
- 读取期间文件变大绕过上限：`readLimited` 用 `limit+1` 限制实际读取量并复查。
- BOM、CRLF、非 UTF-8、空值、重复键、别名膨胀：均按文档接受或报错，没有静默丢字段；未知字段被忽略是文档声明的行为。
- `AllowedTools`、`DisableModelInvocation` 不自动生效：文档声明仅供宿主参考。本包不授予任何权限。
- `Prompt` 被多行描述注入伪造条目：`strings.Fields` 会把所有 Unicode 空白折叠到一行；描述内容是否可信由宿主决定。
- 发现失败时句柄泄漏：已核对各返回路径，`discoverSkill` 与 `discoverSources` 的 defer 会关闭已取得的句柄。
- `Select` 子集关闭后影响父目录，或父目录关闭后子集仍可读：共享 `state`，行为与文档一致。
- 并发竞态：`go test -race ./skills/` 通过；目录项在发现后不再修改。
- `Unlimited` 引起整数溢出：`readLimited`、`readDirCount` 已对最大值单独处理。

## 移交

无。核对了 `revision/revision.go` 与 `management/adapters/archived.go` 对本包的调用，未发现误用；这两处只核对了与技能有关的代码，不算对其目录的审核。
