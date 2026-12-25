package tools_test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

type testToolGrant struct {
	Tool string `json:"tool"`
}

func (g testToolGrant) Matches(call *tools.Call) bool { return call.Tool == g.Tool }
func (g testToolGrant) Describe() string              { return "allow tool " + g.Tool }

func TestPipelineGrantsIsolateDelegationChainAndTenants(t *testing.T) {
	store := session.DurableStore(session.NewMemoryStore(), "grants")
	var asked atomic.Int32
	pipeline := &tools.Pipeline{
		GrantStore: store,
		Pre: []tools.PreRule{{
			Spec: tools.HookSpec{Name: "ask-cmd"},
			Hook: func(_ context.Context, call *tools.Call) (tools.PreDecision, error) {
				return tools.PreDecision{
					Kind:     tools.PreAsk,
					Feedback: "confirm",
					Grant:    testToolGrant{Tool: call.Tool},
				}, nil
			},
		}},
		Approver: tools.ApproverFunc(func(context.Context, tools.ApprovalRequest) (tools.ApprovalResult, error) {
			asked.Add(1)
			return tools.ApprovalResult{Outcome: tools.ApprovalAllowedSession}, nil
		}),
	}

	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(tools.NewFunctionTool("deploy", "deploy", `{"type":"object"}`,
		func(context.Context, map[string]any) (any, error) { return "ok", nil })))
	disp, err := tools.NewDispatcher(reg, tools.DispatchConfig{Pipeline: pipeline})
	require.NoError(t, err)
	deployTool := disp.Tools()[0]

	parent := interfaces.Principal{TenantID: "tenant-a", Subject: "alice"}
	pCtx, err := interfaces.BindAuthority(context.Background(), parent, interfaces.AuthorityScope{})
	require.NoError(t, err)
	parentCtx := tools.WithSessionID(pCtx, "shared-s1")

	cCtx, err := interfaces.BindAuthority(context.Background(), parent.Delegate("sub-agent"), interfaces.AuthorityScope{})
	require.NoError(t, err)
	childCtx := tools.WithSessionID(cCtx, "shared-s1")

	bCtx, err := interfaces.BindAuthority(context.Background(), interfaces.Principal{TenantID: "tenant-b", Subject: "bob"}, interfaces.AuthorityScope{})
	require.NoError(t, err)
	tenantBCtx := tools.WithSessionID(bCtx, "shared-s1")

	// 父 Agent 审批一次并获得会话授权
	_, err = deployTool.Invoke(parentCtx, &interfaces.ToolInput{Args: map[string]any{}})
	require.NoError(t, err)
	require.EqualValues(t, 1, asked.Load())

	// 同父 Agent 再次调用命中授权，不重复询问
	_, err = deployTool.Invoke(parentCtx, &interfaces.ToolInput{Args: map[string]any{}})
	require.NoError(t, err)
	require.EqualValues(t, 1, asked.Load())

	// 子 Agent（不同 DelegationChain）不得复用父 Agent 的会话授权
	_, err = deployTool.Invoke(childCtx, &interfaces.ToolInput{Args: map[string]any{}})
	require.NoError(t, err)
	require.EqualValues(t, 2, asked.Load(), "子 Agent 不得继承父 Agent 的会话级授权")

	// 租户 B 不得看到或吊销租户 A 的授权
	grantsB, err := pipeline.Grants(tenantBCtx, "shared-s1")
	require.NoError(t, err)
	require.Empty(t, grantsB)
}

type grantProc struct {
	pipeline *tools.Pipeline
	tool     interfaces.Tool
	asked    *atomic.Int32
}

