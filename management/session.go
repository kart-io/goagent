package management

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/session"
)

func (s *Service) CreateSession(ctx context.Context, a Actor, r CreateSessionRequest) (Session, error) {
	if err := s.auth(ctx, a, "session.write", "agents", r.AgentID); err != nil {
		return Session{}, err
	}
	return mutate(s, ctx, a, r.IdempotencyKey, "session.create", r, func(tx Tx) (Session, error) {
		se, err := s.newSession(ctx, tx, a, r.AgentID, r.Version)
		if err != nil {
			return se, err
		}
		return se, s.insertSession(ctx, tx, a, se)
	})
}

// newSession 解析会话要用的 agent 版本，返回尚未写入的会话。
func (s *Service) newSession(ctx context.Context, tx Tx, a Actor, agentID, version string) (Session, error) {
	ag, err := read[Agent](ctx, tx, "agents", a.TenantID, agentID)
	if err != nil {
		return Session{}, err
	}
	if !ag.Enabled {
		return Session{}, ErrManagementConflict
	}
	if version == "" {
		version = ag.PublishedVersion
	}
	if version == "" {
		return Session{}, ErrManagementInvalid
	}
	// 用未发布的版本开会话等同于让它上线，须具备发布权限。
	if version != ag.PublishedVersion {
		if err = s.cfg.Authorizer.Authorize(ctx, a, "agent.publish", ResourceRef{Type: "agents", ID: ag.ID, TenantID: a.TenantID, AgentID: ag.ID}); err != nil {
			return Session{}, err
		}
	}
	selected, err := read[Version](ctx, tx, "versions", a.TenantID, versionID(ag.ID, version))
	if err != nil {
		return Session{}, err
	}
	se := Session{Meta: s.meta(a), AgentID: ag.ID, Version: version, RevisionID: selected.RevisionID, Status: "preparing"}
	se.LogID = "management/session/" + se.ID
	return se, nil
}

func (s *Service) insertSession(ctx context.Context, tx Tx, a Actor, se Session) error {
	if err := insert(ctx, tx, "sessions", se); err != nil {
		return err
	}
	if _, err := s.command(ctx, tx, a, "create_session", "", se.ID); err != nil {
		return err
	}
	return s.audit(ctx, tx, a, "sessions", se.ID, "create", "")
}

// MaxContextIDBytes bounds a caller-chosen context ID, matching the
// Idempotency-Key limit.
const MaxContextIDBytes = 256

// contextSessionID 由租户、调用方、agent 与 contextId 确定会话 ID；长度前缀避免拼接歧义。
// 会话事件日志按 LogID 全局寻址、不分租户，租户必须进摘要。
func contextSessionID(tenantID, subject, agentID, contextID string) string {
	return "a2a." + digest(fmt.Appendf(nil, "%d:%s%d:%s%d:%s%d:%s", len(tenantID), tenantID, len(subject), subject, len(agentID), agentID, len(contextID), contextID))
}

// ownsContext 判断会话是否由 a 以 contextId 为 agentID 建立；ID 必须与字段重新推导一致，
// 字段被改写过的记录不予承认。
func ownsContext(a Actor, agentID string, se Session) bool {
	return se.Owner == a.Subject && se.AgentID == agentID && se.ID == contextSessionID(a.TenantID, a.Subject, agentID, se.ContextID)
}

// ContextSession returns the session that a's contextID maps to for agentID,
// creating it with the agent's published version on first use. Sessions are
// keyed by Subject, agent and contextID, so another principal using the same
// contextID gets its own session. A session that exists under the key but is
// not owned by a is reported as ErrManagementNotFound. After the session is
// deleted, the same contextID creates a new empty session.
func (s *Service) ContextSession(ctx context.Context, a Actor, agentID, contextID string) (Session, error) {
	if contextID == "" || len(contextID) > MaxContextIDBytes {
		return Session{}, ErrManagementInvalid
	}
	if err := s.auth(ctx, a, "session.write", "agents", agentID); err != nil {
		return Session{}, err
	}
	id := contextSessionID(a.TenantID, a.Subject, agentID, contextID)
	var se Session
	err := s.cfg.Store.WithinTx(ctx, func(tx Tx) error {
		var e error
		if se, e = read[Session](ctx, tx, "sessions", a.TenantID, id); !errors.Is(e, ErrManagementNotFound) {
			return e
		}
		if se, e = s.newSession(ctx, tx, a, agentID, ""); e != nil {
			return e
		}
		se.ID, se.LogID, se.ContextID, se.Owner = id, "management/session/"+id, contextID, a.Subject
		return s.insertSession(ctx, tx, a, se)
	})
	if errors.Is(err, ErrManagementConflict) {
		// 并发方先建成了同一会话：重读并照常校验归属；重读不到说明冲突另有原因。
		if again, e := read[Session](ctx, s.cfg.Store, "sessions", a.TenantID, id); e == nil {
			se, err = again, nil
		} else if !errors.Is(e, ErrManagementNotFound) {
			err = e
		}
	}
	if err != nil {
		return Session{}, err
	}
	if !ownsContext(a, agentID, se) {
		return Session{}, ErrManagementNotFound
	}
	return se, nil
}

