package builder

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/observe"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/tools"
)

func responseRule(spec tools.HookSpec, hook ResponseHook) []HookRule[ResponseHook] {
	return []HookRule[ResponseHook]{{Spec: spec, Hook: hook}}
}

// countedTool 记录执行次数。
func countedTool(name string, runs *atomic.Int32) interfaces.Tool {
	return tools.NewBaseTool(name, "test", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		runs.Add(1)
		return &interfaces.ToolOutput{Success: true, Result: "found"}, nil
	})
}

func TestResponseHooks(t *testing.T) {
	rejected := errors.New("响应被拒绝")
	tests := []struct {
		name       string
		turns      []step
		spec       tools.HookSpec
		hook       ResponseHook
		wantErr    error
		wantErrMsg string
		wantResult string
		wantRuns   int32
		wantEvents []string
	}{
		{
			name:  "最终回答被拒",
			turns: []step{answer("违规内容")},
			spec:  testSpec("guard", ""),
			hook: func(_ context.Context, r *ModelResponse) error {
				if r.Content == "违规内容" {
					return rejected
				}
				return nil
			},
			wantErr: rejected,
		},
		{
			name:  "工具调用回合被拒时工具不执行",
			turns: []step{callTool("c1", "lookup")},
			spec:  testSpec("guard", ""),
			hook: func(_ context.Context, r *ModelResponse) error {
				if len(r.ToolCalls) > 0 {
					return rejected
				}
				return nil
			},
			wantErr: rejected,
		},
		{
			name:       "通过时照常执行工具并给出回答",
			turns:      []step{callTool("c1", "lookup"), answer("答")},
			spec:       testSpec("guard", ""),
			hook:       func(context.Context, *ModelResponse) error { return nil },
			wantResult: "答",
			wantRuns:   1,
		},
		{
			name:       "FailOpen 钩子出错时跳过并发事件",
			turns:      []step{callTool("c1", "lookup"), answer("答")},
			spec:       tools.HookSpec{Name: "guard", FailurePolicy: tools.FailOpen},
			hook:       func(context.Context, *ModelResponse) error { return errors.New("后端不可用") },
			wantResult: "答",
			wantRuns:   1,
			wantEvents: []string{"hook_fail_open:agent/guard", "hook_fail_open:agent/guard"},
		},
		{
			name:       "panic 转成错误并中止运行",
			turns:      []step{answer("答")},
			spec:       testSpec("guard", ""),
			hook:       func(context.Context, *ModelResponse) error { panic("钩子崩溃") },
			wantErrMsg: "Response 钩子 发生 panic",
		},
		{
			name:       "FailOpen 钩子 panic 时同样跳过",
			turns:      []step{answer("答")},
			spec:       tools.HookSpec{Name: "guard", FailurePolicy: tools.FailOpen},
			hook:       func(context.Context, *ModelResponse) error { panic("钩子崩溃") },
			wantResult: "答",
			wantEvents: []string{"hook_fail_open:agent/guard"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var runs atomic.Int32
			model := newScriptModel(tt.turns...)
			agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: []interfaces.Tool{countedTool("lookup", &runs)}, Loop: LoopConfig{MaxIterations: 3}, Hooks: HooksConfig{ResponseHooks: responseRule(tt.spec, tt.hook)}}))
			require.NoError(t, err)
			sink := &filterSink{}
			out, err := agent.AsRunnable().Invoke(observe.WithObserver(context.Background(), sink), "问")
			switch {
			case tt.wantErr != nil:
				require.ErrorIs(t, err, tt.wantErr)
			case tt.wantErrMsg != "":
				require.ErrorContains(t, err, tt.wantErrMsg)
			default:
				require.NoError(t, err)
				require.Equal(t, tt.wantResult, out.Result)
			}
			require.Equal(t, tt.wantRuns, runs.Load())
			require.Equal(t, tt.wantEvents, sink.events)
			require.Equal(t, len(tt.turns), model.count(), "被拒后不再发模型请求")
		})
	}
}

