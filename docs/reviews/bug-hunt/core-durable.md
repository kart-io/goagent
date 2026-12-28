# core/durable Bug 审核

审核时 `core/durable` 与基线 `093f5ff1` 无差异。范围含 `leasestore`、`leasestore/backendtest`、`storetest`、`migrate`。

## 结论

> 主会话复核（12-28-2026 22:25:16）：01–03 已重跑复现并对照源码，成立；补记 04。

共 4 条：P0×1、P1×1、P2×1、P3×1，均已复现；存疑 1 条。未发现重复副作用。

1. **core-durable-01（P1）**：步骤首次执行拿到内存里的原始 JSON 字节，恢复后拿到落盘重编码的字节。README 推荐的 `durable.Do(ctx, "charge", in.Data, …)` 因此在恢复时报“意图已变”，运行永久卡住。
2. **core-durable-02（P2）**：外层操作因内层待核对而停下后，重入期间再崩溃或被取消一次，外层就不再重入，宿主对内层的核对结论送不到。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `core/durable/context.go` | 30 | 是 | 无 |
| `core/durable/diagnostics.go` | 200 | 是 | 无 |
| `core/durable/errors.go` | 26 | 是 | 无 |
| `core/durable/file_store.go` | 590 | 是 | 01（重编码处）；存疑 S1 |
| `core/durable/inbox.go` | 146 | 是 | 无 |
| `core/durable/interrupt.go` | 132 | 是 | 无 |
| `core/durable/operation.go` | 617 | 是 | 01、02、04 |
| `core/durable/resume.go` | 37 | 是 | 无 |
| `core/durable/run.go` | 155 | 是 | 无 |
| `core/durable/runner.go` | 343 | 是 | 01 |
| `core/durable/leasestore/backend.go` | 160 | 是 | 无 |
| `core/durable/leasestore/session.go` | 246 | 是 | 无 |
| `core/durable/leasestore/store.go` | 702 | 是 | 01（重编码处）、03 |
| `core/durable/leasestore/backendtest/backendtest.go` | 130 | 是 | 无 |
| `core/durable/migrate/operations.go` | 134 | 是 | 无 |
| `core/durable/storetest/storetest.go` | 630 | 是 | 无 |

合计 16/16。

## 发现

### core-durable-01 恢复后 JSON 字节改变，以步骤数据为意图的操作被拒，运行无法续跑

- 严重度：P1
- 证据级别：已复现
- 位置：`core/durable/runner.go:217`、`:270`、`:278`；`core/durable/operation.go:379`、`:531`；重编码在 `core/durable/file_store.go:114`、`core/durable/leasestore/store.go:469`
- 触发条件：初始数据、步骤输出或 `Do` 的结果是合法 JSON，但含多余空白或未转义的 `<`、`>`、`&`（手写 JSON、`fmt` 拼接、透传外部响应都会出现）；后续操作以它为 `input`；该操作已有记录后，运行中断再恢复。

路径：

1. `Runner.Run` 把 `initial` 或步骤输出原样留在内存（`runner.go:217`、`:278`），首次执行时直接交给步骤（`:270`）。
2. 落盘时 `json.Marshal(snapshot)` 会压缩空白并转义 `<>&`。
3. 步骤用 `in.Data` 调用 `Do`，`operation.go:379` 对原始字节取摘要，写入 `InputHash`。
4. 恢复时 `in.Data` 来自 `Store.Load`，字节已变，摘要不同，返回 `ErrOperationIntentChanged`。以后每次恢复都一样。

`Do` 自身同理：首次返回 `run` 的原始字节（`:531`），回放返回重编码后的字节，把前一步 `Value` 作为后一步 `input` 时出同样的错。

- 预期：同一运行恢复后，步骤收到的数据与首次一致，已完成的操作回放。这是 `core/durable/README_CN.md:47` 的示例写法；`Store` 契约（`runner.go:65`）也写明逐字段原样保存。
- 实际：已完成的扣款不能回放，运行永久停在该步骤。它是失败即关闭，不会自行重复执行；但宿主若改用新运行 ID 绕过，会重复副作用。

复现（节选，`FileStore`，两步 Runner）：

```go
steps := []Step{
	{Name: "取数", Run: func(context.Context, StepInput) (json.RawMessage, error) { return json.RawMessage(`{"金额": 100}`), nil }},
	{Name: "扣款", Run: func(ctx context.Context, in StepInput) (json.RawMessage, error) {
		rec, err := Do(ctx, "charge", in.Data, OperationPolicy{MaxAttempts: 1}, func(context.Context) (json.RawMessage, error) {
			return json.RawMessage(`"回执"`), nil
		})
		if err != nil { return nil, err }
		if crash { crash = false; return nil, errors.New("扣款完成后步骤中断") }
		return rec.Value, nil
	}},
}
```