// ContextTask returns a task of agentID together with its session, only when
// a submitted the task and created the session through ContextSession. Any other task is
// reported as ErrManagementNotFound, without revealing whether it exists.
func (s *Service) ContextTask(ctx context.Context, a Actor, agentID, taskID string) (Task, Session, error) {
	t, err := s.GetTask(ctx, a, taskID)
	if err != nil {
		return Task{}, Session{}, err
	}
	se, err := s.GetSession(ctx, a, t.SessionID)
	if err != nil {
		return Task{}, Session{}, err
	}
	if t.AgentID != agentID || t.Actor.Subject != a.Subject || !ownsContext(a, agentID, se) {
		return Task{}, Session{}, ErrManagementNotFound
	}
	return t, se, nil
}

func (s *Service) ForkSession(ctx context.Context, a Actor, r ForkSessionRequest) (Session, error) {
	if err := s.auth(ctx, a, "session.fork", "sessions", r.SessionID); err != nil {
		return Session{}, err
	}
	return mutate(s, ctx, a, r.IdempotencyKey, "session.fork/"+r.SessionID, r, func(tx Tx) (Session, error) {
		source, err := read[Session](ctx, tx, "sessions", a.TenantID, r.SessionID)
		if err != nil {
			return Session{}, err
		}
		if source.Revision != r.ExpectedRevision || source.Status != "ready" || source.ActiveTaskID != "" || r.UpTo < 0 {
			return Session{}, ErrManagementConflict
		}
		agent, err := read[Agent](ctx, tx, "agents", a.TenantID, source.AgentID)
		if err != nil {
			return Session{}, err
		}
		if !agent.Enabled {
			return Session{}, ErrManagementConflict
		}
		busy := false
		if err = each(ctx, tx, "tasks", a.TenantID, Query{SessionID: source.ID}, func(t Task) (bool, error) {
			busy = !t.State.Terminal()
			return busy, nil
		}); err != nil {
			return Session{}, err
		}
		if busy {
			return Session{}, ErrManagementConflict
		}
		v, err := read[Version](ctx, tx, "versions", a.TenantID, versionID(source.AgentID, source.Version))
		if err != nil {
			return Session{}, err
		}
		if !v.Capabilities.Fork {
			return Session{}, ErrManagementUnsupported
		}
		events, err := s.cfg.Sessions.Read(ctx, source.LogID, 0)
		if err != nil {
			return Session{}, err
		}
		seq := r.UpTo
		valid := false
		for _, ev := range events {
			if ev.Type == constants.SessionEventTurnEnd {
				var end session.TurnEnd
				if json.Unmarshal(ev.Data, &end) == nil && !end.Aborted && (r.UpTo == 0 || ev.Seq == r.UpTo) {
					seq = ev.Seq
					valid = true
				}
			}
		}
		if !valid {
			return Session{}, ErrManagementInvalid
		}
		prefix := prefixEvents(events, seq)
		if session.Validate(prefix) != nil {
			return Session{}, ErrManagementInvalid
		}
		raw, err := encode(prefix)
		if err != nil {
			return Session{}, err
		}
		if source.RevisionID != v.RevisionID {
			return Session{}, ErrManagementConflict
		}
		se := Session{Meta: s.meta(a), AgentID: source.AgentID, Version: source.Version, RevisionID: source.RevisionID, Status: "preparing", ParentID: source.ID, ForkSeq: seq, SourceHash: digest(raw), Owner: source.Owner}
		se.LogID = "management/session/" + se.ID
		if err = insert(ctx, tx, "sessions", se); err != nil {
			return se, err
		}
		if _, err = s.command(ctx, tx, a, "fork", "", se.ID); err != nil {
			return se, err
		}
		return se, s.audit(ctx, tx, a, "sessions", se.ID, "fork", source.ID)
	})
}

