package management_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/session"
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

// faultySessions 让执行锁的取得或指定时机后的追加失败若干次，模拟文件句柄耗尽、数据库断连。
type faultySessions struct {
	*session.MemoryStore
	locks, appends atomic.Int32
	appendErr      error // 为 nil 时是暂时性错误
}

func (s *faultySessions) Lock(ctx context.Context, id, name string) (context.Context, func() error, error) {
	if strings.HasSuffix(name, "management/execution") && s.locks.Add(-1) >= 0 {
		return nil, nil, errors.New("打开锁文件失败：句柄耗尽")
	}
	return s.MemoryStore.Lock(ctx, id, name)
}

func (s *faultySessions) Append(ctx context.Context, id string, expected int64, evs ...session.Event) (int64, error) {
	if s.appends.Add(-1) >= 0 {
		if s.appendErr != nil {
			return 0, s.appendErr
		}
		return 0, errors.New("数据库连接中断")
	}
	return s.MemoryStore.Append(ctx, id, expected, evs...)
}

type inspectFactory struct {
	*mt.Factory
	inspect func() (mg.RunEvidence, error)
}

func (f inspectFactory) Build(context.Context, mg.Version, mg.Resources) (mg.Binding, error) {
	return mg.Binding{Runtime: f}, nil
}

func (f inspectFactory) Inspect(context.Context, mg.RunSpec) (mg.RunEvidence, error) {
	return f.inspect()
}

func waitSettled(t *testing.T, f *mt.Fixture, id string) (task mg.Task) {
	t.Helper()
	require.Eventually(t, func() bool {
		var err error
		task, err = f.Service.GetTask(context.Background(), f.Actor, id)
		return err == nil && (task.State.Terminal() || task.State == mg.Attention)
	}, 10*time.Second, 5*time.Millisecond, "任务没有结束")
	return task
}

func TestTransientStartFailureRetriesTask(t *testing.T) {
	const failures = 3
	run := func(t *testing.T, sessions session.Store, memory *session.MemoryStore, arm func(mg.Session, *mt.Fixture, *reports)) {
		rep := &reports{}
		f := applyRetryFixture(t, sessions, rep)
		f.Sessions = memory
		se := f.ReadySession(t)
		var runs atomic.Int32
		f.Factory.RunFunc = func(context.Context, mg.RunSpec) (mg.RunResult, error) {
			runs.Add(1)
			return mg.RunResult{Outcome: "completed", Output: []byte(`"已开票"`)}, nil
		}
		task, err := submit(t, f, se, "开票", nil)
		require.NoError(t, err)
		arm(se, f, rep)
		f.StartWorker(t)
		cur := waitSettled(t, f, task.ID)
		require.Equal(t, mg.Succeeded, cur.State, "尚未执行的任务应在依赖恢复后继续：%s", cur.ErrorKind)
		require.Equal(t, int32(1), runs.Load())
		require.Equal(t, 1, rep.count("start"), "同一段持续故障只上报一次")
		require.Len(t, retryAttempts(t, f, task.ID), failures+1)
	}
	t.Run("读取结果信封", func(t *testing.T) {
		logs := &flakySessions{MemoryStore: session.NewMemoryStore()}
		run(t, logs, logs.MemoryStore, func(se mg.Session, _ *mt.Fixture, _ *reports) {
			logs.logID.Store(se.LogID)
			logs.failures.Store(failures)
		})
	})
	t.Run("取得执行锁", func(t *testing.T) {
		logs := &faultySessions{MemoryStore: session.NewMemoryStore()}
		run(t, logs, logs.MemoryStore, func(mg.Session, *mt.Fixture, *reports) { logs.locks.Store(failures) })
	})
	t.Run("核对旧执行", func(t *testing.T) {
		logs := session.NewMemoryStore()
		var left atomic.Int32
		left.Store(failures)
		run(t, logs, logs, func(_ mg.Session, f *mt.Fixture, rep *reports) {
			withConfig(t, f, func(c *mg.Config) {
				c.Report = rep.add
				c.Limits = mg.DefaultLimits()
				c.Limits.BuildRetryDelay = 10 * time.Millisecond
				c.Factories = map[string]mg.Factory{"offline": inspectFactory{f.Factory, func() (mg.RunEvidence, error) {
					if left.Add(-1) >= 0 {
						return mg.RunEvidence{}, errors.New("读取执行记录超时")
					}
					return mg.RunEvidence{State: "absent"}, nil
				}}}
			})
		})
	})
}

