// Package execution combines the session, journal, budget and observation
// configuration supplied by the host into one execution scope.
package execution

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"time"

	"go.opentelemetry.io/otel/trace"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/logging"
	"github.com/kart-io/goagent/core/observe"
	"github.com/kart-io/goagent/core/session"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
	"github.com/kart-io/goagent/tools"
)

// Config is supplied by the host. Scope does not create default stores or
// quotas, and does not close these resources. Principal and Authority are the
// trusted identity and authority envelope Bind passes to
// interfaces.BindAuthority; Authority requires a valid Principal.
type Config struct {
	RunID        string
	SessionID    string
	Journal      durable.Store
	SessionLog   session.Store
	Budget       *budget.Controller
	BudgetConfig *budget.Config
	UsageHook    budget.UsageHook
	Timeout      time.Duration
	Observer     observe.Observer
	Tracer       trace.Tracer
	Logger       logging.Logger
	Principal    interfaces.Principal
	Authority    interfaces.AuthorityScope
	Clock        interfaces.Clock
	Errors       ErrorPolicy
	Services     any
}

// Scope holds the immutable wiring of one logical execution. Each call binds
// it again from the host context.
type Scope struct {
	config Config
	valid  bool
}
type scopeKey struct{}

func typedNil(v any) bool {
	if v == nil {
		return false
	}
	switch reflect.ValueOf(v).Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return reflect.ValueOf(v).IsNil()
	}
	return false
}
func validID(id string) bool { return id != "" && strings.TrimSpace(id) == id }

func joinValidationErrors(errs []error) error {
	switch len(errs) {
	case 0:
		return nil
	case 1:
		return errs[0]
	default:
		return errors.Join(errs...)
	}
}

// NewScope validates identities, budget and optional components before
// execution, reporting all configuration problems at once. It does not access
// the store.
func NewScope(config Config) (*Scope, error) {
	var errs []error
	if !validID(config.RunID) {
		errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "execution: RunID 必须非空且无首尾空白（请在 execution.Config.RunID 中设置唯一运行标识）"))
	}
	if config.Timeout < 0 {
		errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "execution: Timeout 不能为负数"))
	}
	if typedNil(config.Journal) || typedNil(config.SessionLog) || typedNil(config.Observer) || typedNil(config.Tracer) || typedNil(config.Logger) || typedNil(config.Clock) {
		errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "execution: Journal、SessionLog、Observer、Tracer、Logger 或 Clock 不能为带类型的 nil"))
	}
	if config.Budget != nil && config.BudgetConfig != nil {
		errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "execution: Budget 与 BudgetConfig 不能同时设置"))
	}
	if !config.Principal.Valid() && (!reflect.ValueOf(config.Principal).IsZero() || !reflect.ValueOf(config.Authority).IsZero()) {
		errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "execution: 设置身份或权限时 Principal.Subject 不能为空"))
	}
	if config.Budget != nil && validID(config.RunID) {
		if config.Budget.Configuration().RootKey != config.RunID {
			errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "execution: 预算 RootKey 必须等于 RunID"))
		}
		if config.Journal != nil && !typedNil(config.Journal) && !config.Budget.IsDurable() {
			errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "execution: 绑定日志时必须使用持久预算（请改用 budget.NewDurable）"))
		}
	}
	if config.Clock == nil {
		config.Clock = interfaces.SystemClock()
	}
	created := config.Budget
	if config.Budget == nil && config.BudgetConfig != nil {
		var err error
		if created, err = newBudget(config); err != nil {
			errs = append(errs, err)
		}
	}
	if err := joinValidationErrors(errs); err != nil {
		return nil, err
	}
	config.Budget = created
	config.Principal = config.Principal.Clone()
	config.Authority = config.Authority.Clone()
	if config.SessionID == "" {
		config.SessionID = config.RunID
	}
	return &Scope{config: config, valid: true}, nil
}

