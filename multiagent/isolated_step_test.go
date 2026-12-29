package multiagent

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/durable"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
	"github.com/kart-io/goagent/workflow"
)

// seen 是隔离测试的状态：每一步追加它实际看到的委托链与允许的工具。
type seen struct {
	Chains  [][]string
	Allowed [][]string
	Scope   interfaces.AuthorityScope
	Answer  string
}

func cloneSeen(s seen) seen {
	s.Chains, s.Allowed = slices.Clone(s.Chains), slices.Clone(s.Allowed)
	return s
}

// observeAuthority 返回把上下文中的委托链与权限写进状态的 Step。
func observeAuthority(name string) Step[seen] {
	return Step[seen]{Name: name, Run: core.NewRunnableFunc(func(ctx context.Context, s seen) (seen, error) {
		p, _ := interfaces.PrincipalFrom(ctx)
		scope, _ := interfaces.AuthorityScopeFrom(ctx)
		s = cloneSeen(s)
		s.Chains = append(s.Chains, slices.Clone(p.DelegationChain))
		s.Allowed = append(s.Allowed, slices.Clone(scope.AllowedTools))
		return s, nil
	})}
}

func allow(names ...string) interfaces.AuthorityScope {
	return interfaces.AuthorityScope{AllowedTools: names}
}

func parentAuthority(t *testing.T, names ...string) context.Context {
	t.Helper()
	ctx, err := interfaces.BindAuthority(context.Background(), interfaces.Principal{Subject: "user"}, allow(names...))
	require.NoError(t, err)
	return ctx
}

func isolated[T any](t *testing.T, step Step[T], policy IsolationPolicy, scopeOf func(T) (interfaces.AuthorityScope, error)) Step[T] {
	t.Helper()
	out, err := IsolatedStep(step, policy, scopeOf)
	require.NoError(t, err)
	return out
}

func invokeGraph[T any](ctx context.Context, t *testing.T, g *workflow.Graph[T], err error, in T) (T, error) {
	t.Helper()
	require.NoError(t, err)
	run, err := g.Compile(ctx)
	require.NoError(t, err)
	return run.Invoke(ctx, in)
}

