# tools Bug 审核（第二轮）

范围：`tools/*.go`（不含子目录）。基线 `093f5ff1`，审核时 HEAD `b667e4ea`，两者之间产品代码无差异。

盲审声明：盲审期间没有打开第一轮报告、项目纪要、git 提交记录，也没有检索 claude-mem。会话启动钩子曾自动注入 claude-mem 的观察标题，从中可知第一轮审核存在及其他包的概括性标题，没有看到关于 `tools` 的具体发现。

## 结论

盲审发现 10 条：P0 0 条，P1 2 条，P2 6 条，P3 2 条，全部已复现；另有存疑 1 条。

最重要的三条：

1. `tools-r2-01`：只要配置了 Pipeline（包括空的 `&Pipeline{}`），工具在超时或取消时刻已成功的结果会被记为失败，状态单元丢失；允许重试的工具恢复后重复执行副作用。
2. `tools-r2-02`：被替代执行且已完成的调用，回放时按原工具的 `MaxAttempts` 比对，两者不同就拒绝回放，运行无法恢复。
3. `tools-r2-04`：宿主只想覆盖重试次数，却使 Resumable 子流程失去等待续跑能力，审批暂停变成永久失败。

对比第一轮后（盲审条目不改，修正见文末对比表）：合并去重共 16 条，P0 0 条，P1 3 条，P2 8 条，P3 5 条。

- 两轮一致 8 个第一轮编号（01、02、03、04、07、08、09、10），对应本轮 7 条。
- 第一轮独有·成立 4 条（05、06、11、12）；不成立 0 条；未定 0 条。
- 第二轮新增 3 条：`tools-r2-04`、`tools-r2-05`、`tools-r2-09`。
- 两轮共同的存疑项已复现，转为成立（P3），计入合计。
- 定级变化：`tools-r2-06` 由 P2 改取 P1，已复现写工具跳过污点审批。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `tools/argument_error.go` | 151 | 是 | 无发现 |
| `tools/binding.go` | 315 | 是 | 无发现 |
| `tools/call_scope.go` | 51 | 是 | 无发现 |
| `tools/dispatcher_admission.go` | 359 | 是 | r2-02、06（相关路径） |
| `tools/dispatcher_durable.go` | 274 | 是 | r2-02、03、04、05 |
| `tools/dispatcher_execute.go` | 263 | 是 | r2-01 |
| `tools/dispatcher.go` | 785 | 是 | r2-05、06、07 |
| `tools/doc.go` | 4 | 是 | 无发现 |
| `tools/errors.go` | 16 | 是 | 无发现 |
| `tools/exposure.go` | 95 | 是 | 无发现 |
| `tools/function_tool.go` | 453 | 是 | r2-08、09 |
| `tools/governance.go` | 31 | 是 | 无发现 |
| `tools/hookspec.go` | 194 | 是 | 无发现 |
| `tools/pipeline_approval.go` | 277 | 是 | 无发现 |
| `tools/pipeline_grants.go` | 500 | 是 | 存疑 1 |
| `tools/pipeline.go` | 529 | 是 | r2-06（相关路径） |
| `tools/reconciliation.go` | 48 | 是 | 无发现 |
| `tools/registry.go` | 95 | 是 | 无发现 |
| `tools/rejected.go` | 101 | 是 | 无发现 |
| `tools/runnable_tool.go` | 230 | 是 | 无发现 |
| `tools/tool_errors.go` | 175 | 是 | 无发现 |
| `tools/tool.go` | 95 | 是 | 无发现 |
| `tools/ungoverned.go` | 59 | 是 | 无发现 |
| `tools/validator.go` | 465 | 是 | r2-10 |
| `tools/writeback.go` | 556 | 是 | 无发现 |

## 发现

复现方式：测试文件在草稿目录，用 overlay 注入，不改仓库。

```
go test -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/tools/overlay.json -run '^TestR2' ./tools/ -v
```

### tools-r2-01 配置 Pipeline 后，迟到的成功被记为失败并可能重复执行

- 严重度：P1。证据：已复现。
- 位置：`tools/dispatcher_execute.go:28-38`；对照 `tools/dispatcher_execute.go:91-96`、`tools/dispatcher_durable.go:164`。
- 触发条件：Dispatcher 配置了任意非 nil 的 Pipeline，有日志，工具返回成功时单次超时已到或调用方已取消。
- 实际：`runTool` 按约定同时返回成功结果与 ctx 错误，`execute` 见到错误就 `return nil, err`，结果被丢弃。`invokeDurable` 只能把操作记为 `failed`。输出单元与写回回执都没有写入。声明了重试的工具恢复后再次执行；默认策略的写工具恢复后报 needs host attention。
- 预期：与没有 Pipeline 时一致，记为 `completed`，恢复时回放。`runTool` 的注释写明“持久路径仍据结果记为已完成，恢复时回放而不再执行”。
- 现有测试 `TestLateSuccessAppliesCellsBeforeReturn` 只覆盖没有 Pipeline 的情况。
- 复现：`TestR2LateSuccessWithPipeline`、`TestR2LateSuccessWithPipelineDefaultPolicy`。

