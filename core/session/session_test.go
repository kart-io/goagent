package session

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/llm"
)

func msgEvent(t *testing.T, m llm.Message) Event {
	t.Helper()
	typ := map[string]string{"user": constants.SessionEventUserMessage, "assistant": constants.SessionEventAssistantMessage, "tool": constants.SessionEventToolResult}[m.Role]
	ev, err := NewEvent(typ, MessageData{Message: m})
	require.NoError(t, err)
	return ev
}

// 写入中崩溃留下的不完整行被忽略，下次追加前截掉。
func TestFileStoreTornTail(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := NewFileStore(dir)
	require.NoError(t, err)
	_, err = s.Append(ctx, "s", 0, msgEvent(t, llm.UserMessage("一")))
	require.NoError(t, err)
	f, err := os.OpenFile(s.path("s"), os.O_APPEND|os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = f.WriteString(`[{"seq":2,"type":"user/mess`)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	fresh, err := NewFileStore(dir)
	require.NoError(t, err)
	events, err := fresh.Read(ctx, "s", 0)
	require.NoError(t, err)
	require.Len(t, events, 1)
	last, err := fresh.Append(ctx, "s", 1, msgEvent(t, llm.UserMessage("二")))
	require.NoError(t, err)
	require.EqualValues(t, 2, last)
	events, err = s.Read(ctx, "s", 0)
	require.NoError(t, err)
	require.Len(t, events, 2)

	data, err := os.ReadFile(filepath.Join(dir, digest("s")+".jsonl"))
	require.NoError(t, err)
	require.Equal(t, 3, strings.Count(string(data), "\n"), "header plus two batches; the torn line is gone")
}

// 读位置缓存之后文件被外部改写：带缓存的续读须与新实例的全量读取结果一致。
func TestFileStoreCacheSurvivesRewrite(t *testing.T) {
	cases := []struct {
		name          string
		before, after [][]string
		suffix        string
	}{
		{name: "只有文件头后追加", before: nil, after: [][]string{{"一"}}},
		{name: "末行同位同序号内容不同", before: [][]string{{"一"}, {"甲"}}, after: [][]string{{"一"}, {"乙"}, {"三"}}},
		{name: "重建为更短文件", before: [][]string{{"一"}, {"二"}, {"三"}}, after: [][]string{{"一"}}},
		{name: "多批合并为一行", before: [][]string{{"一"}, {"二"}, {"三"}}, after: [][]string{{"一", "二", "三"}, {"四"}}},
		{name: "末尾出现半行", before: [][]string{{"一"}, {"二"}}, after: [][]string{{"一"}, {"二"}}, suffix: `[{"seq":3,"ty`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			dir := t.TempDir()
			s, err := NewFileStore(dir)
			require.NoError(t, err)
			writeLog(t, s.path("s"), tc.before, "")
			events, err := s.Read(ctx, "s", 0)
			require.NoError(t, err)
			seen := int64(len(events))

			writeLog(t, s.path("s"), tc.after, tc.suffix)
			fresh, err := NewFileStore(dir)
			require.NoError(t, err)
			got, err := s.Read(ctx, "s", seen)
			require.NoError(t, err)
			want, err := fresh.Read(ctx, "s", seen)
			require.NoError(t, err)
			if len(want) == 0 {
				require.Empty(t, got)
			} else {
				require.Equal(t, want, got)
			}
			total := int64(0)
			for _, b := range tc.after {
				total += int64(len(b))
			}
			last, err := s.Append(ctx, "s", total, msgEvent(t, llm.UserMessage("新")))
			require.NoError(t, err)
			require.Equal(t, total+1, last)
		})
	}
}

// 读过一次后，从缓存末事件的前一个序号续读只解码末批：更早的行即使已损坏也不影响；
// 需要末批之前的事件时仍整段读取。
func TestFileStoreReadsLastBatchFromCache(t *testing.T) {
	cases := []struct {
		name    string
		batches [][]string
		after   int64
		want    []int64
		wantErr bool
	}{
		{name: "末批单事件", batches: [][]string{{"一"}, {"二"}, {"三"}}, after: 2, want: []int64{3}},
		{name: "末批多事件", batches: [][]string{{"一"}, {"二", "三"}}, after: 2, want: []int64{3}},
		{name: "需要更早的批", batches: [][]string{{"一"}, {"二"}, {"三"}}, after: 1, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s, err := NewFileStore(t.TempDir())
			require.NoError(t, err)
			writeLog(t, s.path("s"), tc.batches, "")
			_, err = s.Read(ctx, "s", 0)
			require.NoError(t, err)

			// 原位把第一批的序号改成非法 JSON，长度不变，末行与缓存的偏移仍对得上。
			data, err := os.ReadFile(s.path("s"))
			require.NoError(t, err)
			data = bytes.Replace(data, []byte(`"seq":1,`), []byte(`"seq":x,`), 1)
			require.NoError(t, os.WriteFile(s.path("s"), data, 0o600))

			events, err := s.Read(ctx, "s", tc.after)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			var seqs []int64
			for _, e := range events {
				seqs = append(seqs, e.Seq)
			}
			require.Equal(t, tc.want, seqs)
		})
	}
}

