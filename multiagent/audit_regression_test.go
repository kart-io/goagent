package multiagent

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/core/state"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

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

// 成员因交接回环而失败时，升级错误要一直到达顶层调用方，不能被中间成员的委派转成普通失败。
func TestHandoffCycleEscalatesToTopLevelCaller(t *testing.T) {
	var ht []interfaces.Tool
	var err error
	args := map[string]any{"goal": map[string]any{"objective": "核对订单 42 的退款"}}
	handTo := func(next int) AgentFactory {
		return (&sessions{}).fake(func(ctx context.Context, _ any) (any, error) {
			out, err := ht[next].Invoke(ctx, &interfaces.ToolInput{Args: args})
			if err != nil {
				return nil, err
			}
			return out.Result, nil
		})
	}
	ht, err = HandoffTools(
		Member{Name: "refund", Description: "核对退款", Version: "1", Factory: handTo(1)},
		Member{Name: "logistics", Description: "核对物流", Version: "1", Factory: handTo(0)},
	)
	require.NoError(t, err)
	_, err = ht[0].Invoke(memoryBudget(t), &interfaces.ToolInput{Args: args})
	require.ErrorIs(t, err, ErrHandoffEscalated)
}

// 吊销授权耗尽自己的时限后，环境清理仍有独立的时限。
func TestIsolateMemberCleanupStepsHaveOwnDeadline(t *testing.T) {
	var revokeDeadline, envDeadline time.Time
	_, cleanup, err := IsolateMember(context.Background(), "refund", IsolationPolicy{
		IsolateEnv: func(ctx context.Context) (context.Context, func(context.Context) error, error) {
			return ctx, func(ctx context.Context) error { envDeadline, _ = ctx.Deadline(); return ctx.Err() }, nil
		},
		RevokeGrants: func(ctx context.Context) error {
			revokeDeadline, _ = ctx.Deadline()
			time.Sleep(20 * time.Millisecond)
			return nil
		},
	}, interfaces.AuthorityScope{})
	require.NoError(t, err)
	require.NoError(t, cleanup(context.Background()))
	require.False(t, revokeDeadline.IsZero())
	require.GreaterOrEqual(t, envDeadline.Sub(revokeDeadline), 20*time.Millisecond, "环境清理沿用了吊销授权剩下的时限")
}

// IsolateEnv 可能先创建授权再失败，此时仍要吊销，且只作用于成员自己的委托链。
func TestIsolateMemberRevokesGrantsWhenIsolateEnvFails(t *testing.T) {
	envErr, revokeErr := errors.New("创建沙箱失败"), errors.New("吊销失败")
	ctx, err := interfaces.BindAuthority(context.Background(), interfaces.Principal{Subject: "alice"}, interfaces.AuthorityScope{})
	require.NoError(t, err)
	var chains [][]string
	_, _, err = IsolateMember(ctx, "refund", IsolationPolicy{
		RevokeGrants: func(ctx context.Context) error {
			p, _ := interfaces.PrincipalFrom(ctx)
			chains = append(chains, p.DelegationChain)
			return revokeErr
		},
		IsolateEnv: func(context.Context) (context.Context, func(context.Context) error, error) {
			return nil, nil, envErr
		},
	}, interfaces.AuthorityScope{})
	require.ErrorIs(t, err, envErr)
	require.ErrorIs(t, err, revokeErr)
	require.Equal(t, [][]string{{"refund"}}, chains)
}

// 委托范围里的未知字段若被忽略，等于没有收窄权限；须作为参数错误交还模型。
func TestHandoffToolsRejectsUnknownDelegatedScopeFields(t *testing.T) {
	var scopes []interfaces.AuthorityScope
	s := &sessions{}
	tool := refundTool(t, s.fake(func(ctx context.Context, _ any) (any, error) {
		scope, _ := interfaces.AuthorityScopeFrom(ctx)
		scopes = append(scopes, scope)
		return "已核对", nil
	}), IsolationPolicy{})
	call := func(scope map[string]any) error {
		_, err := tool.Invoke(memoryBudget(t), &interfaces.ToolInput{Args: map[string]any{
			"goal": map[string]any{"objective": "核对订单 42"}, "delegated_scope": scope,
		}})
		return err
	}
	for _, field := range []string{"allowedTools", "tools", "最高风险"} {
		var argErr *tools.ArgumentError
		require.ErrorAs(t, call(map[string]any{field: []any{"查询订单"}}), &argErr, field)
		require.Contains(t, argErr.Message, field)
		require.Contains(t, argErr.Message, "allowed_tools", "应告诉模型可用的字段")
	}
	require.Empty(t, scopes, "字段名写错时不应启动成员")

	require.NoError(t, call(map[string]any{
		"allowed_tools": []any{"查询订单"}, "denied_tools": []any{"退款"}, "resource_scopes": map[string]any{"租户": "华东"},
		"max_risk_level": "low", "expires_at_unix": 4102444800,
	}))
	require.Equal(t, []interfaces.AuthorityScope{{
		AllowedTools: []string{"查询订单"}, DeniedTools: []string{"退款"}, ResourceScopes: map[string]string{"租户": "华东"},
		MaxRiskLevel: interfaces.DangerLow, ExpiresAtUnix: 4102444800,
	}}, scopes)
}

// 模型只能从 schema 得知可用字段；三处字段须一致。
func TestHandoffSchemaListsDelegatedScopeFields(t *testing.T) {
	var schema struct {
		Properties map[string]struct {
			Properties map[string]any `json:"properties"`
		} `json:"properties"`
	}
	require.NoError(t, json.Unmarshal([]byte(handoffArgsSchema), &schema))
	listed := slices.Sorted(maps.Keys(schema.Properties["delegated_scope"].Properties))
	require.Equal(t, slices.Sorted(slices.Values(delegatedScopeFields)), listed)
	scope := reflect.TypeFor[interfaces.AuthorityScope]()
	require.Equal(t, scope.NumField(), len(listed))
	for i := range scope.NumField() {
		name, _, _ := strings.Cut(scope.Field(i).Tag.Get("json"), ",")
		require.Contains(t, listed, name)
	}
}
