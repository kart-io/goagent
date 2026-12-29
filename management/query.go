package management

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/core/session"
)

func getAuthorized[T any](s *Service, ctx context.Context, a Actor, kind, action, id string) (v T, err error) {
	if err = ValidateActor(a); err != nil {
		return
	}
	d, err := s.cfg.Store.Get(ctx, kind, a.TenantID, id)
	if err != nil {
		return v, err
	}
	ref, err := resourceRef(ctx, s.cfg.Store, kind, a.TenantID, id, d.Data, nil)
	if err != nil {
		return v, err
	}
	if err = s.cfg.Authorizer.Authorize(ctx, a, action, ref); err != nil {
		if errors.Is(err, ErrManagementForbidden) {
			return v, ErrManagementNotFound
		}
		return v, err
	}
	err = json.Unmarshal(d.Data, &v)
	return
}

func (s *Service) GetAgent(c context.Context, a Actor, id string) (Agent, error) {
	return getAuthorized[Agent](s, c, a, "agents", "agent.read", id)
}

func (s *Service) GetSession(c context.Context, a Actor, id string) (Session, error) {
	return getAuthorized[Session](s, c, a, "sessions", "session.read", id)
}

func (s *Service) GetTask(c context.Context, a Actor, id string) (Task, error) {
	return getAuthorized[Task](s, c, a, "tasks", "task.read", id)
}

func (s *Service) GetApproval(c context.Context, a Actor, id string) (Approval, error) {
	ap, err := getAuthorized[Approval](s, c, a, "approvals", "approval.read", id)
	if err != nil {
		return ap, err
	}
	if ap.CommandID != "" {
		command, e := read[Command](c, s.cfg.Store, "commands", a.TenantID, ap.CommandID)
		if e != nil {
			return ap, e
		}
		ap.CommandState = command.State
	}
	return ap, nil
}

func (s *Service) GetCommand(ctx context.Context, a Actor, id string) (Command, error) {
	if err := ValidateActor(a); err != nil {
		return Command{}, err
	}
	c, err := read[Command](ctx, s.cfg.Store, "commands", a.TenantID, id)
	if err != nil {
		return c, err
	}
	if c.TaskID != "" {
		_, err = s.GetTask(ctx, a, c.TaskID)
	} else {
		_, err = s.GetSession(ctx, a, c.SessionID)
	}
	if err != nil {
		return Command{}, err
	}
	return c, nil
}

// AcceptedResume reports whether the task has an accepted resume command that
// has not settled yet. The task keeps showing its old waits until then, so
// callers must not ask for the same answer again. held is true when every such
// command is blocked until the host changes the permission, agent state or
// implementation; otherwise the Worker continues on its own.
func (s *Service) AcceptedResume(ctx context.Context, a Actor, taskID string) (accepted, held bool, err error) {
	t, err := s.GetTask(ctx, a, taskID)
	if err != nil {
		return false, false, err
	}
	held = true
	err = each(ctx, s.cfg.Store, "commands", a.TenantID, Query{TaskID: t.ID, Statuses: []string{"pending", "applying", "blocked"}}, func(c Command) (bool, error) {
		if c.Kind != "resume" {
			return false, nil
		}
		accepted = true
		held = c.State == "blocked" && awaitsHost(c.ErrorKind)
		return !held, nil
	})
	return accepted, accepted && held, err
}

func listAuthorized[T any](s *Service, ctx context.Context, a Actor, kind, action string, q Query) (out Page[T], err error) {
	out.Items = []T{}
	if err = ValidateActor(a); err != nil {
		return
	}
	v, err := s.cfg.Authorizer.Scope(ctx, a, action, kind)
	if err != nil {
		return out, err
	}
	if q.Limit == 0 {
		q.Limit = s.cfg.Limits.PageSize
	}
	if q.Limit < 1 || over(q.Limit, s.cfg.Limits.MaxPageSize) {
		return out, ErrManagementInvalid
	}
	cursor := q.Cursor
	q.Cursor = ""
	raw, _ := encode(struct {
		Actor  Actor
		Kind   string
		Query  Query
		Policy string
	}{a, kind, q, v.PolicyVersion})
	hash := digest(raw)
	if cursor != "" {
		decoded, e := base64.RawURLEncoding.DecodeString(cursor)
		if e != nil {
			return out, ErrManagementInvalid
		}
		parts := strings.SplitN(string(decoded), "#", 2)
		if len(parts) != 2 || parts[0] != hash {
			return out, ErrManagementInvalid
		}
		q.Cursor = parts[1]
	}
	limit := q.Limit
	q.Limit++
	ds, err := s.cfg.Store.List(ctx, kind, Selection{TenantID: a.TenantID, Query: q, Visibility: v})
	if err != nil {
		return out, err
	}
	if len(ds) > limit {
		last := ds[limit-1]
		out.NextCursor = base64.RawURLEncoding.EncodeToString([]byte(hash + "#" + FormatCursor(last.CreatedAt, last.ID)))
		ds = ds[:limit]
	}
	owners := map[string]string{}
	for _, d := range ds {
		var value T
		if err = json.Unmarshal(d.Data, &value); err != nil {
			return out, err
		}
		ref, e := resourceRef(ctx, s.cfg.Store, kind, a.TenantID, d.ID, d.Data, owners)
		if errors.Is(e, ErrManagementNotFound) {
			// 所属会话已不存在时无从判断 owner，按不可见跳过，不让一条孤儿记录拖垮整页。
			continue
		}
		if e != nil {
			return out, e
		}
		if err = s.cfg.Authorizer.Authorize(ctx, a, action, ref); err != nil {
			// NotFound 表示该项对调用方不存在（如他人的会话），只隐藏这一项。
			if errors.Is(err, ErrManagementNotFound) {
				continue
			}
			// 原样返回，授权服务故障才不会被当成无权访问；与单项读取一致。
			return out, err
		}
		out.Items = append(out.Items, value)
	}
	return out, nil
}

