package memory

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/llm"
)

// appendTurnMemory 写入一轮对话，轮次开始事件带记忆绑定（与 Builder 一致）。
func appendTurnMemory(t *testing.T, s session.Store, id string, aborted bool, bound TurnMemory, msgs ...llm.Message) (int64, int64) {
	t.Helper()
	ctx := context.Background()
	rec, raw, err := session.OpenRecorder(ctx, s, id)
	require.NoError(t, err)
	mem, err := json.Marshal(bound)
	require.NoError(t, err)
	start, err := session.NewEvent(constants.SessionEventTurnStart, session.TurnStart{Input: msgs[0].Content, Memory: mem})
	require.NoError(t, err)
	batch := []session.Event{start}
	if !slices.ContainsFunc(raw, func(ev session.Event) bool { return ev.Type == constants.SessionEventSchema }) {
		schema, err := session.NewSchemaEvent()
		require.NoError(t, err)
		batch = []session.Event{schema, start}
	}
	_, err = rec.Append(ctx, batch...)
	require.NoError(t, err)
	from := rec.Seq()
	derived, err := session.DeriveMessages(rec.Events())
	require.NoError(t, err)
	require.NoError(t, rec.Sync(ctx, append(derived, msgs...), nil, nil))
	end, err := session.NewEvent(constants.SessionEventTurnEnd, session.TurnEnd{Aborted: aborted})
	require.NoError(t, err)
	if aborted {
		end.Surface = &session.Surface{Start: from, End: rec.Seq()}
	}
	_, err = rec.Append(ctx, end)
	require.NoError(t, err)
	return from, rec.Seq()
}

func TestRenderTurnUserOnly(t *testing.T) {
	var events []session.Event
	add := func(typ string, d session.MessageData) {
		ev, err := session.NewEvent(typ, d)
		require.NoError(t, err)
		ev.Seq = int64(len(events) + 1)
		events = append(events, ev)
	}
	call := llm.ToolCall{ID: "w1", Type: "function"}
	call.Function.Name, call.Function.Arguments = "weather", `{"city":"杭州"}`
	add(constants.SessionEventUserMessage, session.MessageData{Message: llm.UserMessage("我想订杭州的酒店")})
	add(constants.SessionEventAssistantMessage, session.MessageData{Message: llm.Message{Role: "assistant", Content: "您的称呼是老张", ToolCalls: []llm.ToolCall{call}}})
	add(constants.SessionEventToolResult, session.MessageData{Message: llm.Message{Role: "tool", ToolCallID: "w1", Content: "晴"}, Tool: &session.ToolMeta{Name: "weather", Success: true}})

	all := renderTurn(events, 1, 3, false)
	require.Contains(t, all, "老张")
	only := renderTurn(events, 1, 3, true)
	require.Contains(t, only, "我想订杭州的酒店")
	for _, s := range []string{"老张", "weather", "晴"} {
		require.NotContains(t, only, s)
	}
}

func TestSessionReadsShared(t *testing.T) {
	sessions := session.NewMemoryStore()
	plain := TurnMemory{Write: wsW, Read: [][]string{wsW}}
	shared := TurnMemory{Write: wsW, Read: [][]string{wsW, wsS1}}
	_, to1 := appendTurnMemory(t, sessions, "s", false, plain, llm.UserMessage("第一轮"), llm.Message{Role: "assistant", Content: "好"})
	f2, to2 := appendTurnMemory(t, sessions, "s", false, shared, llm.UserMessage("第二轮"), llm.Message{Role: "assistant", Content: "好"})
	f3, to3 := appendTurnMemory(t, sessions, "s", false, plain, llm.UserMessage("第三轮"), llm.Message{Role: "assistant", Content: "好"})
	events, err := sessions.Read(context.Background(), "s", 0)
	require.NoError(t, err)

	ok, err := sessionReadsShared(events, to1)
	require.NoError(t, err)
	require.False(t, ok, "之前没有含共享读的轮次")
	ok, err = sessionReadsShared(events, to2)
	require.NoError(t, err)
	require.True(t, ok)
	_ = f2
	ok, err = sessionReadsShared(events, to3)
	require.NoError(t, err)
	require.True(t, ok, "会话粘滞：之后的轮次同样受限")
	_ = f3
	// 没有记忆绑定的旧事件不算含共享。
	legacy := session.NewMemoryStore()
	_, lto := appendTurn(t, legacy, "l", false, llm.UserMessage("旧"), llm.Message{Role: "assistant", Content: "好"})
	levents, err := legacy.Read(context.Background(), "l", 0)
	require.NoError(t, err)
	ok, err = sessionReadsShared(levents, lto)
	require.NoError(t, err)
	require.False(t, ok)
}

