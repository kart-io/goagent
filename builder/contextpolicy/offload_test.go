package contextpolicy

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/tools"
)

func toolRound(id, name string) llm.Message {
	call := llm.ToolCall{ID: id, Type: "function"}
	call.Function.Name, call.Function.Arguments = name, "{}"
	return llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{call}}
}

// 模型抄错引用键时不能中止执行：返回可读的错误结果和合法键，正确键仍可读取；新实例按同一对话得到逐字节相同的引用，
// 并且只有从对话重建引用表（Track）后才能读取。
func TestOffloadAliasStableAndMissRecoverable(t *testing.T) {
	file, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	results, err := NewDurableResultStore(file)
	require.NoError(t, err)
	ctx := WithResultScope(durable.WithJournal(durable.WithExecutionKey(context.Background(), "exec"), file), "exec")
	newPolicy := func() *Offload {
		p, err := NewOffload(OffloadConfig{Store: results, MaxToolResultRunes: 10, ReadPageRunes: 5})
		require.NoError(t, err)
		return p
	}
	messages := []llm.Message{{Role: constants.RoleUser, Content: "q"}, toolRound("c1", "fetch"), {Role: "tool", ToolCallID: "c1", Content: strings.Repeat("x", 50)}}
	p := newPolicy()
	out, err := p.Reduce(ctx, messages, false)
	require.NoError(t, err)
	var shown struct {
		Key string `json:"context_result"`
	}
	require.NoError(t, json.Unmarshal([]byte(out[2].Content), &shown))
	require.Equal(t, "r1", shown.Key)
	require.Equal(t, strings.Repeat("x", 50), messages[2].Content, "不修改调用方的对话")

	resumed := newPolicy()
	again, err := resumed.Reduce(ctx, messages, false)
	require.NoError(t, err)
	require.Equal(t, out, again, "同一对话的结果逐字节一致")

	read := func(p *Offload, key string) map[string]any {
		got, err := p.Invoke(ctx, &interfaces.ToolInput{Args: map[string]any{"key": key, "offset": float64(0)}})
		require.NoError(t, err)
		require.True(t, got.Success)
		var body map[string]any
		require.NoError(t, json.Unmarshal([]byte(got.Result.(string)), &body))
		return body
	}
	require.Equal(t, "xxxxx", read(p, "r1")["text"])
	for _, bad := range []string{"r2", "R1", " r1", "", out[2].Content} {
		body := read(p, bad)
		require.Equal(t, "unknown context_result key", body["error"], bad)
		require.Equal(t, []any{"r1"}, body["valid_keys"], bad)
		require.NotContains(t, body, "text", bad)
	}
	fresh := newPolicy()
	require.Equal(t, "unknown context_result key", read(fresh, "r1")["error"], "引用表属于实例")
	fresh.Track(ctx, out)
	require.Equal(t, "xxxxx", read(fresh, "r1")["text"], "从对话中的引用重建")
	other := WithResultScope(ctx, "other")
	got, err := fresh.Invoke(other, &interfaces.ToolInput{Args: map[string]any{"key": "r1"}})
	require.NoError(t, err)
	require.Contains(t, got.Result, "unknown context_result key", "引用表按结果作用域区分")
}

