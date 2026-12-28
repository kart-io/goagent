# core/taskspace Bug 审核

- 代码：HEAD `0cd0f470`（基线 `093f5ff1`）
- 复现草稿：`/private/tmp/claude-501/s/187260844782/scratchpad/core-taskspace/`（`repro_test.go`、`lease_test.go`，用 `-overlay` 注入，未改仓库）

## 结论

> 主会话复核（12-28-2026 22:26:03）：3 条及移交 1 均已重跑复现并对照源码，成立；定级不变。移交 1 已并入 `tools-sub.md`，编号 tools-sub-15。

P0×0、P1×0、P2×0、P3×3，全部已复现；另向 `tools/taskspace` 移交 1 条（建议 P2，工具层已复现）。

1. **core-taskspace-01（P3）**：提交失败后的重读只比对版本与摘要。租约被接管且对方写入相同内容时，两个带 `ExpectVersion=0` 的写者都得到成功。
2. **core-taskspace-02（P3）**：宿主写的系统条目占用 `MaxEntries` 配额，与 CHANGELOG“不计入”不符。
3. **移交 1**：`durable.ErrLeaseLost` 与 `ErrScopeRemoved` 的 Kind 也是 `KindConflict`，`workspace_write` 把它们当成模型可纠正的拒绝，写入没有发生却不会作为错误上报。

本包不用任务名或键拼文件路径：记录 ID 是键的 SHA-256，`FileStore` 的作用域目录是任务名的摘要。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `core/taskspace/taskspace.go` | 421 | 是 | 03 |
| `core/taskspace/store.go` | 373 | 是 | 01、02 |
| `core/taskspace/taskspace_test.go` | 739 | 是 | 测试，用于判断设计意图 |
| `core/taskspace/taskspace_cancel_test.go` | 93 | 是 | 同上 |

本目录没有子目录。为核实还通读了 `docs/design/TASK_WORKSPACE.md`、`tools/taskspace/taskspace.go`、`core/durable/file_store.go`、`core/durable/leasestore/store.go`。

## 发现

### core-taskspace-01 失锁后的重读把别人的相同写入当成自己的，CAS 出现两个成功者

- 严重度：P3（需要租约被接管、版本相同且内容相同三者同时成立）
- 证据级别：已复现
- 位置：`core/taskspace/store.go:304-313`
- 触发条件：后端是租约型 `Scoped` 存储（`leasestore`）。甲加载完成后停顿到租约过期，乙接管并写入相同的 class、key、内容，随后甲提交。
- 实际：甲的 `SaveAll` 返回 `ErrLeaseLost`，这是确定没有写入。`Write` 仍去重读，见版本为 1 且摘要相同，返回成功。甲乙都以 `ExpectVersion=0` 成功；落盘作者是乙，甲的 `WriteKey` 不在账本里，甲用它重试或 `Recall` 都认不出这次写入。
- 预期：`Put` 的 godoc 说 `ExpectVersion` 使写入以当前版本为条件，两个“新建”应只有一个成功（`TestExpectVersion` 也这样断言）。用固定内容做认领标记时，两个执行者会都以为认领成功。
- 复现：两个 `leasestore.Store` 共用 `leasestore` 测试里的 `memBackend`，在甲的 `SaveSnapshots` 入口让租约过期并执行乙的写入（`lease_test.go` 的 `TestBugHuntCASBothWin`）。

  ```
  go test -v -overlay=<草稿目录>/o2.json -run '^TestBugHunt' ./core/durable/leasestore/
  甲 res={Class:note Key:认领/订单库 Version:1 Digest:23246018…} err=<nil>；乙 err=<nil>；落盘作者=[乙]；甲的 WriteKey 在账本中=false
  Expected error with "持久运行锁已失效，拒绝写入" in chain but got nil.
  ```

- 修复方向：`errors.Is(err, durable.ErrLeaseLost)` 时直接返回原错误，不重读；其余结果未知的情况，`WriteKey` 非空时再要求它在重读条目的账本中。

### core-taskspace-02 宿主写的系统条目占用 MaxEntries 配额

- 严重度：P3
- 证据级别：已复现
- 位置：`core/taskspace/store.go:251`
- 触发条件：配置了 `MaxEntries`，且宿主写过 `System: true` 的条目（如 `plan/approved`、子前缀下的 `approved`）。
- 实际：系统写入不受上限拦截，但判断用 `len(m.Entries)`，系统条目照样计数。`MaxEntries: 1` 时，宿主写入 `plan/approved` 后模型一条都建不了。
- 预期：`CHANGELOG.md:467` 写明“宿主写系统键不计入”。`Config` 的 godoc 只说系统写入“不受影响”，没有说明是否占名额；若计数是有意的，应改 CHANGELOG 并在 godoc 写明。
- 复现（`repro_test.go`）：

  ```go
  s := newSpace(t, newChecked(t), taskspace.Config{MaxEntries: 1})
  _, err := s.Write(ctx, taskspace.Put{Class: taskspace.ClassPlan, Key: taskspace.KeyApproved, Body: "计划", System: true}) // 成功
  _, err = s.Write(ctx, taskspace.Put{Class: taskspace.ClassNote, Key: "笔记", Body: "第一条"})
  ```

  ```
  go test -overlay=<草稿目录>/o1.json -run '^TestBugHunt' ./core/taskspace/
  --- FAIL: TestBugHuntQuotaCountsSystem
      任务工作区已有 1 个条目，达到上限，不能再新建 note/笔记
  ```

