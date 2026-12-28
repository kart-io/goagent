# interfaces Bug 审核（第二轮）

## 结论

- 盲审：P0×0、P1×0、P2×1、P3×2，均已复现；另有 3 条移交（不计入数量）。
- 对比后：P0×0、P1×0、P2×1、P3×2。两轮一致 2 条（`Document.Clone` 由第一轮的 P3 改取 P2），第二轮新增 1 条（interfaces-r2-03），第一轮独有 0 条。
- 最重要：
  1. `Document.Clone` 声明深拷贝，实际共享嵌套元数据（interfaces-r2-01）。
  2. `ToolMetadata` 的 godoc 说未确认的自报 `DangerMedium` 会被清除，实际保留并参与风险上限裁决（interfaces-r2-02）。

盲审说明：阶段一没有查看第一轮报告、项目纪要、git 提交记录，也没有查询 claude-mem。会话压缩恢复时，钩子自动注入了一批 claude-mem 历史标题，内容是其他目录第二轮审核的进度，没有 `interfaces` 的发现，未采用。阶段一读过本目录的规程文件 `README.md`，其进度表含其他目录的计数。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `authority.go` | 381 | 是 | 未发现 bug |
| `tool.go` | 284 | 是 | r2-02、r2-03（godoc 与实现不符） |
| `store.go` | 168 | 是 | r2-01 |
| `long_term_memory.go` | 78 | 是 | 未发现 bug；已对照 `memory/builder_contract.go` 与 builder 调用点 |
| `cache.go` | 54 | 是 | 未发现 bug（只有接口） |
| `token.go` | 53 | 是 | 未发现 bug |
| `retrieval.go` | 26 | 是 | 未发现 bug（只有接口） |
| `clock.go` | 18 | 是 | 未发现 bug |
| `doc.go` | 14 | 是 | 未发现 bug |
| `retrieval_source.go` | 10 | 是 | 未发现 bug |

目录没有子目录。7 个测试文件与两份 README 也已读。

## 发现

复现统一使用 `/private/tmp/claude-501/s/907756126884/scratchpad/r2/interfaces/overlay.json`，在仓库根目录运行。

### interfaces-r2-01 `Document.Clone` 不是深拷贝，嵌套元数据与原文档共享

- 严重度：P2；证据：已复现
- 位置：`interfaces/store.go:106-123`
- 触发条件：`Metadata` 的值是切片或 map（字段 godoc 列出的 `tags` 就是典型情况），克隆后修改任一方的嵌套值。
- 预期：godoc 写明 “Clone creates a deep copy of the document”，两份文档互不影响。
- 实际：只逐键复制顶层 map，嵌套的切片和 map 仍是同一个对象。
- 影响：本仓库没有生产调用。使用方在 goagent-contrib：`retrieval/vector_store.go:160` 与 `retrieval/keyword_retriever.go:84` 用 `Clone` 隔离返回结果与库内文档，调用方改动结果的嵌套元数据会改到库内文档；并发检索时还可能产生数据竞争（竞争为推断，未测）。
- 复现（`interfaces_r2_test.go` 的 `TestR2DocumentCloneIsDeep`）：

```bash
GOWORK=off go test -count=1 -v -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/interfaces/overlay.json -run '^TestR2DocumentCloneIsDeep$' ./interfaces/
```

```text
zz_r2_test.go:15: 原文档 tags[0] = "已篡改"，期望 售后
zz_r2_test.go:18: 原文档 来源.部门 = "已篡改"，期望 客服
--- FAIL: TestR2DocumentCloneIsDeep (0.00s)
```

- 修复方向：递归复制 JSON 类容器（map 与切片）；无法复制的值在 godoc 中写明仍共享。

### interfaces-r2-02 godoc 称未确认的自报 `DangerMedium` 会被清除，实际保留

- 严重度：P3（契约文字错误；由此产生的放行问题见移交 1）；证据：已复现
- 位置：`interfaces/tool.go:64-66`；`tools/dispatcher.go` 的 `MetadataOverride` godoc 有同样的说法
- 触发条件：本地工具自报 `DangerMedium`，宿主没有登记覆盖项。
- 预期：godoc 写明 “without an override … a Danger below DangerHigh is cleared”。
- 实际：`governedMetadata`（`tools/dispatcher.go:333-348`）只清除 `DangerLow`。`TestGovernedMetadataKeepsOnlyTightening`（`tools/metadata_trust_test.go`）与 `CHANGELOG.md` 都写明保留中危，所以错的是 godoc。
- 复现（`tools_r2_test.go` 的 `TestR2UnconfirmedMediumDangerIsCleared`）：

```bash
GOWORK=off go test -count=1 -v -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/interfaces/overlay.json -run '^TestR2UnconfirmedMediumDangerIsCleared$' ./tools/
```

