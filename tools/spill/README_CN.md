# tools/spill 超大工具结果落盘

[English](README.md) | [中文](README_CN.md)

把超大的工具结果写入宿主提供的目录，并把交给模型的结果替换为预览与文件名；模型需要时用 `read_spill` 工具分段读取全文。工具结果可能大到不宜放进对话时使用它。该目录在工作区之外，不受工作区只读模式与变更跟踪影响。

## 用法

```go
import (
    "time"

    "github.com/kart-io/goagent/tools"
    "github.com/kart-io/goagent/tools/spill"
)

store, err := spill.New(spillDir, 32*1024) // 超过 32 KiB 的结果落盘
if err != nil {
    return err
}
if err := registry.Register(store.ReadTool()); err != nil {
    return err
}
dispatcher, err := tools.NewDispatcher(registry, tools.DispatchConfig{
    Pipeline: &tools.Pipeline{Post: []tools.PostRule{{Spec: tools.HookSpec{Name: "spill"}, Hook: store.Hook()}}},
})

// 删除一天前的落盘文件
err = store.Prune(24 * time.Hour)
```

需要自定预览与读取上限时用 `NewWithConfig`：

```go
store, err := spill.NewWithConfig(spillDir, spill.Config{
    MaxBytes:       64 * 1024,
    PreviewRunes:   500,
    MaxLineRunes:   1000,
    ReadLimitLines: 200,
})
```

## 主要 API

| 标识符 | 说明 |
|---|---|
| `New(dir, maxBytes)` | 使用预设预览与读取上限创建存储 |
| `NewWithConfig(dir, cfg)` | 使用显式上限创建存储 |
| `Config` | `MaxBytes`（必填）、`PreviewRunes`、`MaxLineRunes`、`ReadLimitLines` |
| `(*Store).Hook()` | `tools.PostHook`，对任何工具的成功超大结果落盘 |
| `(*Store).ReadTool()` | `read_spill` 工具，只能读调用方所在会话写下的文件 |
| `(*Store).Prune(olderThan)` | 删除修改时间早于 `olderThan` 之前的落盘文件 |
| `(*Store).Dir()` | 返回落盘目录 |

## 行为说明

