package management_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	mg "github.com/kart-io/goagent/management"
	mt "github.com/kart-io/goagent/management/internal/managementtest"
)

type cleanupPanicFactory struct {
	*mt.Factory
	buildErr error
}

func (f cleanupPanicFactory) Build(context.Context, mg.Version, mg.Resources) (mg.Binding, error) {
	b := mg.Binding{Cleanup: func(context.Context) error { panic("关闭客户端失败") }}
	if f.buildErr == nil {
		b.Runtime = f.Factory
	}
	return b, f.buildErr
}

func TestCleanupPanicKeepsTaskOutcome(t *testing.T) {
	for _, tc := range []struct {
		name     string
		buildErr error
		want     mg.TaskState
	}{{"执行成功", nil, mg.Succeeded}, {"构建失败", mg.ErrManagementInvalid, mg.Failed}} {
		t.Run(tc.name, func(t *testing.T) {
			f := mt.NewFixture(t)
			rep := &reports{}
			withConfig(t, f, func(c *mg.Config) {
				c.Factories = map[string]mg.Factory{"offline": cleanupPanicFactory{f.Factory, tc.buildErr}}
				c.Report = rep.add
			})
			se := f.ReadySession(t)
			task, err := submit(t, f, se, "关闭账单", nil)
			require.NoError(t, err)
			f.StartWorker(t)
			offlineExecutionWaitTask(t, f, task.ID, tc.want)
			require.Equal(t, 1, rep.count("cleanup"), "清理 panic 交给 Report")
		})
	}
}
