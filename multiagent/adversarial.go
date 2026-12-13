package multiagent

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/codec/json"
	shared "github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/observe"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
)

// ReviewVerdict is the outcome of an independent adversarial review (C3).
type ReviewVerdict string

const (
	// VerdictApproved indicates the critic found no blocking issues (and at
	// least one non-blocking observation or trivial output).
	VerdictApproved ReviewVerdict = "approved"
	// VerdictBlocked indicates the critic raised at least one blocking issue.
	VerdictBlocked ReviewVerdict = "blocked"
	// VerdictSuspicious flags a red-flag review where the critic reported zero
	// issues on a non-trivial generator output (potential rubber-stamp).
	VerdictSuspicious ReviewVerdict = "suspicious"
)

// ReviewIssue is one structured finding reported by the critic.
type ReviewIssue struct {
	Severity    string `json:"severity,omitempty"`
	Description string `json:"description"`
	Evidence    string `json:"evidence,omitempty"`
	Blocking    bool   `json:"blocking,omitzero"`
}

// ReviewResult is the structured output of AdversarialReview.Run.
type ReviewResult struct {
	Verdict ReviewVerdict        `json:"verdict"`
	Output  *builder.AgentOutput `json:"-"`
	Issues  []ReviewIssue        `json:"issues,omitempty"`
	Rounds  int                  `json:"rounds"`
}

// AdversarialReviewConfig configures an independent Generator/Critic review (C3).
// Construction enforces declared independence: Generator and Critic must either
// use distinct model clients (GeneratorClientID != CriticClientID, both non-empty)
// or declare an IndependentDataSource or IndependentRuleSet.
type AdversarialReviewConfig struct {
	Generator AgentFactory
	Critic    AgentFactory
	// Independence declaration (at least one required):
	//   - distinct non-empty GeneratorClientID and CriticClientID, OR
	//   - non-empty IndependentDataSource, OR
	//   - non-empty IndependentRuleSet.
	GeneratorClientID     string
	CriticClientID        string
	IndependentDataSource string
	IndependentRuleSet    string
	// CriticScope optionally narrows the critic's authority scope.
	CriticScope interfaces.AuthorityScope
	// ParseIssues extracts structured issues from the critic's output.
	// When nil, the default parser decodes JSON {"issues": [...]}.
	ParseIssues func(*builder.AgentOutput) ([]ReviewIssue, error)
	// IsTrivial reports whether a generator output is trivial (exempt from the
	// zero-issue suspicious red-flag). Default treats any non-empty output as
	// non-trivial.
	IsTrivial func(*builder.AgentOutput) bool
	// MaxRounds bounds review iterations; <= 0 defaults to 1.
	MaxRounds int
}

// AdversarialReviewer runs Generator and Critic in isolated contexts with
// independent validation and red-flag detection (C3).
type AdversarialReviewer struct {
	cfg AdversarialReviewConfig
}

// NewAdversarialReview validates independence requirements and returns an
// AdversarialReviewer.
func NewAdversarialReview(cfg AdversarialReviewConfig) (*AdversarialReviewer, error) {
	if cfg.Generator == nil || cfg.Critic == nil {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "%s: %s: %s", "multiagent", "adversarial_review", "AdversarialReview 需要 Generator 与 Critic")
	}
	distinctModels := cfg.GeneratorClientID != "" && cfg.CriticClientID != "" && cfg.GeneratorClientID != cfg.CriticClientID
	independentSource := strings.TrimSpace(cfg.IndependentDataSource) != "" || strings.TrimSpace(cfg.IndependentRuleSet) != ""
	if !distinctModels && !independentSource {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "%s: %s: %s", "multiagent", "adversarial_review", "Critic 与 Generator 必须声明独立性来源（不同模型客户端，或独立数据源/规则集）")
	}
	if cfg.MaxRounds <= 0 {
		cfg.MaxRounds = 1
	}
	cfg.CriticScope = cfg.CriticScope.Clone()
	return &AdversarialReviewer{cfg: cfg}, nil
}

