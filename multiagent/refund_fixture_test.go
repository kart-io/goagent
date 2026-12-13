package multiagent

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/workflow"
)

// 本文件是 S5 的业务侧替身：内存退款账本模拟事务性登记、审批与回执，退款成员是自定义 Step.Run。
// 它们演示业务如何接入，不属于 multiagent 的 API；完整的事务退款服务位于 goagent-examples/workflow/refund。

type refundRequest struct {
	RequestID    string `json:"request_id"`
	OrderVersion int64  `json:"order_version"`
	ValidUntil   string `json:"valid_until"`
	OrderID      string `json:"order_id"`
	AmountCents  int64  `json:"amount_cents"`
	Currency     string `json:"currency"`
	PaidCents    int64  `json:"paid_cents"`
	DeliveryDays int    `json:"delivery_days"`
}

type refundOrder struct {
	PaidCents    int64
	Currency     string
	DeliveryDays int
	Version      int64
}

// verdict 是按业务规则计算并在登记时固定的争议判定。
type verdict struct {
	Disputed bool   `json:"disputed"`
	Reason   string `json:"reason"`
	Seq      int    `json:"seq"` // 登记序号，由 OnRegister 钩子在登记事务内分配
}

// proposal 是退款 Agent 给出的结构化提议；Agent 只能把无争议升级为有争议。
type proposal struct {
	OrderID     string `json:"order_id"`
	AmountCents int64  `json:"amount_cents"`
	Disputed    bool   `json:"disputed"`
	Reason      string `json:"reason,omitempty"`
}

type registration struct {
	Request refundRequest `json:"request"`
	Verdict verdict       `json:"verdict"`
}

type execution struct {
	Receipt      string `json:"receipt,omitempty"`
	OrderChanged bool   `json:"order_changed,omitzero"`
}

// reviewInput 是审核回应；approver 由宿主认证后填入，reason 为 timeout 表示等待超时按拒绝处理。
type reviewInput struct {
	Approved bool   `json:"approved"`
	Note     string `json:"note"`
	Approver string `json:"approver"`
	Reason   string `json:"reason,omitempty"`
}

// validateReview 是纯函数：格式错误或批准却没有审核人时保持等待。
func validateReview(raw json.RawMessage) error {
	var in reviewInput
	if err := json.Unmarshal(raw, &in, json.Strict); err != nil {
		return errors.New("审核输入格式应为 {approved, note, approver}")
	}
	if in.Approved && in.Approver == "" {
		return errors.New("批准时必须提供审核人")
	}
	return nil
}

type ledgerState struct {
	order    refundOrder
	requests map[string]refundRequest
	actors   map[string]string
	receipts map[string]string
	verdicts map[string]verdict
	seq      int
	total    int64
	refunds  int
}

func (s ledgerState) clone() ledgerState {
	s.requests, s.actors, s.receipts, s.verdicts = maps.Clone(s.requests), maps.Clone(s.actors), maps.Clone(s.receipts), maps.Clone(s.verdicts)
	return s
}

// errRefundAckLost 模拟退款事务已提交、调用方却收到错误（如提交确认在网络上丢失）。
var errRefundAckLost = errors.New("退款事务已提交但确认丢失")

// ledger 是内存退款账本：事务复制状态、成功才提交，回调出错整体回滚。
type ledger struct {
	mu        sync.Mutex
	state     ledgerState
	threshold int64 // 金额超过它即有争议（分）
	ackLost   bool  // 为真时下一笔退款事务提交后返回 errRefundAckLost
}

func newLedger(paidCents, threshold int64) *ledger {
	return &ledger{threshold: threshold, state: ledgerState{
		order:    refundOrder{PaidCents: paidCents, Currency: "CNY", DeliveryDays: 2, Version: 1},
		requests: map[string]refundRequest{}, actors: map[string]string{}, receipts: map[string]string{}, verdicts: map[string]verdict{},
	}}
}

func (l *ledger) transact(f func(*ledgerState) error) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	next := l.state.clone()
	if err := f(&next); err != nil {
		return err
	}
	committedRefund := next.refunds > l.state.refunds
	l.state = next
	if committedRefund && l.ackLost {
		l.ackLost = false
		return errRefundAckLost
	}
	return nil
}

func (l *ledger) read(fn func(*ledgerState)) { l.mu.Lock(); defer l.mu.Unlock(); fn(&l.state) }

// changeOrder 模拟审核等待期间订单事实变化。
func (l *ledger) changeOrder() {
	l.read(func(s *ledgerState) { s.order.Version++; s.order.DeliveryDays++ })
}

