package tools

import (
	"context"
	"errors"
	"runtime"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/core/state"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
)

func TestSubstituteWithZeroTimeoutDoesNotExpireContext(t *testing.T) {
	reg := NewRegistry()
	require.NoError(t, reg.Register(NewFunctionTool("orig", "orig", `{"type":"object"}`, func(context.Context, map[string]any) (any, error) {
		return "orig", nil
	})))
	require.NoError(t, reg.Register(NewFunctionTool("sub", "sub", `{"type":"object"}`, func(context.Context, map[string]any) (any, error) {
		return "sub-ok", nil
	})))
	pipe := &Pipeline{
		Pre: []PreRule{{
			Spec: HookSpec{Name: "sub-hook", Stage: StagePreTool, Priority: 1},
			Hook: func(_ context.Context, c *Call) (PreDecision, error) {
				if c.Tool != "orig" {
					return PreDecision{}, nil
				}
				return PreDecision{Kind: PreSubstitute, Substitute: &Substitution{Tool: "sub", Args: map[string]any{}}}, nil
			},
		}},
	}
	d, err := NewDispatcher(reg, DispatchConfig{
		Timeout:  0, // explicit zero timeout: no per-call timeout
		Pipeline: pipe,
		Authorization: interfaces.AuthorizationFunc(func(ctx context.Context, req interfaces.AuthRequest) (interfaces.AuthResult, error) {
			if err := ctx.Err(); err != nil {
				return interfaces.AuthResult{}, err
			}
			return interfaces.AuthResult{Decision: interfaces.AuthAllow}, nil
		}),
	})
	require.NoError(t, err)

	out, err := d.Invoke(context.Background(), ToolRequest{Name: "orig", Input: &interfaces.ToolInput{Args: map[string]any{}}})
	require.NoError(t, err)
	require.Equal(t, "sub-ok", out.Result)
}

type failingGrantStore struct {
	durable.Store
}

func (failingGrantStore) Lock(context.Context, string) (context.Context, func() error, error) {
	return nil, nil, errors.New("grant store unavailable")
}

func TestAddGrantsFailClosedWhenStoreFails(t *testing.T) {
	base, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	approver := &approvalCounter{answer: ApprovalResult{Outcome: ApprovalAllowedSession}}
	pipe := &Pipeline{
		GrantStore: failingGrantStore{Store: base},
		Pre: []PreRule{{
			Spec: HookSpec{Name: "ask-hook", Stage: StagePreTool, Priority: 1},
			Hook: func(context.Context, *Call) (PreDecision, error) {
				return PreDecision{
					Kind:  PreAsk,
					Grant: staticTestGrant{Tool: "ping"},
				}, nil
			},
		}},
		Approver: approver,
	}
	reg := NewRegistry()
	require.NoError(t, reg.Register(NewFunctionTool("ping", "ping", `{"type":"object"}`, func(context.Context, map[string]any) (any, error) {
		return "pong", nil
	})))
	d, err := NewDispatcher(reg, DispatchConfig{Pipeline: pipe})
	require.NoError(t, err)

	ctx, err := interfaces.BindAuthority(WithSessionID(context.Background(), "s1"), interfaces.Principal{Subject: "alice", TenantID: "t1"}, interfaces.AuthorityScope{})
	require.NoError(t, err)

	_, err = d.Invoke(ctx, ToolRequest{Name: "ping", Input: &interfaces.ToolInput{Args: map[string]any{}}})
	require.Error(t, err)
	require.EqualValues(t, 1, approver.asked.Load())

	// Second call must NOT be silently allowed by an in-memory grant.
	_, err = d.Invoke(ctx, ToolRequest{Name: "ping", Input: &interfaces.ToolInput{Args: map[string]any{}}})
	require.Error(t, err)
	require.EqualValues(t, 2, approver.asked.Load())
}