- 修复方向：计数时跳过 `isSystemKey` 命中的条目；这类条目只有宿主能写，无需改存储格式。

### core-taskspace-03 CheckKey 放行 C1 控制字符

- 严重度：P3
- 证据级别：已复现
- 位置：`core/taskspace/taskspace.go:303`
- 触发条件：键含 U+0080–U+009F，如 U+0085（换行）或 U+009B（单字符 CSI，终端转义序列的开头）。
- 实际：只检查 `r < 0x20 || r == 0x7f`，这些键通过校验并可写入。
- 预期：godoc 与错误消息都写“不含控制字符”，宿主按约定用它在审批前过滤键。C1 同属 Unicode 控制字符（Cc），会进入 `workspace_list` 的结果和宿主的审批界面。
- 复现：`taskspace.CheckKey("a\u0085b")` 返回 nil。

  ```
  --- FAIL: TestBugHuntC1Control
      An error is expected but got nil.   Messages: "a\u0085b"
  ```

  测试在第一个键处就终止，U+009B 按同一判断式推断。
- 修复方向：改用 `unicode.IsControl`。已存在的含 C1 键将读不出来，需要确认是否接受。

## 存疑

无。

## 已排除

| 怀疑 | 证伪理由 |
|---|---|
| 键或任务名造成路径穿越、大小写不敏感文件系统上撞名 | 键取 SHA-256 作记录 ID（`store.go:99-102`）；`FileStore` 对作用域名和 ID 再取摘要作文件名（`file_store.go:68、226-229`），原文不进路径 |
| 崩溃后条目与清单不一致 | 两者同在一次 `SaveAll`；`FileStore` 在提交点后由下次 `Load` 前滚（`file_store.go:87-93`） |
| `Write` 两次进入闸门共享锁，与 `Release` 的排他锁互等 | 闸门用非阻塞尝试加轮询（`file_store.go:371-377`），等待中的排他方不会挡住共享锁；现有并发测试也通过 |
| `Read`、`List` 不加锁会读到半次写入 | 每次只读一条记录，后端保证单条完整；两次调用之间的变化是正常并发 |
| 账本命中先于视图和 `ExpectVersion`，且不比对内容 | `Put` 的 godoc 与设计 §5.4 已声明 |
| 不可变条目相同内容重写不登记 `WriteKey` | 重跑会再次按相同内容成功，结果一致 |
| `WithView` 可绕进 `agents/` 保留区或兄弟实例 | 逐一推演多写前缀、嵌套前缀和多次收窄，`canWrite`、`isChildPrefix`、`keepsNested` 合起来都能拦住；仅为推演，未做穷举测试 |
| `Refs` 为 nil 与空切片时摘要不同 | 只影响可变类，该摘要不参与可变类的写入判定；不可变类要求至少一个引用 |
| `store.go:223` 循环内 defer | 已由 GO-QUALITY-006 记录，行为正确 |
| 提交无超时 | D-12 已修，代码有 `DurableCompletionSaveTimeout` |

## 移交

1. **`tools/taskspace/taskspace.go:275`（归 tools-sub，建议 P2，工具层已复现）**：`reject` 把所有 `KindConflict` 转成业务拒绝，而 `durable.ErrLeaseLost` 和 `ErrScopeRemoved` 也是 `KindConflict`（`core/durable/errors.go`）。工作区锁失效时没有写入，`workspace_write` 却返回 `err=nil` 的拒绝：

   ```
   out=&{Result:{message:持久运行锁已失效，拒绝写入 data:map[]} Success:false …} err=<nil>
   ```

   `tools/rejected.go:12-17` 写明拒绝结果会被记为完成，恢复时只重放、不重试，未完成的调用应返回错误。复现见 `lease_test.go` 的 `TestBugHuntLeaseLostToolRejected`；`ErrScopeRemoved` 一支和经 Dispatcher 落日志这一步是读代码与 godoc 得出的，没有端到端跑。修复方向：先用 `errors.Is` 排除这两个错误，或只在带 `current_version` 属性时转成拒绝。
2. **`docs/design/TASK_WORKSPACE.md:195`（文档过期）**：仍写“不另设提交超时”并说明理由，与 D-12 修复后的 `store.go:299-309` 相反，应更新。
