# 污点边界与自动发版修复：实现技术方案

状态：**已完成**（12-29-2026）。任务 1 由 PR #83 合入，任务 2–5 由 PR #84 合入，已发布 v0.84.0。补丁文件是实施前的候选版，以 PR 中的代码为准（测试函数已改名）。
依据：[第二轮合并报告](../reviews/BUG_HUNT_R2_REPORT.md)。本方案覆盖其第 1、2 批，即 5 个 P0、`tools-03`、`workflow-r2-06`、`ci-r2-01/02/03`；其余批次各自另出方案。

## 1. 目标与范围

目标：读过不可信内容后，写操作在失败、暂停、嵌套、回放时都不能绕过审批；没读过的运行不多问审批。

不做：不改 `GraphFormatVersion`、`OperationVersion`、意图摘要；不改公开方法签名；不改被取消分支（`branchAborted`）忽略污点的既定策略；不顺带重构。

6 处污点缺陷是**同一类问题**（污点过边界时丢失），但代码原因各不相同，须分别修改。

## 2. 关联逻辑

```
                 写入                                         读取
工具结果标签 ─ tools/dispatcher.go labelUntrusted      tools/dispatcher_admission.go:330 runTaint
检索/记忆   ─ builder/memory_recall.go:158             （决定非只读工具是否要审批）
     │                                                       ▲
     ▼                                                       │
RecordTaint ──► TaintRecorder ──parent──► 外层 recorder ─► CurrentTaint  ◄── ① 只读最内层
     ▲                │                                      │
     │                │                     builder 继承/会话还原 ◄── ② 用了 InheritedTaint
     │                ▼
     │          durable.Do 操作记录 ◄── ③ 记录里没有来源，回放即丢失
     │                │
     └── workflow 图出口 ◄── ④ 失败/暂停/超步数不上报；⑤ 等待分支的来源被丢掉
tools 管线 Around/PostHook 替换结果 ◄── ⑥ 替换后标签丢失
```

| 改动点 | 谁会受影响 | 已核对的约束 |
|---|---|---|
| `execscope.CurrentTaint` | `runTaint`（另供 `InvokeUngoverned`）、`workflow/execute.go` `entryTaint`（持久图共用）、改后的 builder 两处 | 隔离 recorder 没有 parent，兄弟节点与分支仍互不可见；`Labels()` 不变，工具日志 `journaledOutput.Taints` 不混入外层来源 |
| `builder` 两处继承 | 会话日志 `turn/start` 的污点、嵌套 Agent 交回外层 | 只改读取来源，交回逻辑不动 |
| `durable.Do` | 全部操作：模型调用 `builder/model_call.go:365`、循环钩子 `builder/loop_hooks.go:258`、工具 `tools/dispatcher_durable.go:148`、审批 `tools/pipeline_approval.go:253`、`Await`、`a2a/remote/client.go:469`、`mcp/remote/client.go:403` | 新增字段为 `omitempty`；`core/durable/migrate/operations.go:103` 按原字节搬迁，`management/adapters/native_reconcile.go` 只读解码，均不受影响；新增导入 `core/state` 不成环，分层检查 0 问题 |
| 图出口 | 父图、`AsChildRunnable`、`multiagent` 全部拓扑 | `RecordTaint` 去重，重复上报无副作用 |
| 工具管线 | 替代调用、参数错误、框架拒绝三条返回路径 | 只在工具**自己**标了不可信时补标签；改副本，不改钩子返回的对象 |
| `auto-tag.yml` | `release.yml`（由它派发） | gate 步骤启用 `pipefail`，其余步骤没有，见 5.1 |

## 3. 改动

完整代码与测试在补丁中，**须按编号依次应用**。

| 任务 | 补丁 | 解决 | 产品改动 |
|---|---|---|---|
| 1 | [01-auto-tag](taint-boundary-fix/01-auto-tag.patch) | `ci-r2-01/02/03` | 只把 `vX.Y.Z` 当正式版；CHANGELOG 新增“破坏性变更”条目时不按 patch 发；打 tag 前复查是否已随更高版本发布 |
| 2 | [02-context-chain](taint-boundary-fix/02-context-chain.patch) | `internal-01`、`builder-r2-12` | `CurrentTaint` 沿 parent 链合并；builder 两处改读 `CurrentTaint`。后者依赖前者，须同一提交 |
| 3 | [03-durable-do](taint-boundary-fix/03-durable-do.patch) | `core-durable-04` | `OperationRecord` 新增 `Taints`；执行时记录，读到记录即还原；多次尝试合并 |
| 4 | [04-workflow](taint-boundary-fix/04-workflow.patch) | `workflow-02`、`workflow-03`、`workflow-r2-06` | 两种图与两种并行都用 `defer` 在所有出口上报；等待分支计入；持久图路由能看到污点 |
| 5 | [05-tools-replace](taint-boundary-fix/05-tools-replace.patch) | `tools-03` | 替换前记下工具自标的不可信，替换后补回 `trust` 与 `source` |

三处关键 before / after：

```go
// 任务 2：internal/execscope/scope.go
- recorded = r.Labels()                                   // 只读最内层
+ for ; r != nil; r = r.parent { taint = MergeTaint(taint, r.Labels()) }

// 任务 3：core/durable/operation.go，读到已有记录后、任何返回之前
+ restoreTaint(childCtx, record.Taints)                   // 覆盖回放、失败返回、续跑
...
+ next.Taints = rec.Labels()                              // 与结果同一次保存

// 任务 4：workflow/execute.go
- execscope.RecordTaint(ctx, rec.Labels()...)             // 仅节点失败出口，且丢掉此前节点的来源
+ defer func() { /* 并入当前 rec */ execscope.RecordTaint(ctx, taint...) }()
```

