package builder

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/middleware"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/tools"
)

type rewriteOutput struct{ *middleware.BaseMiddleware }

func (rewriteOutput) OnAfter(_ context.Context, r *middleware.MiddlewareResponse) (*middleware.MiddlewareResponse, error) {
	r.Output = "无效"
	return r, nil
}

type rewriteEnd struct{ *core.BaseCallback }

func (rewriteEnd) OnEnd(_ context.Context, v any) error {
	v.(*AgentOutput).Result = "无效"
	return nil
}

func TestOutputValidatorRejectsEveryAnswerSource(t *testing.T) {
	rejection := errors.New("最终验收失败")
	for _, mode := range []string{"纯文本", "钩子额度不足", "直接返回", "提前结束", "中间件改写", "Builder回调改写", "Runnable回调改写"} {
		t.Run(mode, func(t *testing.T) {
			model := nativeModel([]*llm.StreamChunk{{Done: true, Content: "通过", FinishReason: "stop"}})
			model.chunks = model.turns[0]
			spec := Spec{
				Client: model,
				Config: AgentConfig{MaxIterations: 1},
			}
			tool := NewMockTool("lookup", "合成工具")
			switch mode {
			case "钩子额度不足":
				spec.Tools = []interfaces.Tool{tool}
				spec.Config.TurnStopping = []HookRule[TurnStoppingHook]{{
					Spec: testSpec("stopping", ""),
					Hook: func(context.Context, *Stopping) (string, error) {
						t.Fatal("额度不足时不会运行纠正钩子")
						return "", nil
					},
				}}
			case "直接返回":
				model.turns = [][]*llm.StreamChunk{{{Done: true, FinishReason: "tool_calls", ToolCalls: []llm.ToolCall{nativeCall("c1", "lookup", "{}")}}}}
				spec.Tools = []interfaces.Tool{tool}
				spec.Config.ReturnDirectTools = []string{"lookup"}
			case "提前结束":
				spec.Tools = []interfaces.Tool{tool}
				spec.Config.PreStep = []HookRule[PreStepHook]{{
					Spec: testSpec("pre", ""),
					Hook: func(context.Context, *Step) (PreStepResult, error) {
						return PreStepResult{Halt: true, Answer: "无效"}, nil
					},
				}}
			case "中间件改写":
				spec.Middleware = []middleware.Middleware{rewriteOutput{middleware.NewBaseMiddleware("改写")}}
			case "Builder回调改写":
				spec.Callbacks = []core.Callback{rewriteEnd{core.NewBaseCallback()}}
			}
			spec.Config.OutputValidators = []OutputValidator{func(_ context.Context, out *AgentOutput) error {
				if mode == "中间件改写" || mode == "Builder回调改写" || mode == "Runnable回调改写" {
					if out.Result == "通过" {
						return nil
					}
				}
				return rejection
			}}
			spec.ErrorHandler = func(error) error { return nil }
			a, err := Build(context.Background(), spec)
			require.NoError(t, err)
			var r core.Runnable[any, *AgentOutput] = a.AsRunnable()
			if mode == "Runnable回调改写" {
				r = r.WithCallbacks(rewriteEnd{core.NewBaseCallback()})
			}
			stream, err := r.Stream(context.Background(), "核验")
			require.NoError(t, err)
			var got error
			for chunk := range stream {
				require.False(t, chunk.Done && chunk.Error == nil, "无效输出不能发布成功终态")
				if chunk.Error != nil {
					got = chunk.Error
				}
			}
			require.ErrorIs(t, got, rejection)
		})
	}
}

func TestOutputValidatorCancellationPanicAndNil(t *testing.T) {
	_, err := Build(context.Background(), Spec{Client: NewMockLLMClient(), Config: AgentConfig{OutputValidators: []OutputValidator{nil}}})
	require.Error(t, err)
	for _, mode := range []string{"取消", "异常"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			cb := NewMockCallback()
			a, err := Build(context.Background(), Spec{Client: &eventModel{MockLLMClient: NewMockLLMClient(), chunks: []*llm.StreamChunk{{Done: true, Content: "通过"}}}, Callbacks: []core.Callback{cb}, Config: AgentConfig{OutputValidators: []OutputValidator{func(context.Context, *AgentOutput) error {
				if mode == "异常" {
					panic("验收异常")
				}
				cancel()
				return nil
			}}}})
			require.NoError(t, err)
			out, err := a.AsRunnable().Invoke(ctx, "核验")
			require.Error(t, err)
			require.Nil(t, out)
			require.False(t, cb.onEndCalled)
			if mode == "取消" {
				require.ErrorIs(t, err, context.Canceled)
			} else {
				var pe *agentErrors.PanicError
				require.ErrorAs(t, err, &pe)
			}
		})
	}
}

func TestOutputValidatorRechecksDurableReplay(t *testing.T) {
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	model := nativeModel([]*llm.StreamChunk{{Done: true, FinishReason: "tool_calls", ToolCalls: []llm.ToolCall{nativeCall("c1", "lookup", "{}")}}}, []*llm.StreamChunk{{Done: true, Content: "回执", FinishReason: "stop"}})
	effects := 0
	checks := 0
	rejection := errors.New("新验收规则拒绝")
	for attempt := range 2 {
		reg := tools.NewRegistry()
		require.NoError(t, reg.Register(tools.NewBaseTool("lookup", "合成工具", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			effects++
			return &interfaces.ToolOutput{Success: true, Result: "回执"}, nil
		})))
		d, e := tools.NewDispatcher(reg, tools.DispatchConfig{})
		require.NoError(t, e)
		a, e := Build(context.Background(), Spec{Client: model, Tools: d.Tools(), Config: AgentConfig{DurableScope: "验收v1", OutputValidators: []OutputValidator{func(context.Context, *AgentOutput) error {
			checks++
			if attempt == 1 {
				return rejection
			}
			return nil
		}}}})
		require.NoError(t, e)
		ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "run"), store)
		out, e := a.AsRunnable().Invoke(ctx, "核验")
		if attempt == 0 {
			require.NoError(t, e)
			require.Equal(t, "回执", out.Result)
		} else {
			require.ErrorIs(t, e, rejection)
			require.Nil(t, out)
		}
	}
	require.GreaterOrEqual(t, checks, 2)
	require.Equal(t, 1, effects)
	require.Len(t, model.requests, 2)
}

func TestOutputValidatorErrorSurvivesOuterErrorCallbackPanic(t *testing.T) {
	rejection := errors.New("必须保留的业务验收错误")
	a, err := Build(context.Background(), Spec{Client: &eventModel{MockLLMClient: NewMockLLMClient(), chunks: []*llm.StreamChunk{{Done: true, Content: "回答"}}}, Config: AgentConfig{OutputValidators: []OutputValidator{func(context.Context, *AgentOutput) error { return rejection }}}})
	require.NoError(t, err)
	_, err = a.AsRunnable().WithCallbacks(outputErrorPanic{core.NewBaseCallback()}).Invoke(context.Background(), "核验")
	require.ErrorIs(t, err, rejection)
	var pe *agentErrors.PanicError
	require.ErrorAs(t, err, &pe)
}

type outputErrorPanic struct{ *core.BaseCallback }

func (outputErrorPanic) OnError(context.Context, error) error { panic("外层错误回调异常") }
