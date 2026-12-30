package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/observe"
	"github.com/kart-io/goagent/core/state"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
)

func (d *Dispatcher) buildDurablePolicy(ctx context.Context, ms *state.MechanicalState, entry dispatchEntry, input interfaces.ToolInput, admitted *admission, argResult *interfaces.ToolOutput) (durable.OperationPolicy, error) {
	// 替代调用的策略与核对都取自实际执行的工具与参数，被替代工具的声明不转移。
	if admitted != nil {
		entry, input = admitted.entry, admitted.input
	}
	// 仅显式声明 ReadOnly 的工具默认允许失败或中断后自动重跑；可变/写工具默认 Fail-Closed，
	// 需通过 DurablePolicyProvider 显式声明幂等重试或通过 ReconcilableTool 核对副作用（D-04）。
	readOnly := d.describe(entry).ReadOnly
	policy := durable.OperationPolicy{
		MaxAttempts:      d.config.MaxAttempts,
		RetryFailed:      readOnly,
		RetryInterrupted: readOnly,
	}
	explicitPolicy := false
	if entry.durableOverride != nil {
		// 宿主在 MetadataOverrides 中声明的持久策略优先于工具自声明（G-07）。
		if entry.durableOverride.MaxAttempts > 0 {
			policy.MaxAttempts = entry.durableOverride.MaxAttempts
		}
		policy.RetryFailed = entry.durableOverride.RetryFailed
		policy.RetryInterrupted = entry.durableOverride.RetryInterrupted
		// 可恢复是工具对自身副作用记录方式的声明，不是重试口径；可中断工具的 entry.policy 同样为 Resumable。
		policy.Resumable = entry.policy != nil && entry.policy.Resumable
		explicitPolicy = true
	} else {
		if entry.policy != nil {
			policy = *entry.policy
			explicitPolicy = true
		}
		if p, ok := unwrapToolAs[DurableCallPolicyProvider](entry.tool); ok && argResult == nil && admitted != nil {
			// admitted 为 nil 是回放已完成的调用：尝试上限沿用记录，不必再按参数求策略。
			if callPolicy, declared := p.DurableCallPolicy(input.Args); declared {
				if callPolicy.MaxAttempts < 1 {
					return durable.OperationPolicy{}, agentErrors.Newf(agentErrors.KindInvalidConfig, "tool attempt policy required")
				}
				policy = callPolicy
				explicitPolicy = true
			}
		}
	}
	if argResult != nil {
		return policy, nil
	}
	var toolReconcile func(context.Context) (*interfaces.ToolOutput, bool, error)
	disableToolReconcile := entry.durableOverride != nil && entry.durableOverride.DisableReconcile
	if !disableToolReconcile {
		if r, ok := unwrapToolAs[ReconcilableTool](entry.tool); ok {
			// 工具实现了 ReconcilableTool 且未显式关闭重试时，先对账；仅在对账确认未生效后允许重跑。
			if !explicitPolicy {
				policy.RetryFailed = true
			}
			toolReconcile = func(callCtx context.Context) (*interfaces.ToolOutput, bool, error) {
				lookup := input
				result, found, e := r.Reconcile(callCtx, &lookup)
				if e != nil || !found {
					return nil, false, e
				}
				result = labelUntrusted(entry, result)
				if _, rejected := RejectedResult(result); result == nil || result.Error != "" || (!result.Success && !rejected) {
					return nil, false, agentErrors.Newf(agentErrors.KindInternal, "tool %q reconciled an unsuccessful result", entry.name)
				}
				return result, true, nil
			}
			policy.Reconcile = func(callCtx context.Context) (json.RawMessage, bool, error) {
				result, found, e := toolReconcile(callCtx)
				if e != nil || !found {
					return nil, false, e
				}
				cells, e := produceCells(callCtx, ms, admitted, input.CallID, result)
				if e != nil {
					return nil, false, e
				}
				wb, wbCells, e := reconciledWriteback(callCtx, admitted, input.CallID, result)
				if e != nil {
					return nil, false, e
				}
				data, e := encodeJournaledOutput(result, wb, nil, append(cells, wbCells...)...)
				return data, e == nil, e
			}
		}
	}
	// 宿主核对结论替换工具自己的核对：结论已由人确认，不能再退回 attention。
	if resolution, listed := reconciliationFor(ctx, durable.ExecutionKey(ctx), "tool/"+input.CallID); listed {
		policy.Reconcile = func(callCtx context.Context) (json.RawMessage, bool, error) {
			if resolution == "not_applied" {
				data, e := encodeJournaledOutput(Rejected(reconciledNotApplied, nil), nil, nil)
				return data, e == nil, e
			}
			result := &interfaces.ToolOutput{Success: true, Result: reconciledAppliedWithoutOutput}
			var cells []state.StateCell
			if toolReconcile != nil {
				if found, ok, e := toolReconcile(callCtx); e == nil && ok && found.Success {
					// 只有取回真实结果时才有输出单元；说明文字不是工具结果，不能从中取值。
					result = found
					if cells, e = produceCells(callCtx, ms, admitted, input.CallID, result); e != nil {
						return nil, false, e
					}
				}
			}
			// 宿主确认已生效：写回目标照样记下回执，缺撤销句柄时判为 APPLIED_WITH_WARNINGS。
			wb, wbCells, e := reconciledWriteback(callCtx, admitted, input.CallID, result)
			if e != nil {
				return nil, false, e
			}
			data, e := encodeJournaledOutput(result, wb, nil, append(cells, wbCells...)...)
			return data, e == nil, e
		}
	}
	return policy, nil
}

