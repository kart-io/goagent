package builder

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/tools"
)

func manifestsOf(t *testing.T, events []session.Event) []session.RequestManifest {
	t.Helper()
	var out []session.RequestManifest
	for _, ev := range events {
		if ev.Type != constants.SessionEventRequestManifest {
			continue
		}
		var m session.RequestManifest
		require.NoError(t, json.Unmarshal(ev.Data, &m))
		out = append(out, m)
	}
	return out
}

func runManifestAgent(t *testing.T, record bool, id string) (session.Store, []llm.Message) {
	t.Helper()
	store := session.NewMemoryStore()
	agent, err := Build(context.Background(), allowBare(Spec{
		Client:   newScriptModel(answer("一"), answer("二")),
		Identity: IdentityConfig{SessionID: id},
		Context:  ContextConfig{SessionLog: store, RecordRequestManifest: record, PromptSections: []PromptSection{{Name: "身份", Text: func(PromptScope) string { return "你是助手" }}}},
	}))
	require.NoError(t, err)
	for _, in := range []string{"机密问题一", "机密问题二"} {
		_, err = agent.AsRunnable().Invoke(context.Background(), in)
		require.NoError(t, err)
	}
	msgs, err := session.DeriveMessages(sessionEvents(t, store, id))
	require.NoError(t, err)
	return store, msgs
}

// 默认关闭时不写段清单；开启后每个模型步写一条，只含元数据，且不改变会话视图。
func TestRequestManifestOptIn(t *testing.T) {
	offStore, offMsgs := runManifestAgent(t, false, "off")
	require.Empty(t, manifestsOf(t, sessionEvents(t, offStore, "off")), "默认不记录")

	onStore, onMsgs := runManifestAgent(t, true, "on")
	events := sessionEvents(t, onStore, "on")
	ms := manifestsOf(t, events)
	require.Len(t, ms, 2, "两轮各一个模型步")
	for _, m := range ms {
		require.Equal(t, 0, m.Round)
		require.Equal(t, "system", m.Segments[0].Source)
		require.Equal(t, "history", m.Segments[len(m.Segments)-1].Source)
	}
	// 第二轮的历史段比第一轮多（带上了上一轮的问答）。
	last := func(m session.RequestManifest) session.ManifestSegment { return m.Segments[len(m.Segments)-1] }
	require.Greater(t, last(ms[1]).Messages, last(ms[0]).Messages)

	for _, ev := range events {
		if ev.Type == constants.SessionEventRequestManifest {
			require.False(t, strings.Contains(string(ev.Data), "机密"), "清单不含正文")
		}
	}
	require.Equal(t, offMsgs, onMsgs, "段清单不影响会话视图")
}

// 没有会话日志时开启也不报错、不写任何东西。
func TestRequestManifestWithoutSessionLog(t *testing.T) {
	agent, err := Build(context.Background(), allowBare(Spec{
		Client:  newScriptModel(answer("好")),
		Context: ContextConfig{RecordRequestManifest: true},
	}))
	require.NoError(t, err)
	_, err = agent.AsRunnable().Invoke(context.Background(), "你好")
	require.NoError(t, err)
}

// 来源归类与合并：召回、检索证据、步骤上下文只按位置与正文识别，连续同源合并，字符数按 rune 计。
func TestBuildRequestManifestClassifiesSegments(t *testing.T) {
	msgs := []llm.Message{
		llm.SystemMessage("系统提示"),
		{Role: "user", Content: "目标", Kind: llm.KindAnchor},
		{Role: "assistant", Content: "摘要", Kind: llm.KindSummary},
		llm.UserMessage("你好"),
		llm.Message{Role: "assistant", Content: "你好呀"},
		llm.UserMessage("召回文本"),
		llm.UserMessage("证据甲"),
		llm.UserMessage("证据乙"),
		llm.UserMessage("步骤上下文"),
	}
	m := buildRequestManifest(3, msgs, requestSources{memoryIndex: 5, memoryText: "召回文本", evidence: []llm.Message{llm.UserMessage("证据甲"), llm.UserMessage("证据乙")}, promptCtx: "步骤上下文"})
	require.Equal(t, 3, m.Round)
	var got []string
	for _, s := range m.Segments {
		got = append(got, s.Source)
	}
	require.Equal(t, []string{"system", "anchor", "summary", "history", "memory", "retrieval", "prompt_context"}, got)
	require.Equal(t, session.ManifestSegment{Source: "history", Messages: 2, Chars: 5, Tokens: m.Segments[3].Tokens}, m.Segments[3])
	require.Equal(t, 2, m.Segments[5].Messages, "连续两条证据合并为一段")
	require.Positive(t, m.Segments[3].Tokens)

	empty := buildRequestManifest(0, nil, requestSources{})
	require.NotNil(t, empty.Segments, "空请求编码为 [] 而不是 null")
}

