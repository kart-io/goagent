package memory

import (
	"bytes"
	"context"
	"encoding/gob"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/session"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
)

// day 是 2026 年 3 月第 n 天的零点（UTC），可再加时分。
func day(n int, hm ...int) time.Time {
	h, m := 0, 0
	if len(hm) == 2 {
		h, m = hm[0], hm[1]
	}
	return time.Date(2026, 3, n, h, m, 0, 0, time.UTC)
}

func endOfDay(n int) time.Time { return day(n + 1).Add(-time.Nanosecond) }

func recalledIDs(t *testing.T, m *Memory, ctx context.Context, q Query) []string {
	t.Helper()
	got, err := m.Recall(ctx, q)
	require.NoError(t, err)
	ids := make([]string, len(got))
	for i, r := range got {
		ids[i] = r.ID
	}
	slices.Sort(ids)
	return ids
}

// Occurred 为零时按类型从 ValidFrom 回落；存下来的非零区间原样使用，不再看类型。
func TestOccurredFallback(t *testing.T) {
	at := day(5)
	cases := []struct {
		name string
		r    Record
		want Interval
	}{
		{"fact 回落为持续至今", Record{Kind: KindFact, ValidFrom: at}, Interval{From: at}},
		{"skill 回落为持续至今", Record{Kind: KindSkill, ValidFrom: at}, Interval{From: at}},
		{"episode 回落为时间点", Record{Kind: KindEpisode, ValidFrom: at}, Interval{From: at, To: at}},
		{"reflection 回落为时间点", Record{Kind: KindReflection, ValidFrom: at}, Interval{From: at, To: at}},
		{"没有终点的 episode 原样返回", Record{Kind: KindEpisode, ValidFrom: at, Occurred: Interval{From: day(1)}}, Interval{From: day(1)}},
		{"时间点的 fact 原样返回", Record{Kind: KindFact, ValidFrom: at, Occurred: Interval{From: day(1), To: day(1)}}, Interval{From: day(1), To: day(1)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, tc.r.occurred())
		})
	}
}

func TestOngoingCoversEveryKind(t *testing.T) {
	require.Len(t, ongoing, len(kinds))
	for _, k := range kinds {
		require.Contains(t, ongoing, k)
	}
}

// Remember 与 Patch.Occurred 把只有起点的区间按类型补全；Patch.Occurred 不动 ContentRev，其他字段的修改不动 Occurred。
func TestOccurredNormalizedOnWrite(t *testing.T) {
	ctx := WithNamespace(context.Background(), "u")
	for _, k := range kinds {
		t.Run(string(k), func(t *testing.T) {
			m := newMemory(t, Config{})
			want := func(from time.Time) Interval {
				if ongoing[k] {
					return Interval{From: from}
				}
				return Interval{From: from, To: from}
			}
			in := Record{Kind: k, Content: "内容", Importance: 0.5, Occurred: Interval{From: day(1)}}
			if k == KindObservation {
				basis, err := m.Remember(ctx, Record{Content: "依据", Importance: 0.5})
				require.NoError(t, err)
				in.Evidence = []Evidence{{Ref: refOf(basis), Polarity: Supports}}
			}
			r, err := m.Remember(ctx, in)
			require.NoError(t, err)
			require.Equal(t, want(day(1)), r.Occurred)

			importance := 0.9
			r2, err := m.Update(ctx, r.ID, r.Revision, Patch{Importance: &importance})
			require.NoError(t, err)
			require.Equal(t, r.Occurred, r2.Occurred, "改别的字段时事件时间不变")

			r3, err := m.Update(ctx, r.ID, r2.Revision, Patch{Occurred: &Interval{From: day(2)}})
			require.NoError(t, err)
			require.Equal(t, want(day(2)), r3.Occurred)
			require.Equal(t, r2.Revision+1, r3.Revision)
			require.Equal(t, r.ContentRev, r3.ContentRev, "改事件时间不算改正文")

			span := Interval{From: day(3), To: endOfDay(4)}
			r4, err := m.Update(ctx, r.ID, r3.Revision, Patch{Occurred: &span})
			require.NoError(t, err)
			require.Equal(t, span, r4.Occurred, "完整区间原样保存")

			r5, err := m.Update(ctx, r.ID, r4.Revision, Patch{Occurred: &Interval{}})
			require.NoError(t, err)
			require.True(t, r5.Occurred.IsZero(), "零值清除事件时间")
			got, err := m.Get(ctx, r.ID)
			require.NoError(t, err)
			require.Equal(t, r5, got)
		})
	}
}