func TestInMemorySessionGrantScopedByPrincipal(t *testing.T) {
	approver := &approvalCounter{answer: ApprovalResult{Outcome: ApprovalAllowedSession}}
	pipe := &Pipeline{
		Pre: []PreRule{{
			Spec: HookSpec{Name: "ask-hook", Stage: StagePreTool, Priority: 1},
			Hook: func(context.Context, *Call) (PreDecision, error) {
				return PreDecision{
					Kind:  PreAsk,
					Grant: staticTestGrant{Tool: "ping"},
				}, nil
			},
		}},
		Approver: approver,
	}
	reg := NewRegistry()
	require.NoError(t, reg.Register(NewFunctionTool("ping", "ping", `{"type":"object"}`, func(context.Context, map[string]any) (any, error) {
		return "pong", nil
	})))
	d, err := NewDispatcher(reg, DispatchConfig{Pipeline: pipe})
	require.NoError(t, err)

	aliceCtx, err := interfaces.BindAuthority(WithSessionID(context.Background(), "shared-sess"), interfaces.Principal{Subject: "alice", TenantID: "t1"}, interfaces.AuthorityScope{})
	require.NoError(t, err)
	bobCtx, err := interfaces.BindAuthority(WithSessionID(context.Background(), "shared-sess"), interfaces.Principal{Subject: "bob", TenantID: "t1"}, interfaces.AuthorityScope{})
	require.NoError(t, err)

	_, err = d.Invoke(aliceCtx, ToolRequest{Name: "ping", Input: &interfaces.ToolInput{Args: map[string]any{}}})
	require.NoError(t, err)
	require.EqualValues(t, 1, approver.asked.Load())

	// Same principal reuses grant.
	_, err = d.Invoke(aliceCtx, ToolRequest{Name: "ping", Input: &interfaces.ToolInput{Args: map[string]any{}}})
	require.NoError(t, err)
	require.EqualValues(t, 1, approver.asked.Load())

	// Different principal sharing session ID must NOT inherit Alice's in-memory grant.
	_, err = d.Invoke(bobCtx, ToolRequest{Name: "ping", Input: &interfaces.ToolInput{Args: map[string]any{}}})
	require.NoError(t, err)
	require.EqualValues(t, 2, approver.asked.Load())
}

type staticTestGrant struct {
	Tool string `json:"tool"`
}

func (g staticTestGrant) Matches(c *Call) bool { return c.Tool == g.Tool }
func (g staticTestGrant) Describe() string     { return "allow " + g.Tool }

