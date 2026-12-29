package execution_test

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/logging"
	"github.com/kart-io/goagent/core/observe"
	"github.com/kart-io/goagent/core/session"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/execution"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

type sink struct{ events []observe.Event }

func (s *sink) Observe(_ context.Context, e observe.Event) { s.events = append(s.events, e) }

type (
	nilStore  struct{ durable.Store }
	nilTracer struct{ trace.Tracer }
)

func TestScopeConfiguration(t *testing.T) {
	var store *nilStore
	var observer *sink
	var tracer *nilTracer
	memory, err := budget.New(budget.Config{RootKey: "run", Version: "v1", MaxModelRequests: 2})
	require.NoError(t, err)
	journal, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	for _, cfg := range []execution.Config{
		{},
		{RunID: " run"},
		{RunID: "run "},
		{RunID: "run", Timeout: -1},
		{RunID: "other", Budget: memory},
		{RunID: "run", Journal: journal, Budget: memory},
		{RunID: "run", Journal: store},
		{RunID: "run", Observer: observer},
		{RunID: "run", Tracer: tracer},
		{RunID: "run", Principal: interfaces.Principal{TenantID: "t1"}},
		{RunID: "run", Authority: interfaces.AuthorityScope{AllowedTools: []string{"read"}}},
	} {
		_, err := execution.NewScope(cfg)
		require.Error(t, err, "%+v", cfg)
	}
	s, err := execution.NewScope(execution.Config{RunID: "run"})
	require.NoError(t, err)
	require.Equal(t, "run", s.RunID())
	require.Equal(t, "run", s.SessionID())
}

func TestScopeBindRejectsConflicts(t *testing.T) {
	controller, err := budget.New(budget.Config{RootKey: "run", Version: "v1", MaxModelRequests: 2})
	require.NoError(t, err)
	other, err := budget.New(controller.Configuration())
	require.NoError(t, err)
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	s, err := execution.NewScope(execution.Config{RunID: "run", SessionID: "session", Budget: controller})
	require.NoError(t, err)
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, ctx := range []context.Context{nil, canceled, durable.WithExecutionKey(context.Background(), "other"), tools.WithSessionID(context.Background(), "other"), observe.WithRunID(context.Background(), "other"), budget.WithController(context.Background(), other), durable.WithJournal(context.Background(), store)} {
		bound, done, err := s.Bind(ctx)
		require.Error(t, err)
		require.Nil(t, bound)
		require.Nil(t, done)
	}
	_, _, err = (&execution.Scope{}).Bind(context.Background())
	require.Error(t, err)
	var empty *execution.Scope
	_, _, err = empty.Bind(context.Background())
	require.Error(t, err)
	ctx := tools.WithSessionID(durable.WithExecutionKey(observe.WithRunID(context.Background(), "run"), "run"), "session")
	ctx = budget.WithController(ctx, controller)
	bound, done, err := s.Bind(ctx)
	require.NoError(t, err)
	defer done()
	require.Equal(t, "run", durable.ExecutionKey(bound))
	require.Equal(t, "session", tools.SessionIDFrom(bound))
	require.Equal(t, "run", observe.RunIDFromContext(bound))
	actual, ok := budget.FromContext(bound)
	require.True(t, ok)
	require.Same(t, controller, actual)
	_, _, err = s.Bind(bound)
	require.Error(t, err)
	second, err := execution.NewScope(execution.Config{RunID: "run", SessionID: "session", Budget: controller})
	require.NoError(t, err)
	_, _, err = second.Bind(bound)
	require.Error(t, err)
}