// newBudget 由 BudgetConfig 创建控制器，不访问存储。
func newBudget(config Config) (*budget.Controller, error) {
	bcfg := *config.BudgetConfig
	if bcfg.RootKey == "" {
		bcfg.RootKey = config.RunID
	} else if bcfg.RootKey != config.RunID {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "execution: 预算 RootKey 必须等于 RunID")
	}
	if config.Journal != nil {
		return budget.NewDurable(bcfg, config.Journal, budget.WithClock(config.Clock))
	}
	return budget.New(bcfg, budget.WithClock(config.Clock))
}

// Clock returns the scope's instance-level clock.
func (s *Scope) Clock() interfaces.Clock {
	if s == nil || s.config.Clock == nil {
		return interfaces.SystemClock()
	}
	return s.config.Clock
}

// Now returns the current time from the scope's instance-level clock.
func (s *Scope) Now() time.Time {
	return s.Clock().Now()
}

// RunID returns the root run identity the host passes to a graph RunRequest.
func (s *Scope) RunID() string {
	if s == nil {
		return ""
	}
	return s.config.RunID
}

// SessionID returns the host session identity.
func (s *Scope) SessionID() string {
	if s == nil {
		return ""
	}
	return s.config.SessionID
}

// ExecutionKey returns the root durable execution key (same as RunID).
func (s *Scope) ExecutionKey() string { return s.RunID() }

// JournalStore returns the host durable journal Store, or nil if unset.
func (s *Scope) JournalStore() durable.Store {
	if s == nil {
		return nil
	}
	return s.config.Journal
}

// SessionLog returns the host session Store, or nil if unset.
func (s *Scope) SessionLog() session.Store {
	if s == nil {
		return nil
	}
	return s.config.SessionLog
}

// Logger returns the host Logger, or nil if unset.
func (s *Scope) Logger() logging.Logger {
	if s == nil {
		return nil
	}
	return s.config.Logger
}

// Budget returns the root budget controller, or nil if unset.
func (s *Scope) Budget() *budget.Controller {
	if s == nil {
		return nil
	}
	return s.config.Budget
}

// UsageHook returns the root usage notification hook, or nil if unset.
func (s *Scope) UsageHook() budget.UsageHook {
	if s == nil {
		return nil
	}
	return s.config.UsageHook
}

// Observer returns the read-only execution observer, or nil if unset.
func (s *Scope) Observer() observe.Observer {
	if s == nil {
		return nil
	}
	return s.config.Observer
}

// Tracer returns the OpenTelemetry tracer, or nil if unset.
func (s *Scope) Tracer() trace.Tracer {
	if s == nil {
		return nil
	}
	return s.config.Tracer
}

// Services returns the opaque host services container attached to this Scope.
func (s *Scope) Services() any {
	if s == nil {
		return nil
	}
	return s.config.Services
}

// ServicesOf extracts the host-supplied services value bound to ctx via Scope.
func ServicesOf[T any](ctx context.Context) (T, bool) {
	var zero T
	s, ok := FromContext(ctx)
	if !ok || s.config.Services == nil {
		return zero, false
	}
	v, ok := s.config.Services.(T)
	return v, ok
}

// FromContext returns the execution Scope bound to ctx by Scope.Bind.
func FromContext(ctx context.Context) (*Scope, bool) {
	if ctx == nil {
		return nil, false
	}
	s, ok := ctx.Value(scopeKey{}).(*Scope)
	return s, ok && s != nil && s.valid
}

// MustFromContext returns the Scope bound to ctx or panics with an actionable
// diagnostic explaining how to bind one.
func MustFromContext(ctx context.Context) *Scope {
	if s, ok := FromContext(ctx); ok {
		return s
	}
	panic("execution.MustFromContext 需要已绑定 Scope 的上下文：请传入 scope.Bind(ctx) 返回的 ctx，而不是 context.Background()")
}

