package leasestore

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/session"
	agentErrors "github.com/kart-io/goagent/errors"
)

type sessionFenceKey struct{}

// withSessionFence 把本会话刚获取的租约附加到 lockCtx 上，供后续 Append/AppendAll 校验（D-03）。
func withSessionFence(ctx context.Context, l Lease) context.Context {
	prev, _ := ctx.Value(sessionFenceKey{}).([]Lease)
	next := make([]Lease, len(prev), len(prev)+1)
	copy(next, prev)
	next = append(next, l)
	return context.WithValue(ctx, sessionFenceKey{}, next)
}

func sessionFencesFrom(ctx context.Context, ns string) []Lease {
	all, _ := ctx.Value(sessionFenceKey{}).([]Lease)
	if len(all) == 0 {
		return nil
	}
	var out []Lease
	for _, l := range all {
		if l.NS == ns {
			out = append(out, l)
		}
	}
	return out
}

// SessionStore implements session.Store and session.Deleter on a
// SessionBackend. It shares the leases and renewal of the Store it was created
// from; closing that Store stops its locks.
//
// Lock is a lease in the session's namespace with the semantics of Store.Lock:
// the returned lockCtx is canceled with durable.ErrLeaseLost if the lease is
// lost before unlock, and carries the lease token so Append/AppendAll verify
// all held session leases (both conversation and snapshot events) in the same
// backend transaction. Appending a boundary snapshot event also verifies that
// this process holds session.DurableLockName(snapshot ID); a holder that was
// taken over gets durable.ErrLeaseLost.
type SessionStore struct {
	root    *Store
	backend SessionBackend
}

var (
	_ session.Store   = (*SessionStore)(nil)
	_ session.Deleter = (*SessionStore)(nil)
)

// NewSessionStore returns a session store on backend that locks through root.
func NewSessionStore(root *Store, backend SessionBackend) (*SessionStore, error) {
	if root == nil || backend == nil {
		return nil, agentErrors.New(agentErrors.KindInvalidConfig, "leasestore.NewSessionStore 需要 Store 与 SessionBackend")
	}
	return &SessionStore{root: root, backend: backend}, nil
}

func validSessionID(id string) error {
	if id == "" {
		return agentErrors.New(agentErrors.KindInvalidInput, "会话 ID 不能为空")
	}
	if !utf8.ValidString(id) {
		return agentErrors.Newf(agentErrors.KindInvalidInput, "会话 ID 不是合法的 UTF-8：%q", id)
	}
	return nil
}

// Lock implements session.Store.
func (s *SessionStore) Lock(ctx context.Context, id, name string) (context.Context, func() error, error) {
	if err := validSessionID(id); err != nil {
		return nil, nil, err
	}
	lockCtx, lease, unlock, err := s.root.lockLease(ctx, SessionNS(id), name)
	if err != nil {
		return nil, nil, err
	}
	return withSessionFence(lockCtx, lease), unlock, nil
}

// fences 返回 ctx 携带的本会话租约及 events 中各持久快照对应的本进程租约，按名称排序去重；
// 任一租约已丢失或令牌被替换时返回 ErrLeaseLost。
func (s *SessionStore) fences(ctx context.Context, id string, events []session.Event) ([]Lease, error) {
	ns := SessionNS(id)
	var leases []Lease
	for _, l := range sessionFencesFrom(ctx, ns) {
		held, ok := s.root.held(l.NS, l.ID)
		if !ok || held.Token != l.Token {
			return nil, fmt.Errorf("%w：会话 %q 中 %q 的租约已失效", durable.ErrLeaseLost, id, l.ID)
		}
		leases = append(leases, l)
	}
	for _, ev := range events {
		if ev.Type != constants.SessionEventBoundarySnapshot {
			continue
		}
		var d session.BoundaryData
		if err := json.Unmarshal(ev.Data, &d); err != nil {
			return nil, fmt.Errorf("快照事件损坏：%w", err)
		}
		name := session.DurableLockName(d.ID)
		l, ok := s.root.held(ns, name)
		if !ok {
			return nil, fmt.Errorf("%w：本进程未持有会话 %q 中 %q 的锁", durable.ErrLeaseLost, id, name)
		}
		leases = append(leases, l)
	}
	// 同一会话可能包含多个租约，按租约名称排序，避免后端死锁。
	slices.SortFunc(leases, func(a, b Lease) int {
		if c := strings.Compare(a.ID, b.ID); c != 0 {
			return c
		}
		return strings.Compare(a.Token, b.Token)
	})
	return slices.Compact(leases), nil
}

