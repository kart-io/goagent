package management

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/observe"
	"github.com/kart-io/goagent/core/session"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/execution"
)

type Worker struct {
	s    *Service
	id   string
	slot string
	mu   sync.Mutex
	live map[string]context.CancelFunc
	// held记录已准入任务占的槽位；seen缓存排队任务的归属，免得每轮轮询都读库。
	held    map[string]slot
	seen    map[string]slot
	closing bool
	cancel  context.CancelFunc
	done    chan struct{}
	wg      sync.WaitGroup
}

// slot是一个任务的槽位归属：RunnerKind、提交者，以及占的是否为该类型的专用槽。
type slot struct {
	kind, actor string
	dedicated   bool
}

func NewWorker(s *Service) *Worker {
	return &Worker{s: s, id: uuid.NewString(), slot: "default", live: map[string]context.CancelFunc{}, held: map[string]slot{}, seen: map[string]slot{}, done: make(chan struct{})}
}

// capacity是专用槽与共享槽之和，只用于构造前的粗筛。
func (w *Worker) capacity() int {
	n := w.s.cfg.Limits.Workers
	for _, k := range w.s.cfg.Limits.KindWorkers {
		n += k
	}
	return n
}

// admit在持有w.mu时判定任务能占哪种槽：先占本类型专用槽，满了再占共享槽。
func (w *Worker) admit(want slot) (slot, bool) {
	limits := w.s.cfg.Limits
	var own, shared, mine int
	for _, h := range w.held {
		switch {
		case h.dedicated && h.kind == want.kind:
			own++
		case !h.dedicated:
			shared++
			if h.actor == want.actor {
				mine++
			}
		}
	}
	if own < limits.KindWorkers[want.kind] {
		want.dedicated = true
		return want, true
	}
	if shared >= limits.Workers || (limits.ActorWorkers > 0 && mine >= limits.ActorWorkers) {
		return want, false
	}
	return want, true
}

func (w *Worker) BeginShutdown() {
	w.mu.Lock()
	w.closing = true
	if w.cancel != nil {
		w.cancel()
	}
	for _, cancel := range w.live {
		cancel()
	}
	w.mu.Unlock()
}

