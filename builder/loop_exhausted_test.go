package builder

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/tools"
)

// attemptTools 注册覆盖每种结果分类的工具；concurrent 为真时声明可并发。
func attemptTools(t *testing.T, concurrent bool) []interfaces.Tool {
	t.Helper()
	timeout := agentErrors.Newf(agentErrors.KindTimeout, "上游超时")
	fns := map[string]func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error){
		"ok": func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			return &interfaces.ToolOutput{Success: true, Result: "fine"}, nil
		},
		"refuse": func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			return tools.Rejected("订单不存在", nil), nil
		},
		"fail": func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			return &interfaces.ToolOutput{Result: map[string]any{"message": "库存服务异常"}}, nil
		},
		"flaky": func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) { return nil, timeout },
		"plain": func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			return nil, errors.New("连接被重置")
		},
		// slow 晚于同批其他调用结束，用来证明并发批次按模型顺序记录。
		"slow": func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			time.Sleep(30 * time.Millisecond)
			return tools.Rejected("排队超时", nil), nil
		},
	}
	reg := tools.NewRegistry()
	for name, fn := range fns {
		var tool interfaces.Tool = tools.NewBaseTool(name, name, `{"type":"object"}`, fn)
		if concurrent {
			tool = concurrentBase{tool.(*tools.BaseTool)}
		}
		require.NoError(t, reg.Register(tool))
	}
	require.NoError(t, reg.Register(tools.NewBaseTool("lookup", "lookup", argSchema, fns["ok"])))
	d, err := tools.NewDispatcher(reg, tools.DispatchConfig{ReturnArgumentErrors: true})
	require.NoError(t, err)
	return d.Tools()
}

func callsTurn(calls ...llm.ToolCall) []*llm.StreamChunk {
	return []*llm.StreamChunk{{Done: true, FinishReason: "tool_calls", ToolCalls: calls}}
}

func TestLoopExhaustedErrorAttempts(t *testing.T) {
	tests := []struct {
		name       string
		concurrent bool
		max        int
		turns      [][]*llm.StreamChunk
		rounds     int
		last       string
		want       []ToolAttempt
	}{
		{
			name: "顺序调用逐个分类，最终回合的调用记为未提供",
			max:  2,
			turns: [][]*llm.StreamChunk{
				callsTurn(nativeCall("1", "ok", `{"b":2,"a":"<x>"}`), nativeCall("2", "refuse", `{}`), nativeCall("3", "fail", `{}`),
					nativeCall("4", "lookup", `{"id":""}`), nativeCall("5", "ghost", `{}`), nativeCall("6", "flaky", `{}`), nativeCall("7", "ok", `[1]`), nativeCall("9", "plain", `{}`)),
				callsTurn(nativeCall("8", "ok", `{}`)),
			},
			rounds: 2,
			last:   "工具执行失败（internal）：internal error",
			want: []ToolAttempt{
				{Round: 0, Tool: "ok", Args: `{"a":"<x>","b":2}`},
				{Round: 0, Tool: "refuse", Args: `{}`, Code: agentErrors.KindRejected},
				{Round: 0, Tool: "fail", Args: `{}`, Code: agentErrors.KindInternal},
				{Round: 0, Tool: "lookup", Args: `{"id":""}`, Code: agentErrors.KindInvalidInput},
				{Round: 0, Tool: "ghost", Args: `{}`, Code: agentErrors.KindNotFound},
				{Round: 0, Tool: "flaky", Args: `{}`, Code: agentErrors.KindTimeout},
				{Round: 0, Tool: "ok", Args: `[1]`, Code: agentErrors.KindInvalidInput},
				{Round: 0, Tool: "plain", Args: `{}`, Code: agentErrors.KindInternal},
				{Round: 1, Tool: "ok", Args: `{}`, Code: agentErrors.KindNotFound},
			},
		},
		{
			name:   "额度不足以读取结果时本轮调用不执行",
			max:    1,
			turns:  [][]*llm.StreamChunk{callsTurn(nativeCall("1", "ok", `{}`), nativeCall("2", "refuse", `{}`))},
			rounds: 1,
			want: []ToolAttempt{
				{Round: 0, Tool: "ok", Args: `{}`, Code: agentErrors.KindRateLimited},
				{Round: 0, Tool: "refuse", Args: `{}`, Code: agentErrors.KindRateLimited},
			},
		},
		{
			name:       "并发批次按模型给出的顺序记录",
			concurrent: true,
			max:        2,
			turns: [][]*llm.StreamChunk{
				callsTurn(nativeCall("0", "slow", `{}`), nativeCall("1", "ok", `{}`), nativeCall("2", "refuse", `{}`), nativeCall("3", "flaky", `{}`)),
				callsTurn(nativeCall("4", "refuse", `{}`)),
			},
			rounds: 2,
			last:   "工具执行失败（timeout，可重试）：internal error",
			want: []ToolAttempt{
				{Round: 0, Tool: "slow", Args: `{}`, Code: agentErrors.KindRejected},
				{Round: 0, Tool: "ok", Args: `{}`},
				{Round: 0, Tool: "refuse", Args: `{}`, Code: agentErrors.KindRejected},
				{Round: 0, Tool: "flaky", Args: `{}`, Code: agentErrors.KindTimeout},
				{Round: 1, Tool: "refuse", Args: `{}`, Code: agentErrors.KindNotFound},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec := allowBare(Spec{
				Client: nativeModel(tt.turns...),
				Tools:  attemptTools(t, tt.concurrent), Loop: LoopConfig{
					ToolErrorFeedback: true,
					MaxIterations:     tt.max,
				},
			})
			if tt.concurrent {
				spec.Loop.ParallelToolCalls = 4
			}
			agent, err := Build(context.Background(), spec)
			require.NoError(t, err)
			_, err = agent.AsRunnable().Invoke(context.Background(), "go")
			var exhausted *LoopExhaustedError
			require.ErrorAs(t, err, &exhausted)
			require.Equal(t, agentErrors.KindRateLimited, agentErrors.KindOf(err))
			require.Equal(t, tt.rounds, exhausted.Rounds)
			require.Contains(t, exhausted.LastFailure, tt.last)
			require.Equal(t, tt.want, exhausted.Attempts)
			require.ErrorContains(t, err, "MaxIterations")
			require.NotContains(t, err.Error(), `"a"`, "参数只放在字段里")
		})
	}
}