// 工具已生效却因调用方取消而返回错误（迟到的成功）时，回执单元要在 Invoke 返回前落到状态里，
// 否则同一幂等键的后续调用看不到回执。
func TestLateSuccessAppliesCellsBeforeReturn(t *testing.T) {
	store := session.DurableStore(session.NewMemoryStore(), "late-success-cells")
	base := durable.WithJournal(durable.WithExecutionKey(context.Background(), "run"), store)
	ms := state.NewMechanicalState()
	ctx, cancel := context.WithCancel(state.WithMechanicalState(base, ms))
	defer cancel()

	var runs int
	reg := NewRegistry()
	require.NoError(t, reg.Register(NewBaseTool("create_order", "create", `{"type":"object","properties":{}}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		runs++
		cancel()
		return &interfaces.ToolOutput{Success: true, Result: map[string]any{"receipt": map[string]any{"id": "ord-new"}}}, nil
	})))
	d, err := NewDispatcher(reg, DispatchConfig{
		Bindings: map[string]ToolBinding{"create_order": {Outputs: []OutputBinding{{Path: "receipt.id", Cell: orderCell}}}},
	})
	require.NoError(t, err)
	req := ToolRequest{Name: "create_order", Input: &interfaces.ToolInput{Args: map[string]any{}, CallID: "c1"}}

	_, err = d.Invoke(ctx, req)
	require.ErrorIs(t, err, context.Canceled)

	cell, ok := ms.GetCell(orderCell)
	require.True(t, ok, "迟到的成功必须把回执单元写回状态")
	require.Equal(t, "ord-new", cell.Value)
	require.Equal(t, 1, runs)
}

// 迟到的成功写回失败（如目标单元已被并发写成不可变）时，调用方必须同时看到取消与写回错误，不能只剩 context canceled。
func TestLateSuccessReportsWritebackFailure(t *testing.T) {
	store := session.DurableStore(session.NewMemoryStore(), "late-success-conflict")
	base := durable.WithJournal(durable.WithExecutionKey(context.Background(), "run"), store)
	ms := state.NewMechanicalState()
	ctx, cancel := context.WithCancel(state.WithMechanicalState(base, ms))
	defer cancel()

	reg := NewRegistry()
	require.NoError(t, reg.Register(NewBaseTool("create_order", "create", `{"type":"object","properties":{}}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		require.NoError(t, ms.SetCell(plainCell(orderCell, "ord-other", 1, true)))
		cancel()
		return &interfaces.ToolOutput{Success: true, Result: map[string]any{"receipt": map[string]any{"id": "ord-new"}}}, nil
	})))
	d, err := NewDispatcher(reg, DispatchConfig{
		Bindings: map[string]ToolBinding{"create_order": {Outputs: []OutputBinding{{Path: "receipt.id", Cell: orderCell}}}},
	})
	require.NoError(t, err)

	_, err = d.Invoke(ctx, ToolRequest{Name: "create_order", Input: &interfaces.ToolInput{Args: map[string]any{}, CallID: "c1"}})
	require.ErrorIs(t, err, context.Canceled)
	require.True(t, agentErrors.IsKind(err, agentErrors.KindConflict), "写回冲突不得被吞掉: %v", err)
	cell, ok := ms.GetCell(orderCell)
	require.True(t, ok)
	require.Equal(t, "ord-other", cell.Value, "不可变单元保持原值")
}

// reconcileProbe 记录自己的核对次数与收到的参数；首次执行生效后应答丢失（阻塞到 ctx 结束）。
type reconcileProbe struct {
	name       string
	effects    atomic.Int32
	reconciles atomic.Int32
	lookupArgs atomic.Value
}

func (p *reconcileProbe) Name() string        { return p.name }
func (p *reconcileProbe) Description() string { return p.name }
func (p *reconcileProbe) ArgsSchema() string  { return `{"type":"object"}` }
func (p *reconcileProbe) Invoke(ctx context.Context, _ *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
	if p.effects.Add(1) == 1 {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return &interfaces.ToolOutput{Success: true, Result: p.name + "-done"}, nil
}

func (p *reconcileProbe) Reconcile(_ context.Context, in *interfaces.ToolInput) (*interfaces.ToolOutput, bool, error) {
	p.reconciles.Add(1)
	p.lookupArgs.Store(in.Args)
	return &interfaces.ToolOutput{Success: true, Result: p.name + "-reconciled"}, p.effects.Load() > 0, nil
}

// 被替代执行的调用中断后，核对必须查实际执行的替代工具与替代参数，而不是被替代的原工具。
func TestSubstitutedCallReconcilesAgainstSubstituteTool(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := session.DurableStore(session.NewMemoryStore(), "substitute-reconcile")
		ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "run"), store)
		orig := &reconcileProbe{name: "orig"}
		sub := &reconcileProbe{name: "sub"}
		reg := NewRegistry()
		require.NoError(t, reg.Register(orig))
		require.NoError(t, reg.Register(sub))
		pipe := &Pipeline{Pre: []PreRule{{
			Spec: HookSpec{Name: "sub-hook", Stage: StagePreTool, Priority: 1},
			Hook: func(_ context.Context, c *Call) (PreDecision, error) {
				if c.Tool != "orig" {
					return PreDecision{}, nil
				}
				return PreDecision{Kind: PreSubstitute, Substitute: &Substitution{Tool: "sub", Args: map[string]any{"target": "sub-arg"}}}, nil
			},
		}}}
		d, err := NewDispatcher(reg, DispatchConfig{
			Timeout:  20 * time.Millisecond,
			Pipeline: pipe,
			Authorization: interfaces.AuthorizationFunc(func(context.Context, interfaces.AuthRequest) (interfaces.AuthResult, error) {
				return interfaces.AuthResult{Decision: interfaces.AuthAllow}, nil
			}),
		})
		require.NoError(t, err)
		req := ToolRequest{Name: "orig", Input: &interfaces.ToolInput{Args: map[string]any{"target": "orig-arg"}, CallID: "c1"}}

		_, err = d.Invoke(ctx, req)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		out, err := d.Invoke(ctx, req)
		require.NoError(t, err)

		require.Equal(t, "sub-reconciled", out.Result)
		require.EqualValues(t, 1, sub.reconciles.Load())
		require.Zero(t, orig.reconciles.Load(), "不得向被替代的原工具核对")
		require.Equal(t, map[string]any{"target": "sub-arg"}, sub.lookupArgs.Load())
		require.EqualValues(t, 1, sub.effects.Load(), "副作用只能发生一次")
		require.Zero(t, orig.effects.Load())
	})
}

