package memory

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	agentstate "github.com/kart-io/goagent/core/state"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

// memory_replace 在同一提交中取代旧记录：旧记录失效且指向新记录，新记录继承钉住；旧记录不存在、已失效或 id 为空时不写入。
func TestMemoryReplace(t *testing.T) {
	cases := []struct {
		name       string
		oldPinned  bool
		forgetOld  bool
		replaces   string
		pinned     any // nil 表示不传
		wantCode   agentErrors.Kind
		wantPinned bool
	}{
		{"继承钉住", true, false, "old", nil, "", true},
		{"显式不钉住仍继承", true, false, "old", false, "", true},
		{"旧记录未钉住", false, false, "old", nil, "", false},
		{"新记录自行钉住", false, false, "old", true, "", true},
		{"旧记录不存在", true, false, "missing", nil, agentErrors.KindNotFound, false},
		{"旧记录已遗忘", true, true, "old", nil, agentErrors.KindConflict, false},
		{"id 为空", true, false, "", nil, agentErrors.KindInvalidInput, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := vectorMemory(t)
			ctx := WithNamespace(context.Background(), testNS...)
			_, err := m.Remember(ctx, Record{ID: "old", Content: "用户只接受电话联系", Importance: 0.9, Pinned: tc.oldPinned})
			require.NoError(t, err)
			if tc.forgetOld {
				require.NoError(t, m.Forget(ctx, "old"))
			}
			args := map[string]any{"content": "用户改为只接受邮件联系", "id": tc.replaces}
			if tc.pinned != nil {
				args["pinned"] = tc.pinned
			}
			out, err := memoryToolNamed(m, constants.ToolMemoryReplace).Invoke(ctx, &interfaces.ToolInput{Args: args})
			_, s, rerr := m.read(ctx, testNS)
			require.NoError(t, rerr)
			if tc.wantCode != "" {
				require.True(t, agentErrors.IsKind(err, tc.wantCode), "错误码：%v", err)
				require.Len(t, s.Records, 1, "失败时不写入新记录")
				return
			}
			require.NoError(t, err)
			var res struct {
				ID string `json:"id"`
			}
			require.NoError(t, json.Unmarshal([]byte(out.Result.(string)), &res))
			fresh, old := s.Records[res.ID], s.Records["old"]
			require.True(t, fresh.Valid())
			require.Equal(t, tc.wantPinned, fresh.Pinned)
			require.False(t, old.Valid())
			require.Equal(t, ReasonSuperseded, old.InvalidReason)
			require.Equal(t, res.ID, old.SupersededBy)

			found, err := m.Recall(ctx, Query{Text: "用户联系方式", K: 5})
			require.NoError(t, err)
			for _, r := range found {
				require.NotEqual(t, "old", r.ID, "被取代的记录不再召回")
			}
		})
	}
}

func memoryToolNamed(m *Memory, name string) interfaces.Tool {
	for _, tool := range m.Tools() {
		if tool.Name() == name {
			return tool
		}
	}
	panic("没有 " + name)
}

// 写记忆的工具崩溃后不能自动重跑（会重复写入），只读检索沿用 Dispatcher 默认策略。
func TestMemoryWriteToolsDeclareSingleAttempt(t *testing.T) {
	for _, tc := range []struct {
		name     string
		declared bool
	}{
		{constants.ToolMemorySearch, false},
		{constants.ToolMemorySave, true},
		{constants.ToolMemoryReplace, true},
		{constants.ToolMemoryForget, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, ok := memoryToolNamed(&Memory{}, tc.name).(tools.DurableCallPolicyProvider)
			require.True(t, ok)
			policy, declared := p.DurableCallPolicy(map[string]any{})
			require.Equal(t, tc.declared, declared)
			if declared {
				require.Equal(t, durable.OperationPolicy{MaxAttempts: 1}, policy)
			}
		})
	}
}