// 钩子拿到副本：前一个钩子的改动不影响后一个钩子与循环；钩子按 Priority 执行。
func TestResponseHooksReadOnlyAndOrdered(t *testing.T) {
	var runs atomic.Int32
	var order []string
	var seen []ModelResponse
	mutate := func(_ context.Context, r *ModelResponse) error {
		order = append(order, "mutate")
		r.Content = "被改写"
		if len(r.ToolCalls) > 0 {
			r.ToolCalls[0].Function.Name = "missing"
		}
		r.ToolCalls = append(r.ToolCalls, nativeCall("x", "missing", "{}"))
		return nil
	}
	record := func(_ context.Context, r *ModelResponse) error {
		order = append(order, "record")
		seen = append(seen, *r)
		return nil
	}
	model := newScriptModel(callTool("c1", "lookup"), answer("答"))
	agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: []interfaces.Tool{countedTool("lookup", &runs)}, Loop: LoopConfig{MaxIterations: 3}, Hooks: HooksConfig{ResponseHooks: []HookRule[ResponseHook]{
		{Spec: tools.HookSpec{Name: "record", Priority: 2}, Hook: record},
		{Spec: tools.HookSpec{Name: "mutate", Priority: 1}, Hook: mutate},
	}}}))
	require.NoError(t, err)
	out, err := agent.AsRunnable().Invoke(context.Background(), "问")
	require.NoError(t, err)
	require.Equal(t, "答", out.Result)
	require.EqualValues(t, 1, runs.Load())
	require.Equal(t, []string{"mutate", "record", "mutate", "record"}, order)
	require.Len(t, seen, 2)
	require.Equal(t, []llm.ToolCall{nativeCall("c1", "lookup", "{}")}, seen[0].ToolCalls)
	require.Equal(t, ModelResponse{Step: 1, Content: "答", FinishReason: "stop"}, seen[1])
	require.Equal(t, 0, seen[0].Step)
	require.False(t, seen[0].Final)
}

// 钩子覆盖循环里每个到达它的响应：TurnStopping 续跑后的响应、ToolErrorFeedback 下的越界调用、最终回合的直接返回工具。
func TestResponseHooksCoverage(t *testing.T) {
	collect := func(seen *[]ModelResponse) []HookRule[ResponseHook] {
		return responseRule(testSpec("record", ""), func(_ context.Context, r *ModelResponse) error {
			*seen = append(*seen, *r)
			return nil
		})
	}

	t.Run("TurnStopping 续跑后的响应也执行钩子", func(t *testing.T) {
		var seen []ModelResponse
		stopping := func(_ context.Context, s *Stopping) (string, error) {
			if s.Continued == 0 {
				return "再检查一遍", nil
			}
			return "", nil
		}
		model := newScriptModel(answer("草稿"), answer("定稿"))
		agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: []interfaces.Tool{plainTool()}, Loop: LoopConfig{MaxIterations: 4}, Hooks: HooksConfig{ResponseHooks: collect(&seen), TurnStopping: []HookRule[TurnStoppingHook]{{Spec: testSpec("stopping", ""), Hook: stopping}}}}))
		require.NoError(t, err)
		out, err := agent.AsRunnable().Invoke(context.Background(), "写")
		require.NoError(t, err)
		require.Equal(t, "定稿", out.Result)
		require.Len(t, seen, 2)
		require.Equal(t, "草稿", seen[0].Content)
		require.Equal(t, "定稿", seen[1].Content)
	})

	t.Run("ToolErrorFeedback 下未提供的工具调用到达钩子", func(t *testing.T) {
		var seen []ModelResponse
		model := newScriptModel(callTool("c1", "ghost"), answer("答"))
		agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: []interfaces.Tool{plainTool()}, Loop: LoopConfig{MaxIterations: 3, ToolErrorFeedback: true}, Hooks: HooksConfig{ResponseHooks: collect(&seen)}}))
		require.NoError(t, err)
		out, err := agent.AsRunnable().Invoke(context.Background(), "问")
		require.NoError(t, err)
		require.Equal(t, "答", out.Result)
		require.Equal(t, "ghost", seen[0].ToolCalls[0].Function.Name)
	})

	t.Run("最终回合的直接返回工具调用到达钩子", func(t *testing.T) {
		var seen []ModelResponse
		var runs atomic.Int32
		model := newScriptModel(callTool("c1", "other"), callTool("c2", "lookup"))
		agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: []interfaces.Tool{plainTool(), countedTool("other", &runs)}, Loop: LoopConfig{MaxIterations: 2, ReturnDirectTools: []string{"lookup"}}, Hooks: HooksConfig{ResponseHooks: collect(&seen)}}))
		require.NoError(t, err)
		out, err := agent.AsRunnable().Invoke(context.Background(), "问")
		require.NoError(t, err)
		require.Equal(t, "found", out.Result)
		require.Len(t, seen, 2)
		require.False(t, seen[0].Final)
		require.True(t, seen[1].Final)
		require.Equal(t, "lookup", seen[1].ToolCalls[0].Function.Name)
	})

	t.Run("可重问的空回答不到达钩子，额度用完后的空回答到达钩子", func(t *testing.T) {
		var seen []ModelResponse
		model := newScriptModel(answer(""), answer(""))
		agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: []interfaces.Tool{plainTool()}, Loop: LoopConfig{MaxIterations: 3, EmptyAnswerRetries: 1}, Hooks: HooksConfig{ResponseHooks: collect(&seen)}}))
		require.NoError(t, err)
		_, err = agent.AsRunnable().Invoke(context.Background(), "问")
		require.ErrorContains(t, err, "模型未返回最终答案或完整工具调用")
		require.Equal(t, 2, model.count(), "重问一次后按原方式报错")
		require.Equal(t, []ModelResponse{{Step: 1, FinishReason: "stop"}}, seen)
	})
}

