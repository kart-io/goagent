package session

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/llm"
)

// incrementalRig 驱动同一个 Recorder 执行一串操作，并与对同一 Store 重新打开的 Recorder 对照。
type incrementalRig struct {
	t         *testing.T
	ctx       context.Context
	store     Store
	live      *Recorder
	turnStart int64
	lagsSeq   bool
}

// conv 把 "u:问" / "a:答" 形式的简写还原为消息。
func conv(items ...string) []llm.Message {
	msgs := make([]llm.Message, 0, len(items))
	for _, it := range items {
		role, text, _ := strings.Cut(it, ":")
		if role == "u" {
			msgs = append(msgs, llm.UserMessage(text))
		} else {
			msgs = append(msgs, llm.AssistantMessage(text))
		}
	}
	return msgs
}

func (g *incrementalRig) appendEvent(typ string, data any, surface *Surface) {
	g.t.Helper()
	ev, err := NewEvent(typ, data)
	require.NoError(g.t, err)
	ev.Surface = surface
	_, err = g.live.Append(g.ctx, ev)
	require.NoError(g.t, err)
}

type incrementalStep struct {
	name string
	do   func(g *incrementalRig)
}

func syncStep(items ...string) incrementalStep {
	return incrementalStep{"Sync " + strings.Join(items, ","), func(g *incrementalRig) {
		g.t.Helper()
		require.NoError(g.t, g.live.Sync(g.ctx, conv(items...), nil, nil))
	}}
}

var (
	beginTurnStep = incrementalStep{"开始轮次", func(g *incrementalRig) {
		g.turnStart = g.live.Seq() + 1
		g.appendEvent(constants.SessionEventTurnStart, TurnStart{Input: "x", ExecutionKey: "k"}, nil)
	}}
	endTurnStep = incrementalStep{"正常结束轮次", func(g *incrementalRig) {
		g.appendEvent(constants.SessionEventTurnEnd, TurnEnd{}, nil)
	}}
	abortTurnStep = incrementalStep{"中止轮次", func(g *incrementalRig) {
		g.appendEvent(constants.SessionEventTurnEnd, TurnEnd{Aborted: true}, &Surface{Start: g.turnStart, End: g.live.Seq()})
	}}
	snapshotStep = incrementalStep{"其他写入者追加快照", func(g *incrementalRig) {
		require.NoError(g.t, DurableStore(g.store, "s").Save(g.ctx, "op", &durable.Snapshot{Version: "v", RunID: "op"}))
		g.lagsSeq = true
	}}
)

// rewindStep 在同一个 Recorder 上追加退回事件，语义与 Rewind 写出的事件一致。
func rewindStep(to int64) incrementalStep {
	return incrementalStep{"退回到 " + strconv.FormatInt(to, 10), func(g *incrementalRig) {
		g.appendEvent(constants.SessionEventRewind, struct {
			To int64 `json:"to"`
		}{to}, &Surface{Start: to + 1, End: g.live.Seq()})
	}}
}

