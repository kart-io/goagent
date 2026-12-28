# execution Bug 审核（第二轮）

- 基线：`093f5ff1`；`git diff --stat 093f5ff1 -- '*.go'` 无输出，审核时 Go 代码与基线一致
- 盲审声明：写完“移交”及以上各节之前，没有打开第一轮报告、项目纪要、git 提交记录，也没有查询 claude-mem。会话钩子自动注入过历史标题（只有“某目录审核完成”一类），其中没有 execution 的发现内容，未使用。
- 复现测试：`/private/tmp/claude-501/s/907756126884/scratchpad/r2/execution/r2_test.go`，注入文件为同目录 `overlay.json`

运行全部复现（在仓库根目录）：

```bash
GOWORK=off go test -count=1 -v -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/execution/overlay.json -run '^TestR2' ./execution/
```

## 结论

盲审：P0 0、P1 0、P2 2、P3 2，共 4 条，全部已复现；存疑 1 条。

对比后：两轮一致 2（均 P2），第一轮独有 0，第二轮新增 2（均 P3）；成立的合计 P2 2、P3 2。存疑 1 条在阶段二查明不成立。

最重要的两条：

1. `execution-r2-01`：外层 ctx 已绑定用量钩子时，`Scope.Config.UsageHook` 不会被调用，也不报错，计费或配额统计静默缺失。
2. `execution-r2-02`：`RewindSession` 的 godoc 说记忆通知失败后可以安全重试 `mem.Rewound`；如果重试前会话又有了新轮次，重试会把新轮次的有效记忆也判为已回退。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `execution/scope.go` | 355 | 是 | 01、03 |
| `execution/governed.go` | 93 | 是 | 未发现问题（带类型 nil 见“已排除”） |
| `execution/rewind.go` | 44 | 是 | 02；存疑 1 |
| `execution/errors.go` | 74 | 是 | 04 |

测试文件已读，用于判断意图。

## 发现

### execution-r2-01 外层已绑定用量钩子时，Scope 的 UsageHook 静默失效

- 严重度：P2；证据：已复现
- 位置：`execution/scope.go:268-336`（`Bind`，既不覆盖也不检查）；`core/budget/usage_hook.go:58-69`（ctx 单独绑定的钩子优先于 Scope）
- 触发条件：宿主中间件或父执行先调用 `budget.WithUsageHook(ctx, h1)`，再用配置了 `UsageHook: h2` 的 Scope 绑定同一个 ctx。
- 路径：`Bind` 只把 Scope 放入 ctx（`scope.go:307-308`）→ 对 Observer、Tracer 重新绑定以“保持内层优先语义”（`scope.go:310-316`），没有处理 UsageHook → `builder/agent_usage.go:146` 调 `NotifyUsage` → `usageHookFrom` 先命中外层绑定并返回 h1。
- 预期：Scope 显式配置的钩子生效（与 Observer、Tracer 一致；`WithUsageHook` 的 godoc 也写明子级可以替换），或者像预算、会话那样报冲突。
- 实际：h2 从不被调用，用量记到外层目标，没有任何提示。

复现 `TestR2ScopeUsageHookShadowed`（经 `builder.Build` 和 `Invoke` 真实执行）：

```
外层无钩子（对照）  用量钩子：外层=0 Scope=1；观测事件：外层=0 Scope=6   PASS
外层有钩子          用量钩子：外层=1 Scope=0；观测事件：外层=0 Scope=6   FAIL expected: 1 actual: 0
外层显式清除        用量钩子：外层=0 Scope=0；观测事件：外层=0 Scope=6   FAIL expected: 1 actual: 0
```

同一次执行里 Observer 是 Scope 生效、UsageHook 是外层生效。第三种情况（外层用 nil 清除）的结论弱一些：清除也可能是宿主有意为之，修复时需要定下语义。

- 证伪尝试：`Bind` 的冲突检查（`scope.go:279-296`）没有 UsageHook；现有测试 `scope_wave2_test.go:157` 只覆盖绑定之后再清除，没有覆盖绑定之前已有钩子；没有找到说明这是取舍的文档。
- 修复方向：`s.config.UsageHook != nil` 时在 `Bind` 中调用 `budget.WithUsageHook`。

### execution-r2-02 按 godoc 重试记忆回退，会使回退之后的新记忆失效