// loseNextRefundAck 让下一笔退款事务提交后向调用方返回错误。
func (l *ledger) loseNextRefundAck() { l.read(func(*ledgerState) { l.ackLost = true }) }

func (l *ledger) refunds() (n int) { l.read(func(s *ledgerState) { n = s.refunds }); return }

// refundDesk 组合内存账本与计数，供退款成员使用。
type refundDesk struct {
	ledger                *ledger
	registers, executions atomic.Int32
	nodeKey               atomic.Value // 退款节点的执行键，供测试读取操作记录
}

func newRefundDesk(paidCents, threshold int64) *refundDesk {
	return &refundDesk{ledger: newLedger(paidCents, threshold)}
}

// register 登记申请，并在同一事务内写入争议判定；判定规则优先，Agent 只能升级为有争议。
func (d *refundDesk) register(_ context.Context, id string, p proposal) (json.RawMessage, error) {
	d.registers.Add(1)
	var order refundOrder
	var threshold int64
	d.ledger.read(func(s *ledgerState) { order, threshold = s.order, d.ledger.threshold })
	v := verdict{}
	switch {
	case p.AmountCents > threshold:
		v = verdict{Disputed: true, Reason: fmt.Sprintf("金额超过 %d 分", threshold)}
	case p.Disputed:
		v = verdict{Disputed: true, Reason: "Agent 标记：" + p.Reason}
	}
	req := refundRequest{
		RequestID: id, OrderID: p.OrderID, AmountCents: p.AmountCents, Currency: order.Currency, PaidCents: order.PaidCents,
		DeliveryDays: order.DeliveryDays, OrderVersion: order.Version, ValidUntil: time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339Nano),
	}
	var registered refundRequest
	err := d.ledger.transact(func(s *ledgerState) error {
		if existing, ok := s.requests[req.RequestID]; ok {
			if existing.OrderID != req.OrderID || existing.AmountCents != req.AmountCents {
				return errors.New("申请 ID 已绑定其他退款")
			}
			registered = existing
			return nil
		}
		if req.AmountCents <= 0 || req.AmountCents > s.order.PaidCents {
			return errors.New("退款金额非法")
		}
		s.requests[req.RequestID] = req
		s.seq++
		v.Seq = s.seq
		s.verdicts[req.RequestID] = v
		registered = req
		return nil
	})
	if err != nil {
		return nil, err
	}
	// 重跑时返回已有申请，判定只能从账本读取；缺失时报错，不以零值“无争议”放行。
	var found bool
	d.ledger.read(func(s *ledgerState) { v, found = s.verdicts[id] })
	if !found {
		return nil, fmt.Errorf("申请 %s 已登记但缺少争议判定", id)
	}
	return json.Marshal(registration{Request: registered, Verdict: v})
}

// reconcileRegister 只有申请与判定都已存在时才补记完成，避免以零值判定绕过审核。
func (d *refundDesk) reconcileRegister(id string) func(context.Context) (json.RawMessage, bool, error) {
	return func(context.Context) (json.RawMessage, bool, error) {
		var r registration
		var ok bool
		d.ledger.read(func(s *ledgerState) {
			var hasRequest, hasVerdict bool
			r.Request, hasRequest = s.requests[id]
			r.Verdict, hasVerdict = s.verdicts[id]
			ok = hasRequest && hasVerdict
		})
		if !ok {
			return nil, false, nil
		}
		data, err := json.Marshal(r)
		return data, err == nil, err
	}
}

// execute 先按申请 ID 查回执；订单事实已变化时把“需重新申请”作为业务结果返回；否则批准并退款。
func (d *refundDesk) execute(_ context.Context, req refundRequest, approver string) (json.RawMessage, error) {
	d.executions.Add(1)
	if receipt, ok := d.receipt(req.RequestID); ok {
		return json.Marshal(execution{Receipt: receipt})
	}
	changed := false
	d.ledger.read(func(s *ledgerState) {
		changed = s.order.Version != req.OrderVersion || s.order.PaidCents != req.PaidCents || s.order.DeliveryDays != req.DeliveryDays
	})
	if changed {
		return json.Marshal(execution{OrderChanged: true})
	}
	if approver == "" {
		return nil, errors.New("审核人未认证")
	}
	var receipt string
	err := d.ledger.transact(func(s *ledgerState) error {
		stored, ok := s.requests[req.RequestID]
		if !ok || stored != req {
			return errors.New("申请不存在或与登记快照不一致")
		}
		if existing, ok := s.receipts[req.RequestID]; ok {
			receipt = existing
			return nil
		}
		if s.total+req.AmountCents > req.PaidCents {
			return errors.New("累计退款超额")
		}
		s.actors[req.RequestID] = approver
		receipt = "receipt-" + req.RequestID
		s.receipts[req.RequestID] = receipt
		s.total += req.AmountCents
		s.refunds++
		return nil
	})
	if err != nil {
		return nil, err
	}
	return json.Marshal(execution{Receipt: receipt})
}

