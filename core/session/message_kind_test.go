package session

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/llm"
)

func kindMsg(text string, k llm.Kind) llm.Message {
	m := llm.UserMessage(text)
	m.Kind = k
	return m
}

func kindsOf(entries []Entry) []llm.Kind {
	out := make([]llm.Kind, len(entries))
	for i, e := range entries {
		out[i] = e.Message.Kind
	}
	return out
}

var kindStores = map[string]func(t *testing.T) Store{
	"Memory": func(*testing.T) Store { return NewMemoryStore() },
	"File": func(t *testing.T) Store {
		fs, err := NewFileStore(t.TempDir())
		require.NoError(t, err)
		return fs
	},
}

func TestMessageKindSurvivesReopen(t *testing.T) {
	tests := []struct {
		name         string
		first        []llm.Message
		second       []llm.Message // 非空时再 Sync 一次，触发 history/rewrite
		wantDerived  []llm.Kind
		wantArchived []llm.Kind
	}{
		{
			name:        "直接写入的消息保留 Kind",
			first:       []llm.Message{kindMsg("目标", llm.KindAnchor), kindMsg("摘要", llm.KindSummary), kindMsg("问", llm.KindNone)},
			wantDerived: []llm.Kind{llm.KindAnchor, llm.KindSummary, llm.KindNone},
		},
		{
			name:         "改写数据内的消息与被归档的原文都保留 Kind",
			first:        []llm.Message{kindMsg("目标", llm.KindAnchor), kindMsg("旧一", llm.KindSummary), kindMsg("旧二", llm.KindNone)},
			second:       []llm.Message{kindMsg("目标", llm.KindAnchor), kindMsg("新摘要", llm.KindSummary)},
			wantDerived:  []llm.Kind{llm.KindAnchor, llm.KindSummary},
			wantArchived: []llm.Kind{llm.KindSummary, llm.KindNone},
		},
	}
	for storeName, newStore := range kindStores {
		for _, tt := range tests {
			t.Run(storeName+"/"+tt.name, func(t *testing.T) {
				ctx := context.Background()
				store := newStore(t)
				rec, _, err := OpenRecorder(ctx, store, "s")
				require.NoError(t, err)
				require.NoError(t, rec.Sync(ctx, tt.first, nil, nil))
				if tt.second != nil {
					require.NoError(t, rec.Sync(ctx, tt.second, nil, nil))
				}

				reopened, _, err := OpenRecorder(ctx, store, "s")
				require.NoError(t, err)
				derived, err := Derive(reopened.Events())
				require.NoError(t, err)
				require.Equal(t, tt.wantDerived, kindsOf(derived))
				archived, err := Archived(reopened.Events())
				require.NoError(t, err)
				if tt.wantArchived == nil {
					require.Empty(t, archived)
				} else {
					require.Equal(t, tt.wantArchived, kindsOf(archived))
				}
			})
		}
	}
}

func TestSyncRewritesWhenOnlyKindChanges(t *testing.T) {
	tests := []struct {
		name        string
		from, to    llm.Kind
		wantRewrite bool
	}{
		{"普通变为摘要", llm.KindNone, llm.KindSummary, true},
		{"摘要变为锚点", llm.KindSummary, llm.KindAnchor, true},
		{"Kind 不变不重写", llm.KindSummary, llm.KindSummary, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			rec, _, err := OpenRecorder(ctx, NewMemoryStore(), "s")
			require.NoError(t, err)
			require.NoError(t, rec.Sync(ctx, []llm.Message{kindMsg("同一内容", tt.from)}, nil, nil))
			before := rec.Seq()
			require.NoError(t, rec.Sync(ctx, []llm.Message{kindMsg("同一内容", tt.to)}, nil, nil))
			require.Equal(t, tt.wantRewrite, rec.Seq() > before)
			derived, err := Derive(rec.Events())
			require.NoError(t, err)
			require.Equal(t, []llm.Kind{tt.to}, kindsOf(derived))
		})
	}
}

// 判重经 JSON 序列化，Kind 不可见；固定这一现状：仅 Kind 不同的原文不再归档。
func TestArchivedTreatsKindOnlyDifferenceAsSameMessage(t *testing.T) {
	ctx := context.Background()
	rec, _, err := OpenRecorder(ctx, NewMemoryStore(), "s")
	require.NoError(t, err)
	require.NoError(t, rec.Sync(ctx, []llm.Message{kindMsg("同一内容", llm.KindNone)}, nil, nil))
	require.NoError(t, rec.Sync(ctx, []llm.Message{kindMsg("同一内容", llm.KindSummary)}, nil, nil))
	archived, err := Archived(rec.Events())
	require.NoError(t, err)
	require.Empty(t, archived)
}