// Run executes Generator on pkt, then invokes Critic in an isolated context
// receiving only the HandoffPacket and the generated output (never generator
// internal history). When VerdictBlocked is returned and MaxRounds > 1,
// blocking issues are appended to pkt.RejectedPaths and fed back to Generator
// for revision before the next Critic pass. Each round records issues_per_turn
// via observe.Emit.
func (r *AdversarialReviewer) Run(ctx context.Context, pkt HandoffPacket) (*ReviewResult, error) {
	if r == nil {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "%s: %s: %s", "multiagent", "adversarial_review", "AdversarialReviewer 不能为空")
	}
	genPkt := pkt.Clone()
	criticMember := Member{Name: "critic", RoleScope: r.cfg.CriticScope}
	var (
		genOut     *builder.AgentOutput
		lastIssues []ReviewIssue
		verdict    ReviewVerdict
		rounds     int
	)
	parentKey := durable.ExecutionKey(ctx)
	hasJournal := durable.HasJournal(ctx)
	for round := 1; round <= r.cfg.MaxRounds; round++ {
		rounds = round
		genCtx := ctx
		criticBaseCtx := ctx
		if hasJournal {
			genCtx = durable.WithExecutionKey(ctx, durable.ChildKey(parentKey, fmt.Sprintf("round/%d/generator", round)))
			criticBaseCtx = durable.WithExecutionKey(ctx, durable.ChildKey(parentKey, fmt.Sprintf("round/%d/critic", round)))
		}
		var err error
		genOut, err = runIsolatedFactory(genCtx, r.cfg.Generator, genPkt)
		if err != nil {
			return nil, err
		}
		criticPkt := genPkt.Clone()
		criticPkt.FromRole = "generator"
		criticPkt.ToRole = "critic"
		criticPkt.DelegatedScope = criticPkt.DelegatedScope.Narrow(r.cfg.CriticScope)

		criticCtx, cleanup, isoErr := IsolateMember(criticBaseCtx, criticMember, criticPkt)
		if isoErr != nil {
			return nil, isoErr
		}
		criticInput := map[string]any{
			"handoff":          criticPkt,
			"candidate_output": genOut.Result,
		}
		criticOut, runErr := runIsolatedFactory(criticCtx, r.cfg.Critic, criticInput)
		cleanErr := cleanup(ctx)
		if runErr != nil {
			return nil, errors.Join(runErr, cleanErr)
		}
		if cleanErr != nil {
			return nil, cleanErr
		}
		issues, parseErr := r.parseIssues(criticOut)
		if parseErr != nil {
			return nil, parseErr
		}
		lastIssues = issues
		verdict = r.classifyVerdict(genOut, issues)
		observe.Emit(ctx, observe.Event{
			Type:      "adversarial_review",
			Path:      fmt.Sprintf("issues_per_turn=%d", len(issues)),
			ErrorKind: string(verdict),
		})
		if verdict != VerdictBlocked {
			break
		}
		for _, issue := range issues {
			if issue.Blocking {
				genPkt.RejectedPaths = append(genPkt.RejectedPaths, fmt.Sprintf("round %d critic: %s", round, issue.Description))
			}
		}
	}
	return &ReviewResult{
		Verdict: verdict,
		Output:  genOut,
		Issues:  lastIssues,
		Rounds:  rounds,
	}, nil
}

func (r *AdversarialReviewer) parseIssues(out *builder.AgentOutput) ([]ReviewIssue, error) {
	if r.cfg.ParseIssues != nil {
		return r.cfg.ParseIssues(out)
	}
	if out == nil || out.Result == nil {
		return nil, nil
	}
	var raw []byte
	if s, ok := out.Result.(string); ok {
		raw = []byte(s)
	} else {
		var err error
		raw, err = json.Marshal(out.Result)
		if err != nil {
			return nil, err
		}
	}
	var payload struct {
		Issues []ReviewIssue `json:"issues"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, agentErrors.Wrap(err, agentErrors.KindInternal, "无法解析 Critic 输出的 issues 列表")
	}
	return payload.Issues, nil
}

func (r *AdversarialReviewer) classifyVerdict(genOut *builder.AgentOutput, issues []ReviewIssue) ReviewVerdict {
	for _, issue := range issues {
		if issue.Blocking {
			return VerdictBlocked
		}
	}
	if len(issues) == 0 && !r.isTrivial(genOut) {
		return VerdictSuspicious
	}
	return VerdictApproved
}

func (r *AdversarialReviewer) isTrivial(out *builder.AgentOutput) bool {
	if r.cfg.IsTrivial != nil {
		return r.cfg.IsTrivial(out)
	}
	if out == nil || out.Result == nil {
		return true
	}
	if s, ok := out.Result.(string); ok {
		return strings.TrimSpace(s) == ""
	}
	return false
}

func runIsolatedFactory(ctx context.Context, factory AgentFactory, input any) (out *builder.AgentOutput, err error) {
	owned, err := factory(ctx)
	if owned.Close != nil {
		defer func() {
			cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shared.DefaultSessionCleanupTimeout)
			defer cancel()
			err = errors.Join(err, owned.Close(cleanCtx))
		}()
	}
	if err != nil {
		return nil, err
	}
	if isNil(owned.Runnable) {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "%s: %s: %s", "multiagent", "adversarial_review", "会话需要 Runnable")
	}
	out, err = owned.Runnable.Invoke(ctx, input)
	if err != nil {
		return nil, err
	}
	if out == nil {
		return nil, agentErrors.New(agentErrors.KindInternal, "会话没有返回输出")
	}
	return out, nil
}
