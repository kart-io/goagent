package memory

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/llm"
)

var cst = time.FixedZone("CST", 8*3600)

// cstAt 是东八区 2026 年 3 月第 n 天的某个时分。
func cstAt(n, h, m int) time.Time { return time.Date(2026, 3, n, h, m, 0, 0, cst) }

func cstEndOfDay(n int) time.Time { return cstAt(n+1, 0, 0).Add(-time.Nanosecond) }

// enqueueAt 追加一轮开始于 at 的对话并登记任务。
func (f *commitFixture) enqueueAt(key string, at time.Time) Job {
	from, to := appendTurnAt(f.t, f.sessions, "s", at, false, llm.UserMessage("这一轮的对话"), llm.Message{Role: "assistant", Content: "好的"})
	j := Job{Key: key, Namespace: []string{"u"}, Session: "s", Scope: initialScope, From: from, To: to, TurnSeq: stateOf(f.t, f.m).Seq}
	require.NoError(f.t, f.m.Enqueue(f.ctx, j))
	return j
}

func requireInterval(t *testing.T, want, got Interval, msg string) {
	t.Helper()
	require.True(t, want.From.Equal(got.From) && want.To.Equal(got.To), "%s：期望 %v，得到 %v", msg, want, got)
	require.Equal(t, want.To.IsZero(), got.To.IsZero(), msg)
}