// 正文为空的证据不能吞掉历史里同样空正文的消息（如只带 tool call 的助手消息）。
func TestBuildRequestManifestEmptyEvidenceDoesNotSwallowHistory(t *testing.T) {
	call := llm.ToolCall{ID: "c1", Type: "function"}
	call.Function.Name = "lookup"
	call.Function.Arguments = "{}"
	msgs := []llm.Message{
		llm.UserMessage("查一下订单"),
		{Role: "assistant", ToolCalls: []llm.ToolCall{call}},
		{Role: "tool", ToolCallID: "c1", Content: "已发货"},
	}
	m := buildRequestManifest(0, msgs, requestSources{memoryIndex: -1, evidence: []llm.Message{{Role: "user"}}})
	require.Len(t, m.Segments, 1)
	require.Equal(t, "history", m.Segments[0].Source)
	require.Equal(t, 3, m.Segments[0].Messages)
}

// 持久运行：中断后续写与已完成轮次的重放都不重复写段清单，每个模型步恰好一条。
func TestRequestManifestNotDuplicatedOnDurableReplay(t *testing.T) {
	dir := t.TempDir()
	store, err := session.NewFileStore(dir)
	require.NoError(t, err)
	var calls atomic.Int32
	started := make(chan struct{}, 1)
	tool := tools.NewBaseTool("lookup", "test", `{"type":"object"}`, func(ctx context.Context, _ *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		if calls.Add(1) == 1 {
			started <- struct{}{}
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return &interfaces.ToolOutput{Success: true, Result: "found"}, nil
	}).WithMetadata(interfaces.ToolMetadata{ReadOnly: true})
	build := func(model *scriptModel, st session.Store) *ConfigurableAgent {
		dispatched, err := dispatcherTools(tools.DispatchConfig{MetadataOverrides: map[string]tools.MetadataOverride{"lookup": selfReported(tool)}}, tool)
		require.NoError(t, err)
		agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: dispatched, Identity: IdentityConfig{SessionID: "s", DurableScope: "resume"}, Loop: LoopConfig{MaxIterations: 4}, Context: ContextConfig{SessionLog: st, RecordRequestManifest: true}}))
		require.NoError(t, err)
		return agent
	}
	runCtx := func(ctx context.Context, st session.Store) context.Context {
		return durable.WithJournal(durable.WithExecutionKey(ctx, "run-1"), session.DurableStore(st, "s"))
	}
	rounds := func(st session.Store) []int {
		var out []int
		for _, m := range manifestsOf(t, sessionEvents(t, st, "s")) {
			out = append(out, m.Round)
		}
		return out
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := build(newScriptModel(callTool("c1", "lookup")), store).AsRunnable().Invoke(runCtx(ctx, store), "查")
		done <- err
	}()
	<-started
	cancel()
	require.Error(t, <-done)
	require.Equal(t, []int{0}, rounds(store), "中断前已记录第 0 步")

	reopened, err := session.NewFileStore(dir)
	require.NoError(t, err)
	_, err = build(newScriptModel(answer("答")), reopened).AsRunnable().Invoke(runCtx(context.Background(), reopened), "查")
	require.NoError(t, err)
	require.Equal(t, []int{0, 1}, rounds(reopened), "续写不重复第 0 步，新增第 1 步")

	before := sessionEvents(t, reopened, "s")
	_, err = build(newScriptModel(answer("不应调用")), reopened).AsRunnable().Invoke(runCtx(context.Background(), reopened), "查")
	require.NoError(t, err)
	require.Equal(t, before, sessionEvents(t, reopened, "s"), "已完成轮次重放不写任何事件")
}
