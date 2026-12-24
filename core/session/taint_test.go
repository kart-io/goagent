package session

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/llm"
)

type taintLog struct {
	t     *testing.T
	ctx   context.Context
	store Store
	rec   *Recorder
}

func newTaintLog(t *testing.T, store Store) *taintLog {
	ctx := context.Background()
	rec, _, err := OpenRecorder(ctx, store, "s")
	require.NoError(t, err)
	return &taintLog{t: t, ctx: ctx, store: store, rec: rec}
}

func (l *taintLog) sync(taint []string, messages ...llm.Message) {
	require.NoError(l.t, l.rec.Sync(l.ctx, messages, nil, taint))
}

func (l *taintLog) append(typ string, data any, surface *Surface) int64 {
	ev, err := NewEvent(typ, data)
	require.NoError(l.t, err)
	ev.Surface = surface
	added, err := l.rec.Append(l.ctx, ev)
	require.NoError(l.t, err)
	return added[0].Seq
}

func (l *taintLog) rewind(to int64) {
	_, err := Rewind(l.ctx, l.store, "s", to, l.rec.Seq())
	require.NoError(l.t, err)
}

func (l *taintLog) events(id string) []Event {
	events, err := l.store.Read(l.ctx, id, 0)
	require.NoError(l.t, err)
	return events
}

func TestTaint(t *testing.T) {
	u1, a1 := llm.UserMessage("u1"), llm.Message{Role: constants.RoleAssistant, Content: "a1"}
	tests := []struct {
		name  string
		build func(l *taintLog)
		want  []string
	}{
		{"消息事件取并集", func(l *taintLog) {
			l.sync([]string{"b"}, u1)
			l.sync([]string{"b", "a"}, u1, a1)
		}, []string{"a", "b"}},
		{"turn/start", func(l *taintLog) {
			l.append(constants.SessionEventTurnStart, TurnStart{Taint: []string{"x"}}, nil)
		}, []string{"x"}},
		{"压缩改写后原消息仍计入", func(l *taintLog) {
			l.sync([]string{"a"}, u1, a1)
			l.sync(nil, llm.UserMessage("摘要"))
		}, []string{"a"}},
		{"退回到污点之前", func(l *taintLog) {
			l.sync(nil, u1)
			to := l.rec.Seq()
			l.sync([]string{"a"}, u1, a1)
			l.rewind(to)
		}, nil},
		{"退回到轮次中间", func(l *taintLog) {
			l.sync([]string{"a"}, u1)
			to := l.rec.Seq()
			l.sync([]string{"b"}, u1, a1)
			l.rewind(to)
		}, []string{"a"}},
		{"压缩后退回到改写点之前_污点之前", func(l *taintLog) {
			l.sync(nil, u1)
			to := l.rec.Seq()
			l.sync([]string{"a"}, u1, a1)
			l.sync([]string{"a"}, llm.UserMessage("摘要"))
			l.rewind(to)
		}, nil},
		{"压缩后退回到改写点之前_污点之后", func(l *taintLog) {
			l.sync([]string{"a"}, u1, a1)
			to := l.rec.Seq()
			l.sync([]string{"a", "b"}, llm.UserMessage("摘要"))
			l.rewind(to)
		}, []string{"a"}},
		{"中止的轮次", func(l *taintLog) {
			start := l.append(constants.SessionEventTurnStart, TurnStart{Taint: []string{"a"}}, nil)
			l.sync([]string{"a"}, u1)
			l.append(constants.SessionEventTurnEnd, TurnEnd{Aborted: true}, &Surface{Start: start, End: l.rec.Seq()})
		}, nil},
		{"旧日志没有字段", func(l *taintLog) {
			l.sync(nil, u1, a1)
		}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := newTaintLog(t, NewMemoryStore())
			tt.build(l)
			got, err := Taint(l.events("s"))
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestSyncIgnoresTaintWhenComparing(t *testing.T) {
	l := newTaintLog(t, NewMemoryStore())
	l.sync(nil, llm.UserMessage("u1"))
	seq := l.rec.Seq()
	l.sync([]string{"a"}, llm.UserMessage("u1"))
	require.Equal(t, seq, l.rec.Seq(), "污点变化不改写已记录的消息")
}

func TestTaintSurvivesFileStoreAndFork(t *testing.T) {
	dir := t.TempDir()
	store, err := NewFileStore(dir)
	require.NoError(t, err)
	l := newTaintLog(t, store)
	l.sync([]string{"a"}, llm.UserMessage("u1"))
	require.NoError(t, store.Fork(l.ctx, "s", "copy", l.rec.Seq()))

	reopened, err := NewFileStore(dir)
	require.NoError(t, err)
	l.store = reopened
	for _, id := range []string{"s", "copy"} {
		got, err := Taint(l.events(id))
		require.NoError(t, err)
		require.Equal(t, []string{"a"}, got, id)
	}
}

func TestSystemMessageCarriesNoTaint(t *testing.T) {
	l := newTaintLog(t, NewMemoryStore())
	require.NoError(t, l.rec.SyncSystem(l.ctx, "系统提示"))
	events := l.events("s")
	require.Len(t, events, 1)
	require.NotContains(t, string(events[0].Data), `"taint"`)
}