// writeLog 按批写出会话文件，每批一行、序号从 1 连续编号，suffix 原样追加在末尾。
func writeLog(t *testing.T, path string, batches [][]string, suffix string) {
	t.Helper()
	header, err := json.Marshal(fileHeader{Session: "s", Version: fileVersion})
	require.NoError(t, err)
	var buf bytes.Buffer
	buf.Write(append(header, '\n'))
	seq := int64(0)
	for _, texts := range batches {
		batch := make([]Event, len(texts))
		for i, text := range texts {
			seq++
			batch[i] = msgEvent(t, llm.UserMessage(text))
			batch[i].Seq = seq
		}
		line, err := json.Marshal(batch)
		require.NoError(t, err)
		buf.Write(append(line, '\n'))
	}
	buf.WriteString(suffix)
	require.NoError(t, os.WriteFile(path, buf.Bytes(), 0o600))
}

func TestDerive(t *testing.T) {
	ctx := context.Background()
	s := NewMemoryStore()
	r, _, err := OpenRecorder(ctx, s, "s")
	require.NoError(t, err)
	call := llm.ToolCall{ID: "c1", Type: "function"}
	call.Function.Name, call.Function.Arguments = "lookup", `{"q":"x"}`
	convo := []llm.Message{
		llm.UserMessage("问题"), {Role: "assistant", ToolCalls: []llm.ToolCall{call}}, {Role: "tool", ToolCallID: "c1", Content: "结果"},
	}
	require.NoError(t, r.Sync(ctx, convo, map[string]ToolMeta{"c1": {Name: "lookup", Success: true}}, nil))
	require.EqualValues(t, 3, r.Seq())
	require.NoError(t, r.Sync(ctx, convo, nil, nil), "an unchanged conversation appends nothing")
	require.EqualValues(t, 3, r.Seq())

	// 压缩：前两条替换为一条摘要，之后追加新消息。
	compacted := []llm.Message{llm.UserMessage("[摘要] 查过 x"), convo[2], {Role: "assistant", Content: "答"}}
	require.NoError(t, r.Sync(ctx, compacted, nil, nil))
	events, err := s.Read(ctx, "s", 0)
	require.NoError(t, err)
	require.Equal(t, constants.SessionEventHistoryRewrite, events[3].Type)
	require.Equal(t, &Surface{Start: 1, End: 3}, events[3].Surface)
	got, err := DeriveMessages(events)
	require.NoError(t, err)
	require.Equal(t, compacted, got)

	// 改写落在上次改写的中间时，从那次改写开始整体替换。
	again := []llm.Message{compacted[0], {Role: "tool", ToolCallID: "c1", Content: "截断的结果"}, compacted[2]}
	require.NoError(t, r.Sync(ctx, again, nil, nil))
	events, _ = s.Read(ctx, "s", 0)
	got, _ = DeriveMessages(events)
	require.Equal(t, again, got)
	require.Equal(t, &Surface{Start: 4, End: 5}, events[len(events)-1].Surface)

	// 退回到第 5 个事件之后：最后一次改写被遮蔽。
	_, err = Rewind(ctx, s, "s", 5, 5)
	require.ErrorContains(t, err, "须在")
	_, err = Rewind(ctx, s, "s", 3, 5)
	require.ErrorIs(t, err, ErrSessionConflict, "a stale view cannot rewind")
	_, err = Rewind(ctx, s, "s", 5, LastSeq(events))
	require.NoError(t, err)
	events, _ = s.Read(ctx, "s", 0)
	got, _ = DeriveMessages(events)
	require.Equal(t, compacted, got)
}