func TestIsolatedStepNarrowsAuthorityInEveryTopology(t *testing.T) {
	policyA, policyB := IsolationPolicy{RoleScope: allow("read", "write")}, IsolationPolicy{RoleScope: allow("read", "admin")}
	tests := map[string]struct {
		build       func(t *testing.T) (*workflow.Graph[seen], error)
		wantChains  [][]string
		wantAllowed [][]string
	}{
		"Sequential 中兄弟节点互不继承": {
			build: func(t *testing.T) (*workflow.Graph[seen], error) {
				return Sequential(workflow.Config{}, isolated(t, observeAuthority("a"), policyA, nil),
					isolated(t, observeAuthority("b"), policyB, nil), observeAuthority("plain"))
			},
			wantChains:  [][]string{{"a"}, {"b"}, nil},
			wantAllowed: [][]string{{"read", "write"}, {"read"}, {"read", "write", "search"}},
		},
		"Loop 重复访问不累积委托链": {
			build: func(t *testing.T) (*workflow.Graph[seen], error) {
				return Loop(workflow.Config{}, LoopConfig[seen]{
					Steps:         []Step[seen]{isolated(t, observeAuthority("a"), policyA, nil)},
					Until:         func(_ context.Context, s seen) (bool, error) { return len(s.Chains) == 2, nil },
					MaxIterations: 2,
				})
			},
			wantChains:  [][]string{{"a"}, {"a"}},
			wantAllowed: [][]string{{"read", "write"}, {"read", "write"}},
		},
		"RouterSupervisor 的主管与成员互不继承": {
			build: func(t *testing.T) (*workflow.Graph[seen], error) {
				route := []string{"a", "plain", constants.MultiagentFinish}
				return RouterSupervisor(workflow.Config{}, RouterConfig[seen]{
					Supervisor: isolated(t, observeAuthority("sup"), policyB, nil),
					Members:    []Step[seen]{isolated(t, observeAuthority("a"), policyA, nil), observeAuthority("plain")},
					Next:       func(_ context.Context, s seen) (string, error) { return route[len(s.Chains)/2], nil },
					MaxRounds:  3,
				})
			},
			wantChains:  [][]string{{"sup"}, {"a"}, {"sup"}, nil, {"sup"}},
			wantAllowed: [][]string{{"read"}, {"read", "write"}, {"read"}, {"read", "write", "search"}, {"read"}},
		},
		"ParallelStep 分别包装各分支": {
			build: func(t *testing.T) (*workflow.Graph[seen], error) {
				group, err := ParallelStep("group", ParallelConfig[seen]{
					Steps: []Step[seen]{isolated(t, observeAuthority("a"), policyA, nil), isolated(t, observeAuthority("b"), policyB, nil)},
					Clone: cloneSeen,
					Merge: func(_ context.Context, base seen, results []workflow.BranchResult[seen]) (seen, error) {
						for _, r := range results {
							base.Chains = append(base.Chains, r.Value.Chains...)
							base.Allowed = append(base.Allowed, r.Value.Allowed...)
						}
						return base, nil
					},
				})
				require.NoError(t, err)
				return Sequential(workflow.Config{}, group)
			},
			wantChains:  [][]string{{"a"}, {"b"}},
			wantAllowed: [][]string{{"read", "write"}, {"read"}},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			g, err := tt.build(t)
			out, err := invokeGraph(parentAuthority(t, "read", "write", "search"), t, g, err, seen{})
			require.NoError(t, err)
			require.Equal(t, tt.wantChains, out.Chains)
			require.Equal(t, tt.wantAllowed, out.Allowed)
		})
	}
}

func TestIsolatedStepScopeOf(t *testing.T) {
	fromState := func(s seen) (interfaces.AuthorityScope, error) { return s.Scope, nil }
	tests := map[string]struct {
		delegated interfaces.AuthorityScope
		want      []string
	}{
		"状态进一步收窄":    {delegated: allow("read"), want: []string{"read"}},
		"状态不能放宽角色范围": {delegated: allow("read", "admin"), want: []string{"read"}},
		"空范围不额外限制":   {want: []string{"read", "write"}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			step := isolated(t, observeAuthority("a"), IsolationPolicy{RoleScope: allow("read", "write")}, fromState)
			g, err := Sequential(workflow.Config{}, step)
			out, err := invokeGraph(parentAuthority(t, "read", "write", "admin"), t, g, err, seen{Scope: tt.delegated})
			require.NoError(t, err)
			require.Equal(t, [][]string{tt.want}, out.Allowed)
		})
	}

	t.Run("返回错误时节点不执行也不建环境", func(t *testing.T) {
		ran, scopeErr := false, errors.New("范围无效")
		step := isolated(t, Step[seen]{Name: "a", Run: core.NewRunnableFunc(func(_ context.Context, s seen) (seen, error) { ran = true; return s, nil })},
			IsolationPolicy{IsolateEnv: func(ctx context.Context) (context.Context, func(context.Context) error, error) {
				ran = true
				return ctx, nil, nil
			}},
			func(seen) (interfaces.AuthorityScope, error) { return interfaces.AuthorityScope{}, scopeErr })
		g, err := Sequential(workflow.Config{}, step)
		_, err = invokeGraph(context.Background(), t, g, err, seen{})
		require.ErrorIs(t, err, scopeErr)
		require.ErrorContains(t, err, `node "a"`)
		require.False(t, ran)
	})
}

func TestIsolatedStepCopiesRoleScope(t *testing.T) {
	names := []string{"read"}
	step := isolated(t, observeAuthority("a"), IsolationPolicy{RoleScope: allow(names...)}, nil)
	names[0] = "admin"
	g, err := Sequential(workflow.Config{}, step)
	out, err := invokeGraph(parentAuthority(t, "read", "admin"), t, g, err, seen{})
	require.NoError(t, err)
	require.Equal(t, [][]string{{"read"}}, out.Allowed)
}