func TestResponseHooksBuildValidation(t *testing.T) {
	ok := func(context.Context, *ModelResponse) error { return nil }
	tests := []struct {
		name    string
		spec    Spec
		wantErr string
	}{
		{"纯文本路径不支持", Spec{Client: newScriptModel(), Hooks: HooksConfig{ResponseHooks: responseRule(testSpec("guard", ""), ok)}}, "ResponseHook需要ToolStreamClient"},
		{"钩子为 nil", allowBare(Spec{Client: newScriptModel(), Tools: []interfaces.Tool{plainTool()}, Hooks: HooksConfig{ResponseHooks: responseRule(testSpec("guard", ""), nil)}}), `post_model 阶段的钩子 "guard" 为 nil`},
		{"不支持 monitor 模式", allowBare(Spec{Client: newScriptModel(), Tools: []interfaces.Tool{plainTool()}, Hooks: HooksConfig{ResponseHooks: responseRule(tools.HookSpec{Name: "guard", Mode: tools.HookMonitor}, ok)}}), `stage post_model does not support mode "monitor"`},
		{"不支持 FailClosed", allowBare(Spec{Client: newScriptModel(), Tools: []interfaces.Tool{plainTool()}, Hooks: HooksConfig{ResponseHooks: responseRule(tools.HookSpec{Name: "guard", FailurePolicy: tools.FailClosed}, ok)}}), `stage post_model does not support failure policy "fail_closed"`},
		{"与其他阶段的钩子重名", allowBare(Spec{Client: newScriptModel(), Tools: []interfaces.Tool{plainTool()}, Hooks: HooksConfig{ResponseHooks: responseRule(testSpec("guard", ""), ok), RequestHooks: []HookRule[RequestHook]{{Spec: testSpec("guard", ""), Hook: func(context.Context, *ModelRequest) error { return nil }}}}}), `hook name "guard" is registered more than once`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Build(context.Background(), tt.spec)
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// 持久运行恢复时模型回合从日志回放，钩子在回放的响应上重新执行；宿主放宽规则后运行可以继续。
func TestResponseHooksRerunOnDurableResume(t *testing.T) {
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "node"), store)
	rejected := errors.New("响应被拒绝")
	var strict atomic.Bool
	strict.Store(true)
	var calls atomic.Int32
	hook := func(context.Context, *ModelResponse) error {
		calls.Add(1)
		if strict.Load() {
			return rejected
		}
		return nil
	}
	registry := tools.NewRegistry()
	require.NoError(t, registry.Register(plainTool()))
	dispatcher, err := tools.NewDispatcher(registry, tools.DispatchConfig{})
	require.NoError(t, err)
	model := newScriptModel(answer("答"))
	agent, err := Build(context.Background(), Spec{Loop: LoopConfig{Unbounded: true}, Client: model, Tools: dispatcher.Tools(), Identity: IdentityConfig{DurableScope: "agent"}, Hooks: HooksConfig{ResponseHooks: responseRule(testSpec("guard", ""), hook)}})
	require.NoError(t, err)
	_, err = agent.AsRunnable().Invoke(ctx, "问")
	require.ErrorIs(t, err, rejected)

	strict.Store(false)
	out, err := agent.AsRunnable().Invoke(ctx, "问")
	require.NoError(t, err)
	require.Equal(t, "答", out.Result)
	require.Equal(t, 1, model.count(), "恢复时回放日志里的回合，不重新请求模型")
	require.EqualValues(t, 2, calls.Load())
}

func TestResponseHooksModelCache(t *testing.T) {
	newAgent := func(t *testing.T, c *countingCache, model *cacheModel, rule HookRule[ResponseHook]) *ConfigurableAgent {
		t.Helper()
		agent, err := Build(context.Background(), allowBare(Spec{Loop: LoopConfig{Unbounded: true}, Client: model, Tools: []interfaces.Tool{plainTool()}, Identity: IdentityConfig{SessionID: "s"}, Model: ModelConfig{ModelCache: &ModelCache{Cache: c, TTL: time.Hour, Scope: scopeOf("u1"), TagKey: testTagKey}}, Hooks: HooksConfig{ResponseHooks: []HookRule[ResponseHook]{rule}}}))
		require.NoError(t, err)
		return agent
	}

	t.Run("被拒的响应不写缓存", func(t *testing.T) {
		rejected := errors.New("响应被拒绝")
		c := newCountingCache()
		model := newCacheModel("dep", textTurn("坏"), textTurn("好"))
		agent := newAgent(t, c, model, HookRule[ResponseHook]{Spec: testSpec("guard", ""), Hook: func(_ context.Context, r *ModelResponse) error {
			if r.Content == "坏" {
				return rejected
			}
			return nil
		}})
		_, err := agent.AsRunnable().Invoke(context.Background(), "问题")
		require.ErrorIs(t, err, rejected)
		require.Zero(t, c.sets.Load())
		out, err := agent.AsRunnable().Invoke(context.Background(), "问题")
		require.NoError(t, err)
		require.Equal(t, "好", out.Result)
		require.Equal(t, 2, model.calls())
		require.EqualValues(t, 1, c.sets.Load())
	})

	for _, mode := range []string{"error", "panic"} {
		t.Run("规则收紧后已缓存的条目被删除并改发真实请求："+mode, func(t *testing.T) {
			var strict atomic.Bool
			c := newCountingCache()
			model := newCacheModel("dep", textTurn("旧答案"), textTurn("新答案"))
			agent := newAgent(t, c, model, HookRule[ResponseHook]{Spec: testSpec("guard", ""), Hook: func(_ context.Context, r *ModelResponse) error {
				if strict.Load() && r.Content == "旧答案" {
					if mode == "panic" {
						panic("钩子崩溃")
					}
					return errors.New("响应被拒绝")
				}
				return nil
			}})
			_, err := agent.AsRunnable().Invoke(context.Background(), "问题")
			require.NoError(t, err)
			require.EqualValues(t, 1, c.sets.Load())

			strict.Store(true)
			sink := &cacheSink{}
			out, err := agent.AsRunnable().Invoke(observe.WithObserver(context.Background(), sink), "问题")
			require.NoError(t, err, "缓存校验里钩子失败不中止运行")
			require.Equal(t, "新答案", out.Result)
			require.Equal(t, 2, model.calls())
			require.EqualValues(t, 1, c.deletes.Load())
			_, invalid := sink.find("model_cache_invalid")
			require.True(t, invalid)
		})
	}

	t.Run("FailOpen 钩子出错时响应照常缓存", func(t *testing.T) {
		c := newCountingCache()
		model := newCacheModel("dep", textTurn("答案"))
		agent := newAgent(t, c, model, HookRule[ResponseHook]{Spec: tools.HookSpec{Name: "guard", FailurePolicy: tools.FailOpen}, Hook: func(context.Context, *ModelResponse) error {
			return errors.New("后端不可用")
		}})
		for range 2 {
			out, err := agent.AsRunnable().Invoke(context.Background(), "问题")
			require.NoError(t, err)
			require.Equal(t, "答案", out.Result)
		}
		require.Equal(t, 1, model.calls(), "第二次命中缓存")
		require.Zero(t, c.deletes.Load())
	})
}

// lookup 时 ctx 已结束，校验失败不代表钩子拒绝：不删除条目，也不发 model_cache_invalid。
func TestModelCacheLookupKeepsEntryWhenContextDone(t *testing.T) {
	c := newCountingCache()
	data, err := encodeCachedTurn(&llm.StreamChunk{Done: true, FinishReason: "stop", Content: "答案"})
	require.NoError(t, err)
	require.NoError(t, c.SimpleCache.SetBytes(context.Background(), "k1", data, time.Hour))
	e := &modelCacheEntry{scope: &modelCacheScope{cfg: ModelCache{Cache: c, TTL: time.Hour, TagKey: testTagKey}, sessionID: "s1"}, key: "k1"}

	sink := &cacheSink{}
	ctx, cancel := context.WithCancel(observe.WithObserver(context.Background(), sink))
	defer cancel()
	got := e.lookup(ctx, func(*llm.StreamChunk) error {
		cancel()
		return ctx.Err()
	})
	require.Nil(t, got)
	require.Zero(t, c.deletes.Load())
	_, invalid := sink.find("model_cache_invalid")
	require.False(t, invalid)
	kept, err := c.SimpleCache.GetBytes(context.Background(), "k1")
	require.NoError(t, err)
	require.Equal(t, data, kept)

	// 对照：ctx 未结束时校验失败删除条目。
	got = e.lookup(context.Background(), func(*llm.StreamChunk) error { return errors.New("拒绝") })
	require.Nil(t, got)
	require.EqualValues(t, 1, c.deletes.Load())
}

// chunkTurn 原样发出给定的流片段。
func chunkTurn(chunks ...*llm.StreamChunk) step {
	return step{run: func(_ context.Context, send func(*llm.StreamChunk) bool) {
		for _, c := range chunks {
			send(c)
		}
	}}
}

// 被拒的响应不进会话日志、不进下一轮历史，但它的用量照常计入预算。
func TestResponseHooksRejectedResponseLeavesNoTrace(t *testing.T) {
	rejected := errors.New("响应被拒绝")
	store := session.NewMemoryStore()
	c, err := budget.New(budget.Config{RootKey: "reject", Version: "v1", MaxModelRequests: 4, MaxAgentCalls: 4})
	require.NoError(t, err)
	model := newScriptModel(
		chunkTurn(&llm.StreamChunk{Delta: "违规内容"}, &llm.StreamChunk{Done: true, FinishReason: "stop", Usage: &llm.Usage{TotalTokens: 7}}),
		answer("好"),
	)
	agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: []interfaces.Tool{plainTool()}, Identity: IdentityConfig{SessionID: "s"}, Loop: LoopConfig{MaxIterations: 3}, Context: ContextConfig{SessionLog: store}, Hooks: HooksConfig{ResponseHooks: responseRule(testSpec("guard", ""), func(_ context.Context, r *ModelResponse) error {
		if r.Content == "违规内容" {
			return rejected
		}
		return nil
	})}}))
	require.NoError(t, err)
	ctx := budget.WithController(context.Background(), c)

	_, err = agent.AsRunnable().Invoke(ctx, "问")
	require.ErrorIs(t, err, rejected)
	require.NotContains(t, eventTypes(sessionEvents(t, store, "s")), constants.SessionEventAssistantMessage)
	r, err := c.Attribution(ctx)
	require.NoError(t, err)
	require.Equal(t, 7, r.Root.KnownTokens.TotalTokens, "被拒响应的用量照常计入")

	out, err := agent.AsRunnable().Invoke(ctx, "再问")
	require.NoError(t, err)
	require.Equal(t, "好", out.Result)
	for _, msg := range model.request(1).Messages {
		require.NotContains(t, msg.Content, "违规内容", "被拒响应不进入下一轮历史")
	}
}

