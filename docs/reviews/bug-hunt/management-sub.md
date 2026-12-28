# management 子目录 Bug 审核

范围：`management/` 下的 a2a、adapters、httpapi、internal、mcpserver、memstore、protocol、storetest（不含根包）。

## 结论

> 主会话复核（12-28-2026 22:29:00）：7 条均已重跑复现并对照源码，成立；定级不变。
>
> 补记（12-28-2026 22:41:49）：并入 `revision` 移交的 1 条，编号 08（P3），已重跑复现。

共 8 条，全部已复现（含移交并入的 1 条）：P0 0 条，P1 1 条，P2 3 条，P3 4 条。没有存疑项。

最重要的三条：

1. `management-sub-01`：`GraphFactory` 构建失败时仍返回 Runtime，宿主声明的可重试构建错误不生效，任务直接失败。
2. `management-sub-02`：审批参数脱敏函数改写嵌套字段时，会改到真正要执行的参数，已批准的工具不执行，任务失败。
3. `management-sub-03`：MCP `task_wait` 提交的输入已被接纳，却可能报“冲突”；A2A 回复走同一函数。

身份认证、跨租户与跨 Agent 访问、内部错误泄漏、memstore 的排序、拷贝和事务原子性，均未发现可确认的问题。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `a2a/handler.go` | 455 | 是 | management-sub-03（调用处） |
| `adapters/archived.go` | 321 | 是 | management-sub-08 |
| `adapters/graph.go` | 143 | 是 | management-sub-01、05 |
| `adapters/native.go` | 265 | 是 | management-sub-02 |
| `adapters/native_reconcile.go` | 141 | 是 | 无 |
| `httpapi/handler.go` | 380 | 是 | management-sub-07 |
| `internal/managementtest/fixture.go` | 120 | 是 | 无 |
| `internal/managementtest/store.go` | 8 | 是 | 无 |
| `mcpserver/server.go` | 385 | 是 | management-sub-06、03（调用处） |
| `memstore/history.go` | 6 | 是 | 无 |
| `memstore/reconciliation.go` | 50 | 是 | 无 |
| `memstore/store.go` | 280 | 是 | 无 |
| `protocol/service.go` | 276 | 是 | management-sub-03 |
| `storetest/history.go` | 109 | 是 | 无 |
| `storetest/reconciliation.go` | 136 | 是 | 无 |
| `storetest/storetest.go` | 198 | 是 | management-sub-04 |

`httpapi/openapi.yaml`（4441 行）未通读，未逐项核对它与处理函数是否一致。

## 发现

复现测试都放在被测包内，用 `go test -overlay` 运行；以下只列测试主体，import 省略。除特别说明外，断言写的是预期行为，失败即为复现。

### management-sub-01 GraphFactory 构建失败仍返回 Runtime，可重试构建错误不生效

- 严重度：P1
- 证据级别：已复现
- 位置：`management/adapters/graph.go:28-31`
- 触发条件：使用 `GraphFactory`，`BuildGraph` 返回 `*mg.RetryableBuildError`。
- 实际：第一次构建失败，任务就变为终态 `failed`，`error_kind=execution`，不再重试。
- 预期：命令转为 `build_unavailable` 并稍后重试。`NativeFactory`（`native.go:42-47`）出错时不返回 Runtime，可以重试。

原因：`Build` 不看 `err`，总是返回非 nil 的 `&graph[T]{...}`。`RetryableBuildError` 只适用于没有 Runtime 的情形（`management/build_retry.go`），Worker 按此检查 `binding.Runtime == nil`（`management/worker.go:856-870`），条件不成立，于是进入 `finish` 的 default 分支写成 `Failed`。

