package builder

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder/contextpolicy"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/tools"
)

func pipelineTools(t *testing.T, p *tools.Pipeline) []interfaces.Tool {
	t.Helper()
	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(tools.NewBaseTool("lookup", "test", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		return &interfaces.ToolOutput{Success: true, Result: "found"}, nil
	})))
	d, err := tools.NewDispatcher(reg, tools.DispatchConfig{Pipeline: p})
	require.NoError(t, err)
	return d.Tools()
}

// contextPipeline 的调用后钩子按参数 k 给出附加上下文：非持久运行没有 CallID。
func contextPipeline(notes map[string][]string) *tools.Pipeline {
	return &tools.Pipeline{Post: []tools.PostRule{{Spec: tools.HookSpec{Name: "post-0"}, Hook: func(_ context.Context, c *tools.Call, _ *interfaces.ToolOutput) (tools.PostDecision, error) {
		k, _ := c.Args["k"].(string)
		return tools.PostDecision{AdditionalContext: notes[k]}, nil
	}}}}
}

// contextTools 是带 contextPipeline 的 lookup 工具；concurrent 时声明可并发。
func contextTools(t *testing.T, notes map[string][]string, concurrent bool) []interfaces.Tool {
	t.Helper()
	var tool interfaces.Tool = tools.NewBaseTool("lookup", "test", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		return &interfaces.ToolOutput{Success: true, Result: "found"}, nil
	})
	if concurrent {
		tool = concurrentBase{tool.(*tools.BaseTool)}
	}
	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(tool))
	d, err := tools.NewDispatcher(reg, tools.DispatchConfig{Pipeline: contextPipeline(notes), MetadataOverrides: map[string]tools.MetadataOverride{"lookup": selfReported(tool)}})
	require.NoError(t, err)
	return d.Tools()
}

// toolMessage 返回请求中指定调用的 tool 消息。
func toolMessage(t *testing.T, messages []llm.Message, callID string) llm.Message {
	t.Helper()
	for _, m := range messages {
		if m.Role == "tool" && m.ToolCallID == callID {
			return m
		}
	}
	t.Fatalf("请求中没有调用 %s 的 tool 消息", callID)
	return llm.Message{}
}

// 审批调用携带 Agent 的会话 ID。
func TestPipelineCarriesSession(t *testing.T) {
	var session string
	p := &tools.Pipeline{Pre: []tools.PreRule{{Spec: tools.HookSpec{Name: "pre-0"}, Hook: func(_ context.Context, c *tools.Call) (tools.PreDecision, error) {
		session = c.SessionID
		return tools.PreDecision{}, nil
	}}}}
	agent, err := Build(context.Background(), allowBare(Spec{Client: answerModel(nativeCall("c1", "lookup", "{}")), Tools: pipelineTools(t, p), Identity: IdentityConfig{SessionID: "sess-1"}, Loop: LoopConfig{MaxIterations: 3}}))
	require.NoError(t, err)
	_, err = agent.AsRunnable().Invoke(context.Background(), "question")
	require.NoError(t, err)
	require.Equal(t, "sess-1", session)
}