func (w *Worker) Shutdown(ctx context.Context) error {
	// 与置 closing 同在一次加锁内判断：之后的 Run 必然被拒，不会有人再关闭 done。
	w.mu.Lock()
	started := w.cancel != nil
	w.closing = true
	w.mu.Unlock()
	w.BeginShutdown()
	if !started {
		return nil
	}
	select {
	case <-w.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w *Worker) report(kind string, err error) {
	if err != nil && w.s.cfg.Report != nil {
		w.s.cfg.Report(kind, err)
	}
}

func (w *Worker) owner(ctx context.Context, release bool) error {
	return w.s.cfg.Store.WithinTx(ctx, func(tx Tx) error {
		o, e := read[WorkerOwner](ctx, tx, "workers", "__system", w.slot)
		if errors.Is(e, ErrManagementNotFound) && !release {
			o = WorkerOwner{Meta: Meta{ID: w.slot, TenantID: "__system", Revision: 1, CreatedAt: w.s.cfg.Now().UTC()}, OwnerID: w.id, Generation: 1, LastSeen: w.s.cfg.Now().UTC()}
			return insert(ctx, tx, "workers", o)
		}
		if e != nil {
			return e
		}
		if release {
			if o.OwnerID != w.id {
				return ErrManagementOwner
			}
			o.OwnerID = ""
		} else {
			if o.OwnerID != "" && o.OwnerID != w.id {
				return ErrManagementOwner
			}
			o.OwnerID = w.id
			o.Generation++
		}
		old := o.Revision
		o.Revision++
		o.LastSeen = w.s.cfg.Now().UTC()
		return update(ctx, tx, "workers", o, old)
	})
}

// claim 认领槽位。认领不随 parent 取消；返回错误时事务仍可能已提交，而调用方不会再走到释放，
// 因此尽力释放一次。释放只认自己的 OwnerID，不影响其他宿主；释放失败不掩盖认领错误。
func (w *Worker) claim(parent context.Context) error {
	ctx, cancel := w.persistCtx(parent)
	err := w.owner(ctx, false)
	cancel()
	if err == nil || errors.Is(err, ErrManagementOwner) {
		return err
	}
	cleanup, cancel := w.persistCtx(parent)
	defer cancel()
	_ = w.owner(cleanup, true)
	return err
}

func (s *Service) RecoverWorkerSlot(ctx context.Context, a Actor, owner string, generation int64, reason string) error {
	return s.recoverSlot(ctx, a, "default", owner, generation, reason)
}

func (s *Service) RecoverOutboxSlot(ctx context.Context, a Actor, owner string, generation int64, reason string) error {
	return s.recoverSlot(ctx, a, "outbox", owner, generation, reason)
}

func (s *Service) recoverSlot(ctx context.Context, a Actor, slot, owner string, generation int64, reason string) error {
	if err := s.auth(ctx, a, "worker.recover", "workers", slot); err != nil {
		return err
	}
	if !validText(reason, 1024) || owner == "" {
		return ErrManagementInvalid
	}
	if s.cfg.ConfirmWorkerStopped == nil {
		return ErrManagementUnsupported
	}
	if err := s.cfg.ConfirmWorkerStopped(ctx, owner, generation); err != nil {
		return err
	}
	return s.cfg.Store.WithinTx(ctx, func(tx Tx) error {
		o, e := read[WorkerOwner](ctx, tx, "workers", "__system", slot)
		if e != nil {
			return e
		}
		if o.OwnerID != owner || o.Generation != generation {
			return ErrManagementConflict
		}
		old := o.Revision
		o.OwnerID = ""
		o.Revision++
		if e = update(ctx, tx, "workers", o, old); e != nil {
			return e
		}
		return s.audit(ctx, tx, a, "workers", slot, "recover", reason)
	})
}

func (w *Worker) Run(parent context.Context) (runErr error) {
	w.mu.Lock()
	if w.cancel != nil || w.closing {
		w.mu.Unlock()
		return ErrManagementConflict
	}
	ctx, cancel := context.WithCancel(parent)
	w.cancel = cancel
	w.mu.Unlock()
	defer close(w.done)
	defer cancel()
	if err := w.claim(parent); err != nil {
		return err
	}
	defer func() {
		cancel()
		w.mu.Lock()
		w.closing = true
		for _, c := range w.live {
			c()
		}
		w.mu.Unlock()
		w.wg.Wait()
		cleanup, cancel := w.persistCtx(parent)
		defer cancel()
		runErr = errors.Join(runErr, w.owner(cleanup, true))
	}()
	if err := w.recover(ctx); err != nil {
		// 恢复扫描收到关闭信号时按主循环正常退出，真实恢复错误仍交给宿主。
		if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
			return nil
		}
		return err
	}
	tick := time.NewTicker(w.s.cfg.Limits.PollInterval)
	defer tick.Stop()
	for {
		if err := w.poll(ctx); err != nil && !errors.Is(err, context.Canceled) {
			w.report("poll", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

// persistCtx detaches management writes from cancellation and bounds them by
// Limits.PersistTimeout, so a canceled run can still record its outcome.
func (w *Worker) persistCtx(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(parent), w.s.cfg.Limits.PersistTimeout)
}

func (w *Worker) recover(ctx context.Context) error {
	return w.s.cfg.Store.WithinTx(ctx, func(tx Tx) error {
		// 每批修改后记录即离开查询集合；从集合头继续读取，不使用会因修改而跳项的偏移分页。
		// 两类记录仍在同一事务中恢复，任一批失败均由 Store 回滚。
		const batchSize = 200
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			tasks, e := page[Task](ctx, tx, "tasks", "", Query{Statuses: []string{string(Running), string(Canceling)}, Limit: batchSize})
			if e != nil {
				return e
			}
			for _, t := range tasks {
				old := t.Revision
				t.State = Queued
				t.RecoveryNeeded = true
				t.Revision++
				if e = update(ctx, tx, "tasks", t, old); e != nil {
					return e
				}
			}
			if len(tasks) < batchSize {
				break
			}
		}
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			cs, e := page[Command](ctx, tx, "commands", "", Query{Statuses: []string{"applying"}, Limit: batchSize})
			if e != nil {
				return e
			}
			for _, c := range cs {
				old := c.Revision
				c.State = "pending"
				c.Revision++
				if e = update(ctx, tx, "commands", c, old); e != nil {
					return e
				}
			}
			if len(cs) < batchSize {
				break
			}
		}
		return nil
	})
}

func (w *Worker) poll(ctx context.Context) error {
	owner, err := read[WorkerOwner](ctx, w.s.cfg.Store, "workers", "__system", w.slot)
	if err != nil {
		return err
	}
	if owner.OwnerID != w.id {
		w.BeginShutdown()
		return ErrManagementOwner
	}
	if err = w.retryUnconfirmed(ctx); err != nil {
		return err
	}
	cs, err := all[Command](ctx, w.s.cfg.Store, "commands", "", Query{Statuses: []string{"pending", "blocked"}})
	if err != nil {
		return err
	}
	w.forget(cs)
	for _, c := range cs {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if c.AvailableAt.After(w.s.cfg.Now()) {
			continue
		}
		if c.Kind == "create_session" || c.Kind == "fork" {
			err = w.s.applySession(ctx, c)
			if err != nil && !sessionApplyFailed(err) {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				// 源会话忙或锁被占是正常等待，不当作故障上报；同类故障持续时只在首次上报。
				kind := "application_retry"
				if errors.Is(err, ErrManagementBusy) || errors.Is(err, durable.ErrLockUnavailable) {
					kind = "session_busy"
				}
				changed, e := w.retrySession(ctx, c, kind)
				if e != nil {
					if ctx.Err() != nil {
						return ctx.Err()
					}
					w.report("session_apply", e)
					continue
				}
				if changed && kind == "application_retry" {
					w.report("session_apply", err)
				}
				continue
			}
			state := "applied"
			if err != nil {
				state = "attention"
			}
			if e := w.commandState(ctx, c, state, err); e != nil {
				return e
			}
			continue
		}
		if c.Kind == "cancel" {
			w.mu.Lock()
			cancel := w.live[c.TaskID]
			w.mu.Unlock()
			if cancel != nil {
				cancel()
			}
			if err = w.commandState(ctx, c, "applied", nil); err != nil {
				return err
			}
			continue
		}
		if c.Kind == "start" || c.Kind == "resume" {
			if err = w.start(ctx, c); err != nil && !errors.Is(err, ErrManagementBusy) && !errors.Is(err, ErrManagementConflict) {
				w.report("start", err)
			}
		}
	}
	return nil
}

// forget丢弃已无待处理命令的任务的归属缓存，例如排队中被取消的任务。
func (w *Worker) forget(cs []Command) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.seen) == 0 {
		return
	}
	pending := make(map[string]bool, len(cs))
	for _, c := range cs {
		pending[c.TaskID] = true
	}
	for id := range w.seen {
		if !pending[id] {
			delete(w.seen, id)
		}
	}
}

func (w *Worker) requireOwnerTx(ctx context.Context, tx Tx) error {
	owner, e := read[WorkerOwner](ctx, tx, "workers", "__system", w.slot)
	if e != nil || owner.OwnerID != w.id {
		return ErrManagementOwner
	}
	return nil
}

// retrySession 让会话命令按 BuildRetryDelay 稍后重试，返回 ErrorKind 是否因此改变。
func (w *Worker) retrySession(ctx context.Context, c Command, kind string) (changed bool, err error) {
	err = w.s.cfg.Store.WithinTx(ctx, func(tx Tx) error {
		if e := w.requireOwnerTx(ctx, tx); e != nil {
			return e
		}
		cur, e := read[Command](ctx, tx, "commands", c.TenantID, c.ID)
		if e != nil || cur.State != "pending" {
			return e
		}
		old := cur.Revision
		changed = cur.ErrorKind != kind
		cur.ErrorKind = kind
		cur.AvailableAt = w.s.cfg.Now().Add(w.s.cfg.Limits.BuildRetryDelay).UTC()
		cur.Revision++
		return update(ctx, tx, "commands", cur, old)
	})
	return changed, err
}

