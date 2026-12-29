# 重复副作用与回滚越界修复：实现技术方案

状态：**已确认，执行中**（12-29-2026）。补丁已在 v0.84.0（`6b514eb3`）的仓库副本上验证，以 PR 中的代码为准。
依据：[第二轮合并报告](../reviews/BUG_HUNT_R2_REPORT.md)。覆盖 7 条 P1：`workflow-01`、`tools-01`、`multiagent-02`、`mcp-02`、`mcp-06`、`a2a-02`、`harness-01`。

## 1. 目标与范围

目标：外部操作可能已生效时，框架不再自动重做，改为回放或等宿主核对；`Revert` 不改动用户的其他文件。

不做：不改检查点、操作记录的格式与版本；不改已有公开签名；不处理旧数据；不承诺恰好一次。

## 2. 关联逻辑

前 6 条的共同点是“已生效”这一事实在返回途中丢失，但丢失的位置不同：

```
远端 / 工具已生效
   │
   ├─ mcp、a2a 响应丢失 ── 普通错误 ──► durable.Do 记 failed/execution ─► RetryFailed 重发   ① mcp-06、a2a-02
   │      └─ WithInputHandler 续接丢失 ─► 交还旧检查点 ─► 宿主再次 Continue                ② mcp-02
   ├─ 工具成功但 ctx 已取消 ─ tools.execute 丢弃结果 ─► 回执没写，可重跑                    ③ tools-01
   ├─ durable.Do 保存终态失败 ─ 普通错误 ─► 交接工具当作成员失败 ─► 模型重新委派（新键）   ④ multiagent-02
   └─ 并行分支成功但兄弟失败过多 ─ 按“已够数”丢弃 ─► 新一轮重跑该分支                      ⑤ workflow-01
```

`durable.Do` 的记录类别决定恢复方式：

| 记录 | 恢复时 |
|---|---|
| `failed/execution`（结果已知） | `RetryFailed` 可重跑 |
| `effect_unknown`、`canceled`、`deadline`、中断的 `pending` | 只能先核对，或由 `RetryInterrupted` 明示可安全重复 |
| `pending/nested_attention` | 重新进入内层记录，不算一次尝试 |

影响面：

| 改动点 | 谁会受影响 | 已核对的约束 |
|---|---|---|
| `workflow.coordinate` 的取消原因 | 内存与持久两种并行节点 | 新原因仍匹配 `ErrBranchCanceled`，分支与宿主的判断不变；已够数时的行为不变 |
| `tools.execute` | 所有经 Dispatcher 的调用；写回、Cell、日志在其后 | 只处理“成功结果 + ctx 已结束 + ctx 错误”；下游 `invokeDurable` 本来就支持迟到成功 |
| `durable.Do` 的日志错误 | 模型调用、循环钩子、工具、审批、`mcp`/`a2a` 内层发送 | 只增加可匹配的 `ErrJournalUnavailable`，错误文本与 `KindOf` 分类不变；ctx 已结束时不标记，仍记为取消或超时 |
| `mcp/remote`、`a2a/remote` 的错误 | `RetryFailed`、`management` 的人工核对 | 宿主确认 `ReadOnly` 的工具默认 `RetryInterrupted`，仍自动重试；`management/adapters/native_reconcile.go` 只接受中断记录，修复后这类调用才可以核对 |
| `Checkpointed.Revert` | 直接调用它的宿主 | 只多一次路径核对；没有链接时结果不变 |

## 3. 改动

补丁互不重叠，每个带测试，在 [`duplicate-effect-fix/`](duplicate-effect-fix/)。

| 任务 | 补丁 | 解决 | 产品改动 |
|---|---|---|---|
| 1 | [01](duplicate-effect-fix/01-workflow-unreachable.patch) | `workflow-01` | 区分“已够数”与“已不可达”两种取消；后者找回已成功的分支结果并保存 |
| 2 | [02](duplicate-effect-fix/02-tools-late-success.patch) | `tools-01` | 迟到的成功继续走 PostHook 与回执，再连同 ctx 错误返回 |
| 3 | [03](duplicate-effect-fix/03-durable-journal.patch) | `multiagent-02` | 新增 `durable.ErrJournalUnavailable`；外层保持待处理；交接工具上抛它，不交给模型 |
| 4 | [04](duplicate-effect-fix/04-mcp-effect.patch) | `mcp-02`、`mcp-06` | 结果未知的错误包上 `ErrEffectUnknown`；续接结果未知时不再交还旧检查点 |
| 5 | [05](duplicate-effect-fix/05-a2a-effect.patch) | `a2a-02` | `SendMessage`、`CancelTask` 同样分类 |
| 6 | [06](duplicate-effect-fix/06-harness-revert.patch) | `harness-01` | 文件或父目录后来变成链接时报错、保留记录，其余文件照常回滚 |

任务 4、5 的分类口径：