## 4. 执行步骤

每个任务一个提交，步骤相同：

- [ ] `git pull --rebase`，先改第 6 节列出的对应文档
- [ ] 只应用测试部分：`git apply --include='*_test.go' docs/design/taint-boundary-fix/0N-*.patch`，确认测试失败（任务 3 为编译失败，因为字段还不存在；任务 1 无 Go 测试，跳过）
- [ ] 应用其余部分：`git apply --exclude='*_test.go' docs/design/taint-boundary-fix/0N-*.patch`，确认测试通过
- [ ] `go vet ./...`、`go test -race ./...`、`bash scripts/verify_imports.sh`、`make fmt-check`、`bash scripts/check_api_compat.sh`
- [ ] 提交并推送

任务 1 单独开 PR 并先合并：任务 2–5 合入后若以 `fix:` 开头会自动发版，应先让发版逻辑正确。任务 1 的提交标题用 `ci:`，不触发发版。任务 2–5 合成第二个 PR，**其合并会触发自动发版**，合并前须再次取得许可。

## 5. 风险

### 5.1 试改中已发现并修正

第一版 `ci-r2-01` 改法在 gate 中用 `grep` 过滤正式 tag。该步骤启用了 `pipefail`，没有匹配时返回 1，**会拦下所有正常发版**。补丁已用 `|| true` 兜住，并写了注释。

### 5.2 行为变化与缓解

| 失败模式 | 影响 | 缓解 |
|---|---|---|
| 审批变多 | 过去漏掉的写操作现在会问；没有 Approver 时被拒绝 | 这是修复目的。对照测试保证没读过不可信内容时不多问；CHANGELOG 写明 |
| 升级前已答复的审批被重新询问 | 恢复时才看见污点的调用会多出一次审批，操作键不同，旧答复不适用 | 只会多问，不拒绝恢复；写入升级须知。由代码推断，未做跨版本恢复测试 |
| 旧操作记录没有 `Taints` | 升级前完成的操作，回放时仍不还原污点 | 不处理，由宿主负责，见第 7 节 |
| 回滚到旧版本 | 旧版本忽略 `taints` 字段，能读记录，但缺陷重现 | 回滚期间未完成的运行按旧口径处理。由解码逻辑推断，未实测 |
| 并行调用时嵌套 Agent 看到兄弟工具刚写入的来源 | 是否审批可能随时序变化 | 只会多问；图的并行分支有隔离，不受影响。由代码推断，未专门测试 |
| 等待分支的来源并到节点级 | 恢复后兄弟分支以它为基线，可能多问 | 不改检查点格式的代价；同一次运行内仍隔离（有测试） |
| CHANGELOG 规则误升版本 | 只应写 patch 的发布被升为 minor | 回放全部历史 patch 版本，只命中 v0.60.1、v0.72.2，正是报告认定的两次误发；纯文档提交仍不触发发版 |

回滚：代码按提交 `revert`；已发布的版本不能撤回，只能发补丁版本并 `retract`。

## 6. 文档同步

| 文档 | 修改 | 任务 |
|---|---|---|
| `.github/RELEASE.md`、`.github/workflows/README.md` | 预发布 tag 不参与升版；CHANGELOG 判定规则 | 1 |
| `docs/design/GRAPH_TAINT_G03.md` | 71 行 `CurrentTaint` 改为含外层链；123、135 行“失败只上报本节点”改为上报累计污点（现与 17、142 行矛盾）；补等待分支与路由 | 2、4 |
| `docs/guides/EXECUTION_GOVERNANCE_CN.md` 及英文版 | 补 `durable.Do` 回放还原、旧记录口径、失败与暂停也上报、替换结果不去标签 | 3、4、5 |
| `workflow/README.md`、`README_CN.md` 第 47 行 | 失败、暂停也交回污点 | 4 |
| `CHANGELOG.md` | `### 修复：不可信来源跨边界丢失`，附行为变化与升级须知 | 1–5 |

## 7. 已确认的决定

1. **旧操作记录**：不考虑旧数据。没有 `Taints` 的记录按“没有污点信息”处理，框架不追溯也不兼容，由宿主自行处理（例如升级前跑完未完成的运行）。没有采用合并报告原先“按不可信处理”的建议：模型调用、工具、审批都经过 `durable.Do`，那样会让升级前的每个未完成运行都变成有污点。
2. **执行顺序**：先任务 1，后任务 2–5。

## 8. 验证记录（12-29-2026，仓库副本，基于 `659a152d`）

| 检查 | 结果 |
|---|---|
| 改动前全量测试 | 82 个包通过 |
| 新增测试对原代码 | 缺陷测试失败，“没有污点时不受影响”的对照通过；`core/durable` 的新测试因缺少 `Taints` 字段编译失败 |
| 改动后 `go test -race ./...` | 82 个包通过，原有测试一条未改；`workflow` 另以 `-count=3` 通过 |
| 逐个应用补丁 | 每步之后 `execscope`、`durable`、`tools`、`workflow`、`builder`、`multiagent` 均通过（未带 `-race`） |
| `go vet`、导入分层、API 兼容（对 v0.83.0） | 通过，无不兼容变更 |
| 发版流程 | 从 YAML 抽取脚本在临时仓库运行：`v1.0.0-rc.1` 后合入 `fix:` 得到 `v0.84.0`（含此前的 `feat:`），不再是 `v1.0.1`；重跑旧作业不再打低版本；正常发版不受影响 |

未验证：GitHub 上真实触发工作流；真实旧版本数据的跨版本恢复；仓库内其他独立 Go 模块。