func (w *Worker) commandState(ctx context.Context, c Command, state string, cause error) error {
	var orphan error
	err := w.s.cfg.Store.WithinTx(ctx, func(tx Tx) error {
		if e := w.requireOwnerTx(ctx, tx); e != nil {
			return e
		}
		cur, e := read[Command](ctx, tx, "commands", c.TenantID, c.ID)
		if e != nil {
			return e
		}
		kind := ""
		if cause != nil {
			kind = "application_failed"
			switch {
			case errors.Is(cause, ErrManagementAgentDisabled):
				kind = "agent_disabled"
			case errors.Is(cause, ErrManagementForbidden) || errors.Is(cause, ErrManagementUnauthenticated):
				kind = "permission_denied"
			case errors.Is(cause, ErrManagementUnsupported):
				kind = "implementation_missing"
			}
		}
		if cur.State == state && cur.ErrorKind == kind {
			return nil
		}
		old := cur.Revision
		cur.State = state
		cur.ErrorKind = kind
		cur.Revision++
		if cause != nil {
			if c.SessionID != "" && (c.Kind == "create_session" || c.Kind == "fork") {
				se, err := read[Session](ctx, tx, "sessions", c.TenantID, c.SessionID)
				switch {
				// 会话记录已不存在时只结掉命令；返回错误会让每轮 poll 停在这里，后面的命令永远轮不到。
				case errors.Is(err, ErrManagementNotFound):
					orphan = err
				case err != nil:
					return err
				default:
					rev := se.Revision
					se.Revision++
					se.Status = "attention"
					if err = update(ctx, tx, "sessions", se, rev); err != nil {
						return err
					}
				}
			}
		}
		return update(ctx, tx, "commands", cur, old)
	})
	// 孤儿命令结掉后不会再被取到，只在提交成功后告知宿主一次。
	if err == nil {
		w.report("session_apply", orphan)
	}
	return err
}

func (w *Worker) blockStart(ctx context.Context, c Command, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, ErrManagementAgentDisabled) || errors.Is(err, ErrManagementForbidden) || errors.Is(err, ErrManagementUnauthenticated) || errors.Is(err, ErrManagementUnsupported) {
		if e := w.commandState(ctx, c, "blocked", err); e != nil {
			return e
		}
		return ErrManagementBusy
	}
	return err
}

// authorizeResume 在消费续跑命令前重查授权。Authorizer 可用 ErrManagementNotFound 隐藏资源是否存在；
// 此处资源已读到，该错误只能表示拒绝，按无权限处理使命令转为 blocked，否则命令会一直 pending 并在每次轮询时上报。
func (w *Worker) authorizeResume(ctx context.Context, a Actor, action string, ref ResourceRef) error {
	err := w.s.cfg.Authorizer.Authorize(ctx, a, action, ref)
	if errors.Is(err, ErrManagementNotFound) {
		return ErrManagementForbidden
	}
	return err
}

