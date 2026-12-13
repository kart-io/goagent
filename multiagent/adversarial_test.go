package multiagent

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/observe"
	"github.com/kart-io/goagent/core/state"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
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
	require.Equal(t, agentErrors.KindInvalidConfig, agentErrors.KindOf(err))

	// Both client IDs empty and no independent source must fail.
	_, err = NewAdversarialReview(AdversarialReviewConfig{
		Generator: dummy,
		Critic:    dummy,
	})
	require.Equal(t, agentErrors.KindInvalidConfig, agentErrors.KindOf(err))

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

func TestAdversarialParseIssuesAndTrivial(t *testing.T) {
	var s sessions
	dummy := s.fake(func(context.Context, any) (any, error) { return "ok", nil })
	newReviewer := func(t *testing.T, mutate func(*AdversarialReviewConfig)) *AdversarialReviewer {
		cfg := AdversarialReviewConfig{Generator: dummy, Critic: dummy, IndependentRuleSet: "r"}
		if mutate != nil {
			mutate(&cfg)
		}
		r, err := NewAdversarialReview(cfg)
		require.NoError(t, err)
		return r
	}
	issue := ReviewIssue{Description: "d", Blocking: true}

	t.Run("parseIssues", func(t *testing.T) {
		parseErr := errors.New("parse")
		tests := []struct {
			name     string
			out      *builder.AgentOutput
			mutate   func(*AdversarialReviewConfig)
			want     []ReviewIssue
			wantErr  bool
			wantIs   error
			wantKind agentErrors.Kind
		}{
			{name: "nil 输出无问题", out: nil},
			{name: "nil Result 无问题", out: &builder.AgentOutput{}},
			{name: "字符串 JSON", out: &builder.AgentOutput{Result: `{"issues":[{"description":"d","blocking":true}]}`}, want: []ReviewIssue{issue}},
			{name: "结构化 Result", out: &builder.AgentOutput{Result: map[string]any{"issues": []map[string]any{{"description": "d", "blocking": true}}}}, want: []ReviewIssue{issue}},
			{name: "非法 JSON 报内部错误", out: &builder.AgentOutput{Result: "not json"}, wantErr: true, wantKind: agentErrors.KindInternal},
			{name: "无法编码的 Result", out: &builder.AgentOutput{Result: make(chan int)}, wantErr: true},
			{
				name: "自定义解析器优先",
				out:  &builder.AgentOutput{Result: "ignored"},
				mutate: func(c *AdversarialReviewConfig) {
					c.ParseIssues = func(*builder.AgentOutput) ([]ReviewIssue, error) { return []ReviewIssue{issue}, nil }
				},
				want: []ReviewIssue{issue},
			},
			{
				name: "自定义解析器错误原样返回",
				out:  &builder.AgentOutput{},
				mutate: func(c *AdversarialReviewConfig) {
					c.ParseIssues = func(*builder.AgentOutput) ([]ReviewIssue, error) { return nil, parseErr }
				},
				wantErr: true,
				wantIs:  parseErr,
			},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				got, err := newReviewer(t, tt.mutate).parseIssues(tt.out)
				if tt.wantErr {
					require.Error(t, err)
					if tt.wantIs != nil {
						require.ErrorIs(t, err, tt.wantIs)
					}
					if tt.wantKind != "" {
						require.Equal(t, tt.wantKind, agentErrors.KindOf(err))
					}
					return
				}
				require.NoError(t, err)
				require.Equal(t, tt.want, got)
			})
		}
	})

	t.Run("无法解析的 Critic 输出使 Run 失败", func(t *testing.T) {
		bad := s.fake(func(context.Context, any) (any, error) { return "garbage", nil })
		r := newReviewer(t, func(c *AdversarialReviewConfig) { c.Critic = bad })
		_, err := r.Run(context.Background(), HandoffPacket{})
		require.Equal(t, agentErrors.KindInternal, agentErrors.KindOf(err))
	})

	t.Run("isTrivial 决定零问题时是否可疑", func(t *testing.T) {
		tests := []struct {
			name   string
			result any
			mutate func(*AdversarialReviewConfig)
			want   ReviewVerdict
		}{
			{"空白字符串视为平凡", "  \n", nil, VerdictApproved},
			{"nil 结果视为平凡", nil, nil, VerdictApproved},
			{"非字符串结果视为非平凡", map[string]any{"k": 1}, nil, VerdictSuspicious},
			{"非空字符串视为非平凡", "text", nil, VerdictSuspicious},
			{"自定义判定认为平凡", "text", func(c *AdversarialReviewConfig) { c.IsTrivial = func(*builder.AgentOutput) bool { return true } }, VerdictApproved},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				gen := s.fake(func(context.Context, any) (any, error) { return tt.result, nil })
				critic := s.fake(func(context.Context, any) (any, error) { return `{"issues":[]}`, nil })
				r := newReviewer(t, func(c *AdversarialReviewConfig) {
					c.Generator, c.Critic = gen, critic
					if tt.mutate != nil {
						tt.mutate(c)
					}
				})
				res, err := r.Run(context.Background(), HandoffPacket{})
				require.NoError(t, err)
				require.Equal(t, tt.want, res.Verdict)
			})
		}
	})
}