func TestRecorderToleratesSnapshots(t *testing.T) {
	ctx := context.Background()
	s := NewMemoryStore()
	r, _, err := OpenRecorder(ctx, s, "s")
	require.NoError(t, err)
	require.NoError(t, r.Sync(ctx, []llm.Message{llm.UserMessage("一")}, nil, nil))
	ds := DurableStore(s, "s")
	require.NoError(t, ds.Save(ctx, "op", &durable.Snapshot{Version: "v", RunID: "op"}))
	require.NoError(t, r.Sync(ctx, []llm.Message{llm.UserMessage("一"), {Role: "assistant", Content: "二"}}, nil, nil), "durable snapshots in between are skipped")
	snap, err := ds.Load(ctx, "op")
	require.NoError(t, err)
	require.Equal(t, "v", snap.Version)

	other, _, err := OpenRecorder(ctx, s, "s")
	require.NoError(t, err)
	require.NoError(t, other.Sync(ctx, []llm.Message{llm.UserMessage("一"), {Role: "assistant", Content: "二"}, llm.UserMessage("他人")}, nil, nil))
	err = r.Sync(ctx, []llm.Message{llm.UserMessage("一"), {Role: "assistant", Content: "二"}, llm.UserMessage("我")}, nil, nil)
	require.ErrorIs(t, err, ErrSessionConflict, "messages from another writer are a conflict")
	_, err = ds.Load(ctx, "missing")
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestExport(t *testing.T) {
	ctx := context.Background()
	s := NewMemoryStore()
	r, _, err := OpenRecorder(ctx, s, "s")
	require.NoError(t, err)
	require.NoError(t, r.SyncSystem(ctx, "你是助手"))
	require.NoError(t, r.SyncTools(ctx, []ToolDefinition{{Name: "lookup", Description: "查询", Parameters: json.RawMessage(`{"type":"object"}`)}}))
	c1 := llm.ToolCall{ID: "c1", Type: "function"}
	c1.Function.Name, c1.Function.Arguments = "lookup", `{"q":"a"}`
	c2 := llm.ToolCall{ID: "c2", Type: "function"}
	c2.Function.Name, c2.Function.Arguments = "lookup", `{"q":"b"}`
	convo := []llm.Message{
		llm.UserMessage("查 a 和 b"),
		{Role: "assistant", ToolCalls: []llm.ToolCall{c1, c2}},
		{Role: "tool", ToolCallID: "c1", Content: "A"},
		{Role: "tool", ToolCallID: "c2", Content: "not found"},
		llm.UserMessage("顺便说明来源"),
		{Role: "assistant", Content: "a 是 A，b 没查到"},
	}
	require.NoError(t, r.Sync(ctx, convo, map[string]ToolMeta{"c1": {Name: "lookup", Success: true}, "c2": {Name: "lookup"}}, nil))
	end, err := NewEvent(constants.SessionEventTurnEnd, TurnEnd{Answer: "a 是 A，b 没查到"})
	require.NoError(t, err)
	_, err = r.Append(ctx, end)
	require.NoError(t, err)

	events, err := s.Read(ctx, "s", 0)
	require.NoError(t, err)
	traj, err := BuildTrajectory(events)
	require.NoError(t, err)
	require.Equal(t, 1, traj.Turns)
	require.Equal(t, []ToolStat{{Name: "lookup", Calls: 2, Failures: 1}}, traj.Stats)

	var openai bytes.Buffer
	require.NoError(t, traj.WriteOpenAI(&openai))
	var line struct {
		Messages []map[string]any `json:"messages"`
		Tools    []map[string]any `json:"tools"`
	}
	require.NoError(t, json.Unmarshal(openai.Bytes(), &line))
	require.Equal(t, "system", line.Messages[0]["role"])
	require.Len(t, line.Messages, 7)
	require.Equal(t, "c2", line.Messages[4]["tool_call_id"])
	require.Equal(t, "function", line.Tools[0]["type"])
	require.Equal(t, "lookup", line.Tools[0]["function"].(map[string]any)["name"])

	var sharegpt bytes.Buffer
	require.NoError(t, traj.WriteShareGPT(&sharegpt))
	var sg struct {
		Conversations []shareGPTTurn `json:"conversations"`
		System        string         `json:"system"`
		Tools         string         `json:"tools"`
	}
	require.NoError(t, json.Unmarshal(sharegpt.Bytes(), &sg))
	require.Equal(t, "你是助手", sg.System)
	var from []string
	for _, c := range sg.Conversations {
		from = append(from, c.From)
	}
	require.Equal(t, []string{"human", "function_call", "observation", "gpt"}, from, "user and model sides alternate")
	var calls []map[string]any
	require.NoError(t, json.Unmarshal([]byte(sg.Conversations[1].Value), &calls))
	require.Equal(t, "lookup", calls[1]["name"])
	require.Equal(t, map[string]any{"q": "b"}, calls[1]["arguments"])
	require.Contains(t, sg.Conversations[2].Value, "顺便说明来源", "input steered after tool results is merged into the observation")
	var defs []ToolDefinition
	require.NoError(t, json.Unmarshal([]byte(sg.Tools), &defs))
	require.Equal(t, "lookup", defs[0].Name)

	empty := &Trajectory{Messages: []llm.Message{{Role: "assistant", Content: "x"}}}
	require.Error(t, empty.WriteShareGPT(&bytes.Buffer{}))
}

func TestLastStateSkipsUndoneTurns(t *testing.T) {
	end := func(seq int64, state string, aborted bool, surface *Surface) Event {
		d := TurnEnd{Aborted: aborted}
		if state != "" {
			d.State = json.RawMessage(state)
		}
		ev, err := NewEvent(constants.SessionEventTurnEnd, d)
		require.NoError(t, err)
		ev.Seq, ev.Surface = seq, surface
		return ev
	}
	rewind := Event{Seq: 4, Type: constants.SessionEventRewind, Surface: &Surface{Start: 2, End: 3}}
	tests := []struct {
		name   string
		events []Event
		state  string
		seq    int64
	}{
		{"没有状态", []Event{end(1, "", false, nil)}, "", 0},
		{"取最后一条", []Event{end(1, `{"n":1}`, false, nil), end(2, "", false, nil), end(3, `{"n":3}`, false, nil)}, `{"n":3}`, 3},
		{"退回撤销后续轮次", []Event{end(1, `{"n":1}`, false, nil), end(3, `{"n":3}`, false, nil), rewind}, `{"n":1}`, 1},
		{"中止的轮次不带状态", []Event{end(1, `{"n":1}`, false, nil), end(2, `{"n":2}`, true, &Surface{Start: 2, End: 2})}, `{"n":1}`, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			state, seq, err := LastState(tt.events)
			require.NoError(t, err)
			require.Equal(t, tt.state, string(state))
			require.Equal(t, tt.seq, seq)
		})
	}
}