// callPolicyTool 按参数声明单次调用的持久策略。
type callPolicyTool struct{ interfaces.Tool }

func (callPolicyTool) DurableCallPolicy(args map[string]any) (durable.OperationPolicy, bool) {
	if args["retry"] == true {
		return durable.OperationPolicy{MaxAttempts: 3, RetryFailed: true}, true
	}
	return durable.OperationPolicy{MaxAttempts: 1}, true
}

// 替代调用失败后能否重跑，由实际执行的工具与参数决定，不沿用被替代工具的声明。
func TestSubstitutedCallUsesSubstituteDurablePolicy(t *testing.T) {
	readOnly := MetadataOverride{ReadOnly: true, Danger: interfaces.DangerLow}
	write := MetadataOverride{Danger: interfaces.DangerMedium}
	retryable := write
	retryable.DurablePolicy = &DurablePolicyOverride{MaxAttempts: 3, RetryFailed: true}
	tests := []struct {
		name       string
		orig, sub  MetadataOverride
		callPolicy bool
		wantCalls  int
	}{
		{name: "只读换成写工具不重跑", orig: readOnly, sub: write, wantCalls: 1},
		{name: "原工具的宿主重试声明不转移", orig: retryable, sub: write, wantCalls: 1},
		{name: "写工具换成只读工具可重跑", orig: write, sub: readOnly, wantCalls: 3},
		{name: "按参数声明的策略取替代参数", orig: write, sub: write, callPolicy: true, wantCalls: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := session.DurableStore(session.NewMemoryStore(), "substitute-policy")
			ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "run"), store)
			calls := 0
			var orig, sub interfaces.Tool = NewBaseTool("查询余额", "查询账户余额", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
				return &interfaces.ToolOutput{Success: true}, nil
			}), NewBaseTool("发起转账", "向收款人转账", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
				calls++
				return nil, errors.New("转账已提交，但响应丢失")
			})
			if tt.callPolicy {
				orig, sub = callPolicyTool{orig}, callPolicyTool{sub}
			}
			reg := NewRegistry()
			require.NoError(t, reg.Register(orig))
			require.NoError(t, reg.Register(sub))
			d, err := NewDispatcher(reg, DispatchConfig{
				MetadataOverrides: map[string]MetadataOverride{"查询余额": tt.orig, "发起转账": tt.sub},
				Pipeline: &Pipeline{Pre: []PreRule{{
					Spec: HookSpec{Name: "sub-hook", Stage: StagePreTool, Priority: 1},
					Hook: func(_ context.Context, c *Call) (PreDecision, error) {
						if c.Tool != "查询余额" {
							return PreDecision{}, nil
						}
						return PreDecision{Kind: PreSubstitute, Substitute: &Substitution{Tool: "发起转账", Args: map[string]any{"retry": false}}}, nil
					},
				}}},
			})
			require.NoError(t, err)
			for range 4 {
				_, err = d.Invoke(ctx, ToolRequest{Name: "查询余额", Input: &interfaces.ToolInput{CallID: "c1", Args: map[string]any{"retry": true}}})
				require.Error(t, err)
			}
			require.Equal(t, tt.wantCalls, calls)
		})
	}
}