func (w *Worker) start(ctx context.Context, c Command) error {
	w.mu.Lock()
	if w.closing || len(w.live) >= w.capacity() || w.live[c.TaskID] != nil {
		w.mu.Unlock()
		return ErrManagementBusy
	}
	if known, ok := w.seen[c.TaskID]; ok {
		if _, ok = w.admit(known); !ok {
			w.mu.Unlock()
			return ErrManagementBusy
		}
	}
	// 构造前预留槽位；生命周期锁不包数据库或宿主校验。
	// 即使校验不响应取消，Shutdown也能按期限返回，并保留owner等待它实际退出。
	parent := ctx
	ctx, cancel := context.WithCancel(ctx)
	w.live[c.TaskID] = cancel
	w.wg.Add(1)
	w.mu.Unlock()
	launched := false
	defer func() {
		if !launched {
			cancel()
			w.mu.Lock()
			delete(w.live, c.TaskID)
			delete(w.held, c.TaskID)
			w.mu.Unlock()
			w.wg.Done()
		}
	}()
	preview, err := read[Task](ctx, w.s.cfg.Store, "tasks", c.TenantID, c.TaskID)
	if err != nil {
		return err
	}
	if !preview.State.Terminal() {
		version, e := read[Version](ctx, w.s.cfg.Store, "versions", c.TenantID, versionID(preview.AgentID, preview.Version))
		if e != nil {
			return e
		}
		factory := w.s.cfg.Factories[version.RunnerKind]
		if factory == nil {
			return w.blockStart(ctx, c, ErrManagementUnsupported)
		}
		if _, e = validateFactory(ctx, factory, version); e != nil {
			return w.blockStart(ctx, c, ErrManagementUnsupported)
		}
		want := slot{kind: version.RunnerKind, actor: preview.Actor.TenantID + "\x00" + preview.Actor.Subject}
		w.mu.Lock()
		got, ok := w.admit(want)
		if ok {
			w.held[c.TaskID] = got
			delete(w.seen, c.TaskID)
		} else {
			w.seen[c.TaskID] = want
		}
		w.mu.Unlock()
		if !ok {
			return ErrManagementBusy
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var task Task
	var se Session
	var v Version
	var attempt, previous Attempt
	var claim buildClaim
	var inputs map[string]string
	err = w.s.cfg.Store.WithinTx(ctx, func(tx Tx) error {
		if e := w.requireOwnerTx(ctx, tx); e != nil {
			return e
		}
		cur, e := read[Command](ctx, tx, "commands", c.TenantID, c.ID)
		if e != nil {
			return e
		}
		if cur.State != "pending" && cur.State != "blocked" {
			return ErrManagementConflict
		}
		task, e = read[Task](ctx, tx, "tasks", c.TenantID, c.TaskID)
		if e != nil {
			return e
		}
		if task.State.Terminal() {
			cur.State = "applied"
			cur.ErrorKind = ""
			old := cur.Revision
			cur.Revision++
			return update(ctx, tx, "commands", cur, old)
		}
		se, e = read[Session](ctx, tx, "sessions", c.TenantID, task.SessionID)
		if e != nil {
			return e
		}
		if se.Status != "ready" || (se.ActiveTaskID != "" && se.ActiveTaskID != task.ID) {
			return ErrManagementBusy
		}
		ag, e := read[Agent](ctx, tx, "agents", c.TenantID, task.AgentID)
		if e != nil {
			return e
		}
		if !ag.Enabled {
			return ErrManagementAgentDisabled
		}
		v, e = read[Version](ctx, tx, "versions", c.TenantID, versionID(task.AgentID, task.Version))
		if e != nil {
			return e
		}
		if task.AgentID != se.AgentID || task.Version != se.Version || task.RevisionID != se.RevisionID || task.RevisionID != v.RevisionID {
			return ErrManagementConflict
		}
		if w.s.cfg.Factories[v.RunnerKind] == nil {
			return ErrManagementUnsupported
		}
		if v.RevisionID != "" {
			if _, ok := w.s.cfg.Factories[v.RunnerKind].(RevisionFactory); !ok {
				return ErrManagementUnsupported
			}
		}
		if task.State != Queued && c.Kind != "resume" {
			return ErrManagementBusy
		}
		if task.State == Running || task.State == Canceling {
			return ErrManagementBusy
		}
		inputs = map[string]string{}
		if c.Kind == "resume" {
			if c.ApprovalID == "" {
				if e = w.authorizeResume(ctx, c.Actor, "task.resume", ResourceRef{Type: "tasks", ID: task.ID, AgentID: task.AgentID, SessionID: task.SessionID, TenantID: task.TenantID, Owner: se.Owner}); e != nil {
					return e
				}
			}
			found := c.WaitID == "" && c.ReconciliationRef != "" && (task.State == Attention || task.RecoveryNeeded)
			for _, point := range task.Waits {
				// 命令受理后任务可能因另一等待点转入 Attention，此时只认核对证据。
				if point.ID != c.WaitID || task.State == Attention {
					continue
				}
				found = true
				if point.Kind == "approval" {
					ap, e := read[Approval](ctx, tx, "approvals", c.TenantID, c.ApprovalID)
					if e != nil {
						return e
					}
					if ap.Wait.ID != point.ID || ap.Wait.Epoch != point.Epoch || ap.Wait.IntentHash != point.IntentHash || (ap.State != "approved" && ap.State != "rejected") {
						return ErrManagementConflict
					}
					if e = w.authorizeResume(ctx, ap.Actor, "approval.decide", ResourceRef{Type: "approvals", ID: ap.ID, TenantID: ap.TenantID, AgentID: task.AgentID, SessionID: task.SessionID, Owner: se.Owner}); e != nil {
						return e
					}
					c.Input, _ = json.Marshal(ApprovalAnswer{ap.ID, ap.Decision, point.IntentHash})
				} else if point.Epoch != c.WaitEpoch {
					// 同一等待点重入后 ID 不变，只有纪元能区分输入针对的是哪一轮等待。
					found = false
					break
				}
				inputs[point.Key] = string(c.Input)
			}
			if !found {
				old := cur.Revision
				cur.State = "conflict"
				cur.Revision++
				return update(ctx, tx, "commands", cur, old)
			}
		}
		if task.CancelRequested && canCancelWithoutInspection(task.State, task.RecoveryNeeded) {
			old := task.Revision
			task.Revision++
			if e = w.s.finishTerminal(ctx, tx, &task, Canceled); e != nil {
				return e
			}
			if e = update(ctx, tx, "tasks", task, old); e != nil {
				return e
			}
			old = cur.Revision
			cur.State = "applied"
			cur.Revision++
			return update(ctx, tx, "commands", cur, old)
		}
		old := task.Revision
		claim = buildClaim{state: task.State, recoveryNeeded: task.RecoveryNeeded}
		task.State = Running
		task.RecoveryNeeded = false
		task.Revision++
		if e = update(ctx, tx, "tasks", task, old); e != nil {
			return e
		}
		old = se.Revision
		se.ActiveTaskID = task.ID
		se.Revision++
		if e = update(ctx, tx, "sessions", se, old); e != nil {
			return e
		}
		previous, e = lastAttempt(ctx, tx, task)
		if e != nil {
			return e
		}
		attempt = Attempt{Meta: w.s.meta(task.Actor), TaskID: task.ID, Number: previous.Number + 1, WorkerID: w.id}
		if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
			attempt.TraceID = sc.TraceID().String()
		}
		if e = insert(ctx, tx, "attempts", attempt); e != nil {
			return e
		}
		old = cur.Revision
		cur.State = "applying"
		cur.ErrorKind = ""
		cur.Revision++
		return update(ctx, tx, "commands", cur, old)
	})
	if err != nil {
		return w.blockStart(ctx, c, err)
	}
	if task.State != Running || attempt.ID == "" {
		return nil
	}
	runCtx := ctx
	launched = true
	go func() {
		defer w.wg.Done()
		defer cancel()
		defer func() { w.mu.Lock(); delete(w.live, task.ID); delete(w.held, task.ID); w.mu.Unlock() }()
		defer func() {
			if p := recover(); p != nil {
				w.report("task_panic", agentErrors.NewPanicError("management.task", p))
			}
		}()
		tracer := w.s.cfg.Tracer
		if tracer == nil {
			tracer = observe.TracerFromContext(runCtx)
		}
		traced, span := tracer.Start(runCtx, "management.task")
		defer span.End()
		observe.AddRemoteSpanLink(traced, previous.TraceParent, "")
		if sc := span.SpanContext(); sc.IsValid() {
			attempt.TraceID = sc.TraceID().String()
			carrier := propagation.MapCarrier{}
			propagation.TraceContext{}.Inject(traced, carrier)
			attempt.TraceParent = carrier["traceparent"]
			next := attempt
			next.Revision++
			if e := w.s.cfg.Store.WithinTx(traced, func(tx Tx) error { return update(traced, tx, "attempts", next, attempt.Revision) }); e == nil {
				attempt = next
			} else {
				w.report("trace", e)
			}
		}
		w.execute(traced, parent, c, task, se, v, attempt, inputs, claim)
	}()
	return nil
}
func outcomeID(t Task) string { return durable.ChildKey(t.ExecutionKey, "management/outcome/v1") }
func loadOutcome(ctx context.Context, j durable.Store, t Task, versionHash string) (RunResult, error) {
	snap, e := j.Load(ctx, outcomeID(t))
	if e != nil {
		return RunResult{}, e
	}
	var envelope struct {
		TaskID, VersionHash, InputHash string
		Result                         RunResult
	}
	if e = json.Unmarshal(snap.Data, &envelope); e != nil {
		return RunResult{}, fmt.Errorf("%w: %w", ErrManagementConflict, e)
	}
	if envelope.TaskID != t.ID || envelope.InputHash != t.InputHash || envelope.VersionHash != versionHash {
		return RunResult{}, ErrManagementConflict
	}
	return envelope.Result, nil
}

func saveOutcome(ctx context.Context, j durable.Store, t Task, v Version, result RunResult) (err error) {
	id := outcomeID(t)
	lockCtx, unlock, e := j.Lock(ctx, id)
	if e != nil {
		return e
	}
	ctx = lockCtx
	defer func() { err = errors.Join(err, unlock()) }()
	raw, e := encode(struct {
		TaskID, VersionHash, InputHash string
		Result                         RunResult
	}{t.ID, v.ConfigHash, t.InputHash, result})
	if e != nil {
		return e
	}
	return j.Save(ctx, id, &durable.Snapshot{Version: "management/outcome/v1", RunID: t.ID, Data: raw})
}

// persistOutcome 在 PersistTimeout 内重试暂时性写失败：执行已经结束，丢了结果只能人工核对。
func (w *Worker) persistOutcome(ctx context.Context, j durable.Store, t Task, v Version, result RunResult) error {
	ctx, cancel := w.persistCtx(ctx)
	defer cancel()
	for delay := 10 * time.Millisecond; ; delay = min(2*delay, time.Second) {
		err := saveOutcome(ctx, j, t, v, result)
		if err == nil || !dependencyRetryable(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(delay):
		}
	}
}

// settleOutcome 保存结果信封。执行已经结束、结果已知，存储暂时写不进时上报原因，
// 仍以该结果提交任务，此时 t.ResultRef 为空；重试不会好转的错误说明日志不可信，停在 attention。
func (w *Worker) settleOutcome(ctx context.Context, j durable.Store, t *Task, v Version, result *RunResult) error {
	err := w.persistOutcome(ctx, j, *t, v, *result)
	switch {
	case err == nil:
		t.ResultRef = outcomeID(*t)
	case dependencyRetryable(err):
		w.report("outcome", err)
	default:
		result.Outcome = "attention"
		result.ErrorKind = "outcome_unconfirmed"
		return err
	}
	return nil
}

// dependencyRetryable 报告依赖失败能否靠重试恢复。未分类的 I/O 错误按暂时故障处理；
// 权限、内容损坏与归属冲突重试不会好转。
func dependencyRetryable(err error) bool {
	if errors.Is(err, fs.ErrPermission) || errors.Is(err, ErrManagementConflict) {
		return false
	}
	switch agentErrors.KindOf(err) {
	case agentErrors.KindInternal, agentErrors.KindUnavailable, agentErrors.KindTimeout, agentErrors.KindRateLimited:
		var panicked *agentErrors.PanicError
		return !errors.As(err, &panicked)
	default:
		return false
	}
}

// approvalUnread 报告本次运行是否只因读不到审批记录 readErr 而停下：所回答的审批点被记为拒绝，或运行直接返回该错误。
func approvalUnread(c Command, result RunResult, runErr, readErr error) bool {
	if errors.Is(runErr, durable.ErrOperationAttention) {
		return false
	}
	for _, point := range result.Waits {
		if point.ID == c.WaitID {
			return point.Kind == "approval" && point.Rejected
		}
	}
	return errors.Is(runErr, readErr)
}

func (w *Worker) execute(ctx, parent context.Context, c Command, t Task, se Session, v Version, attempt Attempt, inputs map[string]string, claim buildClaim) {
	result := RunResult{}
	var runErr error
	blockKind := ""
	inspected := false
	var unlock func() error
	// 运行前的依赖失败没有执行任何步骤：可恢复的按阻塞重排原命令，其余交 finish。
	// 已请求取消的任务不再重排，否则依赖持续故障时取消永远不能完成。
	unready := func(err error) bool {
		runErr = err
		if parent.Err() != nil {
			return true
		}
		if ctx.Err() == nil && (t.CancelRequested || !dependencyRetryable(err)) {
			return false
		}
		blockKind = "storage_unavailable"
		// 同一段持续故障只上报一次；取消引起的中断不是故障。
		if ctx.Err() == nil && c.ErrorKind != blockKind {
			w.report("start", err)
		}
		return true
	}
	j := session.DurableStore(w.s.cfg.Sessions, se.LogID)
	defer func() {
		if p := recover(); p != nil {
			blockKind = ""
			runErr = agentErrors.Newf(agentErrors.KindInternal, "运行回调发生 panic")
			result = RunResult{Outcome: "attention", ErrorKind: "panic"}
		}
		// 先完成任务终态/阻塞提交，再释放跨进程会话锁，避免解锁后、提交前出现并发竞争窗口。
		defer func() {
			if unlock != nil {
				w.report("session_unlock", unlock())
			}
		}()
		doneCtx, cancel := w.persistCtx(ctx)
		defer cancel()
		if blockKind != "" {
			if e := w.blockBuild(doneCtx, c, t, attempt, claim, blockKind); e != nil {
				w.report("build_blocked", e)
			}
			return
		}
		if !inspected && result.Outcome == "" && parent.Err() == nil {
			w.report("start", runErr)
			// 此前的执行尚未核对，不能把它写成执行失败。
			if !canCancelWithoutInspection(claim.state, claim.recoveryNeeded) {
				result = RunResult{Outcome: "attention", ErrorKind: "start_failed"}
			}
		}
		if e := w.finish(doneCtx, c, t, attempt, result, runErr, parent.Err() != nil); e != nil {
			w.report("finish", e)
		}
	}()
	acquireCtx, acquireCancel := context.WithCancel(ctx)
	defer acquireCancel()
	acquireTimer := time.AfterFunc(w.s.cfg.Limits.PersistTimeout, acquireCancel)
	lockCtx, lockUnlock, err := w.s.cfg.Sessions.Lock(acquireCtx, se.LogID, "management/execution")
	if !acquireTimer.Stop() && err == nil {
		_ = lockUnlock()
		err = fmt.Errorf("%w: %w", durable.ErrLockUnavailable, context.DeadlineExceeded)
	}
	if err != nil {
		runErr = err
		// 崩溃进程的租约过期前锁不可用；此时尚未执行任何步骤，按阻塞重排而非终结任务。
		if errors.Is(err, durable.ErrLockUnavailable) && parent.Err() == nil {
			blockKind = "session_locked"
			return
		}
		unready(err)
		return
	}
	unlock = lockUnlock
	ctx = lockCtx
	loadCtx, loadCancel := w.persistCtx(ctx)
	cached, err := loadOutcome(loadCtx, j, t, v.ConfigHash)
	loadCancel()
	if err == nil && (cached.Outcome == "completed" || cached.Outcome == "failed" || cached.Outcome == "canceled") {
		result = cached
		t.ResultRef = outcomeID(t)
		return
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		if !unready(err) {
			w.report("start", err)
			result = RunResult{Outcome: "attention", ErrorKind: "outcome_unreadable"}
		}
		return
	}
	controller, err := budget.NewDurable(t.Budget, j)
	if err != nil {
		runErr = err
		return
	}
	scope, err := execution.NewScope(execution.Config{RunID: t.RunID, SessionID: se.LogID, Journal: j, Budget: controller, Tracer: w.s.cfg.Tracer})
	if err != nil {
		runErr = err
		return
	}
	readScope, err := execution.NewScope(execution.Config{RunID: t.RunID, SessionID: se.LogID, Journal: j})
	if err != nil {
		runErr = err
		return
	}
	// 构建时长由宿主决定，不套用 PersistTimeout；取消与关闭照常打断它。
	buildBound, buildCancel, err := readScope.Bind(ctx)
	if err != nil {
		unready(err)
		return
	}
	defer buildCancel()
	var approvalErr atomic.Pointer[error]
	resources := Resources{Task: t, Session: se, Scope: scope, Journal: j, Budget: controller, Sessions: w.s.cfg.Sessions, ApprovalReader: func(ctx context.Context, id string) (Approval, error) {
		ap, err := read[Approval](ctx, w.s.cfg.Store, "approvals", t.TenantID, id)
		if err != nil && (ctx.Err() != nil || dependencyRetryable(err)) {
			approvalErr.Store(&err)
		}
		return ap, err
	}}
	binding, err := w.s.cfg.Factories[v.RunnerKind].Build(buildBound, v, resources)
	if err != nil {
		var cleanupErr error
		if binding.Cleanup != nil {
			cleanupErr = w.cleanup(ctx, binding.Cleanup)
		}
		runErr = errors.Join(err, cleanupErr)
		var retryable *RetryableBuildError
		interrupted := ctx.Err() != nil && parent.Err() == nil
		if binding.Runtime == nil && cleanupErr == nil && (interrupted || errors.As(err, &retryable) && retryable != nil) {
			blockKind = "build_unavailable"
		}
		return
	}
	if binding.Cleanup != nil {
		defer func() { _ = w.cleanup(ctx, binding.Cleanup) }()
	}
	if binding.Runtime == nil {
		runErr = ErrManagementInvalid
		return
	}
	spec := RunSpec{Task: t, ResumeInputs: inputs}
	inspectionCtx, inspectionCancel := w.persistCtx(ctx)
	defer inspectionCancel()
	inspectBound, inspectCancel, err := readScope.Bind(inspectionCtx)
	if err != nil {
		unready(err)
		return
	}
	defer inspectCancel()
	evidence, err := binding.Runtime.Inspect(inspectBound, spec)
	if err != nil {
		if !unready(err) {
			w.report("start", err)
			result = RunResult{Outcome: "attention", ErrorKind: "inspection_failed"}
		}
		return
	}
	inspected = true
	if evidence.State == "completed" {
		result = evidence.Result
		runErr = w.confirmOutcome(ctx, j, &t, v, &result)
		return
	}
	if evidence.State != "absent" && evidence.State != "waiting" && (c.ReconciliationRef == "" || t.CancelRequested) {
		result = evidence.Result
		result.Outcome = "attention"
		if result.ErrorKind == "" {
			result.ErrorKind = "unknown_evidence"
		}
		return
	}
	if t.CancelRequested {
		result.Outcome = "interrupted"
		runErr = context.Canceled
		return
	}
	bound, cancel, err := scope.Bind(ctx)
	if err != nil {
		unready(err)
		return
	}
	defer cancel()
	if c.ReconciliationRef != "" {
		if w.s.cfg.Reconciliations == nil || !v.Capabilities.Reconcile {
			result = RunResult{Outcome: "attention", ErrorKind: "reconciliation_unsupported"}
			return
		}
		rec, e := w.s.cfg.Reconciliations.Lookup(bound, c.Actor, c.ReconciliationRef)
		if e != nil || rec.TenantID != t.TenantID || rec.TaskID != t.ID || rec.VersionHash != v.ConfigHash || rec.EvidenceHash != c.ReconciliationHash || !sameOperations(t.Operations, rec.OperationRefs) {
			result = RunResult{Outcome: "attention", ErrorKind: "reconciliation_mismatch"}
			runErr = e
			return
		}
		reconciler, ok := binding.Runtime.(RuntimeReconciler)
		if !ok {
			result = RunResult{Outcome: "attention", ErrorKind: "reconciliation_unsupported"}
			return
		}
		spec.Reconciliation = &rec
		evidence, err = reconciler.Reconcile(bound, spec, rec)
		if err != nil {
			result = RunResult{Outcome: "attention", ErrorKind: "reconciliation_failed"}
			runErr = err
			return
		}
		if evidence.State == "completed" {
			result = evidence.Result
			runErr = w.confirmOutcome(ctx, j, &t, v, &result)
			return
		}
	}
	if evidence.State != "absent" && evidence.State != "waiting" {
		result = evidence.Result
		result.Outcome = "attention"
		if result.ErrorKind == "" {
			result.ErrorKind = "unknown_evidence"
		}
		return
	}
	result, runErr = binding.Runtime.Run(bound, spec)
	// 审批记录暂时读不到时校验没有结论：运行时会把它当成拒绝或执行失败。决定仍然有效，
	// 按阻塞重排同一命令，不落结果。
	if e := approvalErr.Load(); e != nil && approvalUnread(c, result, runErr, *e) {
		result = RunResult{}
		unready(*e)
		return
	}
	if runErr != nil {
		if waits := durable.Waits(runErr); waits != nil {
			result.Outcome = "waiting"
			if len(result.Waits) == 0 {
				result.Waits = WaitPoints(waits)
			}
		} else if errors.Is(runErr, durable.ErrOperationAttention) {
			result.Outcome = "attention"
			result.ErrorKind = "unknown_effect"
		} else if errors.Is(runErr, context.Canceled) {
			result.Outcome = "interrupted"
		} else if errors.Is(runErr, budget.ErrBudgetFrozen) {
			result.Outcome = "failed"
			result.ErrorKind = "budget_frozen"
		} else if budget.IsBudgetStop(runErr) {
			result.Outcome = "failed"
			result.ErrorKind = "budget_exhausted"
		} else {
			result.Outcome = "failed"
			result.ErrorKind = "execution"
			// 版本或宿主工具定义在本轮开始后变了，已完成的操作无法按原意图回放；重试同一任务不会成功。
			if errors.Is(runErr, durable.ErrOperationIntentChanged) {
				result.ErrorKind = "intent_changed"
			}
			// 任务记录只留 ErrorKind，原因交给宿主。
			w.report("run", runErr)
		}
	}
	if result.Outcome == "" {
		result.Outcome = "failed"
		result.ErrorKind = "missing_outcome"
	}
	if over(len(result.Output), w.s.cfg.Limits.MaxOutputBytes) {
		result.Output = nil
		result.Outcome = "failed"
		result.ErrorKind = "output_limit"
	}
	if result.FinishedAt.IsZero() {
		result.FinishedAt = w.s.cfg.Now().UTC()
	}
	if result.Outcome != "interrupted" {
		if e := w.settleOutcome(ctx, j, &t, v, &result); e != nil {
			runErr = e
		}
	}
	// 执行后进入 attention 时以本次结果为准：没有未决操作也要覆盖上一次的列表。
	if result.Outcome == "attention" && result.Operations == nil {
		result.Operations = []durable.OperationRef{}
	}
}

// cleanup 执行宿主清理并上报失败；panic 与返回错误同样处理，不改变已经得到的任务结果。
func (w *Worker) cleanup(ctx context.Context, fn func(context.Context) error) (err error) {
	ctx, cancel := w.persistCtx(ctx)
	defer cancel()
	defer func() {
		if p := recover(); p != nil {
			err = agentErrors.NewPanicError("management.cleanup", p)
		}
		w.report("cleanup", err)
	}()
	return fn(ctx)
}

func (w *Worker) confirmOutcome(ctx context.Context, j durable.Store, t *Task, v Version, result *RunResult) error {
	if result.Outcome != "completed" || !json.Valid(result.Output) {
		result.Outcome = "attention"
		result.ErrorKind = "invalid_completion_evidence"
		return ErrManagementConflict
	}
	if over(len(result.Output), w.s.cfg.Limits.MaxOutputBytes) {
		result.Outcome = "failed"
		result.ErrorKind = "output_limit"
		result.Output = nil
	}
	if result.FinishedAt.IsZero() {
		result.FinishedAt = w.s.cfg.Now().UTC()
	}
	return w.settleOutcome(ctx, j, t, v, result)
}

func WaitPoints(waits []*durable.WaitError) []WaitPoint {
	out := []WaitPoint{}
	seen := map[string]bool{}
	for _, wait := range waits {
		if len(wait.Path) == 0 {
			continue
		}
		key := wait.Path[len(wait.Path)-1].Key
		var c durable.InterruptContinuation
		if json.Unmarshal(wait.Continuation, &c) != nil || c.ID == "" {
			continue
		}
		var info struct {
			Kind       string `json:"kind"`
			IntentHash string `json:"intent_hash"`
		}
		_ = json.Unmarshal(c.Info, &info)
		kind := "input"
		if info.Kind == "approval" {
			kind = "approval"
		}
		hash := digest(c.Info)
		if info.IntentHash != "" {
			hash = info.IntentHash
		}
		id := digest([]byte(key + "\x00" + c.ID + "\x00" + hash))
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, WaitPoint{ID: id, Kind: kind, Key: key, InterruptID: c.ID, IntentHash: hash, Info: c.Info, Rejected: c.Rejected, Reason: c.Reason})
	}
	return out
}