```go
// 图工厂首次构建返回可重试错误，第二次成功：任务应按 RetryableBuildError 的约定重试并成功。
func TestHuntGraphRetryableBuild(t *testing.T) {
	ctx := context.Background()
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	g := workflow.NewGraph[int]()
	require.NoError(t, g.AddNode("计数", func(_ context.Context, s int) (int, error) { return s + 1, nil }))
	require.NoError(t, g.AddEdge(constants.WorkflowStart, "计数"))
	require.NoError(t, g.AddEdge("计数", constants.WorkflowEnd))
	compiled, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: store, Version: "v1"})
	require.NoError(t, err)
	var builds atomic.Int32
	factory := GraphFactory[int]{
		Check:   func(context.Context, mg.Version) error { return nil },
		Initial: func(json.RawMessage) (int, error) { return 0, nil },
		BuildGraph: func(context.Context, mg.Version, mg.Resources) (*workflow.DurableGraph[int], func(context.Context) error, error) {
			if builds.Add(1) == 1 {
				return nil, nil, &mg.RetryableBuildError{Err: errors.New("数据库连接暂不可用")}
			}
			return compiled, nil, nil
		},
	}
	sessions := session.NewMemoryStore()
	actor := mg.Actor{TenantID: "租户甲", Subject: "操作员"}
	svc, err := mg.New(mg.Config{Store: memstore.New(), Sessions: sessions, HistoryReader: memstore.History{Sessions: sessions}, Authorizer: mg.TenantAuthorizer{}, Factories: map[string]mg.Factory{"graph": factory}, Limits: mg.Limits{BuildRetryDelay: 20 * time.Millisecond}})
	require.NoError(t, err)
	a, err := svc.RegisterAgent(ctx, actor, mg.RegisterAgentRequest{IdempotencyKey: "a", Name: "图"})
	require.NoError(t, err)
	v, err := svc.SaveVersion(ctx, actor, mg.SaveVersionRequest{IdempotencyKey: "v", AgentID: a.ID, Version: "v1", RunnerKind: "graph", ImplementationVersion: "impl", Config: []byte(`{}`)})
	require.NoError(t, err)
	_, err = svc.PublishVersion(ctx, actor, mg.PublishRequest{IdempotencyKey: "p", AgentID: a.ID, Version: v.Version, ExpectedRevision: a.Revision})
	require.NoError(t, err)
	se, err := svc.CreateSession(ctx, actor, mg.CreateSessionRequest{IdempotencyKey: "s", AgentID: a.ID})
	require.NoError(t, err)
	wctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- mg.NewWorker(svc).Run(wctx) }()
	defer func() { cancel(); <-done }()
	require.Eventually(t, func() bool {
		se, err = svc.GetSession(ctx, actor, se.ID)
		return err == nil && se.Status == "ready"
	}, 5*time.Second, 5*time.Millisecond)
	task, err := svc.SubmitTask(ctx, actor, mg.SubmitTaskRequest{IdempotencyKey: "t", SessionID: se.ID, Input: []byte(`0`)})
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		task, err = svc.GetTask(ctx, actor, task.ID)
		return err == nil && task.State.Terminal()
	}, 5*time.Second, 5*time.Millisecond)
	require.Equal(t, mg.Succeeded, task.State, "构建次数=%d error_kind=%q", builds.Load(), task.ErrorKind)
}
```

```text
Error: Not equal: expected: "succeeded"  actual: "failed"
Messages: 构建次数=1 error_kind="execution"
--- FAIL: TestHuntGraphRetryableBuild (0.03s)
```

修复方向：`err != nil` 时只返回 `mg.Binding{Cleanup: cleanup}, err`。

### management-sub-02 脱敏函数改写嵌套字段时，已批准的工具无法执行

- 严重度：P2
- 证据级别：已复现
- 位置：`management/adapters/native.go:232-236`
- 触发条件：设置了 `RedactApprovalArgs`，工具参数含嵌套对象或数组，脱敏函数就地改写其中的字段。
- 实际：人工批准后工具执行 0 次，任务 `failed`。
- 预期：落盘的是脱敏参数，工具用原始参数执行一次。

