# constants Bug 审核

## 结论

> 主会话复核（12-28-2026 22:43:13）：3 条均成立，定级不变。02 已重跑复现，01、03 已对照源码与文档确认。“常量的值没有错误”只针对仓库内的对应关系；`constants/llm.go:81` 的默认 Imagen 模型已被 Google 关停，见 [media.md](media.md) 的 media-06，不在此重复计数。移交的迁移指南两处与 01 同源，列入文档过期清单，不另计。

- P0×0、P1×0、P2×0、P3×3；一条已复现、两条已确认；存疑 0；移交 1。
- 三条都是文档写错，常量的值本身没有发现错误：没有单位错误、标识冲突、不满足大小关系的上限或使功能失效的默认值。
- 最值得先处理的一条：`constants-01`，`DefaultModelResendAttempts` 的 godoc 说中断的模型回合默认共发 3 次，实际默认只发 1 次。照文档不配置的宿主，进程崩溃后得不到自动重发，续跑以 `ErrOperationAttention` 失败。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `constants/a2a.go` | 10 | 是 | constants-03 |
| `constants/budget.go` | 14 | 是 | 无 |
| `constants/cache.go` | 11 | 是 | 无 |
| `constants/common.go` | 9 | 是 | 无 |
| `constants/defaults.go` | 25 | 是 | 无 |
| `constants/doc.go` | 11 | 是 | 无 |
| `constants/durable.go` | 23 | 是 | 无 |
| `constants/execution.go` | 18 | 是 | constants-01 |
| `constants/fields.go` | 25 | 是 | 无 |
| `constants/http.go` | 40 | 是 | constants-03 |
| `constants/llm.go` | 111 | 是 | 无 |
| `constants/management.go` | 20 | 是 | 无 |
| `constants/memory.go` | 91 | 是 | constants-02 |
| `constants/revisions.go` | 12 | 是 | 无 |
| `constants/session.go` | 35 | 是 | 无 |
| `constants/skills.go` | 12 | 是 | 无 |
| `constants/taskspace.go` | 5 | 是 | 无 |
| `constants/tools.go` | 70 | 是 | 无 |
| `constants/workflow.go` | 15 | 是 | 无 |
| `constants/README.md` | 49 | 是 | constants-03 |
| `constants/README_CN.md` | 49 | 是 | constants-03 |

21/21 读完，共 655 行。`git diff 093f5ff1 -- constants` 为空，行号与基线一致。本目录没有测试。

核对方法：用 `git grep` 列出每个常量的引用，对有限额、超时、默认值语义的常量读到使用处；字段名、HTTP 方法这类纯字符串只核对了引用与取值。

## 发现

### constants-01 `DefaultModelResendAttempts` 的注释说默认共发 3 次，实际默认只发 1 次

- 严重度：P3（代码行为是有意的，错在 godoc）
- 证据级别：已确认（现有测试通过，行为有实际输出）
- 位置：`constants/execution.go:5-10`
- 触发条件：宿主按 godoc 认为中断的模型回合默认会重发，没有设置 `LoopConfig.InterruptedModelResends`；进程在请求发出后、结果落盘前崩溃，再用同一执行身份续跑。
- 预期（godoc）："DefaultModelResendAttempts is the default total send count for interrupted model turns (2 resends via LoopConfig.InterruptedModelResends)"，即不配置时共发 3 次。
- 实际：默认 0 次重发，只发 1 次，续跑返回 `durable.ErrOperationAttention`。代码路径：
  1. `builder/config_options.go:107-111` 定义 `InterruptedModelResends`，`:254` 只拒绝负数，不补默认值。
  2. `builder/loop_hooks.go:617` 把原值传给 `withInterruptedModelResend`。
  3. `builder/model_call.go:299-301` 只在该值大于 0 时设 `MaxAttempts: resends + 1`，否则用零值策略（只尝试一次），不读常量。