// 附加上下文并入产生它的那次调用的 tool 消息，不再追加 user 消息；非空时按来源打污点，同批后续的写调用需审批。
func TestToolAdditionalContext(t *testing.T) {
	tests := []struct {
		name     string
		notes    map[string][]string
		trusted  []ContextSource
		parallel bool
		want     map[string]string
		taint    []string
	}{
		{
			name:  "只并入对应调用",
			notes: map[string][]string{"c1": {"lint passed", "2 files changed"}},
			want:  map[string]string{"c1": "found\n\n[工具附加上下文]\n- lint passed\n- 2 files changed", "c2": `{"error":"rejected","message":"lookup requires approval but no approver is available"}`},
			taint: []string{"source:tool-context"},
		},
		{
			name:  "被拒结果也并入附加上下文",
			notes: map[string][]string{"c1": {"first"}, "c2": {"second"}},
			want:  map[string]string{"c1": "found\n\n[工具附加上下文]\n- first", "c2": `{"error":"rejected","message":"lookup requires approval but no approver is available"}` + "\n\n[工具附加上下文]\n- second"},
			taint: []string{"source:tool-context"},
		},
		{
			name:     "并行执行各自并入，同批不受本批污点约束",
			notes:    map[string][]string{"c1": {"first"}, "c2": {"second"}},
			parallel: true,
			want:     map[string]string{"c1": "found\n\n[工具附加上下文]\n- first", "c2": "found\n\n[工具附加上下文]\n- second"},
			taint:    []string{"source:tool-context"},
		},
		{
			name:    "工具附加上下文可信",
			notes:   map[string][]string{"c2": {"lint passed"}},
			trusted: []ContextSource{ContextSourceToolContext},
			want:    map[string]string{"c1": "found", "c2": "found\n\n[工具附加上下文]\n- lint passed"},
		},
		{
			name:    "仅其他来源可信",
			notes:   map[string][]string{"c1": {"lint passed"}},
			trusted: []ContextSource{ContextSourceRetrieval, ContextSourceMemory},
			want:    map[string]string{"c1": "found\n\n[工具附加上下文]\n- lint passed", "c2": `{"error":"rejected","message":"lookup requires approval but no approver is available"}`},
			taint:   []string{"source:tool-context"},
		},
		{
			name: "无附加上下文",
			want: map[string]string{"c1": "found", "c2": "found"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			model := answerModel(nativeCall("c1", "lookup", `{"k":"c1"}`), nativeCall("c2", "lookup", `{"k":"c2"}`))
			agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: contextTools(t, tt.notes, tt.parallel), Loop: LoopConfig{MaxIterations: 3, ParallelToolCalls: map[bool]int{true: 2}[tt.parallel]}, Context: ContextConfig{TrustedSources: tt.trusted}}))
			require.NoError(t, err)
			out, err := agent.AsRunnable().Invoke(context.Background(), "question")
			require.NoError(t, err)
			require.Equal(t, "答", out.Result)

			second := model.requests[1].Messages
			for id, content := range tt.want {
				require.Equal(t, content, toolMessage(t, second, id).Content)
			}
			last := second[len(second)-1]
			require.Equal(t, "tool", last.Role, "批末不再追加 user 消息")
			require.Equal(t, "c2", last.ToolCallID)
			require.Equal(t, tt.taint, agent.GetState().TaintedBy())
		})
	}
}

// return_direct 的答案只取工具正文，附加上下文仍打污点。
func TestReturnDirectExcludesAdditionalContext(t *testing.T) {
	model := answerModel(nativeCall("c1", "lookup", `{"k":"c1"}`))
	agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: pipelineTools(t, contextPipeline(map[string][]string{"c1": {"lint passed"}})), Loop: LoopConfig{MaxIterations: 1, ReturnDirectTools: []string{"lookup"}}}))
	require.NoError(t, err)
	out, err := agent.AsRunnable().Invoke(context.Background(), "question")
	require.NoError(t, err)
	require.Equal(t, "found", out.Result)
	require.Len(t, model.requests, 1)
	require.Equal(t, []string{"source:tool-context"}, agent.GetState().TaintedBy())
}

// offload 按含附加段的总长度判断，整条 tool 消息一起换成引用。
func TestOffloadIncludesAdditionalContext(t *testing.T) {
	store := &recordingStore{ResultStore: contextpolicy.NewMemoryStore()}
	offload := newOffload(t, contextpolicy.OffloadConfig{Store: store, MaxToolResultRunes: 10, KeepRecentToolRounds: 1})
	notes := map[string][]string{"a": {"lint passed"}}
	model := nativeModel(toolCalls(nativeCall("a", "lookup", `{"k":"a"}`)), toolCalls(nativeCall("b", "lookup", `{"k":"b"}`)), finalAnswer("答"))
	agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: append(pipelineTools(t, contextPipeline(notes)), offload), Loop: LoopConfig{MaxIterations: 4}, Context: ContextConfig{Offloads: []*contextpolicy.Offload{offload}, TrustedSources: []ContextSource{ContextSourceToolContext}}}))
	require.NoError(t, err)
	_, err = agent.AsRunnable().Invoke(context.Background(), "question")
	require.NoError(t, err)
	require.Len(t, model.requests, 3)
	ref := toolMessage(t, model.requests[2].Messages, "a").Content
	require.Contains(t, ref, `"context_result"`)
	require.Equal(t, []string{"found\n\n[工具附加上下文]\n- lint passed"}, store.put, "附加段随结果一起落盘")
	require.Equal(t, "found", toolMessage(t, model.requests[2].Messages, "b").Content, "正文未超限的结果保留原文")
	require.EqualValues(t, 1, offload.Stats()["offloaded_results"])
}

