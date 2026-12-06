package execution

import (
	"context"
	"time"

	"github.com/kart-io/goagent/builder"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/tools"
)

// HookExecutionGovernance is the built-in request hook name installed by
// NewGovernedSpec.
const HookExecutionGovernance = "execution/governance"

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

// NewGovernedSpec assembles a standard Spec with an explicit principal,
// budget, deadline, authorization and bounded admission. The host must use the same
// Scope.Bind for the run.
func NewGovernedSpec(client llm.Client, s *Scope, agentID string, registry *tools.Registry, cfg tools.DispatchConfig) (builder.Spec, GovernanceReport, error) {
	var errs []error
	if s == nil || !s.valid || client == nil || typedNil(client) || !validID(agentID) {
		errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "治理装配需要有效Scope、客户端和Agent身份"))
	}
	if s != nil && s.valid {
		if !s.config.Principal.Valid() {
			errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "治理装配需要Scope提供有效Principal"))
		}
		if s.config.Budget == nil {
			errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "治理装配需要显式根预算"))
		} else {
			limits := s.config.Budget.Configuration()
			if limits.MaxToolCalls < 1 || (s.config.Timeout <= 0 && limits.DeadlineUnixMilli <= 0) {
				errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "治理装配需要工具额度和根期限"))
			}
		}
	}
	if cfg.Authorization == nil || cfg.MaxAdmissionConcurrency < 1 || cfg.MaxQueued < 1 {
		errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "治理装配需要授权提供方和有限准入、排队额度"))
	}
	if client != nil && !typedNil(client) {
		if _, ok := client.(llm.ToolStreamClient); !ok {
			errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "治理工具循环需要ToolStreamClient"))
		}
	}
	if err := joinValidationErrors(errs); err != nil {
		return builder.Spec{}, GovernanceReport{}, err
	}
	limits := s.config.Budget.Configuration()
	check := func(ctx context.Context) error {
		bound, ok := FromContext(ctx)
		if !ok || bound != s {
			return agentErrors.Newf(agentErrors.KindInvalidConfig, "治理执行必须使用创建时的Scope.Bind上下文")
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
		return builder.Spec{}, GovernanceReport{}, err
	}
	report := GovernanceReport{RunID: s.RunID(), SessionID: s.SessionID(), AgentID: agentID, Journaled: s.config.Journal != nil, DurableBudget: s.config.Budget.IsDurable(), MaxModelRequests: limits.MaxModelRequests, MaxToolCalls: limits.MaxToolCalls, RootTimeout: s.config.Timeout, RootDeadlineUnixMilli: limits.DeadlineUnixMilli, Dispatch: d.Governance()}
	if len(report.Dispatch.ToolNames) == 0 {
		return builder.Spec{}, GovernanceReport{}, agentErrors.Newf(agentErrors.KindInvalidConfig, "治理工具循环至少需要一个已注册工具")
	}
	spec, err := ConfigureSpec(builder.Spec{Client: client, Dispatcher: d}, s, agentID)
	if err != nil {
		return builder.Spec{}, GovernanceReport{}, err
	}
	spec.Config.RequestHooks = append(spec.Config.RequestHooks, builder.HookRule[builder.RequestHook]{
		Spec: tools.HookSpec{Name: HookExecutionGovernance, Owner: builder.OwnerGoAgent},
		Hook: func(ctx context.Context, _ *builder.ModelRequest) error { return check(ctx) },
	})
	return spec, report, nil
}
