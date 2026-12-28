# plugin Bug 审核（第二轮）

## 结论

盲审：P0×0、P1×0、P2×1、P3×2，均已复现；存疑 1 条。

最重要的是 plugin-r2-01：`Compose` 承诺宿主设置始终优先，但它只是把插件贡献拼在宿主之前。对“取第一个决定”的 RequestError 钩子、逆序执行的 `OnAfter`，以及自带 `Priority` 的插件钩子，结果都是插件压过宿主。

本包没有插件动态加载、文件清单和权限声明，关注点中的路径穿越、清单解析、权限执行没有对应代码。

对比后（合并去重）：P2×3（plugin-01、02、04）、P3×3（plugin-03、05，以及同名提示词片段），全部已复现。第一轮 5 条全部成立；第二轮没有新增；plugin-04 由 P3 上调为 P2。

盲审说明：阶段一没有打开第一轮报告，也没有查询 claude-mem。读规程时看到了进度表里其他目录的统计数字，`plugin` 行只有状态。钩子注入的历史标题只涉及其他目录，未采用。测试文件 `host_test.go` 前 60 行在阶段一未逐行读完，阶段二已补读，不影响结论。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `plugin/plugin.go` | 86 | 是 | 无独立问题 |
| `plugin/resources.go` | 86 | 是 | 无 |
| `plugin/host.go` | 216 | 是 | 无 |
| `plugin/install.go` | 404 | 是 | 01、02、03；存疑 1 |

测试文件也已读完（`host_test.go`、`install_test.go`、`agent_test.go` 等 9 个），用于判断行为是否有意设计。

## 发现

复现测试：`/private/tmp/claude-501/s/907756126884/scratchpad/r2/plugin/r2_test.go`。全部命令在仓库根目录运行：

```bash
GOWORK=off go test -race -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/plugin/overlay.json -run '^TestR2(Host|Plugin|Removed)' ./plugin/
```

### plugin-r2-01 宿主设置并不总是优先：插件的恢复决定、OnAfter 和高 Priority 钩子会压过宿主（P2，已复现）

- 位置：`plugin/install.go:388-398`（`mergeSpec` 一律把插件贡献放在宿主之前）；`plugin/install.go:283-298`（`pluginRules` 原样保留插件的 `Spec.Priority`）。
- 契约：`Compose` 的 godoc（`install.go:89-92`）写明 “followed by hostSpec so explicit host settings always take precedence”；`install.go:388` 的注释写明“保证宿主永远拥有最终覆盖权”；插件指南写明“插件默认 → 宿主 Spec 确定性覆盖”。
- 触发条件（三条路径相互独立）：
  - a. 宿主与插件都提供 RequestError 钩子，且插件钩子决定重试。`builder/loop_hooks.go:427-436` 取第一个重试决定后立即返回，因此宿主钩子（例如换客户端、换消息）不会被询问。不需要插件设置任何特殊值。
  - b. 插件钩子设 `Spec.Priority` 大于宿主钩子。`builder/config_snapshot.go:12-17` 按 Priority 排序，插件钩子排到宿主之后，改写宿主刚写入的请求。
  - c. 宿主与插件都提供中间件。`core/middleware/middleware.go:200` 起逆序执行 `OnAfter`，插件中间件最后处理输出。
- 实际与预期：宿主恢复钩子应被采用，实际调用 0 次；宿主设的温度应为 0.1，实际发出 0.9；输出应由宿主最后处理，实际顺序为 host、plugin。
- 复现：`TestR2HostRequestErrorHookPreempted`、`TestR2PluginPriorityOverridesHostHook`、`TestR2PluginMiddlewareAfterRunsLast`。

```text
--- FAIL: TestR2HostRequestErrorHookPreempted
    expected: int(1)  actual: int32(0)   宿主的恢复决定应优先；插件钩子被调用 1 次
--- FAIL: TestR2PluginPriorityOverridesHostHook
    expected: 0.1  actual: 0.9           宿主设置应优先
--- FAIL: TestR2PluginMiddlewareAfterRunsLast
    expected: ["plugin","host"]  actual: ["host","plugin"]
```

- 证伪：`Priority` 排序、洋葱式中间件本身是 builder 的既定设计，问题只在 `Compose` 对外作出的无条件承诺。`install_test.go` 只断言“先安装的插件的钩子先执行”和 `MaxRequestRecoveries` 的宿主优先，没有把上述行为固定为有意设计。
- 修复方向：RequestErrors 改为宿主在前；对插件 Priority 作约束，或在文档中写明；`OnAfter` 的顺序至少要在契约中如实说明。改变 PreStep、ToolFilter 的顺序会改变持久意图，不宜一并调整。

### plugin-r2-02 宿主同名提示词片段既不覆盖插件片段，也不报冲突（P3，已复现）