// 抽取结果里的事件时间按对话时间的时区解析成完整区间；写不对的只丢事件时间，候选照常写入。
func TestExtractParsesOccurred(t *testing.T) {
	whole, point := Interval{From: cstAt(5, 0, 0), To: cstEndOfDay(5)}, Interval{From: cstAt(5, 14, 30), To: cstAt(5, 14, 30)}
	tests := []struct {
		name     string
		kind     Kind
		from, to string
		want     Interval
	}{
		{"事实只有日期，持续至今", KindFact, "2026-03-05", "", Interval{From: cstAt(5, 0, 0)}},
		{"事实带时分，持续至今", KindFact, "2026-03-05 14:30", "", Interval{From: cstAt(5, 14, 30)}},
		{"技能只有日期，持续至今", KindSkill, "2026-03-05", "", Interval{From: cstAt(5, 0, 0)}},
		{"技能带时分，持续至今", KindSkill, "2026-03-05 14:30", "", Interval{From: cstAt(5, 14, 30)}},
		{"情景只有日期，补成整天", KindEpisode, "2026-03-05", "", whole},
		{"情景带时分，补成时间点", KindEpisode, "2026-03-05 14:30", "", point},
		{"反思只有日期，补成整天", KindReflection, "2026-03-05", "", whole},
		{"反思带时分，补成时间点", KindReflection, "2026-03-05 14:30", "", point},
		{"事实同日起止是整天", KindFact, "2026-03-05", "2026-03-05", whole},
		{"事实起止相同的时分是时间点", KindFact, "2026-03-05 14:30", "2026-03-05 14:30", point},
		{"终点只有日期取当天最后一刻", KindEpisode, "2026-03-05 14:30", "2026-03-07", Interval{From: cstAt(5, 14, 30), To: cstEndOfDay(7)}},
		{"起点只有日期、终点带时分", KindEpisode, "2026-03-05", "2026-03-06 09:15", Interval{From: cstAt(5, 0, 0), To: cstAt(6, 9, 15)}},
		{"反思跨天的终点保留", KindReflection, "2026-03-05", "2026-03-11", Interval{From: cstAt(5, 0, 0), To: cstEndOfDay(11)}},
		{"事实跨天的终点丢弃，持续至今", KindFact, "2026-03-05", "2026-03-11", Interval{From: cstAt(5, 0, 0)}},
		{"事实终点在次日零点也丢弃", KindFact, "2026-03-05", "2026-03-06 00:00", Interval{From: cstAt(5, 0, 0)}},
		{"技能跨天的终点丢弃，持续至今", KindSkill, "2026-03-05 14:30", "2026-03-06 09:15", Interval{From: cstAt(5, 14, 30)}},
		{"事实同一天内的终点保留", KindFact, "2026-03-05 14:30", "2026-03-05 18:00", Interval{From: cstAt(5, 14, 30), To: cstAt(5, 18, 0)}},
		{"事实起点带时分、终点是同一天的日期", KindFact, "2026-03-05 14:30", "2026-03-05", Interval{From: cstAt(5, 14, 30), To: cstEndOfDay(5)}},
		{"事实终点在当天最后一分钟保留", KindFact, "2026-03-05", "2026-03-05 23:59", Interval{From: cstAt(5, 0, 0), To: cstAt(5, 23, 59)}},
		{"事实跨年的终点丢弃", KindFact, "2026-12-31", "2027-01-01", Interval{From: time.Date(2026, 12, 31, 0, 0, 0, 0, cst)}},
		{"技能终点早于起点，整个不要", KindSkill, "2026-03-05", "2026-03-04", Interval{}},
		{"事实跨天但终点格式错误，整个不要", KindFact, "2026-03-05", "2026-03-11 9点", Interval{}},
		{"两端的空白忽略", KindFact, " 2026-03-05 ", " 2026-03-05\n", whole},
		{"最后一年的最后一天", KindEpisode, "9999-12-31", "", Interval{From: time.Date(9999, 12, 31, 0, 0, 0, 0, cst), To: time.Date(9999, 12, 31, 23, 59, 59, 999999999, cst)}},
		{"都不填", KindFact, "", "", Interval{}},
		{"只有终点", KindFact, "", "2026-03-05", Interval{}},
		{"终点早于起点", KindFact, "2026-03-05", "2026-03-04", Interval{}},
		{"同一天终点的时分早于起点", KindEpisode, "2026-03-05 14:30", "2026-03-05 09:00", Interval{}},
		{"起点格式错误", KindFact, "3月5日", "", Interval{}},
		{"终点格式错误", KindFact, "2026-03-05", "下周", Interval{}},
		{"带秒的写法不接受", KindEpisode, "2026-03-05 14:30:00", "", Interval{}},
		{"不存在的日期", KindFact, "2026-02-30", "", Interval{}},
		{"年份为 0", KindFact, "0000-03-05", "", Interval{}},
	}
	f := newCommitFixture(t, Config{})
	var memories []string
	for i, tt := range tests {
		memories = append(memories, fmt.Sprintf(`{"kind":%q,"content":"第 %d 条：%s","importance":0.5,"occurred_from":%q,"occurred_to":%q}`, tt.kind, i, tt.name, tt.from, tt.to))
	}
	f.extract = `{"memories":[` + strings.Join(memories, ",") + `]}`
	at := cstAt(10, 9, 0)
	f.enqueueAt("k", at)
	_, err := f.m.ProcessPending(f.ctx)
	require.NoError(t, err)
	j := f.job("k")
	require.Equal(t, JobDone, j.Status, j.Error)
	require.Equal(t, len(tests), j.Stats.Records, "事件时间写不对的候选也写入")

	s := f.state()
	for i, tt := range tests {
		r, ok := s.Records[stableID("k", fmt.Sprint(i))]
		require.True(t, ok, tt.name)
		require.True(t, at.Equal(r.ValidFrom), tt.name)
		requireInterval(t, tt.want, r.Occurred, tt.name)
		for _, got := range []time.Time{r.Occurred.From, r.Occurred.To} {
			if _, offset := got.Zone(); !got.IsZero() {
				require.Equal(t, 8*3600, offset, "%s：保留对话时间的时区", tt.name)
			}
		}
	}
}