// 改写只换掉较早的长结果：保留工具调用配对、最近 KeepRecentToolRounds 轮（整轮）与排除的工具；已换成引用的结果不再处理；
// final 时还原原文。
func TestOffloadReduce(t *testing.T) {
	ctx := WithResultScope(context.Background(), "exec")
	p, err := NewOffload(OffloadConfig{Store: NewMemoryStore(), MaxToolResultRunes: 1, KeepRecentToolRounds: 1, ExcludeTools: []string{"secret"}})
	require.NoError(t, err)
	round := toolRound("a", "secret")
	round.ToolCalls = append(round.ToolCalls, toolRound("b", "lookup").ToolCalls...)
	round.ReasoningContent = "reason"
	latest := toolRound("c", "lookup")
	latest.ToolCalls = append(latest.ToolCalls, toolRound("d", "lookup").ToolCalls...)
	messages := []llm.Message{
		llm.SystemMessage("instructions"), round,
		{Role: "tool", ToolCallID: "a", Content: "excluded"},
		{Role: "tool", ToolCallID: "b", Content: "old result"},
		latest,
		{Role: "tool", ToolCallID: "c", Content: "latest one"},
		{Role: "tool", ToolCallID: "d", Content: "latest two"},
	}
	out, err := p.Reduce(ctx, messages, false)
	require.NoError(t, err)
	require.Equal(t, messages[:3], out[:3])
	require.Equal(t, "b", out[3].ToolCallID)
	require.Contains(t, out[3].Content, `"context_result":"r1"`)
	require.Equal(t, messages[4:], out[4:], "最近一轮整轮保留")

	again, err := p.Reduce(ctx, out, false)
	require.NoError(t, err)
	require.Equal(t, out, again)
	require.EqualValues(t, 1, p.Stats()["offloaded_results"])

	restored, err := p.Reduce(ctx, out, true)
	require.NoError(t, err)
	require.Equal(t, messages, restored)

	_, err = p.Reduce(context.Background(), messages, false)
	require.ErrorContains(t, err, "scope")
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = p.Invoke(cancelled, &interfaces.ToolInput{Args: map[string]any{"key": "r1"}})
	require.ErrorIs(t, err, context.Canceled)
}

// offset 越界与未知键一致：直接调用和经 Dispatcher（未开启参数错误恢复）调用都返回合法范围，不中止执行。
func TestOffloadInvalidOffsetRecoverable(t *testing.T) {
	ctx := WithResultScope(context.Background(), "exec")
	p, err := NewOffload(OffloadConfig{Store: NewMemoryStore(), MaxToolResultRunes: 10, ReadPageRunes: 5})
	require.NoError(t, err)
	_, err = p.Reduce(ctx, []llm.Message{toolRound("c1", "fetch"), {Role: "tool", ToolCallID: "c1", Content: strings.Repeat("x", 50)}}, false)
	require.NoError(t, err)
	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(p))
	d, err := tools.NewDispatcher(reg, tools.DispatchConfig{})
	require.NoError(t, err)
	for name, invoke := range map[string]func(*interfaces.ToolInput) (*interfaces.ToolOutput, error){
		"直接调用":         func(in *interfaces.ToolInput) (*interfaces.ToolOutput, error) { return p.Invoke(ctx, in) },
		"经 Dispatcher": func(in *interfaces.ToolInput) (*interfaces.ToolOutput, error) { return d.Tools()[0].Invoke(ctx, in) },
	} {
		out, err := invoke(&interfaces.ToolInput{Args: map[string]any{"key": "r1", "offset": float64(51)}})
		require.NoError(t, err, name)
		require.True(t, out.Success, name)
		require.JSONEq(t, `{"error":"invalid offset","min_offset":0,"max_offset":50}`, out.Result.(string), name)
		out, err = invoke(&interfaces.ToolInput{Args: map[string]any{"key": "r1", "offset": float64(50)}})
		require.NoError(t, err, name)
		require.Contains(t, out.Result, `"done":true`, name)
	}
}

