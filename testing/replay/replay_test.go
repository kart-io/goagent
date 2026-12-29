package replay_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/codec/json"
	shared "github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/testing/replay"
	"github.com/kart-io/goagent/tools"
)

// model 按顺序给出回合，记录调用次数；回合用尽时报错。
type model struct {
	mu    sync.Mutex
	turns []*llm.StreamChunk
	calls int
}

func say(text string) *llm.StreamChunk {
	return &llm.StreamChunk{Delta: text, Done: true, FinishReason: "stop"}
}

func call(id string) *llm.StreamChunk {
	tc := llm.ToolCall{ID: id, Type: "function"}
	tc.Function.Name, tc.Function.Arguments = "lookup", `{"q":"x"}`
	return &llm.StreamChunk{Done: true, FinishReason: "tool_calls", ToolCalls: []llm.ToolCall{tc}}
}

func (m *model) CompleteToolsStream(context.Context, *llm.CompletionRequest, []interfaces.Tool) (<-chan *llm.StreamChunk, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.calls >= len(m.turns) {
		return nil, fmt.Errorf("多余的模型请求 %d", m.calls)
	}
	ch := make(chan *llm.StreamChunk, 1)
	ch <- m.turns[m.calls]
	m.calls++
	close(ch)
	return ch, nil
}

func (m *model) Complete(context.Context, *llm.CompletionRequest) (*llm.CompletionResponse, error) {
	return nil, errors.New("unused")
}

func (m *model) Chat(context.Context, []llm.Message) (*llm.CompletionResponse, error) {
	return nil, errors.New("unused")
}
func (*model) Provider() shared.Provider { return shared.ProviderCustom }
func (*model) IsAvailable() bool         { return true }
func (m *model) CompleteStream(context.Context, *llm.CompletionRequest) (<-chan *llm.StreamChunk, error) {
	return nil, errors.New("unused")
}

func (m *model) ChatStream(context.Context, []llm.Message) (<-chan *llm.StreamChunk, error) {
	return nil, errors.New("unused")
}

// lookup 返回 result，并统计执行次数。
func lookup(result string, runs *atomic.Int32) interfaces.Tool {
	return tools.NewBaseTool("lookup", "查询", `{"type":"object","properties":{"q":{"type":"string"}}}`,
		func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			runs.Add(1)
			return &interfaces.ToolOutput{Success: true, Result: result}, nil
		})
}

func agent(t *testing.T, m *model, tool interfaces.Tool, log session.Store) *builder.ConfigurableAgent {
	t.Helper()
	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(tool))
	d, err := tools.NewDispatcher(reg, tools.DispatchConfig{})
	require.NoError(t, err)
	a, err := builder.Build(context.Background(), builder.Spec{Client: m, SystemPrompt: "你是助手", Tools: d.Tools(), Identity: builder.IdentityConfig{SessionID: "s", DurableScope: "replay-test"}, Loop: builder.LoopConfig{MaxIterations: 4}, Context: builder.ContextConfig{SessionLog: log}})
	require.NoError(t, err)
	return a
}

// record 跑一轮持久运行：调用 lookup 后回答，会话日志兼作 durable 日志。
func record(t *testing.T) session.Store {
	store := session.NewMemoryStore()
	var runs atomic.Int32
	ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "run-1"), session.DurableStore(store, "s"))
	out, err := agent(t, &model{turns: []*llm.StreamChunk{call("c1"), say("x 是 42")}}, lookup("42", &runs), store).AsRunnable().Invoke(ctx, "查 x")
	require.NoError(t, err)
	require.Equal(t, "x 是 42", out.Result)
	return store
}

func replayTurn(t *testing.T, rp *replay.Replayer, m *model, tool interfaces.Tool) (string, *replay.Report, session.Store) {
	t.Helper()
	turns, err := rp.Turns(context.Background())
	require.NoError(t, err)
	require.Len(t, turns, 1)
	ctx, log, report, err := rp.Prepare(context.Background(), turns[0])
	require.NoError(t, err)
	out, err := agent(t, m, tool, log).AsRunnable().Invoke(ctx, turns[0].Input)
	require.NoError(t, err)
	return fmt.Sprint(out.Result), report, log
}

