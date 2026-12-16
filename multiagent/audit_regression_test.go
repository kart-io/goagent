package multiagent

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/core/state"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

func TestAdversarialCriticPreservesIncomingDelegatedScope(t *testing.T) {
	var seenScope interfaces.AuthorityScope
	reviewer, err := NewAdversarialReview(AdversarialReviewConfig{
		Generator: func(context.Context) (tools.OwnedRunnable[any, *builder.AgentOutput], error) {
			return tools.OwnedRunnable[any, *builder.AgentOutput]{
				Runnable: core.NewRunnableFunc(func(context.Context, any) (*builder.AgentOutput, error) {
					return &builder.AgentOutput{Result: "ok"}, nil
				}),
			}, nil
		},
		Critic: func(context.Context) (tools.OwnedRunnable[any, *builder.AgentOutput], error) {
			return tools.OwnedRunnable[any, *builder.AgentOutput]{
				Runnable: core.NewRunnableFunc(func(ctx context.Context, _ any) (*builder.AgentOutput, error) {
					seenScope, _ = interfaces.AuthorityScopeFrom(ctx)
					return &builder.AgentOutput{Result: `{"issues":[{"severity":"low","description":"minor"}]}`}, nil
				}),
			}, nil
		},
		GeneratorClientID: "gen-model",
		CriticClientID:    "critic-model",
		CriticScope:       interfaces.AuthorityScope{MaxRiskLevel: interfaces.DangerMedium},
	})
	require.NoError(t, err)

	pkt := HandoffPacket{
		Goal: state.GoalAnchor{Objective: "check scope"},
		DelegatedScope: interfaces.AuthorityScope{
			DeniedTools:  []string{"dangerous_tool"},
			MaxRiskLevel: interfaces.DangerLow,
		},
	}
	res, err := reviewer.Run(context.Background(), pkt)
	require.NoError(t, err)
	require.Equal(t, VerdictApproved, res.Verdict)
	require.Contains(t, seenScope.DeniedTools, "dangerous_tool")
	require.Equal(t, interfaces.DangerLow, seenScope.MaxRiskLevel)
}

func TestHandoffToolsDerivesCallerFromContextChain(t *testing.T) {
	tests := []struct {
		name        string
		entry       string
		route       map[string][]string
		wantErrAt   string
		wantErr     error
		wantPackets map[string]HandoffPacket
	}{
		{
			name:  "顶层调用无调用方",
			entry: "b",
			wantPackets: map[string]HandoffPacket{
				"b": {ToRole: "b"},
			},
		},
		{
			name:  "a 交接给白名单内的 b",
			entry: "a",
			route: map[string][]string{"a": {"b"}},
			wantPackets: map[string]HandoffPacket{
				"a": {ToRole: "a"},
				"b": {FromRole: "a", ToRole: "b", Visited: []string{"a"}},
			},
		},
		{
			name:      "a 交接给白名单外的 c 被拒",
			entry:     "a",
			route:     map[string][]string{"a": {"c"}},
			wantErrAt: "a>c",
			wantErr:   ErrHandoffDenied,
		},
		{
			name:      "b 交接给自己判为回环",
			entry:     "b",
			route:     map[string][]string{"b": {"b"}},
			wantErrAt: "b>b",
			wantErr:   ErrHandoffEscalated,
		},
		{
			name:      "b 经 c 回到 b 判为回环",
			entry:     "b",
			route:     map[string][]string{"b": {"c"}, "c": {"b"}},
			wantErrAt: "c>b",
			wantErr:   ErrHandoffEscalated,
		},
		{
			name:  "a 经 b 交接给 c 保留链顺序",
			entry: "a",
			route: map[string][]string{"a": {"b"}, "b": {"c"}},
			wantPackets: map[string]HandoffPacket{
				"b": {FromRole: "a", ToRole: "b", Visited: []string{"a"}},
				"c": {FromRole: "b", ToRole: "c", Visited: []string{"a", "b"}},
			},
		},
		{
			name:  "b 先后交接 a 与 c 兄弟链互不影响",
			entry: "b",
			route: map[string][]string{"b": {"a", "c"}},
			wantPackets: map[string]HandoffPacket{
				"a": {FromRole: "b", ToRole: "a", Visited: []string{"b"}},
				"c": {FromRole: "b", ToRole: "c", Visited: []string{"b"}},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			byName := map[string]interfaces.Tool{}
			received := map[string]HandoffPacket{}
			innerErr := map[string]error{}
			factory := func(name string) AgentFactory {
				return func(context.Context) (tools.OwnedRunnable[any, *builder.AgentOutput], error) {
					return tools.OwnedRunnable[any, *builder.AgentOutput]{
						Runnable: core.NewRunnableFunc(func(ctx context.Context, in any) (*builder.AgentOutput, error) {
							received[name] = in.(HandoffPacket)
							for _, next := range tt.route[name] {
								_, err := byName[next].Invoke(ctx, &interfaces.ToolInput{
									Args: map[string]any{"goal": map[string]any{"objective": "next"}},
								})
								innerErr[name+">"+next] = err
							}
							return &builder.AgentOutput{Result: "done"}, nil
						}),
					}, nil
				}
			}
			ht, err := HandoffTools(
				Member{Name: "a", Description: "a", Version: "1", CanHandoffTo: []string{"b"}, Factory: factory("a")},
				Member{Name: "b", Description: "b", Version: "1", Factory: factory("b")},
				Member{Name: "c", Description: "c", Version: "1", Factory: factory("c")},
			)
			require.NoError(t, err)
			for _, tool := range ht {
				byName[tool.Name()] = tool
			}
			ctrl, err := budget.New(budget.Config{RootKey: "handoff-test", Version: "v1", MaxModelRequests: 10, MaxToolCalls: 10, MaxAgentCalls: 10})
			require.NoError(t, err)

			_, err = byName[tt.entry].Invoke(budget.WithController(context.Background(), ctrl), &interfaces.ToolInput{
				Args: map[string]any{"goal": map[string]any{"objective": "start"}},
			})
			require.NoError(t, err)
			if tt.wantErr != nil {
				require.ErrorIs(t, innerErr[tt.wantErrAt], tt.wantErr)
				return
			}
			for edge, err := range innerErr {
				require.NoError(t, err, edge)
			}
			for name, want := range tt.wantPackets {
				got := received[name]
				require.Equal(t, want.FromRole, got.FromRole, name)
				require.Equal(t, want.ToRole, got.ToRole, name)
				require.Equal(t, want.Visited, got.Visited, name)
				require.Zero(t, got.MaxHops, name)
			}
		})
	}
}