func TestIsolatedStepValidation(t *testing.T) {
	group, err := ParallelStep("group", ParallelConfig[record]{
		Steps: []Step[record]{mark("a")}, Clone: cloneRecord,
		Merge: func(_ context.Context, r record, _ []workflow.BranchResult[record]) (record, error) { return r, nil },
	})
	require.NoError(t, err)
	for name, step := range map[string]Step[record]{
		"ParallelStep": group,
		"名称无效":         {Name: " a", Run: mark("a").Run},
		"缺少 Run":       {Name: "a"},
	} {
		_, err := IsolatedStep(step, IsolationPolicy{}, nil)
		require.Equal(t, agentErrors.KindInvalidConfig, agentErrors.KindOf(err), name)
	}
}

func TestIsolatedStepKeepsMetaAndStreamMode(t *testing.T) {
	meta := StepMeta{Role: "reviewer", Owner: "风控", Acceptance: "零阻断问题"}
	run := core.NewStreamRunnable(core.StreamModeTokens, func(_ context.Context, r record, emit func(core.StreamChunk[record]) error) error {
		return emit(core.StreamChunk[record]{Done: true, Data: r})
	})
	step := isolated(t, Step[record]{Name: "review", Run: run}.WithMeta(meta), IsolationPolicy{}, nil)
	require.Equal(t, "review", step.Name)
	require.Equal(t, meta, step.Meta)
	require.Equal(t, core.StreamModeTokens, step.Run.(core.StreamCapability).StreamMode())
}

// trace 记录隔离环境与节点的先后顺序；节点流关闭后清理才会执行，因此无需加锁。
type trace struct{ events []string }

// record 记录清理事件；清理必须拿到未取消的上下文，否则事件名不同，断言会失败。
func (tr *trace) record(ctx context.Context, event string) {
	if ctx.Err() != nil {
		event += "（上下文已取消）"
	}
	tr.events = append(tr.events, event)
}

func (tr *trace) policy(cleanupErr error) IsolationPolicy {
	return IsolationPolicy{
		IsolateEnv: func(ctx context.Context) (context.Context, func(context.Context) error, error) {
			tr.events = append(tr.events, "建环境")
			return ctx, func(ctx context.Context) error {
				tr.record(ctx, "拆环境")
				return cleanupErr
			}, nil
		},
		RevokeGrants: func(ctx context.Context) error {
			tr.record(ctx, "吊销")
			return nil
		},
	}
}

func TestIsolatedStepCleansUpAfterStreamCloses(t *testing.T) {
	errNode, errCleanup := errors.New("节点失败"), errors.New("清理失败")
	type emitFunc = func(core.StreamChunk[record]) error
	done := func(emit emitFunc) error { return emit(core.StreamChunk[record]{Done: true}) }
	tests := map[string]struct {
		body       func(ctx context.Context, cancel func(), emit emitFunc) error
		cleanupErr error
		wantIs     []error
		wantPanic  bool
	}{
		"成功":        {body: func(_ context.Context, _ func(), emit emitFunc) error { return done(emit) }},
		"节点失败":      {body: func(context.Context, func(), emitFunc) error { return errNode }, wantIs: []error{errNode}},
		"节点与清理都失败":  {body: func(context.Context, func(), emitFunc) error { return errNode }, cleanupErr: errCleanup, wantIs: []error{errNode, errCleanup}},
		"清理失败不报告成功": {body: func(_ context.Context, _ func(), emit emitFunc) error { return done(emit) }, cleanupErr: errCleanup, wantIs: []error{errCleanup}},
		"节点 panic":  {body: func(context.Context, func(), emitFunc) error { panic("boom") }, wantPanic: true},
		"调用方取消": {
			body: func(ctx context.Context, cancel func(), _ emitFunc) error {
				cancel()
				<-ctx.Done()
				return ctx.Err()
			},
			wantIs: []error{context.Canceled},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var tr trace
			run := core.NewStreamRunnable(core.StreamModeSteps, func(ctx context.Context, _ record, emit func(core.StreamChunk[record]) error) error {
				defer func() {
					time.Sleep(10 * time.Millisecond) // 放大“流未关闭就清理”的窗口
					tr.events = append(tr.events, "节点退出")
				}()
				return tt.body(ctx, cancel, emit)
			})
			step := isolated(t, Step[record]{Name: "a", Run: run}, tr.policy(tt.cleanupErr), nil)
			g, err := Sequential(workflow.Config{}, step)
			_, err = invokeGraph(ctx, t, g, err, record{})
			switch {
			case tt.wantPanic:
				var panicErr *agentErrors.PanicError
				require.ErrorAs(t, err, &panicErr)
			case tt.wantIs == nil:
				require.NoError(t, err)
			default:
				for _, want := range tt.wantIs {
					require.ErrorIs(t, err, want)
				}
			}
			require.Equal(t, []string{"建环境", "节点退出", "吊销", "拆环境"}, tr.events)
		})
	}
}

