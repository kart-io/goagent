package execscope

import (
	"context"
	"sync"
)

type callSlotsKey struct{}

// CallSlots 为一次持久操作执行内的重复调用编号，使每次调用各有自己的日志记录。
// 恢复时执行体重新运行，得到一张新表；只要执行体的调用次序确定，同一次调用就得到同一序号。
type CallSlots struct {
	mu    sync.Mutex
	slots map[string]*callSlot
}

type callSlot struct {
	index                 int
	intent                string
	busy, failed, refused bool
}

// CallOutcome 是占用序号的调用的结果。
type CallOutcome int

const (
	// CallFailed 表示调用失败、结果未知或正在等待：同一意图再次调用仍用原序号，不重发。
	CallFailed CallOutcome = iota
	// CallSucceeded 表示调用成功：下一次调用使用新序号。
	CallSucceeded
	// CallRefused 表示该序号的记录属于另一意图：在原意图成功之前一直停在该序号，
	// 否则后续调用会越过未核对的记录发出新请求。
	CallRefused
)

// WithCallSlots attaches a fresh CallSlots to ctx, hiding any outer one.
func WithCallSlots(ctx context.Context) context.Context {
	return context.WithValue(ctx, callSlotsKey{}, &CallSlots{slots: map[string]*callSlot{}})
}

// CallSlotsFrom returns the CallSlots of the innermost durable operation, or
// nil outside one.
func CallSlotsFrom(ctx context.Context) *CallSlots {
	s, _ := ctx.Value(callSlotsKey{}).(*CallSlots)
	return s
}

// Claim 返回 name 本次调用的序号；调用结束后必须用 release 报告结果。
// 同名调用尚未结束时 ok 为 false：并发调用没有稳定次序，恢复时序号可能对调。
func (s *CallSlots) Claim(name, intent string) (index int, release func(CallOutcome), ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	slot := s.slots[name]
	if slot == nil {
		slot = &callSlot{}
		s.slots[name] = slot
	}
	if slot.busy {
		return 0, nil, false
	}
	if slot.failed && !slot.refused && slot.intent != intent {
		slot.index++
	}
	slot.busy, slot.intent = true, intent
	return slot.index, func(outcome CallOutcome) {
		s.mu.Lock()
		defer s.mu.Unlock()
		slot.busy = false
		if outcome == CallSucceeded {
			slot.index++
			slot.failed, slot.refused = false, false
			return
		}
		slot.failed = true
		slot.refused = slot.refused || outcome == CallRefused
	}, true
}
