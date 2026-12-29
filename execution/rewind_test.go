package execution

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/memory"
)

type failingRewindMem struct{ err error }

func (f failingRewindMem) Rewound(context.Context, string, int64, int64) error { return f.err }

// K-10：execution.RewindSession 与 Scope.RewindSession 同步回退会话日志并通知长期记忆失效对应轮次记录。
func TestRewindSessionCoordinatesSessionLogAndMemory(t *testing.T) {
	ctx := memory.WithNamespace(context.Background(), "t1", "alice")
	sessions := session.NewMemoryStore()
	memStore, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	mem, err := memory.New(memory.Config{
		Durable:        memStore,
		Sessions:       sessions,
		RollbackWindow: time.Hour,
	})
	require.NoError(t, err)

	// 写入两轮会话事件，并为第二轮登记长期记忆记录。
	seq1, err := sessions.Append(ctx, "s-rewind", 0,
		session.Event{Type: "message", Data: []byte(`{"role":"user","content":"turn-1"}`)},
		session.Event{Type: "message", Data: []byte(`{"role":"assistant","content":"reply-1"}`)},
	)
	require.NoError(t, err)
	seq2, err := sessions.Append(ctx, "s-rewind", seq1,
		session.Event{Type: "message", Data: []byte(`{"role":"user","content":"turn-2"}`)},
		session.Event{Type: "message", Data: []byte(`{"role":"assistant","content":"reply-2"}`)},
	)
	require.NoError(t, err)

	_, err = mem.Remember(ctx, memory.Record{
		ID:         "r-turn1",
		Content:    "第一轮有效事实：用户住在深圳",
		Keywords:   []string{"深圳"},
		Importance: 0.8,
		Sources:    []memory.Source{{Session: "s-rewind", From: 1, To: seq1}},
	})
	require.NoError(t, err)
	_, err = mem.Remember(ctx, memory.Record{
		ID:         "r-turn2",
		Content:    "第二轮被撤回事实：用户改去火星",
		Keywords:   []string{"火星"},
		Importance: 0.8,
		Sources:    []memory.Source{{Session: "s-rewind", From: seq1 + 1, To: seq2}},
	})
	require.NoError(t, err)

	scope, err := NewScope(Config{RunID: "run-rw", SessionID: "s-rewind", SessionLog: sessions})
	require.NoError(t, err)

	// 联动回退到 seq1：会话视图遮蔽第二轮，同时第二轮记忆自动失效不再被召回。
	newSeq, err := scope.RewindSession(ctx, mem, seq1, seq2)
	require.NoError(t, err)
	require.Greater(t, newSeq, seq2)

	hits2, err := mem.Recall(ctx, memory.Query{Text: "火星"})
	require.NoError(t, err)
	require.Empty(t, hits2, "被回退轮次的记忆不得继续被召回")

	hits1, err := mem.Recall(ctx, memory.Query{Text: "深圳"})
	require.NoError(t, err)
	require.Len(t, hits1, 1, "未回退轮次的记忆应保持有效")

	// 当长期记忆通知失败时，仍返回已写入的回退序号与包装错误，方便宿主幂等重试。
	seq3, err := RewindSession(ctx, sessions, failingRewindMem{err: errors.New("mem down")}, "s-rewind", 1, newSeq)
	require.ErrorContains(t, err, "mem down")
	require.Greater(t, seq3, newSeq)
}