// 事件时间字段的类型不对时与格式错误同样丢弃该候选的事件时间（null 视作未填），这一轮的其他内容照常抽取。
func TestExtractOccurredWrongTypeIgnored(t *testing.T) {
	f := newCommitFixture(t, Config{})
	f.extract = `{"memories":[
		{"kind":"fact","content":"用户住在上海","importance":0.5,"occurred_from":20260305,"occurred_to":["2026-03-06"]},
		{"kind":"fact","content":"用户养了一只猫","importance":0.5,"occurred_from":null,"occurred_to":{"date":"2026-03-06"}},
		{"kind":"fact","content":"用户喜欢咖啡","importance":0.5,"occurred_from":"2026-03-05","occurred_to":true},
		{"kind":"fact","content":"用户喝乌龙茶","importance":0.5,"occurred_from":"2026-03-05","occurred_to":null}]}`
	f.enqueueAt("k", cstAt(10, 9, 0))
	_, err := f.m.ProcessPending(f.ctx)
	require.NoError(t, err)
	j := f.job("k")
	require.Equal(t, JobDone, j.Status, j.Error)
	s := f.state()
	require.Equal(t, []string{"用户住在上海", "用户养了一只猫", "用户喜欢咖啡", "用户喝乌龙茶"}, validContents(s))
	require.True(t, s.Records[stableID("k", "0")].Occurred.IsZero())
	require.True(t, s.Records[stableID("k", "1")].Occurred.IsZero())
	require.True(t, s.Records[stableID("k", "2")].Occurred.IsZero(), "类型不对的终点丢弃整条事件时间")
	requireInterval(t, Interval{From: cstAt(5, 0, 0)}, s.Records[stableID("k", "3")].Occurred, "null 视作未填")
}

// 次日零点因夏令时不存在时，只有日期的事件时间仍是整天，展示为日期。
func TestExtractOccurredWholeDayBeforeMissingMidnight(t *testing.T) {
	loc, err := time.LoadLocation("America/Sao_Paulo")
	require.NoError(t, err)
	f := newCommitFixture(t, Config{})
	f.extract = `{"memories":[{"kind":"episode","content":"用户搬了家","importance":0.5,"occurred_from":"2018-11-03"}]}`
	f.enqueueAt("k", time.Date(2018, 11, 5, 9, 0, 0, 0, loc))
	_, err = f.m.ProcessPending(f.ctx)
	require.NoError(t, err)
	require.Equal(t, JobDone, f.job("k").Status)
	got := f.state().Records[stableID("k", "0")].Occurred
	requireInterval(t, Interval{From: time.Date(2018, 11, 3, 0, 0, 0, 0, loc), To: time.Date(2018, 11, 3, 23, 59, 59, 999999999, loc)}, got, "整天")
	require.Equal(t, "2018-11-03", occurredText(got))
}

// 抽取出的事件时间经整理的合并更新写入新记录；提交因丢失租约重做时结果相同。
func TestMergeUpdateCarriesExtractedOccurred(t *testing.T) {
	for _, lose := range []bool{false, true} {
		t.Run(fmt.Sprintf("丢失租约=%v", lose), func(t *testing.T) {
			f := newCommitFixture(t, Config{})
			x, err := f.m.Remember(f.ctx, Record{ID: "x", Kind: KindFact, Content: "用户住在上海", Importance: 0.5, Occurred: Interval{From: day(1)}})
			require.NoError(t, err)
			f.extract = `{"memories":[{"kind":"fact","content":"用户住在上海浦东","importance":0.8,"occurred_from":"2026-03-05"}]}`
			f.reconcile = func(string) string { return `{"op":"update","target":"x","content":"用户住在上海浦东"}` }
			f.enqueueAt("k", cstAt(10, 9, 0))
			var saves atomic.Int32
			f.st.h.before = func(op, scope, id string) error {
				if op == "save" && scope != "" && id == headID && saves.Add(1) == 1 && lose {
					return durable.ErrLeaseLost
				}
				return nil
			}
			_, err = f.m.ProcessPending(f.ctx)
			require.NoError(t, err)
			j := f.job("k")
			require.Equal(t, JobDone, j.Status, j.Error)
			require.Equal(t, 1, j.Stats.Records)
			s := f.state()
			require.Equal(t, stableID("k", "0"), s.Records[x.ID].SupersededBy)
			requireInterval(t, Interval{From: cstAt(5, 0, 0)}, s.Records[stableID("k", "0")].Occurred, "候选的事件时间")
		})
	}
}