// errorThenBlock 报错后等到取消，再多发一块才退出；包装必须取消它，并读完流再清理。
type errorThenBlock struct {
	core.Runnable[record, record]
	err error
	tr  *trace
}

func (r errorThenBlock) Stream(ctx context.Context, _ record) (<-chan core.StreamChunk[record], error) {
	out := make(chan core.StreamChunk[record])
	go func() {
		defer close(out)
		out <- core.StreamChunk[record]{Error: r.err}
		<-ctx.Done()
		out <- core.StreamChunk[record]{}
		time.Sleep(10 * time.Millisecond)
		r.tr.events = append(r.tr.events, "节点退出")
	}()
	return out, nil
}

func TestIsolatedStepCancelsNodeAfterErrorChunk(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	nodeErr := errors.New("节点失败")
	var tr trace
	step := isolated(t, Step[record]{Name: "a", Run: errorThenBlock{err: nodeErr, tr: &tr}}, tr.policy(nil), nil)
	g, err := Sequential(workflow.Config{}, step)
	_, err = invokeGraph(ctx, t, g, err, record{})
	require.ErrorIs(t, err, nodeErr)
	require.NoError(t, ctx.Err(), "不应等到外层超时才结束")
	require.Equal(t, []string{"建环境", "节点退出", "吊销", "拆环境"}, tr.events)
}

func TestIsolatedStepForwardsIntermediateChunks(t *testing.T) {
	run := core.NewStreamRunnable(core.StreamModeSteps, func(_ context.Context, r record, emit func(core.StreamChunk[record]) error) error {
		return errors.Join(emit(core.StreamChunk[record]{Data: record{N: 1}}), emit(core.StreamChunk[record]{Data: record{N: 2}, Done: true}))
	})
	step := isolated(t, Step[record]{Name: "a", Run: run}, IsolationPolicy{}, nil)
	chunks, err := step.Run.Stream(context.Background(), record{})
	require.NoError(t, err)
	var got []int
	for c := range chunks {
		require.NoError(t, c.Error)
		got = append(got, c.Data.N)
	}
	require.Equal(t, []int{1, 2}, got)
}