func TestOccurredRejectsInvalidInterval(t *testing.T) {
	ctx := WithNamespace(context.Background(), "u")
	cases := []struct {
		name string
		iv   Interval
	}{
		{"只有终点", Interval{To: day(2)}},
		{"终点早于起点", Interval{From: day(2), To: day(1)}},
		{"年份超过四位", Interval{From: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)}},
		{"终点年份超过四位", Interval{From: day(1), To: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)}},
		{"公元前", Interval{From: time.Date(0, 6, 1, 0, 0, 0, 0, time.UTC), To: day(1)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := newMemory(t, Config{})
			_, err := m.Remember(ctx, Record{ID: "bad", Content: "内容", Importance: 0.5, Occurred: tc.iv})
			require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidInput), "Remember：%v", err)
			_, err = m.Get(ctx, "bad")
			require.True(t, agentErrors.IsKind(err, agentErrors.KindNotFound), "拒绝时不写入：%v", err)

			ok, err := m.Remember(ctx, Record{Content: "内容", Importance: 0.5, Occurred: Interval{From: day(1), To: day(1)}})
			require.NoError(t, err)
			_, err = m.Update(ctx, ok.ID, ok.Revision, Patch{Occurred: &tc.iv})
			require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidInput), "Update：%v", err)
			got, err := m.Get(ctx, ok.ID)
			require.NoError(t, err)
			require.Equal(t, ok, got, "拒绝时记录不变")
		})
	}
}

// 过滤按闭区间相交判断；窗口两端可以各自留空，没有终点的记录持续至今。
func TestTimeFilterMatches(t *testing.T) {
	trip := Record{Kind: KindEpisode, ValidFrom: day(20), CreatedAt: day(20), Occurred: Interval{From: day(10), To: day(12)}}
	job := Record{Kind: KindFact, ValidFrom: day(20), CreatedAt: day(20), Occurred: Interval{From: day(10)}}
	said := Record{Kind: KindEpisode, ValidFrom: day(10), CreatedAt: day(20)}
	known := Record{Kind: KindFact, ValidFrom: day(10), CreatedAt: day(20)}
	cases := []struct {
		name string
		r    Record
		f    TimeFilter
		want bool
	}{
		{"窗口起点等于区间终点", trip, TimeFilter{Basis: ByOccurred, From: day(12), To: day(20)}, true},
		{"窗口起点晚于区间终点", trip, TimeFilter{Basis: ByOccurred, From: day(12).Add(time.Nanosecond), To: day(20)}, false},
		{"窗口终点等于区间起点", trip, TimeFilter{Basis: ByOccurred, From: day(1), To: day(10)}, true},
		{"窗口终点早于区间起点", trip, TimeFilter{Basis: ByOccurred, From: day(1), To: day(10).Add(-time.Nanosecond)}, false},
		{"窗口落在区间内", trip, TimeFilter{Basis: ByOccurred, From: day(11), To: day(11)}, true},
		{"只有下界，区间在其前", trip, TimeFilter{Basis: ByOccurred, From: day(13)}, false},
		{"只有下界，区间跨过它", trip, TimeFilter{Basis: ByOccurred, From: day(11)}, true},
		{"只有上界，区间在其后", trip, TimeFilter{Basis: ByOccurred, To: day(9)}, false},
		{"只有上界，区间跨过它", trip, TimeFilter{Basis: ByOccurred, To: day(11)}, true},
		{"持续至今的记录匹配之后的窗口", job, TimeFilter{Basis: ByOccurred, From: day(25), To: day(26)}, true},
		{"持续至今的记录不匹配开始之前的窗口", job, TimeFilter{Basis: ByOccurred, To: day(9)}, false},
		{"episode 回落为说话时间那一点", said, TimeFilter{Basis: ByOccurred, From: day(10), To: day(10)}, true},
		{"episode 回落后不匹配之后的窗口", said, TimeFilter{Basis: ByOccurred, From: day(11)}, false},
		{"fact 回落后持续至今", known, TimeFilter{Basis: ByOccurred, From: day(11)}, true},
		{"按获知时间命中", trip, TimeFilter{Basis: ByLearned, From: day(20), To: day(20)}, true},
		{"按获知时间不看事件时间", trip, TimeFilter{Basis: ByLearned, From: day(10), To: day(12)}, false},
		{"按获知时间不把 fact 当作持续至今", job, TimeFilter{Basis: ByLearned, From: day(21)}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, tc.f.validate())
			require.Equal(t, tc.want, tc.f.matches(tc.r))
		})
	}
}