func modes(r *replay.Report) map[string]replay.Mode {
	out := map[string]replay.Mode{}
	for _, res := range r.Results() {
		out[res.ID] = res.Mode
	}
	return out
}

func conversation(t *testing.T, store session.Store) []llm.Message {
	t.Helper()
	events, err := store.Read(context.Background(), "s", 0)
	require.NoError(t, err)
	msgs, err := session.DeriveMessages(events)
	require.NoError(t, err)
	return msgs
}

func TestFullReplay(t *testing.T) {
	src := record(t)
	var runs atomic.Int32
	m := &model{}
	answer, report, log := replayTurn(t, &replay.Replayer{Source: src, SessionID: "s"}, m, lookup("不该执行", &runs))
	require.Equal(t, "x 是 42", answer)
	require.Zero(t, m.calls, "model turns come from the log")
	require.Zero(t, runs.Load(), "tool calls come from the log")
	require.Equal(t, map[string]replay.Mode{"model/turn/0": replay.Replayed, "tool/turn/0/call/c1": replay.Replayed, "model/turn/1": replay.Replayed}, modes(report))
	_, diverged := report.Diverged()
	require.False(t, diverged)
	require.Equal(t, conversation(t, src), conversation(t, log), "the replayed conversation equals the recorded one")

	before := conversation(t, src)
	_, _, _ = replayTurn(t, &replay.Replayer{Source: src, SessionID: "s"}, &model{}, lookup("x", &runs))
	require.Equal(t, before, conversation(t, src), "replay never writes to the source log")
}

// 工具改了实现：工具实跑，结果不变时模型继续回放；结果变了，之后的模型回合用新代码实跑。
func TestLiveTools(t *testing.T) {
	src := record(t)
	var runs atomic.Int32
	m := &model{}
	answer, report, _ := replayTurn(t, &replay.Replayer{Source: src, SessionID: "s", Live: replay.Kind("tool")}, m, lookup("42", &runs))
	require.Equal(t, "x 是 42", answer)
	require.EqualValues(t, 1, runs.Load())
	require.Zero(t, m.calls)
	require.Equal(t, replay.Live, modes(report)["tool/turn/0/call/c1"])
	_, diverged := report.Diverged()
	require.False(t, diverged, "the tool still returns the recorded result")

	changed := &model{turns: []*llm.StreamChunk{say("x 是 43")}}
	answer, report, _ = replayTurn(t, &replay.Replayer{Source: src, SessionID: "s", Live: replay.Kind("tool")}, changed, lookup("43", &runs))
	require.Equal(t, "x 是 43", answer)
	require.Equal(t, 1, changed.calls, "the model turn after the divergence runs live")
	first, diverged := report.Diverged()
	require.True(t, diverged)
	require.Equal(t, "tool/turn/0/call/c1", first.ID)
	require.Contains(t, string(first.Recorded), "42")
	require.Contains(t, string(first.Value), "43")
	require.Equal(t, replay.Live, modes(report)["model/turn/1"])
	require.Equal(t, replay.Replayed, modes(report)["model/turn/0"])
}

// 从第二次模型请求切开：之前的边界回放，之后用新模型实跑。
func TestCut(t *testing.T) {
	src := record(t)
	var runs atomic.Int32
	m := &model{turns: []*llm.StreamChunk{say("新答复")}}
	answer, report, log := replayTurn(t, &replay.Replayer{Source: src, SessionID: "s", Cut: replay.ModelTurn(1)}, m, lookup("x", &runs))
	require.Equal(t, "新答复", answer)
	require.Zero(t, runs.Load(), "the tool call before the cut is replayed")
	require.Equal(t, 1, m.calls)
	require.Equal(t, replay.Live, modes(report)["model/turn/1"])
	msgs := conversation(t, log)
	require.Equal(t, "新答复", msgs[len(msgs)-1].Content)
	require.Equal(t, conversation(t, src)[:3], msgs[:3], "the conversation up to the cut is unchanged")
}