```text
第一次: 扣款完成后步骤中断
恢复 1: replay refused: operation intent or attempt policy changed; 步骤收到 ["{\"金额\": 100}" "{\"金额\":100}"]
恢复 2: replay refused: operation intent or attempt policy changed; 步骤收到 ["{\"金额\": 100}" "{\"金额\":100}" "{\"金额\":100}"]
--- FAIL: TestBugRunnerDataBytesChangeOnResume（初始数据/上一步输出 × 空白/“a<b”，4 个子用例全部失败）
重放: replay refused: operation intent or attempt policy changed; 首次 Value={"金额": 100} 重放 Value={"金额":100}
--- FAIL: TestBugDoValueBytesChangeOnReplay
```

影响边界：仓库内 `builder`、`mcp/remote`、`a2a/remote` 的 `Do` 调用先经 `json.Marshal`，结果已是规范形式，`FileStore` 下未见受影响；受影响的是直接使用 `Runner` 和 `Do` 的宿主。

- 修复方向：`Runner` 与 `Do` 在首次使用数据前就转成与落盘相同的形式（例如过一次 `json.Marshal(json.RawMessage)`），让首次与恢复看到相同字节。若改为对规范化后的 `input` 取摘要，需兼容已有 `InputHash`，且 `IntentHash` 须同步。另外 `storetest` 用 `JSONEq` 比较数据（`storetest.go:147`、`:208`），会放过改变键序的后端，与“原样保存”不一致，修复时应一并确认契约。

### core-durable-02 内层待核对的外层操作，重入时再中断一次就永远不再重入

- 严重度：P2
- 证据级别：已复现
- 位置：`core/durable/operation.go:465`（覆盖标记），判定在 `:423`、`:446`
- 触发条件：内层操作结果未知，外层记为 `pending/nested_attention`；宿主核对内层后恢复；外层重入期间进程崩溃，或内层回放前 ctx 被取消；外层尝试次数已用完（`MaxAttempts` 为 1 时必然如此），且没有外层 `Reconcile`。

`:465` 在重入前把记录写成 `pending/ambiguous`，`nested_attention` 标记随之丢失。崩溃后记录停在这里；取消则写成 `failed/canceled`。下次恢复时 `nested` 为假，`:446` 不放行，返回 `OperationError`。

- 预期：`operation.go:91-98` 的 godoc 写明，这类外层不论是否 `Resumable` 都“always re-entered, so that the host's conclusion reaches the inner record”。
- 实际：内层已核对为 `completed`，外层仍要求宿主处理。宿主只能再为外层单独给出结果。声明 `Resumable` 也一样，因为重入不计次数，而 `:446` 对 `pending` 要求 `Attempts < MaxAttempts`。

复现：外层 `MaxAttempts: 1`，内层首次返回 `ErrEffectUnknown`，随后用内层 `Reconcile` 补记完成，再让外层重入中断。“崩溃”用只允许写入一次的 Store 模拟，即 pending 已落盘、终态未落盘。

```text
=== 崩溃
首次: operation "inner" needs host attention (effect_unknown)
重入: 进程崩溃
记录: pending/ambiguous attempts=1/1
内层已核对完成，外层应能重入: operation "outer" needs host attention (ambiguous)
=== 取消
重入: context canceled
记录: failed/canceled attempts=1/1
内层已核对完成，外层应能重入: operation "outer" needs host attention (canceled)
--- FAIL: TestBugNestedReentryLost（崩溃、取消 × 是否 Resumable，4 个子用例全部失败）
```

边界：崩溃情形直接违反上述 godoc；取消情形下外层最近一次停止的原因是取消而非内层待处理，godoc 未单独说明，修复时需确定语义。

- 修复方向：从 `nested_attention` 重入时保留该标记（或另存“重入来源”），使重入期间的崩溃仍按嵌套处理；取消时同样回到 `pending/nested_attention`。

### core-durable-03 `OpTimeout` 校验过宽，一次续约超时就会丢失租约

- 严重度：P3
- 证据级别：已复现
- 位置：`core/durable/leasestore/store.go:141-144`，续约循环 `:584`
- 触发条件：显式配置 `RenewInterval < LeaseTTL/3`，且 `OpTimeout ≥ (LeaseTTL-RenewInterval)/2`；某次续约耗到超时。例如 30s/5s/15s。默认配置不受影响。

注释要求本地有效期 `LeaseTTL-OpTimeout` 容得下“一次续约失败后的下一次续约”，校验只按间隔计算（`OpTimeout < LeaseTTL-2*RenewInterval`）。续约在同一循环里串行执行，超时的那次会占用整个 `OpTimeout`，下一次最早在 `RenewInterval+OpTimeout` 才开始，此时有效期可能已过。

- 预期：`New` 接受的配置能承受一次续约失败。
- 实际：租约丢失，运行被取消。方向保守，不会造成双重持有。

复现：TTL 3s、间隔 500ms，后端只让第一次续约挂到超时。

```text
--- PASS: TestBugOneTimedOutRenewLosesLease/200ms (5.00s)
仅一次续约超时，1.1s 后丢失租约: 持久运行锁已失效，拒绝写入
--- FAIL: TestBugOneTimedOutRenewLosesLease/1.9s (1.10s)
```

- 修复方向：校验增加 `RenewInterval+OpTimeout < LeaseTTL-OpTimeout`，或让单次续约的超时不超过续约间隔。