// 钩子看到模型给出的推理内容与响应模型。
func TestResponseHooksSeeReasoningAndModel(t *testing.T) {
	var seen []ModelResponse
	model := newScriptModel(chunkTurn(&llm.StreamChunk{Delta: "答"}, &llm.StreamChunk{Done: true, FinishReason: "stop", ReasoningContent: "先想一想", ResponseModel: "m-2026"}))
	agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: []interfaces.Tool{plainTool()}, Loop: LoopConfig{MaxIterations: 3}, Hooks: HooksConfig{ResponseHooks: responseRule(testSpec("record", ""), func(_ context.Context, r *ModelResponse) error {
		seen = append(seen, *r)
		return nil
	})}}))
	require.NoError(t, err)
	_, err = agent.AsRunnable().Invoke(context.Background(), "问")
	require.NoError(t, err)
	require.Equal(t, []ModelResponse{{Content: "答", ReasoningContent: "先想一想", FinishReason: "stop", ResponseModel: "m-2026"}}, seen)
}

// FailOpen 只容忍钩子自身的故障：ctx 取消或超时类错误照样中止运行，被中止的响应也不写入模型缓存。
func TestResponseHooksFailOpenStopsOnCancellation(t *testing.T) {
	failOpen := tools.HookSpec{Name: "guard", FailurePolicy: tools.FailOpen}

	t.Run("钩子执行中 ctx 被取消", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		agent, err := Build(context.Background(), allowBare(Spec{Loop: LoopConfig{Unbounded: true}, Client: newScriptModel(answer("答")), Tools: []interfaces.Tool{plainTool()}, Hooks: HooksConfig{ResponseHooks: responseRule(failOpen, func(ctx context.Context, _ *ModelResponse) error {
			cancel()
			return ctx.Err()
		})}}))
		require.NoError(t, err)
		sink := &filterSink{}
		_, err = agent.AsRunnable().Invoke(observe.WithObserver(ctx, sink), "问")
		require.ErrorIs(t, err, context.Canceled)
		require.Empty(t, sink.events, "取消不算钩子故障，不发 hook_fail_open")
	})

	t.Run("钩子返回包装的取消错误而 ctx 未结束", func(t *testing.T) {
		agent, err := Build(context.Background(), allowBare(Spec{Loop: LoopConfig{Unbounded: true}, Client: newScriptModel(answer("答")), Tools: []interfaces.Tool{plainTool()}, Hooks: HooksConfig{ResponseHooks: responseRule(failOpen, func(context.Context, *ModelResponse) error {
			return fmt.Errorf("下游调用: %w", context.Canceled)
		})}}))
		require.NoError(t, err)
		sink := &filterSink{}
		_, err = agent.AsRunnable().Invoke(observe.WithObserver(context.Background(), sink), "问")
		require.ErrorIs(t, err, context.Canceled)
		require.Empty(t, sink.events, "取消类错误不算钩子故障，不发 hook_fail_open")
	})

	t.Run("钩子自身超时而 ctx 未结束", func(t *testing.T) {
		c := newCountingCache()
		model := newCacheModel("dep", textTurn("答案"))
		agent, err := Build(context.Background(), allowBare(Spec{Loop: LoopConfig{Unbounded: true}, Client: model, Tools: []interfaces.Tool{plainTool()}, Identity: IdentityConfig{SessionID: "s"}, Model: ModelConfig{ModelCache: &ModelCache{Cache: c, TTL: time.Hour, Scope: scopeOf("u1"), TagKey: testTagKey}}, Hooks: HooksConfig{ResponseHooks: responseRule(failOpen, func(context.Context, *ModelResponse) error {
			return context.DeadlineExceeded
		})}}))
		require.NoError(t, err)
		_, err = agent.AsRunnable().Invoke(context.Background(), "问题")
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Zero(t, c.sets.Load(), "缓存校验与循环结论一致：不写入缓存")
	})
}