原因：适配器用 `maps.Clone` 只复制了顶层，嵌套的 map 仍与执行参数共用。脱敏改写后，Dispatcher 的 `checkArgs`（`tools/dispatcher_admission.go:76-87`）发现参数变化并报错。因此不会用脱敏后的值执行工具，影响限于功能不可用。字段文档没有要求函数不得改写入参。

```go
// 脱敏函数改写嵌套字段（拿到的是适配器克隆的 map）：批准后的工具应以原始参数执行。
func TestHuntNestedRedaction(t *testing.T) {
	round := mocks.ToolCallReply("转账轮次")
	round.Reply.ToolCalls = append(round.Reply.ToolCalls, mocks.ToolCall("call-write", "write", `{"account":{"card":"6222020200001234"}}`))
	model := mocks.NewScriptedClient(round, mocks.TextReply("结束", "完成"))
	write := writeTool{newFakeTool("write", true, false, func(context.Context, int) (*interfaces.ToolOutput, error) {
		return &interfaces.ToolOutput{Success: true, Result: "已转账"}, nil
	})}
	h := newNativeHarnessWithRedactor(t, model, []interfaces.Tool{write}, 1, true, func(_ string, args map[string]any) map[string]any {
		if account, ok := args["account"].(map[string]any); ok {
			account["card"] = "****1234"
		}
		return args
	})
	task := h.wait(h.submit("task").ID, mg.WaitingApproval)
	t.Logf("审批信息：%s", task.Waits[0].Info)
	page, err := h.svc.ListApprovals(h.ctx, h.actor, mg.Query{TaskID: task.ID})
	require.NoError(t, err)
	ap := page.Items[0]
	_, err = h.svc.DecideApproval(h.ctx, h.actor, mg.DecisionRequest{IdempotencyKey: "批准", ApprovalID: ap.ID, ExpectedRevision: ap.Revision, Decision: "approve"})
	require.NoError(t, err)
	require.Eventually(t, func() bool { task = h.task(task.ID); return task.State.Terminal() || task.State == mg.Attention }, 5*time.Second, 5*time.Millisecond)
	t.Logf("任务 state=%s error_kind=%q 工具调用次数=%d", task.State, task.ErrorKind, write.calls.Load())
	for _, r := range model.Requests() {
		for _, m := range r.Messages {
			if m.ToolCallID != "" {
				t.Logf("工具消息：%s", m.Content)
			}
		}
	}
	require.Equal(t, int32(1), write.calls.Load(), "已批准的工具应执行一次")
}
```

```text
审批信息：{"arguments":{"account":{"card":"****1234"}},...,"tool":"write"}
任务 state=failed error_kind="execution" 工具调用次数=0
Error: Not equal: expected: 1  actual: 0
--- FAIL: TestHuntNestedRedaction (0.04s)
```

对照：只把脱敏函数换成返回新 map，任务 `succeeded`，工具执行 1 次。

修复方向：传给脱敏函数前深拷贝参数，例如用前面已编码的 JSON 重新解码，并保留数字精度。

### management-sub-03 已接纳的输入可能被 task_wait 报成冲突

- 严重度：P2
- 证据级别：已复现（MCP 入口）；A2A 入口为读码确认
- 位置：`management/protocol/service.go:146-163`；调用处 `management/mcpserver/server.go:332`、`management/a2a/handler.go:344`
- 触发条件，任一即可：
  1. 输入在一次轮询间隔（默认 100ms）内就被校验拒绝；
  2. 恢复命令遇到可重试的构建错误，命令暂时为 `blocked`。
- 实际：两种情况都返回“状态、修订或幂等内容冲突”。
- 预期：情况 1 再次索要输入，情况 2 继续等待。

原因：`WaitCommand` 约定“等待命令开始应用”，但把 `pending`、`applying`、`applied` 以外的状态都当成冲突。