```text
自报 ""，MaxRiskLevel=medium：err=工具 "refund_order" 被授权作用域拒绝：工具 "refund_order" 风险等级 "high" 超出授权上限 "medium"
自报 "low"，MaxRiskLevel=medium：err=工具 "refund_order" 被授权作用域拒绝：工具 "refund_order" 风险等级 "high" 超出授权上限 "medium"
自报 "medium"：Descriptor().Danger = "medium"，期望已清除
自报 "medium"，MaxRiskLevel=medium：err=<nil>
自报 "medium" 未经宿主确认却通过 MaxRiskLevel=medium
--- FAIL: TestR2UnconfirmedMediumDangerIsCleared (0.00s)
```

- 修复方向：先裁决移交 1。若改实现，godoc 不用动；若保留实现，把两处 godoc 改为只清除 `DangerLow`。

### interfaces-r2-03 `ToolOutput.Labels` 的 godoc 与 README 都和实际行为不符

- 严重度：P3；证据：已复现
- 位置：`interfaces/tool.go:239-243`、`interfaces/README_CN.md:51` 附近、`interfaces/README.md:51` 附近
- 触发条件：不可信工具的结果没有自带 `source` 标签。
- 预期：godoc 写明 “the Dispatcher sets both on results of untrusted tools”，即 `trust` 与 `source` 都由 Dispatcher 设置。
- 实际：`labelUntrusted`（`tools/dispatcher_admission.go:305-323`）设置的是 `trust` 和 `tool`，`source` 只有工具自带时才存在。`docs/guides/EXECUTION_GOVERNANCE_CN.md` 的描述与实现一致。按 godoc 读 `Labels["source"]` 的宿主会得到空值。两份 README 还写着 `Labels` “预留，目前不传播”，而它已参与污点裁决。
- 复现（`tools_r2_test.go` 的 `TestR2DispatcherSetsSourceLabel`）：

```bash
GOWORK=off go test -count=1 -v -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/interfaces/overlay.json -run '^TestR2DispatcherSetsSourceLabel$' ./tools/
```

```text
Labels=map[tool:fetch_mail trust:untrusted]
Labels = map[tool:fetch_mail trust:untrusted]，期望同时含 trust 与 source
--- FAIL: TestR2DispatcherSetsSourceLabel (0.00s)
```

- 修复方向：改 godoc 与两份 README：Dispatcher 设置 `trust` 与 `tool`，`source` 由工具自带。

## 存疑

无。

## 已排除

- `Principal.Clone`、`AuthorityScope.Clone` 漏字段：两者的引用类型字段都已复制。
- `TokenUsage.Add`、`IsEmpty` 漏字段：6 个字段都已覆盖。
- `Narrow` 交集为空后变成“不限”：实现改为全部拒绝，正确。
- `Narrow` 的 `ResourceScopes` 冲突时保留父值：godoc 写明。
- `AllowedTools` 为空等于不限、JSON 往返后仍不限：godoc 写明。
- `AllowsDanger("")` 按低危放行：内核在 `checkAuthorityScope`（`tools/dispatcher_admission.go`）先把非只读工具的空等级换成 `DangerHigh`，且覆盖项的 `Danger` 必填。
- 负的 `ExpiresAtUnix` 视为不过期：Dispatcher 与接口一致，只判断大于 0。
- `BindAuthority` 出错时返回 nil ctx：有测试固定。
- 用新的根 ctx 重新绑定可以绕过收窄：治理指南写明。
- `AuthRequest.Args` 在 Layer 2 可能为 nil：`Dispatcher.prepareCallInput`（`tools/dispatcher.go:550`）拒绝 nil 参数，契约成立。
- 召回引用为空时 `HydrateRecall` 误还原全部引用：空引用集编码为 `null`，读回后长度为 4，不会落入 “nil/empty” 分支（`rawnull_test.go` 的 `TestR2RawNull` 通过）。
- 工具输出经日志后类型改变：`tools/dispatcher_durable.go` 注释写明首次执行与回放都经过同一 JSON 边界，数字按 `json.Number` 解码，大整数不丢精度。
- 业务拒绝标记可由工具伪造：标记在 `ToolOutput` 字段之外，类型不导出（`tools/rejected.go`）。
- `Document.Clone` 把 nil 的 `Metadata`、`Embedding` 变成空值：有测试固定。

## 移交

1. **tools（P2，已复现）：自报 `DangerMedium` 可放宽风险上限。** `MaxRiskLevel=medium` 时，未声明等级或自报 `low` 的工具按 `high` 被拒，自报 `medium` 的却放行（输出见 r2-02）。`governedMetadata` 的理由是“未声明按低危处理，所以只有自报低危是放宽声明”，而 `checkAuthorityScope` 已把未声明按高危处理，这个理由不再成立。需决定中危是否也要宿主确认。
2. **builder / tools（P2，已复现）：裸工具的 `ValidatableTool.Validate` 不会被调用。** `interfaces/README_CN.md` 与 `docs/api/TOOL_API.md:27` 都写“执行前自定义校验”。路径：`builder/configurable_agent.go` 的 `callTool` → `tools.InvokeUngoverned`（`tools/ungoverned.go:26`）→ `t.Invoke`，全程没有调用 `Validate`；`builder/durable_turn.go` 的预校验只查 Schema。`docs/architecture/current-state.md` 列出的裸工具缺口也没有提到这一项。