// PreStop 终止整个运行，不再请求模型。
func TestPipelineStopAbortsRun(t *testing.T) {
	p := &tools.Pipeline{Pre: []tools.PreRule{{Spec: tools.HookSpec{Name: "pre-0"}, Hook: func(context.Context, *tools.Call) (tools.PreDecision, error) {
		return tools.PreDecision{Kind: tools.PreStop, Feedback: "budget exhausted"}, nil
	}}}}
	model := answerModel(nativeCall("c1", "lookup", "{}"))
	agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: pipelineTools(t, p), Loop: LoopConfig{MaxIterations: 3}}))
	require.NoError(t, err)
	_, err = agent.AsRunnable().Invoke(context.Background(), "question")
	var stop *tools.StopError
	require.ErrorAs(t, err, &stop)
	require.Len(t, model.requests, 1)
}

// 拒绝作为工具结果交给模型，运行继续。
func TestPipelineDenyContinuesRun(t *testing.T) {
	p := &tools.Pipeline{Pre: []tools.PreRule{{Spec: tools.HookSpec{Name: "pre-0"}, Hook: func(context.Context, *tools.Call) (tools.PreDecision, error) {
		return tools.PreDecision{Kind: tools.PreDeny, Feedback: "use search instead"}, nil
	}}}}
	model := answerModel(nativeCall("c1", "lookup", "{}"))
	agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: pipelineTools(t, p), Loop: LoopConfig{MaxIterations: 3}}))
	require.NoError(t, err)
	out, err := agent.AsRunnable().Invoke(context.Background(), "question")
	require.NoError(t, err)
	require.Equal(t, "答", out.Result)
	second := model.requests[1].Messages
	require.Contains(t, second[len(second)-1].Content, "use search instead")
}

// recordingStore 记录写入的原文。
type recordingStore struct {
	contextpolicy.ResultStore
	put []string
}

func (s *recordingStore) PutIfAbsent(ctx context.Context, ref contextpolicy.Ref, data []byte) error {
	s.put = append(s.put, string(data))
	return s.ResultStore.PutIfAbsent(ctx, ref, data)
}

// 持久运行重放时，工具结果连同附加上下文从日志取回，钩子不重跑，污点照样打上。
func TestReplayedToolKeepsAdditionalContextTaint(t *testing.T) {
	file, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "one"), file)
	var hooks int
	pipeline := &tools.Pipeline{Post: []tools.PostRule{{Spec: tools.HookSpec{Name: "post-0"}, Hook: func(context.Context, *tools.Call, *interfaces.ToolOutput) (tools.PostDecision, error) {
		hooks++
		return tools.PostDecision{AdditionalContext: []string{"lint passed"}}, nil
	}}}}
	run := func(model *nativeEventModel) *ConfigurableAgent {
		agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: pipelineTools(t, pipeline), Identity: IdentityConfig{DurableScope: "replay"}, Loop: LoopConfig{MaxIterations: 3}}))
		require.NoError(t, err)
		out, err := agent.AsRunnable().Invoke(ctx, "question")
		require.NoError(t, err)
		require.Equal(t, "答", out.Result)
		return agent
	}
	first := answerModel(nativeCall("c1", "lookup", "{}"))
	require.Equal(t, []string{"source:tool-context"}, run(first).GetState().TaintedBy())
	require.Equal(t, "found\n\n[工具附加上下文]\n- lint passed", toolMessage(t, first.requests[1].Messages, "c1").Content)

	replayed := nativeModel()
	agent := run(replayed)
	require.Empty(t, replayed.requests, "前提：第二次是重放，没有请求模型")
	require.Equal(t, 1, hooks, "钩子不重跑")
	require.Equal(t, []string{"source:tool-context"}, agent.GetState().TaintedBy())
}