// final 轮引用已不可读：卸载总量超过 MaxFinalRestoreTokens 时，最近的结果优先原样还原，其余换成内联的首尾截断原文，
// 还原内容合计不超预算（预算须够每条留下省略标记）；同一对话两次还原逐字节一致；0 表示不限。
func TestOffloadFinalRestoreBudget(t *testing.T) {
	ctx := WithResultScope(context.Background(), "exec")
	bodies := []string{
		"OLD-HEAD" + strings.Repeat("a", 600) + "OLD-TAIL",
		"MID-HEAD" + strings.Repeat("中", 200) + "MID-TAIL",
		"NEW-HEAD" + strings.Repeat("c", 150) + "NEW-TAIL",
	}
	var messages []llm.Message
	for i, b := range bodies {
		id := string(rune('a' + i))
		messages = append(messages, toolRound(id, "fetch"), llm.Message{Role: "tool", ToolCallID: id, Content: b})
	}
	tokens := func(s string) int { return EstimateTokens(llm.Message{Content: s}) - 4 }

	for _, tc := range []struct {
		name   string
		budget int
		full   []bool // 每条结果是否原样还原
	}{
		{"不限", 0, []bool{true, true, true}},
		{"预算足够", 2000, []bool{true, true, true}},
		{"只够最近一条", 120, []bool{false, false, true}},
		{"一条都不够", 50, []bool{false, false, false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := NewOffload(OffloadConfig{Store: NewMemoryStore(), MaxToolResultRunes: 10, MaxFinalRestoreTokens: tc.budget})
			require.NoError(t, err)
			out, err := p.Reduce(ctx, messages, false)
			require.NoError(t, err)
			restored, err := p.Reduce(ctx, out, true)
			require.NoError(t, err)
			again, err := p.Reduce(ctx, out, true)
			require.NoError(t, err)
			require.Equal(t, restored, again, "同一对话逐字节一致")

			used := 0
			for i, b := range bodies {
				got := restored[2*i+1].Content
				used += tokens(got)
				if tc.full[i] {
					require.Equal(t, b, got)
					continue
				}
				require.NotContains(t, got, `"context_result"`, "final 轮不留不可读的引用")
				require.Contains(t, got, "已省略")
				if tc.budget >= 120 {
					require.True(t, strings.HasPrefix(got, b[:4]), "保留开头：%q", got)
					require.True(t, strings.HasSuffix(got, b[len(b)-4:]), "保留结尾：%q", got)
				}
			}
			if tc.budget > 0 {
				require.LessOrEqual(t, used, tc.budget, "还原内容合计不超预算")
			}
		})
	}

	_, err := NewOffload(OffloadConfig{Store: NewMemoryStore(), MaxToolResultRunes: 10, MaxFinalRestoreTokens: -1})
	require.Error(t, err)
	a, _ := NewOffload(OffloadConfig{Store: NewMemoryStore(), MaxToolResultRunes: 10})
	b, _ := NewOffload(OffloadConfig{Store: NewMemoryStore(), MaxToolResultRunes: 10, MaxFinalRestoreTokens: 100})
	require.NotEqual(t, a.Identity(), b.Identity(), "预算进入配置身份")
}

// 作用域已释放或墓碑已回收时，读取与最终还原给出说明而不中止执行；其他存储错误照常返回。
func TestOffloadReleasedEvidenceDegrades(t *testing.T) {
	store := NewMemoryStore()
	p, err := NewOffload(OffloadConfig{Store: store, MaxToolResultRunes: 3})
	require.NoError(t, err)
	ctx := WithResultScope(context.Background(), "run")
	call := llm.ToolCall{ID: "a"}
	call.Function.Name = "lookup"
	out, err := p.Reduce(ctx, []llm.Message{
		llm.UserMessage("问"),
		{Role: "assistant", ToolCalls: []llm.ToolCall{call}},
		{Role: "tool", ToolCallID: "a", Content: "很长的查询证据"},
	}, false)
	require.NoError(t, err)
	require.NoError(t, store.Release(ctx, "run"))

	read := func() {
		t.Helper()
		got, err := p.Invoke(ctx, &interfaces.ToolInput{Args: map[string]any{"key": "r1"}})
		require.NoError(t, err)
		require.True(t, got.Success)
		require.Contains(t, got.Result, "released")
		restored, err := p.Reduce(ctx, out, true)
		require.NoError(t, err)
		require.Equal(t, releasedNote, restored[2].Content)
		require.Equal(t, llm.KindNone, restored[2].Kind)
	}
	read()
	require.NoError(t, store.PruneReleased(ctx, 0))
	read()

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = p.Invoke(canceled, &interfaces.ToolInput{Args: map[string]any{"key": "r1"}})
	require.ErrorIs(t, err, context.Canceled)
}