func TestScopeDeadlineAndObservation(t *testing.T) {
	for _, which := range []string{"parent", "timeout", "budget"} {
		t.Run(which, func(t *testing.T) {
			now := time.Now()
			parentDeadline := now.Add(time.Hour)
			timeout := 2 * time.Hour
			budgetDeadline := now.Add(3 * time.Hour).Truncate(time.Millisecond)
			var expected time.Time
			switch which {
			case "parent":
				expected = parentDeadline
			case "timeout":
				timeout = time.Minute
			case "budget":
				budgetDeadline = now.Add(time.Minute).Truncate(time.Millisecond)
				expected = budgetDeadline
			}
			parent, done := context.WithDeadline(context.Background(), parentDeadline)
			defer done()
			c, err := budget.New(budget.Config{RootKey: "run", Version: "v1", MaxModelRequests: 1, DeadlineUnixMilli: budgetDeadline.UnixMilli()})
			require.NoError(t, err)
			start := time.Now()
			s, err := execution.NewScope(execution.Config{RunID: "run", Budget: c, Timeout: timeout})
			require.NoError(t, err)
			ctx, cancel, err := s.Bind(parent)
			require.NoError(t, err)
			defer cancel()
			deadline, ok := ctx.Deadline()
			require.True(t, ok)
			if which == "timeout" {
				require.WithinDuration(t, start.Add(timeout), deadline, time.Second)
			} else {
				require.Equal(t, expected, deadline)
			}
		})
	}
	inherited, explicit := &sink{}, &sink{}
	inheritedTracer := noop.NewTracerProvider().Tracer("parent")
	explicitTracer := noop.NewTracerProvider().Tracer("explicit")
	parent := observe.WithTracer(observe.WithObserver(context.Background(), inherited), inheritedTracer)
	for _, override := range []bool{false, true} {
		cfg := execution.Config{RunID: "run"}
		if override {
			cfg.Observer = explicit
			cfg.Tracer = explicitTracer
		}
		s, err := execution.NewScope(cfg)
		require.NoError(t, err)
		ctx, cancel, err := s.Bind(parent)
		require.NoError(t, err)
		_, end := observe.Start(ctx, observe.Event{Type: "test"})
		end(nil, false)
		cancel()
		if override {
			require.Equal(t, explicitTracer, observe.TracerFromContext(ctx))
			require.Len(t, explicit.events, 2)
		} else {
			require.Equal(t, inheritedTracer, observe.TracerFromContext(ctx))
		}
	}
	require.Len(t, inherited.events, 2)
}

// Store 的动态值可以不可比较；Scope 不比较宿主 Store 的身份。
type uncomparableStore struct {
	durable.Store
	values []string
}

func TestScopeJournalAndPersistentBudget(t *testing.T) {
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	controller, err := budget.NewDurable(budget.Config{RootKey: "run", Version: "v1", MaxModelRequests: 1}, store)
	require.NoError(t, err)
	for _, withJournal := range []bool{false, true} {
		config := execution.Config{RunID: "run", Budget: controller}
		if withJournal {
			config.Journal = store
		}
		scope, err := execution.NewScope(config)
		require.NoError(t, err)
		ctx, cancel, err := scope.Bind(context.Background())
		require.NoError(t, err)
		if withJournal {
			require.Same(t, store, durable.JournalStore(ctx))
		} else {
			require.Nil(t, durable.JournalStore(ctx))
		}
		cancel()
		require.ErrorIs(t, ctx.Err(), context.Canceled)
		var typedNil *nilStore
		for _, prebound := range []durable.Store{store, typedNil, uncomparableStore{Store: store, values: []string{"a"}}} {
			_, _, err := scope.Bind(durable.WithJournal(context.Background(), prebound))
			require.Error(t, err)
		}
	}
	// 预算已过期时，Bind 保留 context 的截止错误且不返回可运行 context。
	expired, err := budget.New(budget.Config{RootKey: "run", Version: "v1", MaxModelRequests: 1, DeadlineUnixMilli: time.Now().Add(-time.Second).UnixMilli()})
	require.NoError(t, err)
	scope, err := execution.NewScope(execution.Config{RunID: "run", Budget: expired})
	require.NoError(t, err)
	ctx, cancel, err := scope.Bind(context.Background())
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Nil(t, ctx)
	require.Nil(t, cancel)
	canceled, stop := context.WithCancel(context.Background())
	stop()
	_, _, err = scope.Bind(canceled)
	require.ErrorIs(t, err, context.Canceled)
}

func TestScopeSessionIsolationAndFreshBindings(t *testing.T) {
	for _, id := range []string{"one", "two"} {
		scope, err := execution.NewScope(execution.Config{RunID: id})
		require.NoError(t, err)
		for i := 0; i < 2; i++ {
			ctx, cancel, err := scope.Bind(context.Background())
			require.NoError(t, err)
			require.Equal(t, id, tools.SessionIDFrom(ctx))
			require.Equal(t, id, observe.RunIDFromContext(ctx))
			require.Equal(t, id, durable.ExecutionKey(ctx))
			_, ok := budget.FromContext(ctx)
			require.False(t, ok)
			cancel()
		}
	}
}