- 校验拒绝时，命令由 `applying` 变为 `conflict`/`validation_rejected`（`management/worker.go:1171-1177`）。轮询若赶上 `applying` 就再次索要输入，没赶上就报冲突，所以结果取决于校验快慢。
- `blocked` 的命令会自动重试。复现中客户端收到冲突，随后任务却用同一份输入执行成功。

```go
func huntServe(t *testing.T, ctx context.Context, f *managementtest.Fixture, agent string) endpoints {
	h, err := mcpserver.NewHTTPHandler(f.Service, mcpserver.Config{Agents: []mcpserver.Agent{{ID: agent, Name: "assistant"}}, ActorFromRequest: func(context.Context, *mcp.CallToolRequest) (mg.Actor, error) { return f.Actor, nil }})
	require.NoError(t, err)
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	c, err := mcpremote.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: s.URL})
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return endpoints{mcp: c}
}

func huntAnswer(t *testing.T, ctx context.Context, e endpoints, id string, pending *mcp.CallToolResult) *mcp.CallToolResult {
	t.Helper()
	res, err := e.mcp.CallTool(ctx, &mcp.CallToolParams{Name: "task_wait", Arguments: map[string]any{"task_id": id}, RequestState: pending.RequestState, InputResponses: mcp.InputResponseMap{"wait": &mcp.ElicitResult{Action: "accept", Content: map[string]any{"input": `-1`}}}})
	require.NoError(t, err)
	return res
}

// 输入未通过校验：task_wait 应再次索要输入，结果不应取决于校验快慢。
func TestHuntRejectedInput(t *testing.T) {
	for _, delay := range []time.Duration{0, 300 * time.Millisecond} {
		t.Run(delay.String(), func(t *testing.T) {
			ctx := testContext(t)
			f := managementtest.NewFixture(t)
			se := f.ReadySession(t)
			f.Factory.RunFunc = func(_ context.Context, s mg.RunSpec) (mg.RunResult, error) {
				w := mg.WaitPoint{ID: "wait", Kind: "input", Key: "wait", Info: []byte(`{"message":"请输入金额"}`)}
				if _, ok := s.ResumeInputs["wait"]; ok {
					time.Sleep(delay)
					w.Rejected, w.Reason = true, "validation_rejected"
				}
				return mg.RunResult{Outcome: "waiting", Waits: []mg.WaitPoint{w}}, nil
			}
			f.StartWorker(t)
			e := huntServe(t, ctx, f, se.AgentID)
			task := view(t, call(t, ctx, e.mcp, "assistant", map[string]any{"message_id": "开始", "input": "付款"}).StructuredContent)
			pending := call(t, ctx, e.mcp, "task_wait", map[string]any{"task_id": task.ID})
			res := huntAnswer(t, ctx, e, task.ID, pending)
			raw, _ := json.Marshal(res)
			t.Logf("校验耗时 %s：%s", delay, raw)
			require.False(t, res.IsError)
			require.True(t, res.NeedsInput())
		})
	}
}

type huntFactory struct {
	*managementtest.Factory
	builds atomic.Int32
}

func (f *huntFactory) Build(ctx context.Context, v mg.Version, r mg.Resources) (mg.Binding, error) {
	if f.builds.Add(1) == 2 { // 第一次用于初始执行，第二次用于恢复
		return mg.Binding{}, &mg.RetryableBuildError{Err: errors.New("归档存储暂不可用")}
	}
	return f.Factory.Build(ctx, v, r)
}

// 恢复命令遇到可重试的构建失败：命令已接纳且稍后自动重试，task_wait 应继续等到完成。
func TestHuntBlockedResume(t *testing.T) {
	ctx := testContext(t)
	f := managementtest.NewFixture(t)
	hf := &huntFactory{Factory: f.Factory}
	cfg := f.Config()
	cfg.Factories = map[string]mg.Factory{"offline": hf}
	cfg.Limits.BuildRetryDelay = 200 * time.Millisecond
	var err error
	f.Service, err = mg.New(cfg)
	require.NoError(t, err)
	se := f.ReadySession(t)
	f.Factory.RunFunc = func(_ context.Context, s mg.RunSpec) (mg.RunResult, error) {
		if v, ok := s.ResumeInputs["wait"]; ok {
			return mg.RunResult{Outcome: "completed", Output: []byte(v)}, nil
		}
		return mg.RunResult{Outcome: "waiting", Waits: []mg.WaitPoint{{ID: "wait", Kind: "input", Key: "wait", Info: []byte(`{}`)}}}, nil
	}
	hf.builds.Store(0)
	f.StartWorker(t)
	e := huntServe(t, ctx, f, se.AgentID)
	task := view(t, call(t, ctx, e.mcp, "assistant", map[string]any{"message_id": "开始", "input": "付款"}).StructuredContent)
	pending := call(t, ctx, e.mcp, "task_wait", map[string]any{"task_id": task.ID})
	res := huntAnswer(t, ctx, e, task.ID, pending)
	raw, _ := json.Marshal(res)
	t.Logf("task_wait 返回：%s", raw)
	require.Eventually(t, func() bool {
		got, err := f.Service.GetTask(ctx, f.Actor, task.ID)
		return err == nil && got.State == mg.Succeeded
	}, 5*time.Second, 10*time.Millisecond)
	t.Log("随后任务以同一份输入自动执行成功")
	require.False(t, res.IsError)
	require.False(t, res.NeedsInput())
}
```

