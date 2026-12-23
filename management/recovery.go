package management

import (
	"context"
	"errors"
)

// retryUnconfirmed 处理生产者已退出但管理确认失败的记录；已落盘的完成信封先于业务重入核对。
func (w *Worker) retryUnconfirmed(ctx context.Context) error {
	commands, e := all[Command](ctx, w.s.cfg.Store, "commands", "", Query{Statuses: []string{"applying"}})
	if e != nil {
		return e
	}
	for _, c := range commands {
		w.mu.Lock()
		live := w.live[c.TaskID] != nil
		w.mu.Unlock()
		if live {
			continue
		}
		var orphan error
		if e = w.s.cfg.Store.WithinTx(ctx, func(tx Tx) error {
			if e := w.requireOwnerTx(ctx, tx); e != nil {
				return e
			}
			cur, e := read[Command](ctx, tx, "commands", c.TenantID, c.ID)
			if e != nil {
				return e
			}
			if cur.State != "applying" {
				return nil
			}
			t, e := read[Task](ctx, tx, "tasks", c.TenantID, c.TaskID)
			// 任务记录已不存在时结掉命令；返回错误会让每轮 poll 停在这里。
			if errors.Is(e, ErrManagementNotFound) {
				orphan = e
				rev := cur.Revision
				cur.Revision++
				cur.State = "conflict"
				cur.ErrorKind = "application_failed"
				return update(ctx, tx, "commands", cur, rev)
			}
			if e != nil {
				return e
			}
			rev := cur.Revision
			cur.Revision++
			cur.State = "pending"
			if t.State.Terminal() {
				cur.State = "applied"
			} else {
				old := t.Revision
				t.Revision++
				t.State = Queued
				t.RecoveryNeeded = true
				if e = update(ctx, tx, "tasks", t, old); e != nil {
					return e
				}
			}
			return update(ctx, tx, "commands", cur, rev)
		}); e != nil {
			return e
		}
		w.report("recover", orphan)
	}
	return nil
}