- 常量没有被生产代码使用：除 `builder/model_resend_test.go:169`、`:176` 外，只有 `scripts/apicheck/constants_ownership.go:15` 以字符串提到它。它是旧默认值，但没有按 `constants/doc.go` 的约定（"Values documented as former defaults are no longer applied"）标明。
- 其他文档与代码一致：`docs/guides/LLM_PROVIDERS_CN.md:131` 写明默认 0，`docs/guides/MULTI_AGENT_PATTERNS.md:115` 的表格写明默认拒绝。只有这处 godoc 不符。
- 证据：

```text
$ go test -count=1 -v -run '^(TestInterruptedModelResendsZeroMeansOneSend|TestModelResendStopsAtAttemptLimit)$' ./builder
--- PASS: TestInterruptedModelResendsZeroMeansOneSend (0.05s)
--- PASS: TestModelResendStopsAtAttemptLimit (0.12s)
```

  前者（`builder/caller_limits_test.go:133`）验证 0 = 只发 1 次；后者显式设为 2 才得到 3 次。

- 修复方向：改注释，写明这是旧默认值，框架现在默认不重发，需要旧行为时设 `InterruptedModelResends: DefaultModelResendAttempts - 1`。不应改成让默认值生效，那会改变计费与副作用。

### constants-02 `DefaultMemoryCommunityHubDegree` 的注释比实现少 1

- 严重度：P3
- 证据级别：已复现
- 位置：`constants/memory.go:54-55`；使用处 `memory/community.go:45`
- 触发条件：启用 `Communities`，某实体恰好有 12 条有效关系。
- 预期（godoc）："the relation count from which an entity is a hub excluded from communities"，即达到 12 就是枢纽，不参与社区划分。
- 实际：判断是 `degree[id] > 12`，达到 13 才排除。
- 哪边为准：`docs/design/MEMORY_DESIGN.md:141` 写"有效关系数超过 12 的枢纽实体不参与划分"，`memory/community.go` 的函数注释也写"超过"，所以是常量注释错，实现正确。
- 影响：该常量不可配置，只会误导按 godoc 推算边界的读者。
- 复现（注入 `memory` 包，核心部分）：

```go
inCommunity := func(n int) bool {
	var edges []Edge
	for i := range n {
		edges = append(edges, Edge{ID: fmt.Sprint(i), Subject: "用户", Object: fmt.Sprintf("实体%02d", i), Fact: "关联", Derivations: []Derivation{{}}})
	}
	return slices.ContainsFunc(detectCommunities([]string{"u"}, edges, nil), func(c Community) bool { return slices.Contains(c.Members, "用户") })
}
n := constants.DefaultMemoryCommunityHubDegree
require.False(t, inCommunity(n))
```

```text
关系数 12：在社区内=true；13：在社区内=false
Error: Should be false
--- FAIL: TestBHHubDegreeBoundary (0.00s)
```

- 修复方向：注释改为"超过该值"（above which）。

### constants-03 A2A 与 HTTP 常量的 godoc 挂错对象，README 的文件清单与实际不符

- 严重度：P3
- 证据级别：已确认
- 触发条件：用 `go doc` 或 README 查这些常量与文件。
- godoc 挂错（均由 `be980abd` 引入）：

| 位置 | 常量 | `go doc` 显示的说明 |
|---|---|---|
| `constants/http.go:30-34` | `HTTPSScheme`、`HTTPScheme` | "A2AActionByGet is the action name for querying a task." |
| `constants/http.go:36-40` | `HTTPSSchemePort`、`HTTPSchemePort` | "getProtByScheme returns the default port for a given scheme…"，该函数在 `a2a/remote/client.go:200`，未导出 |
| `constants/a2a.go:3-6` | `A2AActionByGet` 等三个 | 整段包说明 "Package constants holds the protocol values…" |

- README 与实际不符：
  - `constants/README_CN.md:34` 说错误定义"按 `codes.go`、`sentinels.go`、`llm.go` 管理"。`errors/` 现在只有 `classify.go`、`error.go`、`kind.go`、`panic.go`、`redact.go`，三个文件都已删除（`CHANGELOG.md:639`）；同段所说的错误码与集中的哨兵也不再存在，`errors/README_CN.md` 写明哨兵已下沉到各领域包。英文 `constants/README.md:34` 没有列文件名，但同样提到已不存在的错误码。
  - 两份 README 的文件表（`:7-25`）都缺 `a2a.go` 与 `taskspace.go`。
