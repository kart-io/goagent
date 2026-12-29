package memory

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
)

func evidence(p Polarity, rs ...Record) []Evidence {
	out := make([]Evidence, len(rs))
	for i, r := range rs {
		out[i] = Evidence{Ref: refOf(r), Polarity: p}
	}
	return out
}

func observation(content string, ev ...Evidence) Record {
	return Record{Kind: KindObservation, Content: content, Evidence: ev}
}

// invalidate 让一条记录以 reason 失效并保留正文，模拟被取代或过期。
func (g *derivedGraph) invalidate(id string, reason InvalidReason) Record {
	g.t.Helper()
	_, err := g.m.mutate(g.ctx, []string{"u"}, "", func(t *tx) error {
		r, _ := t.Records.Get(id)
		t.Records.Put(r.ID, r.invalidated(g.m.now(), reason, ""))
		g.m.cascadeTx(t, g.m.now())
		return nil
	})
	require.NoError(g.t, err)
	return g.state().Records[id]
}

func (g *derivedGraph) get(id string) Record {
	g.t.Helper()
	r, err := g.m.Get(g.ctx, id)
	require.NoError(g.t, err)
	return r
}

func TestEvidenceValidate(t *testing.T) {
	type tc struct {
		name string
		make func(basis Record) Record
		ok   bool
	}
	cases := []tc{
		{"observation 带支持证据", func(b Record) Record { return observation("结论", evidence(Supports, b)...) }, true},
		{"observation 带反驳证据", func(b Record) Record { return observation("结论", evidence(Contradicts, b)...) }, true},
		{"observation 没有证据", func(Record) Record { return observation("结论") }, false},
		{"observation 的证据是空切片", func(Record) Record { return Record{Kind: KindObservation, Content: "结论", Evidence: []Evidence{}} }, false},
		{"极性为空", func(b Record) Record { return observation("结论", evidence("", b)...) }, false},
		{"极性不在枚举内", func(b Record) Record { return observation("结论", evidence("limits", b)...) }, false},
		{"多条证据里有一条极性非法", func(b Record) Record {
			return observation("结论", append(evidence(Supports, b), evidence("SUPPORTS", b)...)...)
		}, false},
	}
	for _, k := range extractKinds {
		cases = append(cases, tc{string(k) + " 不能带证据", func(b Record) Record {
			return Record{Kind: k, Content: "内容", Evidence: evidence(Supports, b)}
		}, false})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g := newDerivedGraph(t, Config{})
			basis := g.record(Record{Content: "依据"})
			r := c.make(basis)
			r.ID, r.Importance = "x", 0.5
			_, err := g.m.Remember(g.ctx, r)
			if c.ok {
				require.NoError(t, err)
				return
			}
			require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidInput), "%v", err)
			_, err = g.m.Get(g.ctx, "x")
			require.True(t, agentErrors.IsKind(err, agentErrors.KindNotFound), "被拒绝的记录不写入")
		})
	}
}