func TestPreStepStop(t *testing.T) {
	type result struct {
		answer   string
		code     agentErrors.Kind
		requests int
		attempts int
	}
	tests := []struct {
		name string
		hook func(*Step) PreStepResult
		want result
	}{
		{
			name: "第二步停止，不再请求模型",
			hook: func(s *Step) PreStepResult {
				if s.Index == 1 {
					return PreStepResult{Stop: "连续调用无进展"}
				}
				return PreStepResult{}
			},
			want: result{code: agentErrors.KindRejected, requests: 1, attempts: 1},
		},
		{
			name: "首步停止",
			hook: func(*Step) PreStepResult { return PreStepResult{Stop: "输入越权"} },
			want: result{code: agentErrors.KindRejected},
		},
		{
			name: "同时返回 Halt 与 Stop 是钩子错误",
			hook: func(*Step) PreStepResult { return PreStepResult{Halt: true, Answer: "x", Stop: "y"} },
			want: result{code: agentErrors.KindInternal},
		},
		{
			name: "不返回 Stop 时行为不变",
			hook: func(*Step) PreStepResult { return PreStepResult{} },
			want: result{answer: "完成", requests: 2},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			model := nativeModel(callsTurn(nativeCall("1", "lookup", `{}`)), []*llm.StreamChunk{{Delta: "完成"}, {Done: true, FinishReason: "stop"}})
			agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: []interfaces.Tool{plainTool()}, Loop: LoopConfig{MaxIterations: 4}, Hooks: HooksConfig{PreStep: []HookRule[PreStepHook]{{Spec: testSpec("guard", ""), Hook: func(_ context.Context, s *Step) (PreStepResult, error) { return tt.hook(s), nil }}}}}))
			require.NoError(t, err)
			out, err := agent.AsRunnable().Invoke(context.Background(), "go")
			got := result{requests: len(model.requests)}
			var exhausted *LoopExhaustedError
			if err != nil {
				got.code = agentErrors.KindOf(err)
				if errors.As(err, &exhausted) {
					got.attempts = len(exhausted.Attempts)
					require.Equal(t, "guard", exhausted.Hook)
					require.ErrorContains(t, err, exhausted.Reason)
				}
			} else {
				got.answer = out.Result.(string)
			}
			require.Equal(t, tt.want, got)
		})
	}
}