// 依赖一直不可用时，取消仍要能让任务结束。
func TestCancelEndsTaskWhileInspectKeepsFailing(t *testing.T) {
	ctx := context.Background()
	runtime := &retryRuntime{inspect: func(context.Context, mg.RunSpec) (mg.RunEvidence, error) {
		return mg.RunEvidence{}, errors.New("执行记录库不可用")
	}}
	f, se := retryFixture(t, &retryFactory{build: func(context.Context, mg.Resources) (mg.Binding, error) {
		return mg.Binding{Runtime: runtime}, nil
	}}, "", func(c *mg.Config) { c.Limits = mg.DefaultLimits(); c.Limits.BuildRetryDelay = 10 * time.Millisecond })
	w := f.StartWorker(t)
	retryReady(t, f, se.ID)
	stop, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	require.NoError(t, w.Shutdown(stop))
	task := offlineExecutionSubmit(t, f, se, "扣款")
	task.RecoveryNeeded = true
	task.Revision++
	require.NoError(t, f.Store.Put(ctx, "tasks", task))
	f.StartWorker(t)
	require.Eventually(t, func() bool { return runtime.inspects.Load() > 1 }, 5*time.Second, time.Millisecond)

	var err error
	require.Eventually(t, func() bool {
		cur, e := f.Service.GetTask(ctx, f.Actor, task.ID)
		require.NoError(t, e)
		_, err = f.Service.CancelTask(ctx, f.Actor, mg.CancelTaskRequest{IdempotencyKey: "停止", TaskID: task.ID, ExpectedRevision: cur.Revision})
		return err == nil
	}, 5*time.Second, time.Millisecond)
	cur := waitSettled(t, f, task.ID)
	require.Equal(t, mg.Attention, cur.State, "旧执行无法核对，不能直接记为已取消")
	require.Equal(t, "inspection_failed", cur.ErrorKind)
	offlineExecutionWaitCommands(t, f, task.ID)
	cur, err = f.Service.CancelTask(ctx, f.Actor, mg.CancelTaskRequest{IdempotencyKey: "放弃核对", TaskID: task.ID, ExpectedRevision: cur.Revision})
	require.NoError(t, err)
	require.Equal(t, mg.Canceled, cur.State)
	require.Zero(t, runtime.runs.Load())
}

func TestBuildErrorDoesNotFailUnverifiedExecution(t *testing.T) {
	ctx := context.Background()
	var healthy atomic.Bool
	healthy.Store(true)
	factory := &retryFactory{build: func(context.Context, mg.Resources) (mg.Binding, error) {
		if !healthy.Load() {
			return mg.Binding{}, errors.New("依赖连接失败")
		}
		return mg.Binding{Runtime: &retryRuntime{}}, nil
	}}
	rep := &reports{}
	f, se := retryFixture(t, factory, "", func(c *mg.Config) { c.Report = rep.add })
	w := f.StartWorker(t)
	retryReady(t, f, se.ID)
	stop, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	require.NoError(t, w.Shutdown(stop))
	task := offlineExecutionSubmit(t, f, se, "扣款")
	// 旧 Worker 执行中崩溃留下的状态。
	task.State = mg.Running
	task.Revision++
	require.NoError(t, f.Store.Put(ctx, "tasks", task))
	healthy.Store(false)
	f.StartWorker(t)

	cur := waitSettled(t, f, task.ID)
	require.Equal(t, mg.Attention, cur.State, "旧执行未核对前不能终结为 failed")
	require.Equal(t, "start_failed", cur.ErrorKind)
	require.Equal(t, 1, rep.count("start"), "构建错误的原因要交给宿主")
}