// Remember 拒绝悬空、版本不符、已擦除或属于其他命名空间的依赖引用；已失效但未擦除的记录可以引用。
func TestRememberChecksRefs(t *testing.T) {
	fields := []struct {
		name string
		with func(ref RecordRef) Record
	}{
		{"MergedFrom", func(ref RecordRef) Record { return Record{Content: "合并", MergedFrom: []RecordRef{ref}} }},
		{"ReflectedFrom", func(ref RecordRef) Record {
			return Record{Kind: KindReflection, Content: "反思", ReflectedFrom: []RecordRef{ref}}
		}},
		{"Evidence", func(ref RecordRef) Record { return observation("结论", Evidence{Ref: ref, Polarity: Supports}) }},
	}
	refs := []struct {
		name string
		ref  func(g *derivedGraph, basis Record) RecordRef
		ok   bool
	}{
		{"当前版本", func(_ *derivedGraph, b Record) RecordRef { return refOf(b) }, true},
		{"已被取代", func(g *derivedGraph, b Record) RecordRef { return refOf(g.invalidate(b.ID, ReasonSuperseded)) }, true},
		{"已过期", func(g *derivedGraph, b Record) RecordRef { return refOf(g.invalidate(b.ID, ReasonExpired)) }, true},
		{"改过重要度", func(g *derivedGraph, b Record) RecordRef {
			importance := 0.9
			_, err := g.m.Update(g.ctx, b.ID, b.Revision, Patch{Importance: &importance})
			require.NoError(g.t, err)
			return refOf(b)
		}, true},
		{"ID 不存在", func(*derivedGraph, Record) RecordRef { return RecordRef{ID: "missing", Incarnation: 1, ContentRev: 1} }, false},
		{"引用为零值", func(*derivedGraph, Record) RecordRef { return RecordRef{} }, false},
		{"正文版本落后", func(g *derivedGraph, b Record) RecordRef {
			content := "改过的依据"
			_, err := g.m.Update(g.ctx, b.ID, b.Revision, Patch{Content: &content})
			require.NoError(g.t, err)
			return refOf(b)
		}, false},
		{"正文版本超前", func(_ *derivedGraph, b Record) RecordRef {
			ref := refOf(b)
			ref.ContentRev++
			return ref
		}, false},
		{"实例号不符", func(_ *derivedGraph, b Record) RecordRef {
			ref := refOf(b)
			ref.Incarnation++
			return ref
		}, false},
		{"已被遗忘", func(g *derivedGraph, b Record) RecordRef {
			require.NoError(g.t, g.m.Forget(g.ctx, b.ID))
			return refOf(g.get(b.ID))
		}, false},
		{"依据被遗忘而级联擦除", func(g *derivedGraph, b Record) RecordRef {
			root := g.record(Record{Content: "更早的依据"})
			mid := g.record(Record{Content: "中间记录", MergedFrom: []RecordRef{refOf(root)}})
			require.NoError(g.t, g.m.Forget(g.ctx, root.ID))
			return refOf(g.get(mid.ID))
		}, false},
		{"属于其他命名空间", func(g *derivedGraph, _ Record) RecordRef {
			other, err := g.m.Remember(WithNamespace(context.Background(), "v"), Record{ID: "elsewhere", Content: "别人的记录", Importance: 0.5})
			require.NoError(g.t, err)
			return refOf(other)
		}, false},
	}
	for _, f := range fields {
		for _, c := range refs {
			t.Run(f.name+"/"+c.name, func(t *testing.T) {
				g := newDerivedGraph(t, Config{})
				basis := g.record(Record{Kind: KindEpisode, Content: "依据"})
				r := f.with(c.ref(g, basis))
				r.ID, r.Importance = "x", 0.5
				_, err := g.m.Remember(g.ctx, r)
				if c.ok {
					require.NoError(t, err)
					require.Equal(t, "x", g.get("x").ID)
					g.state()
					return
				}
				require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidInput), "%v", err)
				_, err = g.m.Get(g.ctx, "x")
				require.True(t, agentErrors.IsKind(err, agentErrors.KindNotFound), "被拒绝的记录不写入")
				g.state()
			})
		}
	}
}

// 一条记录的多个引用里只要有一个不合格就整条拒绝。
func TestRememberChecksEveryRef(t *testing.T) {
	g := newDerivedGraph(t, Config{})
	a, b := g.record(Record{Content: "甲"}), g.record(Record{Content: "乙"})
	stale := refOf(b)
	stale.ContentRev++
	_, err := g.m.Remember(g.ctx, Record{ID: "x", Kind: KindObservation, Content: "结论", Importance: 0.5, Evidence: []Evidence{
		{Ref: refOf(a), Polarity: Supports}, {Ref: stale, Polarity: Contradicts},
	}})
	require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidInput), "%v", err)
}

// 提交结果未知时用同一 ID 重试：记录已存在就返回冲突，即使这时引用已经对不上。
func TestRememberRetryConflictsBeforeRefCheck(t *testing.T) {
	cases := []struct {
		name  string
		drift func(g *derivedGraph, basis Record)
	}{
		{"依据的正文已被修改", func(g *derivedGraph, b Record) {
			content := "改过的依据"
			_, err := g.m.Update(g.ctx, b.ID, b.Revision, Patch{Content: &content})
			require.NoError(g.t, err)
		}},
		{"依据已被遗忘", func(g *derivedGraph, b Record) { require.NoError(g.t, g.m.Forget(g.ctx, b.ID)) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g := newDerivedGraph(t, Config{})
			basis := g.record(Record{Content: "依据"})
			o := observation("结论", evidence(Supports, basis)...)
			o.ID = "o"
			g.record(o)
			c.drift(g, basis)
			_, err := g.m.Remember(g.ctx, o)
			require.True(t, agentErrors.IsKind(err, agentErrors.KindConflict), "%v", err)
		})
	}
}

