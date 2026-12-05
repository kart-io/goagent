package tools

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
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

func (failingGrantStore) Lock(context.Context, string) (func() error, error) {
	return nil, errors.New("grant store unavailable")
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