func TestScopeBindAuthority(t *testing.T) {
	principal := interfaces.Principal{Subject: "u1", TenantID: "t1", Roles: []string{"ops"}}
	authority := interfaces.AuthorityScope{AllowedTools: []string{"read"}, MaxRiskLevel: interfaces.DangerMedium}
	cfg := execution.Config{RunID: "run", Principal: principal.Clone(), Authority: authority.Clone()}
	s, err := execution.NewScope(cfg)
	require.NoError(t, err)
	// NewScope 保存副本，宿主之后修改切片不影响 Scope。
	cfg.Principal.Roles[0] = "admin"
	cfg.Authority.AllowedTools[0] = "write"

	host := func(p interfaces.Principal, a interfaces.AuthorityScope) context.Context {
		ctx, err := interfaces.BindAuthority(context.Background(), p, a)
		require.NoError(t, err)
		return ctx
	}
	tests := []struct {
		name string
		ctx  context.Context
		ok   bool
	}{
		{"宿主未绑定时 Scope 成为根绑定", context.Background(), true},
		{"宿主绑定更宽时 Scope 收窄", host(interfaces.Principal{Subject: "u1", TenantID: "t1", Roles: []string{"ops", "dev"}}, interfaces.AuthorityScope{}), true},
		{"宿主绑定了其他主体", host(interfaces.Principal{Subject: "u2", TenantID: "t1", Roles: []string{"ops"}}, interfaces.AuthorityScope{}), false},
		{"Scope 权限比宿主绑定更宽", host(principal, interfaces.AuthorityScope{AllowedTools: []string{"read"}, MaxRiskLevel: interfaces.DangerLow}), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bound, done, err := s.Bind(tt.ctx)
			if !tt.ok {
				require.True(t, agentErrors.IsKind(err, agentErrors.KindPermissionDenied), err)
				var be *interfaces.AuthorityBindingError
				require.ErrorAs(t, err, &be)
				require.Nil(t, bound)
				require.Nil(t, done)
				return
			}
			require.NoError(t, err)
			defer done()
			got, ok := interfaces.PrincipalFrom(bound)
			require.True(t, ok)
			require.Equal(t, principal, got)
			scope, ok := interfaces.AuthorityScopeFrom(bound)
			require.True(t, ok)
			require.Equal(t, authority, scope)
		})
	}

	plain, err := execution.NewScope(execution.Config{RunID: "run"})
	require.NoError(t, err)
	bound, done, err := plain.Bind(context.Background())
	require.NoError(t, err)
	defer done()
	_, ok := interfaces.PrincipalFrom(bound)
	require.False(t, ok, "未配置 Principal 时不写入身份")
}

// 全部字段设置时访问器原样返回宿主传入的值；零值与 nil 接收者返回安全默认。
func TestScopeAccessors(t *testing.T) {
	journal, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	sess := session.NewMemoryStore()
	obs := &sink{}
	tracer := noop.NewTracerProvider().Tracer("t")
	logger := logging.Discard()
	fixed := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	clock := interfaces.ClockFunc(func() time.Time { return fixed })
	hookCalled := 0
	hook := budget.UsageHook(func(context.Context, budget.UsageEvent) { hookCalled++ })
	ctrl, err := budget.NewDurable(budget.Config{RootKey: "run", Version: "v1", MaxModelRequests: 2}, journal)
	require.NoError(t, err)
	services := &hostServices{Tenant: "t1"}

	full, err := execution.NewScope(execution.Config{
		RunID: "run", SessionID: "sess", Journal: journal, SessionLog: sess,
		Budget: ctrl, UsageHook: hook, Observer: obs, Tracer: tracer,
		Logger: logger, Clock: clock, Services: services,
	})
	require.NoError(t, err)
	require.Equal(t, "run", full.RunID())
	require.Equal(t, "run", full.ExecutionKey())
	require.Equal(t, "sess", full.SessionID())
	require.Same(t, journal, full.JournalStore())
	require.Same(t, sess, full.SessionLog())
	require.Same(t, ctrl, full.Budget())
	require.Same(t, obs, full.Observer())
	require.Equal(t, tracer, full.Tracer())
	require.Equal(t, logger, full.Logger())
	require.Same(t, services, full.Services())
	require.Equal(t, fixed, full.Now())
	require.Equal(t, fixed, full.Clock().Now())
	full.UsageHook()(context.Background(), budget.UsageEvent{})
	require.Equal(t, 1, hookCalled)

	minimal, err := execution.NewScope(execution.Config{RunID: "run"})
	require.NoError(t, err)
	var nilScope *execution.Scope
	for name, s := range map[string]*execution.Scope{"未设置": minimal, "nil 接收者": nilScope} {
		t.Run(name, func(t *testing.T) {
			require.Nil(t, s.JournalStore())
			require.Nil(t, s.SessionLog())
			require.Nil(t, s.Logger())
			require.Nil(t, s.Budget())
			require.Nil(t, s.UsageHook())
			require.Nil(t, s.Observer())
			require.Nil(t, s.Tracer())
			require.Nil(t, s.Services())
			require.NotNil(t, s.Clock())
			require.WithinDuration(t, time.Now(), s.Now(), time.Minute)
		})
	}
	require.Empty(t, nilScope.RunID())
	require.Empty(t, nilScope.SessionID())
	require.Empty(t, nilScope.ExecutionKey())
}