func TestHandoffToolsRejectsModelSuppliedRoutingFields(t *testing.T) {
	called := false
	ht, err := HandoffTools(Member{Name: "b", Description: "b", Version: "1", Factory: func(context.Context) (tools.OwnedRunnable[any, *builder.AgentOutput], error) {
		return tools.OwnedRunnable[any, *builder.AgentOutput]{
			Runnable: core.NewRunnableFunc(func(context.Context, any) (*builder.AgentOutput, error) {
				called = true
				return &builder.AgentOutput{Result: "done"}, nil
			}),
		}, nil
	}})
	require.NoError(t, err)
	ctrl, err := budget.New(budget.Config{RootKey: "handoff-forged", Version: "v1", MaxModelRequests: 10, MaxToolCalls: 10, MaxAgentCalls: 10})
	require.NoError(t, err)
	ctx := budget.WithController(context.Background(), ctrl)
	for _, forged := range []map[string]any{
		{"from_role": "a"},
		{"visited": []any{}},
		{"max_hops": 99},
	} {
		args := map[string]any{"goal": map[string]any{"objective": "x"}}
		for k, v := range forged {
			args[k] = v
		}
		_, err := ht[0].Invoke(ctx, &interfaces.ToolInput{Args: args})
		var argErr *tools.ArgumentError
		require.ErrorAs(t, err, &argErr, forged)
	}
	require.False(t, called)
}

func TestHandoffToolsChainIsScopedPerToolSet(t *testing.T) {
	var innerPkt HandoffPacket
	inner, err := HandoffTools(Member{Name: "b", Description: "b", Version: "1", Factory: func(context.Context) (tools.OwnedRunnable[any, *builder.AgentOutput], error) {
		return tools.OwnedRunnable[any, *builder.AgentOutput]{
			Runnable: core.NewRunnableFunc(func(_ context.Context, in any) (*builder.AgentOutput, error) {
				innerPkt = in.(HandoffPacket)
				return &builder.AgentOutput{Result: "inner"}, nil
			}),
		}, nil
	}})
	require.NoError(t, err)
	var innerErr error
	outer, err := HandoffTools(Member{Name: "b", Description: "b", Version: "1", Factory: func(context.Context) (tools.OwnedRunnable[any, *builder.AgentOutput], error) {
		return tools.OwnedRunnable[any, *builder.AgentOutput]{
			Runnable: core.NewRunnableFunc(func(ctx context.Context, _ any) (*builder.AgentOutput, error) {
				_, innerErr = inner[0].Invoke(ctx, &interfaces.ToolInput{Args: map[string]any{"goal": map[string]any{"objective": "inner"}}})
				return &builder.AgentOutput{Result: "outer"}, nil
			}),
		}, nil
	}})
	require.NoError(t, err)
	ctrl, err := budget.New(budget.Config{RootKey: "handoff-scoped", Version: "v1", MaxModelRequests: 10, MaxToolCalls: 10, MaxAgentCalls: 10})
	require.NoError(t, err)

	_, err = outer[0].Invoke(budget.WithController(context.Background(), ctrl), &interfaces.ToolInput{
		Args: map[string]any{"goal": map[string]any{"objective": "outer"}},
	})
	require.NoError(t, err)
	require.NoError(t, innerErr, "另一套工具集的同名成员不应被判为回环")
	require.Empty(t, innerPkt.FromRole)
	require.Empty(t, innerPkt.Visited)
}