// reopenApproval 让没有被采纳的决定可以重新作出：审批点仍在等待，而决定的续跑命令已经结束，
// 不重置的话既不能再次决定，也没有命令能继续任务。原决定留在审计记录里。
func (w *Worker) reopenApproval(ctx context.Context, tx Tx, c Command, ap Approval, point WaitPoint) error {
	if ap.State != "approved" && ap.State != "rejected" {
		return nil
	}
	if ap.CommandID == c.ID {
		if !point.Rejected {
			return nil
		}
	} else {
		cmd, err := read[Command](ctx, tx, "commands", ap.TenantID, ap.CommandID)
		if err != nil {
			return err
		}
		// 审批续跑已执行、任务随后停在 attention 时，核对续跑又停在这里说明决定没有被采纳。
		if cmd.State != "conflict" && (c.ReconciliationRef == "" || cmd.State != "applied") {
			return nil
		}
	}
	old := ap.Revision
	ap.Wait, ap.State = point, "pending"
	ap.Decision, ap.Reason, ap.DecidedAt, ap.Actor = "", "", nil, Actor{}
	ap.CommandID, ap.CommandState = "", ""
	ap.Revision++
	if err := update(ctx, tx, "approvals", ap, old); err != nil {
		return err
	}
	return w.s.audit(ctx, tx, c.Actor, "approvals", ap.ID, "reopen", point.Reason)
}