func (d *Dispatcher) invokeDurable(
	ctx, ectx context.Context,
	ms *state.MechanicalState,
	entry dispatchEntry,
	input interfaces.ToolInput,
	admitted *admission,
	argResult *interfaces.ToolOutput,
	recoverArgs bool,
	releaseWriteback func(),
	emit func(*core.StreamEvent) error,
	runOnce func(context.Context, *admission) (*interfaces.ToolOutput, []string, error),
) (*interfaces.ToolOutput, *WritebackOutcome, bool, []string, error) {
	intent, err := toolIntent(entry, input.CallerID, intentArgs(entry, input.Args))
	if err != nil {
		return nil, nil, false, nil, err
	}
	// 与 durable 日志的 InputHash 同值，事件可直接关联到日志条目。
	sum := sha256.Sum256(intent)
	observe.SetIntentID(ctx, hex.EncodeToString(sum[:]))
	policy, err := d.buildDurablePolicy(ctx, ms, entry, input, admitted, argResult)
	if err != nil {
		return nil, nil, false, nil, err
	}
	if admitted == nil && argResult == nil {
		// 已完成的调用跳过准入，此时不知道当初是否换了替代工具：上限沿用记录，否则按原工具的上限比对会拒绝回放。
		done, e := completedCall(ectx, input.CallID)
		if e != nil {
			return nil, nil, false, nil, e
		}
		if done != nil {
			policy.MaxAttempts = done.MaxAttempts
		}
	}
	var lostResult error // 工具已成功但结果无法记录的原因：Do 只返回分类错误，在这里带给调用方。
	record, err := durable.Do(ectx, "tool/"+input.CallID, intent, policy, func(callCtx context.Context) (json.RawMessage, error) {
		// 门禁判定只依赖参数与当前状态，每次执行重新计算，不改写共享的 admitted。
		decision, decideErr := decideWriteback(callCtx, admitted)
		if decideErr != nil {
			return nil, decideErr
		}
		if decision != nil && decision.noop != nil {
			return encodeJournaledOutput(noopOutput(decision.noop), decision.noop, nil)
		}
		a := admitted
		if decision != nil && decision.blocked != nil {
			blocked := *admitted
			blocked.rejected = blockedOutput(admitted.entry.name, decision.blocked)
			a = &blocked
		}
		result, taints, invokeErr := runOnce(callCtx, a)
		if invokeErr != nil && (result == nil || callCtx.Err() == nil) {
			return nil, invokeErr
		}
		// 工具已成功时，之后的任何失败都不表示没有执行：记为结果未知，RetryFailed 不能据此重跑。
		unrecorded := func(e error) error {
			if result == nil || !result.Success {
				return e
			}
			lostResult = agentErrors.Wrapf(e, agentErrors.KindInternal, "tool %q succeeded but its result cannot be recorded", entry.name)
			return errors.Join(durable.ErrEffectUnknown, e)
		}
		// 迟到的成功：工具已生效，交给 Do 记为已完成并由它告知调用方 ctx 已结束。
		cells, cellErr := produceCells(callCtx, ms, a, input.CallID, result)
		if cellErr != nil {
			return nil, unrecorded(cellErr)
		}
		wb, wbCells, wbErr := decision.outcome(callCtx, input.CallID, result)
		if wbErr != nil {
			return nil, unrecorded(wbErr)
		}
		data, encodeErr := encodeJournaledOutput(result, wb, taints, append(cells, wbCells...)...)
		if encodeErr != nil {
			return nil, unrecorded(encodeErr)
		}
		return data, nil
	})
	if err != nil {
		err = errors.Join(err, lostResult)
		// 迟到的成功已由 durable.Do 落盘为 completed，在释放写回锁前同步应用 Cell，
		// 避免并发或后续同幂等键调用看不到回执而重复执行。
		if record != nil && record.Status == "completed" {
			_, lateCells, _, _, decodeErr := decodeJournaledOutput(record.Value)
			if decodeErr == nil {
				decodeErr = applyJournaledCells(ctx, entry.name, lateCells)
			}
			err = errors.Join(err, decodeErr)
		}
		return nil, nil, false, nil, err
	}
	// Journaled outputs use a JSON boundary on fresh and replayed calls alike.
	out, cells, writeback, taints, err := decodeJournaledOutput(record.Value)
	if err == nil {
		err = applyJournaledCells(ctx, entry.name, cells)
	}
	releaseWriteback()
	if err == nil && writeback != nil && !record.Replayed {
		observe.Emit(ctx, observe.Event{Type: "writeback_" + string(writeback.Verdict)})
	}
	if _, rejected := RejectedResult(out); err == nil && out != nil && !out.Success && !rejected && !recoverArgs {
		err = agentErrors.Newf(agentErrors.KindInvalidConfig, "tool %q journaled an argument error result, but argument recovery is not enabled on this path", entry.name)
	}
	if record.Replayed && err == nil {
		err = emit(&core.StreamEvent{Type: "tool_replayed", Tool: entry.name})
	}
	return out, writeback, record.Replayed, taints, err
}