```bash
GOWORK=off go test -count=1 -v -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/interfaces/overlay.json -run '^TestR2BareToolValidateIsCalled$' ./builder/
```

```text
经Dispatcher=true：Validate 调用 1 次，工具执行 0 次，err=金额不能为负
经Dispatcher=false：Validate 调用 0 次，工具执行 1 次，err=<nil>
--- FAIL: TestR2BareToolValidateIsCalled (0.00s)
```

3. **tools/middleware 文档（P3，已确认）：** `tools/middleware/README_CN.md:67` 与 `docs/guides/TOOL_MIDDLEWARE_CN.md:39`（及英文版）称 Dispatcher 不解包 `WrappedTool`、`ValidatableTool` 会丢失；实际 `unwrapToolAs`（`tools/validator.go`）沿 `Unwrap()` 链查找，`tools/dispatcher.go:584` 已使用，`CHANGELOG.md:505` 也这样记录。

## 与第一轮对比

第一轮报告：`docs/reviews/bug-hunt/interfaces.md`，2 条发现，无存疑项。

| 第一轮编号 | 第二轮编号 | 归类 | 核实依据 |
|---|---|---|---|
| interfaces-01（P3） | interfaces-r2-02（P3） | 两轮一致 | `governedMetadata`（`tools/dispatcher.go:340-343`）只清 `DangerLow`，与 `interfaces/tool.go:64-66`、`tools/dispatcher.go:135-137` 矛盾。定级相同 |
| interfaces-02（P3） | interfaces-r2-01（P2） | 两轮一致，取 P2 | 第一轮定 P3 时把 contrib 的影响标为读码推断；本轮已实测成立（见下），公开契约被违反且会改到库内数据、触发数据竞争 |
| 无 | interfaces-r2-03（P3） | 第二轮新增 | 在 `BUG_HUNT_REPORT.md`、`GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md`、`doc/项目纪要-costa.md` 中查重，无相同记录，也未记为有意取舍 |

第一轮独有：无（成立、不成立、未定都没有）。第一轮存疑项：无。

### interfaces-r2-01 的补充实测（阶段二）

盲审时“并发时可能产生数据竞争”只是推断。阶段二用 `contrib_r2_test.go` 对 goagent-contrib 的 `MemoryVectorStore.Get`（`retrieval/retrieval_memory_store.go:290`）实测。contrib 依赖 goagent v0.72.0，该版本的 `Clone` 与当前源码相同。在 goagent-contrib 的 `retrieval` 目录运行：

```bash
GOWORK=off go test -race -count=1 -v -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/interfaces/contrib.json -run '^TestR2ReturnedDocument' .
```

```text
zz_r2_test.go:24: 库内文档标签 = "机密"，期望 公开
--- FAIL: TestR2ReturnedDocumentIsolated (0.00s)
WARNING: DATA RACE
--- FAIL: TestR2ReturnedDocumentRace (0.00s)
```

### 移交项查重

| 移交项 | 结果 |
|---|---|
| 1 自报中危放宽上限 | 与第一轮 `tools-12`（P2）相同。`BUG_HUNT_REPORT.md:154` 记为待用户拍板；若决定保留现行为，只剩 interfaces-r2-02 的文档错误 |
| 2 裸工具不调用 `Validate` | 新增：第一轮分报告与三份查重文档均无记录 |
| 3 中间件文档称不解包 | 第一轮未见；第二轮 `tools-sub.md` 已收录，不重复计数 |

## 主会话复核

- 重跑本仓库三个包与 goagent-contrib `retrieval` 的复现测试，结果与报告一致；`Document.Clone` 的数据竞争属实，同意 r2-01 取 P2。
- 移交 1 即 `tools-12`，已计在 `tools`，不另计，待用户拍板。移交 3 已由 `tools-sub` 收录。
- 移交 2（裸工具不调用 `Validate`）行为已复现，但不计 bug：`docs/guides/USER_GUIDE_CN.md:29` 写明经 `Dispatcher.Tools()` 注册才获得校验，第一轮复核 `evaluation` 时也已裁决参数校验是 Dispatcher 的职责。`docs/api/TOOL_API.md:27` 与 `interfaces/README*.md:29` 没有写这个前提，建议补一句。
- 统一口径：成立 3 条（P2×1、P3×2），两轮一致 2，第一轮独有成立 0，否定 0，新增 1。
