package tools_test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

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
	require.NoError(t, pipeline.RevokeGrants(tenantBCtx, "shared-s1"))

	grantsA, err := pipeline.Grants(parentCtx, "shared-s1")
	require.NoError(t, err)
	require.NotEmpty(t, grantsA, "租户 B 调用 RevokeGrants 不得影响租户 A")
}