// 增量维护的派生缓存不能偏离全量重放：任一操作序列之后，同一个 Recorder 看到的历史、序号与
// 后续 Sync 的差异计算，都要与对同一 Store 重新打开的 Recorder 一致。
func TestRecorderIncrementalViewMatchesReopen(t *testing.T) {
	tests := []struct {
		name  string
		steps []incrementalStep
		want  []string
	}{
		{
			name:  "多轮追加",
			steps: []incrementalStep{syncStep("u:1"), syncStep("u:1", "a:1"), syncStep("u:1", "a:1", "u:2")},
			want:  []string{"1", "1", "2"},
		},
		{
			name: "改写中间消息后继续追加并再次改写落在改写事件内部",
			steps: []incrementalStep{
				syncStep("u:1", "a:1", "u:2", "a:2"),
				syncStep("u:1", "a:x", "u:2", "a:2"),
				syncStep("u:1", "a:x", "u:2", "a:2", "u:3"),
				syncStep("u:1", "a:x", "u:y", "a:2", "u:3"),
			},
			want: []string{"1", "x", "y", "2", "3"},
		},
		{
			name: "退回后继续追加",
			steps: []incrementalStep{
				syncStep("u:1", "a:1"), syncStep("u:1", "a:1", "u:2", "a:2"),
				rewindStep(2), syncStep("u:1", "a:1", "u:3"),
			},
			want: []string{"1", "1", "3"},
		},
		{
			name: "退回到改写之前使被改写的原文重新可见",
			steps: []incrementalStep{
				syncStep("u:1", "a:1", "u:2"), syncStep("u:1", "a:x", "u:2"),
				rewindStep(3), syncStep("u:1", "a:1", "u:2", "a:2"),
			},
			want: []string{"1", "1", "2", "2"},
		},
		{
			name: "中止轮次后继续追加",
			steps: []incrementalStep{
				beginTurnStep, syncStep("u:1", "a:1"), endTurnStep,
				beginTurnStep, syncStep("u:1", "a:1", "u:2"), abortTurnStep,
				syncStep("u:1", "a:1", "u:3"),
			},
			want: []string{"1", "1", "3"},
		},
		{
			name: "中止的轮次内含改写",
			steps: []incrementalStep{
				beginTurnStep, syncStep("u:1", "a:1", "u:2"), endTurnStep,
				beginTurnStep, syncStep("u:1", "a:x", "u:2"), abortTurnStep,
				syncStep("u:1", "a:1", "u:2", "a:2"),
			},
			want: []string{"1", "1", "2", "2"},
		},
		{
			name: "快照夹在改写、退回与中止之间",
			steps: []incrementalStep{
				syncStep("u:1", "a:1", "u:2"), snapshotStep, syncStep("u:1", "a:x", "u:2"),
				snapshotStep, rewindStep(3), beginTurnStep, syncStep("u:1", "a:1", "u:2", "a:2"),
				abortTurnStep, syncStep("u:1", "a:1", "u:2", "u:3"),
			},
			want: []string{"1", "1", "2", "3"},
		},
	}
	stores := map[string]func(*testing.T) Store{
		"内存": func(*testing.T) Store { return NewMemoryStore() },
		"文件": func(t *testing.T) Store {
			s, err := NewFileStore(t.TempDir())
			require.NoError(t, err)
			return s
		},
	}
	for storeName, newStore := range stores {
		for _, tt := range tests {
			t.Run(storeName+"/"+tt.name, func(t *testing.T) {
				ctx := context.Background()
				store := newStore(t)
				live, _, err := OpenRecorder(ctx, store, "s")
				require.NoError(t, err)
				g := &incrementalRig{t: t, ctx: ctx, store: store, live: live}
				var contents []string
				for _, step := range tt.steps {
					g.lagsSeq = false
					step.do(g)

					events, err := store.Read(ctx, "s", 0)
					require.NoError(t, err)
					replayed, err := DeriveMessages(events)
					require.NoError(t, err)
					reopened, _, err := OpenRecorder(ctx, store, "s")
					require.NoError(t, err)

					liveMsgs, err := DeriveMessages(live.Events())
					require.NoError(t, err)
					reopenedMsgs, err := DeriveMessages(reopened.Events())
					require.NoError(t, err)
					require.Equal(t, replayed, liveMsgs, step.name)
					require.Equal(t, replayed, reopenedMsgs, step.name)
					require.Equal(t, LastSeq(events), reopened.Seq(), step.name)
					if !g.lagsSeq {
						require.Equal(t, reopened.Seq(), live.Seq(), step.name)
					}

					// 缓存若与日志脱节，Sync 会把当前历史当作变更再写一次。
					before := live.Seq()
					require.NoError(t, live.Sync(ctx, replayed, nil, nil), step.name)
					require.Equal(t, before, live.Seq(), "%s：同一历史不应追加事件", step.name)
					for label, r := range map[string]*Recorder{"live": live, "reopened": reopened} {
						ok, err := r.Replayed(0, replayed)
						require.NoError(t, err)
						require.True(t, ok, "%s %s", step.name, label)
					}

					contents = contents[:0]
					for _, m := range replayed {
						contents = append(contents, m.Content)
					}
				}
				require.Equal(t, tt.want, contents)
			})
		}
	}
}
