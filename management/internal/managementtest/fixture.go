package managementtest

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/session"
	mg "github.com/kart-io/goagent/management"
	"github.com/kart-io/goagent/management/memstore"
)

// Factory 在启动 Worker 前配置；执行回调的跨协程状态须由测试自行同步。
type Factory struct {
	Capabilities mg.Capabilities
	ValidateErr  error
	RunFunc      func(context.Context, mg.RunSpec) (mg.RunResult, error)
}

func (f *Factory) Validate(context.Context, mg.Version) (mg.Capabilities, error) {
	return f.Capabilities, f.ValidateErr
}

func (f *Factory) Build(context.Context, mg.Version, mg.Resources) (mg.Binding, error) {
	return mg.Binding{Runtime: f}, nil
}

func (f *Factory) Inspect(_ context.Context, spec mg.RunSpec) (mg.RunEvidence, error) {
	if len(spec.Task.Waits) > 0 {
		return mg.RunEvidence{State: "waiting"}, nil
	}
	return mg.RunEvidence{State: "absent"}, nil
}

func (f *Factory) Run(ctx context.Context, spec mg.RunSpec) (mg.RunResult, error) {
	if f.RunFunc != nil {
		return f.RunFunc(ctx, spec)
	}
	return mg.RunResult{Outcome: "completed", Output: []byte(`{"ok":true}`)}, nil
}

type History = memstore.History

type Fixture struct {
	Store    *Store
	Sessions *session.MemoryStore
	Service  *mg.Service
	Actor    mg.Actor
	Factory  *Factory
}

func NewFixture(t testing.TB) *Fixture {
	t.Helper()
	f := &Fixture{Store: NewStore(), Sessions: session.NewMemoryStore(), Actor: mg.Actor{TenantID: "tenant-a", Subject: "tester"}, Factory: &Factory{Capabilities: mg.Capabilities{Approval: true, Input: true, Fork: true}}}
	var err error
	f.Service, err = mg.New(f.Config())
	require.NoError(t, err)
	return f
}

func (f *Fixture) Config() mg.Config {
	return mg.Config{Store: f.Store, Sessions: f.Sessions, HistoryReader: History{Sessions: f.Sessions}, Authorizer: mg.TenantAuthorizer{}, Factories: map[string]mg.Factory{"offline": f.Factory}, UnlimitedRemoteTaskBudget: true}
}

func (f *Fixture) Register(t testing.TB) (mg.Agent, mg.Version) {
	t.Helper()
	ctx := context.Background()
	a, err := f.Service.RegisterAgent(ctx, f.Actor, mg.RegisterAgentRequest{IdempotencyKey: "fixture-agent", Name: "离线测试"})
	require.NoError(t, err)
	v, err := f.Service.SaveVersion(ctx, f.Actor, mg.SaveVersionRequest{IdempotencyKey: "fixture-version", AgentID: a.ID, Version: "v1", RunnerKind: "offline", ImplementationVersion: "impl-v1", Config: []byte(`{}`)})
	require.NoError(t, err)
	a, err = f.Service.PublishVersion(ctx, f.Actor, mg.PublishRequest{IdempotencyKey: "fixture-publish", AgentID: a.ID, Version: v.Version, ExpectedRevision: a.Revision})
	require.NoError(t, err)
	return a, v
}

func (f *Fixture) StartWorker(t testing.TB) *mg.Worker {
	t.Helper()
	w := mg.NewWorker(f.Service)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			require.NoError(t, err)
		case <-time.After(5 * time.Second):
			t.Error("工作器未及时退出")
		}
	})
	return w
}

// ReadySession 仅在准备期间启动工作器，返回前等待退出，便于调用者随后配置执行行为。
func (f *Fixture) ReadySession(t testing.TB) mg.Session {
	t.Helper()
	a, _ := f.Register(t)
	se, err := f.Service.CreateSession(context.Background(), f.Actor, mg.CreateSessionRequest{IdempotencyKey: "fixture-session", AgentID: a.ID})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- mg.NewWorker(f.Service).Run(ctx) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			require.NoError(t, err)
		case <-time.After(5 * time.Second):
			t.Error("会话准备工作器未退出")
		}
	}()
	require.Eventually(t, func() bool {
		se, err = f.Service.GetSession(context.Background(), f.Actor, se.ID)
		if err != nil || se.Status != "ready" {
			return false
		}
		// 会话先于命令落盘为就绪；此时停止工作器会留下未完成的准备命令，后续删除会话便会冲突。
		open, err := f.Store.List(context.Background(), "commands", mg.Selection{TenantID: f.Actor.TenantID, Query: mg.Query{SessionID: se.ID, Statuses: []string{"pending", "applying"}}, Visibility: mg.Visibility{All: true}})
		return err == nil && len(open) == 0
	}, 5*time.Second, 5*time.Millisecond, "会话应经持久命令完成准备")
	return se
}
