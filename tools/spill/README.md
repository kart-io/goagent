# tools/spill: Oversized Tool Result Spilling

[English](README.md) | [中文](README_CN.md)

Writes oversized tool results to a host-provided directory and replaces the result the model sees with a preview and a file name. The model reads the full content in segments with the `read_spill` tool when needed. Use it when tool results can be too large to put into the conversation. The directory is outside the workspace and is not affected by the workspace read-only mode or change tracking.

## Usage

```go
import (
    "time"

    "github.com/kart-io/goagent/tools"
    "github.com/kart-io/goagent/tools/spill"
)

store, err := spill.New(spillDir, 32*1024) // spill results larger than 32 KiB
if err != nil {
    return err
}
if err := registry.Register(store.ReadTool()); err != nil {
    return err
}
dispatcher, err := tools.NewDispatcher(registry, tools.DispatchConfig{
    Pipeline: &tools.Pipeline{Post: []tools.PostRule{{Spec: tools.HookSpec{Name: "spill"}, Hook: store.Hook()}}},
})

// remove spill files older than a day
err = store.Prune(24 * time.Hour)
```

To choose preview and read limits, use `NewWithConfig`:

```go
store, err := spill.NewWithConfig(spillDir, spill.Config{
    MaxBytes:       64 * 1024,
    PreviewRunes:   500,
    MaxLineRunes:   1000,
    ReadLimitLines: 200,
})
```

## Key API

| Identifier | Description |
|---|---|
| `New(dir, maxBytes)` | Creates a store with the preset preview and read limits |
| `NewWithConfig(dir, cfg)` | Creates a store with explicit limits |
| `Config` | `MaxBytes` (required), `PreviewRunes`, `MaxLineRunes`, `ReadLimitLines` |
| `(*Store).Hook()` | `tools.PostHook` that spills successful oversized results of any tool |
| `(*Store).ReadTool()` | The `read_spill` tool, limited to files written in the caller's session |
| `(*Store).Prune(olderThan)` | Removes spill files modified more than `olderThan` ago |
| `(*Store).Dir()` | Returns the spill directory |

## Behavior Notes

- `New` and `NewWithConfig` create the directory if missing (mode `0700`). `MaxBytes` must be positive and the other limits must not be negative; otherwise an `errors.KindInvalidConfig` error is returned.
- `New` uses `constants.SpillPreviewRunes`, `constants.SpillMaxLineRunes` and `constants.DefaultSpillReadLimitLines`. In `Config`, 0 for `PreviewRunes`, `MaxLineRunes` or `ReadLimitLines` means no truncation (read to the end). `read_spill` output, line numbers included, never exceeds `MaxBytes`, except that it always returns at least one line: with a `MaxBytes` too small for a line number and `…` (about 11 bytes), it returns just that.
- Only results with `Success == true` are considered. A result spills when its text form exceeds `MaxBytes`: strings as is, maps as one `== key ==` section per key, other values as indented JSON.
- The replaced result has `truncated`, `bytes`, `preview`, `note`, and `spill_path` when the write succeeded. If writing fails, the hook still returns the preview and no error, so a tool whose side effects already happened is not rerun; the note does not give the reason, which may contain host paths. Results of `read_spill` itself are never spilled.
- Session directories are created with mode `0700` and files with `0600`. Files are named `<session dir>/<tool>-<call ID>.txt`, and a random ID is used when the call has none. Each session ID gets its own directory, `v1.<prefix>.<hash>`: `v1.` is the layout version, the prefix is the ID with ASCII letters lowercased and every other character except digits, `_` and `-` replaced by `_` (cut so the name fits in 255 bytes), and the hash is 32 hex digits of a hash of the original ID. When ctx carries a `Principal` with a TenantID or Subject, the directory is `v2.<prefix>.<hash>` instead and the hash also covers the tenant and subject, so the same session ID under different principals does not share files. No session ID, the empty one included, is used as a directory name as is. The prefix only helps a human find a session's files; sessions are told apart by the hash. Existing files are never overwritten: if that name is taken (characters are replaced, so different calls can map to the same name, and some providers reuse call IDs), the file gets a random 16-hex-digit suffix, `<tool>-<call ID>-<suffix>.txt`; if that is also taken, writing fails and only the preview is returned. Each path segment is kept within 255 bytes: a `<tool>-<call ID>` part over 234 bytes (leaving room for the suffix and `.txt`) is cut at a character boundary and ends with `-` and 16 hex digits of its hash, so long names still spill after a collision. Always use the returned `spill_path`.
- Deployment limit: creating without overwriting uses hard links, so the spill directory must be on a file system that supports them. On file systems without hard links (such as FAT/exFAT and some FUSE or SMB mounts), every spill fails and only the preview is returned.
- `read_spill` takes `path`, `offset` (from 1) and `limit`, and returns numbered lines. When the next line would push the output past `MaxBytes`, it stops and `note` gives the offset to continue from; a single line longer than that is cut and ends with `…`, and the rest of that line cannot be read. A missing file or invalid offset is returned to the model as a rejected result. The file is read line by line, keeping only the returned page in memory, so file size is not limited by the whole-file read limit of `env.LocalFS`; reading a page still scans the file up to its end to count `total_lines`. Files that are not regular files (such as FIFOs or directories) return an error.
- `read_spill` reads only `<session dir>/<file name>` for the session of the call (from `tools.SessionIDFrom`, which the Builder sets from `SessionID`). Paths in another session's directory, paths with `..` or extra segments, file names that do not end in `.txt`, are longer than 255 bytes or contain `\` or NUL (this also covers files still being written), paths whose session directory or file is a symbolic link, absolute paths and files outside any session directory are rejected with the same text as a missing file. Other read errors are returned without the host path. Calls without a session ID all share one session, so isolating sessions requires the host to set a session ID.
- Session directory names contain only lowercase ASCII letters, digits, `_`, `-` and `.`. Case folding and Unicode normalization leave such names unchanged, so different session IDs stay in different directories on case-insensitive or normalizing file systems (APFS and HFS+ by default, NTFS, ext4 and F2FS with casefold). Two session IDs share a directory only if their 128-bit hashes collide. This does not hold where a file system treats names as equal by other rules (for example FAT 8.3 short names, or SMB and FUSE mounts that rewrite names); spill already needs hard links, which FAT does not have. On Windows, long session directory names can exceed the path length limit; those writes fail and only the preview is returned. Hosts that need isolation on such file systems should give each session its own `Store` directory.
- Directories written before the `v1.` layout (names without `.`, such as `default` or `a_b`) and files placed directly in the spill root are never read by any session. Delete them after upgrading: `Prune` removes old files but leaves directories, so remove the top-level entries whose names start with neither `v1.` nor `v2.`, or clear the spill directory while no run is active.
- Nothing is deleted automatically; call `Prune` yourself.

## See Also

- [Tool Middleware guide, Dispatcher Pipeline](../../docs/guides/TOOL_MIDDLEWARE.md#dispatcher-pipeline)
- [Harness migration](../../docs/guides/HARNESS_MIGRATION.md)
