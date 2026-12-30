package tools

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sync"
	"sync/atomic"

	"github.com/google/uuid"

	shared "github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/core/observe"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
)

// execute 执行已准入的调用：Around 包住工具，PostHook 处理成功与拒绝结果。
func (d *Dispatcher) execute(ctx context.Context, a *admission, settled *settledSet, recoverArgs bool) (*interfaces.ToolOutput, error) {
	p := d.config.Pipeline
	if p == nil {
		if a.rejected != nil {
			return a.rejected, nil
		}
		return d.runTool(ctx, a.entry, a.input, settled, recoverArgs)
	}
	// 工具在结果上自标的不可信不受 Around 与 PostHook 替换影响；Around 可并发调用执行体，故用原子指针。
	var labeled atomic.Pointer[interfaces.ToolOutput]
	out := a.rejected
	var late error
	if out == nil {
		var err error
		out, err = p.around(ctx, a.call, func(c context.Context) (*interfaces.ToolOutput, error) {
			if err := a.checkArgs("execute"); err != nil {
				return nil, err
			}
			raw, err := d.runTool(c, a.entry, a.input, settled, recoverArgs)
			if raw != nil && raw.Labels[labelTrust] == trustUntrusted {
				labeled.Store(raw)
			}
			return raw, err
		})
		if err != nil {
			if out == nil || !out.Success || out.Error != "" || !isContextError(err) {
				return nil, err
			}
			// 迟到的成功：工具已生效。只有 Around 自设的超时到期时调用方仍在等待，按普通成功返回；
			// 否则结果与 ctx 错误一并返回。PostHook 可能负责脱敏，不能跳过，改用不随 ctx 结束的限时 ctx。
			if ctx.Err() != nil {
				late = err
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), shared.DurableCompletionSaveTimeout)
				defer cancel()
			}
		}
		if out == nil {
			return nil, agentErrors.Newf(agentErrors.KindInternal, "tool %q returned nil output", a.entry.name)
		}
	}
	// 交还模型的参数错误结果不经过调用后钩子，保持其形状供上层识别。
	if _, isArg := argumentResultMessage(out); isArg {
		return keepUntrusted(labeled.Load(), out), nil
	}
	out, err := p.post(ctx, a.call, out)
	if err != nil {
		return nil, errors.Join(late, err)
	}
	// Around 与 PostHook 给出的结果同样只能是成功或拒绝。
	if _, rejected := RejectedResult(out); !rejected && (!out.Success || out.Error != "") {
		return nil, errors.Join(late, agentErrors.Newf(agentErrors.KindInternal, "tool %q failed: %s", a.entry.name, nonEmpty(out.Error, "unsuccessful output from pipeline")))
	}
	out = keepUntrusted(labeled.Load(), out)
	if a.substitutedFor == "" {
		return out, late
	}
	copied := *out
	copied.Metadata = make(map[string]any, len(out.Metadata)+2)
	for k, v := range out.Metadata {
		copied.Metadata[k] = v
	}
	copied.Metadata["substituted_for"] = a.substitutedFor
	copied.Metadata["substitute"] = a.entry.name
	return &copied, late
}

// keepUntrusted 在替换后的结果缺少不可信标签时，按工具原结果补回 trust 与 source；结果改在副本上。
func keepUntrusted(raw, out *interfaces.ToolOutput) *interfaces.ToolOutput {
	if raw == nil || out == nil || out.Labels[labelTrust] == trustUntrusted {
		return out
	}
	copied := *out
	copied.Labels = maps.Clone(out.Labels)
	if copied.Labels == nil {
		copied.Labels = make(map[string]string, 3)
	}
	copied.Labels[labelTrust] = trustUntrusted
	if source := raw.Labels[labelSource]; source != "" && copied.Labels[labelSource] == "" {
		copied.Labels[labelSource] = source
	}
	return &copied
}

// runTool 调用工具本身并校验结果。
func (d *Dispatcher) runTool(callCtx context.Context, entry dispatchEntry, input interfaces.ToolInput, settled *settledSet, recoverArgs bool) (*interfaces.ToolOutput, error) {
	// 审批等待、排队或 Around 钩子期间授权作用域可能已过期，执行与预留预算前必须复查。
	if denied, reason := checkAuthorityScope(callCtx, entry.name, entry.metadata); denied {
		observe.SetPolicy(callCtx, "authority_scope", "")
		return nil, authDenied(entry.name, "工具 %q 被授权作用域拒绝：%s", entry.name, reason)
	}
	if controller, ok := budget.FromContext(callCtx); ok {
		if e := controller.ReserveTool(callCtx, uuid.NewString()); e != nil {
			return nil, e
		}
	}
	result, e := entry.tool.Invoke(callCtx, &input)
	if e != nil {
		if out, ok := argumentResult(e, settled); ok && callCtx.Err() == nil {
			return out, nil
		}
		return nil, e
	}
	late := callCtx.Err()
	if result == nil {
		return nil, agentErrors.Newf(agentErrors.KindInternal, "tool %q returned nil output", entry.name)
	}
	if late != nil {
		if _, rejected := RejectedResult(result); rejected || !result.Success || result.Error != "" {
			return nil, late
		}
		// 成功结果与 ctx 错误一并返回：调用方据错误得知已放弃，持久路径仍据结果记为已完成，恢复时回放而不再执行。
		return result, late
	}
	if _, rejected := RejectedResult(result); rejected {
		return result, nil
	}
	if !result.Success || result.Error != "" {
		// 只透传直接注册的内层 Dispatcher 工具交还的参数错误结果；其他工具的同形状结果按失败处理。
		message, isArg := argumentResultMessage(result)
		if inner, ok := entry.tool.(*dispatchedTool); recoverArgs && isArg && ok && inner.d.config.ReturnArgumentErrors {
			return result, nil
		}
		if result.Error != "" {
			message = result.Error
		}
		return nil, agentErrors.Newf(agentErrors.KindInternal, "tool %q failed: %s", entry.name, message)
	}
	return result, nil
}