// 同一条依据既是合并来源又是证据：可以写入，依据被遗忘时只擦除一次。
func TestSameBasisInMergedFromAndEvidence(t *testing.T) {
	g := newDerivedGraph(t, Config{})
	a := g.record(Record{Content: "用户常点拿铁"})
	o := observation("用户偏好拿铁", evidence(Supports, a)...)
	o.MergedFrom = []RecordRef{refOf(a)}
	o = g.record(o)

	require.NoError(t, g.m.Forget(g.ctx, a.ID))
	got := g.state().Records[o.ID]
	require.Equal(t, ReasonUnderived, got.InvalidReason)
	require.Empty(t, got.Content)
	require.Equal(t, o.Revision+1, got.Revision, "只擦除一次")
}

// 引用校验只在 Remember 入口：依据被改写后引用变旧，记录自身的修改、回退与清理照常成功。
func TestStaleRefsDoNotBlockMaintenance(t *testing.T) {
	g := newDerivedGraph(t, Config{Retention: Retention{MaxRecords: 100}})
	a := g.record(Record{Content: "用户在 Acme 工作"})
	merged := g.record(Record{Content: "用户在 Acme 负责支付", MergedFrom: []RecordRef{refOf(a)}})
	o := g.record(observation("用户是支付方向的工程师", evidence(Supports, a, merged)...))
	g.record(Record{Content: "稍后的一轮", Sources: []Source{{Session: "s", From: 9}}})

	content := "用户在 Acme 工作了三年"
	_, err := g.m.Update(g.ctx, a.ID, a.Revision, Patch{Content: &content})
	require.NoError(t, err)

	importance := 0.9
	_, err = g.m.Update(g.ctx, merged.ID, merged.Revision, Patch{Importance: &importance})
	require.NoError(t, err)
	content = "用户是支付方向的资深工程师"
	_, err = g.m.Update(g.ctx, o.ID, o.Revision, Patch{Content: &content})
	require.NoError(t, err)
	require.NoError(t, g.m.Rewound(g.ctx, "s", 5, rewindEvent))
	require.NoError(t, g.m.Prune(g.ctx))

	s := g.state()
	for _, id := range []string{a.ID, merged.ID, o.ID} {
		require.True(t, s.Records[id].Valid(), id)
	}
	require.Equal(t, content, s.Records[o.ID].Content)
}

// Worker 整理把证据合并成新记录（证据被取代）时任务照常完成，observation 保持有效。
func TestReconcileSupersedesEvidence(t *testing.T) {
	f := newCommitFixture(t, Config{})
	x := f.remember("x", "用户住在上海")
	o, err := f.m.Remember(f.ctx, Record{ID: "o", Kind: KindObservation, Content: "用户长期住在上海", Importance: 0.5, Evidence: evidence(Supports, x)})
	require.NoError(t, err)
	f.extract = `{"memories":[{"kind":"fact","content":"用户住在上海浦东","importance":0.8}]}`
	f.reconcile = func(string) string { return `{"op":"update","target":"x","content":"用户住在上海浦东"}` }

	j := f.run("k")
	require.Equal(t, JobDone, j.Status, j.Error)
	s := f.state()
	require.Equal(t, ReasonSuperseded, s.Records[x.ID].InvalidReason)
	require.True(t, s.Records[o.ID].Valid(), "证据被取代不影响 observation")
	require.Equal(t, evidence(Supports, x), s.Records[o.ID].Evidence)
}

// 模型抽取出的 observation 没有证据，候选直接丢弃，同一轮的其他候选照常写入。
func TestExtractDropsObservationCandidates(t *testing.T) {
	f := newCommitFixture(t, Config{})
	f.extract = `{"memories":[{"kind":"observation","content":"用户总是很忙","importance":0.9},{"kind":"fact","content":"用户养了一只猫","importance":0.6}]}`
	j := f.run("k")
	require.Equal(t, JobDone, j.Status, j.Error)
	require.Equal(t, []string{"用户养了一只猫"}, validContents(f.state()))
}

func TestMemoryToolsRejectObservation(t *testing.T) {
	for _, name := range []string{constants.ToolMemorySave, constants.ToolMemoryReplace} {
		t.Run(name, func(t *testing.T) {
			m := newMemory(t, Config{})
			ctx := WithNamespace(context.Background(), "u")
			_, err := m.Remember(ctx, Record{ID: "old", Content: "旧内容", Importance: 0.5})
			require.NoError(t, err)
			_, err = memoryToolNamed(m, name).Invoke(ctx, &interfaces.ToolInput{Args: map[string]any{"id": "old", "content": "用户总是很忙", "kind": "observation"}})
			require.Error(t, err)
			s := stateOf(t, m)
			require.Len(t, s.Records, 1, "没有写入 observation")
			require.True(t, s.Records["old"].Valid(), "被取代的记录保持有效")
		})
	}
}

