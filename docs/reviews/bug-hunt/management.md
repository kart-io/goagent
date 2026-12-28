# management Bug 审核

范围：`management/*.go`（根包，不含子目录）。文中未带目录的 `文件:行号` 均指 `management/` 下的文件。

## 结论

> 主会话复核（12-28-2026 22:25:16）：8 条均已重跑复现，主要位置已对照源码，成立；定级不变。存疑项未复核。

共 8 条：P0 0 条，P1 1 条，P2 6 条，P3 1 条，全部已复现；另有存疑 2 条。

最重要的三条：

1. `management-01`：分叉重试遇到源会话的长任务时，整个 Worker 停止领取任务和处理取消。
2. `management-05`：重启恢复时构建报错，旧执行未经核对就写成 failed，可能导致重复副作用。
3. `management-02`：已批准的审批在续跑时遇到一次存储抖动，任务只能取消。

租户与所有者鉴权、游标分页和保留期清理未发现可确认的问题。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `agent.go` | 111 | 是 | 无 |
| `auth.go` | 55 | 是 | 无 |
| `build_retry.go` | 122 | 是 | 无 |
| `cursor.go` | 25 | 是 | 无 |
| `errors.go` | 19 | 是 | 无 |
| `history.go` | 65 | 是 | 无 |
| `observation.go` | 247 | 是 | management-08 |
| `outbox.go` | 179 | 是 | 存疑 2 |
| `query.go` | 259 | 是 | 存疑 1 |
| `reconciliation.go` | 42 | 是 | 无 |
| `recovery.go` | 67 | 是 | 无 |
| `retention.go` | 97 | 是 | 无 |
| `revision.go` | 43 | 是 | 无 |
| `service.go` | 276 | 是 | 无 |
| `session.go` | 443 | 是 | management-01、07 |
| `store.go` | 46 | 是 | 无 |
| `task.go` | 315 | 是 | management-03 |
| `terminal.go` | 22 | 是 | 无 |
| `types.go` | 619 | 是 | 无 |
| `usage.go` | 99 | 是 | 无 |
| `worker.go` | 1192 | 是 | management-01、02、04、05、06 |

合计 21 个文件、4343 行，全部通读。

## 发现

复现方式：把“附录”的文件头和各条复现函数合并为一个 `_test.go`，用 `-overlay` 注入 `management/` 后执行 `go test -count=1 -v -run '^TestBug' ./management/`。共运行 4 次，8 个测试每次都失败（go1.27.5，darwin/arm64）。未使用 `-race`。故障由测试夹具按次注入。

### management-01 会话分叉重试会卡住整个 Worker 主循环

- 严重度：P1
- 证据级别：已复现
- 位置：`session.go:397`（调用点 `worker.go:318-319`）
- 触发条件：分叉命令首次落地遇到一次瞬时错误（源日志读取失败等）后按 `BuildRetryDelay` 重排，同一轮里源会话的新任务开始执行；或 `ResetSession` 重新排入分叉命令时源会话正在跑任务（后一种按代码路径判断，未单独复现）。
- 实际：`applySession` 在 `poll` 协程内用 Worker 的 ctx 取源会话的 `management/execution` 锁，没有超时。执行中的任务从头到尾持有这把锁，所以锁一直等到该任务结束；`session.go:407` 的 `ActiveTaskID` 检查排在取锁之后，来不及返回 `ErrManagementBusy`。其间所有会话都不再领取任务、不再处理取消，连源任务自己的取消也送不到，源任务若不自行结束就永久卡死。
- 预期：README 写明“源会话正在执行任务……命令保持 `pending`，按 `BuildRetryDelay` 不限次重试”，不应阻塞其他会话。现有测试 `TestForkWaitsForSourceTaskInsteadOfAttention` 只改 `ActiveTaskID`，没有真正持锁，覆盖不到。
- 修复方向：取锁前先读一次源会话的 `ActiveTaskID`，非空直接返回 `ErrManagementBusy`；同时给取锁套 `PersistTimeout`，超时按 `session_busy` 重排（锁后的复查保留）。