// applyJournaledCells 把日志记录的单元写回 ctx 的机械状态；替代工具的写回单元可能落在原工具未绑定状态的调用上，统一取 ctx 的机械状态。
func applyJournaledCells(ctx context.Context, tool string, cells []state.StateCell) error {
	if len(cells) == 0 {
		return nil
	}
	cms, bound := state.MechanicalStateFrom(ctx)
	if !bound {
		return agentErrors.Newf(agentErrors.KindInvalidConfig, "tool %q journaled state cells, but ctx has no MechanicalState", tool)
	}
	return applyCells(cms, cells)
}

// toolIntent 是工具调用写入运行日志的意图；编码改变会让已有日志记录拒绝回放。
func toolIntent(entry dispatchEntry, caller string, args map[string]any) (json.RawMessage, error) {
	intent, err := json.Marshal(struct {
		Name, Schema, Caller string
		Args                 map[string]any
	}{entry.name, entry.schema, caller, args})
	if err != nil || entry.version == "" {
		return intent, err
	}
	return json.Marshal(struct {
		Original json.RawMessage
		Version  string
	}{intent, entry.version})
}

// approvalIntent 是审批答复在运行日志中绑定的意图：注入后的完整参数、绑定单元的版本与主体。没有 CallID 时不记录审批。
func approvalIntent(ctx context.Context, entry dispatchEntry, input interfaces.ToolInput, pinned []state.StateCell) (json.RawMessage, error) {
	if input.CallID == "" {
		return nil, nil
	}
	tool, err := toolIntent(entry, input.CallerID, input.Args)
	if err != nil {
		return nil, err
	}
	type pin struct {
		Scope, Key, CallID string
		Version            int64
	}
	pins := make([]pin, len(pinned))
	for i, c := range pinned {
		pins[i] = pin{Scope: string(c.Scope), Key: c.Key, CallID: c.Provenance.CallID, Version: c.Provenance.Version}
	}
	principal, _ := interfaces.PrincipalFrom(ctx)
	return json.Marshal(struct {
		Tool            json.RawMessage
		Pinned          []pin
		Subject, Tenant string
		Delegation      []string `json:"delegation,omitempty"`
	}{tool, pins, principal.Subject, principal.TenantID, principal.DelegationChain})
}

// completedCall 返回 CallID 在日志中的完成记录，没有则为 nil。
func completedCall(ctx context.Context, callID string) (*durable.OperationRecord, error) {
	if callID == "" || !durable.HasJournal(ctx) || durable.ExecutionKey(ctx) == "" {
		return nil, nil
	}
	record, err := durable.InspectOperation(ctx, "tool/"+callID)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || record.Status != "completed" {
		return nil, err
	}
	return record, nil
}