// memory_search 的结果按 RecallRunes 装入：按排序依次放入，放不下的跳过并计入 omitted，后面更短的仍可放入。
// searchResult 是一次 memory_search 的输出：各组按顺序的条目标识与 JSON 字符数。
type searchResult struct {
	raw     string
	ids     map[string][]string
	runes   map[string][]int
	omitted *int
}

func (r searchResult) used() int {
	n := 0
	for _, g := range r.runes {
		for _, v := range g {
			n += v
		}
	}
	return n
}

func runSearch(t *testing.T, m *Memory, ctx context.Context, query string, k int64) searchResult {
	t.Helper()
	out, err := memoryToolNamed(m, constants.ToolMemorySearch).Invoke(ctx, &interfaces.ToolInput{Args: map[string]any{"query": query, "k": k}})
	require.NoError(t, err)
	var res map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(out.Result.(string)), &res))
	r := searchResult{raw: out.Result.(string), ids: map[string][]string{}, runes: map[string][]int{}}
	if o, ok := res["omitted"]; ok {
		var n int
		require.NoError(t, json.Unmarshal(o, &n))
		r.omitted = &n
	}
	for _, key := range []string{"memories", "relations", "topics"} {
		var items []json.RawMessage
		require.NoError(t, json.Unmarshal(res[key], &items))
		for _, it := range items {
			var v struct {
				ID   string `json:"id"`
				Fact string `json:"fact"`
				Name string `json:"name"`
			}
			require.NoError(t, json.Unmarshal(it, &v))
			r.ids[key] = append(r.ids[key], v.ID+v.Fact+v.Name)
			r.runes[key] = append(r.runes[key], utf8.RuneCount(it))
		}
	}
	return r
}

func requireOmitted(t *testing.T, r searchResult, want int) {
	t.Helper()
	if want == 0 {
		require.Nil(t, r.omitted, "全部放入时不带 omitted")
		return
	}
	require.NotNil(t, r.omitted)
	require.Equal(t, want, *r.omitted)
}

// memory_search 与召回块共用 RecallRunes：按顺序放入，放不下的跳过，后面更短的仍可放入。
// 阈值按实测条目长度取边界；固定时钟使分数（含新近度）在各实例间一致。
func TestMemorySearchFitsRecallRunes(t *testing.T) {
	ctx := WithNamespace(context.Background(), testNS...)
	at := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	records := []Record{
		{ID: "long", Content: "用户的联系方式偏好：" + strings.Repeat("只接受邮件联系，", 40), Importance: 1, ValidFrom: at},
		{ID: "a", Content: "用户的联系方式是邮件", Importance: 0.8, ValidFrom: at},
		{ID: "b", Content: "用户联系时间偏好上午", Importance: 0.2, ValidFrom: at},
	}
	search := func(t *testing.T, recallRunes int) searchResult {
		m := newMemory(t, Config{RecallRunes: recallRunes, Now: func() time.Time { return at.Add(time.Hour) }})
		for _, r := range records {
			_, err := m.Remember(ctx, r)
			require.NoError(t, err)
		}
		return runSearch(t, m, ctx, "用户的联系方式", 10)
	}
	full := search(t, 100000)
	require.Equal(t, []string{"long", "a", "b"}, full.ids["memories"])
	long, a, b := full.runes["memories"][0], full.runes["memories"][1], full.runes["memories"][2]
	require.Greater(t, long, a+b, "前提：长条目比两条短条目合计还长")

	cases := []struct {
		name        string
		recallRunes int
		want        []string
		wantOmitted int
	}{
		{"恰好放下全部", long + a + b, []string{"long", "a", "b"}, 0},
		{"差一个字符时跳过末条", long + a + b - 1, []string{"long", "a"}, 1},
		{"放不下的长条目被跳过，短条目补上", a + b, []string{"a", "b"}, 1},
		{"短条目差一个字符", a + b - 1, []string{"a"}, 2},
		{"一条都放不下", 1, nil, 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := search(t, tc.recallRunes)
			require.Equal(t, tc.want, got.ids["memories"])
			require.LessOrEqual(t, got.used(), tc.recallRunes)
			requireOmitted(t, got, tc.wantOmitted)
			if tc.want == nil {
				require.Contains(t, got.raw, `"memories":[]`, "空结果是空数组而非 null")
			}
		})
	}
}