// DeleteSession removes a Session together with its session log and its
// session commands. It refuses with ErrManagementConflict while the Session
// still has a task record (Prune removes finished ones after TaskRetention), a
// pending command or a fork that is not ready yet, including one in
// "attention" (reset or delete that fork first), and with
// ErrManagementUnsupported when Config.Sessions is not a session.Deleter.
//
// The Session is first marked "deleting", which stops new tasks and forks;
// a call that fails after that point is completed by calling it again.
func (s *Service) DeleteSession(ctx context.Context, a Actor, id string) error {
	if err := s.auth(ctx, a, "session.delete", "sessions", id); err != nil {
		return err
	}
	logs, ok := s.cfg.Sessions.(session.Deleter)
	if !ok {
		return ErrManagementUnsupported
	}
	var se Session
	err := s.cfg.Store.WithinTx(ctx, func(tx Tx) (err error) {
		if se, err = read[Session](ctx, tx, "sessions", a.TenantID, id); err != nil || se.Status == "deleting" {
			return err
		}
		busy := se.ActiveTaskID != ""
		if err = each(ctx, tx, "tasks", a.TenantID, Query{SessionID: id}, func(Meta) (bool, error) {
			busy = true
			return true, nil
		}); err != nil {
			return err
		}
		// 未就绪的分叉还要读本会话的日志，停在 attention 的分叉重置后也会再读；这几类命令数量很小，逐条核对。
		if err = each(ctx, tx, "commands", a.TenantID, Query{Statuses: []string{"pending", "blocked", "attention"}}, func(c Command) (bool, error) {
			if c.SessionID == id {
				// 本会话停在 attention 的命令不再推进，随会话删除。
				busy = c.State != "attention"
			} else if c.Kind == "fork" {
				child, e := read[Session](ctx, tx, "sessions", a.TenantID, c.SessionID)
				if errors.Is(e, ErrManagementNotFound) {
					return false, nil
				}
				if e != nil {
					return false, e
				}
				busy = busy || child.ParentID == id
			}
			return busy, nil
		}); err != nil {
			return err
		}
		if busy {
			return ErrManagementConflict
		}
		old := se.Revision
		se.Status = "deleting"
		se.Revision++
		if err = update(ctx, tx, "sessions", se, old); err != nil {
			return err
		}
		return s.audit(ctx, tx, a, "sessions", id, "delete", "")
	})
	if err != nil {
		return err
	}
	if err = logs.Delete(ctx, se.LogID); err != nil {
		return err
	}
	return s.cfg.Store.WithinTx(ctx, func(tx Tx) error {
		if e := each(ctx, tx, "commands", a.TenantID, Query{SessionID: id}, func(m Meta) (bool, error) {
			return false, tx.Delete(ctx, "commands", a.TenantID, m.ID, m.Revision)
		}); e != nil {
			return e
		}
		cur, e := read[Session](ctx, tx, "sessions", a.TenantID, id)
		if e != nil {
			return e
		}
		return tx.Delete(ctx, "sessions", a.TenantID, id, cur.Revision)
	})
}

func prefixEvents(events []session.Event, seq int64) []session.Event {
	out := []session.Event{}
	for _, ev := range events {
		if ev.Seq <= seq {
			out = append(out, ev)
		}
	}
	return out
}

// errSessionDiverged 表示会话日志与管理记录不一致，重试不会改变结果。
var errSessionDiverged = fmt.Errorf("%w: 会话日志与管理记录不一致", ErrManagementConflict)

// sessionApplyFinal 列出由日志内容决定的失败：命令转入 attention 等人处理，其余失败按 BuildRetryDelay 重试。
var sessionApplyFinal = []error{errSessionDiverged, ErrManagementNotFound, session.ErrSessionNotFound, session.ErrSessionInvalidLog}

func sessionApplyFailed(err error) bool {
	for _, final := range sessionApplyFinal {
		if errors.Is(err, final) {
			return true
		}
	}
	return false
}