func TestFromContextAndMustFromContext(t *testing.T) {
	scope, err := execution.NewScope(execution.Config{RunID: "run"})
	require.NoError(t, err)
	bound, cancel, err := scope.Bind(context.Background())
	require.NoError(t, err)
	defer cancel()

	got, ok := execution.FromContext(bound)
	require.True(t, ok)
	require.Same(t, scope, got)
	require.Same(t, scope, execution.MustFromContext(bound))

	var nilCtx context.Context
	for name, ctx := range map[string]context.Context{"nil ctx": nilCtx, "未绑定": context.Background()} {
		t.Run(name, func(t *testing.T) {
			s, ok := execution.FromContext(ctx)
			require.False(t, ok)
			require.Nil(t, s)
			defer func() {
				msg, _ := recover().(string)
				require.Contains(t, msg, "Bind", "panic 信息应指引调用方绑定 Scope")
			}()
			execution.MustFromContext(ctx)
		})
	}
}

// 多项配置同时非法时一次报全，而不是只报第一项。
func TestNewScopeJoinsAllValidationErrors(t *testing.T) {
	_, err := execution.NewScope(execution.Config{RunID: "", Timeout: -1})
	require.Error(t, err)
	require.Contains(t, err.Error(), "RunID")
	require.Contains(t, err.Error(), "Timeout")
	require.Equal(t, agentErrors.KindInvalidConfig, agentErrors.KindOf(err))
}

func TestScopeBindAttachesLogObserverWithoutDuplicates(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	obs := &sink{}

	scope, err := execution.NewScope(execution.Config{
		RunID:    "run-log-bind",
		Observer: obs,
		Logger:   logger,
	})
	require.NoError(t, err)

	ctx, cancel, err := scope.Bind(context.Background())
	require.NoError(t, err)
	defer cancel()

	// 再次调用 AddLogObserver 应幂等去重（例如内层 Builder 再次绑定时）
	ctx = observe.AddLogObserver(ctx, logger)
	observe.Emit(ctx, observe.Event{Type: "node_end", Path: "step-1"})

	require.Len(t, obs.events, 1)
	require.Equal(t, 1, strings.Count(buf.String(), "msg=node_end"))
	require.Contains(t, buf.String(), "run_id=run-log-bind")
}

// BudgetConfig 的问题与其他配置错误一起报出，宿主不必逐个修了再试。
func TestNewScopeReportsBudgetConfigWithOtherErrors(t *testing.T) {
	for _, tt := range []struct {
		name string
		cfg  budget.Config
		want string
	}{
		{"RootKey 不符", budget.Config{RootKey: "订单-2", Version: "v1"}, "RootKey 必须等于 RunID"},
		{"缺少版本", budget.Config{}, "version"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := execution.NewScope(execution.Config{RunID: "订单-1", Timeout: -1, BudgetConfig: &tt.cfg})
			require.ErrorContains(t, err, "Timeout 不能为负数")
			require.ErrorContains(t, err, tt.want)
			require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidConfig))
		})
	}
}