// 各整理分支的事件时间：合并更新继承目标提交时写明的值，合并进计划记录时候选给了才替换，否定与降级只用候选自己的值。
func TestCommitJobOccurred(t *testing.T) {
	old, given, other := Interval{From: day(1)}, Interval{From: day(3), To: endOfDay(3)}, Interval{From: day(4)}
	fact := func(content string, occurred Interval) candidate {
		return candidate{Kind: KindFact, Content: content, Importance: 0.5, occurred: occurred}
	}
	tests := []struct {
		name      string
		target    Interval  // 已有记录 x 的事件时间
		patch     *Interval // 计划之后、提交之前对 x 的修改
		decisions func(x RecordRef) []decision
		conflicts int
		want      map[string]Interval // 候选下标 → 它那条记录的事件时间
	}{
		{
			name: "合并更新，候选带事件时间", target: old,
			decisions: func(x RecordRef) []decision {
				return []decision{{index: 0, op: opUpdate, target: "x", planned: -1, c: fact("用户住在浦东", given), content: "用户住在上海浦东", shown: []RecordRef{x}}}
			},
			want: map[string]Interval{"0": given},
		},
		{
			name: "合并更新，候选不带，继承目标写明的值", target: old,
			decisions: func(x RecordRef) []decision {
				return []decision{{index: 0, op: opUpdate, target: "x", planned: -1, c: fact("用户住在浦东", Interval{}), content: "用户住在上海浦东", shown: []RecordRef{x}}}
			},
			want: map[string]Interval{"0": old},
		},
		{
			name: "合并更新，候选不带，目标也没写明",
			decisions: func(x RecordRef) []decision {
				return []decision{{index: 0, op: opUpdate, target: "x", planned: -1, c: fact("用户住在浦东", Interval{}), content: "用户住在上海浦东", shown: []RecordRef{x}}}
			},
			want: map[string]Interval{"0": {}},
		},
		{
			name: "目标的事件时间在计划之后改过，继承提交时的值", target: old, patch: &other,
			decisions: func(x RecordRef) []decision {
				return []decision{{index: 0, op: opUpdate, target: "x", planned: -1, c: fact("用户住在浦东", Interval{}), content: "用户住在上海浦东", shown: []RecordRef{x}}}
			},
			want: map[string]Interval{"0": other},
		},
		{
			name: "目标的事件时间在计划之后被清除，不继承", target: old, patch: &Interval{},
			decisions: func(x RecordRef) []decision {
				return []decision{{index: 0, op: opUpdate, target: "x", planned: -1, c: fact("用户住在浦东", Interval{}), content: "用户住在上海浦东", shown: []RecordRef{x}}}
			},
			want: map[string]Interval{"0": {}},
		},
		{
			name: "合并进计划记录，候选带事件时间则替换",
			decisions: func(RecordRef) []decision {
				return []decision{
					{index: 0, op: opAdd, planned: -1, c: fact("用户养了一只猫", given)},
					{index: 1, op: opUpdate, planned: 0, c: fact("猫叫年糕", other), content: "用户养了一只猫，叫年糕", shownPlanned: []int{0}},
				}
			},
			want: map[string]Interval{"0": other},
		},
		{
			name: "合并进持续中的计划记录，候选带单日区间时不覆盖",
			decisions: func(RecordRef) []decision {
				return []decision{
					{index: 0, op: opAdd, planned: -1, c: fact("用户养了一只猫", other)},
					{index: 1, op: opUpdate, planned: 0, c: fact("今天给猫买了猫粮", given), content: "用户养了一只猫，并给猫买了猫粮", shownPlanned: []int{0}},
				}
			},
			want: map[string]Interval{"0": other},
		},
		{
			name: "合并进持续中的计划记录，候选也带持续区间则替换",
			decisions: func(RecordRef) []decision {
				return []decision{
					{index: 0, op: opAdd, planned: -1, c: fact("用户住在上海", old)},
					{index: 1, op: opUpdate, planned: 0, c: fact("用户搬到上海浦东", other), content: "用户住在上海浦东", shownPlanned: []int{0}},
				}
			},
			want: map[string]Interval{"0": other},
		},
		{
			name: "合并进计划记录，候选不带则保持原值",
			decisions: func(RecordRef) []decision {
				return []decision{
					{index: 0, op: opAdd, planned: -1, c: fact("用户养了一只猫", given)},
					{index: 1, op: opUpdate, planned: 0, c: fact("猫叫年糕", Interval{}), content: "用户养了一只猫，叫年糕", shownPlanned: []int{0}},
				}
			},
			want: map[string]Interval{"0": given},
		},
		{
			name: "合并进继承了目标事件时间的计划记录", target: old,
			decisions: func(x RecordRef) []decision {
				return []decision{
					{index: 0, op: opUpdate, target: "x", planned: -1, c: fact("用户住在浦东", Interval{}), content: "用户住在上海浦东", shown: []RecordRef{x}},
					{index: 1, op: opUpdate, planned: 0, c: fact("在浦东张江", Interval{}), content: "用户住在上海浦东张江", shown: []RecordRef{x}, shownPlanned: []int{0}},
				}
			},
			want: map[string]Interval{"0": old},
		},
		{
			name: "否定已有记录，不继承目标的事件时间", target: old,
			decisions: func(x RecordRef) []decision {
				return []decision{{index: 0, op: opInvalidate, target: "x", planned: -1, c: fact("用户住在杭州", Interval{}), shown: []RecordRef{x}}}
			},
			want: map[string]Interval{"0": {}},
		},
		{
			name: "否定已有记录，用候选自己的事件时间", target: old,
			decisions: func(x RecordRef) []decision {
				return []decision{{index: 0, op: opInvalidate, target: "x", planned: -1, c: fact("用户住在杭州", given), shown: []RecordRef{x}}}
			},
			want: map[string]Interval{"0": given},
		},
		{
			name: "否定计划记录，不继承它的事件时间",
			decisions: func(RecordRef) []decision {
				return []decision{
					{index: 0, op: opAdd, planned: -1, c: fact("用户养了一只猫", given)},
					{index: 1, op: opInvalidate, planned: 0, c: fact("用户没有养猫", Interval{}), shownPlanned: []int{0}},
				}
			},
			want: map[string]Interval{"1": {}},
		},
		{
			name: "否定继承了目标事件时间的计划记录，不继承", target: old,
			decisions: func(x RecordRef) []decision {
				return []decision{
					{index: 0, op: opUpdate, target: "x", planned: -1, c: fact("用户住在浦东", Interval{}), content: "用户住在上海浦东", shown: []RecordRef{x}},
					{index: 1, op: opInvalidate, planned: 0, c: fact("用户住在杭州", Interval{}), shown: []RecordRef{x}, shownPlanned: []int{0}},
				}
			},
			want: map[string]Interval{"1": {}},
		},
		{
			name: "降级为新增，不继承目标的事件时间", target: old,
			decisions: func(x RecordRef) []decision {
				return []decision{
					{index: 0, op: opUpdate, target: "x", planned: -1, c: fact("用户住在浦东", Interval{}), content: "用户住在上海浦东", shown: []RecordRef{x}},
					{index: 1, op: opUpdate, target: "x", planned: -1, c: fact("用户在浦东工作", Interval{}), content: "用户住在上海并在浦东工作", shown: []RecordRef{x}},
				}
			},
			conflicts: 1,
			want:      map[string]Interval{"0": old, "1": {}},
		},
		{
			name: "降级为新增，保留候选自己的事件时间", target: old,
			decisions: func(x RecordRef) []decision {
				return []decision{
					{index: 0, op: opInvalidate, target: "x", planned: -1, c: fact("用户住在杭州", Interval{}), shown: []RecordRef{x}},
					{index: 1, op: opUpdate, target: "x", planned: -1, c: fact("用户在浦东工作", given), content: "用户住在上海并在浦东工作", shown: []RecordRef{x}},
				}
			},
			conflicts: 1,
			want:      map[string]Interval{"0": {}, "1": given},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newCommitFixture(t, Config{})
			x, err := f.m.Remember(f.ctx, Record{ID: "x", Kind: KindFact, Content: "用户住在上海", Importance: 0.5, Occurred: tt.target})
			require.NoError(t, err)
			j := f.enqueue("k", false)
			p := &jobPlan{at: day(10), vectors: map[string][]float32{}}
			for _, d := range tt.decisions(refOf(x)) {
				d.id = stableID("k", fmt.Sprint(d.index))
				p.decisions = append(p.decisions, d)
			}
			if tt.patch != nil {
				_, err := f.m.Update(f.ctx, x.ID, x.Revision, Patch{Occurred: tt.patch})
				require.NoError(t, err)
			}
			require.NoError(t, f.m.commitJob(f.ctx, j, p))
			require.Equal(t, tt.conflicts, f.job("k").Stats.Conflicts)
			s := f.state()
			for index, want := range tt.want {
				r, ok := s.Records[stableID("k", index)]
				require.True(t, ok, "候选 %s 的记录", index)
				requireInterval(t, want, r.Occurred, "候选 "+index)
			}
		})
	}
}