func TestBuildIsNotBoundedByPersistTimeout(t *testing.T) {
	const persist = 100 * time.Millisecond
	started := make(chan struct{}, 1)
	var slow atomic.Bool
	runtime := &retryRuntime{inspect: func(ctx context.Context, _ mg.RunSpec) (mg.RunEvidence, error) {
		return mg.RunEvidence{State: "absent"}, ctx.Err()
	}}
	factory := &retryFactory{build: func(ctx context.Context, _ mg.Resources) (mg.Binding, error) {
		if slow.Load() {
			started <- struct{}{}
			<-ctx.Done()
			return mg.Binding{}, ctx.Err()
		}
		select {
		case <-ctx.Done():
			return mg.Binding{}, ctx.Err()
		case <-time.After(3 * persist): // 首次拉起子进程
		}
		return mg.Binding{Runtime: runtime}, nil
	}}
	f, se := retryFixture(t, factory, "", func(c *mg.Config) { c.Limits = mg.DefaultLimits(); c.Limits.PersistTimeout = persist })
	f.StartWorker(t)
	retryReady(t, f, se.ID)
	se, err := f.Service.GetSession(context.Background(), f.Actor, se.ID)
	require.NoError(t, err)
	task := offlineExecutionSubmit(t, f, se, "慢构建")
	cur := waitSettled(t, f, task.ID)
	require.Equal(t, mg.Succeeded, cur.State, "构建耗时超过 PersistTimeout 不算失败：%s", cur.ErrorKind)

	slow.Store(true)
	task = offlineExecutionSubmit(t, f, se, "构建中取消")
	<-started
	cur, err = f.Service.GetTask(context.Background(), f.Actor, task.ID)
	require.NoError(t, err)
	_, err = f.Service.CancelTask(context.Background(), f.Actor, mg.CancelTaskRequest{IdempotencyKey: "停止构建", TaskID: task.ID, ExpectedRevision: cur.Revision})
	require.NoError(t, err)
	require.Equal(t, mg.Canceled, waitSettled(t, f, task.ID).State, "取消应打断构建")
}

func TestOutcomeSaveRetriesTransientFailure(t *testing.T) {
	logs := &faultySessions{MemoryStore: session.NewMemoryStore()}
	f := applyRetryFixture(t, logs, nil)
	f.Sessions = logs.MemoryStore
	se := f.ReadySession(t)
	f.Factory.RunFunc = func(context.Context, mg.RunSpec) (mg.RunResult, error) {
		logs.appends.Store(2)
		return mg.RunResult{Outcome: "completed", Output: []byte(`{"订单":"已退款"}`)}, nil
	}
	task, err := submit(t, f, se, "退款", nil)
	require.NoError(t, err)
	f.StartWorker(t)
	cur := waitSettled(t, f, task.ID)
	require.Equal(t, mg.Succeeded, cur.State, "一次写失败不能丢掉已完成的结果：%s", cur.ErrorKind)
	require.JSONEq(t, `{"订单":"已退款"}`, string(cur.Result))
}

