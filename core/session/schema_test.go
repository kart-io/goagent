package session

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/constants"
)

func TestCheckSchema(t *testing.T) {
	mk := func(typ string, data any) Event {
		ev, err := NewEvent(typ, data)
		require.NoError(t, err)
		return ev
	}
	schema := func(v int) Event { return mk(constants.SessionEventSchema, map[string]int{"version": v}) }
	current, err := NewSchemaEvent()
	require.NoError(t, err)
	turn := mk(constants.SessionEventTurnStart, TurnStart{Input: "一"})
	mgmt := mk("management/session", map[string]string{"id": "s"})
	snap := mk(constants.SessionEventBoundarySnapshot, BoundaryData{ID: "op"})

	for _, tc := range []struct {
		name   string
		events []Event
		bad    bool
	}{
		{"空日志是新会话", nil, false},
		{"只有管理事件与快照是新会话", []Event{mgmt, snap}, false},
		{"当前版本", []Event{current, turn}, false},
		{"版本不在首位", []Event{mgmt, snap, current, turn}, false},
		{"只有版本没有轮次", []Event{current}, false},
		{"有轮次无版本", []Event{turn}, true},
		{"管理事件之后有轮次无版本", []Event{mgmt, turn}, true},
		{"版本过低", []Event{schema(0), turn}, true},
		{"版本过高", []Event{schema(2), turn}, true},
		{"后出现的版本不符", []Event{current, turn, schema(2)}, true},
		{"版本数据无法解析", []Event{{Seq: 1, Type: constants.SessionEventSchema, Data: []byte(`{"version":"x"}`)}, turn}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckSchema(tc.events)
			if tc.bad {
				require.ErrorIs(t, err, ErrSessionSchema)
				return
			}
			require.NoError(t, err)
		})
	}
}

// 版本记录被退回屏蔽后，之后的新轮次仍须凭原始日志里的版本记录通过检查。
func TestCheckSchemaSeesMaskedSchemaAfterRewind(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	schema, err := NewSchemaEvent()
	require.NoError(t, err)
	turn := func(input string) []Event {
		start, err := NewEvent(constants.SessionEventTurnStart, TurnStart{Input: input})
		require.NoError(t, err)
		end, err := NewEvent(constants.SessionEventTurnEnd, TurnEnd{})
		require.NoError(t, err)
		return []Event{start, end}
	}
	first := append([]Event{schema}, turn("一")...)
	last, err := store.Append(ctx, "s", 0, first...)
	require.NoError(t, err)
	last, err = Rewind(ctx, store, "s", 0, last)
	require.NoError(t, err)
	_, err = store.Append(ctx, "s", last, turn("二")...)
	require.NoError(t, err)

	_, raw, err := OpenRecorder(ctx, store, "s")
	require.NoError(t, err)
	for _, ev := range Active(raw) {
		require.NotEqual(t, constants.SessionEventSchema, ev.Type, "前提：版本记录已被屏蔽")
	}
	require.NoError(t, CheckSchema(raw))
}

// 两个调用方同时对空会话首写：只有一方写入成功，另一方得到 ErrSessionConflict，日志里恰有一条版本记录。
func TestConcurrentFirstWriteKeepsSingleSchema(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	var ready, done sync.WaitGroup
	ready.Add(2)
	errs := make([]error, 2)
	schema, err := NewSchemaEvent()
	require.NoError(t, err)
	start, err := NewEvent(constants.SessionEventTurnStart, TurnStart{Input: "首写"})
	require.NoError(t, err)
	for i := range errs {
		rec, _, err := OpenRecorder(ctx, store, "s")
		require.NoError(t, err)
		done.Add(1)
		go func() {
			defer done.Done()
			ready.Done()
			ready.Wait()
			_, errs[i] = rec.Append(ctx, schema, start)
		}()
	}
	done.Wait()

	var failed int
	for _, err := range errs {
		if err != nil {
			failed++
			require.ErrorIs(t, err, ErrSessionConflict)
		}
	}
	require.Equal(t, 1, failed)
	events, err := store.Read(ctx, "s", 0)
	require.NoError(t, err)
	var schemas int
	for _, ev := range events {
		if ev.Type == constants.SessionEventSchema {
			schemas++
		}
	}
	require.Equal(t, 1, schemas)
	require.NoError(t, CheckSchema(events))
}