// 被 Redirect 取消的请求不经过钩子，钩子只看到重新请求后的响应。
func TestResponseHooksSkipRedirectedRequest(t *testing.T) {
	streamed := make(chan struct{})
	slow := step{run: func(ctx context.Context, send func(*llm.StreamChunk) bool) {
		send(&llm.StreamChunk{Delta: "我先介绍 A"})
		close(streamed)
		<-ctx.Done()
	}}
	var mu sync.Mutex
	var contents []string
	model := newScriptModel(slow, answer("关于 B 的回答"))
	agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: []interfaces.Tool{plainTool()}, Loop: LoopConfig{MaxIterations: 4}, Hooks: HooksConfig{ResponseHooks: responseRule(testSpec("record", ""), func(_ context.Context, r *ModelResponse) error {
		mu.Lock()
		defer mu.Unlock()
		contents = append(contents, r.Content)
		return nil
	})}}))
	require.NoError(t, err)
	h := agent.Start(context.Background(), "介绍一下")
	<-streamed
	require.NoError(t, h.Redirect(context.Background(), "不要 A，讲 B"))
	require.Equal(t, "关于 B 的回答", waitAnswer(t, h).Result)
	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, []string{"关于 B 的回答"}, contents)
}

// 缓存校验里钩子看到的 Step 与 Final 与循环里相同。
func TestResponseHooksCacheCheckSeesStep(t *testing.T) {
	type mark struct {
		step  int
		final bool
	}
	var seen []mark
	c := newCountingCache()
	model := newCacheModel("dep", toolTurn("c1", "lookup", "{}"), textTurn("答案"))
	agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: []interfaces.Tool{plainTool()}, Identity: IdentityConfig{SessionID: "s"}, Loop: LoopConfig{MaxIterations: 2}, Model: ModelConfig{ModelCache: &ModelCache{Cache: c, TTL: time.Hour, Scope: scopeOf("u1"), TagKey: testTagKey}}, Hooks: HooksConfig{ResponseHooks: responseRule(testSpec("record", ""), func(_ context.Context, r *ModelResponse) error {
		seen = append(seen, mark{r.Step, r.Final})
		return nil
	})}}))
	require.NoError(t, err)
	out, err := agent.AsRunnable().Invoke(context.Background(), "问题")
	require.NoError(t, err)
	require.Equal(t, "答案", out.Result)
	n := len(seen)
	out, err = agent.AsRunnable().Invoke(context.Background(), "问题")
	require.NoError(t, err)
	require.Equal(t, "答案", out.Result)
	require.Equal(t, 2, model.calls(), "第二次全部命中缓存")
	require.Equal(t, []mark{{0, false}, {0, false}, {1, true}, {1, true}}, seen[n:], "命中缓存的每一步先经缓存校验、再经循环，两次判定的 Step 与 Final 相同")
}

