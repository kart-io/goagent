package protocol_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	api "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	mg "github.com/kart-io/goagent/management"
	"github.com/kart-io/goagent/management/internal/managementtest"
)

// 同一任务的重复取消请求并发到达时，读到同一修订的请求共用幂等键，不能互相判为修订冲突。
func TestA2AConcurrentCancelRequestsAllSucceed(t *testing.T) {
	ctx := testContext(t)
	f := managementtest.NewFixture(t)
	se := f.ReadySession(t)
	started := make(chan struct{})
	f.Factory.RunFunc = func(ctx context.Context, _ mg.RunSpec) (mg.RunResult, error) {
		close(started)
		<-ctx.Done()
		return mg.RunResult{Outcome: "canceled"}, ctx.Err()
	}
	f.StartWorker(t)
	e := serve(t, ctx, f, se.AgentID)
	var id api.TaskID
	for ev, err := range e.a2a.SendStreamingMessage(ctx, message("run", se.ID, "运行")) {
		require.NoError(t, err)
		id = ev.(*api.Task).ID
		break
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	const n = 8
	gate := make(chan struct{})
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-gate
			var r *api.Task
			r, errs[i] = e.a2a.CancelTask(ctx, &api.CancelTaskRequest{ID: id})
			if errs[i] == nil && r.Status.State != api.TaskStateCanceled {
				errs[i] = errUnexpectedState(r.Status.State)
			}
		}()
	}
	close(gate)
	wg.Wait()
	for i, err := range errs {
		require.NoError(t, err, "第 %d 个重复取消请求失败", i)
	}
}

type errUnexpectedState api.TaskState

func (s errUnexpectedState) Error() string { return "取消后状态为 " + string(s) }

// brokenInspectFactory 在 down 为 true 时无法读取执行证据。
type brokenInspectFactory struct {
	*managementtest.Factory
	down atomic.Bool
}

func (f *brokenInspectFactory) Build(context.Context, mg.Version, mg.Resources) (mg.Binding, error) {
	return mg.Binding{Runtime: f}, nil
}

func (f *brokenInspectFactory) Inspect(ctx context.Context, spec mg.RunSpec) (mg.RunEvidence, error) {
	if f.down.Load() {
		return mg.RunEvidence{}, errors.New("归档存储暂不可用")
	}
	return f.Factory.Inspect(ctx, spec)
}

// 待恢复任务的取消要等恢复命令核对，命令因依赖故障无法完成核对：取消已接纳，应返回当前任务而不是“不可取消”。
func TestA2ACancelAcceptedBeforeTaskEnds(t *testing.T) {
	ctx := testContext(t)
	f := managementtest.NewFixture(t)
	cfg := f.Config()
	broken := &brokenInspectFactory{Factory: f.Factory}
	cfg.Factories = map[string]mg.Factory{"offline": broken}
	cfg.Limits.BuildRetryDelay = 20 * time.Millisecond
	var err error
	f.Service, err = mg.New(cfg)
	require.NoError(t, err)
	e, v, _ := pausedRefund(t, ctx, f, "input")
	d, err := f.Store.Get(ctx, "tasks", f.Actor.TenantID, v.ID)
	require.NoError(t, err)
	var task mg.Task
	require.NoError(t, json.Unmarshal(d.Data, &task))
	task.RecoveryNeeded = true
	require.NoError(t, f.Store.Put(ctx, "tasks", task))
	broken.down.Store(true)
	f.StartWorker(t)
	cmd, err := f.Service.ResumeTask(ctx, f.Actor, mg.ResumeTaskRequest{IdempotencyKey: "回答", TaskID: v.ID, ExpectedRevision: task.Revision, WaitID: "wait", Input: []byte(`"同意"`)})
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		c, err := f.Service.GetCommand(ctx, f.Actor, cmd.ID)
		return err == nil && c.State == "blocked"
	}, 5*time.Second, time.Millisecond)

	out, err := e.a2a.CancelTask(ctx, &api.CancelTaskRequest{ID: api.TaskID(v.ID)})
	require.NoError(t, err)
	require.False(t, out.Status.State.Terminal())
	now, err := f.Service.GetTask(ctx, f.Actor, v.ID)
	require.NoError(t, err)
	require.True(t, now.CancelRequested)
}
