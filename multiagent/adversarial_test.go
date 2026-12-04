package multiagent

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/core/observe"
	"github.com/kart-io/goagent/core/state"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
)

type captureObserver struct {
	mu     sync.Mutex
	events []observe.Event
}

func (o *captureObserver) Observe(_ context.Context, e observe.Event) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.events = append(o.events, e)
}

func TestAdversarialReviewIndependenceEnforcement(t *testing.T) {
	var s sessions
	dummy := s.fake(func(context.Context, any) (any, error) { return "ok", nil })

	// Same client ID without independent data source or rule set must fail construction.
	_, err := NewAdversarialReview(AdversarialReviewConfig{
		Generator:         dummy,
		Critic:            dummy,
		GeneratorClientID: "gpt-5",
		CriticClientID:    "gpt-5",
	})
	require.Equal(t, agentErrors.CodeInvalidConfig, agentErrors.GetCode(err))

	// Both client IDs empty and no independent source must fail.
	_, err = NewAdversarialReview(AdversarialReviewConfig{
		Generator: dummy,
		Critic:    dummy,
	})
	require.Equal(t, agentErrors.CodeInvalidConfig, agentErrors.GetCode(err))

	// Distinct model clients succeed.
	_, err = NewAdversarialReview(AdversarialReviewConfig{
		Generator:         dummy,
		Critic:            dummy,
		GeneratorClientID: "model-a",
		CriticClientID:    "model-b",
	})
	require.NoError(t, err)

	// Same client with IndependentDataSource succeeds.
	_, err = NewAdversarialReview(AdversarialReviewConfig{
		Generator:             dummy,
		Critic:                dummy,
		GeneratorClientID:     "model-a",
		CriticClientID:        "model-a",
		IndependentDataSource: "ledger-db",
	})
	require.NoError(t, err)

	// Same client with IndependentRuleSet succeeds.
	_, err = NewAdversarialReview(AdversarialReviewConfig{
		Generator:          dummy,
		Critic:             dummy,
		IndependentRuleSet: "compliance-v2",
	})
	require.NoError(t, err)
}

func TestAdversarialReviewVerdictsRedFlagAndObserve(t *testing.T) {
	cases := []struct {
		name         string
		criticJSON   string
		wantVerdict  ReviewVerdict
		wantPath     string
		wantIssueLen int
	}{
		{
			name:         "zero issues on non-trivial output flagged suspicious",
			criticJSON:   `{"issues":[]}`,
			wantVerdict:  VerdictSuspicious,
			wantPath:     "issues_per_turn=0",
			wantIssueLen: 0,
		},
		{
			name:         "blocking issue blocks review",
			criticJSON:   `{"issues":[{"severity":"high","description":"missing check","blocking":true}]}`,
			wantVerdict:  VerdictBlocked,
			wantPath:     "issues_per_turn=1",
			wantIssueLen: 1,
		},
		{
			name:         "non-blocking issue approves review",
			criticJSON:   `{"issues":[{"severity":"low","description":"minor wording","blocking":false}]}`,
			wantVerdict:  VerdictApproved,
			wantPath:     "issues_per_turn=1",
			wantIssueLen: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var s sessions
			gen := s.fake(func(context.Context, any) (any, error) { return "detailed business proposal", nil })
			critic := s.fake(func(ctx context.Context, _ any) (any, error) {
				scope, ok := interfaces.AuthorityScopeFrom(ctx)
				require.True(t, ok)
				require.Equal(t, []string{"read_only"}, scope.AllowedTools)
				return tc.criticJSON, nil
			})
			rev, err := NewAdversarialReview(AdversarialReviewConfig{
				Generator:         gen,
				Critic:            critic,
				GeneratorClientID: "gen-model",
				CriticClientID:    "critic-model",
				CriticScope:       interfaces.AuthorityScope{AllowedTools: []string{"read_only"}},
			})
			require.NoError(t, err)

			obs := &captureObserver{}
			ctx := observe.WithObserver(context.Background(), obs)
			pkt := HandoffPacket{
				HandoffID: "rev-1",
				Goal:      state.GoalAnchor{GoalID: "g1", Objective: "draft proposal"},
			}
			res, err := rev.Run(ctx, pkt)
			require.NoError(t, err)
			require.Equal(t, tc.wantVerdict, res.Verdict)
			require.Len(t, res.Issues, tc.wantIssueLen)
			require.Equal(t, "detailed business proposal", res.Output.Result)

			found := false
			for _, ev := range obs.events {
				if ev.Type == "adversarial_review" {
					found = true
					require.Equal(t, tc.wantPath, ev.Path)
					require.Equal(t, string(tc.wantVerdict), ev.ErrorKind)
				}
			}
			require.True(t, found, "expected adversarial_review observe event")
		})
	}
}

func TestTopologyMetadataPreservation(t *testing.T) {
	s1 := mark("triage").WithMeta(StepMeta{Role: "triage", Owner: "cs-team", Acceptance: "routed"})
	s2 := mark("refund").WithMeta(StepMeta{DesignPattern: "C1", Role: "refund", Owner: "fin-team", Acceptance: "receipt"})
	meta := TopologyMetadata("RouterSupervisor", s1, s2)
	require.Equal(t, StepMeta{DesignPattern: "RouterSupervisor", Role: "triage", Owner: "cs-team", Acceptance: "routed"}, meta["triage"])
	require.Equal(t, StepMeta{DesignPattern: "C1", Role: "refund", Owner: "fin-team", Acceptance: "receipt"}, meta["refund"])
	// Verify builder.AgentOutput type import stays aligned.
	var _ *builder.AgentOutput
}

func TestAdversarialReviewFeedbackLoopRevisesOnBlock(t *testing.T) {
	var s sessions
	genRound := 0
	var seenRejected [][]string
	gen := s.fake(func(_ context.Context, in any) (any, error) {
		genRound++
		pkt := in.(HandoffPacket)
		seenRejected = append(seenRejected, append([]string(nil), pkt.RejectedPaths...))
		if genRound == 1 {
			return "draft v1", nil
		}
		return "draft v2 fixed", nil
	})
	criticRound := 0
	critic := s.fake(func(_ context.Context, in any) (any, error) {
		criticRound++
		m := in.(map[string]any)
		if criticRound == 1 {
			require.Equal(t, "draft v1", m["candidate_output"])
			return `{"issues":[{"severity":"high","description":"missing limit check","blocking":true}]}`, nil
		}
		require.Equal(t, "draft v2 fixed", m["candidate_output"])
		return `{"issues":[{"severity":"low","description":"nit","blocking":false}]}`, nil
	})
	rev, err := NewAdversarialReview(AdversarialReviewConfig{
		Generator:         gen,
		Critic:            critic,
		GeneratorClientID: "gen",
		CriticClientID:    "critic",
		MaxRounds:         2,
	})
	require.NoError(t, err)
	res, err := rev.Run(context.Background(), HandoffPacket{Goal: state.GoalAnchor{Objective: "write policy"}})
	require.NoError(t, err)
	require.Equal(t, VerdictApproved, res.Verdict)
	require.Equal(t, 2, res.Rounds)
	require.Equal(t, "draft v2 fixed", res.Output.Result)
	require.Empty(t, seenRejected[0])
	require.Len(t, seenRejected[1], 1)
	require.Contains(t, seenRejected[1][0], "missing limit check")
}