输出：

```text
3s 后：长任务=canceling，无关新会话=preparing
--- FAIL: TestBugForkRetryStallsWorker
```

复现代码：

```go
func TestBugForkRetryStallsWorker(t *testing.T) {
	ctx := context.Background()
	logs := &flakySessions{MemoryStore: session.NewMemoryStore()}
	f := applyRetryFixture(t, logs, nil)
	f.Sessions = logs.MemoryStore
	se := forkableSession(t, f, logs)
	started := make(chan struct{})
	f.Factory.RunFunc = func(ctx context.Context, _ mg.RunSpec) (mg.RunResult, error) {
		close(started)
		<-ctx.Done()
		return mg.RunResult{}, ctx.Err()
	}
	_, err := f.Service.ForkSession(ctx, f.Actor, mg.ForkSessionRequest{IdempotencyKey: "fork", SessionID: se.ID, ExpectedRevision: se.Revision})
	require.NoError(t, err)
	task := offlineExecutionSubmit(t, f, se, "长任务")
	logs.logID.Store(se.LogID)
	logs.failures.Store(1) // 分叉第一次落地时读日志抖动一次
	f.StartWorker(t)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("长任务未启动")
	}
	time.Sleep(100 * time.Millisecond) // 超过 BuildRetryDelay(10ms)，分叉命令已重试
	cur, err := f.Service.GetTask(ctx, f.Actor, task.ID)
	require.NoError(t, err)
	_, err = f.Service.CancelTask(ctx, f.Actor, mg.CancelTaskRequest{IdempotencyKey: "cancel", TaskID: task.ID, ExpectedRevision: cur.Revision})
	require.NoError(t, err)
	other, err := f.Service.CreateSession(ctx, f.Actor, mg.CreateSessionRequest{IdempotencyKey: "other", AgentID: se.AgentID})
	require.NoError(t, err)
	time.Sleep(3 * time.Second)
	cur, err = f.Service.GetTask(ctx, f.Actor, task.ID)
	require.NoError(t, err)
	other, err = f.Service.GetSession(ctx, f.Actor, other.ID)
	require.NoError(t, err)
	t.Logf("3s 后：长任务=%s，无关新会话=%s", cur.State, other.Status)
	require.Equal(t, mg.Canceled, cur.State, "取消应送达运行中的任务")
	require.Equal(t, "ready", other.Status, "无关会话应完成准备")
}
```

### management-02 续跑时一次审批记录读取失败，会让已批准的任务无法继续

- 严重度：P2
- 证据级别：已复现
- 位置：`worker.go:1116-1129`（触发点 `adapters/native.go:242-245`、`core/durable/interrupt.go:92-93`）
- 触发条件：审批已决定，续跑时 `ApprovalReader`（`worker.go:853-855`）读存储瞬时失败一次。
- 实际：审批适配器把存储错误从校验回调返回，`durable.Await` 把任何校验错误都当成“输入被拒绝”，等待点带 `Rejected=true` 重新出现。Worker 于是把任务写回 `waiting_approval`，但审批记录已存在，`1119-1128` 原样保留 `approved`。结果 `DecideApproval` 因状态不是 `pending` 返回 Conflict，`ResumeTask` 又拒绝审批等待，任务只能取消，批准的操作不会执行。
- 预期：已批准的任务应在存储恢复后继续，或至少能重新审批。
- 修复方向：根包：审批等待以 `Rejected` 重现且审批已决定时，重新开放审批或重排同一决定。源头：区分“校验不通过”与“校验无法完成”，见“移交”。

输出：

```text
任务=waiting_approval 审批=approved 命令=conflict/validation_rejected 工具执行=0
再次审批: 资源状态或幂等内容冲突
普通续跑: 审批等待必须通过审批决定处理
--- FAIL: TestBugApprovalReadBlipStrandsTask
```

复现代码：