func (d *Dispatcher) deliverOrDefer(caller, resultCtx context.Context, deferred *deferredResult, result DispatchResult, emit func(*core.StreamEvent) error, endTool func(error, bool), handedOff *bool) error {
	if deferred == nil {
		return d.deliverResult(resultCtx, result, emit)
	}
	if err := deferred.add(deferredCall{
		deliver: func() error {
			e := Settle(caller, d.deliverResult(resultCtx, result, emit))
			endTool(e, result.Replayed)
			return e
		},
		abandon: func(e error) { endTool(e, result.Replayed) },
	}); err != nil {
		return err
	}
	*handedOff = true
	return nil
}

// deliverResult 触发 OnResult 并发出 tool_end；回调失败时不发 tool_end。
func (d *Dispatcher) deliverResult(ctx context.Context, result DispatchResult, emit func(*core.StreamEvent) error) error {
	if d.config.OnResult != nil {
		err := func() (e error) {
			defer func() {
				if v := recover(); v != nil {
					e = execscope.RecoverPanicError(ctx, "tools.Dispatcher", fmt.Sprintf("工具 %q 的结果回调", result.Name), v)
				}
			}()
			return d.config.OnResult(ctx, result)
		}()
		if err != nil {
			return err
		}
	}
	return emit(&core.StreamEvent{Type: "tool_end", Tool: result.Name})
}

type deferredResultKey struct{}

// deferredResult 保存经同一 ctx 发起的调用推迟的结果回调，按调用成功的先后追加；宿主可能在同一 ctx 下多次或并发调用。
// 每个调用只会被 deliver 或 ctx 结束时的放弃交付之一认领。
type deferredResult struct {
	ctx     context.Context
	mu      sync.Mutex
	calls   []deferredCall
	stop    func() bool
	dropped error // 放弃交付的原因，由下一次 deliver 报告
}

type deferredCall struct {
	deliver func() error
	abandon func(error)
}

func (p *deferredResult) add(c deferredCall) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.ctx.Err(); err != nil {
		return err
	}
	p.calls = append(p.calls, c)
	// 只在有待交付调用时登记；不可取消的 ctx 上不登记，也不启动 goroutine。
	if p.stop == nil {
		p.stop = context.AfterFunc(p.ctx, p.abandon)
	}
	return nil
}

func (p *deferredResult) abandon() {
	p.mu.Lock()
	calls := p.calls
	p.calls, p.stop = nil, nil
	err := p.ctx.Err()
	if len(calls) > 0 {
		p.dropped = err
	}
	p.mu.Unlock()
	for _, c := range calls {
		c.abandon(err)
	}
}

// DeferResults makes Dispatcher calls issued through ctx defer OnResult and
// tool_end: a successful call only returns its result, and the callback fires
// when the caller runs deliver. Failed calls, or calls not made through the
// Dispatcher, add no callback. It only applies to Invoke and tools returned by
// Tools(); AsRunnable events end with the runnable's stream and are delivered
// immediately as usual.
//
// Observation of a deferred call ends in deliver, ending with an error if the
// callback fails. If ctx ends before deliver, undelivered calls are abandoned:
// their observation ends with ctx's error, the callback no longer fires (the
// journal is unchanged and replay triggers it again on resume), and the next
// deliver returns that error.
//
// It is meant for concurrent calls in one round: after all finish, deliver in
// call order, so callback order does not depend on execution order. Multiple
// calls under the same ctx each append a callback in order of success, which
// is undefined for concurrent calls; use a separate ctx per call when a
// deterministic order is needed. deliver must run after the calls return; it
// fires all callbacks not yet fired, in order, each exactly once. Consistent
// with Builder's same-round concurrency semantics, a failing callback does not
// skip the others (the failed one emits no tool_end), and after all fire it
// returns the earliest error.
func DeferResults(ctx context.Context) (context.Context, func() error) {
	pending := &deferredResult{ctx: ctx}
	return context.WithValue(ctx, deferredResultKey{}, pending), func() error {
		pending.mu.Lock()
		calls, first := pending.calls, pending.dropped
		pending.calls, pending.dropped = nil, nil
		if pending.stop != nil {
			pending.stop()
			pending.stop = nil
		}
		pending.mu.Unlock()
		for _, c := range calls {
			if err := c.deliver(); err != nil && first == nil {
				first = err
			}
		}
		return first
	}
}

func takeDeferredResult(ctx context.Context) (context.Context, *deferredResult) {
	pending, _ := ctx.Value(deferredResultKey{}).(*deferredResult)
	if pending == nil {
		return ctx, nil
	}
	return context.WithValue(ctx, deferredResultKey{}, (*deferredResult)(nil)), pending
}

func argumentResult(err error, settled *settledSet) (*interfaces.ToolOutput, bool) {
	if settled == nil {
		return nil, false
	}
	message, ok := argumentErrorMessage(err, settled)
	if !ok {
		return nil, false
	}
	// 不设置 Error 字段：调用方把 Error 视为执行失败，这里的结果要原样交给模型。
	return &interfaces.ToolOutput{Success: false, Result: map[string]any{"error": "invalid_arguments", "message": message}}, true
}

// argumentResultMessage 返回结果中的 message；第二个值表示结果是否为参数错误结果的形状。
func argumentResultMessage(out *interfaces.ToolOutput) (string, bool) {
	m, _ := out.Result.(map[string]any)
	message, _ := m["message"].(string)
	return message, !out.Success && out.Error == "" && m["error"] == "invalid_arguments"
}