func TestRunIsolatedFactoryErrorPaths(t *testing.T) {
	boom := errors.New("boom")
	closeErr := errors.New("close failed")
	tests := []struct {
		name     string
		factory  AgentFactory
		wantErrs []error
		wantKind agentErrors.Kind
	}{
		{
			name: "工厂失败时仍关闭会话并合并错误",
			factory: func(context.Context) (tools.OwnedRunnable[any, *builder.AgentOutput], error) {
				return tools.OwnedRunnable[any, *builder.AgentOutput]{Close: func(context.Context) error { return closeErr }}, boom
			},
			wantErrs: []error{boom, closeErr},
		},
		{
			name: "缺少 Runnable",
			factory: func(context.Context) (tools.OwnedRunnable[any, *builder.AgentOutput], error) {
				return tools.OwnedRunnable[any, *builder.AgentOutput]{}, nil
			},
			wantKind: agentErrors.KindInvalidConfig,
		},
		{
			name: "运行失败与关闭失败一并返回",
			factory: func(context.Context) (tools.OwnedRunnable[any, *builder.AgentOutput], error) {
				return tools.OwnedRunnable[any, *builder.AgentOutput]{
					Runnable: core.NewRunnableFunc(func(context.Context, any) (*builder.AgentOutput, error) { return nil, boom }),
					Close:    func(context.Context) error { return closeErr },
				}, nil
			},
			wantErrs: []error{boom, closeErr},
		},
		{
			name: "没有输出",
			factory: func(context.Context) (tools.OwnedRunnable[any, *builder.AgentOutput], error) {
				return tools.OwnedRunnable[any, *builder.AgentOutput]{
					Runnable: core.NewRunnableFunc(func(context.Context, any) (*builder.AgentOutput, error) { return nil, nil }),
				}, nil
			},
			wantKind: agentErrors.KindInternal,
		},
		{
			name: "成功但关闭失败仍报错",
			factory: func(context.Context) (tools.OwnedRunnable[any, *builder.AgentOutput], error) {
				return tools.OwnedRunnable[any, *builder.AgentOutput]{
					Runnable: core.NewRunnableFunc(func(context.Context, any) (*builder.AgentOutput, error) {
						return &builder.AgentOutput{Result: "r"}, nil
					}),
					Close: func(context.Context) error { return closeErr },
				}, nil
			},
			wantErrs: []error{closeErr},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := runIsolatedFactory(context.Background(), tt.factory, "in")
			require.Error(t, err)
			for _, want := range tt.wantErrs {
				require.ErrorIs(t, err, want)
			}
			if tt.wantKind != "" {
				require.Equal(t, tt.wantKind, agentErrors.KindOf(err))
			}
		})
	}
}

// 有 durable journal 时，生成器与评审者的执行键按轮次派生为 round/<n>/generator 与 round/<n>/critic；
// 没有 journal 时沿用调用方的执行键。
func TestAdversarialReviewDerivesRoundExecutionKeys(t *testing.T) {
	const parent = "review-parent"
	tests := []struct {
		name    string
		journal bool
	}{
		{"有 journal 按轮次派生子键", true},
		{"无 journal 沿用调用方执行键", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var genKeys, criticKeys []string
			var s sessions
			gen := s.fake(func(ctx context.Context, _ any) (any, error) {
				genKeys = append(genKeys, durable.ExecutionKey(ctx))
				return "draft", nil
			})
			critic := s.fake(func(ctx context.Context, _ any) (any, error) {
				criticKeys = append(criticKeys, durable.ExecutionKey(ctx))
				// 第一轮阻塞以触发第二轮。
				if len(criticKeys) == 1 {
					return `{"issues":[{"severity":"high","description":"fix","blocking":true}]}`, nil
				}
				return `{"issues":[{"severity":"low","description":"nit"}]}`, nil
			})
			rev, err := NewAdversarialReview(AdversarialReviewConfig{
				Generator: gen, Critic: critic, GeneratorClientID: "gen-model", CriticClientID: "critic-model", MaxRounds: 2,
			})
			require.NoError(t, err)

			ctx := durable.WithExecutionKey(context.Background(), parent)
			if tt.journal {
				store, err := durable.NewFileStore(t.TempDir())
				require.NoError(t, err)
				ctx = durable.WithJournal(ctx, store)
			}
			res, err := rev.Run(ctx, HandoffPacket{Goal: state.GoalAnchor{Objective: "draft"}})
			require.NoError(t, err)
			require.Equal(t, 2, res.Rounds)

			if !tt.journal {
				require.Equal(t, []string{parent, parent}, genKeys)
				require.Equal(t, []string{parent, parent}, criticKeys)
				return
			}
			require.Equal(t, []string{
				durable.ChildKey(parent, "round/1/generator"),
				durable.ChildKey(parent, "round/2/generator"),
			}, genKeys)
			require.Equal(t, []string{
				durable.ChildKey(parent, "round/1/critic"),
				durable.ChildKey(parent, "round/2/critic"),
			}, criticKeys)
			require.NotEqual(t, genKeys[0], genKeys[1])
			require.NotEqual(t, genKeys[0], criticKeys[0])
		})
	}
}