// 持久运行中停止经 PreStep 记录回放：恢复后同样停止，钩子、工具与模型都不再执行。
func TestPreStepStopReplays(t *testing.T) {
	ctx := journalContextForTest(t)
	model := nativeModel(callsTurn(nativeCall("1", "lookup", `{"id":"k1"}`)))
	hooks, toolCalls := 0, 0
	lookup := tools.NewBaseTool("lookup", "lookup", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		toolCalls++
		return &interfaces.ToolOutput{Success: true, Result: "found"}, nil
	})
	agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: dispatched(t, lookup), Identity: IdentityConfig{DurableScope: "stop"}, Loop: LoopConfig{MaxIterations: 4}, Hooks: HooksConfig{PreStep: []HookRule[PreStepHook]{{Spec: testSpec("guard", "v1"), Hook: func(_ context.Context, s *Step) (PreStepResult, error) {
		hooks++
		if s.Index == 1 {
			return PreStepResult{Stop: "重复调用"}, nil
		}
		return PreStepResult{}, nil
	}}}}}))
	require.NoError(t, err)
	_, first := agent.AsRunnable().Invoke(ctx, "go")
	var want *LoopExhaustedError
	require.ErrorAs(t, first, &want)
	require.Equal(t, []ToolAttempt{{Round: 0, Tool: "lookup", Args: `{"id":"k1"}`}}, want.Attempts)

	model.requests, model.turns = nil, nil
	_, again := agent.AsRunnable().Invoke(ctx, "go")
	var got *LoopExhaustedError
	require.ErrorAs(t, again, &got)
	require.Equal(t, want, got)
	require.Equal(t, 2, hooks, "恢复时 PreStep 只回放")
	require.Equal(t, 1, toolCalls)
	require.Empty(t, model.requests)
}

// 直接返回、空回答重问与 TurnStopping 续跑等路径各记一次调用，不重复也不遗漏。
func TestLoopExhaustedErrorPaths(t *testing.T) {
	answerTurn := []*llm.StreamChunk{{Delta: "草稿"}, {Done: true, FinishReason: "stop"}}
	emptyTurn := []*llm.StreamChunk{{Done: true, FinishReason: "stop"}}
	tests := []struct {
		name   string
		turns  [][]*llm.StreamChunk
		build  func(*testing.T, *Spec)
		rounds int
		want   []ToolAttempt
	}{
		{
			name:  "直接返回工具在最后一轮参数错误",
			turns: [][]*llm.StreamChunk{callsTurn(nativeCall("1", "lookup", `{"id":""}`))},
			build: func(t *testing.T, s *Spec) {
				s.Tools = argumentTools(t, tools.DispatchConfig{ReturnArgumentErrors: true}, map[string]int{})
				s.Loop.ReturnDirectTools = []string{"lookup"}
				s.Loop.MaxIterations = 1
			},
			rounds: 1,
			want:   []ToolAttempt{{Round: 0, Tool: "lookup", Args: `{"id":""}`, Code: agentErrors.KindInvalidInput}},
		},
		{
			name:  "空回答重问不产生记录",
			turns: [][]*llm.StreamChunk{callsTurn(nativeCall("1", "refuse", `{}`)), emptyTurn, callsTurn(nativeCall("2", "ok", `{}`))},
			build: func(t *testing.T, s *Spec) {
				s.Tools = attemptTools(t, false)
				s.Loop.EmptyAnswerRetries = 1
				s.Loop.MaxIterations = 3
			},
			rounds: 3,
			want: []ToolAttempt{
				{Round: 0, Tool: "refuse", Args: `{}`, Code: agentErrors.KindRejected},
				{Round: 2, Tool: "ok", Args: `{}`, Code: agentErrors.KindNotFound},
			},
		},
		{
			name: "TurnStopping 续跑后的调用接着记录",
			turns: [][]*llm.StreamChunk{
				callsTurn(nativeCall("1", "refuse", `{}`)), answerTurn,
				callsTurn(nativeCall("2", "refuse", `{}`)), callsTurn(nativeCall("3", "ok", `{}`)),
			},
			build: func(t *testing.T, s *Spec) {
				s.Tools = attemptTools(t, false)
				s.Loop.MaxIterations = 4
				s.Hooks.TurnStopping = append(s.Hooks.TurnStopping, HookRule[TurnStoppingHook]{
					Spec: testSpec("verify", ""),
					Hook: func(context.Context, *Stopping) (string, error) { return "再查一次", nil },
				})
			},
			rounds: 4,
			want: []ToolAttempt{
				{Round: 0, Tool: "refuse", Args: `{}`, Code: agentErrors.KindRejected},
				{Round: 2, Tool: "refuse", Args: `{}`, Code: agentErrors.KindRejected},
				{Round: 3, Tool: "ok", Args: `{}`, Code: agentErrors.KindNotFound},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec := Spec{
				Client: nativeModel(tt.turns...), Loop: LoopConfig{ToolErrorFeedback: true},
			}
			tt.build(t, &spec)
			agent, err := Build(context.Background(), spec)
			require.NoError(t, err)
			_, err = agent.AsRunnable().Invoke(context.Background(), "go")
			var exhausted *LoopExhaustedError
			require.ErrorAs(t, err, &exhausted)
			require.Equal(t, agentErrors.KindRateLimited, exhausted.Code)
			require.Equal(t, tt.rounds, exhausted.Rounds)
			require.Equal(t, tt.want, exhausted.Attempts)
		})
	}
}

