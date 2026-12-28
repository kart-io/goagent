# execution Bug 审核

- 范围：`execution/` 全部 4 个非测试文件（566 行）；依赖的 `internal/execscope`、`core/*`、`memory`、`builder` 只读，不定级
- 复现草稿：`/private/tmp/claude-501/s/187260844782/scratchpad/execution/`（`exec_test.go`、`mem_test.go`、注入表 `o.json`），可能被清理，关键代码摘录在下文
- 包内现有测试：`go test -count=1 -race ./execution/` 通过

## 结论

> 主会话复核（12-28-2026 22:30:44）：2 条均已重跑复现并对照源码，成立；定级不变。

P0×0、P1×0、P2×2、P3×0，存疑 0。

1. execution-01：`RewindSession` 通知记忆失败后按 godoc 单独重试 `mem.Rewound`，如果会话已写入新轮次，新轮次的有效记忆会被一起作废。
2. execution-02：宿主 ctx 上已有用量钩子绑定时，`Scope.Bind` 不报错，但 `Config.UsageHook` 收不到任何通知。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `execution/scope.go` | 355 | 是 | execution-02 |
| `execution/governed.go` | 93 | 是 | 无 |
| `execution/rewind.go` | 44 | 是 | execution-01 |
| `execution/errors.go` | 74 | 是 | 无 |

测试文件用于了解约定，不计入上表。

## 发现

### execution-01 回退通知失败后重试 `mem.Rewound`，会作废回退之后新轮次的记忆

- 严重度：P2（需要“通知失败”与“重试前已有新轮次”同时发生；后果是有效记忆丢失）
- 证据级别：已复现
- 位置：`execution/rewind.go:17-19`（重试承诺）；判定在 `memory/rewind.go:25-27`，由 `memory/memory.go` 的 `Rewound` 使用
- 触发条件：
  1. `RewindSession` 中 `session.Rewind` 成功，`mem.Rewound` 返回错误（复现中是 ctx 未绑定命名空间）；
  2. 会话继续，新轮次写入并完成记忆抽取；
  3. 宿主按 godoc 用同一个 `to` 重试 `mem.Rewound`。
- 预期：godoc 写明失败后可以安全重试（"so the host can retry mem.Rewound safely (Rewound is idempotent)"），没有要求重试前会话不得有新写入。重试应只作废被那次回退遮蔽的轮次。
- 实际：`Rewound(ctx, sessionID, to)` 不带回退事件的序号，凡来源 `max(From, To) > to` 的有效记录一律失效。回退之后追加的轮次序号同样大于 `to`，所以也被作废。
- 复现（注入 `memory` 包，使用现有 `rewindFixture`，节选）：

```go
seq, err := execution.RewindSession(context.Background(), f.sessions, f.m, "s", keep, f.last) // 会话已回退，通知失败
require.Error(t, err)
f.last = seq
from, to, _ = f.turn(false, "我要去北京")
f.enqueue("s/3", from, to, stateOf(t, f.m).Seq, false)
f.process()
require.NoError(t, f.m.Rewound(f.ctx, "s", keep)) // 按 godoc 重试
f.process()
require.Equal(t, []string{"用户住在上海", "用户要去北京"}, f.facts())
```

```
新轮次之前重试（对照）：最终 [用户住在上海 用户要去北京]   PASS
新轮次之后重试：
  首次 seq=8 err=execution: 会话已回退至序号 8，但通知长期记忆失败: 长期记忆需要命名空间：…
  新轮次后 [用户住在上海 用户在杭州出差 用户要去北京]
  最终 [用户住在上海]                                    FAIL
```

- 修复方向：给记忆侧一个上界，例如把回退事件序号 `seq` 一并传入，只作废 `(to, seq)` 之间的来源；这会改 `interfaces.RewindableMemory`。不改接口时，godoc 与 README 应写明“必须在会话写入新轮次之前重试成功”。
- 查重：K-10 只涉及漏调 `Rewound`；`memory.md` 的 memory-01 是一次回退跨越连续取代链，根因不同。