```go
func TestBugApprovalReadBlipStrandsTask(t *testing.T) {
	ctx := context.Background()
	f := mt.NewFixture(t)
	var builds, effects atomic.Int32
	model := mocks.NewScriptedClient(mocks.ToolCallReply("申请操作", mocks.ToolCall("effect-1", "effect", `{}`)), mocks.TextReply("最终回复", "操作已处理"))
	factory := adapters.NativeFactory{Check: func(context.Context, mg.Version) error { return nil }, BuildAgent: func(_ context.Context, _ mg.Version, _ mg.Resources, ap tools.Approver) (builder.Spec, func(context.Context) error, error) {
		if builds.Add(1) == 2 { // 审批后的首次续跑：校验审批记录时存储抖动一次
			f.Store.FailNext("get", "approvals", errors.New("存储瞬时不可用"))
		}
		reg := tools.NewRegistry()
		if err := reg.Register(tools.NewBaseTool("effect", "受控操作", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			effects.Add(1)
			return &interfaces.ToolOutput{Success: true, Result: "回执"}, nil
		})); err != nil {
			return builder.Spec{}, nil, err
		}
		d, err := tools.NewDispatcher(reg, tools.DispatchConfig{Pipeline: &tools.Pipeline{Approver: ap, Pre: []tools.PreRule{{Spec: tools.HookSpec{Name: "pre-0"}, Hook: func(context.Context, *tools.Call) (tools.PreDecision, error) {
			return tools.PreDecision{Kind: tools.PreAsk}, nil
		}}}}})
		if err != nil {
			return builder.Spec{}, nil, err
		}
		return builder.Spec{Client: model, Tools: d.Tools(), Loop: builder.LoopConfig{MaxIterations: 4}}, nil, nil
	}}
	withConfig(t, f, func(c *mg.Config) { c.Factories = map[string]mg.Factory{"offline": factory} })
	se := f.ReadySession(t)
	f.StartWorker(t)
	task, err := f.Service.SubmitTask(ctx, f.Actor, mg.SubmitTaskRequest{IdempotencyKey: "task", SessionID: se.ID, Input: []byte(`"请求"`)})
	require.NoError(t, err)
	offlineExecutionWaitTask(t, f, task.ID, mg.WaitingApproval)
	aps, err := f.Service.ListApprovals(ctx, f.Actor, mg.Query{TaskID: task.ID})
	require.NoError(t, err)
	require.Len(t, aps.Items, 1)
	ap, err := f.Service.DecideApproval(ctx, f.Actor, mg.DecisionRequest{IdempotencyKey: "approve", ApprovalID: aps.Items[0].ID, ExpectedRevision: aps.Items[0].Revision, Decision: "approve"})
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		c, e := f.Service.GetCommand(ctx, f.Actor, ap.CommandID)
		return e == nil && (c.State == "applied" || c.State == "conflict")
	}, 5*time.Second, 5*time.Millisecond)
	time.Sleep(300 * time.Millisecond)
	cmd, err := f.Service.GetCommand(ctx, f.Actor, ap.CommandID)
	require.NoError(t, err)
	cur, err := f.Service.GetTask(ctx, f.Actor, task.ID)
	require.NoError(t, err)
	ap, err = f.Service.GetApproval(ctx, f.Actor, ap.ID)
	require.NoError(t, err)
	t.Logf("任务=%s 审批=%s 命令=%s/%s 工具执行=%d", cur.State, ap.State, cmd.State, cmd.ErrorKind, effects.Load())
	_, e1 := f.Service.DecideApproval(ctx, f.Actor, mg.DecisionRequest{IdempotencyKey: "again", ApprovalID: ap.ID, ExpectedRevision: ap.Revision, Decision: "approve"})
	t.Logf("再次审批: %v", e1)
	if len(cur.Waits) > 0 {
		_, e2 := f.Service.ResumeTask(ctx, f.Actor, mg.ResumeTaskRequest{IdempotencyKey: "resume", TaskID: task.ID, ExpectedRevision: cur.Revision, WaitID: cur.Waits[0].ID, Input: []byte(`{}`)})
		t.Logf("普通续跑: %v", e2)
	}
	require.Equal(t, mg.Succeeded, cur.State, "已批准的任务应能继续")
}
```