func (s *SessionStore) plan(ctx context.Context, batch session.AppendBatch) (EventBatch, error) {
	fences, err := s.fences(ctx, batch.ID, batch.Events)
	if err != nil {
		return EventBatch{}, err
	}
	now := s.root.now().UTC()
	n := len(batch.Events)
	plan := EventBatch{
		SessionID: batch.ID, Expected: batch.Expected, Fences: fences,
		Seqs: make([]int64, n), Types: make([]string, n), Data: make([][]byte, n),
	}
	for i, ev := range batch.Events {
		ev.Seq = batch.Expected + int64(i) + 1
		if ev.Time.IsZero() {
			ev.Time = now
		}
		plan.Seqs[i], plan.Types[i] = ev.Seq, ev.Type
		if plan.Data[i], err = json.Marshal(ev); err != nil {
			return EventBatch{}, err
		}
	}
	return plan, nil
}

// Append implements session.Store.
func (s *SessionStore) Append(ctx context.Context, id string, expected int64, events ...session.Event) (_ int64, err error) {
	defer func() { err = durable.JoinLeaseLost(ctx, err) }()
	if err := validSessionID(id); err != nil {
		return 0, err
	}
	plan, err := s.plan(ctx, session.AppendBatch{ID: id, Expected: expected, Events: events})
	if err != nil {
		return 0, err
	}
	if len(events) == 0 && len(plan.Fences) == 0 {
		cur, err := s.backend.LastSeq(ctx, id)
		if err == nil && cur != expected {
			err = Conflict(id, expected, cur)
		}
		return cur, err
	}
	start := time.Now() // wallclock: 本地租约续期截止使用单调时钟，与 time.Until(h.deadline) 对齐
	err = s.backend.AppendEvents(ctx, []EventBatch{plan}, s.root.cfg.LeaseTTL)
	s.root.finishFences(plan.Fences, start, err)
	if err != nil {
		return 0, err
	}
	return expected + int64(len(events)), nil
}

// AppendAll implements session.BatchAppender: all batches are applied in one backend
// transaction.
func (s *SessionStore) AppendAll(ctx context.Context, batches ...session.AppendBatch) (_ []int64, err error) {
	defer func() { err = durable.JoinLeaseLost(ctx, err) }()
	if err := session.ValidateBatches(batches); err != nil {
		return nil, err
	}
	if len(batches) == 0 {
		return nil, nil
	}
	plans := make([]EventBatch, len(batches))
	lasts := make([]int64, len(batches))
	var allFences []Lease
	for i, batch := range batches {
		plan, err := s.plan(ctx, batch)
		if err != nil {
			return nil, err
		}
		plans[i], lasts[i] = plan, batch.Expected+int64(len(batch.Events))
		allFences = append(allFences, plan.Fences...)
	}
	// 按会话 ID 排序，避免并发批量追加在后端互相等待行锁。
	slices.SortFunc(plans, func(a, b EventBatch) int { return strings.Compare(a.SessionID, b.SessionID) })
	start := time.Now() // wallclock: 本地租约续期截止使用单调时钟，与 time.Until(h.deadline) 对齐
	err = s.backend.AppendEvents(ctx, plans, s.root.cfg.LeaseTTL)
	s.root.finishFences(allFences, start, err)
	if err != nil {
		return nil, err
	}
	return lasts, nil
}

// Read implements session.Store.
func (s *SessionStore) Read(ctx context.Context, id string, after int64) (_ []session.Event, err error) {
	defer func() { err = durable.JoinLeaseLost(ctx, err) }()
	raws, err := s.backend.ReadEvents(ctx, id, after)
	if err != nil {
		return nil, err
	}
	events := make([]session.Event, len(raws))
	for i, raw := range raws {
		if err := json.Unmarshal(raw, &events[i]); err != nil {
			return nil, fmt.Errorf("会话 %q 的事件已损坏：%w", id, err)
		}
	}
	return events, nil
}

// List implements session.Store.
func (s *SessionStore) List(ctx context.Context) ([]string, error) {
	return s.backend.ListSessions(ctx)
}

// Delete implements session.Deleter.
func (s *SessionStore) Delete(ctx context.Context, id string) (err error) {
	defer func() { err = durable.JoinLeaseLost(ctx, err) }()
	if err := validSessionID(id); err != nil {
		return err
	}
	return s.backend.DeleteSession(ctx, id)
}

// Fork implements session.Store.
func (s *SessionStore) Fork(ctx context.Context, src, dst string, upTo int64) (err error) {
	defer func() { err = durable.JoinLeaseLost(ctx, err) }()
	if err := validSessionID(dst); err != nil {
		return err
	}
	return s.backend.ForkSession(ctx, src, dst, upTo)
}