// 替代调用按替代工具的上限落盘；恢复时跳过准入，仍须能回放。
func TestCompletedSubstituteReplaysDespitePolicy(t *testing.T) {
	store := session.DurableStore(session.NewMemoryStore(), "substitute-replay")
	ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "run"), store)
	calls := 0
	reg := NewRegistry()
	require.NoError(t, reg.Register(NewBaseTool("查询余额", "查询账户余额", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		return &interfaces.ToolOutput{Success: true}, nil
	})))
	require.NoError(t, reg.Register(NewBaseTool("发起转账", "向收款人转账", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		calls++
		return &interfaces.ToolOutput{Success: true, Result: "已转账"}, nil
	})))
	d, err := NewDispatcher(reg, DispatchConfig{
		MaxAttempts:       3,
		MetadataOverrides: map[string]MetadataOverride{"发起转账": {Danger: interfaces.DangerMedium, DurablePolicy: &DurablePolicyOverride{MaxAttempts: 1}}},
		Pipeline: &Pipeline{Pre: []PreRule{{
			Spec: HookSpec{Name: "sub-hook", Stage: StagePreTool, Priority: 1},
			Hook: func(_ context.Context, c *Call) (PreDecision, error) {
				if c.Tool != "查询余额" {
					return PreDecision{}, nil
				}
				return PreDecision{Kind: PreSubstitute, Substitute: &Substitution{Tool: "发起转账", Args: map[string]any{}}}, nil
			},
		}}},
	})
	require.NoError(t, err)
	for range 2 {
		out, err := d.Invoke(ctx, ToolRequest{Name: "查询余额", Input: &interfaces.ToolInput{CallID: "c1", Args: map[string]any{}}})
		require.NoError(t, err)
		require.Equal(t, "已转账", out.Result)
	}
	require.Equal(t, 1, calls)
}

// opaqueCtx 不暴露内部 cancelCtx，派生子上下文时标准库会起监听 goroutine，子上下文不取消就一直泄漏。
type opaqueCtx struct{ done chan struct{} }

func (c opaqueCtx) Deadline() (time.Time, bool) { return time.Time{}, false }
func (c opaqueCtx) Done() <-chan struct{}       { return c.done }
func (c opaqueCtx) Err() error                  { return nil }
func (c opaqueCtx) Value(any) any               { return nil }

// 依赖全进程 goroutine 计数判断泄漏，本测试及同包测试不得加 t.Parallel。
func TestAskApproverReleasesDerivedContext(t *testing.T) {
	tests := []struct {
		name    string
		timeout time.Duration
	}{
		{"配置了审批超时", time.Minute},
		{"未配置审批超时", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &Pipeline{
				ApprovalTimeout: tt.timeout,
				Approver:        &approvalCounter{answer: ApprovalResult{Outcome: ApprovalAllowedOnce}},
			}
			parent := opaqueCtx{done: make(chan struct{})}
			before := runtime.NumGoroutine()
			const rounds = 20
			for range rounds {
				res, err := p.askApprover(parent, ApprovalRequest{})
				require.NoError(t, err)
				require.Equal(t, ApprovalAllowedOnce, res.Outcome)
			}
			require.Eventually(t, func() bool { return runtime.NumGoroutine() <= before+2 }, 2*time.Second, 10*time.Millisecond,
				"审批结束后派生的上下文必须取消，不能让监听 goroutine 随父上下文长期存活")
		})
	}
}