func TestRecallRejectsInvalidTimeFilter(t *testing.T) {
	m := newMemory(t, Config{})
	ctx := WithNamespace(context.Background(), "u")
	cases := []struct {
		name string
		f    TimeFilter
	}{
		{"没有依据", TimeFilter{From: day(1)}},
		{"未知依据", TimeFilter{Basis: "said", From: day(1)}},
		{"上下界都为零", TimeFilter{Basis: ByOccurred}},
		{"上界早于下界", TimeFilter{Basis: ByLearned, From: day(2), To: day(1)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := m.Recall(ctx, Query{Text: "内容", Time: &tc.f})
			require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidInput), "错误码：%v", err)
		})
	}
}

// Query.Time 与文本、Kinds、失效过滤同时生效；不给文本时只按时间筛选。
func TestRecallFiltersByTime(t *testing.T) {
	for name, m := range map[string]*Memory{"仅文本": newMemory(t, Config{}), "向量": vectorMemory(t)} {
		t.Run(name, func(t *testing.T) {
			ctx := WithNamespace(context.Background(), "u")
			for _, r := range []Record{
				{ID: "trip", Kind: KindEpisode, Content: "用户去杭州出差", CreatedAt: day(20), Occurred: Interval{From: day(10), To: endOfDay(12)}},
				{ID: "job", Kind: KindFact, Content: "用户在杭州工作", CreatedAt: day(20), Occurred: Interval{From: day(1)}},
				{ID: "old", Kind: KindEpisode, Content: "用户搬到杭州", CreatedAt: day(3), Occurred: Interval{From: day(2), To: day(2)}},
				{ID: "gone", Kind: KindEpisode, Content: "用户在杭州丢了钱包", CreatedAt: day(20), Occurred: Interval{From: day(10), To: day(11)}},
				{ID: "plain", Kind: KindFact, Content: "用户喜欢喝茶", CreatedAt: day(15)},
			} {
				r.Importance = 0.5
				_, err := m.Remember(ctx, r)
				require.NoError(t, err)
			}
			require.NoError(t, m.Forget(ctx, "gone"))
			cases := []struct {
				name string
				q    Query
				want []string
			}{
				{"只按事件时间", Query{Time: &TimeFilter{Basis: ByOccurred, From: day(10), To: day(12)}}, []string{"job", "trip"}},
				{"加上类型", Query{Kinds: []Kind{KindEpisode}, Time: &TimeFilter{Basis: ByOccurred, From: day(10), To: day(12)}}, []string{"trip"}},
				{"加上文本", Query{Text: "杭州出差", Time: &TimeFilter{Basis: ByOccurred, From: day(1), To: day(5)}}, []string{"job", "old"}},
				{"只有上界", Query{Time: &TimeFilter{Basis: ByOccurred, To: day(2)}}, []string{"job", "old"}},
				{"只有下界，回落的 fact 持续至今", Query{Time: &TimeFilter{Basis: ByOccurred, From: day(16)}}, []string{"job", "plain"}},
				{"按获知时间", Query{Time: &TimeFilter{Basis: ByLearned, From: day(1), To: day(5)}}, []string{"old"}},
				{"按获知时间加文本", Query{Text: "杭州", Time: &TimeFilter{Basis: ByLearned, From: day(20)}}, []string{"job", "trip"}},
				{"窗口内没有记录", Query{Time: &TimeFilter{Basis: ByLearned, From: day(25)}}, []string{}},
			}
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					require.Equal(t, tc.want, recalledIDs(t, m, ctx, tc.q))
				})
			}
		})
	}
}