func indexedIDs(x *MemoryIndex) map[string]bool {
	x.mu.RLock()
	defer x.mu.RUnlock()
	out := map[string]bool{}
	for _, space := range x.spaces {
		for key := range space {
			if k, ok := parseIndexKey(key); ok {
				out[k.ID] = true
			}
		}
	}
	return out
}

// 证据被擦除时 observation 清空正文并擦除，向量一并删除；不分极性，经由合并链传递。
func TestForgetEvidenceErasesObservation(t *testing.T) {
	cases := []struct {
		name     string
		polarity Polarity
		chained  bool // 被遗忘的是证据的合并来源
	}{
		{"支持类证据", Supports, false},
		{"反驳类证据", Contradicts, false},
		{"证据的合并来源", Supports, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			x := NewMemoryIndex()
			g := newDerivedGraph(t, Config{Index: x, Embedder: bigramEmbedder{}, EmbedModel: "bigram"})
			target := g.record(Record{Content: "用户的手机号是 13800000000"})
			cited := target
			if c.chained {
				cited = g.record(Record{Content: "用户的手机号是 13800000000，归属上海", MergedFrom: []RecordRef{refOf(target)}})
			}
			kept := g.record(Record{Content: "用户喜欢茶"})
			o := g.record(observation("用户留过手机号 13800000000", append(evidence(Supports, kept), evidence(c.polarity, cited)...)...))
			unrelated := g.record(observation("用户爱喝茶", evidence(Supports, kept)...))
			require.True(t, indexedIDs(x)[o.ID], "写入后有向量")

			require.NoError(t, g.m.Forget(g.ctx, target.ID))
			s := g.state()
			got := s.Records[o.ID]
			require.Equal(t, ReasonUnderived, got.InvalidReason)
			require.True(t, got.Content == "" && got.Keywords == nil && got.Entities == nil, "正文清空")
			require.Equal(t, o.ContentRev+1, got.ContentRev)
			require.False(t, indexedIDs(x)[o.ID], "向量删除")
			checkIndex(t, g.m, x, []string{"u"})
			for _, id := range []string{kept.ID, unrelated.ID} {
				require.True(t, s.Records[id].Valid(), "其余记录不受影响：%s", id)
				require.True(t, indexedIDs(x)[id])
			}
			found, err := g.m.Recall(g.ctx, Query{Text: "13800000000"})
			require.NoError(t, err)
			require.NotContains(t, strings.Join(contents(found), "\n"), "13800000000", "被遗忘的内容不再能召回")
			raw, err := json.Marshal(s)
			require.NoError(t, err)
			require.NotContains(t, string(raw), "13800000000", "状态里不残留被遗忘的内容")
		})
	}
}

// 证据被回退时有效的 observation 失效并保留正文；只引用其他记录的 observation、从被回退记录合并出的记录不受影响。
func TestRewoundEvidenceInvalidatesObservation(t *testing.T) {
	for _, p := range []Polarity{Supports, Contradicts} {
		t.Run(string(p), func(t *testing.T) {
			g := newDerivedGraph(t, Config{})
			late := g.record(Record{Content: "用户说要搬去杭州", Sources: []Source{{Session: "s", From: 9}}})
			early := g.record(Record{Content: "用户住在上海", Sources: []Source{{Session: "s", From: 2}}})
			o := g.record(observation("用户的住址不稳定", append(evidence(Supports, early), evidence(p, late)...)...))
			unrelated := g.record(observation("用户在上海生活", evidence(Supports, early)...))
			merged := g.record(Record{Content: "用户打算搬去杭州西湖区", MergedFrom: []RecordRef{refOf(late)}})

			require.NoError(t, g.m.Rewound(g.ctx, "s", 5, rewindEvent))
			s := g.state()
			require.Equal(t, ReasonRewound, s.Records[late.ID].InvalidReason)
			got := s.Records[o.ID]
			require.Equal(t, ReasonUnderived, got.InvalidReason)
			require.Equal(t, o.Content, got.Content, "回退不清空正文")
			require.Equal(t, o.ContentRev, got.ContentRev)
			for _, id := range []string{early.ID, unrelated.ID, merged.ID} {
				require.True(t, s.Records[id].Valid(), id)
			}
		})
	}
}