### management-03 恢复命令因权限被阻塞时，取消永远不能完成

- 严重度：P2
- 证据级别：已复现
- 位置：`task.go:105-134`（`blocked` 的来源为 `worker.go:616-619`、`479-483`）
- 触发条件：attention 任务已受理带核对证据的恢复命令，之后提交人失去 `task.resume` 权限（或 Agent 被停用），命令变为 `blocked`；此时有取消权限的人取消任务。
- 实际：`CancelTask` 把 `blocked` 的恢复命令算作“会继续核对”，只写 `CancelRequested=true` 而不终结。该命令在权限恢复前不会执行，重复取消也一样；`task.go:244` 又因 `CancelRequested` 拒绝任何人新的 `ResumeTask`。任务停在 attention，会话一直被占用。
- 预期：README 的“已有恢复命令时仍由该命令先核对”以命令能执行为前提；attention 任务应始终有取消出口。
- 修复方向：attention 任务只有 `blocked` 恢复命令时，在同一事务内把命令置为 `conflict` 并按“放弃核对”终结。

输出：

```text
首次取消 1s 后=attention cancel_requested=true；再次取消=attention；会话占用=true
--- FAIL: TestBugCancelBehindForbiddenResumeNeverFinishes
```

复现代码：

```go
func TestBugCancelBehindForbiddenResumeNeverFinishes(t *testing.T) {
	ctx := context.Background()
	f := mt.NewFixture(t)
	f.Factory.Capabilities.Reconcile = true
	policy := &offlineExecutionResumePolicy{}
	rec := &retryReconciliations{}
	withConfig(t, f, func(c *mg.Config) { c.Authorizer = policy; c.Reconciliations = rec })
	se := f.ReadySession(t)
	ops := []durable.OperationRef{{ParentKey: "p", ID: "扣款"}}
	f.Factory.RunFunc = func(context.Context, mg.RunSpec) (mg.RunResult, error) {
		return mg.RunResult{Outcome: "attention", Operations: ops}, nil
	}
	w := f.StartWorker(t)
	task := offlineExecutionSubmit(t, f, se, "扣款任务")
	att := offlineExecutionWaitTask(t, f, task.ID, mg.Attention)
	stop, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	require.NoError(t, w.Shutdown(stop))
	vs, err := f.Service.ListVersions(ctx, f.Actor, mg.Query{AgentID: se.AgentID})
	require.NoError(t, err)
	rec.record = mg.Reconciliation{ID: "proof", TenantID: f.Actor.TenantID, TaskID: task.ID, VersionHash: vs.Items[0].ConfigHash, EvidenceHash: "h", Resolution: "applied", VerifiedBy: "复核人", VerifiedAt: time.Now(), OperationRefs: ops}
	cmd, err := f.Service.ResumeTask(ctx, f.Actor, mg.ResumeTaskRequest{IdempotencyKey: "r", TaskID: task.ID, ExpectedRevision: att.Revision, ReconciliationRef: "proof"})
	require.NoError(t, err)
	policy.denied.Store(true) // 受理后提交人失去 task.resume 权限
	f.StartWorker(t)
	offlineExecutionWaitCommand(t, f, cmd.ID, "blocked")
	got, err := f.Service.CancelTask(ctx, f.Actor, mg.CancelTaskRequest{IdempotencyKey: "c", TaskID: task.ID, ExpectedRevision: att.Revision})
	require.NoError(t, err)
	time.Sleep(time.Second)
	got, err = f.Service.GetTask(ctx, f.Actor, task.ID)
	require.NoError(t, err)
	again, err := f.Service.CancelTask(ctx, f.Actor, mg.CancelTaskRequest{IdempotencyKey: "c2", TaskID: task.ID, ExpectedRevision: got.Revision})
	require.NoError(t, err)
	sess, err := f.Service.GetSession(ctx, f.Actor, se.ID)
	require.NoError(t, err)
	t.Logf("首次取消 1s 后=%s cancel_requested=%v；再次取消=%s；会话占用=%v", got.State, got.CancelRequested, again.State, sess.ActiveTaskID == task.ID)
	require.Equal(t, mg.Canceled, again.State, "恢复命令被拒绝执行后取消应能完成")
}
```

