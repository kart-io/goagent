package memory

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/llm"
)

// appendLegacyTurn 手工追加一轮不含 schema 的旧格式日志，返回轮次的起止序号。
func appendLegacyTurn(t *testing.T, s session.Store, id string, msgs ...llm.Message) (int64, int64) {
	t.Helper()
	ctx := context.Background()
	events := make([]session.Event, 0, len(msgs)+2)
	add := func(typ string, data any) {
		ev, err := session.NewEvent(typ, data)
		require.NoError(t, err)
		events = append(events, ev)
	}
	add(constants.SessionEventTurnStart, session.TurnStart{Input: msgs[0].Content})
	for _, m := range msgs {
		typ := constants.SessionEventUserMessage
		if m.Role == constants.RoleAssistant {
			typ = constants.SessionEventAssistantMessage
		}
		add(typ, session.MessageData{Message: m})
	}
	add(constants.SessionEventTurnEnd, session.TurnEnd{})
	last, err := s.Append(ctx, id, 0, events...)
	require.NoError(t, err)
	return 1, last
}

// 旧格式日志（有轮次、无版本记录）的任务记为失败，不调用模型，也不写入记忆。
func TestWorkerRejectsOldFormatJournal(t *testing.T) {
	for _, tc := range []struct {
		name string
		old  bool
	}{
		{"旧格式日志", true},
		{"当前格式日志", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sessions := session.NewMemoryStore()
			model := &scriptedModel{reply: func(string, string) (string, error) {
				return `{"memories":[{"kind":"fact","content":"用户住在上海","importance":0.8}]}`, nil
			}}
			m := newMemory(t, Config{Model: model, Sessions: sessions})
			ctx := WithNamespace(context.Background(), "u")
			msgs := []llm.Message{llm.UserMessage("我住在上海"), {Role: constants.RoleAssistant, Content: "好的"}}
			var from, to int64
			if tc.old {
				from, to = appendLegacyTurn(t, sessions, "s", msgs...)
			} else {
				from, to = appendTurn(t, sessions, "s", false, msgs...)
			}
			require.NoError(t, m.Enqueue(ctx, Job{Key: "s/1", Namespace: []string{"u"}, Session: "s", Scope: "0", From: from, To: to}))
			_, err := m.ProcessPending(ctx)
			if tc.old {
				require.NoError(t, err)
				j, _, jerr := m.Job(ctx, "s/1")
				require.NoError(t, jerr)
				require.Equal(t, JobFailed, j.Status, "schema 不符不重试")
				require.Equal(t, 1, j.Attempts)
				require.Contains(t, j.Error, session.ErrSessionSchema.Error())
				require.Empty(t, model.calls, "旧格式日志不抽取")
				got, rerr := m.Recall(ctx, Query{Text: "住在哪里"})
				require.NoError(t, rerr)
				require.Empty(t, got)
				return
			}
			require.NoError(t, err)
			require.NotEmpty(t, model.calls)
		})
	}
}