// 改了被回放边界的输入（这里是 system 提示词）而没有切开时，重放失败，Report 的最后一项指出出错的边界。
func TestChangedInputWithoutCut(t *testing.T) {
	src := record(t)
	rp := &replay.Replayer{Source: src, SessionID: "s"}
	turns, err := rp.Turns(context.Background())
	require.NoError(t, err)
	ctx, log, report, err := rp.Prepare(context.Background(), turns[0])
	require.NoError(t, err)
	var runs atomic.Int32
	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(lookup("42", &runs)))
	d, err := tools.NewDispatcher(reg, tools.DispatchConfig{})
	require.NoError(t, err)
	a, err := builder.Build(context.Background(), builder.Spec{Client: &model{}, SystemPrompt: "你是另一个助手", Tools: d.Tools(), Identity: builder.IdentityConfig{SessionID: "s", DurableScope: "replay-test"}, Loop: builder.LoopConfig{MaxIterations: 4}, Context: builder.ContextConfig{SessionLog: log}})
	require.NoError(t, err)
	_, err = a.AsRunnable().Invoke(ctx, turns[0].Input)
	require.ErrorContains(t, err, "operation intent or attempt policy changed")
	results := report.Results()
	require.Equal(t, "model/turn/0", results[len(results)-1].ID)
}

// 工具内部允许重试的持久操作失败、工具降级返回：重放返回记录的失败，不再执行，也不算分歧。
func TestRecordedFailureIsReplayedWithoutRetry(t *testing.T) {
	var inner atomic.Int32
	degraded := func(value string) interfaces.Tool {
		return tools.NewBaseTool("lookup", "查询", `{"type":"object","properties":{"q":{"type":"string"}}}`,
			func(ctx context.Context, _ *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
				_, err := durable.Do(ctx, "warehouse/query", json.RawMessage(`{}`), durable.OperationPolicy{MaxAttempts: 3, RetryFailed: true},
					func(context.Context) (json.RawMessage, error) {
						inner.Add(1)
						return nil, errors.New("库存服务超时")
					})
				if err == nil {
					return nil, errors.New("库存查询应失败")
				}
				return &interfaces.ToolOutput{Success: true, Result: value}, nil
			})
	}
	src := session.NewMemoryStore()
	ctx := durable.WithJournal(durable.WithExecutionKey(t.Context(), "run-1"), session.DurableStore(src, "s"))
	_, err := agent(t, &model{turns: []*llm.StreamChunk{call("c1"), say("库存未知")}}, degraded("库存未知"), src).AsRunnable().Invoke(ctx, "查 x")
	require.NoError(t, err)
	require.EqualValues(t, 1, inner.Load())

	m := &model{}
	answer, report, _ := replayTurn(t, &replay.Replayer{Source: src, SessionID: "s", Live: replay.Kind("tool")}, m, degraded("库存未知"))
	require.Equal(t, "库存未知", answer)
	require.EqualValues(t, 1, inner.Load(), "未选中的失败操作不应实跑")
	require.Zero(t, m.calls)
	_, diverged := report.Diverged()
	require.False(t, diverged)

	// 实跑后以同样方式失败，与记录一致。
	all := func(b replay.Boundary) bool { return b.Kind != "model" }
	_, report, _ = replayTurn(t, &replay.Replayer{Source: src, SessionID: "s", Live: all}, m, degraded("库存未知"))
	require.EqualValues(t, 2, inner.Load())
	require.Zero(t, m.calls)
	_, diverged = report.Diverged()
	require.False(t, diverged)
}