// 结果已知而会话日志一直写不进时，任务仍以真实结果结束；重试不会好转的错误才交宿主核对。
func TestOutcomeSurvivesUnwritableJournal(t *testing.T) {
	completed := mg.RunResult{Outcome: "completed", Output: []byte(`{"订单":"已退款"}`)}
	for _, tc := range []struct {
		name      string
		appendErr error
		inspected bool // 结果来自 Inspect 的完成证据
		want      mg.TaskState
		errorKind string
	}{
		{name: "执行后写失败", want: mg.Succeeded},
		{name: "完成证据写失败", inspected: true, want: mg.Succeeded},
		{name: "没有写权限", appendErr: fs.ErrPermission, want: mg.Attention, errorKind: "outcome_unconfirmed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rep := &reports{}
			logs := &faultySessions{MemoryStore: session.NewMemoryStore(), appendErr: tc.appendErr}
			f := applyRetryFixture(t, logs, rep)
			f.Sessions = logs.MemoryStore
			withConfig(t, f, func(c *mg.Config) {
				c.Sessions, c.Report = logs, rep.add
				c.Limits = mg.DefaultLimits()
				c.Limits.PersistTimeout = 200 * time.Millisecond
				if tc.inspected {
					c.Factories = map[string]mg.Factory{"offline": inspectFactory{f.Factory, func() (mg.RunEvidence, error) {
						logs.appends.Store(1 << 30)
						return mg.RunEvidence{State: "completed", Result: completed}, nil
					}}}
				}
			})
			se := f.ReadySession(t)
			f.Factory.RunFunc = func(context.Context, mg.RunSpec) (mg.RunResult, error) {
				logs.appends.Store(1 << 30)
				return completed, nil
			}
			task, err := submit(t, f, se, "退款", nil)
			require.NoError(t, err)
			f.StartWorker(t)
			cur := waitSettled(t, f, task.ID)
			require.Equal(t, tc.want, cur.State, cur.ErrorKind)
			require.Equal(t, tc.errorKind, cur.ErrorKind)
			require.Empty(t, cur.ResultRef, "没有写入信封时不能给出引用")
			if tc.want == mg.Succeeded {
				require.JSONEq(t, `{"订单":"已退款"}`, string(cur.Result))
				require.Equal(t, 1, rep.count("outcome"), "写失败的原因要交给宿主")
			}
		})
	}
}

// 任务第二次停在 attention 且没有未决操作时，不能继续展示上一次的操作列表。
func TestAttentionReplacesPreviousOperations(t *testing.T) {
	ctx := context.Background()
	f := mt.NewFixture(t)
	se := f.ReadySession(t)
	var runs atomic.Int32
	f.Factory.RunFunc = func(context.Context, mg.RunSpec) (mg.RunResult, error) {
		runs.Add(1)
		return mg.RunResult{}, durable.ErrOperationAttention // 模型请求中断，没有可核对的操作
	}
	task, err := submit(t, f, se, "付款", nil)
	require.NoError(t, err)
	task.Operations = []durable.OperationRef{{ParentKey: "付款", ID: "tool/pay"}}
	task.Revision++
	require.NoError(t, f.Store.Put(ctx, "tasks", task))
	f.StartWorker(t)
	cur := waitSettled(t, f, task.ID)
	require.Equal(t, mg.Attention, cur.State)
	require.Equal(t, int32(1), runs.Load())
	require.Empty(t, cur.Operations)
}

// 恢复命令因提交人失去权限而阻塞时，取消不能一直等它。
func TestCancelAttentionBehindForbiddenResume(t *testing.T) {
	ctx := context.Background()
	f := mt.NewFixture(t)
	f.Factory.Capabilities.Reconcile = true
	policy := &offlineExecutionResumePolicy{}
	rec := &retryReconciliations{}
	withConfig(t, f, func(c *mg.Config) { c.Authorizer = policy; c.Reconciliations = rec })
	se := f.ReadySession(t)
	ops := []durable.OperationRef{{ParentKey: "p", ID: "扣款"}}
	f.Factory.RunFunc = func(context.Context, mg.RunSpec) (mg.RunResult, error) {
		return mg.RunResult{Outcome: "attention", Operations: ops}, nil
	}
	w := f.StartWorker(t)
	task := offlineExecutionSubmit(t, f, se, "扣款任务")
	att := offlineExecutionWaitTask(t, f, task.ID, mg.Attention)
	stop, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	require.NoError(t, w.Shutdown(stop))
	vs, err := f.Service.ListVersions(ctx, f.Actor, mg.Query{AgentID: se.AgentID})
	require.NoError(t, err)
	rec.record = mg.Reconciliation{ID: "回执", TenantID: f.Actor.TenantID, TaskID: task.ID, VersionHash: vs.Items[0].ConfigHash, EvidenceHash: "h", Resolution: "applied", VerifiedBy: "复核人", VerifiedAt: time.Now(), OperationRefs: ops}
	cmd, err := f.Service.ResumeTask(ctx, f.Actor, mg.ResumeTaskRequest{IdempotencyKey: "核对", TaskID: task.ID, ExpectedRevision: att.Revision, ReconciliationRef: "回执"})
	require.NoError(t, err)
	policy.denied.Store(true)
	f.StartWorker(t)
	offlineExecutionWaitCommand(t, f, cmd.ID, "blocked")

	got, err := f.Service.CancelTask(ctx, f.Actor, mg.CancelTaskRequest{IdempotencyKey: "停止", TaskID: task.ID, ExpectedRevision: att.Revision})
	require.NoError(t, err)
	require.Equal(t, mg.Canceled, got.State)
	require.Equal(t, ops, got.Operations, "未决操作要保留给宿主核对")
	offlineExecutionWaitCommand(t, f, cmd.ID, "applied")
	se, err = f.Service.GetSession(ctx, f.Actor, se.ID)
	require.NoError(t, err)
	require.Empty(t, se.ActiveTaskID, "取消后会话要能接下一个任务")
}