- `New` 与 `NewWithConfig` 在目录不存在时创建它（权限 `0700`）。`MaxBytes` 必须为正，其余上限不得为负，否则返回 `errors.KindInvalidConfig` 错误。
- `New` 使用 `constants.SpillPreviewRunes`、`constants.SpillMaxLineRunes` 与 `constants.DefaultSpillReadLimitLines`。`Config` 中 `PreviewRunes`、`MaxLineRunes`、`ReadLimitLines` 为 0 表示不截断（读到末尾）。`read_spill` 的输出连同行号不超过 `MaxBytes`，但至少返回一行：`MaxBytes` 小到放不下行号与 `…`（约 11 字节）时，只返回这两部分。
- 只处理 `Success == true` 的结果。结果的文本形式超过 `MaxBytes` 时落盘：字符串原样写出，map 按键分成 `== key ==` 小节，其他值写成缩进 JSON。
- 替换后的结果含 `truncated`、`bytes`、`preview`、`note`，写入成功时还有 `spill_path`。写入失败时钩子仍返回预览且不返回错误，避免已产生副作用的工具因落盘失败而重跑；`note` 不写失败原因，原因可能带宿主路径。`read_spill` 自身的结果不落盘。
- 会话目录以 `0700`、文件以 `0600` 权限创建。文件名为 `<会话目录>/<tool>-<call ID>.txt`，调用没有 ID 时使用随机 ID。每个会话 ID 有自己的目录 `v1.<前缀>.<哈希>`：`v1.` 是目录规则的版本段；前缀由会话 ID 改写而来，ASCII 字母转小写，数字、`_` 与 `-` 保留，其他字符替换为 `_`，并截短到整个目录名不超过 255 字节；哈希是原 ID 哈希的 32 位十六进制。ctx 带有 TenantID 或 Subject 非空的 `Principal` 时，目录改为 `v2.<前缀>.<哈希>`，哈希同时覆盖租户与主体，不同主体使用同一会话 ID 也不共享文件。任何会话 ID（包括空 ID）都不原样作目录名。前缀只为便于人工查找，区分会话靠哈希。已有文件从不被覆盖：该名字已被占用时（字符会被替换，不同调用可能映射到同一个名字，部分供应方也会复用 call ID），文件名追加 16 位十六进制随机后缀，即 `<tool>-<call ID>-<后缀>.txt`；后缀名也被占用时写入失败，只返回预览。每个路径段不超过 255 字节：`<tool>-<call ID>` 部分超过 234 字节（为后缀与 `.txt` 预留空间）时，截到字符边界并以 `-` 加 16 位十六进制哈希结尾，长名字碰撞后仍能落盘。路径一律以返回的 `spill_path` 为准。
- 部署限制：只创建不覆盖依赖硬链接，spill 目录须位于支持硬链接的文件系统。不支持硬链接的文件系统（如 FAT/exFAT、部分 FUSE 或 SMB 挂载）上每次落盘都会失败，只返回预览。
- `read_spill` 接受 `path`、`offset`（从 1 开始）与 `limit`，返回带行号的内容。再加一行就会超过 `MaxBytes` 时停下，`note` 给出续读的 offset；单行就超过时截断这一行并以 `…` 结尾，该行其余部分读不到。文件不存在或 offset 越界时以拒绝结果返回模型。文件逐行读取，内存中只保留返回的这一页，文件大小不受 `env.LocalFS` 整文件读取上限约束；读一页仍会扫描到文件末尾以统计 `total_lines`。非普通文件（如 FIFO、目录）返回错误。
- `read_spill` 只读本次调用所在会话的 `<会话目录>/<文件名>`，会话取自 `tools.SessionIDFrom`（Builder 按 `SessionID` 设置）。其他会话目录下的路径、带 `..` 或多余路径段的路径、不以 `.txt` 结尾、超过 255 字节或含 `\` 与 NUL 的文件名（写入中途的临时文件也在此列）、会话目录或文件是符号链接的路径、绝对路径以及不在任何会话目录下的文件，都以与文件不存在相同的文本拒绝。其他读取错误返回时不带宿主路径。没有会话 ID 的调用共用同一个会话，会话之间的隔离要求宿主配置会话 ID。
- 会话目录名只含小写 ASCII 字母、数字、`_`、`-` 与 `.`，大小写折叠与 Unicode 规范化不改变这类名字，因此在大小写不敏感或做规范化的文件系统上（默认配置的 APFS 与 HFS+、NTFS、开启 casefold 的 ext4 与 F2FS），不同会话 ID 仍落在不同目录。两个会话 ID 只有在 128 位哈希相同时才会共用目录。文件系统按其他规则判定同名时（如 FAT 的 8.3 短文件名、会改写文件名的 SMB 与 FUSE 挂载）不保证这一点；spill 本身依赖硬链接，FAT 上原本就无法使用。Windows 上会话目录名较长时可能超出路径长度上限，这些写入失败，只返回预览。需要在这类文件系统上隔离会话的宿主，应为每个会话使用独立的 `Store` 目录。
- 采用 `v1.` 目录规则之前写下的目录（名字不含 `.`，如 `default`、`a_b`）与直接放在 spill 根目录下的文件，任何会话都读不到。升级后应删除：`Prune` 只删旧文件、不删目录，可删除根目录下名字既不以 `v1.` 也不以 `v2.` 开头的条目，或在没有运行中的任务时清空 spill 目录。
- 不会自动删除文件，需自行调用 `Prune`。

## 另见

- [工具中间件指南：Dispatcher 管线](../../docs/guides/TOOL_MIDDLEWARE_CN.md#dispatcher-管线)
- [Harness 迁移](../../docs/guides/HARNESS_MIGRATION_CN.md)