// ResetSession requeues the session commands of a Session in "attention",
// after the host has removed the cause, and returns the Session to
// "preparing". The authorization action is "session.reset". It returns
// ErrManagementConflict when the Session is not in "attention" or has no
// session command to requeue.
func (s *Service) ResetSession(ctx context.Context, a Actor, id string) error {
	if err := s.auth(ctx, a, "session.reset", "sessions", id); err != nil {
		return err
	}
	return s.cfg.Store.WithinTx(ctx, func(tx Tx) error {
		se, err := read[Session](ctx, tx, "sessions", a.TenantID, id)
		if err != nil {
			return err
		}
		if se.Status != "attention" {
			return ErrManagementConflict
		}
		cs, err := all[Command](ctx, tx, "commands", a.TenantID, Query{SessionID: id, Statuses: []string{"attention"}})
		if err != nil {
			return err
		}
		requeued := false
		for _, c := range cs {
			if c.Kind != "create_session" && c.Kind != "fork" {
				continue
			}
			old := c.Revision
			c.State, c.ErrorKind, c.AvailableAt = "pending", "", s.cfg.Now().UTC()
			c.Revision++
			if err = update(ctx, tx, "commands", c, old); err != nil {
				return err
			}
			requeued = true
		}
		if !requeued {
			return ErrManagementConflict
		}
		old := se.Revision
		se.Status = "preparing"
		se.Revision++
		if err = update(ctx, tx, "sessions", se, old); err != nil {
			return err
		}
		return s.audit(ctx, tx, a, "sessions", id, "reset", "")
	})
}

func (s *Service) applySession(ctx context.Context, c Command) (err error) {
	se, err := read[Session](ctx, s.cfg.Store, "sessions", c.TenantID, c.SessionID)
	if err != nil {
		return err
	}
	if se.Status == "ready" {
		return nil
	}
	if se.ParentID == "" {
		events, e := s.cfg.Sessions.Read(ctx, se.LogID, 0)
		if e == nil {
			if len(events) == 0 || events[0].Type != "management/session" || string(events[0].Data) != `"`+se.ID+`"` {
				return errSessionDiverged
			}
		} else {
			if !errors.Is(e, session.ErrSessionNotFound) {
				return e
			}
			ev, e := session.NewEvent("management/session", se.ID)
			if e != nil {
				return e
			}
			if _, e = s.cfg.Sessions.Append(ctx, se.LogID, 0, ev); e != nil {
				return e
			}
		}
	} else {
		source, e := read[Session](ctx, s.cfg.Store, "sessions", c.TenantID, se.ParentID)
		if e != nil {
			return e
		}
		// 命令由 worker 串行处理：源会话正在执行时直接退回重试，其余情形限时取锁（例如崩溃进程的租约未过期），
		// 否则取消送不到运行中的任务，其他命令也无法处理。
		if source.ActiveTaskID != "" {
			return ErrManagementBusy
		}
		acquireCtx, acquireCancel := context.WithCancel(ctx)
		defer acquireCancel()
		acquireTimer := time.AfterFunc(s.cfg.Limits.PersistTimeout, acquireCancel)
		lockCtx, unlock, e := s.cfg.Sessions.Lock(acquireCtx, source.LogID, "management/execution")
		if !acquireTimer.Stop() && ctx.Err() == nil {
			if e == nil {
				e = unlock()
			}
			return errors.Join(durable.ErrLockUnavailable, context.DeadlineExceeded, e)
		}
		if e != nil {
			return e
		}
		ctx = lockCtx
		defer func() { err = errors.Join(err, unlock()) }()
		source, e = read[Session](ctx, s.cfg.Store, "sessions", c.TenantID, se.ParentID)
		if e != nil {
			return e
		}
		if source.ActiveTaskID != "" {
			return ErrManagementBusy
		}
		events, e := s.cfg.Sessions.Read(ctx, source.LogID, 0)
		if e != nil {
			return e
		}
		raw, _ := encode(prefixEvents(events, se.ForkSeq))
		if digest(raw) != se.SourceHash {
			return errSessionDiverged
		}
		target, e := s.cfg.Sessions.Read(ctx, se.LogID, 0)
		switch {
		case errors.Is(e, session.ErrSessionNotFound):
			if e = s.cfg.Sessions.Fork(ctx, source.LogID, se.LogID, se.ForkSeq); e != nil {
				return e
			}
		case e != nil:
			return e
		default:
			raw, _ = encode(target)
			if digest(raw) != se.SourceHash {
				return errSessionDiverged
			}
		}
	}
	return s.cfg.Store.WithinTx(ctx, func(tx Tx) error {
		cur, e := read[Session](ctx, tx, "sessions", c.TenantID, se.ID)
		if e != nil {
			return e
		}
		old := cur.Revision
		cur.Status = "ready"
		cur.Revision++
		return update(ctx, tx, "sessions", cur, old)
	})
}