// attention 保留的等待点不能用来绕过核对：新续跑被拒绝，先前受理的也不再执行。
func TestAttentionRejectsWaitPointResume(t *testing.T) {
	ctx := context.Background()
	f := mt.NewFixture(t)
	se := f.ReadySession(t)
	var runs atomic.Int32
	f.Factory.RunFunc = func(context.Context, mg.RunSpec) (mg.RunResult, error) {
		if runs.Add(1) == 1 {
			return mg.RunResult{Outcome: "waiting", Waits: []mg.WaitPoint{
				{ID: "金额", Key: "amount", Kind: "input", IntentHash: "h1", Info: []byte(`{}`)},
				{ID: "备注", Key: "memo", Kind: "input", IntentHash: "h2", Info: []byte(`{}`)},
				{ID: "付款", Key: "pay", Kind: "approval", IntentHash: "h3", Info: []byte(`{}`)},
			}}, nil
		}
		return mg.RunResult{Operations: []durable.OperationRef{{ParentKey: "p", ID: "tool/pay"}}}, durable.ErrOperationAttention
	}
	task, err := submit(t, f, se, "付款", nil)
	require.NoError(t, err)
	w := f.StartWorker(t)
	cur := offlineExecutionWaitTask(t, f, task.ID, mg.WaitingApproval)
	stop, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	require.NoError(t, w.Shutdown(stop))
	var cmds []mg.Command
	for _, wait := range []string{"金额", "备注"} {
		cmd, e := f.Service.ResumeTask(ctx, f.Actor, mg.ResumeTaskRequest{IdempotencyKey: wait, TaskID: task.ID, ExpectedRevision: cur.Revision, WaitID: wait, Input: []byte(`"50元"`)})
		require.NoError(t, e)
		cmds = append(cmds, cmd)
	}
	f.StartWorker(t)
	att := offlineExecutionWaitTask(t, f, task.ID, mg.Attention)
	offlineExecutionWaitCommand(t, f, cmds[0].ID, "applied")
	offlineExecutionWaitCommand(t, f, cmds[1].ID, "conflict")

	_, err = f.Service.ResumeTask(ctx, f.Actor, mg.ResumeTaskRequest{IdempotencyKey: "再次续跑", TaskID: task.ID, ExpectedRevision: att.Revision, WaitID: "金额", Input: []byte(`"50元"`)})
	require.ErrorIs(t, err, mg.ErrManagementConflict)
	aps, err := f.Service.ListApprovals(ctx, f.Actor, mg.Query{TaskID: task.ID})
	require.NoError(t, err)
	require.Len(t, aps.Items, 1)
	_, err = f.Service.DecideApproval(ctx, f.Actor, mg.DecisionRequest{IdempotencyKey: "批准", ApprovalID: aps.Items[0].ID, ExpectedRevision: aps.Items[0].Revision, Decision: "approve"})
	require.ErrorIs(t, err, mg.ErrManagementConflict)
	require.Equal(t, int32(2), runs.Load(), "没有核对证据不得重新执行")
}