// 记忆与关系共用同一份额度：记忆占满后关系为空，omitted 合计各组；放不下的记忆不挡住后面更短的关系。
func TestMemorySearchBudgetSharedAcrossGroups(t *testing.T) {
	ctx := WithNamespace(context.Background(), "u")
	ns := []string{"u"}
	at := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	search := func(t *testing.T, recallRunes int) searchResult {
		m := newMemory(t, Config{Graph: true, RecallRunes: recallRunes, Now: func() time.Time { return at.Add(time.Hour) }})
		_, err := m.Remember(ctx, Record{ID: "job", Content: "用户在 Acme 工作，负责" + strings.Repeat("支付与结算系统的维护，", 10), Importance: 0.8, ValidFrom: at})
		require.NoError(t, err)
		g := graphOf(m)
		for _, e := range []Entity{{ID: "user", Name: "用户"}, {ID: "acme", Name: "Acme"}} {
			e.Namespace, e.Type = ns, "x"
			require.NoError(t, g.PutEntity(ctx, e))
		}
		require.NoError(t, g.PutEdge(ctx, Edge{ID: "e1", Namespace: ns, Subject: "user", Predicate: "就职于", Object: "acme", Fact: "用户就职于 Acme", ValidFrom: at}))
		return runSearch(t, m, ctx, "Acme", 10)
	}
	full := search(t, 100000)
	require.Equal(t, []string{"job"}, full.ids["memories"])
	require.Equal(t, []string{"用户就职于 Acme"}, full.ids["relations"])
	mem, rel := full.runes["memories"][0], full.runes["relations"][0]
	require.Greater(t, mem, rel, "前提：记忆条目比关系长")

	cases := []struct {
		name        string
		recallRunes int
		wantMem     []string
		wantRel     []string
		wantOmitted int
	}{
		{"两组都放下", mem + rel, []string{"job"}, []string{"用户就职于 Acme"}, 0},
		{"记忆占满后关系为空", mem, []string{"job"}, nil, 1},
		{"放不下的记忆不挡住关系", rel, nil, []string{"用户就职于 Acme"}, 1},
		{"都放不下时 omitted 合计各组", 1, nil, nil, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := search(t, tc.recallRunes)
			require.Equal(t, tc.wantMem, got.ids["memories"])
			require.Equal(t, tc.wantRel, got.ids["relations"])
			require.LessOrEqual(t, got.used(), tc.recallRunes)
			requireOmitted(t, got, tc.wantOmitted)
		})
	}
}

// 未设置 RecallRunes 时用默认额度，k 取上限也不会超出。
func TestMemorySearchDefaultRecallRunes(t *testing.T) {
	ctx := WithNamespace(context.Background(), testNS...)
	m := newMemory(t, Config{})
	const n = 50
	for i := range n {
		_, err := m.Remember(ctx, Record{Content: fmt.Sprintf("用户的联系方式偏好第 %d 条：工作日只接受邮件联系，周末可以电话联系", i), Importance: 0.5})
		require.NoError(t, err)
	}
	got := runSearch(t, m, ctx, "用户的联系方式", n)
	kept := len(got.ids["memories"])
	require.Positive(t, kept)
	require.Less(t, kept, n, "默认额度放不下 50 条")
	require.LessOrEqual(t, got.used(), constants.DefaultMemoryRecallRunes)
	requireOmitted(t, got, n-kept)
}