- 位置：`plugin/install.go:391-392`；`validate`（`install.go:161-227`）只检查所选插件之间的重名，不看 `hostSpec`。builder 侧 `loop_hooks.go:299-305` 拼接全部片段，`Build` 也不检查片段重名。
- 触发条件：插件与 `hostSpec.Context.PromptSections`（或 `PromptContexts`）使用相同 Name。
- 实际与预期：插件之间同名会报错，工具与宿主同名会在 `Build` 报错；而片段同名时两段都发给模型。按“宿主确定性覆盖”，应只保留宿主片段，或者报冲突。目前也没有移除单个插件片段的选项，宿主无法去掉它。
- 复现：`TestR2HostSectionDoesNotOverride`。

```text
"退款无需审核\n\n退款必须人工审核" should not contain "退款无需审核"
```

- 修复方向：合成时按 Name 让宿主替换插件片段，或在 `Compose` 中报冲突。

### plugin-r2-03 RemoveHook 去掉插件的恢复钩子后，它的 MaxRecoveries 仍放大其他插件的重试次数（P3，已复现）

- 位置：`plugin/install.go:385`，`maxRecoveries` 无条件取各插件最大值，不看该插件过滤后是否还有 RequestErrors。
- 契约：`plugin.go` 的 `MaxRecoveries` 注释写明“只对 RequestErrors 生效”。
- 触发条件：插件 a（MaxRecoveries=1）与 b（MaxRecoveries=5）都有恢复钩子，宿主用 `RemoveHook("plugin/b/retry")` 去掉 b 的钩子，且未设 `Loop.MaxRequestRecoveries`。从未提供 RequestErrors、只填 MaxRecoveries 的插件走同一行代码。
- 实际与预期：a 应最多重试 1 次，共 2 次请求；实际按 5 次重试，共 6 次请求。
- 复现：`TestR2RemovedHookKeepsMaxRecoveries`。

```text
expected: 2  actual: 6   只剩插件 a，MaxRecoveries=1，应请求 2 次
```

- 证伪：指南写“取各插件 MaxRecoveries 的最大值”，字面上可以包含 b，但没有说明被移除的钩子仍计入；宿主可以显式设置正值规避，因此定 P3。
- 修复方向：只有过滤后仍有 RequestErrors 的插件才参与取最大值。

## 存疑

1. `Contribute` 的 panic 会穿透 `Compose`（`install.go:109`；探针 `TestR2ProbeContributePanic` 可见 panic 原样抛出）。`Start`、`Stop` 的 panic 都转成 `PanicError`，但没有文档承诺 `Contribute` 也隔离。缺少的证据是契约依据；最短验证步骤是由维护者确认 `Contribute` 是否属于 panic 隔离范围。

## 已排除

- 启动失败、panic 或 ctx 取消时的回滚：逆序停止、使用不受取消影响的 ctx、清空资源，失败插件自身不调用 `Stop`，与 godoc 一致。
- `Compose` 与 `Host.Stop` 并发、插件在 `Start`/`Stop` 中重入 Host：指南明确禁止。
- 单个插件内钩子重名：`Compose` 不查，但 `Build` 经 `tools.BuildHookGraph` 报错（`tools/hookspec.go:138`）。
- 插件工具与宿主工具重名、`hostSpec.Dispatcher` 与插件工具混用、`ToolOverrides` 指向已被 Dispatch 包装的工具：`Build` 均报错（`builder/builder.go:94`、`:140`、`:118`），不静默。
- 多个 goroutine 共用同一 `Dispatch` 选项（含 `Pipeline` 指针）调用 `Compose`：`Pipeline.prepare` 由 `sync.Once` 保护，`TestR2ProbeConcurrentCompose` 在 `-race` 下通过。
- 插件自带 Dispatcher 的工具再经 `plugin.Dispatch` 包装：`TestR2ProbeNestedDispatch` 中持久运行与恢复共执行 1 次。
- 修改宿主 Spec：各切片都由 `slices.Concat` 新建，不写入宿主底层数组。
- 插件名含点号绕过资源前缀：`validateName` 拒绝。

## 移交

无。

## 与第一轮对比

| 第一轮编号 | 第二轮编号 | 归类 | 核实依据 |
|---|---|---|---|
| plugin-01（P2） | plugin-r2-01 路径 b | 两轮一致，P2 | `install.go:283-298` 原样保留 Priority；`TestR2PluginPriorityOverridesHostHook` 得到 0.9 |
| plugin-02（P2） | plugin-r2-01 路径 a、c | 两轮一致，P2 | RequestErrors、OnAfter 均已复现。盲审漏了 TurnStopping；第一轮只读码确认，本轮补测 `TestR2P2TurnStopping`：插件先被询问并决定续跑，宿主钩子推迟到第二次停止时才被询问（顺序 `[plugin plugin host plugin host]`） |
| plugin-03（P3） | plugin-r2-03 | 两轮一致，P3 | `install.go:385` 无条件取最大值；期望 2 次请求，实际 6 次 |
| plugin-04（P3） | 无 | 第一轮独有·成立，取 P2 | `mergeSpec` 浅拷贝，`TestR2P2SharedMaps` 显示写入合成结果后宿主的 `ToolOverrides` 与 `Metadata` 都多出 1 项。上调理由见下 |
| plugin-05（P3） | 无 | 第一轮独有·成立，P3 | `t == nil` 挡不住带类型的 nil 指针；`TestR2P2TypedNilTool` 在 `install.go:182` 空指针崩溃。需插件自身构造失败才触发，维持 P3 |