// absentReconciler 接受宿主的核对并让任务继续执行。
type absentReconciler struct{ *retryRuntime }

func (absentReconciler) Reconcile(context.Context, mg.RunSpec, mg.Reconciliation) (mg.RunEvidence, error) {
	return mg.RunEvidence{State: "absent"}, nil
}

// reconcileWith 写入核对记录并以它续跑任务。
func reconcileWith(t *testing.T, f *mt.Fixture, rec *retryReconciliations, task mg.Task, ops []durable.OperationRef) error {
	t.Helper()
	vs, err := f.Service.ListVersions(context.Background(), f.Actor, mg.Query{AgentID: task.AgentID})
	require.NoError(t, err)
	rec.mu.Lock()
	rec.record = mg.Reconciliation{ID: "回执", TenantID: f.Actor.TenantID, TaskID: task.ID, VersionHash: vs.Items[0].ConfigHash, EvidenceHash: "h", Resolution: "not_applied", VerifiedBy: "复核人", VerifiedAt: time.Now(), OperationRefs: ops}
	rec.mu.Unlock()
	_, err = f.Service.ResumeTask(context.Background(), f.Actor, mg.ResumeTaskRequest{IdempotencyKey: fmt.Sprintf("核对-%d-%d", task.Revision, len(ops)), TaskID: task.ID, ExpectedRevision: task.Revision, ReconciliationRef: "回执"})
	return err
}

// 运行前就停下的任务没有未决操作：宿主修好原因后以空列表核对继续，不是只能取消。
func TestReconcileAttentionWithoutOperations(t *testing.T) {
	ctx := context.Background()
	var healthy atomic.Bool
	healthy.Store(true)
	runtime := absentReconciler{&retryRuntime{}}
	factory := &retryFactory{build: func(context.Context, mg.Resources) (mg.Binding, error) {
		if !healthy.Load() {
			return mg.Binding{}, errors.New("依赖连接失败")
		}
		return mg.Binding{Runtime: runtime}, nil
	}}
	rec := &retryReconciliations{}
	f, se := retryFixture(t, factory, "", func(c *mg.Config) { c.Reconciliations = rec })
	w := f.StartWorker(t)
	retryReady(t, f, se.ID)
	stop, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	require.NoError(t, w.Shutdown(stop))
	task := offlineExecutionSubmit(t, f, se, "扣款")
	task.State = mg.Running // 旧 Worker 执行中崩溃留下的状态
	task.Revision++
	require.NoError(t, f.Store.Put(ctx, "tasks", task))
	healthy.Store(false)
	f.StartWorker(t)
	cur := waitSettled(t, f, task.ID)
	require.Equal(t, "start_failed", cur.ErrorKind)
	require.Empty(t, cur.Operations)
	healthy.Store(true)

	require.ErrorIs(t, reconcileWith(t, f, rec, cur, []durable.OperationRef{{ParentKey: "p", ID: "扣款"}}), mg.ErrManagementConflict, "不能核对任务没有列出的操作")
	require.NoError(t, reconcileWith(t, f, rec, cur, nil))
	offlineExecutionWaitTask(t, f, task.ID, mg.Succeeded)
	require.Equal(t, int32(1), runtime.runs.Load())
}

