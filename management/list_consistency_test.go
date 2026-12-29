package management_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	mg "github.com/kart-io/goagent/management"
	mt "github.com/kart-io/goagent/management/internal/managementtest"
)

// outageAuthorizer 模拟授权服务在逐项校验时不可用，范围查询仍正常。
type outageAuthorizer struct {
	mg.TenantAuthorizer
	down atomic.Bool
}

func (a *outageAuthorizer) Authorize(ctx context.Context, actor mg.Actor, action string, ref mg.ResourceRef) error {
	if a.down.Load() && ref.ID != "" {
		return mg.ErrManagementUnavailable
	}
	return a.TenantAuthorizer.Authorize(ctx, actor, action, ref)
}

func TestListReportsAuthorizerOutage(t *testing.T) {
	ctx := context.Background()
	f := mt.NewFixture(t)
	auth := &outageAuthorizer{}
	withConfig(t, f, func(c *mg.Config) { c.Authorizer = auth })
	agent, _ := f.Register(t)
	auth.down.Store(true)
	_, err := f.Service.GetAgent(ctx, f.Actor, agent.ID)
	require.ErrorIs(t, err, mg.ErrManagementUnavailable)
	_, err = f.Service.ListAgents(ctx, f.Actor, mg.Query{})
	require.ErrorIs(t, err, mg.ErrManagementUnavailable, "授权服务故障不能报成无权访问")
}

// vanishingTasks 列出任务后立即删除其中一条，模拟同时执行的 Prune。
type vanishingTasks struct {
	mg.Store
	id string
}

func (s *vanishingTasks) List(ctx context.Context, kind string, q mg.Selection) ([]mg.Document, error) {
	ds, err := s.Store.List(ctx, kind, q)
	if err != nil || kind != "tasks" || s.id == "" {
		return ds, err
	}
	for _, d := range ds {
		if d.ID == s.id {
			s.id = ""
			return ds, s.WithinTx(ctx, func(tx mg.Tx) error { return tx.Delete(ctx, "tasks", d.TenantID, d.ID, d.Revision) })
		}
	}
	return ds, nil
}

func TestListRunsSkipsPrunedTask(t *testing.T) {
	ctx := context.Background()
	for name, count := range map[string]func(*mg.Service, mg.Actor) (int, error){
		"列表": func(s *mg.Service, a mg.Actor) (int, error) {
			page, err := s.ListRuns(ctx, a, mg.Query{})
			return len(page.Items), err
		},
		"汇总": func(s *mg.Service, a mg.Actor) (int, error) {
			sum, err := s.SummarizeRuns(ctx, a, mg.Query{CreatedTo: time.Now().Add(time.Hour)})
			return sum.Totals.Tasks, err
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := mt.NewFixture(t)
			se := f.ReadySession(t)
			gone, err := submit(t, f, se, "已回收", nil)
			require.NoError(t, err)
			_, err = submit(t, f, se, "仍保留", nil)
			require.NoError(t, err)
			withConfig(t, f, func(c *mg.Config) { c.Store = &vanishingTasks{Store: f.Store, id: gone.ID} })
			n, err := count(f.Service, f.Actor)
			require.NoError(t, err, "列出后被回收的任务应跳过")
			require.Equal(t, 1, n)
		})
	}
}
