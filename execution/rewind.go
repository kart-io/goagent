package execution

import (
	"context"
	"fmt"

	"github.com/kart-io/goagent/core/session"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
)

// RewindSession rewinds sessionID in store to event sequence to (using
// expected for optimistic concurrency) and then notifies mem (when non-nil) via
// Rewound so memories derived from masked turns are invalidated together with
// the session view (K-10).
//
// If session.Rewind succeeds and mem.Rewound fails, the returned sequence is
// the newly appended rewind event sequence together with the wrapped memory
// error. The host must then retry mem.Rewound(ctx, sessionID, to, seq) with the
// returned sequence until it succeeds; memories of the masked turns stay
// recallable until then. The session may append new turns in between: Rewound
// does not affect turns that started after seq.
func RewindSession(ctx context.Context, store session.Store, mem interfaces.RewindableMemory, sessionID string, to, expected int64) (int64, error) {
	if store == nil || typedNil(store) {
		return 0, agentErrors.Newf(agentErrors.KindInvalidConfig, "execution: RewindSession 需要有效的 SessionLog")
	}
	seq, err := session.Rewind(ctx, store, sessionID, to, expected)
	if err != nil {
		return 0, err
	}
	if mem != nil && !typedNil(mem) {
		if err := mem.Rewound(ctx, sessionID, to, seq); err != nil {
			return seq, fmt.Errorf("execution: 会话已回退至序号 %d，但通知长期记忆失败: %w", seq, err)
		}
	}
	return seq, nil
}

// RewindSession rewinds this Scope's SessionLog to event sequence to and
// notifies mem (when non-nil) so session history and long-term memory stay
// consistent (K-10).
func (s *Scope) RewindSession(ctx context.Context, mem interfaces.RewindableMemory, to, expected int64) (int64, error) {
	if s == nil || !s.valid {
		return 0, agentErrors.Newf(agentErrors.KindInvalidConfig, "execution: Scope 尚未初始化")
	}
	return RewindSession(ctx, s.config.SessionLog, mem, s.config.SessionID, to, expected)
}