```text
校验耗时 0s：{"content":[{"type":"text","text":"状态、修订或幂等内容冲突"}],"isError":true,...}
校验耗时 300ms：{...,"resultType":"input_required","inputRequests":{"wait":{...}}}
    --- FAIL: TestHuntRejectedInput/0s (0.31s)
    --- PASS: TestHuntRejectedInput/300ms (0.61s)

task_wait 返回：{"content":[{"type":"text","text":"状态、修订或幂等内容冲突"}],"isError":true,...}
随后任务以同一份输入自动执行成功
--- FAIL: TestHuntBlockedResume (0.45s)
```

另外重复运行 5 次，两个失败用例每次都失败。

修复方向：`WaitCommand` 把 `conflict`/`validation_rejected` 视为已应用，由调用方重读任务；对会自动重试的 `blocked` 继续等待。

### management-sub-04 storetest 漏测修订比较和可见范围，违约的 Store 也能通过

- 严重度：P2
- 证据级别：已复现
- 位置：`management/storetest/storetest.go:24-120`、`:127-190`
- 触发条件：宿主自行实现 `Store`，并用 storetest 验证。
- 实际：下面的 Store 通过全部 Store 检查，但它的 CAS 和 Delete 不比较修订，List 忽略可见范围以及 Agent、会话、任务、时间过滤，也不拒绝没有租户的受限查询。
- 预期：这些违约应被检出。包文档写明该套件用于保证每个后端遵守同一契约。

影响：CAS 失效会造成丢失更新和重复领取任务；忽略可见范围会让受限用户看到同租户其他资源。仓库自带的 memstore 实现正确，不受影响。

