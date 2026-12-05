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
	"github.com/kart-io/goagent/core/observe"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

// Config is supplied by the host. Scope does not create default stores or
// quotas, and does not close these resources. Principal and Authority are the
// trusted identity and authority envelope Bind passes to
// interfaces.BindAuthority; Authority requires a valid Principal.
type Config struct {
	RunID     string
	SessionID string
	Journal   durable.Store
	Budget    *budget.Controller
	Timeout   time.Duration
	Observer  observe.Observer
	Tracer    trace.Tracer
	Principal interfaces.Principal
	Authority interfaces.AuthorityScope
	Clock     interfaces.Clock
	Errors    ErrorPolicy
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
	if typedNil(config.Journal) || typedNil(config.Observer) || typedNil(config.Tracer) || typedNil(config.Clock) {
		errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "execution: Journal、Observer、Tracer 或 Clock 不能为带类型的 nil"))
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
	if err := joinValidationErrors(errs); err != nil {
		return nil, err
	}
	config.Principal = config.Principal.Clone()
	config.Authority = config.Authority.Clone()
	if config.SessionID == "" {
		config.SessionID = config.RunID
	}
	if config.Clock == nil {
		config.Clock = interfaces.SystemClock()
	}
	return &Scope{config: config, valid: true}, nil
}

// Now returns the current time from the scope's instance-level clock.
func (s *Scope) Now() time.Time {
	if s == nil || s.config.Clock == nil {
		return time.Now()
	}
	return s.config.Clock.Now()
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
// if ctx already carries a binding, the Scope's must be within it. The returned cancel only cancels the derived context and does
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
	if id := tools.SessionIDFrom(ctx); id != "" && id != s.config.SessionID {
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
	ctx = tools.WithSessionID(ctx, s.config.SessionID)
	ctx = durable.WithExecutionKey(ctx, s.config.RunID)
	if s.config.Journal != nil {
		ctx = durable.WithJournal(ctx, s.config.Journal)
	}
	ctx = observe.WithRunID(ctx, s.config.RunID)
	if s.config.Observer != nil {
		ctx = observe.WithObserver(ctx, s.config.Observer)
	}
	if s.config.Tracer != nil {
		ctx = observe.WithTracer(ctx, s.config.Tracer)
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
// builds nor closes the agent. Callers should keep both settings afterwards
// and use the same agentID when rebuilding.
func ConfigureSpec(spec builder.Spec, s *Scope, agentID string) (builder.Spec, error) {
	if s == nil || !s.valid {
		return builder.Spec{}, agentErrors.Newf(agentErrors.KindInvalidConfig, "execution: Scope 尚未初始化")
	}
	if !validID(agentID) {
		return builder.Spec{}, agentErrors.Newf(agentErrors.KindInvalidInput, "execution: agentID 必须非空且无首尾空白")
	}
	spec.Config.SessionID = s.config.SessionID
	spec.Config.DurableScope = agentID
	spec.Config.AgentID = agentID
	return spec, nil
}