// 字符对索引与逐条计算两条打分路径在时间过滤下给出相同的结果。
func TestRecallTimeFilterSameOnBothPaths(t *testing.T) {
	ctx := context.Background()
	m := manualCompaction(durableMemory(t, newHookStore(t), Config{}))
	base := time.Unix(1_800_000_000, 0).UTC()
	m.now = func() time.Time { return base.Add(2e7 * time.Second) }
	gen := benchDatasets(t)[0].gen
	_, err := m.mutate(ctx, testNS, "", func(t *tx) error {
		if err := benchState(minIndexedRecords, gen)(t); err != nil {
			return err
		}
		for i := range minIndexedRecords {
			r, _ := t.Records.Get(fmt.Sprintf("rec-%06d", i))
			switch i % 3 {
			case 0:
				r.Kind, r.Occurred = KindEpisode, Interval{From: r.ValidFrom, To: r.ValidFrom.Add(24 * time.Hour)}
			case 1:
				r.Kind = KindEpisode
			}
			t.Records.Put(r.ID, r)
		}
		return nil
	})
	require.NoError(t, err)
	require.NoError(t, m.compact(ctx, testNS, true, true))
	_, v, err := m.readView(ctx, testNS)
	require.NoError(t, err)
	require.True(t, v.idx.indexed())

	sample := []rune(v.cur.Records["rec-000001"].Content)
	window := &TimeFilter{Basis: ByOccurred, From: base.Add(2e6 * time.Second), To: base.Add(5e6 * time.Second)}
	ids := func(rs []Scored) []string {
		out := make([]string, len(rs))
		for i, r := range rs {
			out[i] = r.ID
		}
		slices.Sort(out)
		return out
	}
	for _, text := range []string{"", string(sample[:2]), string(sample[:8])} {
		for _, basis := range timeBases {
			t.Run(fmt.Sprintf("%s/%q", basis, text), func(t *testing.T) {
				f := *window
				f.Basis = basis
				q := Query{Text: text, K: constants.MaxMemoryRecallK, Time: &f}
				indexed, scanned := m.rankState(v.cur, v.idx, q, nil, nil), m.rankState(v.cur, nil, q, nil, nil)
				require.Equal(t, ids(scanned), ids(indexed))
				for _, r := range indexed {
					require.True(t, f.matches(r.Record))
				}
				if text == "" {
					require.NotEmpty(t, indexed)
					all := m.rankState(v.cur, v.idx, Query{K: constants.MaxMemoryRecallK}, nil, nil)
					require.True(t, slices.ContainsFunc(all, func(r Scored) bool { return !f.matches(r.Record) }), "窗口确实筛掉了记录")
				}
			})
		}
	}
}

// tableEmbedder 按表给出向量，相似度与字面无关。
type tableEmbedder map[string][]float32

func (e tableEmbedder) Embed(_ context.Context, text string) ([]float32, error) {
	if v, ok := e[text]; ok {
		return v, nil
	}
	return []float32{0, 0, 1}, nil
}

// 向量索引不能按时间过滤：带 Time 时多取候选（k*16 而不是 k*4），窗口外更相似的记录不会把窗口内的挤掉。
// 窗口外更相似的记录多到占满放大后的候选时仍会漏掉，这是已知的边界。
func TestRecallTimeFilterWidensVectorCandidates(t *testing.T) {
	const k = 1
	cases := []struct {
		name    string
		outside int
		want    []string
	}{
		{"窗口外的多于 k*4", 8, []string{"窗内"}},
		{"窗口外的占满 k*16", 16, []string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			emb := tableEmbedder{"查询": {1, 0, 0}, "窗内": {1, 1, 0}}
			m := newMemory(t, Config{Index: NewMemoryIndex(), Embedder: emb, EmbedModel: "table"})
			ctx := WithNamespace(context.Background(), "u")
			for i := range tc.outside {
				content := fmt.Sprintf("窗外%d", i)
				emb[content] = []float32{1, 0, 0}
				_, err := m.Remember(ctx, Record{Kind: KindEpisode, Content: content, Importance: 0.5, Occurred: Interval{From: day(1), To: day(1)}})
				require.NoError(t, err)
			}
			_, err := m.Remember(ctx, Record{Kind: KindEpisode, Content: "窗内", Importance: 0.5, Occurred: Interval{From: day(10), To: day(10)}})
			require.NoError(t, err)

			got, err := m.Recall(ctx, Query{Text: "查询", K: k})
			require.NoError(t, err)
			require.Len(t, got, 1)
			require.True(t, strings.HasPrefix(got[0].Content, "窗外"), "不带时间时更相似的排在前面")

			got, err = m.Recall(ctx, Query{Text: "查询", K: k, Time: &TimeFilter{Basis: ByOccurred, From: day(9), To: day(11)}})
			require.NoError(t, err)
			require.Equal(t, tc.want, contents(got))
		})
	}
}

