package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
)

type pendingApproval struct {
	done   chan struct{}
	result ApprovalResult
	err    error
}

// approve 向审批人请求确认。同一会话、同一主体（租户与 Subject）中工具、参数与提出 Ask 的钩子（hooks）
// 都相同的并发请求只询问一次；没有会话 ID 时无法区分运行，不合并。
// 非只读调用按 CallID 区分调用身份：无 CallID 时不合并，有 CallID 时纳入合并键，防止一次 AllowedOnce 放行多个并发写调用（G-05）。
func (p *Pipeline) approve(ctx context.Context, req ApprovalRequest, hooks string, readOnly bool) (ApprovalResult, error) {
	if p.Approver == nil {
		return ApprovalResult{Outcome: ApprovalUnavailable}, nil
	}
	if req.Call.SessionID == "" {
		return p.askApprover(ctx, req)
	}
	if !readOnly && req.Call.CallID == "" {
		return p.askApprover(ctx, req)
	}
	// encoding/json 按键排序，相同参数得到相同的合并键；整体编码为数组，各字段之间不会拼接碰撞。
	args, err := json.Marshal(req.Call.Args)
	if err != nil {
		return ApprovalResult{}, err
	}
	principal, _ := interfaces.PrincipalFrom(ctx)
	keyParts := []any{principal.TenantID, principal.Subject, principal.DelegationChain, req.Call.SessionID, req.Call.Tool, hooks, json.RawMessage(args)}
	if !readOnly {
		keyParts = append(keyParts, req.Call.CallID)
	}
	data, err := json.Marshal(keyParts)
	if err != nil {
		return ApprovalResult{}, err
	}
	key := string(data)
	for {
		pending := &pendingApproval{done: make(chan struct{})}
		v, loaded := p.inflight.LoadOrStore(key, pending)
		if !loaded {
			return p.leadApproval(ctx, key, pending, req)
		}
		other := v.(*pendingApproval)
		select {
		case <-other.done:
			// 发起询问的调用自身 ctx 结束时，结果不是审批人的答复，仍在等待的调用重新发起询问；
			// 异步等待的续跑路径属于发起者的审批操作，跟随者也要自己发起等待。
			if (isContextError(other.err) || durable.Waits(other.err) != nil) && ctx.Err() == nil {
				continue
			}
			return other.result, other.err
		case <-ctx.Done():
			return ApprovalResult{}, ctx.Err()
		}
	}
}

func (p *Pipeline) leadApproval(ctx context.Context, key string, pending *pendingApproval, req ApprovalRequest) (ApprovalResult, error) {
	defer func() {
		p.inflight.Delete(key)
		close(pending.done)
	}()
	pending.result, pending.err = p.askApprover(ctx, req)
	return pending.result, pending.err
}

// askApprover 在 ApprovalTimeout 内等待答复（0 = 只受 ctx 约束）。审批人不响应 ctx 时也按时返回，迟到的答复被丢弃。
func (p *Pipeline) askApprover(ctx context.Context, req ApprovalRequest) (ApprovalResult, error) {
	var actx context.Context
	var cancel context.CancelFunc
	if p.ApprovalTimeout > 0 {
		actx, cancel = context.WithTimeout(ctx, p.ApprovalTimeout)
	} else {
		actx, cancel = context.WithCancel(ctx)
	}
	defer cancel()
	type answer struct {
		result ApprovalResult
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		res, err := callApprover(actx, p.Approver, req)
		answered <- answer{res, err}
	}()
	select {
	case a := <-answered:
		if actx.Err() == nil {
			return a.result, a.err
		}
	case <-actx.Done():
	}
	if err := ctx.Err(); err != nil {
		return ApprovalResult{}, err
	}
	return ApprovalResult{}, errApprovalTimeout
}