func TestHandoffPacketFromLoopExhaustedClonesGoal(t *testing.T) {
	goal := state.GoalAnchor{
		Objective:       "ship",
		HardConstraints: []string{"no-regression"},
	}
	pkt := HandoffPacketFromLoopExhausted("h1", "a", "b", goal, nil, interfaces.AuthorityScope{})
	goal.HardConstraints[0] = "mutated"
	require.Equal(t, []string{"no-regression"}, pkt.Goal.HardConstraints)
}

func TestHandoffToolsCleanupRunsAfterCallerCanceled(t *testing.T) {
	var closeErr, revokeErr, envErr error
	var closed, revoked, envCleaned bool
	callerCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ht, err := HandoffTools(Member{
		Name: "b", Description: "b", Version: "1",
		IsolationPolicy: IsolationPolicy{
			RevokeGrants: func(ctx context.Context) error {
				revoked, revokeErr = true, ctx.Err()
				return nil
			},
			IsolateEnv: func(ctx context.Context) (context.Context, func(context.Context) error, error) {
				return ctx, func(c context.Context) error {
					envCleaned, envErr = true, c.Err()
					return nil
				}, nil
			},
		},
		Factory: func(context.Context) (tools.OwnedRunnable[any, *builder.AgentOutput], error) {
			return tools.OwnedRunnable[any, *builder.AgentOutput]{
				Runnable: core.NewRunnableFunc(func(context.Context, any) (*builder.AgentOutput, error) {
					cancel()
					return &builder.AgentOutput{Result: "done"}, nil
				}),
				Close: func(ctx context.Context) error {
					closed, closeErr = true, ctx.Err()
					return nil
				},
			}, nil
		},
	})
	require.NoError(t, err)
	ctrl, err := budget.New(budget.Config{RootKey: "handoff-cancel", Version: "v1", MaxModelRequests: 10, MaxToolCalls: 10, MaxAgentCalls: 10})
	require.NoError(t, err)

	_, _ = ht[0].Invoke(budget.WithController(callerCtx, ctrl), &interfaces.ToolInput{
		Args: map[string]any{"goal": map[string]any{"objective": "x"}},
	})

	for name, tc := range map[string]struct {
		ran bool
		err error
	}{
		"Factory.Close": {closed, closeErr},
		"RevokeGrants":  {revoked, revokeErr},
		"IsolateEnv 清理": {envCleaned, envErr},
	} {
		require.True(t, tc.ran, "%s 应被调用", name)
		require.NoError(t, tc.err, "%s 收到的上下文不得随调用方取消而失效", name)
	}
}

func TestIsolateMemberCleansEnvWhenIsolateEnvFails(t *testing.T) {
	isolateErr := errors.New("创建隔离环境失败")
	cleanupErr := errors.New("回收失败")
	tests := []struct {
		name       string
		cleanup    func(*int, *error) func(context.Context) error
		wantCalls  int
		wantErrIs  []error
		cancelBase bool
	}{
		{
			name: "返回了清理函数则必须回收",
			cleanup: func(calls *int, ctxErr *error) func(context.Context) error {
				return func(ctx context.Context) error { *calls++; *ctxErr = ctx.Err(); return nil }
			},
			wantCalls: 1,
			wantErrIs: []error{isolateErr},
		},
		{
			name: "调用方已取消时清理仍拿到可用上下文",
			cleanup: func(calls *int, ctxErr *error) func(context.Context) error {
				return func(ctx context.Context) error { *calls++; *ctxErr = ctx.Err(); return nil }
			},
			wantCalls:  1,
			wantErrIs:  []error{isolateErr},
			cancelBase: true,
		},
		{
			name: "清理本身失败时两个错误都保留",
			cleanup: func(calls *int, _ *error) func(context.Context) error {
				return func(context.Context) error { *calls++; return cleanupErr }
			},
			wantCalls: 1,
			wantErrIs: []error{isolateErr, cleanupErr},
		},
		{
			name:      "未返回清理函数时只报原错误",
			cleanup:   func(*int, *error) func(context.Context) error { return nil },
			wantCalls: 0,
			wantErrIs: []error{isolateErr},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			var ctxErr error
			policy := IsolationPolicy{
				IsolateEnv: func(ctx context.Context) (context.Context, func(context.Context) error, error) {
					return ctx, tt.cleanup(&calls, &ctxErr), isolateErr
				},
			}
			ctx, cancel := context.WithCancel(context.Background())
			if tt.cancelBase {
				cancel()
			}
			defer cancel()

			childCtx, cleanup, err := IsolateMember(ctx, "b", policy, interfaces.AuthorityScope{})

			require.Nil(t, childCtx)
			require.Nil(t, cleanup)
			for _, want := range tt.wantErrIs {
				require.ErrorIs(t, err, want)
			}
			require.Equal(t, tt.wantCalls, calls)
			require.NoError(t, ctxErr)
		})
	}
}