// 取代时新记录只照抄旧记录写明的事件时间，照抄的区间不随新类型改变；新记录自己写明时用自己的。
func TestReplaceInheritsExplicitOccurred(t *testing.T) {
	ctx := WithNamespace(context.Background(), "u")
	span := Interval{From: day(1), To: endOfDay(3)}
	// 替换发生在第 20 天；before、after 是新记录能否被第 15 天之前、之后的窗口命中。
	cases := []struct {
		name          string
		old, new      Record
		want          Interval
		before, after bool
	}{
		{"照抄明确区间", Record{Kind: KindFact, Occurred: span}, Record{Kind: KindFact}, span, true, false},
		{"旧记录为零时新记录也为零", Record{Kind: KindFact}, Record{Kind: KindFact}, Interval{}, false, true},
		{"新记录写明时不照抄", Record{Kind: KindFact, Occurred: span}, Record{Kind: KindFact, Occurred: Interval{From: day(5)}}, Interval{From: day(5)}, true, true},
		{"fact 换成 episode 仍没有终点", Record{Kind: KindFact, Occurred: Interval{From: day(1)}}, Record{Kind: KindEpisode}, Interval{From: day(1)}, true, true},
		{"episode 换成 fact 仍是时间点", Record{Kind: KindEpisode, Occurred: Interval{From: day(1)}}, Record{Kind: KindFact}, Interval{From: day(1), To: day(1)}, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := newMemory(t, Config{Now: func() time.Time { return day(20) }})
			tc.old.Content, tc.old.Importance = "旧内容", 0.5
			tc.new.Content, tc.new.Importance = "新内容", 0.5
			old, err := m.Remember(ctx, tc.old)
			require.NoError(t, err)
			got, err := m.remember(ctx, tc.new, "", old.ID)
			require.NoError(t, err)
			require.Equal(t, tc.want, got.Occurred)
			if !tc.want.IsZero() {
				require.Equal(t, tc.want, got.occurred(), "非零区间不按新类型回落")
			}
			stored, err := m.Get(ctx, got.ID)
			require.NoError(t, err)
			require.Equal(t, tc.want, stored.Occurred)
			hit := func(f TimeFilter) bool {
				return slices.Contains(recalledIDs(t, m, ctx, Query{Time: &f}), got.ID)
			}
			require.Equal(t, tc.before, hit(TimeFilter{Basis: ByOccurred, To: day(15)}), "第 15 天之前的窗口")
			require.Equal(t, tc.after, hit(TimeFilter{Basis: ByOccurred, From: day(15)}), "第 15 天之后的窗口")
		})
	}
}

// memory_replace 没有时间参数，新记录的事件时间只能来自旧记录。
func TestMemoryReplaceToolKeepsOccurred(t *testing.T) {
	ctx := WithNamespace(context.Background(), "u")
	cases := []struct {
		name string
		old  Record
		want Interval
	}{
		{"episode 的时间点换成 fact 后仍是时间点", Record{Kind: KindEpisode, Occurred: Interval{From: day(1)}}, Interval{From: day(1), To: day(1)}},
		{"明确区间照抄", Record{Kind: KindFact, Occurred: Interval{From: day(1), To: endOfDay(3)}}, Interval{From: day(1), To: endOfDay(3)}},
		{"旧记录没有事件时间", Record{Kind: KindFact}, Interval{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := newMemory(t, Config{})
			tc.old.Content, tc.old.Importance = "用户住在上海", 0.5
			old, err := m.Remember(ctx, tc.old)
			require.NoError(t, err)
			out, err := memoryToolNamed(m, constants.ToolMemoryReplace).Invoke(ctx, &interfaces.ToolInput{Args: map[string]any{"id": old.ID, "content": "用户住在杭州"}})
			require.NoError(t, err)
			var res struct {
				ID string `json:"id"`
			}
			require.NoError(t, json.Unmarshal([]byte(out.Result.(string)), &res))
			got, err := m.Get(ctx, res.ID)
			require.NoError(t, err)
			require.Equal(t, KindFact, got.Kind)
			require.Equal(t, tc.want, got.Occurred)
		})
	}
}