### management-04 从未执行过的任务遇到一次日志读取失败就进入无法核对的 attention

- 严重度：P2
- 证据级别：已复现
- 位置：`worker.go:827-831`（同类：`884-889`、`995-998`）
- 触发条件：任务首次启动时 `loadOutcome` 读会话日志瞬时失败一次。`Inspect` 返回瞬时错误走同一出口。
- 实际：尚未构建、尚未执行，任务却直接进入 attention。`ErrorKind` 为空、`Operations` 为空，`Config.Report` 也没有收到原因；没有 `Operations` 就无法提交核对证据，只能取消。`saveOutcome` 失败（`outcome_unconfirmed`）也落入同样的死路，这一支与 `Inspect` 出错的一支按代码路径判断，未单独复现。
- 预期：README 只说明“模型请求中断引起的 attention 没有 `Operations`”，不包含未执行的任务。此处无任何外部效果，应可重试；同一故障在会话落地和取锁阶段都是重排。
- 修复方向：执行前的读取与检查错误走 `blockKind` 重排（`blockBuild` 会保留 `RecoveryNeeded`），并上报原因。

输出：

```text
任务=attention ErrorKind="" Operations=0 Run=0 Report=[]
--- FAIL: TestBugOutcomeReadBlipStrandsUnstartedTask
```

复现代码：

```go
func TestBugOutcomeReadBlipStrandsUnstartedTask(t *testing.T) {
	ctx := context.Background()
	logs := &flakySessions{MemoryStore: session.NewMemoryStore()}
	rep := &reports{}
	f := applyRetryFixture(t, logs, rep)
	f.Sessions = logs.MemoryStore
	se := f.ReadySession(t)
	var runs atomic.Int32
	f.Factory.RunFunc = func(context.Context, mg.RunSpec) (mg.RunResult, error) {
		runs.Add(1)
		return mg.RunResult{Outcome: "completed", Output: []byte(`1`)}, nil
	}
	task := offlineExecutionSubmit(t, f, se, "普通任务")
	logs.logID.Store(se.LogID)
	logs.failures.Store(1)
	f.StartWorker(t)
	time.Sleep(time.Second)
	cur, err := f.Service.GetTask(ctx, f.Actor, task.ID)
	require.NoError(t, err)
	rep.mu.Lock()
	t.Logf("任务=%s ErrorKind=%q Operations=%d Run=%d Report=%v", cur.State, cur.ErrorKind, len(cur.Operations), runs.Load(), rep.kinds)
	rep.mu.Unlock()
	require.Equal(t, mg.Succeeded, cur.State, "从未执行的任务遇到一次读抖动后应能重试")
}
```

### management-05 重启恢复时构建报错，未核对的旧执行被直接终结为 failed

- 严重度：P2
- 证据级别：已复现
- 位置：`worker.go:865-870`、`1144-1155`
- 触发条件：任务执行中进程崩溃，新 Worker 把它恢复为待核对；这次 `Factory.Build` 返回普通错误（不是 `RetryableBuildError`）。
- 实际：`runErr` 走到 `finish` 的默认分支，任务写成终态 `failed`，会话被释放，`Inspect` 一次都没调用。旧执行可能已经完成并产生外部效果，但证据被丢弃，调用方看到 failed 后可能重新提交，造成重复副作用。构建错误也没有传给 `Config.Report`。
- 预期：`docs/guides/AGENT_REVISIONS_CN.md` 声明普通构建错误不自动重试，但同时要求不取消此前 attempt 的副作用核对责任；README 要求未知外部效果保持 attention。
- 修复方向：`RecoveryNeeded` 或原状态为 attention 时，构建失败应落到 attention（保留原 `Operations`），不得写 failed；同时上报错误。

输出：

```text
任务=failed ErrorKind=execution Inspect=0 Report=[]
--- FAIL: TestBugBuildErrorFailsUnverifiedAttempt
```

