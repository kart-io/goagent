package multiagent

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/state"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

func TestHandoffPacketRoundTripPreservesGoalAnchor(t *testing.T) {
	createdAt := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	anchor := state.GoalAnchor{
		GoalID:             "goal-42",
		Objective:          "process refund safely",
		NonGoals:           []string{"modify shipping address"},
		HardConstraints:    []string{"require human approval above 500"},
		AcceptanceCriteria: []string{"ledger receipt matches order"},
		RequiredWrites:     []state.CellRef{{Scope: "orders", Key: "ord-1"}},
		CreatedAt:          createdAt,
	}
	pkt := HandoffPacket{
		HandoffID:        "h-1",
		Goal:             anchor,
		FromRole:         "triage",
		ToRole:           "refund",
		Artifacts:        []ArtifactRef{{ID: "a1", URI: "mem://order/1", Digest: "sha256:abc", MediaType: "application/json"}},
		Decisions:        []Decision{{What: "eligible", Why: "within 7 days", Evidence: []ArtifactRef{{ID: "a1"}}}},
		RejectedPaths:    []string{"auto-refund skipped"},
		OpenQuestions:    []string{"is shipping fee refundable?"},
		DelegatedScope:   interfaces.AuthorityScope{AllowedTools: []string{"refund_order"}, MaxRiskLevel: interfaces.DangerMedium},
		AcceptanceChecks: []string{"receipt_written"},
		NextRequired:     []string{"verify_receipt"},
		Visited:          []string{"triage"},
		MaxHops:          3,
		Status:           HandoffPending,
	}

	raw, err := json.Marshal(pkt)
	require.NoError(t, err)
	var decoded HandoffPacket
	require.NoError(t, json.Unmarshal(raw, &decoded))
	require.Equal(t, anchor, decoded.Goal)
	require.Equal(t, pkt.DelegatedScope, decoded.DelegatedScope)
	require.Equal(t, pkt.Decisions, decoded.Decisions)
	require.Equal(t, pkt.Visited, decoded.Visited)
}

func TestRouteHandoffWhitelistCycleAndMaxHops(t *testing.T) {
	policies := map[string]RolePolicy{
		"a": {Name: "a", CanHandoffTo: []string{"b"}},
		"b": {Name: "b", CanHandoffTo: []string{"a", "c"}},
		"c": {Name: "c", CanHandoffTo: []string{"d"}},
	}

	// Whitelist rejection.
	_, err := RouteHandoff(HandoffPacket{FromRole: "a", ToRole: "c"}, policies)
	require.ErrorIs(t, err, ErrHandoffDenied)

	// Valid first hop a -> b.
	hop1, err := RouteHandoff(HandoffPacket{FromRole: "a", ToRole: "b", MaxHops: 2}, policies)
	require.NoError(t, err)
	require.Equal(t, HandoffPending, hop1.Status)
	require.Equal(t, []string{"a"}, hop1.Visited)

	// Cycle b -> a escalates instead of looping.
	hop1.FromRole, hop1.ToRole = "b", "a"
	cycled, err := RouteHandoff(hop1, policies)
	require.ErrorIs(t, err, ErrHandoffEscalated)
	require.Equal(t, HandoffEscalated, cycled.Status)
	require.Contains(t, cycled.EscalationReason, "cycle")

	// MaxHops exceeded (Visited becomes [a, b], len == 2 >= MaxHops 2) escalates.
	hop1.FromRole, hop1.ToRole = "b", "c"
	exhausted, err := RouteHandoff(hop1, policies)
	require.ErrorIs(t, err, ErrHandoffEscalated)
	require.Equal(t, HandoffEscalated, exhausted.Status)
	require.Contains(t, exhausted.EscalationReason, "max hops")
}

func TestHandoffPacketFromLoopExhausted(t *testing.T) {
	goal := state.GoalAnchor{GoalID: "g1", Objective: "resolve ticket"}
	loopErr := &builder.LoopExhaustedError{
		Code:        agentErrors.KindRejected,
		Rounds:      3,
		Hook:        "loop-detect",
		Reason:      "repeated identical failure",
		LastFailure: "permission denied",
		Attempts: []builder.ToolAttempt{
			{Round: 1, Tool: "write", Args: `{"id":1}`, Code: agentErrors.KindRejected},
			{Round: 2, Tool: "write", Args: `{"id":1}`, Code: agentErrors.KindRejected},
		},
	}
	scope := interfaces.AuthorityScope{AllowedTools: []string{"escalate"}}
	pkt := HandoffPacketFromLoopExhausted("h-esc", "worker", "human", goal, loopErr, scope)
	require.Equal(t, HandoffEscalated, pkt.Status)
	require.Equal(t, goal, pkt.Goal)
	require.Equal(t, scope, pkt.DelegatedScope)
	require.Len(t, pkt.RejectedPaths, 2)
	require.Contains(t, pkt.RejectedPaths[0], "write")
	require.Equal(t, []string{"repeated identical failure"}, pkt.OpenQuestions)
}