// 审批续跑在采纳决定前停在 attention：核对后任务回到审批点，必须能重新决定。
func TestReconcileReopensUnadoptedApproval(t *testing.T) {
	ctx := context.Background()
	var broken atomic.Bool
	runtime := absentReconciler{&retryRuntime{kind: "approval"}}
	runtime.inspect = func(context.Context, mg.RunSpec) (mg.RunEvidence, error) {
		if broken.Load() {
			return mg.RunEvidence{}, fs.ErrPermission
		}
		return mg.RunEvidence{State: "absent"}, nil
	}
	factory := &retryFactory{build: func(context.Context, mg.Resources) (mg.Binding, error) { return mg.Binding{Runtime: runtime}, nil }}
	rec := &retryReconciliations{}
	f, se := retryFixture(t, factory, "", func(c *mg.Config) { c.Reconciliations = rec })
	f.StartWorker(t)
	retryReady(t, f, se.ID)
	task := offlineExecutionSubmit(t, f, se, "付款")
	offlineExecutionWaitTask(t, f, task.ID, mg.WaitingApproval)
	approve := func(key string) {
		t.Helper()
		aps, err := f.Service.ListApprovals(ctx, f.Actor, mg.Query{TaskID: task.ID})
		require.NoError(t, err)
		require.Len(t, aps.Items, 1)
		require.Equal(t, "pending", aps.Items[0].State)
		_, err = f.Service.DecideApproval(ctx, f.Actor, mg.DecisionRequest{IdempotencyKey: key, ApprovalID: aps.Items[0].ID, ExpectedRevision: aps.Items[0].Revision, Decision: "approve"})
		require.NoError(t, err)
	}
	broken.Store(true)
	approve("批准")
	att := offlineExecutionWaitTask(t, f, task.ID, mg.Attention)
	require.Equal(t, "inspection_failed", att.ErrorKind)
	broken.Store(false)

	require.NoError(t, reconcileWith(t, f, rec, att, nil))
	offlineExecutionWaitTask(t, f, task.ID, mg.WaitingApproval)
	approve("再次批准")
	offlineExecutionWaitTask(t, f, task.ID, mg.Succeeded)
}

// 待恢复任务的续跑命令在等宿主恢复权限：取消直接生效。
func TestCancelRecoveryBehindForbiddenResume(t *testing.T) {
	ctx := context.Background()
	f := mt.NewFixture(t)
	policy := &offlineExecutionResumePolicy{}
	withConfig(t, f, func(c *mg.Config) { c.Authorizer = policy })
	se := f.ReadySession(t)
	f.Factory.RunFunc = func(context.Context, mg.RunSpec) (mg.RunResult, error) {
		return mg.RunResult{Outcome: "waiting", Waits: []mg.WaitPoint{{ID: "金额", Key: "amount", Kind: "input", IntentHash: "h", Info: []byte(`{}`)}}}, nil
	}
	w := f.StartWorker(t)
	task := offlineExecutionSubmit(t, f, se, "扣款任务")
	cur := offlineExecutionWaitTask(t, f, task.ID, mg.WaitingInput)
	stop, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	require.NoError(t, w.Shutdown(stop))
	cmd, err := f.Service.ResumeTask(ctx, f.Actor, mg.ResumeTaskRequest{IdempotencyKey: "回答", TaskID: task.ID, ExpectedRevision: cur.Revision, WaitID: "金额", Input: []byte(`"50元"`)})
	require.NoError(t, err)
	cur.State, cur.RecoveryNeeded = mg.Queued, true // 续跑执行中崩溃、已交还恢复
	cur.Revision++
	require.NoError(t, f.Store.Put(ctx, "tasks", cur))
	cancelTask := func(key string) (mg.Task, error) {
		return f.Service.CancelTask(ctx, f.Actor, mg.CancelTaskRequest{IdempotencyKey: key, TaskID: task.ID, ExpectedRevision: cur.Revision})
	}
	policy.denied.Store(true)
	f.StartWorker(t)
	offlineExecutionWaitCommand(t, f, cmd.ID, "blocked")

	got, err := cancelTask("停止")
	require.NoError(t, err)
	require.Equal(t, mg.Canceled, got.State)
	offlineExecutionWaitCommand(t, f, cmd.ID, "applied")
	se, err = f.Service.GetSession(ctx, f.Actor, se.ID)
	require.NoError(t, err)
	require.Empty(t, se.ActiveTaskID, "取消后会话要能接下一个任务")
}