// 退回恢复的是退回位置当时的视图：退回到更早一次退回之前时，那次退回遮蔽的消息重新可见；被退回的轮次不计入导出。
// 每轮是一条用户消息加一个 turn/end，rewind 的参数是事件序号。
func TestRewindRestoresViewAtTarget(t *testing.T) {
	tests := []struct {
		name  string
		steps func(add func(int), rewind func(to int64))
		msgs  []string
		turns int
	}{
		{"单次退回", func(add func(int), rewind func(int64)) { add(2); rewind(2) }, []string{"m1"}, 1},
		{
			"退回到上次退回之前", func(add func(int), rewind func(int64)) { add(5); rewind(4); add(2); rewind(10) },
			[]string{"m1", "m2", "m3", "m4", "m5"},
			5,
		},
		{
			"退回到上次退回之后", func(add func(int), rewind func(int64)) { add(3); rewind(2); add(2); rewind(9) },
			[]string{"m1", "m4"},
			2,
		},
		{"连续退回", func(add func(int), rewind func(int64)) { add(3); rewind(4); rewind(2) }, []string{"m1"}, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			s := NewMemoryStore()
			var last int64
			n := 0
			appendEvent := func(ev Event) {
				var err error
				last, err = s.Append(ctx, "s", last, ev)
				require.NoError(t, err)
			}
			add := func(count int) {
				for range count {
					n++
					appendEvent(msgEvent(t, llm.UserMessage("m"+strconv.Itoa(n))))
					end, err := NewEvent(constants.SessionEventTurnEnd, TurnEnd{})
					require.NoError(t, err)
					appendEvent(end)
				}
			}
			rewind := func(to int64) {
				var err error
				last, err = Rewind(ctx, s, "s", to, last)
				require.NoError(t, err)
			}
			tt.steps(add, rewind)
			events, err := s.Read(ctx, "s", 0)
			require.NoError(t, err)
			traj, err := BuildTrajectory(events)
			require.NoError(t, err)
			var got []string
			for _, m := range traj.Messages {
				got = append(got, m.Content)
			}
			require.Equal(t, tt.msgs, got)
			require.Equal(t, tt.turns, traj.Turns)
		})
	}
}

