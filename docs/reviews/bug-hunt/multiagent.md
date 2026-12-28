# multiagent Bug 审核

## 结论

> 主会话复核（12-28-2026 22:29:00）：5 条均已重跑复现并对照源码，成立；定级不变。存疑 S1 未复核。

共 5 条：P0 0、P1 2、P2 1、P3 2，均已复现；存疑 1 条。未发现协程泄漏、移交循环、预算漏计或重复计、并行结果错位，也未发现成员等待人工后重复执行。

1. `multiagent-01`（P1）：持久恢复时成员内部的操作意图已变，`HandoffTools` 把“拒绝重放”当成普通成员失败交给模型。运行照常成功，模型重新委派后副作用执行两次。
2. `multiagent-02`（P1）：成员内的操作已生效但记录落盘失败，同样被当成普通失败吞掉，后果相同。
3. `multiagent-03`（P2）：`AgentStep` 外再叠 `IsolatedStep` 时，外层的 `RevokeGrants` 以父级主体运行，会清掉父级和兄弟成员的会话授权。

- 审核时 HEAD：`92e7f530`；`multiagent` 最后一次改动是 `ce87eb90`。
- 复现草稿：`/private/tmp/claude-501/s/187260844782/scratchpad/multiagent/`（`bughunt_multiagent_test.go`、`overlay.json`、输出 `out.txt`）。临时目录可能被清理，关键部分已摘录在下文。
- 复现命令：`go test -overlay=<草稿目录>/overlay.json -run '^TestBugHunt' -v -count=1 ./multiagent/`。复现测试只打印观察值，不断言错误行为，所以显示 PASS。

## 逐文件记录

目录下没有子目录，非测试文件 12 个，共 1083 行。

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `doc.go` | 7 | 是 | 无 |
| `errors.go` | 10 | 是 | 无 |
| `step.go` | 160 | 是 | 无 |
| `sequential.go` | 51 | 是 | 无 |
| `parallel.go` | 70 | 是 | 无 |
| `loop.go` | 83 | 是 | 无 |
| `router.go` | 72 | 是 | 无 |
| `route.go` | 60 | 是 | 无 |
| `isolated_step.go` | 81 | 是 | 03 |
| `isolation.go` | 98 | 是 | 03、05 |
| `handoff.go` | 143 | 是 | 无 |
| `handoff_tools.go` | 248 | 是 | 01、02、04，存疑 S1 |

测试按需读，未全部通读。

## 发现

### multiagent-01 成员内的意图变化被当作普通失败，恢复后重复执行副作用

- 严重度：P1
- 证据级别：已复现
- 位置：`multiagent/handoff_tools.go:139-147`（`propagatedSentinels` 缺 `durable.ErrOperationIntentChanged`）、`:208-212`（转成 `Failure` 并返回 nil 错误）
- 触发条件：持久运行中，`Resumable` 成员执行到一半时进程崩溃；恢复前宿主改了成员的提示词、工具定义等进入操作意图的内容；监督模型收到失败后重新委派。
- 实际：`core/durable/operation.go:391、395、405` 返回 `ErrOperationIntentChanged`，它不包装 `ErrOperationAttention`，因此 `propagates` 返回 false。监督方得到“成员失败”，该次委派记为 `completed`，运行以成功结束。
- 预期：错误上抛，由宿主处理。`HandoffTools` 的 godoc 写明基础设施错误以 Go error 上抛；`management/worker.go:971-975` 也依赖这个错误把任务标为 `intent_changed`，注释说明“重试同一任务不会成功”。
- 复现（`TestBugHuntIntentChanged`）：
  1. 成员第一轮调用 `refund`（非幂等，计数）。
  2. 从成员的 `model/turn/1` 写 pending 起，让全部 `Save` 失败，模拟进程崩溃。
  3. 重建存储后用同一运行 ID 恢复；对照组提示词不变，另一组改为 `p2`。