// 回退取代者时恢复的旧记录保留原来的事件时间。
func TestRewoundRestoresOccurred(t *testing.T) {
	m := newMemory(t, Config{})
	ctx := WithNamespace(context.Background(), "u")
	span := Interval{From: day(1), To: endOfDay(3)}
	old, err := m.Remember(ctx, Record{Content: "用户住在上海", Importance: 0.5, Occurred: span, Sources: []Source{{Session: "s", From: 2}}})
	require.NoError(t, err)
	next, err := m.remember(ctx, Record{Content: "用户住在杭州", Importance: 0.5, Sources: []Source{{Session: "s", From: 9}}}, "", old.ID)
	require.NoError(t, err)

	require.NoError(t, m.Rewound(ctx, "s", 4, rewindEvent))
	got, err := m.Get(ctx, old.ID)
	require.NoError(t, err)
	require.True(t, got.Valid(), "旧记录恢复")
	require.Equal(t, span, got.Occurred)
	gone, err := m.Get(ctx, next.ID)
	require.NoError(t, err)
	require.Equal(t, ReasonRewound, gone.InvalidReason)
}

// 遗忘与级联擦除都清掉事件时间：它是从正文里读出来的。
func TestEraseClearsOccurred(t *testing.T) {
	g := newDerivedGraph(t, Config{})
	span := Interval{From: day(1), To: endOfDay(3)}
	a := g.record(Record{Content: "用户三月初在杭州出差", Occurred: span})
	b := g.record(Record{Content: "用户三月初在杭州出差，住在西湖边", Occurred: span, MergedFrom: []RecordRef{refOf(a)}})
	require.NoError(t, g.m.Forget(g.ctx, a.ID))
	s := g.state()
	for _, id := range []string{a.ID, b.ID} {
		require.Empty(t, s.Records[id].Content, id)
		require.True(t, s.Records[id].Occurred.IsZero(), id)
	}
}

// 事件时间不进引用：快照之后改了事件时间，Hydrate 仍采用原引用，召回行显示新的时间。
func TestHydrateShowsCurrentOccurred(t *testing.T) {
	m := newMemory(t, Config{})
	ctx := WithNamespace(context.Background(), "u")
	r, err := m.Remember(ctx, Record{Content: "用户去杭州出差", Importance: 0.5, Occurred: Interval{From: day(10), To: endOfDay(10)}})
	require.NoError(t, err)
	s, err := m.Snapshot(ctx, "杭州")
	require.NoError(t, err)
	require.Len(t, s.Refs, 1)

	_, err = m.Update(ctx, r.ID, r.Revision, Patch{Occurred: &Interval{From: day(20), To: endOfDay(20)}})
	require.NoError(t, err)
	got, adopted, err := m.Hydrate(ctx, s, s.Refs)
	require.NoError(t, err)
	require.Equal(t, s.Refs, adopted)
	require.Contains(t, got.Text, "事件 2026-03-20]")
	require.NotContains(t, got.Text, "2026-03-10")
}