func TestAttemptArgs(t *testing.T) {
	long := `{"t":"` + strings.Repeat("中", 300) + `"}`
	tests := []struct {
		name, raw, want string
	}{
		{"键排序", `{"b":1,"a":2}`, `{"a":2,"b":1}`},
		{"大整数不经浮点舍入", `{"n":12345678901234567890}`, `{"n":12345678901234567890}`},
		{"不转义 HTML 字符", `{"q":"<a&b>"}`, `{"q":"<a&b>"}`},
		{"按字符截断中文", long, `{"t":"` + strings.Repeat("中", 194) + "…"},
		{"非对象保留原文", `[1]`, `[1]`},
		{"无法解析保留原文", `{"a":`, `{"a":`},
		{"原文同样截断", strings.Repeat("x", 250), strings.Repeat("x", 200) + "…"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, attemptArgs(tt.raw))
		})
	}
}

// 多个 PreStep 钩子时 Stop 短路后续钩子；FailOpen 钩子出错或 panic 不妨碍后面的钩子停止循环。
func TestPreStepStopHooks(t *testing.T) {
	type hook struct {
		spec tools.HookSpec
		fn   func(*Step) (PreStepResult, error)
	}
	stopAt1 := func(s *Step) (PreStepResult, error) {
		if s.Index == 1 {
			return PreStepResult{Stop: "无进展"}, nil
		}
		return PreStepResult{}, nil
	}
	pass := func(*Step) (PreStepResult, error) { return PreStepResult{}, nil }
	failOpen := func(name string) tools.HookSpec {
		return tools.HookSpec{Name: name, FailurePolicy: tools.FailOpen}
	}
	tests := []struct {
		name   string
		hooks  []hook
		answer string
		stop   string
		runs   map[string]int
	}{
		{
			name:  "Stop 后不再执行后续钩子",
			hooks: []hook{{testSpec("guard", ""), stopAt1}, {testSpec("after", ""), pass}},
			stop:  "guard",
			runs:  map[string]int{"guard": 2, "after": 1},
		},
		{
			name: "FailOpen 钩子出错后 Stop 仍生效",
			hooks: []hook{
				{failOpen("broken"), func(*Step) (PreStepResult, error) { return PreStepResult{}, errors.New("规则库不可用") }},
				{testSpec("guard", ""), stopAt1},
			},
			stop: "guard",
			runs: map[string]int{"broken": 2, "guard": 2},
		},
		{
			name: "FailOpen 钩子 panic 后 Stop 仍生效",
			hooks: []hook{
				{failOpen("crash"), func(*Step) (PreStepResult, error) { panic("规则崩溃") }},
				{testSpec("guard", ""), stopAt1},
			},
			stop: "guard",
			runs: map[string]int{"crash": 2, "guard": 2},
		},
		{
			name: "只返回 Halt 时照常以答案结束",
			hooks: []hook{{testSpec("halt", ""), func(s *Step) (PreStepResult, error) {
				return PreStepResult{Halt: s.Index == 1, Answer: "人工接管"}, nil
			}}},
			answer: "人工接管",
			runs:   map[string]int{"halt": 2},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			model := nativeModel(callsTurn(nativeCall("1", "refuse", `{}`)), []*llm.StreamChunk{{Delta: "完成"}, {Done: true, FinishReason: "stop"}})
			spec := allowBare(Spec{
				Client: model,
				Tools:  attemptTools(t, false), Loop: LoopConfig{MaxIterations: 4},
			})
			runs := map[string]int{}
			for _, h := range tt.hooks {
				spec.Hooks.PreStep = append(spec.Hooks.PreStep, HookRule[PreStepHook]{
					Spec: h.spec,
					Hook: func(_ context.Context, s *Step) (PreStepResult, error) {
						runs[h.spec.Name]++
						return h.fn(s)
					},
				})
			}
			agent, err := Build(context.Background(), spec)
			require.NoError(t, err)
			out, err := agent.AsRunnable().Invoke(context.Background(), "go")
			require.Equal(t, tt.runs, runs)
			require.Len(t, model.requests, 1)
			if tt.stop == "" {
				require.NoError(t, err)
				require.Equal(t, tt.answer, out.Result)
				return
			}
			var exhausted *LoopExhaustedError
			require.ErrorAs(t, err, &exhausted)
			require.Equal(t, agentErrors.KindRejected, exhausted.Code)
			require.Equal(t, tt.stop, exhausted.Hook)
			require.Equal(t, "订单不存在", exhausted.LastFailure, "停止时带上最近一次工具失败")
			require.Equal(t, []ToolAttempt{{Round: 0, Tool: "refuse", Args: `{}`, Code: agentErrors.KindRejected}}, exhausted.Attempts)
		})
	}
}