```
无Pipeline: status=completed kind=         cell=true  resumeErr=<nil> runs=1
空Pipeline: status=failed    kind=canceled cell=false resumeErr=<nil> runs=2
默认策略:   operation "tool/c1" needs host attention (canceled)
```

- 修复方向：`around` 返回错误但同时有成功结果且 ctx 已结束时，继续带出结果与 ctx 错误；需决定此时 Post 是否仍执行（钩子收到的是已结束的 ctx）。

### tools-r2-02 已完成的替代调用按原工具的 MaxAttempts 比对，拒绝回放

- 严重度：P1。证据：已复现。
- 位置：`tools/dispatcher_admission.go:106-108`（已完成时返回 nil admission）、`tools/dispatcher_durable.go:19-23`、`core/durable/operation.go:390-392`。
- 触发条件：PreHook 用 `PreSubstitute` 换成另一工具，替代工具的 `MaxAttempts` 与原工具不同（宿主覆盖、`DurablePolicyProvider`、`DurableCallPolicyProvider` 都会造成；例如替代工具是非 Resumable 的 RunnableTool，其值为 1，而默认值为 3），调用完成后运行恢复。
- 实际：首次执行按替代工具的策略记录；回放时 `admitted == nil`，策略改取原工具，`durable.Do` 在检查完成状态之前先比较 `MaxAttempts`，返回 ErrOperationIntentChanged。
- 预期：已完成的调用直接回放（`tools/dispatcher.go` 准入处注释：“工具已完成的调用直接回放，不再准入”）。
- 复现：`TestR2SubstitutedReplayDiffAttempts`。两者 `MaxAttempts` 相同时回放正常（`TestR2SubstitutedReplay` 通过）。

```
status=completed maxAttempts=1
replay refused: operation intent or attempt policy changed
```

- 修复方向：已知记录完成且没有 admission 时，用记录中的 `MaxAttempts` 构造策略。

### tools-r2-03 宿主核对为 applied 时丢失输出绑定单元

- 严重度：P2。证据：已复现。
- 位置：`tools/dispatcher_durable.go:101-120`；对照同文件工具自核对路径对 `produceCells` 的调用。
- 触发条件：工具实现 `ReconcilableTool` 并绑定了 `Outputs`，调用中断后宿主用 `WithReconciliation` 给出 `applied`，工具的 Reconcile 找到真实结果。
- 实际：输出取自真实结果，但只写回执，不生成输出单元；依赖该单元的后续工具报“尚未记录”。
- 预期：与工具自行核对时一致。`OutputBinding` 的约定是把成功结果中 `Path` 的值记为单元。固定说明文本作结果时没有该字段，修复时不能因此报错。
- 复现：`TestR2HostReconcileProducesCells`。

```
host=false result=map[id:ord-1] cell=true
host=true  result=map[id:ord-1] cell=false
```

- 修复方向：只在采用了工具核对的真实结果时调用 `produceCells`。

### tools-r2-04 覆盖 DurablePolicy 后 Resumable 工具不能再等待

- 严重度：P2。证据：已复现。
- 位置：`tools/dispatcher_durable.go:33-43`、`tools/dispatcher.go:122-132`。
- 触发条件：`NewRunnableTool` 设置 `Resumable: true`，宿主在 `MetadataOverrides` 中为它设置 `DurablePolicy`（例如只调整 `MaxAttempts`），子流程返回 `*durable.WaitError`。
- 实际：覆盖分支从 Dispatcher 默认策略起算，只有 `metadata.Interruptible` 才补 `Resumable`；RunnableTool 用 `DurableOperationPolicy` 声明，因此被丢掉。等待被记为 `failed/not_resumable`。`DurablePolicyOverride` 没有 Resumable 字段，宿主无法保留，也没有构造期报错。
- 预期：`DurablePolicyOverride` 的说明只涉及重试与核对策略，不应改变工具能否等待；Interruptible 工具已按此处理。
- 复现：`TestR2OverrideDropsResumable`。

```
override=<nil>      status=waiting
override={3 ...}    status=failed kind=not_resumable
```