```text
恢复时提示词=p    err=<nil> 退款次数=1  监督模型收到 {"output":"退款完成"}
恢复时提示词=p2   err=<nil> 退款次数=2  done=true
  监督模型收到 {"failure":{"attempt":2,"branch":"refunder","code":"conflict","message":"replay refused"},"output":null}
```

  第二次退款由脚本模型重新委派触发；真实模型是否重派取决于模型。但错误被吞、运行报告成功，与模型无关。
- 修复方向：把 `durable.ErrOperationIntentChanged` 加入 `propagatedSentinels`，并在 `TestHandoffMemberFailurePropagation` 补用例。

### multiagent-02 成员内操作的落盘失败被当作普通失败，丢失“结果不明”信号

- 严重度：P1
- 证据级别：已复现
- 位置：`multiagent/handoff_tools.go:149-161、208-212`
- 触发条件：持久运行中，成员的工具已生效，但写终态记录时存储瞬时失败一次；监督模型收到失败后重新委派。
- 实际：`core/durable/operation.go:529` 返回 `errors.Join(callErr, saveErr)`，内层记录停在 pending。这个原始存储错误没有分类，`propagates` 不认识，于是转成 `Failure`。外层委派记为 `completed` 后，恢复时只回放外层，内层的 pending 记录再也不会被检查。
- 预期：错误上抛，恢复时由内层记录报告 `ambiguous`。同一个 Agent 不经 `HandoffTools`、直接作为图节点时正是如此，见现有测试 `TestDurablePendingTool/默认工具拒绝`（本次运行通过）：首次返回存储错误，恢复后拒绝重跑，工具只执行 1 次。
- 复现（`TestBugHuntSaveFailure`）：`e.fault.arm(false, operationFails("tool/turn/0/call/m1", "completed"))`，只让成员内 `refund` 的终态保存失败一次。

```text
注入命中=1 err=<nil> 退款次数=2
done=true answer="已处理"
```

- 修复方向：由 `core/durable` 给存储读写失败加可识别的分类（保存终态失败时效果已发生，宜归入结果不明），`propagates` 据此上抛。只在本包罗列哨兵无法覆盖宿主自己的 Store 错误。

### multiagent-03 叠加 IsolatedStep 时，外层 RevokeGrants 清掉父级授权

- 严重度：P2
- 证据级别：已复现
- 位置：`multiagent/isolated_step.go:33、46、50`，`multiagent/isolation.go:49-54、80-87`
- 触发条件：`IsolatedStep(AgentStep(...), IsolationPolicy{RevokeGrants: ...}, scopeOf)`，`ctx` 绑定了有效 Principal，且 `RevokeGrants` 用传入的 ctx 调用 `Pipeline.RevokeGrants`。指南支持这种叠加。
- 实际：为避免重复追加委托链，外层以 `appendChain=false` 隔离，它的 `childCtx` 仍是父级 Principal。`Pipeline.RevokeGrants` 按委托链前缀级联，父级链是所有成员链的前缀，因此父级和兄弟成员的会话授权一并被删。
- 预期：只吊销该节点的授权。`isolation.go:81` 的注释写明目的是“避免吊销时误伤父 Agent 授权”。
- 影响：之后父级要重新审批；没有人应答审批的宿主会直接失败。不会放宽权限。
- 复现（`TestBugHuntRevoke`）：父级先取得 `deploy` 的会话授权，运行节点后再调用一次。

```text
单层AgentStep     RevokeGrants 看到的委托链=[[analyst]]  父级被询问次数=1
叠加IsolatedStep  RevokeGrants 看到的委托链=[[]]         父级被询问次数=2
```

- 修复方向：外层清理时使用带节点名的委托链（执行时仍不重复追加），或合并两层策略，只隔离一次。

### multiagent-04 delegated_scope 的字段名写错时静默失去收窄

