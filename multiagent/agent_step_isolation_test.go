package multiagent

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/core/session"
	hostexec "github.com/kart-io/goagent/execution"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/testing/mocks"
	"github.com/kart-io/goagent/tools"
	"github.com/kart-io/goagent/workflow"
)

// G-11: AgentStep 与 HandoffTools 均显式携带 IsolationPolicy，并在审批请求中一致传递 DelegationChain。
func TestAgentStepAndHandoffToolsConsistentDelegationChain(t *testing.T) {
	newApprovalDispatcher := func(t *testing.T, chains *[][]string) *tools.Dispatcher {
		t.Helper()
		reg := tools.NewRegistry()
		write := tools.NewBaseTool("write", "write", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			return &interfaces.ToolOutput{Success: true, Result: "ok"}, nil
		})
		require.NoError(t, reg.Register(write))
		d, err := tools.NewDispatcher(reg, tools.DispatchConfig{
			Authorization: interfaces.AuthorizationFunc(func(context.Context, interfaces.AuthRequest) (interfaces.AuthResult, error) {
				return interfaces.AuthResult{Decision: interfaces.AuthAsk, Reason: "需要审批"}, nil
			}),
			MetadataOverrides: map[string]tools.MetadataOverride{
				"write": {Danger: interfaces.DangerHigh},
			},
			Pipeline: &tools.Pipeline{
				Approver: tools.ApproverFunc(func(ctx context.Context, _ tools.ApprovalRequest) (tools.ApprovalResult, error) {
					p, _ := interfaces.PrincipalFrom(ctx)
					*chains = append(*chains, slices.Clone(p.DelegationChain))
					return tools.ApprovalResult{Outcome: tools.ApprovalAllowedOnce}, nil
				}),
			},
		})
		require.NoError(t, err)
		return d
	}

	parentCtx, err := interfaces.BindAuthority(
		context.Background(),
		interfaces.Principal{Subject: "alice"},
		interfaces.AuthorityScope{AllowedTools: []string{"write", "handoff_worker"}},
	)
	require.NoError(t, err)

	// 1. AgentStep（零值 IsolationPolicy{} 也经 IsolateMember 追加 DelegationChain）
	var stepChains [][]string
	stepDisp := newApprovalDispatcher(t, &stepChains)
	var s sessions
	step, err := AgentStep(
		"worker",
		s.scripted(mocks.NewScriptedClient(
			mocks.ToolCallReply("w1", mocks.ToolCall("c1", "write", `{}`)),
			mocks.TextReply("w2", "done"),
		), "worker", func(spec *builder.Spec) {
			spec.Tools = stepDisp.Tools()
			spec.Loop.MaxIterations = 3
		}),
		IsolationPolicy{},
		func(in string) (any, error) { return in, nil },
		func(_ string, out *builder.AgentOutput) (string, error) { return out.Result.(string), nil },
	)
	require.NoError(t, err)
	g, err := Sequential(workflow.Config{}, step)
	require.NoError(t, err)
	r, err := g.Compile(parentCtx)
	require.NoError(t, err)
	_, err = r.Invoke(parentCtx, "run")
	require.NoError(t, err)

	// 2. HandoffTools
	var handoffChains [][]string
	handoffDisp := newApprovalDispatcher(t, &handoffChains)
	hts, err := HandoffTools(Member{
		Name:            "worker",
		Description:     "worker member",
		Version:         "v1",
		IsolationPolicy: IsolationPolicy{},
		Factory: s.scripted(mocks.NewScriptedClient(
			mocks.ToolCallReply("w1", mocks.ToolCall("c1", "write", `{}`)),
			mocks.TextReply("w2", "done"),
		), "worker", func(spec *builder.Spec) {
			spec.Tools = handoffDisp.Tools()
			spec.Loop.MaxIterations = 3
		}),
	})
	require.NoError(t, err)
	parentReg := tools.NewRegistry()
	require.NoError(t, parentReg.Register(hts[0]))
	parentDisp, err := tools.NewDispatcher(parentReg, tools.DispatchConfig{
		MetadataOverrides: map[string]tools.MetadataOverride{
			hts[0].Name(): {Danger: interfaces.DangerLow},
		},
	})
	require.NoError(t, err)
	parent, err := builder.Build(parentCtx, builder.Spec{
		Client: mocks.NewScriptedClient(
			mocks.ToolCallReply("p1", mocks.ToolCall("hc1", hts[0].Name(), `{"goal":{"objective":"run"}}`)),
			mocks.TextReply("p2", "all done"),
		),
		Tools:    parentDisp.Tools(),
		Loop:     builder.LoopConfig{MaxIterations: 3},
		Identity: builder.IdentityConfig{DurableScope: "parent"},
	})
	require.NoError(t, err)
	b, err := budget.New(budget.Config{RootKey: "g11-chain", Version: "v1", MaxModelRequests: 10})
	require.NoError(t, err)
	parentCtx, err = interfaces.BindAuthority(
		budget.WithController(context.Background(), b),
		interfaces.Principal{Subject: "alice"},
		interfaces.AuthorityScope{AllowedTools: []string{"write", hts[0].Name()}},
	)
	require.NoError(t, err)
	_, err = parent.AsRunnable().Invoke(parentCtx, "delegate")
	require.NoError(t, err)

	require.Equal(t, [][]string{{"worker"}}, stepChains)
	require.Equal(t, stepChains, handoffChains, "AgentStep 与 HandoffTools 的审批委托链应一致")
}