// 反思的事件时间是依据情景的并集；没有终点的依据按起点计入，区间总是有界。
func TestReflectionOccurredIsUnionOfEpisodes(t *testing.T) {
	type episode struct {
		said     time.Time
		occurred Interval
	}
	cases := []struct {
		name     string
		episodes []episode
		want     Interval
	}{
		{
			"明确区间与回落混合",
			[]episode{{day(20), Interval{From: day(10), To: day(10)}}, {day(20), Interval{From: day(3), To: endOfDay(7)}}, {day(12), Interval{}}},
			Interval{From: day(3), To: day(12)},
		},
		{"全部回落到说话时间", []episode{{day(4), Interval{}}, {day(6), Interval{}}}, Interval{From: day(4), To: day(6)}},
		{"没有终点的依据按起点计入", []episode{{day(20), Interval{From: day(2)}}, {day(20), Interval{From: day(5), To: day(6)}}}, Interval{From: day(2), To: day(6)}},
		{"只有没有终点的依据", []episode{{day(20), Interval{From: day(2)}}, {day(20), Interval{From: day(8)}}}, Interval{From: day(2), To: day(8)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			model := &scriptedModel{reply: func(system, _ string) (string, error) {
				if system == reflectPrompt {
					return `{"insights":[{"content":"用户经常出差","importance":0.8}]}`, nil
				}
				return "", errors.New("意外的请求")
			}}
			m := newMemory(t, Config{Model: model, Sessions: session.NewMemoryStore(), ReflectionThreshold: 1.0})
			ctx := WithNamespace(context.Background(), "u")
			for i, e := range tc.episodes {
				id := fmt.Sprintf("e%d", i)
				_, err := m.Remember(ctx, Record{ID: id, Kind: KindEpisode, Content: "出差" + id, Importance: 0.6, ValidFrom: e.said, CreatedAt: e.said})
				require.NoError(t, err)
				// Remember 会把只有起点的区间补成时间点，没有终点的 episode 只能直接放进 state。
				_, err = m.mutate(ctx, []string{"u"}, "", func(t *tx) error {
					r, _ := t.Records.Get(id)
					r.Occurred = e.occurred
					t.Records.Put(id, r)
					return nil
				})
				require.NoError(t, err)
			}
			require.NoError(t, m.reflect(ctx))
			got, err := m.Recall(ctx, Query{Kinds: []Kind{KindReflection}})
			require.NoError(t, err)
			require.Len(t, got, 1)
			require.Equal(t, tc.want, got[0].Occurred)
			require.False(t, got[0].Occurred.To.IsZero())
		})
	}
}

// 反思进行中依据的事件时间被修改（Revision 变了）：整次放弃，不写结论，情景留待下次。
func TestReflectionAbandonedWhenOccurredPatched(t *testing.T) {
	var m *Memory
	ctx := WithNamespace(context.Background(), "u")
	patched := false
	model := &scriptedModel{reply: func(system, _ string) (string, error) {
		if system != reflectPrompt {
			return "", errors.New("意外的请求")
		}
		if !patched {
			patched = true
			r, err := m.Get(ctx, "e0")
			if err == nil {
				_, err = m.Update(ctx, r.ID, r.Revision, Patch{Occurred: &Interval{From: day(1)}})
			}
			if err != nil {
				return "", err
			}
		}
		return `{"insights":[{"content":"用户经常出差","importance":0.8}]}`, nil
	}}
	m = newMemory(t, Config{Model: model, Sessions: session.NewMemoryStore(), ReflectionThreshold: 1.0})
	for i := range 2 {
		_, err := m.Remember(ctx, Record{ID: fmt.Sprintf("e%d", i), Kind: KindEpisode, Content: "出差", Importance: 0.6, ValidFrom: day(10 + i)})
		require.NoError(t, err)
	}
	require.NoError(t, m.reflect(ctx))
	got, err := m.Recall(ctx, Query{Kinds: []Kind{KindReflection}})
	require.NoError(t, err)
	require.Empty(t, got, "依据变了，这次不写结论")
	episodes, err := m.Recall(ctx, Query{Kinds: []Kind{KindEpisode}})
	require.NoError(t, err)
	require.Len(t, episodes, 2)
	for _, e := range episodes {
		require.False(t, e.Reflected)
	}

	require.NoError(t, m.reflect(ctx))
	got, err = m.Recall(ctx, Query{Kinds: []Kind{KindReflection}})
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, Interval{From: day(1), To: day(11)}, got[0].Occurred, "下次反思用修改后的事件时间")
}