- 修复方向：覆盖时保留 `entry.policy.Resumable`。

### tools-r2-05 已完成的调用仍受当前校验结果影响，无法回放

- 严重度：P2。证据：已复现。
- 位置：`tools/dispatcher.go:575-599`（回放前执行 `Validate`）、`tools/dispatcher_durable.go:49`（有参数错误结果时跳过 `DurableCallPolicy`）、`core/durable/operation.go:390-392`。
- 触发条件：工具实现 `ValidatableTool`，校验读取外部状态，而自身副作用改变了该状态（删除文件后校验“文件存在”）；调用完成后恢复。
- 实际：不恢复参数错误的路径直接返回校验错误。恢复参数错误的路径本可回放，但工具若按参数声明 `MaxAttempts`，此时改用默认值，被判为策略变化而拒绝。
- 预期：已完成的调用回放原结果。同一阶段的 `bindInputs` 已专门为此放行过期单元（`tools/binding.go:163` 注释：“保证完成的调用可以回放”）。
- 复现：`TestR2ReplayAfterValidateChanges`。

```
不恢复参数错误: 文件不存在
恢复参数错误:   replay refused: operation intent or attempt policy changed
```

- 修复方向：已完成的调用跳过自定义校验；`DurableCallPolicy` 不因参数错误结果而跳过。

### tools-r2-06 PostHook 替换结果会清除工具自报的不可信标签

- 严重度：P2。证据：已复现。
- 位置：`tools/dispatcher.go:512-515`（在整个 Pipeline 之后才标记）、`tools/pipeline.go:371-373`。
- 触发条件：工具没有静态声明 `UntrustedOutput`，而在本次结果上标 `trust=untrusted`；PostHook 用新建的 `ToolOutput` 替换结果且未复制 `Labels`。
- 实际：返回结果没有标签，运行不记污点，后续基于污点的审批不会触发。
- 预期：`interfaces/tool.go:239-242` 约定带该标签的结果“like a tool with UntrustedOutput”使运行带污点，且标签不能把结果标为可信。静态声明的工具经同一钩子仍会重新标记，动态声明的不会，两者不一致。
- 限制：仓库内置的 `tools/spill` 复制整个结果，不受影响；只影响自定义钩子。
- 复现：`TestR2PostReplaceDropsTrust`，期望 `untrusted`，实际为空。
- 修复方向：在 Post 之前记下不可信标签，替换后补回。

### tools-r2-07 根预算带截止时间时，OnResult 内子 Dispatcher 的回调丢失，重入检查失效

- 严重度：P2。证据：已复现。
- 位置：`tools/dispatcher.go:445-448`、`tools/dispatcher_execute.go:198-219`。
- 触发条件：根预算设置 `DeadlineUnixMilli`，调用在 `DeferResults` 的 ctx 上发起，`OnResult` 用收到的 ctx 调用另一个 Dispatcher。
- 实际：`resultCtx` 换回最外层 `caller`，其中仍有推迟队列。内层调用被加入已取出的队列，`deliver` 返回成功，但内层 `OnResult` 不触发。`caller` 也没有重入标记，同一 Dispatcher 的重入由报错变为放行。
- 预期：是否设置截止时间不应改变回调语义。`tools/dispatcher.go` 注释：“推迟只作用于本层调用，工具内部再经 Dispatcher 的调用照常即时回调”。
- 复现：`TestR2DeferredNestedOnResult`。

```
deadline=false callbacks=[outer audit]
deadline=true  callbacks=[outer]
同一 Dispatcher 重入：无截止时间时报 dispatcher reentry requires an independent child dispatcher；有截止时间时 err=<nil>
```

- 修复方向：保留当前 ctx 的值，只去掉预算绑定带来的取消，而不是整体换回 `caller`。

### tools-r2-08 由结构体生成的 schema 与该结构体的 JSON 形状不符

- 严重度：P2。证据：已复现。
- 位置：`tools/function_tool.go:146-210`、`tools/function_tool.go:247-321`。
- 触发条件：`WithArgsSchemaFromStruct` 的结构体含内嵌结构体、`[]byte` 或 `any` 字段。
- 实际：内嵌结构体生成必填的嵌套对象（JSON 编解码时字段是平铺的），`[]byte` 生成整数数组（JSON 是 base64 字符串），`any` 生成 `string`。正确的参数被 Dispatcher 拒绝；模型若按内嵌结构体的 schema 传参，解码回该结构体会得到零值且不报错。
- 预期：该方法说明是“由结构体生成参数 schema”，生成结果应接受该结构体自身的 JSON。
- 复现：`TestR2StructSchemaCases`、`TestR2StructSchema`。