// 合并更新没有带上事件时间时，新记录按自己的说话时间回落：早于这一轮的窗口不再命中它，即使被合并的旧记录是更早说的。
func TestMergedRecordWithoutOccurredFallsBackToTurnTime(t *testing.T) {
	f := newCommitFixture(t, Config{})
	now := day(1)
	f.m.now = func() time.Time { return now }
	x := f.remember("x", "用户住在上海")
	before := &TimeFilter{Basis: ByOccurred, From: day(2), To: day(5)}
	require.Equal(t, []string{"x"}, recalledIDs(t, f.m, f.ctx, Query{Text: "用户住在上海", Time: before}))

	now = day(10)
	f.extract = `{"memories":[{"kind":"fact","content":"用户住在上海浦东","importance":0.8}]}`
	f.reconcile = func(string) string { return `{"op":"update","target":"x","content":"用户住在上海浦东"}` }
	f.enqueueAt("k", day(10))
	_, err := f.m.ProcessPending(f.ctx)
	require.NoError(t, err)
	require.Equal(t, JobDone, f.job("k").Status)

	merged := stableID("k", "0")
	s := f.state()
	require.Equal(t, merged, s.Records[x.ID].SupersededBy)
	require.True(t, s.Records[merged].Occurred.IsZero())
	require.Empty(t, recalledIDs(t, f.m, f.ctx, Query{Text: "用户住在上海", Time: before}))
	require.Equal(t, []string{merged}, recalledIDs(t, f.m, f.ctx, Query{Text: "用户住在上海", Time: &TimeFilter{Basis: ByOccurred, From: day(11)}}))
}

