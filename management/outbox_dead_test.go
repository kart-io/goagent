package management_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	mg "github.com/kart-io/goagent/management"
	"github.com/kart-io/goagent/management/internal/managementtest"
)

// 投递次数到上限后转入 dead：不再投递、上报告警，任务照常回收并连同投递记录一起删除。
func TestOutboxDeadLetterStopsRetryAndAllowsPrune(t *testing.T) {
	ctx := context.Background()
	f := managementtest.NewFixture(t)
	var clock atomic.Int64
	clock.Store(time.Now().UnixNano())
	var calls atomic.Int32
	var mu sync.Mutex
	var reported []string
	cfg := f.Config()
	cfg.Now = func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	cfg.Limits = mg.DefaultLimits()
	cfg.Limits.TaskRetention = time.Hour
	cfg.Limits.DeliveryMaxAttempts = 2
	cfg.Report = func(kind string, _ error) {
		mu.Lock()
		reported = append(reported, kind)
		mu.Unlock()
	}
	cfg.Delivery = offlineExecutionSink(func(context.Context, mg.Delivery) error {
		calls.Add(1)
		return errors.New("接收方拒绝该消息")
	})
	var err error
	f.Service, err = mg.New(cfg)
	require.NoError(t, err)
	se := f.ReadySession(t)
	task := offlineExecutionSubmit(t, f, se, "毒消息任务")
	f.StartWorker(t)
	offlineExecutionWaitTask(t, f, task.ID, mg.Succeeded)
	docs := offlineExecutionDocuments(t, f, "outbox", mg.Query{})
	require.Len(t, docs, 1)
	offlineExecutionDispatcher(t, f.Service)

	pending := offlineExecutionWaitDelivery(t, f, docs[0].ID, "pending")
	require.Equal(t, 1, pending.Attempts)
	clock.Store(pending.AvailableAt.UnixNano())
	dead := offlineExecutionWaitDelivery(t, f, docs[0].ID, "dead")
	require.Equal(t, 2, dead.Attempts)
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(reported) == 1 && reported[0] == "outbox_dead"
	}, time.Second, time.Millisecond, "转入 dead 应上报告警")

	clock.Add(int64(2 * time.Hour))
	require.Never(t, func() bool { return calls.Load() > 2 }, 300*time.Millisecond, 10*time.Millisecond, "dead 记录不得再投递")

	counts, err := f.Service.Prune(ctx, f.Actor)
	require.NoError(t, err)
	require.Equal(t, 1, counts["tasks"], "dead 投递不得阻止任务回收")
	require.Equal(t, 1, counts["outbox"])
	require.Empty(t, offlineExecutionDocuments(t, f, "outbox", mg.Query{}), "回收任务时应删除其投递记录")
}

// 关闭打断的投递不算一次失败：即使上限为 1，也要留在 pending 等下次运行。
func TestOutboxShutdownInterruptDoesNotCountAttempt(t *testing.T) {
	ctx := context.Background()
	f := managementtest.NewFixture(t)
	started := make(chan struct{}, 1)
	cfg := f.Config()
	cfg.Limits = mg.DefaultLimits()
	cfg.Limits.DeliveryMaxAttempts = 1
	cfg.Delivery = offlineExecutionSink(func(call context.Context, _ mg.Delivery) error {
		select {
		case started <- struct{}{}:
		default:
		}
		<-call.Done()
		return call.Err()
	})
	var err error
	f.Service, err = mg.New(cfg)
	require.NoError(t, err)
	se := f.ReadySession(t)
	task := offlineExecutionSubmit(t, f, se, "关闭打断")
	f.StartWorker(t)
	offlineExecutionWaitTask(t, f, task.ID, mg.Succeeded)
	docs := offlineExecutionDocuments(t, f, "outbox", mg.Query{})
	require.Len(t, docs, 1)

	run, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- mg.NewOutboxDispatcher(f.Service).Run(run) }()
	<-started
	stop()
	require.NoError(t, <-done)

	doc, err := f.Store.Get(ctx, "outbox", f.Actor.TenantID, docs[0].ID)
	require.NoError(t, err)
	var d mg.Delivery
	require.NoError(t, json.Unmarshal(doc.Data, &d))
	require.Equal(t, "pending", d.State, "关闭打断的投递不能转入 dead")
	require.Zero(t, d.Attempts, "关闭打断不计入失败次数")
}