复现代码：

```go
func TestBugBuildErrorFailsUnverifiedAttempt(t *testing.T) {
	ctx := context.Background()
	runtime := &retryRuntime{inspect: func(context.Context, mg.RunSpec) (mg.RunEvidence, error) {
		return mg.RunEvidence{State: "completed", Result: mg.RunResult{Outcome: "completed", Output: []byte(`"已扣款"`)}}, nil
	}}
	var fail atomic.Bool
	factory := &retryFactory{build: func(context.Context, mg.Resources) (mg.Binding, error) {
		if fail.CompareAndSwap(true, false) {
			return mg.Binding{}, errors.New("依赖连接失败")
		}
		return mg.Binding{Runtime: runtime}, nil
	}}
	rep := &reports{}
	f, se := retryFixture(t, factory, "", func(c *mg.Config) { c.Report = rep.add })
	w := f.StartWorker(t)
	retryReady(t, f, se.ID)
	stop, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	require.NoError(t, w.Shutdown(stop))
	task := offlineExecutionSubmit(t, f, se, "扣款")
	// 旧 Worker 执行中崩溃，新 Worker 启动时 recover 会得到同样的状态。
	task.State = mg.Running
	task.Revision++
	require.NoError(t, f.Store.Put(ctx, "tasks", task))
	fail.Store(true)
	f.StartWorker(t)
	require.Eventually(t, func() bool { c, e := f.Service.GetTask(ctx, f.Actor, task.ID); return e == nil && c.State.Terminal() }, 5*time.Second, 5*time.Millisecond)
	cur, err := f.Service.GetTask(ctx, f.Actor, task.ID)
	require.NoError(t, err)
	t.Logf("任务=%s ErrorKind=%s Inspect=%d Report=%v", cur.State, cur.ErrorKind, runtime.inspects.Load(), rep.kinds)
	require.NotEqual(t, mg.Failed, cur.State, "旧执行未核对前不得终结为 failed")
}
```

### management-06 构建与检查共用 5 秒持久化时限，慢构建的任务无法执行

- 严重度：P2
- 证据级别：已复现
- 位置：`worker.go:820`、`847`、`856`、`884`
- 触发条件：`Factory.Build` 耗时超过 `PersistTimeout`（默认 5 秒），例如首次拉起外部进程或下载资源。
- 实际：`loadOutcome`、`Build`、`Inspect` 共用一个 `persistCtx`。构建忽略 ctx 时，后面的 `Inspect` 拿到已过期的 ctx，任务进入 `management-04` 那种无法核对的 attention（已复现）；构建遵守 ctx 时返回超时错误，任务终结为 failed（按 `865-870` 判断，未单独复现）。
- 预期：`Config.PersistTimeout` 的 godoc（`types.go:381-384`）只列出槽位、结束任务、清理和会话锁等待，没有说明它限制构建。宿主无从得知要为慢构建调大它。
- 修复方向：`Build` 使用任务 ctx（或独立可配的构建时限），`Inspect` 使用新的时限；若要保留现状，至少写进 godoc 并让超时可重试。

输出：

```text
任务=attention ErrorKind="" Operations=0 Run=0
--- FAIL: TestBugSlowBuildHitsPersistTimeout
```

复现代码：

```go
func TestBugSlowBuildHitsPersistTimeout(t *testing.T) {
	ctx := context.Background()
	runtime := &retryRuntime{}
	runtime.inspect = func(ctx context.Context, _ mg.RunSpec) (mg.RunEvidence, error) {
		return mg.RunEvidence{State: "absent"}, ctx.Err()
	}
	factory := &retryFactory{build: func(ctx context.Context, _ mg.Resources) (mg.Binding, error) {
		time.Sleep(6 * time.Second) // 例如首次拉起 MCP 子进程；默认 PersistTimeout 5s
		return mg.Binding{Runtime: runtime}, nil
	}}
	f, se := retryFixture(t, factory, "")
	f.StartWorker(t)
	retryReady(t, f, se.ID)
	task := offlineExecutionSubmit(t, f, se, "慢构建")
	time.Sleep(7 * time.Second)
	cur, err := f.Service.GetTask(ctx, f.Actor, task.ID)
	require.NoError(t, err)
	t.Logf("任务=%s ErrorKind=%q Operations=%d Run=%d", cur.State, cur.ErrorKind, len(cur.Operations), runtime.runs.Load())
	require.Equal(t, mg.Succeeded, cur.State)
}
```