func TestIsolatedStepDurableWaitRebuildsEnv(t *testing.T) {
	e := newEnv(t, "isolated-wait")
	var tr trace
	var keys []string
	policy := tr.policy(nil)
	build := policy.IsolateEnv
	policy.IsolateEnv = func(ctx context.Context) (context.Context, func(context.Context) error, error) {
		keys = append(keys, workflow.DurableKey(ctx))
		return build(ctx)
	}
	policy.RoleScope = allow("read")
	ask := Step[seen]{Name: "ask", Run: core.NewRunnableFunc(func(ctx context.Context, s seen) (seen, error) {
		scope, _ := interfaces.AuthorityScopeFrom(ctx)
		s.Allowed = append(slices.Clone(s.Allowed), scope.AllowedTools)
		answer, err := durable.Await(ctx, durable.WaitToken[string]("answer"), json.RawMessage(`{"question":"继续？"}`), func(string) error { return nil })
		if err != nil {
			return s, err
		}
		s.Answer = answer
		return s, nil
	})}
	newGraph := func() *workflow.DurableGraph[seen] {
		g, err := Sequential(workflow.Config{}, isolated(t, ask, policy, nil))
		require.NoError(t, err)
		return compile(t, e, g, "v1")
	}
	snap, err := newGraph().Run(e.ctx(), e.id, seen{}, "")
	require.ErrorIs(t, err, durable.ErrApprovalRequired)
	require.Len(t, snap.Interrupts, 1)
	cycle := []string{"建环境", "吊销", "拆环境"}
	require.Equal(t, cycle, tr.events, "暂停时也要吊销并拆除环境")

	e.restart()
	snap, err = newGraph().Resume(e.ctx(), e.id, workflow.ResumeRequest{Key: snap.Interrupts[0].Key, Input: json.RawMessage(`"可以"`)})
	require.NoError(t, err)
	require.True(t, snap.Done)
	require.Equal(t, "可以", snap.State.Answer)
	require.Equal(t, [][]string{{"read"}}, snap.State.Allowed)
	require.Equal(t, slices.Concat(cycle, cycle), tr.events)
	require.NotEmpty(t, keys[0])
	require.Equal(t, keys[0], keys[1], "同一次节点访问的执行键不变，可用来做幂等")
}

func TestIsolatedStepDurableWaitWithCleanupError(t *testing.T) {
	e := newEnv(t, "isolated-wait-cleanup")
	cleanupErr := errors.New("吊销失败")
	revoke := func(context.Context) error { return cleanupErr }
	ask := Step[seen]{Name: "ask", Run: core.NewRunnableFunc(func(ctx context.Context, s seen) (seen, error) {
		_, err := durable.Await(ctx, durable.WaitToken[string]("answer"), json.RawMessage(`{}`), func(string) error { return nil })
		return s, err
	})}
	step := isolated(t, ask, IsolationPolicy{RevokeGrants: func(ctx context.Context) error { return revoke(ctx) }}, nil)
	g, err := Sequential(workflow.Config{}, step)
	require.NoError(t, err)
	d := compile(t, e, g, "v1")
	_, err = d.Run(e.ctx(), e.id, seen{}, "")
	require.ErrorIs(t, err, cleanupErr, "清理失败不能被暂停掩盖")

	revoke = func(context.Context) error { return nil }
	snap, err := d.Run(e.ctx(), e.id, seen{}, "")
	require.ErrorIs(t, err, durable.ErrApprovalRequired)
	require.Len(t, snap.Interrupts, 1, "清理恢复后用同一运行 ID 重跑即可回到暂停")
}

// toolGrant 是按工具名匹配的会话授权。
type toolGrant struct{ tool string }

func (g toolGrant) Matches(c *tools.Call) bool { return c.Tool == g.tool }
func (g toolGrant) Describe() string           { return "允许 " + g.tool }