```
内嵌结构体: required: missing properties: ["r2Page"]
字节切片:   /properties/data: has type "string", want "array"
any字段:    /properties/value: has type "object", want "string"
```

- 修复方向：平铺无 json 名的内嵌结构体，`[]byte` 映射为 string，接口类型不写 `type`。

### tools-r2-09 FunctionToolBuilder 未设 schema 时构建成功但无法注册使用

- 严重度：P3。证据：已复现。
- 位置：`tools/function_tool.go:118-120`、`tools/dispatcher.go:272`。
- 触发条件：`Build` 前没有调用 `WithArgsSchema`。
- 实际：默认 schema 为 `{}`，`Build` 成功，`NewDispatcher` 报 `tool "now" schema must have type object`。
- 预期：默认值可用。
- 复现：`TestR2BuilderDefaultSchema`。
- 修复方向：默认改为 `{"type":"object","properties":{}}`。

### tools-r2-10 InputValidator 误拒符合 schema 的输入

- 严重度：P3。证据：已复现。
- 位置：`tools/validator.go:314`、`tools/validator.go:317-323`、`tools/validator.go:447-451`、`tools/validator.go:166`。
- 触发条件：直接使用导出的 `NewInputValidator` 或 `ValidateAndInvoke`。
- 实际：大写 UUID、`"type":["string","null"]`、float64 的 `1e20` 整数、`[]map[string]any` 数组都被拒绝。同样输入经 Dispatcher 均通过。
- 限制：Dispatcher 不使用它，仓库内除测试外没有调用方。
- 复现：`TestR2InputValidator`，四个子用例均失败，日志均为 `dispatcher=<nil>` 而 validator 报错。
- 修复方向：改用 `toolargs.Compile` 校验，或逐项修正。

## 存疑

1. （P3）`tools/pipeline_grants.go:444`：持久授权记录损坏时，`RevokeGrants` 把撤销代际固定写成 1，不是递增。若进行中的审批读到的代际恰好是 1，之后记录损坏、由另一进程撤销，审批落盘时代际仍相等，撤销后的授权可能复活。缺少的证据：没有构造跨进程加记录损坏的时序。最短验证：两个 Pipeline 共用 GrantStore，先使代际为 1，审批函数内写坏记录并由另一实例撤销，再检查授权是否落盘。

## 已排除

- 参数 map 编码顺序导致意图变化：`codec/json` 对 map 键排序。
- 生成 schema 字段名大小写与解码不符：解码按 v1 兼容，大小写不敏感。
- `Reconcile` 返回未找到后中断记录被重跑：与 `buildDurablePolicy` 注释“对账确认未生效后允许重跑”一致。
- 绑定单元注入共享引用：`GetCell` 返回深拷贝。
- 绑定单元值改变导致回放意图不符：`intentArgs` 去掉绑定字段。
- 工具失败时不记污点（`tools/dispatcher.go:527-530`）：错误中止调用，内容不作为结果交给模型；内层 Dispatcher 的成功结果已直接记入共享的 UnifiedState。
- 执行期间替代工具沿用原调用的截止时间：代码有意让整次调用共用一个时限，未见相反约定。
- PostHook 报错使已执行的调用记为失败：`PostHook` 说明写明错误会中止运行，除非 FailOpen。
- `acquireSlot` 排队计数与释放、写回键锁顺序、`DeferResults` 的登记与放弃竞争、Registry 加锁：逐路径检查未见问题。

## 移交

无。

## 与第一轮对比

核实方式：第一轮附录的复现代码原样重跑（`overlay_r1.json`），并对照当前源码。本轮补充测试在 `r2_phase2_test.go` 与 `r2_repro3_test.go`。