### management-07 分叉处于 attention 时仍可删除源会话

- 严重度：P2
- 证据级别：已复现
- 位置：`session.go:249-260`
- 触发条件：分叉命令以 `attention` 结束（目标日志已有内容、前缀不一致等），宿主删除源会话。
- 实际：只查 `pending`、`blocked` 命令，`attention` 分叉不算占用，源会话日志被删除。之后宿主排除原因并 `ResetSession`，分叉因读不到源会话再次进入 attention，不能恢复。
- 预期：README“以下情况返回 `ErrManagementConflict`：……或有尚未就绪的分叉”。
- 修复方向：检查范围加入 `attention` 的 `fork` 命令，或直接按 `ParentID` 查状态不是 `ready` 的子会话。

输出：

```text
删除源会话: <nil>
排除原因并重置后分叉=attention
--- FAIL: TestBugDeleteSourceOfAttentionFork
```

复现代码：

```go
func TestBugDeleteSourceOfAttentionFork(t *testing.T) {
	ctx := context.Background()
	f := applyRetryFixture(t, nil, nil)
	se := forkableSession(t, f, f.Sessions)
	child, err := f.Service.ForkSession(ctx, f.Actor, mg.ForkSessionRequest{IdempotencyKey: "fork", SessionID: se.ID, ExpectedRevision: se.Revision})
	require.NoError(t, err)
	ev, err := session.NewEvent("management/session", "其他会话")
	require.NoError(t, err)
	_, err = f.Sessions.Append(ctx, child.LogID, 0, ev)
	require.NoError(t, err)
	f.StartWorker(t)
	waitSessionStatus(t, f, child.ID, "attention")
	delErr := f.Service.DeleteSession(ctx, f.Actor, se.ID)
	t.Logf("删除源会话: %v", delErr)
	require.NoError(t, f.Sessions.Delete(ctx, child.LogID)) // 宿主排除原因
	require.NoError(t, f.Service.ResetSession(ctx, f.Actor, child.ID))
	time.Sleep(300 * time.Millisecond)
	got, err := f.Service.GetSession(ctx, f.Actor, child.ID)
	require.NoError(t, err)
	t.Logf("排除原因并重置后分叉=%s", got.Status)
	require.ErrorIs(t, delErr, mg.ErrManagementConflict, "有尚未就绪的分叉时应拒绝删除")
}
```

### management-08 任务被阻塞重排的时间没有计入任何时长

- 严重度：P3
- 证据级别：已复现
- 位置：`observation.go:56-61`
- 触发条件：一次 attempt 以 `blocked` 结束（依赖未就绪、会话锁被占）后重排。
- 实际：switch 只处理 waiting、attention 和 queued，`blocked` 之后的间隔既不算排队也不算等待，`DurationComplete` 却为 true；`SummarizeRuns` 会累加这个偏差。
- 预期：重排期间任务状态为 `queued`，间隔应计入 `QueuedMillis`。
- 修复方向：`Queued` 分支增加 `blocked`。

输出：

```text
总耗时=2056ms 排队=15 执行=0 等待=0 完整=true
--- FAIL: TestBugBlockedGapMissingFromDurations
```

复现代码：