```go
// brokenStore 违反四项契约：CAS 与 Delete 不比较修订、List 忽略可见范围、忽略 Agent/会话/任务/时间过滤、不拒绝无租户查询。
type brokenStore struct{ *memstore.Store }
type brokenTx struct{ mg.Tx }

func broken(s mg.Selection) mg.Selection {
	s.Visibility = mg.Visibility{All: true}
	s.Query = mg.Query{Statuses: s.Query.Statuses, Limit: s.Query.Limit, Cursor: s.Query.Cursor}
	return s
}
func (s brokenStore) List(c context.Context, k string, q mg.Selection) ([]mg.Document, error) {
	return s.Store.List(c, k, broken(q))
}
func (s brokenStore) WithinTx(c context.Context, fn func(mg.Tx) error) error {
	return s.Store.WithinTx(c, func(tx mg.Tx) error { return fn(brokenTx{tx}) })
}
func (t brokenTx) List(c context.Context, k string, q mg.Selection) ([]mg.Document, error) {
	return t.Tx.List(c, k, broken(q))
}
func (t brokenTx) CAS(c context.Context, d mg.Document, _ int64) error {
	old, err := t.Get(c, d.Kind, d.TenantID, d.ID)
	if err != nil {
		return err
	}
	return t.Tx.CAS(c, d, old.Revision)
}
func (t brokenTx) Delete(c context.Context, k, tenant, id string, _ int64) error {
	old, err := t.Get(c, k, tenant, id)
	if err != nil {
		return err
	}
	return t.Tx.Delete(c, k, tenant, id, old.Revision)
}

func TestHuntStoretestMissesBrokenStore(t *testing.T) {
	open := func(*testing.T) mg.Store { return brokenStore{memstore.New()} }
	storetest.RunListConformance(t, open)
	storetest.RunInsertConformance(t, open)
	if !t.Failed() {
		t.Fatal("违约 Store 通过了全部 Store 一致性检查")
	}
}
```

```text
违约 Store 通过了全部 Store 一致性检查
--- FAIL: TestHuntStoretestMissesBrokenStore (0.01s)
    --- PASS: .../filters_combine_with_paging (0.00s)
    --- PASS: .../concurrent_duplicate_inserts_have_one_winner (0.00s)
    （其余 6 个子检查同样 PASS）
```

修复方向：补充 CAS 与 Delete 的修订冲突、可见范围、各过滤字段和无租户查询的检查。

### management-sub-05 图任务拒绝一个输入时，其他等待点也被标为拒绝

- 严重度：P3
- 证据级别：已复现
- 位置：`management/adapters/graph.go:103-117`
- 触发条件：图有多个并行等待点，只回答其中一个且校验不通过。
- 实际：未回答的等待点也返回 `rejected=true`、`reason=validation_rejected`，并写入任务的 `waits`。
- 预期：只标记被回答的那个。图检查点中的标记是正确的，`workflow/resume.go:24-25` 也写明只更新该中断。

```go
// 两个并行分支各自等待输入，只回答甲且被校验拒绝：乙的等待点不应标为被拒。
func TestHuntRejectOnlyAnswered(t *testing.T) {
	ctx := context.Background()
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	ask := func(name string) workflow.Branch[int] {
		return workflow.Branch[int]{Name: name, Run: func(ctx context.Context, n int) (int, error) {
			_, err := durable.Await(ctx, durable.WaitToken[json.RawMessage]("值"), json.RawMessage(`{"分支":"`+name+`"}`), func(json.RawMessage) error { return errors.New("金额必须为正数") })
			return n, err
		}}
	}
	g := workflow.NewGraph[int](workflow.Config{MaxConcurrency: 2})
	require.NoError(t, g.AddParallel("并行", workflow.ParallelConfig[int]{Branches: []workflow.Branch[int]{ask("甲"), ask("乙")}, Clone: func(n int) int { return n }, Merge: func(_ context.Context, n int, _ []workflow.BranchResult[int]) (int, error) { return n, nil }}))
	require.NoError(t, g.AddEdge(constants.WorkflowStart, "并行"))
	require.NoError(t, g.AddEdge("并行", constants.WorkflowEnd))
	compiled, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: store, Version: "v1"})
	require.NoError(t, err)
	adapter := graph[int]{g: compiled, initial: func(json.RawMessage) (int, error) { return 0, nil }}
	spec := mg.RunSpec{Task: mg.Task{Meta: mg.Meta{ID: "任务"}, RunID: "run", Input: []byte(`0`)}}
	first, err := adapter.Run(ctx, spec)
	require.NoError(t, err)
	require.Len(t, first.Waits, 2)
	var key string
	for _, w := range first.Waits {
		if strings.Contains(string(w.Info), "甲") {
			key = w.Key
		}
	}
	spec.ResumeInputs = map[string]string{key: `-1`}
	second, err := adapter.Run(ctx, spec)
	require.NoError(t, err)
	snap, err := compiled.Snapshot(ctx, "run")
	require.NoError(t, err)
	for i, w := range second.Waits {
		t.Logf("info=%s 适配器 rejected=%v reason=%q；图检查点 rejected=%v", w.Info, w.Rejected, w.Reason, snap.Interrupts[i].Rejected)
	}
	for _, w := range second.Waits {
		require.Equal(t, w.Key == key, w.Rejected)
	}
}
```