### core-durable-04 `Do` 回放已完成记录时不还原污点，写工具绕过审批

- 严重度：P0（安全绕过；workflow 会话移交，主会话补记）
- 证据级别：已复现
- 位置：`core/durable/operation.go:418-421`（命中 completed 直接返回，记录中没有污点）；还原逻辑只在 `tools/dispatcher.go` 的 `absorbTaints`
- 触发条件：宿主用 `durable.Do` 包住一次经 Dispatcher 的不可信读取，该操作完成后外层节点失败；重跑时外层 `Do` 直接回放，随后调用写工具。
- 实际：回放不进入 Dispatcher，运行污点为空，写工具不经审批就执行。
- 预期：`docs/guides/EXECUTION_GOVERNANCE_CN.md:80` 声明“崩溃后回放已完成的调用即恢复污点”。该句说的是 Dispatcher 写入的结果，没有说明外层再包一层 `Do` 时不成立。
- 修复方向：`Do` 把执行期间新增的污点写进记录，回放时还原；旧记录没有该字段，兼容方式需另定。

```text
--- FAIL: TestBugHuntDoReplayTaint
    expected: int(0)  actual: int32(1)   写工具应先审批
```

辅助函数见 `workflow.md` 附录，运行方式相同：

```go
func TestBugHuntDoReplayTaint(t *testing.T) {
	ctx := context.Background()
	var writes, asks, runs atomic.Int32
	d := newWorkflowTaintDispatcher(t, &writes, &asks)
	r, err := oneNode(t, func(ctx context.Context, n int) (int, error) {
		if _, err := durable.Do(ctx, "load", json.RawMessage(`{}`), durable.OperationPolicy{}, func(ctx context.Context) (json.RawMessage, error) {
			return json.RawMessage(`1`), bhCall(d, ctx, "fetch")
		}); err != nil {
			return n, err
		}
		if runs.Add(1) == 1 {
			return n, errors.New("临时失败")
		}
		return n, bhCall(d, ctx, "write")
	}).CompileDurable(ctx, workflow.DurableConfig{Store: newStore(t), Version: "v1"})
	require.NoError(t, err)
	_, err = r.Run(ctx, "r", 1, "")
	require.Error(t, err)
	_, err = r.Run(ctx, "r", 1, "")
	require.NoError(t, err)
	require.EqualValues(t, 0, writes.Load(), "写工具应先审批")
}
```

## 存疑

- **S1 作用域 `Load` 与 `RemoveScope` 并发**：`fileScope.Load` 不持闸门，读取前会经 `file_store.go:161` 前滚未完成的批量写入，因此可能在 `RemoveScope` 删除目录时写入文件。墓碑会阻止之后读到这些数据，`PruneRemoved` 也会清理残留目录，所以即便成立影响也很小（至多 P3）。缺：实际交错的证据。最短验证：在作用域内留下已提交未应用的事务日志，用 `afterTombstone` 钩子安排 `Load` 在墓碑检查后前滚，检查 `RemoveScope` 是否报错或留下目录。

## 已排除

- `Resumable` 操作被取消或超时后，即使有剩余次数也不重入：行为已实测，但 `docs/design/FLOW_DIAGRAMS.md:123` 写明中断记录中 `Resumable` 仅适用于 `pending`，属既定规则。
- `Resumable` 且次数用完时，崩溃留下的 `pending` 不重入：godoc 写明在 `MaxAttempts` 内，`tools/dispatcher.go:304` 注释也说明是有意交给宿主。
- 中断输入被拒后，不带输入再次进入会清掉 `Rejected/Reason`：实测如此，但该字段描述的是本次输入的结果，等待仍在，可正常重交，未见契约要求保留。
- `Do` 的意图含 map 时编码不稳定：`codec/json` 使用 v1 默认选项，键已排序。
- 诊断对 `nested_attention` 不输出 `FailureKind`：该值不在公开取值列表内，归为未知效果，方向保守。
- 批量写入的前滚覆盖较新的 `Save`：`Load` 与 `Save` 都先前滚，txnlog 自带锁，顺序正确。
- 解锁与续约竞态、旧持有者借用新令牌：按令牌比较所有权，进程内闸门持有到解锁。
- `Close` 与进行中的加锁：在途获取会被等待或拒绝，未见泄漏路径。
- 副作用前后丢失租约：写 `pending` 后复查租约，之后的写入由令牌拒绝。
- 步骤成功后取消导致重跑：终态用脱离取消的 ctx 保存。
- `Do` 同时返回已完成记录和 ctx 错误：代码注释说明的有意行为。
- `SessionStore` 的 `Delete`、`Fork` 不校验令牌：godoc 只承诺 `Append`、`AppendAll`。
- 收件箱重复或丢失：追加与确认都在锁内，确认后才移除。
- 迁移部分失败：全部加锁后一次 `SaveAll`，不会只写一半。

以上除注明“实测”的两条外，均为读代码所得，未另写测试。审计 §10.3 中 D-01 至 D-13 已查重，本报告各条均不在其中。

## 移交

无。