```go
func TestBugBlockedGapMissingFromDurations(t *testing.T) {
	ctx := context.Background()
	var builds atomic.Int32
	factory := &retryFactory{build: func(context.Context, mg.Resources) (mg.Binding, error) {
		if builds.Add(1) <= 2 {
			return mg.Binding{}, &mg.RetryableBuildError{Err: errors.New("依赖未就绪")}
		}
		return mg.Binding{Runtime: &retryRuntime{}}, nil
	}}
	f, se := retryFixture(t, factory, "") // BuildRetryDelay 默认 1s
	f.StartWorker(t)
	retryReady(t, f, se.ID)
	task := offlineExecutionSubmit(t, f, se, "任务")
	offlineExecutionWaitTask(t, f, task.ID, mg.Succeeded)
	run, err := f.Service.GetRun(ctx, f.Actor, task.ID)
	require.NoError(t, err)
	sum := run.QueuedMillis + run.ExecutionMillis + run.WaitingMillis
	t.Logf("总耗时=%dms 排队=%d 执行=%d 等待=%d 完整=%v", run.ElapsedMillis, run.QueuedMillis, run.ExecutionMillis, run.WaitingMillis, run.DurationComplete)
	require.InDelta(t, run.ElapsedMillis, sum, 100)
}
```

## 存疑

1. **`ListRuns` / `SummarizeRuns` 可能因并发清理整体失败**（`query.go:244-257`，P3）。列出任务后逐条 `GetRun`，若其间某个任务被 `Prune` 删除，整页返回 NotFound。缺少并发证据。最短验证：包装 Store，在 `List("tasks")` 返回后删除一条已结束任务，再看 `ListRuns` 的返回值。
2. **一次存储读取错误会让 outbox 派发器退出**（`outbox.go:46-55`）。`owns` 或 `List` 出错时 `Run` 直接返回错误。README 只说明了保存失败、panic 和失去槽位的处理，无法判断是否要求宿主自行重启。最短验证：由维护者确认契约；若应自愈，用 `FailNext("list", "outbox", err)` 即可复现。

## 已排除

- 等待会话锁时用户取消会丢失核对责任：错误走 `blockBuild`，保留 `RecoveryNeeded`；检查用的 ctx 已脱离取消。
- 事务写偏斜导致同一会话两个活动任务：memstore 与 pgstore 都串行化写事务。
- `budget.NewDurable` 瞬时失败终结任务：构造时不做读写。
- `Prune` 误删仍被 `task.resume` 幂等键引用的记录：清理前已检查。
- 清理时边遍历边删除导致游标漏项：游标按键值定位，不依赖偏移。
- 未确认结果的重试与运行中任务重叠：运行中的任务在 `live` 中，不会再次处理。
- 取消与启动竞态：两边都以 Revision 做比较并交换，失败方重读。
- outbox 迟到的保存覆盖新状态：受 Revision 保护。
- 两个等待点并存时续跑一个会使另一个的 epoch 失效：未答复的等待点保留原 epoch。
- `SummarizeRuns` 翻页期间混入新任务：`CreatedTo` 已固定。
- 列表、历史、命令查询缺少鉴权：逐个入口核对，均有授权和租户过滤。
- attention 中残留旧等待点导致误续跑：执行前仍先经过 `Inspect`。
- 没有 `Operations` 的 attention 被取消：README 已声明。
- 单 Worker 限制：合并审计 D-07 已记录。

## 移交

- `management/adapters/native.go:242-245` 与 `core/durable/interrupt.go:92-93`：审批读取的存储错误被当作“输入被拒绝”。这是 `management-02` 的源头，`durable.Await` 的其他调用方若在校验回调里做 I/O 也会受影响。建议 management-sub 与 core-durable 会话确认是否需要“校验无法完成”的错误类别。
- `management` 的 `Store` 接口没有写明事务隔离要求；现有两个实现都串行化写事务，第三方实现若只提供快照隔离可能出现写偏斜。仅供参考，不作为 bug。

## 附录：复现文件头

`flakySessions`、`applyRetryFixture`、`retryFixture` 等辅助函数来自包内已有测试。

```go
package management_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/interfaces"
	mg "github.com/kart-io/goagent/management"
	"github.com/kart-io/goagent/management/adapters"
	mt "github.com/kart-io/goagent/management/internal/managementtest"
	"github.com/kart-io/goagent/testing/mocks"
	"github.com/kart-io/goagent/tools"
)
```