| 错误 | 归类 | 理由 |
|---|---|---|
| 连接未建立（`dial` 失败） | 已知失败 | 请求没有发出 |
| 协议明确拒绝（参数无效、方法不存在；A2A 另含未认证、任务不存在等） | 已知失败 | 请求没有被处理 |
| 连接中断、网关 5xx、对端内部错误（`-32603`）、响应无法解析、空结果 | 结果未知 | 可能在生效之后才出错 |
| ctx 取消或超时 | 原样返回 | `durable.Do` 已按中断记录 |

## 4. 执行步骤

一个 PR，每个任务一个提交，并带上 v0.84.0 的 CHANGELOG 归档（不单独开 PR）：

- [ ] 先改第 6 节列出的对应文档
- [ ] `git apply --include='*_test.go' <补丁>`，确认测试失败（任务 3、4、5 因引用新标识符而编译失败）
- [ ] `git apply --exclude='*_test.go' <补丁>`，确认测试通过
- [ ] `go test -race ./...`、`golangci-lint run ./...`、`bash scripts/verify_imports.sh`、`bash scripts/check_api_compat.sh`
- [ ] 提交并推送

合并会触发自动发版，合并前须再次取得许可。因为宿主可见的行为有变化，建议标题用 `fix!:`，发 v0.85.0。

## 5. 风险

试改中已发现并修正：

- 只改错误分类时，开启 `WithDurableInput` 的调用会停在 `nested_attention`，而宿主只能核对工具调用，任务会卡死。现在工具调用本身也记为结果未知，测试覆盖了核对后定案。
- 给日志错误加分类会把“记录损坏”从 `invalid_input` 改成 `unavailable`。现在只增加匹配，不改分类。

| 失败模式 | 影响 | 缓解 |
|---|---|---|
| 等待人工的任务变多 | 设了 `RetryFailed` 的远端写操作，断线后不再自动重试 | 这是修复目的。对端幂等时由宿主设 `RetryInterrupted`；CHANGELOG 写明 |
| 对端把确定没执行的失败报成内部错误 | 多一次人工核对 | 宁可多核对，不重复执行；明确拒绝的错误仍可重试 |
| 迟到成功时 PostHook 在 ctx 结束后运行 | 取消后最多再等 `DurableCompletionSaveTimeout` | 限时执行。跳过它会把未脱敏的结果落盘 |
| 迟到成功时 PostHook 失败 | 结果不落盘 | 返回错误含 ctx 错误，记为中断，须先核对。由代码推断，未单独测试 |
| 日志故障时运行停下 | 过去模型可能继续 | 恢复后重新进入内层记录；`management` 首次仍报 `failed/execution`，本次不改 |
| 不再交还 MCP 旧检查点 | 依赖它重试的宿主取不到 `InputRequiredError` | 仅限结果未知；用户拒绝、未发送、明确拒绝时照旧交还 |
| `Revert` 核对后、写入前路径又被替换 | 仍可能写到别处 | 与 `LocalFS` 现有限制相同，文档已说明不防并发篡改 |

回滚：按提交 `revert`，记录格式没有变化。

## 6. 文档同步

| 文档 | 修改 | 任务 |
|---|---|---|
| `docs/design/CHECKPOINT_DESIGN.md` 第 67 行、`workflow/README.md` 与 `README_CN.md` | 目标不可达而取消时，已成功的分支也保留 | 1 |
| `tools/README.md` 与 `README_CN.md` | 迟到成功仍执行 PostHook，并有时限 | 2 |
| `docs/guides/EXECUTION_CONTRACT.md` 与 `_CN.md` 第 188 行 | `ErrJournalUnavailable` 的含义；MCP/A2A 的分类口径 | 3、4、5 |
| `mcp/README.md` 第 57 行、`mcp/remote/README.md` 第 76 行 | 现写“取消时保留检查点”，改为只在未发送或明确失败时保留 | 4 |
| `harness/env/README.md` 第 29 行 | 工作区内的链接同样拒绝回滚 | 6 |
| `CHANGELOG.md` | `### 破坏性变更`：行为变化与升级须知 | 1–6 |

## 7. 已确认的决定

1. **结果未知就停下等核对**：对端内部错误、网关 5xx、断线都不再由 `RetryFailed` 自动重试。
2. **新增公开错误 `durable.ErrJournalUnavailable`**：`multiagent` 与宿主需要用它区分“日志故障”和“业务失败”。

## 8. 验证记录（12-29-2026）

| 检查 | 结果 |
|---|---|
| 新测试对原代码 | 7 条问题全部复现；“明确拒绝仍可重试”的对照通过。为能编译，去掉了对新标识符的直接引用 |
| 改动后 `go test -race ./...` | 82 个包通过，原有测试一条未改 |
| `golangci-lint`、导入分层 | 0 问题 |
| API 兼容检查 | 稳定包相对 v0.84.0 无不兼容变更 |
| 依次应用补丁 | 每步之后 `go build ./...` 与相关包 `go vet` 通过 |

未验证：真实 MCP/A2A 服务；A2A 的 gRPC 与 REST 传输（分类由 SDK 源码推断，测试只覆盖 JSON-RPC）；`CancelTask` 的响应丢失；仓库内其他独立 Go 模块。