func (w *Worker) finish(ctx context.Context, c Command, original Task, attempt Attempt, result RunResult, runErr error, stopping bool) error {
	if result.FinishedAt.IsZero() {
		result.FinishedAt = w.s.cfg.Now().UTC()
	}
	return w.s.cfg.Store.WithinTx(ctx, func(tx Tx) error {
		owner, e := read[WorkerOwner](ctx, tx, "workers", "__system", w.slot)
		if e != nil || owner.OwnerID != w.id {
			return ErrManagementOwner
		}
		t, e := read[Task](ctx, tx, "tasks", original.TenantID, original.ID)
		if e != nil {
			return e
		}
		if t.State.Terminal() {
			return nil
		}
		old := t.Revision
		t.Revision++
		t.ErrorKind = result.ErrorKind
		if result.Operations != nil {
			t.Operations = result.Operations
		}
		if t.CancelRequested && result.Outcome == "waiting" {
			result.Outcome = "canceled"
		}
		switch result.Outcome {
		case "canceled":
			t.State = Canceled
			t.Waits = nil
		case "completed":
			t.State = Succeeded
			t.Result = result.Output
			t.ResultRef = original.ResultRef
			t.Waits = nil
		case "waiting":
			if len(result.Waits) == 0 {
				t.State = Attention
				t.ErrorKind = "unlocated_wait"
			} else {
				t.State = WaitingInput
				t.Waits = result.Waits
				for i := range t.Waits {
					point := &t.Waits[i]
					for _, prev := range original.Waits {
						// 输入回答被接受后同一等待点再次出现是新一轮等待：换新纪元使针对旧一轮的命令失效。
						// 回答被校验拒绝时仍是同一轮；审批记录按等待点 ID 唯一，换纪元会使其无法再决定，二者都保留纪元。
						if prev.ID == point.ID && (prev.ID != c.WaitID || point.Rejected || point.Kind == "approval") {
							point.Epoch = prev.Epoch
						}
					}
					if point.Epoch == 0 {
						t.WaitEpoch++
						point.Epoch = t.WaitEpoch
					}
					if point.Kind == "approval" {
						t.State = WaitingApproval
						apID := digest([]byte(t.ID + "/" + point.ID))
						ap, e := read[Approval](ctx, tx, "approvals", t.TenantID, apID)
						if errors.Is(e, ErrManagementNotFound) {
							ap = Approval{Meta: w.s.meta(t.Actor), TaskID: t.ID, AgentID: t.AgentID, SessionID: t.SessionID, Wait: *point, State: "pending"}
							ap.ID = apID
							if e = insert(ctx, tx, "approvals", ap); e != nil {
								return e
							}
						} else if e != nil {
							return e
						} else if e = w.reopenApproval(ctx, tx, c, ap, *point); e != nil {
							return e
						}
					}
				}
			}
		case "attention":
			t.State = Attention
		case "interrupted":
			if stopping {
				t.State = Queued
				t.RecoveryNeeded = true
			} else if t.CancelRequested {
				t.State = Canceled
			} else {
				t.State = Attention
				t.ErrorKind = "interrupted"
			}
		default:
			if stopping && (errors.Is(runErr, context.Canceled) || result.Outcome == "") {
				t.State = Queued
				t.RecoveryNeeded = true
			} else if t.CancelRequested && errors.Is(runErr, context.Canceled) {
				t.State = Canceled
			} else {
				t.State = Failed
				if t.ErrorKind == "" {
					t.ErrorKind = "execution"
				}
			}
		}
		if t.State.Terminal() {
			if e = w.s.finishTerminal(ctx, tx, &t, t.State); e != nil {
				return e
			}
		}
		if e = update(ctx, tx, "tasks", t, old); e != nil {
			return e
		}
		cmd, e := read[Command](ctx, tx, "commands", c.TenantID, c.ID)
		if e != nil {
			return e
		}
		rev := cmd.Revision
		cmd.Revision++
		cmd.State = "applied"
		for _, point := range result.Waits {
			if point.ID == c.WaitID && point.Rejected {
				cmd.State = "conflict"
				cmd.ErrorKind = "validation_rejected"
			}
		}
		if t.RecoveryNeeded {
			cmd.State = "pending"
		}
		if e = update(ctx, tx, "commands", cmd, rev); e != nil {
			return e
		}
		attempt.FinishedAt = &result.FinishedAt
		attempt.Outcome = string(t.State)
		attempt.Revision++
		if e = update(ctx, tx, "attempts", attempt, attempt.Revision-1); e != nil {
			return e
		}
		return w.s.audit(ctx, tx, t.Actor, "tasks", t.ID, "state", string(t.State))
	})
}