// 多个运行并发共用同一个 agent 与钩子：每次运行都独立判定，每个钩子拿到独立副本（配合 -race 检查数据竞争）。
func TestResponseHooksConcurrentRuns(t *testing.T) {
	rejected := errors.New("响应被拒绝")
	const n = 8
	turns := make([][]*llm.StreamChunk, n)
	for i := range turns {
		turns[i] = textTurn(fmt.Sprintf("答%d", i))
	}
	var calls, leaked atomic.Int32
	rewrite := HookRule[ResponseHook]{Spec: testSpec("rewrite", ""), Hook: func(_ context.Context, r *ModelResponse) error {
		r.Content = "改写"
		return nil
	}}
	guard := HookRule[ResponseHook]{Spec: testSpec("guard", ""), Hook: func(_ context.Context, r *ModelResponse) error {
		calls.Add(1)
		if !strings.HasPrefix(r.Content, "答") {
			leaked.Add(1)
		}
		return rejected
	}}
	agent, err := Build(context.Background(), allowBare(Spec{Client: newCacheModel("", turns...), Tools: []interfaces.Tool{plainTool()}, Loop: LoopConfig{MaxIterations: 2}, Hooks: HooksConfig{ResponseHooks: []HookRule[ResponseHook]{rewrite, guard}}}))
	require.NoError(t, err)
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range n {
		wg.Go(func() {
			_, errs[i] = agent.AsRunnable().Invoke(context.Background(), "问")
		})
	}
	wg.Wait()
	for _, err := range errs {
		require.ErrorIs(t, err, rejected)
	}
	require.EqualValues(t, n, calls.Load())
	require.Zero(t, leaked.Load(), "前一个钩子改写的副本不会影响后一个钩子")
}

