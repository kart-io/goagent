package execution

import (
	"context"
	"time"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/core/budget"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/tools"
)

// GovernanceReport is a snapshot of the governance wiring at creation time.
// Later Builder configuration is not reflected in it.
type GovernanceReport struct {
	RunID, SessionID, AgentID      string
	Journaled, DurableBudget       bool
	MaxModelRequests, MaxToolCalls int
	RootTimeout                    time.Duration
	RootDeadlineUnixMilli          int64
	Dispatch                       tools.DispatchGovernance
}

// NewGovernedBuilder assembles a standard Builder with an explicit principal,
// budget, deadline, authorization and bounded admission. The host must use the same
// Scope.Bind for the run.
func NewGovernedBuilder(client llm.Client, s *Scope, agentID string, registry *tools.Registry, cfg tools.DispatchConfig) (*builder.SimpleAgentBuilder, GovernanceReport, error) {
	if s == nil || !s.valid || client == nil || typedNil(client) || !validID(agentID) {
		return nil, GovernanceReport{}, agentErrors.Newf(agentErrors.CodeInvalidConfig, "治理装配需要有效Scope、客户端和Agent身份").WithComponent("execution").WithOperation("new_governed_builder")
	}
	if !s.config.Principal.Valid() {
		return nil, GovernanceReport{}, agentErrors.Newf(agentErrors.CodeInvalidConfig, "治理装配需要Scope提供有效Principal").WithComponent("execution").WithOperation("new_governed_builder")
	}
	if s.config.Budget == nil {
		return nil, GovernanceReport{}, agentErrors.Newf(agentErrors.CodeInvalidConfig, "治理装配需要显式根预算").WithComponent("execution").WithOperation("new_governed_builder")
	}
	limits := s.config.Budget.Configuration()
	if limits.MaxToolCalls < 1 || (s.config.Timeout <= 0 && limits.DeadlineUnixMilli <= 0) {
		return nil, GovernanceReport{}, agentErrors.Newf(agentErrors.CodeInvalidConfig, "治理装配需要工具额度和根期限").WithComponent("execution").WithOperation("new_governed_builder")
	}
	if cfg.Authorization == nil || cfg.MaxAdmissionConcurrency < 1 || cfg.MaxQueued < 1 {
		return nil, GovernanceReport{}, agentErrors.Newf(agentErrors.CodeInvalidConfig, "治理装配需要授权提供方和有限准入、排队额度").WithComponent("execution").WithOperation("new_governed_builder")
	}
	if _, ok := client.(llm.ToolStreamClient); !ok {
		return nil, GovernanceReport{}, agentErrors.Newf(agentErrors.CodeInvalidConfig, "治理工具循环需要ToolStreamClient").WithComponent("execution").WithOperation("new_governed_builder")
	}
	check := func(ctx context.Context) error {
		c, ok := budget.FromContext(ctx)
		if ctx.Value(scopeKey{}) != s || !ok || c != s.config.Budget || tools.SessionIDFrom(ctx) != s.SessionID() {
			return agentErrors.Newf(agentErrors.CodeInvalidConfig, "治理执行必须使用创建时的Scope.Bind上下文").WithComponent("execution").WithOperation("new_governed_builder")
		}
		return ctx.Err()
	}
	provider := cfg.Authorization
	cfg.Authorization = interfaces.AuthorizationFunc(func(ctx context.Context, req interfaces.AuthRequest) (interfaces.AuthResult, error) {
		if err := check(ctx); err != nil {
			return interfaces.AuthResult{}, err
		}
		return provider.AuthorizeTool(ctx, req)
	})
	d, err := tools.NewDispatcher(registry, cfg)
	if err != nil {
		return nil, GovernanceReport{}, err
	}
	report := GovernanceReport{RunID: s.RunID(), SessionID: s.SessionID(), AgentID: agentID, Journaled: s.config.Journal != nil, DurableBudget: s.config.Budget.IsDurable(), MaxModelRequests: limits.MaxModelRequests, MaxToolCalls: limits.MaxToolCalls, RootTimeout: s.config.Timeout, RootDeadlineUnixMilli: limits.DeadlineUnixMilli, Dispatch: d.Governance()}
	if len(report.Dispatch.ToolNames) == 0 {
		return nil, GovernanceReport{}, agentErrors.Newf(agentErrors.CodeInvalidConfig, "治理工具循环至少需要一个已注册工具").WithComponent("execution").WithOperation("new_governed_builder")
	}
	b, err := ConfigureBuilder(builder.NewSimpleBuilder(client).WithDispatcher(d), s, agentID)
	if err != nil {
		return nil, GovernanceReport{}, err
	}
	b.WithRequestHook(tools.HookSpec{Name: "execution/governance", Owner: "goagent"}, func(ctx context.Context, _ *builder.ModelRequest) error { return check(ctx) })
	return b, report, nil
}