- 严重度：P3
- 证据级别：已复现（解码层；未跑完整委派）
- 位置：`multiagent/handoff_tools.go:40`（schema 只写 `"delegated_scope":{"type":"object"}`）、`:113-130`（`decodeHandoffPacket`）
- 触发条件：模型想收窄成员权限，但用了 `allowedTools`、`tools` 等名字。schema 没有告诉模型有哪些字段。
- 实际：未知字段被忽略，得到零值范围，等于不收窄，也不报错。
- 预期：返回 `ArgumentError` 让模型改正；顶层未知字段已由 `additionalProperties:false` 拒绝。
- 影响有限：成员权限仍不超过父级范围与 `RoleScope` 的交集。
- 复现（`TestBugHuntScopeTypo`）：

```text
map[allowed_tools:[read]] => {AllowedTools:[read] ...} err=<nil>
map[allowedTools:[read]]  => {AllowedTools:[] ...}     err=<nil>
map[tools:[read]]         => {AllowedTools:[] ...}     err=<nil>
```

- 修复方向：在 schema 中列出 `AuthorityScope` 的字段，并设 `additionalProperties:false`。

### multiagent-05 吊销授权超时后，环境清理拿到已过期的 ctx

- 严重度：P3
- 证据级别：已复现
- 位置：`multiagent/isolation.go:80-92`
- 触发条件：同时配置 `RevokeGrants` 与 `IsolateEnv`，且吊销耗尽 5 秒清理时限（例如授权存储的锁被占用）。
- 实际：两步共用一个超时 ctx，环境清理开始时 ctx 已过期。遵守 ctx 的清理函数会立即失败，隔离的工作区或容器残留。
- 预期：两项清理互不影响，各有时限。
- 复现（`TestBugHuntCleanupPanic`，`RevokeGrants` 阻塞到 ctx 结束）：

```text
环境清理 ctx.Err=context deadline exceeded
cleanup err=context deadline exceeded cleaned=true
```

- 修复方向：两步各自派生 `DefaultSessionCleanupTimeout`。

## 存疑

- S1：成员内抛出的 `durable.ErrWaitNotResumable`（等待没有放在 `Resumable` 操作里，属宿主配置错误）也不在 `propagatedSentinels` 中，按代码会变成成员失败交给模型。缺的证据是它能否穿过成员 Agent 的工具循环到达 `HandoffTools`。最短验证：成员挂一个非 `Resumable` 且调用 `durable.Await` 的工具，经 `HandoffTools` 持久运行，看顶层错误。

## 已排除

- 取消、超时与协程泄漏：`forwardStream` 出错后取消节点并读到流关闭；清理基于 `WithoutCancel`，调用方取消后仍执行，有测试覆盖。
- 成员等待人工：实测（`TestBugHuntMemberWait`）父级一同暂停；换实例恢复后退款 1 次，监督与成员模型请求共 5 次，根预算预留也是 5。成员 `MaxAttempts=1` 不影响续跑。
- 移交循环与深度：访问链取自上下文，重复成员即拒绝，深度不超过成员数；模型伪造 `visited`、`from_role`、`max_hops` 会被 schema 拒绝。
- 授权放宽：交集为空时 `Narrow` 拒绝全部；未知的 `MaxRiskLevel` 按拒绝处理。
- 污点：成员成功与失败两条路径都会带回父级，持久重放后保留，有测试覆盖。
- 并行归属与顺序：结果按分支顺序交给 `Merge`。对 `Handoff|Parallel|Isolated|Isolation` 相关现有测试跑 `-race`，通过。
- `HandoffPacketFromLoopExhausted` 在 `Reason` 非空时不带 `LastFailure`：现有测试明确断言。
- `IsolateEnv` 失败时不调用 `RevokeGrants`：此时成员尚未执行，没有可吊销的授权。
- `Loop`、`RouterSupervisor` 在最后一轮进入兜底时的步数行为、`IsolatedStep` 暂停时释放环境、没有 Principal 时委托链为空：文档已说明的取舍。

## 移交

- `core/durable`（配合 multiagent-02）：`operation.go:527-530` 终态保存失败时返回未分类的存储错误，调用方无法区分“业务失败”与“已生效但未记录”。建议由该目录决定分类方式。