// newGrantProc 模拟一个进程：内存授权为空，持久授权取决于是否共用 store。
func newGrantProc(t *testing.T, store durable.Store) grantProc {
	t.Helper()
	asked := &atomic.Int32{}
	pipeline := &tools.Pipeline{
		Pre: []tools.PreRule{{
			Spec: tools.HookSpec{Name: "ask-cmd"},
			Hook: func(_ context.Context, call *tools.Call) (tools.PreDecision, error) {
				return tools.PreDecision{Kind: tools.PreAsk, Feedback: "confirm", Grant: testToolGrant{Tool: call.Tool}}, nil
			},
		}},
		Approver: tools.ApproverFunc(func(context.Context, tools.ApprovalRequest) (tools.ApprovalResult, error) {
			asked.Add(1)
			return tools.ApprovalResult{Outcome: tools.ApprovalAllowedSession}, nil
		}),
	}
	if store != nil {
		pipeline.GrantStore = store
	}
	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(tools.NewFunctionTool("deploy", "deploy", `{"type":"object"}`,
		func(context.Context, map[string]any) (any, error) { return "ok", nil })))
	disp, err := tools.NewDispatcher(reg, tools.DispatchConfig{Pipeline: pipeline})
	require.NoError(t, err)
	return grantProc{pipeline, disp.Tools()[0], asked}
}

func (g grantProc) call(t *testing.T, ctx context.Context) {
	t.Helper()
	_, err := g.tool.Invoke(ctx, &interfaces.ToolInput{Args: map[string]any{}})
	require.NoError(t, err)
}

// 吊销只清除调用方自己的授权：两方都已获授权（免审批放行）后，一方吊销，只有它需要重新审批，另一方仍直接放行。
// 覆盖内存授权、同进程的持久授权，以及新进程只靠 GrantStore 恢复的授权。
func TestRevokeGrantsOnlyAffectsCallerScope(t *testing.T) {
	bind := func(t *testing.T, p interfaces.Principal) context.Context {
		t.Helper()
		ctx, err := interfaces.BindAuthority(context.Background(), p, interfaces.AuthorityScope{})
		require.NoError(t, err)
		return tools.WithSessionID(ctx, "shared-s1")
	}
	alice := interfaces.Principal{TenantID: "tenant-a", Subject: "alice"}
	scopes := []struct {
		name string
		x, y interfaces.Principal
	}{
		{"不同租户同主体名", alice, interfaces.Principal{TenantID: "tenant-b", Subject: "alice"}},
		{"同租户不同主体", alice, interfaces.Principal{TenantID: "tenant-a", Subject: "bob"}},
		{"同主体兄弟委托链", alice.Delegate("sub-a"), alice.Delegate("sub-b")},
	}
	paths := []struct {
		name       string
		persistent bool
		freshAfter bool
	}{
		{"内存授权", false, false},
		{"持久授权同进程", true, false},
		{"持久授权新进程", true, true},
	}
	for _, sc := range scopes {
		for _, path := range paths {
			for _, revokeFirst := range []bool{false, true} {
				name := sc.name + "/" + path.name + "/吊销方为后者"
				revoked, kept := sc.y, sc.x
				if revokeFirst {
					name = sc.name + "/" + path.name + "/吊销方为前者"
					revoked, kept = sc.x, sc.y
				}
				t.Run(name, func(t *testing.T) {
					var store durable.Store
					if path.persistent {
						store = session.DurableStore(session.NewMemoryStore(), "grants")
					}
					revokedCtx, keptCtx := bind(t, revoked), bind(t, kept)
					proc := newGrantProc(t, store)

					proc.call(t, revokedCtx)
					proc.call(t, keptCtx)
					require.EqualValues(t, 2, proc.asked.Load(), "两方各自审批一次，授权互不共用")
					proc.call(t, revokedCtx)
					proc.call(t, keptCtx)
					require.EqualValues(t, 2, proc.asked.Load(), "吊销前两方都免审批放行")
					if path.freshAfter {
						restarted := newGrantProc(t, store)
						restarted.call(t, revokedCtx)
						restarted.call(t, keptCtx)
						require.Zero(t, restarted.asked.Load(), "新进程靠持久授权放行，证明授权确已落盘")
					}

					require.NoError(t, proc.pipeline.RevokeGrants(revokedCtx, "shared-s1"))

					after, before := proc, int32(2)
					if path.freshAfter {
						after, before = newGrantProc(t, store), 0
					}
					after.call(t, keptCtx)
					require.Equal(t, before, after.asked.Load(), "未吊销的一方仍直接放行")
					after.call(t, revokedCtx)
					require.Equal(t, before+1, after.asked.Load(), "吊销的一方需要重新审批")
				})
			}
		}
	}
}