// 叠加的 IsolatedStep 吊销授权时须带上节点名，否则会连同父级与兄弟节点的会话授权一起撤销。
func TestIsolatedStepStackedRevocationKeepsParentGrants(t *testing.T) {
	var asked, deployed atomic.Int32
	pipe := &tools.Pipeline{
		Pre: []tools.PreRule{{Spec: tools.HookSpec{Name: "确认部署"}, Hook: func(_ context.Context, c *tools.Call) (tools.PreDecision, error) {
			return tools.PreDecision{Kind: tools.PreAsk, Feedback: "确认部署", Grant: toolGrant{c.Tool}}, nil
		}}},
		Approver: tools.ApproverFunc(func(context.Context, tools.ApprovalRequest) (tools.ApprovalResult, error) {
			asked.Add(1)
			return tools.ApprovalResult{Outcome: tools.ApprovalAllowedSession}, nil
		}),
	}
	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(countingTool(t, "deploy", "已部署", &deployed)))
	d, err := tools.NewDispatcher(reg, tools.DispatchConfig{Pipeline: pipe})
	require.NoError(t, err)

	var revoked, ran [][]string
	chain := func(ctx context.Context) []string {
		p, _ := interfaces.PrincipalFrom(ctx)
		return p.DelegationChain
	}
	node := Step[record]{Name: "analyst", Run: core.NewRunnableFunc(func(ctx context.Context, r record) (record, error) {
		ran = append(ran, chain(ctx))
		return r, nil
	})}
	step := isolated(t, isolated(t, node, IsolationPolicy{}, nil), IsolationPolicy{RevokeGrants: func(ctx context.Context) error {
		revoked = append(revoked, chain(ctx))
		return pipe.RevokeGrants(ctx, "客户会话")
	}}, nil)

	ctx, err := interfaces.BindAuthority(tools.WithSessionID(context.Background(), "客户会话"), interfaces.Principal{TenantID: "华东", Subject: "张伟"}, interfaces.AuthorityScope{})
	require.NoError(t, err)
	deploy := func() {
		_, err := d.Tools()[0].Invoke(ctx, &interfaces.ToolInput{Args: map[string]any{}})
		require.NoError(t, err)
	}
	deploy()
	g, err := Sequential(workflow.Config{}, step)
	_, err = invokeGraph(ctx, t, g, err, record{})
	require.NoError(t, err)
	deploy()
	require.Equal(t, [][]string{{"analyst"}}, ran, "委托链不应重复追加")
	require.Equal(t, [][]string{{"analyst"}}, revoked)
	require.EqualValues(t, 1, asked.Load(), "父级的会话授权被节点清理撤销")
}

// 节点执行完才收到取消时，隔离包装不能丢掉结果，否则持久图恢复时会重复执行副作用。
func TestIsolatedStepKeepsResultOnLateCancel(t *testing.T) {
	charge := func(charges *atomic.Int32, onFirst func(context.Context)) Step[int] {
		return isolated(t, Step[int]{Name: "扣款", Run: core.NewRunnableFunc(func(ctx context.Context, n int) (int, error) {
			if charges.Add(1) == 1 {
				onFirst(ctx)
			}
			return n + 1, nil
		})}, IsolationPolicy{}, nil)
	}
	parallel := func(steps ...Step[int]) Step[int] {
		p, err := ParallelStep("并行处理", ParallelConfig[int]{Steps: steps, Clone: func(n int) int { return n },
			Merge: func(_ context.Context, _ int, r []workflow.BranchResult[int]) (int, error) { return r[0].Value, nil }})
		require.NoError(t, err)
		return p
	}
	compile := func(step Step[int]) *workflow.DurableGraph[int] {
		g, err := Sequential(workflow.Config{MaxConcurrency: 2}, step)
		require.NoError(t, err)
		store, err := durable.NewFileStore(t.TempDir())
		require.NoError(t, err)
		d, err := g.CompileDurable(t.Context(), workflow.DurableConfig{Version: "v1", Store: store})
		require.NoError(t, err)
		return d
	}
	resume := func(t *testing.T, d *workflow.DurableGraph[int], charges *atomic.Int32) {
		snap, err := d.Run(context.Background(), "订单-1", 0, "")
		require.NoError(t, err)
		require.Equal(t, 1, snap.State)
		require.EqualValues(t, 1, charges.Load(), "已完成的扣款被重复执行")
	}

	for name, wrap := range map[string]func(Step[int]) Step[int]{
		"顺序节点": func(s Step[int]) Step[int] { return s },
		"并行分支": func(s Step[int]) Step[int] { return parallel(s) },
	} {
		t.Run("调用方取消/"+name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var charges atomic.Int32
			d := compile(wrap(charge(&charges, func(context.Context) { cancel() })))
			_, _ = d.Run(ctx, "订单-1", 0, "")
			resume(t, d, &charges)
		})
	}

	t.Run("兄弟分支失败", func(t *testing.T) {
		var charges, checks atomic.Int32
		started := make(chan struct{})
		stock := Step[int]{Name: "查库存", Run: core.NewRunnableFunc(func(_ context.Context, n int) (int, error) {
			if checks.Add(1) == 1 {
				<-started
				return n, errors.New("库存服务暂不可用")
			}
			return n, nil
		})}
		d := compile(parallel(charge(&charges, func(ctx context.Context) { close(started); <-ctx.Done() }), stock))
		_, err := d.Run(context.Background(), "订单-1", 0, "")
		require.ErrorContains(t, err, "库存服务暂不可用")
		resume(t, d, &charges)
	})
}