// 实跑先失败算分歧；重试后与记录一致则分歧消除，之后的边界恢复回放。Cut 命中后不恢复。
func TestRetryMatchingRecordResumesReplay(t *testing.T) {
	src := session.NewMemoryStore()
	do := func(ctx context.Context, id string, err error) (runs int, _ error) {
		_, e := durable.Do(ctx, id, json.RawMessage(`1`), durable.OperationPolicy{MaxAttempts: 3, RetryFailed: true},
			func(context.Context) (json.RawMessage, error) { runs++; return json.RawMessage(`"已发货"`), err })
		return runs, e
	}
	ctx := durable.WithJournal(durable.WithExecutionKey(t.Context(), "run-1"), session.DurableStore(src, "s"))
	for _, id := range []string{"tool/发货", "tool/通知"} {
		_, err := do(ctx, id, nil)
		require.NoError(t, err)
	}
	first := func(b replay.Boundary) bool { return b.ID == "tool/发货" }
	for name, tc := range map[string]struct {
		rp       *replay.Replayer
		wantRuns int
	}{
		"单独实跑": {&replay.Replayer{Source: src, SessionID: "s", Live: first}, 0},
		"切开":   {&replay.Replayer{Source: src, SessionID: "s", Cut: first}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			rctx, _, report, err := tc.rp.Prepare(t.Context(), replay.Turn{Seq: 1, ExecutionKey: "run-1"})
			require.NoError(t, err)
			_, err = do(rctx, "tool/发货", errors.New("网络中断"))
			require.Error(t, err)
			_, diverged := report.Diverged()
			require.True(t, diverged)
			_, err = do(rctx, "tool/发货", nil)
			require.NoError(t, err)
			_, diverged = report.Diverged()
			require.False(t, diverged)
			runs, err := do(rctx, "tool/通知", nil)
			require.NoError(t, err)
			require.Equal(t, tc.wantRuns, runs)
		})
	}
}

// 带图片的轮次：Turn 给出记录的图片，未改动的 Agent 用它重放时全部边界回放。
func TestReplayTurnWithImages(t *testing.T) {
	src := session.NewMemoryStore()
	var runs atomic.Int32
	images := []llm.ImagePart{{URL: "https://example.com/cat.png"}}
	ctx := durable.WithJournal(durable.WithExecutionKey(t.Context(), "run-1"), session.DurableStore(src, "s"))
	_, err := agent(t, &model{turns: []*llm.StreamChunk{say("一只猫")}}, lookup("42", &runs), src).AsRunnable().Invoke(ctx, builder.UserInput{Text: "图里是什么", Images: images})
	require.NoError(t, err)

	rp := &replay.Replayer{Source: src, SessionID: "s"}
	turns, err := rp.Turns(t.Context())
	require.NoError(t, err)
	require.Len(t, turns, 1)
	require.Equal(t, images, turns[0].Images)
	rctx, log, _, err := rp.Prepare(t.Context(), turns[0])
	require.NoError(t, err)
	m := &model{}
	out, err := agent(t, m, lookup("42", &runs), log).AsRunnable().Invoke(rctx, builder.UserInput{Text: turns[0].Input, Images: turns[0].Images})
	require.NoError(t, err)
	require.Equal(t, "一只猫", out.Result)
	require.Zero(t, m.calls)
}

// 重放日志记下的输入来源与原日志相同，不受调用方 ctx 已绑定的来源影响。
func TestReplayKeepsInputOrigin(t *testing.T) {
	origin := func(s session.Store) string {
		events, err := s.Read(t.Context(), "s", 0)
		require.NoError(t, err)
		for _, ev := range events {
			if ev.Type == shared.SessionEventTurnStart {
				var d session.TurnStart
				require.NoError(t, json.Unmarshal(ev.Data, &d))
				return d.InputOrigin
			}
		}
		t.Fatal("日志中没有 turn/start")
		return ""
	}
	for _, want := range []string{session.InputOriginUpstream, ""} {
		src := session.NewMemoryStore()
		var runs atomic.Int32
		ctx := durable.WithJournal(durable.WithExecutionKey(session.WithInputOrigin(t.Context(), want), "run-1"), session.DurableStore(src, "s"))
		_, err := agent(t, &model{turns: []*llm.StreamChunk{say("好的")}}, lookup("42", &runs), src).AsRunnable().Invoke(ctx, "上游输出")
		require.NoError(t, err)
		require.Equal(t, want, origin(src))

		rp := &replay.Replayer{Source: src, SessionID: "s"}
		turns, err := rp.Turns(t.Context())
		require.NoError(t, err)
		other := session.InputOriginUpstream
		if want == other {
			other = ""
		}
		rctx, log, _, err := rp.Prepare(session.WithInputOrigin(t.Context(), other), turns[0])
		require.NoError(t, err)
		_, err = agent(t, &model{}, lookup("42", &runs), log).AsRunnable().Invoke(rctx, turns[0].Input)
		require.NoError(t, err)
		require.Equal(t, want, origin(log))
	}
}