func TestOccurredText(t *testing.T) {
	cases := []struct {
		name string
		iv   Interval
		want string
	}{
		{"整天起、持续至今", Interval{From: day(10)}, "2026-03-10~"},
		{"零点的时间点", Interval{From: day(10), To: day(10)}, "2026-03-10 00:00"},
		{"一整天", Interval{From: day(10), To: endOfDay(10)}, "2026-03-10"},
		{"多个整天", Interval{From: day(10), To: endOfDay(12)}, "2026-03-10~2026-03-12"},
		{"带时刻的时间点", Interval{From: day(10, 9, 30), To: day(10, 9, 30)}, "2026-03-10 09:30"},
		{"同一天的时段", Interval{From: day(10, 9, 30), To: day(10, 11, 0)}, "2026-03-10 09:30~2026-03-10 11:00"},
		{"带时刻起、持续至今", Interval{From: day(10, 9, 30)}, "2026-03-10 09:30~"},
		{"同一分钟内", Interval{From: day(10, 9, 30), To: day(10, 9, 30).Add(40 * time.Second)}, "2026-03-10 09:30"},
		{"终点是零点而不是一天的末尾", Interval{From: day(10), To: day(12)}, "2026-03-10 00:00~2026-03-12 00:00"},
		{"起点带时刻、终点是一天的末尾", Interval{From: day(10, 9, 30), To: endOfDay(12)}, "2026-03-10 09:30~2026-03-12 23:59"},
	}
	longest := len(occurredText(longestOccurred))
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := occurredText(tc.iv)
			require.Equal(t, tc.want, got)
			require.LessOrEqual(t, len(got), longest, "checkRecallable 按 longestOccurred 估算")
		})
	}
}

// 召回行与 memory_search 的条目带事件时间；没有事件时间的记录不带。非 UTC 时区的区间经 state 编解码后展示不变。
func TestOccurredShownInRecallAndSearch(t *testing.T) {
	cst := time.FixedZone("CST", 8*3600)
	fs, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	ctx := WithNamespace(context.Background(), "u")
	at := day(20)
	m := newMemory(t, Config{Durable: fs, Now: func() time.Time { return at }})
	for _, r := range []Record{
		{ID: "trip", Kind: KindEpisode, Content: "用户去杭州出差", Occurred: Interval{From: time.Date(2026, 3, 10, 0, 0, 0, 0, cst), To: time.Date(2026, 3, 12, 23, 59, 59, 999999999, cst)}},
		{ID: "job", Content: "用户在杭州工作", Occurred: Interval{From: time.Date(2026, 3, 1, 9, 30, 0, 0, cst)}},
		{ID: "plain", Content: "用户喜欢杭州的茶"},
	} {
		r.Importance = 0.5
		_, err := m.Remember(ctx, r)
		require.NoError(t, err)
	}
	want := map[string]string{"trip": "2026-03-10~2026-03-12", "job": "2026-03-01 09:30~"}
	// 第二个实例不带解码缓存，读到的是编解码之后的记录。
	for name, m := range map[string]*Memory{"写入的实例": m, "重新解码": newMemory(t, Config{Durable: fs, StateCacheBytes: -1, Now: func() time.Time { return at }})} {
		t.Run(name, func(t *testing.T) {
			block, err := m.RecallBlock(ctx, "杭州")
			require.NoError(t, err)
			for id, text := range want {
				require.Contains(t, block, fmt.Sprintf("%s 2026-03-20 00:00:00 事件 %s] ", id, text))
			}
			require.Contains(t, block, "plain 2026-03-20 00:00:00] ", "没有事件时间的行不变")

			var res struct {
				Memories []map[string]any `json:"memories"`
			}
			require.NoError(t, json.Unmarshal([]byte(runSearch(t, m, ctx, "杭州", 5).raw), &res))
			require.Len(t, res.Memories, 3)
			for _, item := range res.Memories {
				id := item["id"].(string)
				if text, ok := want[id]; ok {
					require.Equal(t, text, item["occurred"], id)
				} else {
					require.NotContains(t, item, "occurred", id)
				}
			}
		})
	}
}

// 逻辑大小的常数项盖得住一条记录全部定长字段的编码，含事件时间。
func TestRecordSizeCoversOccurred(t *testing.T) {
	at := time.Date(2026, 3, 10, 9, 30, 0, 123456789, time.FixedZone("CST", 8*3600))
	r := Record{
		Importance: 0.123456789, Pinned: true, Reflected: true, ValidFrom: at, InvalidAt: at, CreatedAt: at,
		Incarnation: 1 << 40, Revision: 1 << 40, ContentRev: 1 << 40, Occurred: Interval{From: at, To: at},
	}
	var buf bytes.Buffer
	enc := gob.NewEncoder(&buf)
	require.NoError(t, enc.Encode(r)) // 第一次带类型描述
	first := buf.Len()
	require.NoError(t, enc.Encode(r))
	require.LessOrEqual(t, buf.Len()-first, recordKind.size("", r))
}