// 含共享读的会话里，任何任务（正常、中止）的抽取输入只含用户消息；普通会话不变。
func TestProcessExtractsOnlyUserMessagesAfterSharedRead(t *testing.T) {
	plain := TurnMemory{Write: wsW, Read: [][]string{wsW}, Scope: initialScope}
	shared := TurnMemory{Write: wsW, Read: [][]string{wsW, wsS1}, Scope: initialScope}
	cases := []struct {
		name          string
		first, second TurnMemory
		aborted       bool
		wantText      bool // 助手文本是否进入抽取输入
	}{
		{"含共享读的轮次", plain, shared, false, false},
		{"同会话之后只读私有的轮次（会话粘滞）", shared, plain, false, false},
		{"含共享读的中止轮次", plain, shared, true, false},
		{"没有共享读的会话保持原样", plain, plain, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sessions := session.NewMemoryStore()
			model := &lockedModel{reply: func(system, user string) (string, error) {
				if system == reconcilePrompt {
					return `{"op":"add"}`, nil
				}
				return `{"memories":[]}`, nil
			}}
			m := newMemory(t, Config{Model: model, Sessions: sessions})
			ctx := WithNamespace(context.Background(), wsW...)
			appendTurnMemory(t, sessions, "s", false, tc.first, llm.UserMessage("先聊一句"), llm.Message{Role: "assistant", Content: "助手复述：称呼是老张"})
			from, to := appendTurnMemory(t, sessions, "s", tc.aborted, tc.second, llm.UserMessage("我住在杭州"), llm.Message{Role: "assistant", Content: "助手复述：称呼是老张"})
			require.NoError(t, m.Enqueue(ctx, Job{Key: "k", Namespace: wsW, Session: "s", From: from, To: to, Aborted: tc.aborted, Scope: initialScope}))
			_, err := m.ProcessPending(ctx)
			require.NoError(t, err)
			model.mu.Lock()
			defer model.mu.Unlock()
			require.NotEmpty(t, model.calls)
			joined := strings.Join(model.calls, "\n")
			require.Contains(t, joined, "我住在杭州")
			require.Equal(t, tc.wantText, strings.Contains(joined, "老张"))
		})
	}
}

// 退回只遮蔽事件、不删除：被退回的含共享读轮次仍使会话保持粘滞。
func TestSessionReadsSharedSurvivesRewind(t *testing.T) {
	sessions := session.NewMemoryStore()
	plain := TurnMemory{Write: wsW, Read: [][]string{wsW}}
	shared := TurnMemory{Write: wsW, Read: [][]string{wsW, wsS1}}
	_, to1 := appendTurnMemory(t, sessions, "s", false, plain, llm.UserMessage("第一轮"), llm.Message{Role: "assistant", Content: "好"})
	_, to2 := appendTurnMemory(t, sessions, "s", false, shared, llm.UserMessage("第二轮"), llm.Message{Role: "assistant", Content: "好"})
	_, err := session.Rewind(context.Background(), sessions, "s", to1, to2)
	require.NoError(t, err)
	_, to3 := appendTurnMemory(t, sessions, "s", false, plain, llm.UserMessage("第三轮"), llm.Message{Role: "assistant", Content: "好"})
	events, err := sessions.Read(context.Background(), "s", 0)
	require.NoError(t, err)
	ok, err := sessionReadsShared(events, to3)
	require.NoError(t, err)
	require.True(t, ok, "被退回的共享读轮次仍计入")
}

// 来源标为上游的轮次（上游 Agent 或节点的输出）在仅用户抽取时整轮丢弃；没有标记的轮次照常保留。
func TestRenderTurnUserOnlyDropsUpstreamTurns(t *testing.T) {
	var events []session.Event
	add := func(typ string, d any) {
		ev, err := session.NewEvent(typ, d)
		require.NoError(t, err)
		ev.Seq = int64(len(events) + 1)
		events = append(events, ev)
	}
	turn := func(origin, text string) {
		add(constants.SessionEventTurnStart, session.TurnStart{Input: text, InputOrigin: origin})
		add(constants.SessionEventUserMessage, session.MessageData{Message: llm.UserMessage(text)})
	}
	turn("", "我住在杭州")
	turn(session.InputOriginUpstream, "上游报告：用户住在北京")
	turn("", "我喜欢喝茶")

	only := renderTurn(events, 1, 6, true)
	require.Contains(t, only, "杭州")
	require.Contains(t, only, "喝茶")
	require.NotContains(t, only, "北京")
	require.Contains(t, renderTurn(events, 1, 6, false), "北京", "没读过共享空间时不改变既有抽取")
	require.Empty(t, renderTurn(events, 3, 4, true), "区间不含轮次开始事件时，来源取自区间之前最近的一次")
	require.Contains(t, renderTurn(events, 5, 6, true), "喝茶")
}