```text
info={"分支":"甲"} 适配器 rejected=true reason="金额必须为正数"；图检查点 rejected=true
info={"分支":"乙"} 适配器 rejected=true reason="validation_rejected"；图检查点 rejected=false
--- FAIL: TestHuntRejectOnlyAnswered (0.13s)
```

修复方向：有 `Interrupts` 时沿用检查点的标记，只在单一审批点的情形补标。

### management-sub-06 旧协议超过 64 轮输入时，提示被换成“依赖暂不可用”

- 严重度：P3
- 证据级别：已复现
- 位置：`management/mcpserver/server.go:189-191`、`toolError`（同文件 249 行起）
- 触发条件：旧协议 MCP 客户端在一次 `task_wait` 中连续回答超过 64 轮。
- 实际：返回“依赖暂不可用”。
- 预期：返回代码中写好的“人工输入轮数超限，请通过 task_get 查询并继续任务”。

原因：`toolError` 只匹配固定的几个错误值，新建的 `KindInvalidInput` 错误落入默认文案。

```go
// 旧协议超过 64 轮：应返回代码里写好的提示。
func TestHuntLegacyRounds(t *testing.T) {
	ctx := testContext(t)
	f := managementtest.NewFixture(t)
	se := f.ReadySession(t)
	var n atomic.Int32
	f.Factory.RunFunc = func(context.Context, mg.RunSpec) (mg.RunResult, error) {
		id := fmt.Sprintf("wait-%d", n.Add(1))
		return mg.RunResult{Outcome: "waiting", Waits: []mg.WaitPoint{{ID: id, Key: id, Kind: "input", Info: []byte(`{}`)}}}, nil
	}
	f.StartWorker(t)
	srv, err := mcpserver.New(f.Service, mcpserver.Config{Agents: []mcpserver.Agent{{ID: se.AgentID, Name: "assistant"}}, PollInterval: time.Millisecond, ActorFromRequest: func(context.Context, *mcp.CallToolRequest) (mg.Actor, error) { return f.Actor, nil }})
	require.NoError(t, err)
	h := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{JSONResponse: true}))
	defer h.Close()
	client, err := mcpremote.ConnectWithOptions(ctx, &mcp.StreamableClientTransport{Endpoint: h.URL}, &mcp.ClientOptions{ElicitationHandler: func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"input": `true`}}, nil
	}})
	require.NoError(t, err)
	defer client.Close()
	started := view(t, call(t, ctx, client, "assistant", map[string]any{"message_id": "开始", "input": true}).StructuredContent)
	res, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "task_wait", Arguments: map[string]any{"task_id": started.ID}})
	require.NoError(t, err)
	raw, _ := json.Marshal(res)
	t.Logf("%s", raw)
	require.Contains(t, string(raw), "人工输入轮数超限")
}
```

```text
{"content":[{"type":"text","text":"依赖暂不可用"}],"isError":true}
--- FAIL: TestHuntLegacyRounds (1.33s)
```

修复方向：为轮数超限定义专用错误值，并在 `toolError` 中映射。

### management-sub-07 创建版本返回的 Location 无法访问

- 严重度：P3
- 证据级别：已复现
- 位置：`management/httpapi/handler.go:209-211`、路由表 `:31`
- 触发条件：`POST /v1/agents/{id}/versions` 成功。
- 实际：`Location` 指向 `/v1/agents/{id}/versions/{版本 ID}`，GET 返回 404，因为没有这条路由。
- 预期：`Location` 指向可读取的资源，或不返回该响应头。