// Bind binds the root execution key; graphs and agents still derive their own
// durable keys. With a valid Principal it also binds the identity and authority;
// if ctx already carries a binding, the Scope's must be within it. A configured
// Observer, Tracer or UsageHook replaces the one bound to ctx. The returned cancel only cancels the derived context and does
// not close the host's journal or observation resources.
func (s *Scope) Bind(ctx context.Context) (context.Context, context.CancelFunc, error) {
	if s == nil || !s.valid {
		return nil, nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "execution: Scope 尚未初始化（请通过 execution.NewScope 创建）")
	}
	if ctx == nil {
		return nil, nil, agentErrors.Newf(agentErrors.KindInvalidInput, "execution: context 不能为空")
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	var errs []error
	if ctx.Value(scopeKey{}) != nil {
		errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidInput, "execution: context 已绑定 Scope"))
	}
	if durable.JournalStore(ctx) != nil {
		errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidInput, "execution: context 已绑定日志"))
	}
	if key := durable.ExecutionKey(ctx); key != "" && key != s.config.RunID {
		errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidInput, "execution: 执行键冲突"))
	}
	// 委派时生成的默认会话让位给成员自己的 Scope。
	if id := tools.SessionIDFrom(ctx); id != "" && id != s.config.SessionID && !execscope.SessionPending(ctx) {
		errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidInput, "execution: 会话身份冲突"))
	}
	if id := observe.RunIDFromContext(ctx); id != "" && id != s.config.RunID {
		errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidInput, "execution: 观测 RunID 冲突"))
	}
	if c, ok := budget.FromContext(ctx); ok && c != s.config.Budget {
		errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidInput, "execution: 预算控制器冲突"))
	}
	if err := joinValidationErrors(errs); err != nil {
		return nil, nil, err
	}
	if s.config.Principal.Valid() {
		bound, err := interfaces.BindAuthority(ctx, s.config.Principal, s.config.Authority)
		if err != nil {
			return nil, nil, agentErrors.Wrap(err, agentErrors.KindPermissionDenied, "execution: 身份或权限超出宿主 context 已绑定的范围")
		}
		ctx = bound
	}
	ctx = context.WithValue(ctx, scopeKey{}, s)
	ctx = execscope.With(execscope.ClaimSession(ctx, s.config.SessionID), s)
	ctx = observe.WithRunID(ctx, s.config.RunID)
	// 若外层 ctx 已单独绑定 Observer/Tracer/UsageHook，且 Scope 显式覆盖了它们，则覆盖散装键以保持内层优先语义。
	if s.config.Observer != nil && observe.Enabled(ctx) {
		ctx = observe.WithObserver(ctx, s.config.Observer)
	}
	if s.config.Tracer != nil && observe.Enabled(ctx) {
		ctx = observe.WithTracer(ctx, s.config.Tracer)
	}
	if s.config.UsageHook != nil {
		ctx = budget.WithUsageHook(ctx, s.config.UsageHook)
	}
	if s.config.Logger != nil {
		ctx = observe.AddLogObserver(ctx, s.config.Logger)
	}
	var timeoutCancel context.CancelFunc
	if s.config.Timeout > 0 {
		ctx, timeoutCancel = context.WithTimeout(ctx, s.config.Timeout)
	}
	ctx, budgetCancel := budget.Bind(ctx, s.config.Budget)
	cancel := func() {
		budgetCancel()
		if timeoutCancel != nil {
			timeoutCancel()
		}
	}
	if err := ctx.Err(); err != nil {
		cancel()
		return nil, nil, err
	}
	return ctx, cancel, nil
}

// ConfigureSpec sets stable session and agent identities on spec; it neither
// builds nor closes the agent. When spec.Identity.DurableScope is empty it
// defaults to agentID; an already populated DurableScope is preserved so hosts
// with versioned scopes can keep their own durable namespace.
func ConfigureSpec(spec builder.Spec, s *Scope, agentID string) (builder.Spec, error) {
	if s == nil || !s.valid {
		return builder.Spec{}, agentErrors.Newf(agentErrors.KindInvalidConfig, "execution: Scope 尚未初始化")
	}
	if !validID(agentID) {
		return builder.Spec{}, agentErrors.Newf(agentErrors.KindInvalidInput, "execution: agentID 必须非空且无首尾空白")
	}
	spec.Identity.SessionID = s.config.SessionID
	if spec.Identity.DurableScope == "" {
		spec.Identity.DurableScope = agentID
	}
	spec.Identity.AgentID = agentID
	return spec, nil
}