// 持久运行中工具调用回合被拒：工具不执行；恢复时回放该回合并重跑钩子，放行后工具才执行一次；回放上出错的 FailOpen 钩子照常被跳过。
func TestResponseHooksDurableToolTurn(t *testing.T) {
	rejected := errors.New("响应被拒绝")
	probe := HookRule[ResponseHook]{Spec: tools.HookSpec{Name: "probe", FailurePolicy: tools.FailOpen}, Hook: func(context.Context, *ModelResponse) error {
		return errors.New("后端不可用")
	}}
	tests := []struct {
		name       string
		extra      []HookRule[ResponseHook]
		wantEvents []string
	}{
		{"恢复时钩子放行", nil, nil},
		{"回放上的 FailOpen 钩子出错被跳过", []HookRule[ResponseHook]{probe}, []string{"hook_fail_open:agent/probe", "hook_fail_open:agent/probe"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, err := durable.NewFileStore(t.TempDir())
			require.NoError(t, err)
			ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "node"), store)
			var resumed atomic.Bool
			guard := HookRule[ResponseHook]{Spec: testSpec("guard", ""), Hook: func(_ context.Context, r *ModelResponse) error {
				if !resumed.Load() && len(r.ToolCalls) > 0 {
					return rejected
				}
				return nil
			}}
			var runs atomic.Int32
			registry := tools.NewRegistry()
			require.NoError(t, registry.Register(countedTool("lookup", &runs)))
			dispatcher, err := tools.NewDispatcher(registry, tools.DispatchConfig{})
			require.NoError(t, err)
			model := newScriptModel(callTool("c1", "lookup"), answer("答"))
			agent, err := Build(context.Background(), Spec{Client: model, Tools: dispatcher.Tools(), Identity: IdentityConfig{DurableScope: "agent"}, Loop: LoopConfig{MaxIterations: 3}, Hooks: HooksConfig{ResponseHooks: append([]HookRule[ResponseHook]{guard}, tt.extra...)}})
			require.NoError(t, err)
			_, err = agent.AsRunnable().Invoke(ctx, "问")
			require.ErrorIs(t, err, rejected)
			require.Zero(t, runs.Load())

			resumed.Store(true)
			sink := &filterSink{}
			out, err := agent.AsRunnable().Invoke(observe.WithObserver(ctx, sink), "问")
			require.NoError(t, err)
			require.Equal(t, "答", out.Result)
			require.EqualValues(t, 1, runs.Load())
			require.Equal(t, 2, model.count(), "工具调用回合从日志回放")
			require.Equal(t, tt.wantEvents, sink.events)
		})
	}
}