func (d *refundDesk) receipt(id string) (receipt string, ok bool) {
	d.ledger.read(func(s *ledgerState) { receipt, ok = s.receipts[id] })
	return
}

func (d *refundDesk) reconcileExecute(id string) func(context.Context) (json.RawMessage, bool, error) {
	return func(context.Context) (json.RawMessage, bool, error) {
		receipt, ok := d.receipt(id)
		if !ok {
			return nil, false, nil
		}
		data, err := json.Marshal(execution{Receipt: receipt})
		return data, err == nil, err
	}
}

// refundMember 是 S5 的退款成员：提议 → 登记（固定判定）→ 有争议时等待审核 → 执行（先查回执）。
func refundMember(desk *refundDesk, agent AgentFactory) Step[testConversation] {
	return Step[testConversation]{Name: "refund", Run: core.NewRunnableFunc(func(ctx context.Context, c testConversation) (testConversation, error) {
		reply := func(text string) (testConversation, error) {
			c.Turns = append(c.Turns, testTurn{Agent: "refund", Output: text})
			return c, nil
		}
		desk.nodeKey.Store(workflow.DurableKey(ctx))
		owned, err := agent(ctx)
		if owned.Close != nil {
			defer func() { _ = owned.Close(context.WithoutCancel(ctx)) }()
		}
		if err != nil {
			return c, err
		}
		out, err := owned.Runnable.Invoke(ctx, renderTurns(c, 0))
		if err != nil {
			return c, err
		}
		text, ok := out.Result.(string)
		if !ok {
			return c, fmt.Errorf("退款提议应为文本，实际为 %T", out.Result)
		}
		var p proposal
		if err := json.Unmarshal([]byte(text), &p); err != nil {
			return c, fmt.Errorf("退款提议无法解析: %w", err)
		}
		id := "refund-" + p.OrderID
		intent, err := json.Marshal(struct {
			RequestID string   `json:"request_id"`
			Proposal  proposal `json:"proposal"`
		}{id, p})
		if err != nil {
			return c, err
		}
		// 登记按申请 ID 幂等，中断（pending 未核对到、或被取消）后可安全重跑。
		record, err := durable.Do(ctx, "refund/register", intent, durable.OperationPolicy{MaxAttempts: 3, RetryInterrupted: true, Reconcile: desk.reconcileRegister(id)},
			func(ctx context.Context) (json.RawMessage, error) { return desk.register(ctx, id, p) })
		if err != nil {
			return c, err
		}
		var reg registration
		if err := json.Unmarshal(record.Value, &reg); err != nil {
			return c, err
		}
		approver := "rule:auto"
		if reg.Verdict.Disputed {
			info := map[string]any{"order_id": p.OrderID, "amount_cents": p.AmountCents, "reason": reg.Verdict.Reason, "submitter": "agent:refund"}
			raw, err := durable.Await(ctx, durable.WaitToken[json.RawMessage]("refund-review"), info, validateReview)
			if err != nil {
				return c, err
			}
			var in reviewInput
			if err := json.Unmarshal(raw, &in); err != nil {
				return c, err
			}
			switch {
			case !in.Approved && in.Reason == "timeout":
				return reply("审核超时，按拒绝处理")
			case !in.Approved:
				return reply("人工拒绝：" + in.Note)
			}
			approver = in.Approver
		}
		intent, err = json.Marshal(struct {
			RequestID string `json:"request_id"`
			Approver  string `json:"approver"`
		}{id, approver})
		if err != nil {
			return c, err
		}
		// 退款可能已提交而调用返回错误（记录为 failed），RetryFailed 让续跑重跑 run，由 run 先查回执确认。
		record, err = durable.Do(ctx, "refund/execute", intent, durable.OperationPolicy{MaxAttempts: 3, RetryFailed: true, Reconcile: desk.reconcileExecute(id)},
			func(ctx context.Context) (json.RawMessage, error) { return desk.execute(ctx, reg.Request, approver) })
		if err != nil {
			return c, err
		}
		var result execution
		if err := json.Unmarshal(record.Value, &result); err != nil {
			return c, err
		}
		if result.OrderChanged {
			return reply("订单已变化，需重新申请")
		}
		return reply("已退款：" + result.Receipt)
	})}
}