func isContextError(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func callApprover(ctx context.Context, a Approver, req ApprovalRequest) (res ApprovalResult, err error) {
	defer func() {
		if v := recover(); v != nil {
			err = execscope.RecoverPanicError(ctx, "tools.Pipeline", fmt.Sprintf("工具 %q 的审批回调", req.Call.Tool), v)
		}
	}()
	return a.Approve(ctx, req)
}

// ask 把全部 Ask 合并为一次审批：每个钩子都已有匹配的会话授权时直接放行，否则询问审批人。
// 只有每个钩子都给出 Grant 时才提供"本会话允许"。返回 nil, nil 表示放行。
func (p *Pipeline) ask(ctx context.Context, call *Call, readOnly bool, asks []hookAsk, approval json.RawMessage) (*interfaces.ToolOutput, error) {
	localGen := p.revokeGeneration()
	ok, storeGen, err := p.granted(ctx, call, asks)
	if ok || err != nil {
		return nil, err
	}
	var reasons []string
	var policyID, policyVersion string
	grants := make(combinedGrant, 0, len(asks))
	for _, a := range asks {
		if a.decision.Feedback != "" {
			reasons = append(reasons, a.decision.Feedback)
		}
		if a.decision.Grant != nil {
			grants = append(grants, a.decision.Grant)
		}
		if a.policyID != "" && (policyID == "" || a.hook == authorizationAsk) {
			policyID = a.policyID
			policyVersion = a.policyVersion
		}
	}
	var grant SessionGrant
	switch {
	case len(grants) < len(asks):
	case len(grants) == 1:
		grant = grants[0]
	default:
		grant = grants
	}
	req := ApprovalRequest{
		Call:          call,
		Reason:        strings.Join(reasons, "; "),
		PolicyID:      policyID,
		PolicyVersion: policyVersion,
		Grant:         grant,
	}
	res, replayed, err := p.journaledApprove(ctx, call, readOnly, asks, approval, req)
	if err != nil {
		return nil, err
	}
	switch res.Outcome {
	case ApprovalAllowedSession:
		// 回放的答复不再登记，否则吊销后的恢复会复活授权并重置有效期；登记前崩溃只会让下次调用重新询问。
		if grant != nil && call.SessionID != "" && !replayed {
			return nil, p.addGrantsAt(ctx, call.SessionID, asks, localGen, storeGen)
		}
		return nil, nil
	case ApprovalAllowedOnce:
		return nil, nil
	case ApprovalUnavailable:
		return Rejected(call.Tool+" requires approval but no approver is available", nil), nil
	}
	msg := "the user denied " + call.Tool
	if res.Feedback != "" {
		msg += ": " + res.Feedback
	}
	return Rejected(msg, nil), nil
}

// approvalAttempts 是一次调用的审批操作的尝试上限；无人可答、超时、审批出错与取消各计一次。
// 用尽后审批返回 durable.OperationError，由宿主处理。属于操作身份，不可更改。
const approvalAttempts = 1000

// approvalSignal 是审批阶段内部的失败信号，不离开 Pipeline，不带 Kind。
type approvalSignal string

func (s approvalSignal) Error() string { return string(s) }

// 无人可答与超时记为失败而非完成，恢复后重新询问；返回调用方前由 settleApproval 还原为结果。
const (
	errApprovalUnavailable approvalSignal = "no approver is available"
	errApprovalTimeout     approvalSignal = "not approved in time"
)

func settleApproval(res ApprovalResult, err error) (ApprovalResult, error) {
	switch signalOf(err) {
	case errApprovalUnavailable:
		return ApprovalResult{Outcome: ApprovalUnavailable}, nil
	case errApprovalTimeout:
		return ApprovalResult{Outcome: ApprovalRejected, Feedback: "not approved in time"}, nil
	}
	return res, err
}

// signalOf 在 err 只由一个审批信号构成时返回该信号；夹带其他错误（如日志写入失败）时返回空，让调用按错误失败。
func signalOf(err error) approvalSignal {
	for {
		switch e := err.(type) {
		case approvalSignal:
			return e
		case interface{ Unwrap() []error }:
			if errs := e.Unwrap(); len(errs) == 1 {
				err = errs[0]
				continue
			}
		}
		return ""
	}
}

// journaledApprove 在运行日志中记录审批答复：操作键绑定 CallID 与审批意图，同一调用恢复后回放答复，不再询问；
// 意图（参数、绑定单元、提出 Ask 的钩子、主体）变化时得到新的操作键，重新询问。审批人可在其中调用 durable.Await 异步等待。
// replayed 报告答复来自日志回放。
func (p *Pipeline) journaledApprove(ctx context.Context, call *Call, readOnly bool, asks []hookAsk, approval json.RawMessage, req ApprovalRequest) (res ApprovalResult, replayed bool, err error) {
	hooks := make([]string, len(asks))
	for i, a := range asks {
		hooks[i] = a.hook
	}
	slices.Sort(hooks)
	mergeKey := strings.Join(hooks, "\x00")
	if p.Approver == nil || call.CallID == "" || len(approval) == 0 || !durable.HasJournal(ctx) {
		res, err = settleApproval(p.approve(ctx, req, mergeKey, readOnly))
		return res, false, err
	}
	intent, err := json.Marshal(struct {
		Call  json.RawMessage
		Hooks []string
	}{approval, hooks})
	if err != nil {
		return ApprovalResult{}, false, err
	}
	sum := sha256.Sum256(intent)
	id := "approval/" + call.CallID + "/" + hex.EncodeToString(sum[:8])
	policy := durable.OperationPolicy{MaxAttempts: approvalAttempts, Resumable: true, RetryFailed: true, RetryInterrupted: true}
	rec, err := durable.Do(ctx, id, intent, policy, func(ctx context.Context) (json.RawMessage, error) {
		res, err := p.approve(ctx, req, mergeKey, readOnly)
		if err != nil {
			return nil, err
		}
		if res.Outcome == ApprovalUnavailable {
			return nil, errApprovalUnavailable
		}
		if res.PolicyID == "" {
			res.PolicyID = req.PolicyID
		}
		if res.PolicyVersion == "" {
			res.PolicyVersion = req.PolicyVersion
		}
		return json.Marshal(res)
	})
	if err != nil {
		res, err = settleApproval(ApprovalResult{}, err)
		return res, false, err
	}
	if err := json.Unmarshal(rec.Value, &res); err != nil {
		return ApprovalResult{}, false, err
	}
	return res, rec.Replayed, nil
}
