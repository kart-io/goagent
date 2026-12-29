package management

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	agentErrors "github.com/kart-io/goagent/errors"
)

// OutboxDispatcher 至少一次投递稳定 Delivery.ID；接收端必须据此去重。
type OutboxDispatcher struct {
	s       *Service
	owner   *Worker
	running atomic.Bool
}

func NewOutboxDispatcher(s *Service) *OutboxDispatcher {
	w := NewWorker(s)
	w.slot = "outbox"
	return &OutboxDispatcher{s: s, owner: w}
}

// Run delivers until ctx ends. An instance runs once at a time: a concurrent
// second call returns ErrManagementConflict; running again after Run returns is
// allowed.
func (d *OutboxDispatcher) Run(ctx context.Context) (err error) {
	if d.s.cfg.Delivery == nil {
		return ErrManagementUnsupported
	}
	// 属主按实例区分，同一实例并发运行时槽位检查拦不住，会并行投递。
	if !d.running.CompareAndSwap(false, true) {
		return ErrManagementConflict
	}
	defer d.running.Store(false)
	if err = d.owner.claim(ctx); err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := d.owner.persistCtx(ctx)
		defer cancel()
		if e := d.owner.owner(cleanup, true); err == nil {
			err = e
		}
	}()
	tick := time.NewTicker(d.s.cfg.Limits.OutboxPollInterval)
	defer tick.Stop()
	// 分别统计连续的读取失败与结果保存失败：单次失败不让投递器退出，按退避等待后整轮重试。
	pollFailures, saveFailures := 0, 0
	for {
		var items []Delivery
		e := d.owns(ctx, d.s.cfg.Store)
		if e == nil {
			items, e = all[Delivery](ctx, d.s.cfg.Store, "outbox", "", Query{Statuses: []string{"pending", "applying"}})
		}
		switch {
		case ctx.Err() != nil:
			return nil
		case errors.Is(e, ErrManagementOwner):
			return e
		case e != nil:
			d.owner.report("outbox_poll", e)
			pollFailures++
			items = nil
		default:
			pollFailures = 0
		}
		for _, item := range items {
			if ctx.Err() != nil {
				return nil
			}
			if item.AvailableAt.After(d.s.cfg.Now()) {
				continue
			}
			err = d.s.cfg.Store.WithinTx(ctx, func(tx Tx) error {
				if e := d.owns(ctx, tx); e != nil {
					return e
				}
				cur, e := read[Delivery](ctx, tx, "outbox", item.TenantID, item.ID)
				if e != nil {
					return e
				}
				if cur.State == "done" || cur.State == "dead" {
					return ErrManagementConflict
				}
				old := cur.Revision
				cur.Revision++
				cur.State = "applying"
				cur.Attempts++
				item = cur
				return update(ctx, tx, "outbox", cur, old)
			})
			if errors.Is(err, ErrManagementOwner) {
				return err
			}
			if err != nil {
				continue
			}
			call, cancel := ctx, context.CancelFunc(func() {})
			if d.s.cfg.Limits.DeliveryTimeout > 0 {
				call, cancel = context.WithTimeout(ctx, d.s.cfg.Limits.DeliveryTimeout)
			}
			deliveryErr := d.accept(call, item)
			cancel()
			save, cancel := d.owner.persistCtx(ctx)
			err = d.s.cfg.Store.WithinTx(save, func(tx Tx) error {
				cur, e := read[Delivery](save, tx, "outbox", item.TenantID, item.ID)
				if e != nil {
					return e
				}
				// 校验修订号与状态，避免失去槽位后的旧投递器覆盖新属主已推进或完成的投递。
				if cur.Revision != item.Revision || cur.State != "applying" {
					return ErrManagementConflict
				}
				old := cur.Revision
				cur.Revision++
				switch limit := d.s.cfg.Limits.DeliveryMaxAttempts; {
				case deliveryErr == nil:
					cur.State = "done"
				case ctx.Err() != nil:
					// 被本投递器关闭打断，不是接收方的失败；不计次数，下次运行照常投递。
					cur.State = "pending"
					cur.Attempts--
				case limit > 0 && cur.Attempts >= limit:
					cur.State = "dead"
				default:
					cur.State = "pending"
					cur.AvailableAt = d.s.cfg.Now().Add(redeliveryDelay(cur.Attempts, d.s.cfg.Limits.DeliveryBackoffMax))
				}
				item = cur
				return update(save, tx, "outbox", cur, old)
			})
			cancel()
			if err != nil {
				if ctx.Err() != nil {
					return nil
				}
				d.owner.report("outbox_save", err)
				saveFailures++
				break
			}
			saveFailures = 0
			if item.State == "dead" {
				d.owner.report("outbox_dead", deliveryErr)
			}
		}
		wait, stop := tick.C, func() bool { return false }
		if failures := max(pollFailures, saveFailures); failures > 0 {
			timer := time.NewTimer(redeliveryDelay(failures-1, d.s.cfg.Limits.DeliveryBackoffMax))
			wait, stop = timer.C, timer.Stop
		}
		select {
		case <-ctx.Done():
			stop()
			return nil
		case <-wait:
		}
	}
}

// owns 在槽位被恢复并交给其他投递器后返回 ErrManagementOwner。认领与属主检查在同一事务内，
// 失去槽位后不会再开始新的投递；已开始的投递照常保存结果，由修订号避免覆盖新属主的进度。
func (d *OutboxDispatcher) owns(ctx context.Context, r Reader) error {
	o, err := read[WorkerOwner](ctx, r, "workers", "__system", d.owner.slot)
	if err != nil {
		return err
	}
	if o.OwnerID != d.owner.id {
		return ErrManagementOwner
	}
	return nil
}

// accept 把接收端的 panic 计为一次投递失败，投递器继续运行。
func (d *OutboxDispatcher) accept(ctx context.Context, item Delivery) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = agentErrors.NewPanicError("delivery sink", r)
		}
	}()
	return d.s.cfg.Delivery.Accept(ctx, item)
}

// redeliveryDelay doubles from one second per attempt and stops at ceiling.
func redeliveryDelay(attempts int, ceiling time.Duration) time.Duration {
	delay := time.Second
	for i := 0; i < attempts && delay < ceiling; i++ {
		delay *= 2
	}
	return min(delay, ceiling)
}