// 被改写掉的原文可取回；改写带入的未改动消息仍可见，不算被改写掉；退回撤销改写后原文重新可见，不再算被改写掉。
func TestArchived(t *testing.T) {
	tests := []struct {
		name   string
		rewind bool
		want   []string
	}{
		{"压缩后可取回原文", false, []string{"m1", "a1"}},
		{"退回撤销压缩", true, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			s := NewMemoryStore()
			rec, _, err := OpenRecorder(ctx, s, "s")
			require.NoError(t, err)
			original := []llm.Message{llm.UserMessage("m1"), {Role: "assistant", Content: "a1"}, llm.UserMessage("m2")}
			require.NoError(t, rec.Sync(ctx, original, nil, nil))
			before := rec.Seq()
			require.NoError(t, rec.Sync(ctx, []llm.Message{llm.UserMessage("摘要"), llm.UserMessage("m2")}, nil, nil))
			if tt.rewind {
				_, err = Rewind(ctx, s, "s", before, rec.Seq())
				require.NoError(t, err)
			}
			events, err := s.Read(ctx, "s", 0)
			require.NoError(t, err)
			archived, err := Archived(events)
			require.NoError(t, err)
			var got []string
			for _, e := range archived {
				got = append(got, e.Message.Content)
			}
			require.Equal(t, tt.want, got)
		})
	}
}

// 日志里的消息经过 JSON 编码，非法 UTF-8 已被替换；未改动的会话不应因此被判成改写。
func TestSyncInvalidUTF8IsNotARewrite(t *testing.T) {
	ctx := context.Background()
	call := llm.ToolCall{ID: "c1", Type: "function"}
	call.Function.Name, call.Function.Arguments = "lookup", "{\"q\":\"\xe4\xb8\"}"
	convo := []llm.Message{
		llm.UserMessage("截断\xe4\xb8"),
		{Role: "assistant", ReasoningContent: "\xff", ToolCalls: []llm.ToolCall{call}},
		{Role: "tool", ToolCallID: "c1", Content: "二进制\xff\xfe输出"},
	}
	for name, open := range map[string]func(Store) *Recorder{
		"同一 Recorder": nil,
		"重新打开": func(s Store) *Recorder {
			r, _, err := OpenRecorder(ctx, s, "s")
			require.NoError(t, err)
			return r
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := NewMemoryStore()
			r, _, err := OpenRecorder(ctx, s, "s")
			require.NoError(t, err)
			require.NoError(t, r.Sync(ctx, convo, nil, nil))
			seq := r.Seq()
			if open != nil {
				r = open(s)
			}
			require.NoError(t, r.Sync(ctx, convo, nil, nil))
			require.Equal(t, seq, r.Seq(), "未改动的会话不追加事件")
			ok, err := r.Replayed(0, convo)
			require.NoError(t, err)
			require.True(t, ok)

			changed := slices.Clone(convo)
			changed[2].Content = "二进制\xff输出"
			require.NoError(t, r.Sync(ctx, changed, nil, nil))
			require.Greater(t, r.Seq(), seq, "真实改动仍记为改写")
		})
	}
}

// 改写时一并出现的新消息有自己的事件：再次被改写后仍可取回，每次派生结果都与写入的对话一致。
func TestSyncRecordsNewMessagesBesideRewrite(t *testing.T) {
	summary := func(text string) llm.Message { return kindMsg(text, llm.KindSummary) }
	user, asst := llm.UserMessage, llm.AssistantMessage
	tests := []struct {
		name  string
		syncs [][]llm.Message
		want  []string
	}{
		{"摘要后有新消息", [][]llm.Message{{user("甲"), asst("乙")}, {summary("摘要一"), user("丙")}, {summary("摘要二")}}, []string{"甲", "乙", "丙"}},
		{"保留的消息后有新消息", [][]llm.Message{{user("甲"), asst("乙")}, {summary("摘要一"), asst("乙"), user("丙")}, {summary("摘要二")}}, []string{"甲", "乙", "丙"}},
		{"摘要没有标识", [][]llm.Message{{user("甲")}, {user("摘要一"), user("丙")}, {user("摘要二")}}, []string{"甲", "丙"}},
		{"末条改写后有新消息", [][]llm.Message{{user("甲"), asst("乙")}, {user("甲"), asst("乙（截断）"), user("丙")}, {summary("摘要")}}, []string{"甲", "乙", "丙"}},
		{"全部删除", [][]llm.Message{{user("甲")}, {}}, []string{"甲"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			r, _, err := OpenRecorder(ctx, NewMemoryStore(), "s")
			require.NoError(t, err)
			for _, messages := range tt.syncs {
				require.NoError(t, r.Sync(ctx, messages, nil, nil))
				got, err := DeriveMessages(r.Events())
				require.NoError(t, err)
				require.Len(t, got, len(messages))
				for i := range got {
					require.True(t, sameMessage(got[i], messages[i]))
				}
			}
			archived, err := Archived(r.Events())
			require.NoError(t, err)
			var texts []string
			for _, e := range archived {
				texts = append(texts, e.Message.Content)
			}
			require.Equal(t, tt.want, texts)
		})
	}
}