// G-11: AgentStep 直接收窄权限并执行环境/授权清理；再叠加 IsolatedStep 动态收窄时不重复追加委托链。
func TestAgentStepIsolationPolicyAndLayeredScopeOf(t *testing.T) {
	var envCleaned, revoked atomic.Int32
	var seenChain []string
	var seenAllowed []string
	var s sessions

	policy := IsolationPolicy{
		RoleScope: interfaces.AuthorityScope{AllowedTools: []string{"read", "write"}},
		IsolateEnv: func(ctx context.Context) (context.Context, func(context.Context) error, error) {
			return ctx, func(context.Context) error {
				envCleaned.Add(1)
				return nil
			}, nil
		},
		RevokeGrants: func(context.Context) error {
			revoked.Add(1)
			return nil
		},
	}

	step, err := AgentStep(
		"analyst",
		s.fake(func(ctx context.Context, _ any) (any, error) {
			p, _ := interfaces.PrincipalFrom(ctx)
			sc, _ := interfaces.AuthorityScopeFrom(ctx)
			seenChain = slices.Clone(p.DelegationChain)
			seenAllowed = slices.Clone(sc.AllowedTools)
			return "ok", nil
		}),
		policy,
		func(in string) (any, error) { return in, nil },
		func(_ string, out *builder.AgentOutput) (string, error) { return out.Result.(string), nil },
	)
	require.NoError(t, err)

	// 叠加 IsolatedStep 提供按状态动态收窄，委托链不应出现重复的 ["analyst", "analyst"]。
	layered, err := IsolatedStep(step, IsolationPolicy{}, func(string) (interfaces.AuthorityScope, error) {
		return interfaces.AuthorityScope{AllowedTools: []string{"read"}}, nil
	})
	require.NoError(t, err)

	g, err := Sequential(workflow.Config{}, layered)
	require.NoError(t, err)
	ctx := parentAuthority(t, "read", "write", "admin")
	r, err := g.Compile(ctx)
	require.NoError(t, err)
	out, err := r.Invoke(ctx, "go")
	require.NoError(t, err)
	require.Equal(t, "ok", out)
	require.Equal(t, []string{"analyst"}, seenChain, "叠加 IsolatedStep 不应重复追加节点名到 DelegationChain")
	require.Equal(t, []string{"read"}, seenAllowed)
	require.EqualValues(t, 1, envCleaned.Load())
	require.EqualValues(t, 1, revoked.Load())
}

// 宿主用 execution.Scope 绑定会话日志时，节点可用 Identity.SessionID 声明自己的会话：互不可见，也不写入图会话。
func TestAgentStepDeclaresSessionUnderScope(t *testing.T) {
	declared := func(s *sessions, model *memberModel, name string) Step[string] {
		step, err := AgentStep(name, s.scripted(model.client(), "", func(spec *builder.Spec) { spec.Identity.SessionID = "会话-" + name }), IsolationPolicy{},
			func(string) (any, error) { return name + "的任务", nil },
			func(in string, _ *builder.AgentOutput) (string, error) { return in + name, nil })
		require.NoError(t, err)
		return step
	}
	for name, build := range map[string]func(a, b Step[string]) (*workflow.Graph[string], error){
		"顺序": func(a, b Step[string]) (*workflow.Graph[string], error) {
			return Sequential(workflow.Config{}, a, isolated(t, b, IsolationPolicy{}, nil))
		},
		"并行": func(a, b Step[string]) (*workflow.Graph[string], error) {
			p, err := ParallelStep("并行处理", ParallelConfig[string]{Steps: []Step[string]{a, b}, Clone: func(s string) string { return s },
				Merge: func(_ context.Context, _ string, r []workflow.BranchResult[string]) (string, error) {
					return r[0].Value + r[1].Value, nil
				}})
			require.NoError(t, err)
			return Sequential(workflow.Config{MaxConcurrency: 2}, p)
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, model, store := &sessions{}, &memberModel{}, session.NewMemoryStore()
			scope, err := hostexec.NewScope(hostexec.Config{RunID: "run-1", SessionID: "图会话", SessionLog: store,
				BudgetConfig: &budget.Config{Version: "v1", MaxModelRequests: 20, MaxToolCalls: 20}})
			require.NoError(t, err)
			ctx, cancel, err := scope.Bind(context.Background())
			require.NoError(t, err)
			defer cancel()
			g, err := build(declared(s, model, "退款"), declared(s, model, "审计"))
			out, err := invokeGraph(ctx, t, g, err, "")
			require.NoError(t, err)
			require.Equal(t, "退款审计", out)
			require.ElementsMatch(t, []string{"退款的任务\n", "审计的任务\n"}, model.reqs)
			for _, id := range []string{"会话-退款", "会话-审计"} {
				_, err = store.Read(context.Background(), id, 0)
				require.NoError(t, err)
			}
			_, err = store.Read(context.Background(), "图会话", 0)
			require.ErrorIs(t, err, session.ErrSessionNotFound)
		})
	}
}
