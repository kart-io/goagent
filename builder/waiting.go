package builder

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/kart-io/goagent/core/durable"
	agentErrors "github.com/kart-io/goagent/errors"
)

// WaitingError lists all waits at the pause point. Committed model turns and
// completed tool calls are all kept in the journal. After the host provides
// resume input for each wait type, calling again with the same execution key
// continues: leaf interrupts use durable.WithResume, and subgraph approvals use
// workflow.WithResume with a structured request; the operation key is the Key
// of the last item in the wait path. It unwraps into the individual
// *durable.WaitError values and is recorded as a wait when nested within an
// outer durable operation.
type WaitingError struct {
	Waits []*durable.WaitError
}

// ErrorKind identifies the wait category; it does not change the unwrapping
// rules for wait leaves or diagnostic causes.
func (e *WaitingError) ErrorKind() agentErrors.Kind {
	if e == nil {
		return agentErrors.KindInternal
	}
	return agentErrors.KindRejected
}

// Error implements the error interface.
func (e *WaitingError) Error() string {
	return fmt.Sprintf("%v: %d pending wait(s)", ErrAgentWaiting, len(e.Waits))
}

// Is reports whether target matches ErrAgentWaiting.
func (e *WaitingError) Is(target error) bool { return target == ErrAgentWaiting }

// Unwrap returns the underlying pending wait errors for errors.Is and errors.As.
func (e *WaitingError) Unwrap() []error {
	errs := make([]error, len(e.Waits))
	for i, w := range e.Waits {
		errs[i] = w
	}
	return errs
}

// failedToolKey 携带上报失败工具名的函数：并发批次整批提前返回时没有 tool_end，只有这里知道是哪个调用失败。
// 每次流式执行安装自己的，嵌套 Agent 不会改写外层的。
type failedToolKey struct{}

func reportFailedTool(ctx context.Context, name string) {
	if report, ok := ctx.Value(failedToolKey{}).(func(string)); ok {
		report(name)
	}
}

// failedCall 返回 parallelFailure 所返回错误对应的调用下标：第一个真正的失败，全部是等待时为第一个等待。
func failedCall(results []toolCallResult) int {
	first := 0
	for i := len(results) - 1; i >= 0; i-- {
		if results[i].err != nil && durable.Waits(results[i].err) != nil {
			first = i
		}
	}
	if i := slices.IndexFunc(results, func(r toolCallResult) bool { return r.err != nil && durable.Waits(r.err) == nil }); i >= 0 {
		return i
	}
	return first
}

// parallelFailure 汇总同一轮并发调用的失败，按以下顺序返回：
//   - 按模型顺序的第一个失败需要宿主处理（ErrOperationAttention）且这类失败不止一个时，返回 errors.Join
//     合并的全部这类失败（无论有没有等待），宿主一次核对覆盖整组未决操作；
//   - 没有等待时返回 nil，交由原流程处理（原流程返回第一个失败）；
//   - 有等待也有真正的失败时返回第一个失败，不让等待掩盖它；
//   - 全部是等待时返回包含全部等待的 WaitingError。
func parallelFailure(results []toolCallResult) error {
	var waits []*durable.WaitError
	var failure error
	var attention []error
	for _, r := range results {
		if r.err == nil {
			continue
		}
		if w := durable.Waits(r.err); w != nil {
			waits = append(waits, w...)
			continue
		}
		if failure == nil {
			failure = r.err
		}
		if errors.Is(r.err, durable.ErrOperationAttention) {
			attention = append(attention, r.err)
		}
	}
	if len(attention) > 1 && errors.Is(failure, durable.ErrOperationAttention) {
		return errors.Join(attention...)
	}
	switch {
	case len(waits) == 0:
		return nil
	case failure != nil:
		return failure
	}
	return &WaitingError{Waits: waits}
}
