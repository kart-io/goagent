package multiagent

import (
	"context"
	"slices"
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

func TestHandoffToolsEnforcesCanHandoffToSelfCycleAndVisited(t *testing.T) {
	var receivedVisited []string
	okFactory := func(context.Context) (tools.OwnedRunnable[any, *builder.AgentOutput], error) {
		return tools.OwnedRunnable[any, *builder.AgentOutput]{
			Runnable: core.NewRunnableFunc(func(_ context.Context, in any) (*builder.AgentOutput, error) {
				if p, ok := in.(HandoffPacket); ok {
					receivedVisited = slices.Clone(p.Visited)
				}
				return &builder.AgentOutput{Result: "done"}, nil
			}),
		}, nil
	}

	ht, err := HandoffTools(
		Member{Name: "a", Description: "a", Version: "1", CanHandoffTo: []string{"b"}, Factory: okFactory},
		Member{Name: "b", Description: "b", Version: "1", Factory: okFactory},
		Member{Name: "c", Description: "c", Version: "1", Factory: okFactory},
	)
	require.NoError(t, err)

	ctrl, err := budget.New(budget.Config{RootKey: "handoff-test", Version: "v1", MaxModelRequests: 10, MaxToolCalls: 10, MaxAgentCalls: 10})
	require.NoError(t, err)
	ctx := budget.WithController(context.Background(), ctrl)

	// a -> c violates a.CanHandoffTo
	_, err = ht[2].Invoke(ctx, &interfaces.ToolInput{
		Args: map[string]any{
			"from_role": "a",
			"goal":      map[string]any{"objective": "test"},
		},
	})
	require.ErrorIs(t, err, ErrHandoffDenied)

	// b -> b self-handoff is detected as a cycle
	_, err = ht[1].Invoke(ctx, &interfaces.ToolInput{
		Args: map[string]any{
			"from_role": "b",
			"goal":      map[string]any{"objective": "test"},
		},
	})
	require.ErrorIs(t, err, ErrHandoffEscalated)

	// a -> b succeeds and records "a" in pkt.Visited
	_, err = ht[1].Invoke(ctx, &interfaces.ToolInput{
		Args: map[string]any{
			"from_role": "a",
			"goal":      map[string]any{"objective": "test"},
		},
	})
	require.NoError(t, err)
	require.Equal(t, []string{"a"}, receivedVisited)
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