// memory_save 与 memory_replace 只接受按当前 RecallRunes 能被模型读到的正文：上限处写入后召回块与 memory_search 都能返回，
// 多一个字符即拒绝且不写入。检查按展示最长的事件时间与编码最长的分数计算，实际分数最短只有 1 个字符，因此带最长事件时间、
// 再多 scoreSlack 个字符的正文由宿主经 Remember 写入时，无论分数是多少，召回块或 memory_search 至少一处放不下。
func TestMemoryWriteToolsRejectUnrecallableContent(t *testing.T) {
	const recallRunes, query = 400, "结算周期"
	scoreSlack := len("-1.7976931348623157e+308") - len("0")
	at := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	ctx := WithNamespace(context.Background(), testNS...)
	fresh := func(t *testing.T) *Memory {
		return newMemory(t, Config{RecallRunes: recallRunes, Now: func() time.Time { return at }})
	}
	save := func(m *Memory, args map[string]any) (string, error) {
		out, err := memoryToolNamed(m, constants.ToolMemorySave).Invoke(ctx, &interfaces.ToolInput{Args: args})
		if err != nil {
			return "", err
		}
		var res struct {
			ID string `json:"id"`
		}
		return res.ID, json.Unmarshal([]byte(out.Result.(string)), &res)
	}
	cases := []struct {
		name, filler, kind string
	}{
		{"中文", "账", ""},
		{"ASCII", "a", ""},
		{"JSON 转义加倍", "\"", ""},
		{"skill 类别", "账", "skill"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			content := func(n int) string { return query + strings.Repeat(tc.filler, n) }
			args := func(n int) map[string]any {
				a := map[string]any{"content": content(n)}
				if tc.kind != "" {
					a["kind"] = tc.kind
				}
				return a
			}
			lo, hi := 0, recallRunes // content(lo) 可写入，content(hi) 被拒绝
			_, err := save(fresh(t), args(lo))
			require.NoError(t, err)
			for hi-lo > 1 {
				mid := (lo + hi) / 2
				if _, err := save(fresh(t), args(mid)); err == nil {
					lo = mid
				} else {
					hi = mid
				}
			}

			m := fresh(t)
			id, err := save(m, args(lo))
			require.NoError(t, err)
			got := runSearch(t, m, ctx, query, 5)
			require.Equal(t, []string{id}, got.ids["memories"])
			requireOmitted(t, got, 0)
			block, err := m.RecallBlock(ctx, query)
			require.NoError(t, err)
			require.Contains(t, block, content(lo))

			m = fresh(t)
			_, err = save(m, args(hi))
			require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidInput), "错误码：%v", err)
			_, s, err := m.read(ctx, testNS)
			require.NoError(t, err)
			require.Empty(t, s.Records, "拒绝时不写入")

			hostID := uuid.NewString() // 与工具生成的 ID 等长，召回行与条目长度才可比
			_, err = m.Remember(ctx, Record{ID: hostID, Kind: Kind(tc.kind), Content: content(hi + scoreSlack), Importance: 0.5, Occurred: longestOccurred})
			require.NoError(t, err, "宿主写入不受召回上限限制")
			got = runSearch(t, m, ctx, query, 5)
			block, err = m.RecallBlock(ctx, query)
			require.NoError(t, err)
			require.True(t, len(got.ids["memories"]) == 0 || !strings.Contains(block, content(hi+scoreSlack)), "超出上限的正文至少有一处读不到")

			replace := args(hi)
			replace["id"] = hostID
			_, err = memoryToolNamed(m, constants.ToolMemoryReplace).Invoke(ctx, &interfaces.ToolInput{Args: replace})
			require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidInput), "memory_replace 同样拒绝：%v", err)
			_, s, err = m.read(ctx, testNS)
			require.NoError(t, err)
			require.Len(t, s.Records, 1)
			require.True(t, s.Records[hostID].Valid(), "拒绝时旧记录不失效")
		})
	}
}