// 已知局限（设计 6.4）：证据被改正文、过期或被取代时 observation 保持有效，与反思一致。
func TestObservationSurvivesEvidenceRewriteAndExpiry(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		act  func(g *derivedGraph, basis Record, advance func(time.Duration))
		want bool // 依据是否仍有效
	}{
		{"证据被 Update 改了正文", func(g *derivedGraph, b Record, _ func(time.Duration)) {
			content := "用户周末也加班"
			_, err := g.m.Update(g.ctx, b.ID, b.Revision, Patch{Content: &content})
			require.NoError(g.t, err)
		}, true},
		{"证据 TTL 过期", func(g *derivedGraph, _ Record, advance func(time.Duration)) {
			advance(48 * time.Hour)
			require.NoError(g.t, g.m.Prune(g.ctx))
		}, false},
		{"证据被取代", func(g *derivedGraph, b Record, _ func(time.Duration)) { g.invalidate(b.ID, ReasonSuperseded) }, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g := newDerivedGraph(t, Config{Retention: Retention{TTL: map[Kind]time.Duration{KindEpisode: 24 * time.Hour}}})
			now := start
			g.m.now = func() time.Time { return now }
			basis := g.record(Record{Kind: KindEpisode, Content: "用户周五加班"})
			o := g.record(observation("用户经常加班", evidence(Supports, basis)...))

			c.act(g, basis, func(d time.Duration) { now = now.Add(d) })
			s := g.state()
			require.Equal(t, c.want, s.Records[basis.ID].Valid())
			require.True(t, s.Records[o.ID].Valid())
			require.Equal(t, o.Content, s.Records[o.ID].Content)
			require.Equal(t, evidence(Supports, basis), s.Records[o.ID].Evidence, "引用保持写入时的版本")
		})
	}
}

// observation 没有默认 TTL，不随时间过期。
func TestObservationHasNoDefaultTTL(t *testing.T) {
	g := newDerivedGraph(t, Config{})
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	g.m.now = func() time.Time { return now }
	o := g.record(observation("用户经常加班", evidence(Supports, g.record(Record{Content: "用户周五加班"}))...))
	now = now.AddDate(10, 0, 0)
	require.NoError(t, g.m.Prune(g.ctx))
	require.True(t, g.get(o.ID).Valid())
}

// 写入时拷贝依赖引用：调用方事后改自己的切片、改返回的记录，都不影响已写入的记录。
func TestRememberCopiesRefs(t *testing.T) {
	g := newDerivedGraph(t, Config{})
	a, b := g.record(Record{Kind: KindEpisode, Content: "甲"}), g.record(Record{Kind: KindEpisode, Content: "乙"})
	ev, merged, reflected := evidence(Supports, a), []RecordRef{refOf(a)}, []RecordRef{refOf(a)}
	in := Record{ID: "o", Kind: KindObservation, Content: "结论", Importance: 0.5, Evidence: ev, MergedFrom: merged, ReflectedFrom: reflected}
	out, err := g.m.Remember(g.ctx, in)
	require.NoError(t, err)

	ev[0] = Evidence{Ref: refOf(b), Polarity: Contradicts}
	merged[0], reflected[0] = refOf(b), refOf(b)
	require.Equal(t, evidence(Supports, a), out.Evidence, "返回的记录不与入参共用切片")
	require.Equal(t, []RecordRef{refOf(a)}, out.MergedFrom)
	require.Equal(t, []RecordRef{refOf(a)}, out.ReflectedFrom)
	out.Evidence[0] = Evidence{Ref: refOf(b), Polarity: Contradicts}
	out.MergedFrom[0], out.ReflectedFrom[0] = refOf(b), refOf(b)
	read := g.get("o")
	read.Evidence[0].Polarity = Contradicts

	for name, got := range map[string]Record{"Get": g.get("o"), "state": g.state().Records["o"]} {
		require.Equal(t, evidence(Supports, a), got.Evidence, name)
		require.Equal(t, []RecordRef{refOf(a)}, got.MergedFrom, name)
		require.Equal(t, []RecordRef{refOf(a)}, got.ReflectedFrom, name)
	}
}