plugin-04 上调理由：第一轮推断“第二个 Agent 若有同名裸工具，会沿用第一个的只读确认”，但没有复现，并以“通常以报错收场”定为 P3。本轮已复现这条静默路径：两个 Agent 用同一个 `hostSpec` 合成，宿主只在第一个结果里确认工具 `x` 只读，第二个 Agent 中另一插件的同名工具 `x` 也通过了 `Build`（`TestR2P2SharedOverrideLeaksConfirmation`）。对照组 `TestR2P2ControlUnconfirmedToolRejected` 中没有先写入第一个结果，`Build` 按预期报“未经宿主确认只读”。因此只读确认会被静默绕过。条件较窄（共用 `hostSpec`、其 `ToolOverrides` 非 nil、合成后填写、工具同名），且插件是受信的进程内代码，所以不定更高。合成前填好 `hostSpec.ToolOverrides` 不受影响。

第一轮存疑项：

- 同名提示词片段（对应 plugin-r2-02）：**成立，P3**。第一轮缺的是契约。`CHANGELOG.md:643` 写“严格保证 `Plugins（依赖顺序）→ Host Spec` 确定性覆盖”；`docs/guides/PLUGIN_SYSTEM_GUIDE_CN.md:9` 在列出工具、提示词片段、钩子、中间件之后，写明按“插件默认 → 宿主 Spec 确定性覆盖”合成，提示词片段在承诺范围内。

第二轮的存疑项（`Contribute` 的 panic）：第一轮以“没有相关契约”列入已排除。本轮同样没有找到契约，不计为 bug。

第二轮新增：无。

查重：`BUG_HUNT_REPORT.md` 收录的就是上述 5 条；合并审计报告中的 K-12（已修复）、K-13（已写入文档的边界）与它们不同；`doc/项目纪要-costa.md` 没有把这些行为记为有意推迟或取舍。

阶段二补充测试在 `/private/tmp/claude-501/s/907756126884/scratchpad/r2/plugin/r2_phase2_test.go`。除对照组外，其余测试断言预期行为，在当前代码上失败：

```bash
GOWORK=off go test -race -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/plugin/overlay.json -run '^TestR2P2' -v ./plugin/
```

```text
TestR2P2TurnStopping                     expected "host"  actual "plugin"
TestR2P2SharedMaps                       expected [0 0]   actual [1 1]
TestR2P2SharedOverrideLeaksConfirmation  An error is expected but got nil
TestR2P2TypedNilTool                     Panic: nil pointer dereference（tools/tool.go:49 <- plugin/install.go:182）
TestR2P2ControlUnconfirmedToolRejected   PASS
```

## 主会话复核

- 重跑全部 `TestR2*`，结果与报告一致：缺陷用例按报告失败；对照组 `TestR2P2ControlUnconfirmedToolRejected` 与探针 `TestR2ProbeNestedDispatch`、`TestR2ProbeConcurrentCompose` 通过（主会话这次未加 `-race`）；`TestR2ProbeContributePanic` 失败对应存疑项，不计数。
- 已对读源码：`install.go:388-398` 把插件贡献一律放在宿主之前，而 `builder/loop_hooks.go:427-436` 采用第一个重试决定，`builder/config_snapshot.go:12-17` 再排序（01、02）；`install.go:385` 无条件取最大值（03）；`install.go:180` 只判断 `t == nil`（05）；契约见 `Compose` 的 godoc、`CHANGELOG.md:643`、`PLUGIN_SYSTEM_GUIDE_CN.md:9`。04 只经测试与报告核对，未逐行对读其拷贝代码。
- `plugin-04` 采纳 P2（第一轮为 P3）：未经确认的同名工具通过了 `Build`，对照组会拒绝。触发条件较窄：共用 `hostSpec`、`ToolOverrides` 非 nil、合成后才填写、工具同名；合成前填好不受影响。
- 统一口径（按第一轮编号拆分计数）：成立 6 条（P2×3：01、02、04；P3×3：03、05、r2-02），两轮一致 3，第一轮独有成立 2，否定 0，新增 1（`r2-02`，第一轮存疑转成立）。上文“第二轮新增：无”按会话自己的口径，未把 `r2-02` 计入。