### execution-02 外层 ctx 已有用量钩子绑定时，`Config.UsageHook` 静默失效

- 严重度：P2（用量统计缺失且没有报错；需要宿主同时使用两种绑定方式）
- 证据级别：已复现
- 位置：`execution/scope.go:279-319`（`Bind` 的冲突检查与散装键覆盖都没有处理 UsageHook）
- 触发条件：传给 `Bind` 的 ctx 已调用过 `budget.WithUsageHook`（非 nil，或用 nil 清除），同时 Scope 设置了 `Config.UsageHook`。
- 预期：内层 Scope 的配置生效，或 `Bind` 报冲突。依据：`scope.go` 对 Observer/Tracer 写明“覆盖散装键以保持内层优先语义”；`core/budget/usage_hook.go` 的 godoc 为 "A child may replace it"；`docs/design/TOKEN_USAGE_HOOK.md:11` 写明子级非 nil 钩子替换继承项。
- 实际：`usageHookFrom` 先查散装键，命中即返回（包括 nil 绑定），不再读 Scope；`Bind` 没有像 Observer/Tracer 那样重新绑定。
- 复现（节选）：

```go
s, _ := execution.NewScope(execution.Config{RunID: "run", UsageHook: func(context.Context, budget.UsageEvent) { inner++ }})
ctx := budget.WithUsageHook(context.Background(), func(context.Context, budget.UsageEvent) { outer++ })
ctx, cancel, err := s.Bind(ctx) // err == nil
// 用 ctx 构建并执行一次 Agent
```

```
外层无钩子（对照）：outer=0 inner=1   PASS
外层有钩子：        outer=1 inner=0   FAIL
外层清除：          outer=0 inner=0   FAIL
```

- 修复方向：`Bind` 中当 `s.config.UsageHook != nil` 时调用 `budget.WithUsageHook(ctx, s.config.UsageHook)`，与 Observer/Tracer 一致；补上面三种情形的测试。

## 存疑

无。

## 已排除

- 重复或嵌套绑定导致串用：已绑定 Scope 或日志时 `Bind` 报错，执行键、会话 ID、RunID、预算控制器不一致时也报错，现有测试覆盖。
- 取消泄漏：返回的 cancel 同时取消预算与超时 context；`Bind` 末尾发现 ctx 已结束时也会先取消；`budget.Bind` 不做预留。
- 并发使用同一 Scope：Scope 创建后不再修改，`Bind` 只写派生 ctx（依据是读码，没有另写并发测试）。
- 外层用 nil 预算控制器遮蔽 Scope 预算：`budget.FromContext` 会回落到 Scope。
- 未绑定的 ctx 能在治理检查前触发模型请求：实测未绑定时在工具暴露裁决处就失败，PreStep 执行 0 次、主模型请求 0 次；绑定后均为 1 次。压缩属于 PreStep，召回也在裁决之后（`builder/tool_events.go` 主循环）。
- `Authorization` 为带类型 nil 时绕过授权：`NewGovernedSpec` 装配会成功，但实测调用时授权回调 panic 被恢复为错误，工具执行 0 次，失败关闭；只是错误发现较晚，不作为 bug 上报。
- 错误包装丢失 Kind 或 Is/As：合并校验错误保留 Kind，`RewindSession` 用 `%w` 包装；`Report` 的位置信息由现有测试覆盖。
- 链上已有日志观测器时 Scope 的 Logger 不再追加：`observe.AddLogObserver` 的 godoc 声明链上至多一个。
- 每次 `Bind` 重新起算 `Timeout`：与 godoc 一致。
- 回退后持久操作快照仍在：`session.Rewind` 与 `core/session/README_CN.md` 已声明快照不受影响。
- `SessionID` 首尾空白未校验：README 只对 `RunID` 提出该要求，不构成违约。

## 移交

- `memory` / `interfaces`：execution-01 的根因在 `Rewound(session, to)` 不含回退事件序号，无法区分被遮蔽的旧轮次与之后的新轮次。修复需要与 `RewindableMemory` 接口一起定，不另计数。