// 嵌入在锁外进行：调用方在这期间改动自己的切片，写入的仍是调用时给出的引用。
func TestRememberSnapshotsRefsBeforeEmbedding(t *testing.T) {
	var hook func()
	m := newMemory(t, Config{Index: NewMemoryIndex(), Embedder: hookEmbedder{EmbeddingClient: bigramEmbedder{}, before: func(string) { hook() }}, EmbedModel: "bigram"})
	g := &derivedGraph{t: t, m: m, ctx: WithNamespace(context.Background(), "u")}
	hook = func() {}
	a, b := g.record(Record{Kind: KindEpisode, Content: "甲"}), g.record(Record{Kind: KindEpisode, Content: "乙"})
	ev, merged, reflected := evidence(Supports, a), []RecordRef{refOf(a)}, []RecordRef{refOf(a)}
	hook = func() {
		ev[0] = Evidence{Ref: refOf(b), Polarity: Contradicts}
		merged[0], reflected[0] = refOf(b), refOf(b)
	}
	out, err := m.Remember(g.ctx, Record{ID: "o", Kind: KindObservation, Content: "结论", Importance: 0.5, Evidence: ev, MergedFrom: merged, ReflectedFrom: reflected})
	require.NoError(t, err)
	for name, got := range map[string]Record{"返回值": out, "Get": g.get("o")} {
		require.Equal(t, evidence(Supports, a), got.Evidence, name)
		require.Equal(t, []RecordRef{refOf(a)}, got.MergedFrom, name)
		require.Equal(t, []RecordRef{refOf(a)}, got.ReflectedFrom, name)
	}
}

// 只有起点的 observation 按持续至今处理：写入不补终点，起点之后的时间窗能召回它，起点之前的不能。
func TestObservationOccurredIsOngoing(t *testing.T) {
	g := newDerivedGraph(t, Config{})
	a := g.record(Record{Kind: KindEpisode, Content: "甲"})
	o := observation("结论", evidence(Supports, a)...)
	o.Occurred = Interval{From: day(3)}
	o = g.record(o)
	require.Equal(t, Interval{From: day(3)}, o.Occurred)

	for name, tc := range map[string]struct {
		window TimeFilter
		want   bool
	}{
		"起点之后": {TimeFilter{Basis: ByOccurred, From: day(10), To: day(11)}, true},
		"起点之前": {TimeFilter{Basis: ByOccurred, From: day(1), To: day(2)}, false},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := g.m.Recall(g.ctx, Query{Text: "结论", Time: &tc.window})
			require.NoError(t, err)
			require.Equal(t, tc.want, slices.ContainsFunc(got, func(r Scored) bool { return r.Record.ID == o.ID }))
		})
	}
}

func TestRecordCloneCopiesEvidence(t *testing.T) {
	orig := Record{ID: "o", Kind: KindObservation, Evidence: []Evidence{{Ref: RecordRef{ID: "a", Incarnation: 1, ContentRev: 1}, Polarity: Supports}}}
	c := recordKind.clone(orig)
	c.Evidence[0].Polarity = Contradicts
	c.Evidence[0].Ref.ID = "b"
	require.Equal(t, Evidence{Ref: RecordRef{ID: "a", Incarnation: 1, ContentRev: 1}, Polarity: Supports}, orig.Evidence[0])
}

// 空的证据切片规整为 nil，覆盖层里的对象与压缩后解码出来的一致。
func TestEmptyEvidenceNormalized(t *testing.T) {
	g := newDerivedGraph(t, Config{})
	r := g.record(Record{Content: "事实", Evidence: []Evidence{}})
	before := g.state().Records[r.ID]
	require.Nil(t, before.Evidence)
	require.NoError(t, g.m.compact(g.ctx, []string{"u"}, true, true))
	require.Equal(t, before, g.state().Records[r.ID])

	o := g.record(observation("结论", evidence(Contradicts, r)...))
	require.NoError(t, g.m.compact(g.ctx, []string{"u"}, true, true))
	require.Equal(t, evidence(Contradicts, r), g.state().Records[o.ID].Evidence, "证据经编码往返后不变")
}

// 召回行的类别标签就是类型名。
func TestRecallShowsObservation(t *testing.T) {
	g := newDerivedGraph(t, Config{})
	g.record(observation("用户经常加班", evidence(Supports, g.record(Record{Content: "用户周五加班"}))...))
	found, err := g.m.Recall(g.ctx, Query{Kinds: []Kind{KindObservation}})
	require.NoError(t, err)
	require.Equal(t, []string{"用户经常加班"}, contents(found))
	block, err := g.m.RecallBlock(g.ctx, "加班")
	require.NoError(t, err)
	require.True(t, strings.Contains(block, "observation"), block)
}