func (s *Service) ListAgents(c context.Context, a Actor, q Query) (Page[Agent], error) {
	return listAuthorized[Agent](s, c, a, "agents", "agent.read", q)
}

func (s *Service) ListVersions(c context.Context, a Actor, q Query) (Page[Version], error) {
	return listAuthorized[Version](s, c, a, "versions", "agent.read", q)
}

func (s *Service) ListSessions(c context.Context, a Actor, q Query) (Page[Session], error) {
	return listAuthorized[Session](s, c, a, "sessions", "session.read", q)
}

func (s *Service) ListTasks(c context.Context, a Actor, q Query) (Page[Task], error) {
	return listAuthorized[Task](s, c, a, "tasks", "task.read", q)
}

func (s *Service) ListApprovals(c context.Context, a Actor, q Query) (Page[Approval], error) {
	page, err := listAuthorized[Approval](s, c, a, "approvals", "approval.read", q)
	if err != nil {
		return page, err
	}
	for i := range page.Items {
		ap := &page.Items[i]
		if ap.CommandID != "" {
			command, e := read[Command](c, s.cfg.Store, "commands", a.TenantID, ap.CommandID)
			if e != nil {
				return page, e
			}
			ap.CommandState = command.State
		}
	}
	return page, nil
}

func (s *Service) History(ctx context.Context, a Actor, r HistoryRequest) (HistoryPage, error) {
	v, err := s.GetSession(ctx, a, r.SessionID)
	if err != nil {
		return HistoryPage{}, err
	}
	if r.Limit == 0 {
		r.Limit = s.cfg.Limits.PageSize
	}
	if r.AfterSeq < 0 || r.Limit < 1 || over(r.Limit, s.cfg.Limits.MaxPageSize) {
		return HistoryPage{}, ErrManagementInvalid
	}
	for _, typ := range r.Types {
		if !HistoryVisible(typ) {
			return HistoryPage{}, ErrManagementForbidden
		}
	}
	return s.cfg.HistoryReader.History(ctx, v.LogID, r.AfterSeq, r.Limit, r.Types)
}

type Run struct {
	DurationComplete   bool                      `json:"duration_complete"`
	UnfinishedAttempts int                       `json:"unfinished_attempts"`
	QueuedMillis       int64                     `json:"queued_millis"`
	ExecutionMillis    int64                     `json:"execution_millis"`
	WaitingMillis      int64                     `json:"waiting_millis"`
	ElapsedMillis      int64                     `json:"elapsed_millis"`
	TraceID            string                    `json:"trace_id,omitempty"`
	Task               Task                      `json:"task"`
	Attempts           []Attempt                 `json:"attempts"`
	Usage              *budget.AttributionReport `json:"usage"`
	Complete           bool                      `json:"complete"`
	UsageStatus        string                    `json:"usage_status"`
}

func (s *Service) GetRun(ctx context.Context, a Actor, id string) (Run, error) {
	t, err := getAuthorized[Task](s, ctx, a, "tasks", "run.read", id)
	if err != nil {
		return Run{}, err
	}
	se, err := read[Session](ctx, s.cfg.Store, "sessions", a.TenantID, t.SessionID)
	if err != nil {
		return Run{}, err
	}
	attempts, err := all[Attempt](ctx, s.cfg.Store, "attempts", a.TenantID, Query{TaskID: t.ID})
	if err != nil {
		return Run{}, err
	}
	out := Run{Task: t, Attempts: attempts}
	projectDurations(&out, s.cfg.Now())
	out.Usage, out.UsageStatus, err = readUsage(ctx, t.Budget, session.DurableStore(s.cfg.Sessions, se.LogID))
	if err != nil {
		return out, err
	}
	out.Complete = out.Usage != nil && out.Usage.Complete
	return out, nil
}

func (s *Service) ListRuns(ctx context.Context, a Actor, q Query) (Page[Run], error) {
	ts, err := listAuthorized[Task](s, ctx, a, "tasks", "run.read", q)
	out := Page[Run]{Items: []Run{}, NextCursor: ts.NextCursor}
	if err != nil {
		return out, err
	}
	for _, t := range ts.Items {
		r, e := s.GetRun(ctx, a, t.ID)
		if errors.Is(e, ErrManagementNotFound) {
			// 列出之后被 Prune 回收的任务已不存在，跳过它，不让整页失败。
			continue
		}
		if e != nil {
			return out, e
		}
		out.Items = append(out.Items, r)
	}
	return out, nil
}