- 严重度：P2；证据：已复现
- 位置：`execution/rewind.go:17-19`（契约）、`execution/rewind.go:28-31`；`memory/rewind.go:25-27`（判定）；`interfaces/long_term_memory.go:74-78`（接口没有上界）
- 触发条件：`session.Rewind` 成功、`mem.Rewound` 失败；宿主继续对话并产生新记忆后，再按 godoc 重试 `mem.Rewound(ctx, sessionID, to)`。
- 预期：godoc 称 “so the host can retry mem.Rewound safely (Rewound is idempotent)”，重试只影响被回退的轮次，即序号在 `(to, 回退事件序号)` 之间的轮次。
- 实际：判定条件只有 `max(From, To) > to`，没有上界。回退后的新轮次序号同样大于 `to`，有效的新记忆被标为 `rewound`，不再被召回；同一判定也用于待处理的抽取任务（`memory/memory.go`，`Rewound` 中遍历 `t.Jobs` 处），这部分只读过代码，未单独复现。

复现 `TestR2RewoundRetryKeepsNewTurns`：

```
to=1 rewindSeq=3 新轮=4；旧轮失效="rewound" 新轮失效="rewound"
Error: Should be true   Messages: 回退之后的有效轮次被重试误判为已回退
```

- 边界：失败后立刻重试、期间没有新轮次时没有问题，因此定为 P2。
- 修复方向：把回退事件序号传给记忆作为上界（需要改接口）；至少把 godoc 改为“会话产生新轮次之前必须重试成功”。

### execution-r2-03 NewScope 不会一次报出 BudgetConfig 的问题

- 严重度：P3；证据：已复现
- 位置：`execution/scope.go:80-82`（契约）、`scope.go:108-110`（提前返回）、`scope.go:119-135`（之后才校验 BudgetConfig）
- 触发条件：`BudgetConfig` 有误，同时还有其他配置错误。
- 预期：godoc 写明 “reporting all configuration problems at once”。`Budget` 的 RootKey 不符会一起报出，`BudgetConfig` 的不会。
- 实际：`{RunID: "run", Timeout: -1, BudgetConfig: {RootKey: "other", Version: "v1"}}` 只报 Timeout，修好后才看到 RootKey 错误。不会让错误配置通过。

复现 `TestR2NewScopeReportsAllProblems`：

```
execution: Timeout 不能为负数
Error: Error "execution: Timeout 不能为负数" does not contain "RootKey"
```

- 修复方向：把 BudgetConfig 的校验并入汇总错误。

### execution-r2-04 Report 不会发给绑定的观测器，与 README 不符

- 严重度：P3；证据：已复现
- 位置：`execution/README.md`“Key API”表中 `Report(ctx, err)` 一行（“Report an execution error to the bound observer/telemetry”）、`execution/README_CN.md:77`；实现 `execution/errors.go:46-62`
- 触发条件：宿主按 README 只配置 `Observer`，没有配置 `Errors.Report`。
- 预期：绑定的观测器收到错误。
- 实际：`errors.go:53-55` 在 `Errors.Report == nil` 时直接返回，观测器收不到任何事件，故障无声丢失。

复现 `TestR2ReportReachesObserver`：

```
Error: Should NOT be empty, but was []
Messages: 绑定的观测器没有收到 Report 的错误
```

- 说明：godoc 没有承诺观测器会收到，更可能是文档错误。
- 修复方向：README 改为“交给 `Config.Errors.Report`，未配置时不上报”。

## 存疑

1. `RewindSession` 遇到会话存储“返回错误但已提交”时，返回 `0, err` 且不通知记忆（`rewind.go:24-27`），用原来的 `expected` 重试会冲突，被回退轮次的记忆可能继续被召回。缺少的证据：`session.Store` 的契约是否允许并要求调用方处理结果未知的提交，以及仓库内的存储能否真实出现。最短验证：读 `core/session` 的 Store 契约，并用“写入成功但返回错误”的存储包装跑一次。

## 已排除