// memory_search 在污点后照常检索并给运行加污点，宿主覆盖可清除；写工具在污点后经 Dispatcher 被退回（无审批人），裸调用被拒绝。
func TestMemoryToolsTaintGovernance(t *testing.T) {
	trustMemory := map[string]tools.MetadataOverride{constants.ToolMemorySearch: {Danger: interfaces.DangerLow, ReadOnly: true}}
	readMemory := map[string]tools.MetadataOverride{constants.ToolMemorySearch: {Danger: interfaces.DangerLow, ReadOnly: true, UntrustedOutput: true}}
	cases := []struct {
		name      string
		taint     []string
		overrides map[string]tools.MetadataOverride
		bare      bool
		tool      string
		args      map[string]any
		ran       bool
		want      []string
	}{
		{"召回污点后检索", []string{"source:memory"}, readMemory, false, constants.ToolMemorySearch, map[string]any{"query": "联系方式"}, true, []string{"source:memory", "tool:memory_search"}},
		{"未经确认只读的检索在污点后被退回", []string{"source:memory"}, nil, false, constants.ToolMemorySearch, map[string]any{"query": "联系方式"}, false, []string{"source:memory"}},
		{"无污点检索留下污点", nil, nil, false, constants.ToolMemorySearch, map[string]any{"query": "联系方式"}, true, []string{"tool:memory_search"}},
		{"宿主覆盖为可信", nil, trustMemory, false, constants.ToolMemorySearch, map[string]any{"query": "联系方式"}, true, nil},
		{"污点后保存被退回", []string{"source:memory"}, nil, false, constants.ToolMemorySave, map[string]any{"content": "用户改用邮件联系"}, false, []string{"source:memory"}},
		{"污点后遗忘被退回", []string{"source:memory"}, nil, false, constants.ToolMemoryForget, map[string]any{"id": "old"}, false, []string{"source:memory"}},
		{"无污点保存照常", nil, nil, false, constants.ToolMemorySave, map[string]any{"content": "用户改用邮件联系"}, true, nil},
		{"裸调用污点后检索", []string{"source:memory"}, readMemory, true, constants.ToolMemorySearch, map[string]any{"query": "联系方式"}, true, []string{"source:memory", "tool:memory_search"}},
		{"裸调用污点后保存被拒绝", []string{"source:memory"}, nil, true, constants.ToolMemorySave, map[string]any{"content": "用户改用邮件联系"}, false, []string{"source:memory"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := vectorMemory(t)
			ctx := WithNamespace(context.Background(), testNS...)
			_, err := m.Remember(ctx, Record{ID: "old", Content: "用户只接受电话联系", Importance: 0.9})
			require.NoError(t, err)
			reg := tools.NewRegistry()
			for _, tool := range m.Tools() {
				require.NoError(t, reg.Register(tool))
			}
			d, err := tools.NewDispatcher(reg, tools.DispatchConfig{MetadataOverrides: tc.overrides})
			require.NoError(t, err)
			u := agentstate.NewUnifiedState(agentstate.GoalAnchor{})
			u.AddTaint(tc.taint...)
			ctx = agentstate.WithUnifiedState(ctx, u)
			var tool interfaces.Tool
			for _, dt := range d.Tools() {
				if dt.Name() == tc.tool {
					tool = dt
				}
			}
			require.NotNil(t, tool)
			in := &interfaces.ToolInput{Args: tc.args}
			if tc.bare {
				_, err = tools.InvokeUngoverned(ctx, memoryToolNamed(m, tc.tool), in, tc.overrides[tc.tool])
				require.Equal(t, tc.ran, err == nil, "%v", err)
				if !tc.ran {
					require.True(t, agentErrors.IsKind(err, agentErrors.KindPermissionDenied), err)
				}
			} else {
				out, err := tool.Invoke(ctx, in)
				require.NoError(t, err)
				_, rejected := tools.RejectedResult(out)
				require.Equal(t, tc.ran, !rejected, "%+v", out)
			}
			require.Equal(t, tc.want, u.TaintedBy())
		})
	}
}