| 第一轮编号 | 第二轮编号 | 归类 | 核实依据 |
|---|---|---|---|
| tools-01（P1） | tools-r2-01（P1） | 两轮一致 | 重跑 `TestBHLateSuccess`：空管线时只读工具执行 2 次，写工具报 needs host attention；无管线正常 |
| tools-02（P1） | tools-r2-02（P1） | 两轮一致 | 重跑 `TestBHSubstituteReplay`：`replay refused`。`tools/README_CN.md:126` 也写明策略取自替代工具 |
| tools-03（P1） | tools-r2-06（P2） | 两轮一致，取 P1 | 第一轮缺“写工具绕过审批”的证据，本轮 `TestR2TaintApprovalSkipped` 补上：不替换结果时审批 1 次、写工具执行 0 次；替换后审批 0 次、写工具执行 1 次。需自标工具加自定义替换钩子，不到 P0 |
| tools-04（P2） | tools-r2-03（P2） | 两轮一致 | 重跑 `TestBHHostReconcileCells`：宿主对账时单元缺失 |
| tools-05（P2） | 无 | 第一轮独有·成立（P2） | 重跑 `TestBHImmutableRace`、`TestBH2ImmutableResume`：执行 2 次，按序恢复每次报“不能被覆盖”。`immutableConflict` 只在准入时检查（`tools/dispatcher_admission.go:109`），违反 `tools/binding.go:52` 起“执行前拒绝”的约定 |
| tools-06（P2） | 无（盲审曾排除） | 第一轮独有·成立（P2） | 重跑 `TestBH2SubTimeout`：直接调用 b 有截止时间，由 a 替代为 b 时没有。盲审排除时称“未见相反约定”，有误：`tools/dispatcher.go:52-54` 写明正的 `ToolMetadata.Timeout` 取代默认值；`tools/dispatcher_admission.go:132` 的注释只涉及校验与授权。“原工具更短会截断替代工具”仍只是推断 |
| tools-07（P2） | tools-r2-08 内嵌结构体部分（P2） | 两轮一致 | 重跑 `TestBHTypedSchema`；本轮 `TestR2EmbeddedDecodesToZero` 同样得到零值 |
| tools-08（P3） | tools-r2-07（P2） | 两轮一致，取 P2 | 同一根因。第一轮证明重入检查失效、执行键丢失；本轮另证明推迟回调时，子 Dispatcher 的 `OnResult` 静默丢失且 `deliver` 返回成功，这是结果错误，故取 P2 |
| tools-09（P3） | tools-r2-10（P3） | 两轮一致 | 联合类型、大写 UUID 两轮相同；第一轮另有未声明的 required、ftp URI、`uint`，本轮另有 `1e20`、`[]map[string]any`，均已跑出 |
| tools-10（P3） | tools-r2-08 `any` 部分（P2） | 两轮一致，取 P3 | 传整数或对象都被拒。报错明确、不静默，故该部分取 P3 |
| tools-11（P3） | 无 | 第一轮独有·成立（P3） | `tools/dispatcher.go:31-32` 称未声明策略的工具恢复时重跑；`tools/dispatcher_durable.go:24-31` 只对宿主确认只读的工具重跑，`tools/README_CN.md:126` 与代码一致，godoc 过时 |
| tools-12（P2） | 无 | 第一轮独有·成立（P2） | 重跑 `TestIfaceHuntSelfReportedMedium`：不声明或自报 low 被拒，自报 medium 执行 1 次。契约自相矛盾：`interfaces/tool.go:64-66`、`tools/dispatcher.go:135-137` 称低于高危的自报值不采信，`CHANGELOG.md:255` 与 `tools/metadata_trust_test.go:60` 则有意保留。需先拍板；若保留现行为，则降为 P3 文档错误 |
| 无 | tools-r2-04（P2） | 第二轮新增 | 查重：`CHANGELOG.md:136`（G-07）只说覆盖重试与核对策略，未提会失去等待能力；汇总报告、合并审核报告 §10 与项目纪要均无记录 |
| 无 | tools-r2-05（P2） | 第二轮新增 | 查重同上，无记录 |
| 无 | tools-r2-09（P3） | 第二轮新增 | 查重同上，无记录 |

### 对盲审条目的修正

- `tools-r2-08` 的 `[]byte` 部分不成立：第一轮已排除，重跑确认按生成的整数数组 schema 传参能正确解码（`[104,105]` 得到 `hi`）。只是不接受 base64 写法，不会得到错误结果。该条剩内嵌结构体（P2）与 `any`（P3）两部分。
- “已排除”中“替代工具沿用原调用的截止时间”撤回，见 tools-06。

### 第一轮存疑项

- 存疑-1（损坏的授权记录被撤销时代际重置，即本轮存疑 1）：**成立，P3，已复现**。`TestR2CorruptRevokeABA` 用两个 Pipeline 共用一个 GrantStore，代际先为 1，审批期间写坏记录并由另一实例撤销。撤销后授权仍落盘，另一实例再次调用时询问 0 次、直接放行；记录完好时撤销有效。原 G-16 修复（`c2159785`）没有覆盖此路径。需记录损坏与并发审批同时出现，故为 P3。

## 主会话复核

重跑两轮复现测试，结果与报告一致，计数核对无误。`tools-03` 维持 P1：它会使写工具跳过污点审批，但需要宿主自定义的 PostHook 替换结果并丢掉标签，默认装配不受影响。