// 持久运行回放后，拒绝、参数错误与未提供工具的记录与首次运行一致，模型和工具都不再执行。
func TestLoopExhaustedErrorReplaysAttempts(t *testing.T) {
	ctx := journalContextForTest(t)
	model := nativeModel(
		callsTurn(nativeCall("1", "refuse", `{}`), nativeCall("2", "lookup", `{"id":""}`), nativeCall("3", "ghost", `{}`)),
		callsTurn(nativeCall("4", "ok", `{}`)),
	)
	agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: attemptTools(t, false), Identity: IdentityConfig{DurableScope: "exhaust"}, Loop: LoopConfig{ToolErrorFeedback: true, MaxIterations: 2}}))
	require.NoError(t, err)
	_, first := agent.AsRunnable().Invoke(ctx, "go")
	var want *LoopExhaustedError
	require.ErrorAs(t, first, &want)
	require.Equal(t, []ToolAttempt{
		{Round: 0, Tool: "refuse", Args: `{}`, Code: agentErrors.KindRejected},
		{Round: 0, Tool: "lookup", Args: `{"id":""}`, Code: agentErrors.KindInvalidInput},
		{Round: 0, Tool: "ghost", Args: `{}`, Code: agentErrors.KindNotFound},
		{Round: 1, Tool: "ok", Args: `{}`, Code: agentErrors.KindNotFound},
	}, want.Attempts)

	model.requests, model.turns = nil, nil
	_, again := agent.AsRunnable().Invoke(ctx, "go")
	var got *LoopExhaustedError
	require.ErrorAs(t, again, &got)
	require.Equal(t, want, got)
	require.Empty(t, model.requests)
}

// 循环耗尽原样重试只会再次耗尽，任何 Code 都不可重试，Kind 仍按 Code 分类。
// KindTimeout 不是实际出现的 Code，用来确认结论不依赖 Kind 的默认可重试性。
func TestLoopExhaustedErrorNotRetryable(t *testing.T) {
	for _, code := range []agentErrors.Kind{agentErrors.KindRateLimited, agentErrors.KindRejected, agentErrors.KindTimeout} {
		t.Run(string(code), func(t *testing.T) {
			err := fmt.Errorf("外层包装：%w", &LoopExhaustedError{Code: code})
			require.False(t, agentErrors.IsRetryable(err))
			require.Equal(t, code, agentErrors.KindOf(err))
			require.False(t, core.NewFailureArtifact("b", err, 1).Retryable)
		})
	}
}