func TestHandoffToolsIsolationNarrowingAndRevocation(t *testing.T) {
	parentPrincipal := interfaces.Principal{Subject: "alice", TenantID: "t1"}
	parentScope := interfaces.AuthorityScope{
		AllowedTools:   []string{"read", "write", "admin"},
		ResourceScopes: map[string]string{"tenant": "t1"},
		MaxRiskLevel:   interfaces.DangerHigh,
	}
	parentCtx, err := interfaces.BindAuthority(memoryBudget(t), parentPrincipal, parentScope)
	require.NoError(t, err)

	var (
		seenPrincipal interfaces.Principal
		seenScope     interfaces.AuthorityScope
		seenInput     HandoffPacket
		revoked       atomic.Int32
		envCleaned    atomic.Int32
		shouldFail    bool
	)
	type envKey struct{}
	member := Member{
		Name:        "worker",
		Description: "isolated worker",
		Version:     "v1",
		RoleScope: interfaces.AuthorityScope{
			AllowedTools: []string{"read", "write"},
			MaxRiskLevel: interfaces.DangerMedium,
		},
		RevokeGrants: func(context.Context) error {
			revoked.Add(1)
			return nil
		},
		IsolateEnv: func(ctx context.Context) (context.Context, func(context.Context) error, error) {
			return context.WithValue(ctx, envKey{}, "sandbox-1"), func(context.Context) error {
				envCleaned.Add(1)
				return nil
			}, nil
		},
		Factory: func(context.Context) (tools.OwnedRunnable[any, *builder.AgentOutput], error) {
			return tools.OwnedRunnable[any, *builder.AgentOutput]{
				Runnable: core.NewRunnableFunc(func(ctx context.Context, in any) (*builder.AgentOutput, error) {
					seenPrincipal, _ = interfaces.PrincipalFrom(ctx)
					seenScope, _ = interfaces.AuthorityScopeFrom(ctx)
					require.Equal(t, "sandbox-1", ctx.Value(envKey{}))
					seenInput = in.(HandoffPacket)
					if shouldFail {
						return nil, errors.New("member failed")
					}
					return &builder.AgentOutput{Result: "done"}, nil
				}),
				Close: func(context.Context) error { return nil },
			}, nil
		},
	}

	toolList, err := HandoffTools(member)
	require.NoError(t, err)
	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(toolList[0]))
	disp, err := tools.NewDispatcher(reg, tools.DispatchConfig{})
	require.NoError(t, err)

	args := map[string]any{
		"handoff_id": "h-10",
		"goal": map[string]any{
			"goal_id":   "g-10",
			"objective": "inspect data",
		},
		"delegated_scope": map[string]any{
			"allowed_tools": []any{"read"},
		},
	}
	out, err := disp.Invoke(parentCtx, tools.ToolRequest{
		Name:  "worker",
		Input: &interfaces.ToolInput{CallID: "c1", Args: args},
	})
	require.NoError(t, err)
	require.True(t, out.Success)
	require.Equal(t, []string{"worker"}, seenPrincipal.DelegationChain)
	require.Equal(t, []string{"read"}, seenScope.AllowedTools)
	require.Equal(t, interfaces.DangerMedium, seenScope.MaxRiskLevel)
	require.Equal(t, "t1", seenScope.ResourceScopes["tenant"])
	require.Equal(t, "inspect data", seenInput.Goal.Objective)
	require.Equal(t, int32(1), revoked.Load())
	require.Equal(t, int32(1), envCleaned.Load())

	// On member failure, cleanup/revocation still runs and failure is disclosed structurally.
	shouldFail = true
	outFail, err := disp.Invoke(parentCtx, tools.ToolRequest{
		Name:  "worker",
		Input: &interfaces.ToolInput{CallID: "c2", Args: args},
	})
	require.NoError(t, err)
	resMap := outFail.Result.(map[string]any)
	require.Nil(t, resMap["output"])
	require.NotNil(t, resMap["failure"])
	require.Equal(t, int32(2), revoked.Load())
	require.Equal(t, int32(2), envCleaned.Load())

	// HandoffTools accepts GoalAnchor.required_writes.
	_, err = disp.Invoke(parentCtx, tools.ToolRequest{
		Name: "worker",
		Input: &interfaces.ToolInput{CallID: "c3", Args: map[string]any{
			"goal": map[string]any{
				"objective":       "writes check",
				"required_writes": []any{map[string]any{"scope": "orders", "key": "o1"}},
			},
		}},
	})
	require.NoError(t, err)
}

func TestHandoffToolsRejectsUnknownHandoffTarget(t *testing.T) {
	factory := func(context.Context) (tools.OwnedRunnable[any, *builder.AgentOutput], error) {
		return tools.OwnedRunnable[any, *builder.AgentOutput]{}, nil
	}
	tests := []struct {
		name    string
		members []Member
		want    []string
	}{
		{"拼错的目标", []Member{
			{Name: "triage", Description: "t", Version: "1", CanHandoffTo: []string{"revierwer"}, Factory: factory},
			{Name: "reviewer", Description: "r", Version: "1", Factory: factory},
		}, []string{`"triage"`, `"revierwer"`}},
		{"目标在后声明的成员也合法", []Member{
			{Name: "a", Description: "a", Version: "1", CanHandoffTo: []string{"b"}, Factory: factory},
			{Name: "b", Description: "b", Version: "1", CanHandoffTo: []string{"a"}, Factory: factory},
		}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := HandoffTools(tt.members...)
			if tt.want == nil {
				require.NoError(t, err)
				return
			}
			require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidConfig), "%v", err)
			for _, w := range tt.want {
				require.ErrorContains(t, err, w)
			}
		})
	}
}