// Agent 会话已经完成后才取消时，持久图保存该节点的结果，恢复时不重复调用。
func TestAgentStepKeepsResultOnLateCancel(t *testing.T) {
	for _, intermediate := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		var calls atomic.Int32
		factory := func(context.Context) (tools.OwnedRunnable[any, *builder.AgentOutput], error) {
			return tools.OwnedRunnable[any, *builder.AgentOutput]{
				Runnable: core.NewStreamRunnable(core.StreamModeSteps, func(_ context.Context, _ any, emit func(core.StreamChunk[*builder.AgentOutput]) error) error {
					calls.Add(1)
					cancel()
					if intermediate {
						_ = emit(core.StreamChunk[*builder.AgentOutput]{Event: &core.StreamEvent{Type: "usage"}})
					}
					return emit(core.StreamChunk[*builder.AgentOutput]{Data: &builder.AgentOutput{Result: "退款已受理"}, Done: true})
				}),
				Close: func(context.Context) error { return nil },
			}, nil
		}
		step, err := AgentStep("退款", factory, IsolationPolicy{}, askText, keepAnswer)
		require.NoError(t, err)
		g, err := Sequential(workflow.Config{}, step)
		require.NoError(t, err)
		store, err := durable.NewFileStore(t.TempDir())
		require.NoError(t, err)
		d, err := g.CompileDurable(t.Context(), workflow.DurableConfig{Version: "v1", Store: store})
		require.NoError(t, err)
		_, err = d.Run(ctx, "订单-1", ticket{Text: "申请退款"}, "")
		require.ErrorIs(t, err, context.Canceled)
		snap, err := d.Run(context.Background(), "订单-1", ticket{Text: "申请退款"}, "")
		require.NoError(t, err)
		require.Equal(t, "退款已受理", snap.State.Answer)
		require.EqualValues(t, 1, calls.Load(), "已完成的会话被重复执行")
	}
}

// 调用方取消后不再读取时，Stream 仍要结束并留下最终块，不能泄漏 goroutine。
func TestIsolatedStepStreamFinishesWithoutReader(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	step := isolated(t, Step[int]{Name: "汇总", Run: core.NewStreamRunnable(core.StreamModeSteps, func(_ context.Context, n int, emit func(core.StreamChunk[int]) error) error {
		for {
			if err := emit(core.StreamChunk[int]{Data: n, Event: &core.StreamEvent{Type: "进度"}}); err != nil {
				return err
			}
		}
	})}, IsolationPolicy{}, nil)
	chunks, err := step.Run.Stream(ctx, 1)
	require.NoError(t, err)
	time.Sleep(10 * time.Millisecond)
	cancel()
	require.Eventually(t, func() bool {
		var last core.StreamChunk[int]
		for chunk := range chunks {
			last = chunk
		}
		return last.Done && errors.Is(last.Error, context.Canceled)
	}, 5*time.Second, time.Millisecond)
}