- 影响：常量的值与使用都正确，只误导读者。
- 修复方向：改正三段注释，更新两份 README 的错误定义段落，两份文件表各补两行。

## 存疑

无。

## 已排除

| 怀疑 | 证伪理由 |
|---|---|
| `MemoryTombstoneRetention`（24 小时）要求远大于 `RetireGrace`，但 `RetireGrace` 可由宿主设得更大且不校验 | 宽限期内每轮清理都会重做 `RemoveScope` 与索引清空（`memory/scope.go:82-126`），迟到写入由作用域核对拒绝，不依赖墓碑（`docs/design/MEMORY_GOVERNANCE.md:320`）。只读代码得出，没有写测试 |
| 修订归档的单文件上限 16 MiB 经 base64 后超过总量 64 MiB | 编码后约 21.3 MiB，加 4 MiB 定义仍在总量内；`revision/revision.go` 的 `validateFiles` 与 `revision/archive.go` 都按编码后长度计算 |
| `MaxRevisionJSONDepth` 在归档中多 2 层 | 归档外层对象与 `definition` 各占一层，`+2` 与定义自身的检查等价 |
| `DefaultAPIToolMaxRedirects` 与 `net/http` 的默认 10 次差一 | `tools/http/api_tool.go:121` 用 `len(via) >= limits.redirects` 判断，与 `net/http` 默认策略同式同值 |
| `DefaultRecallHistoryLimit` 可能超过宿主设的 `MaxLimit` | `builder/contextpolicy/recall.go` 用 `min` 收紧 |
| 截断类常量把字节当字符 | `SpillPreviewRunes`、`SpillMaxLineRunes`、`MaxRecallHistoryRunes`、`InterruptMaxReasonRunes` 的使用处都按 rune 截断；名称带 Bytes 的都按 `len` 比较 |
| 模型退避的 500 毫秒与 8 秒、provider 的 1 秒与 30 秒互相矛盾 | README 声明是两套独立策略，使用处分别对应 |
| `DefaultMaxAttempts` 被当作重试次数而多发一次 | `llm/internal/common/base.go:251` 取 `DefaultMaxAttempts - 1` |
| `BudgetUnlimited` 参与加减后溢出 | `Controller.Remaining` 与 `Pool.remaining` 只对它取 `min`，不做加减 |
| `DurableCompletionSaveTimeout` 使用时仍受调用方取消影响 | `core/durable/operation.go`、`runner.go` 与 `core/taskspace/store.go` 都先 `context.WithoutCancel` |
| `SessionEventSchema` 没有与首个 `turn/start` 一起写入 | `builder/session_log.go:270-277` 同批追加 |
| `DefaultMaxAgentCalls`、`DefaultMiddlewareCacheCapacity` 不再作为默认值生效 | 注释已说明只用于恢复旧任务或是旧默认值，与 constants-01 不同 |
| `HeaderUserAgent` 没有任何引用 | 只是未使用的导出常量，按规程不算 bug |

查重时跳过的已有记录：`JobAttempts` 在一次故障内用完（`memory-02`），以及 `media.md`、`revision.md`、`skills.md` 中涉及默认图片模型、`SkillMaxCount` 与 `SkillMaxDocumentBytes` 的条目。

## 移交

- `docs/guides`：`CONSTANTS_MIGRATION.md:102` 与 `CONSTANTS_MIGRATION_CN.md:102` 说 `DefaultModelResendAttempts` 会参与持久操作策略校验、默认数字没有变化。现在参与校验的是由 `InterruptedModelResends` 得出的次数，默认只尝试一次（见 constants-01），应一并改正。

## 复现文件

`/private/tmp/claude-501/s/187260844782/scratchpad/constants/hub_test.go`，用同目录 `o.json` 注入：

```bash
go test -count=1 -v -overlay=/private/tmp/claude-501/s/187260844782/scratchpad/constants/o.json -run '^(TestBHHubDegreeBoundary)$' ./memory
```