// 压缩删掉较早轮次后轮次重新计数，服务商又复用调用 ID 时，新结果另存一份而不是中止执行，两份原文都能读回；
// 作用域释放后仍拒绝写入。
func TestOffloadReusedToolCallIDAfterCompaction(t *testing.T) {
	store := NewMemoryStore()
	p, err := NewOffload(OffloadConfig{Store: store, MaxToolResultRunes: 10})
	require.NoError(t, err)
	ctx := WithResultScope(context.Background(), "run")
	reduce := func(content string) Ref {
		out, err := p.Reduce(ctx, []llm.Message{toolRound("call_0", "fetch"), {Role: "tool", ToolCallID: "call_0", Content: content}}, false)
		require.NoError(t, err)
		_, ref, ok := parse("run", out[1])
		require.True(t, ok)
		return ref
	}
	first, second := strings.Repeat("甲", 50), strings.Repeat("乙", 50)
	refs := []Ref{reduce(first), reduce(second)}
	require.Equal(t, refs[1], reduce(second), "重复调用得到同一引用")
	for i, want := range []string{first, second} {
		data, err := store.Get(ctx, refs[i])
		require.NoError(t, err)
		require.Equal(t, want, string(data))
	}
	require.NoError(t, p.Release(ctx))
	_, err = p.Reduce(ctx, []llm.Message{toolRound("call_0", "fetch"), {Role: "tool", ToolCallID: "call_0", Content: first}}, false)
	require.ErrorIs(t, err, ErrResultScopeReleased)
}

// 压缩删光旧引用后别名继续递增：摘要里提到的 r1 仍指向原来的证据；从回放的对话重建引用表的实例得到相同别名。
func TestOffloadAliasNotReusedAfterFullCompaction(t *testing.T) {
	store := NewMemoryStore()
	p, err := NewOffload(OffloadConfig{Store: store, MaxToolResultRunes: 10})
	require.NoError(t, err)
	ctx := WithResultScope(context.Background(), "run")
	first, err := p.Reduce(ctx, []llm.Message{toolRound("c1", "fetch"), {Role: "tool", ToolCallID: "c1", Content: strings.Repeat("甲", 50)}}, false)
	require.NoError(t, err)
	alias, old, ok := parse("run", first[1])
	require.True(t, ok)
	require.Equal(t, "r1", alias)

	resumed, err := NewOffload(OffloadConfig{Store: store, MaxToolResultRunes: 10})
	require.NoError(t, err)
	resumed.Track(ctx, first)
	compacted := []llm.Message{SummaryMessage("订单原文见 r1"), toolRound("c2", "fetch"), {Role: "tool", ToolCallID: "c2", Content: strings.Repeat("乙", 50)}}
	for _, o := range []*Offload{p, resumed} {
		out, err := o.Reduce(ctx, compacted, false)
		require.NoError(t, err)
		alias, _, ok = parse("run", out[2])
		require.True(t, ok)
		require.Equal(t, "r2", alias)
		require.Equal(t, old, o.tables["run"]["r1"])
		again, err := o.Reduce(ctx, compacted, false)
		require.NoError(t, err)
		require.Equal(t, out, again, "重复调用逐字节一致")
	}
}

// 新实例从未见过被压缩掉的引用时，按摘要、正文与旧读取调用中提到的编号继续，不重新从 r1 编号。
func TestOffloadAliasSkipsMentionedAliases(t *testing.T) {
	read := toolRound("c0", constants.ToolReadContextResult)
	read.ToolCalls[0].Function.Arguments = `{"ref":"r4"}`
	for _, c := range []struct {
		name  string
		first llm.Message
		want  string
	}{
		{"摘要", SummaryMessage("订单原文见 r1"), "r2"},
		{"正文", llm.Message{Role: "assistant", Content: "依据 r3 与 r2 得出结论"}, "r4"},
		{"读取调用", read, "r5"},
		{"用户文本不计", llm.UserMessage("请看 r7"), "r1"},
		{"超大编号不计", SummaryMessage("r99999999999999999999 与 order12"), "r1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, err := NewOffload(OffloadConfig{Store: NewMemoryStore(), MaxToolResultRunes: 10})
			require.NoError(t, err)
			ctx := WithResultScope(context.Background(), "run")
			messages := []llm.Message{c.first, toolRound("c2", "fetch"), {Role: "tool", ToolCallID: "c2", Content: strings.Repeat("乙", 50)}}
			out, err := p.Reduce(ctx, messages, false)
			require.NoError(t, err)
			alias, _, ok := parse("run", out[2])
			require.True(t, ok)
			require.Equal(t, c.want, alias)
			again, err := p.Reduce(ctx, messages, false)
			require.NoError(t, err)
			require.Equal(t, out, again, "重复调用逐字节一致")
		})
	}
}