| 候选 | 排除依据 |
|---|---|
| Observer/Tracer 覆盖外层时条件 `observe.Enabled(ctx)` 可能为假 | 先放入 Scope 再判断，`Enabled` 能从 Scope 读到 Observer 或 Tracer，条件恒真（`core/observe/event.go:119-165`）；01 的测试里 Scope 的观测器收到全部事件 |
| 在未绑定的 ctx 上 `Build`，Scope 的 SessionLog 会丢 | `docs/guides/HOST_INTEGRATION_CN.md:15` 与 README 示例都要求 `Build(runCtx, spec)`，示例 `execution-governed/main.go:79` 也用已绑定的 ctx |
| `NewGovernedSpec` 接受带类型 nil 的 `Authorization` | 实测 `NewDispatcher` 与 `NewGovernedSpec` 都不报错；但调用时的 panic 在 `tools/dispatcher_admission.go:283-287` 恢复成错误，工具不会执行。没有绕过，属于“可以更早报错” |
| `Report` 的调用位置层数错误 | 逐层核对 `callerLocation(skip + 2)` 正确，`TestReportLocationPointsAtCaller` 覆盖 |
| ctx 有预算而 Scope 没有时被忽略 | `scope.go:291-293` 报冲突 |
| 绑定时已过期会泄漏定时器 | `scope.go:331-334` 先 cancel 再返回错误 |
| Scope.Logger 覆盖或重复添加日志观察者 | `observe.AddLogObserver` 的 godoc 写明至多一个，属于约定 |
| `ConfigureSpec` 覆盖已有身份 | `docs/guides/HOST_INTEGRATION_CN.md` 写明由它设置，之后不要另行覆盖 |
| 权限为空切片时意外放开 | `BindAuthority` 只允许收窄，空切片与 nil 同义，且有文档 |

## 移交

- **builder（P2，已复现）**：`builder/spec.go:77` 用 `cfg.SessionLog != scopeLog` 直接比较接口。存储是不可比较的值类型（例如含切片的结构体包装），且 Spec 与 Scope 都设置同一个存储时，`Build` 直接 panic：`runtime error: comparing uncomparable type execution_test.r2Uncomparable`。复现：`TestR2UncomparableSessionLogBuild`。`execution/scope_test.go:170-197` 对 Journal 专门测试了不可比较的存储，说明这类输入在支持范围内。
- **memory / interfaces**：`Rewound` 没有上界，见 02；根因修复在这两个包。

## 与第一轮对比

第一轮报告：[bug-hunt/execution.md](../bug-hunt/execution.md)（P2 2 条，无存疑）。

| 第一轮编号 | 第二轮编号 | 归类 | 核实依据 |
|---|---|---|---|
| execution-01 | execution-r2-02 | 两轮一致，P2 | 根因相同：`memory/rewind.go:25-27` 只判断 `> to`。两轮用不同的失败方式（第一轮 ctx 缺命名空间，本轮存储一次性报错）各自复现。第一轮走了真实的抽取任务，证据更完整 |
| execution-02 | execution-r2-01 | 两轮一致，P2 | 根因与三种情形的结果相同，本轮重新跑过。第一轮另引 `docs/design/TOKEN_USAGE_HOOK.md:11`（子 Builder 的非 nil 钩子替换继承项），已核对，支持“内层应生效”，对“外层清除”的情形同样适用 |
| — | execution-r2-03 | 第二轮新增，P3 | 合并报告、架构审计、项目纪要中检索 `BudgetConfig` 等关键词，没有相关记录 |
| — | execution-r2-04 | 第二轮新增，P3 | 同上，检索 `ErrorPolicy`、`Errors.Report`、`execution/README`，没有相关记录 |

第一轮独有的发现：无。第一轮存疑项：无。

补充说明：

- 盲审“存疑 1”查明不成立：`core/session/store.go` 的 `Store` 契约写明，提交结果未知时调用方须重新 `Read` 判断。`RewindSession` 已把错误原样返回，宿主重读后可自行调用 `mem.Rewound`，属于已写明的约定。
- 两轮对带类型 nil 的 `Authorization` 结论一致：装配不报错，但调用时失败关闭，不算 bug。第一轮实测工具执行 0 次。
- 移交的 `builder/spec.go:77` panic 在两轮已有的分报告中没有检索到，需由主会话归入 builder；同类问题见第一轮 core-budget-05（`sameStore` 比较不可比较的值）。

## 主会话复核

- 重跑 `^TestR2` 全部用例，结果与报告一致：4 条发现与 1 条移交均失败（即复现），`TestR2TypedNilAuthorization` 通过。
- 已对读 `scope.go` 的 `NewScope`、`Bind`，`rewind.go`，`errors.go`，`core/budget/usage_hook.go`，`memory/rewind.go`，与报告描述一致。`Bind` 对 Observer、Tracer 重新绑定以保持内层优先，唯独没有处理 UsageHook。
- 移交的 `builder/spec.go:77` panic 归入 builder，编号 `builder-r2-13`。报告建议 P2，这里取 P3：触发条件少见，且同类的 `core-budget-05` 两轮都定为 P3。
- 统一口径：成立 4 条（P2×2、P3×2），两轮一致 2，第一轮独有成立 0，否定 0，新增 2。