// 抽取提示词要求输出事件时间的两个字段，并说明各类型怎么填。
func TestExtractPromptAsksForOccurred(t *testing.T) {
	for _, want := range []string{`"occurred_from":""`, `"occurred_to":""`, "2006-01-02 15:04", "不确定就留空"} {
		require.Contains(t, extractPrompt, want)
	}
}

// 英文对话曾被按提示词的语言写成中文记忆：抽取与社区摘要让模型先写出输入的语言，再用它书写正文。
func TestPromptsKeepInputLanguage(t *testing.T) {
	tests := []struct {
		name   string
		prompt string
		want   []string
	}{
		{name: "抽取", prompt: extractPrompt, want: []string{"一律使用对话原文所用的语言，不要翻译", `{"language":"对话所用的语言","memories":[`, "content 与 keywords 都用这种语言书写"}},
		{name: "社区", prompt: communityPrompt, want: []string{`{"language":"这些关系所用的语言","name":`, "name 与 summary 都用这种语言书写"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, want := range tt.want {
				require.Contains(t, tt.prompt, want)
			}
		})
	}
}

// 模型按提示词在回复里带上 language：它只约束模型，抽取照常写入，记录里没有它。
func TestExtractIgnoresLanguageField(t *testing.T) {
	f := newCommitFixture(t, Config{})
	f.extract = `{"language":"English","memories":[{"kind":"fact","content":"The user lives in Shanghai","keywords":["Shanghai"],"importance":0.8}]}`
	f.enqueueAt("k", day(10))
	_, err := f.m.ProcessPending(f.ctx)
	require.NoError(t, err)
	require.Equal(t, JobDone, f.job("k").Status)
	r, ok := f.state().Records[stableID("k", "0")]
	require.True(t, ok)
	require.Equal(t, "The user lives in Shanghai", r.Content)
	require.Equal(t, []string{"Shanghai"}, r.Keywords)
}