```go
// 201 的 Location 应能读取。
func TestHuntVersionLocation(t *testing.T) {
	ctx := testContext(t)
	f := managementtest.NewFixture(t)
	a, _ := f.Register(t)
	e := serve(t, ctx, f, a.ID)
	req, err := http.NewRequestWithContext(ctx, "POST", e.http.URL+"/v1/agents/"+a.ID+"/versions", http.NoBody)
	require.NoError(t, err)
	body := `{"version":"v2","runner_kind":"offline","implementation_version":"impl-v2","config":{}}`
	req, err = http.NewRequestWithContext(ctx, "POST", req.URL.String(), strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Idempotency-Key", "版本二")
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	res.Body.Close()
	require.Equal(t, 201, res.StatusCode)
	got, err := http.Get(e.http.URL + res.Header.Get("Location"))
	require.NoError(t, err)
	got.Body.Close()
	t.Logf("Location=%s GET=%d", res.Header.Get("Location"), got.StatusCode)
	require.Equal(t, 200, got.StatusCode)
}
```

```text
Location=/v1/agents/0523d1d4-.../versions/0523d1d4-...@v2 GET=404
--- FAIL: TestHuntVersionLocation (0.00s)
```

修复方向：增加单个版本的读取路由，或对该路由不写 `Location`。

### management-sub-08 发布校验放行了确定无法构建的修订

- 严重度：P3
- 证据级别：已复现；没有启动真实 Worker 观察重试
- 位置：`management/adapters/archived.go:76-131`（`validateRevision`）、`:179`
- 触发条件：修订的技能数超过 2000，或某个路径分量超过 255 字节。两者都符合 `revision` 包自身的限制。
- 实际：`Validate` 通过，`Build` 每次都失败，并包装成 `RetryableBuildError`，任务会按“可重试”等待。
- 预期：发布时拒绝这类修订。
- 与“已排除”的关系：测试约定普通校验失败可以重试，这一点不算错；问题在于发布校验没有拦住必定失败的修订。
- 修复方向：`validateRevision` 增加技能数与路径分量长度检查。
- 复现与输出：见 [revision.md](revision.md) 的“移交”。

## 存疑

无。

## 已排除

- 图循环回到同一审批节点会复用旧审批：执行键包含步次 `checkpoint.Next`（`workflow/durable.go:400`），每次到达都是新等待点。
- MCP 只处理 `Waits[0]` 会漏掉其他审批：每次决定后任务以剩余等待点重写 `Waits`，可逐个处理。
- 任务有多个审批时，第二个决定会永久阻塞：任务运行时该命令保持 `pending`，之后按同一纪元执行。
- `native_reconcile.go` 遇到同一执行键的轮次开始就清空记录，会丢未决操作：续跑沿用未结束的轮次，不重写开始事件（`builder/session_log.go:217` 起）。
- `archived.go` 把永久性校验错误也标为可重试：`archived_retry_test.go` 的 `TestArchivedRetryValidationBoundary` 明确约定普通校验失败可重试。
- 取消、启动、回复共用幂等键会冲突：幂等记录还包含操作类型和调用者。
- 恢复命令应用中途崩溃会丢输入：恢复时命令改回 `pending`，输入重新传入。
- A2A 并发重复取消互相冲突：已有 `TestA2AConcurrentCancelRequestsAllSucceed` 覆盖。
- memstore 的 CAS 不检查新修订号是否递增：接口没有这项约定，调用方都会自增。
- 原生 Agent 每次构建后未关闭会泄漏：`builder.ConfigurableAgent` 没有需要调用的 `Close` 或 `Shutdown`。
- A2A 拒绝带 charset 的 `text/plain`：指南只承诺 `text/plain`。读请求体失败统一返回 413：错误文案已说明包含读取失败。
- 审批信息默认不含参数：已知设计（G-21）。

## 移交

无。
