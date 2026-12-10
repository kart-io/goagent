package builder

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/tools"
)

// resendFixture 用保存失败模拟进程在回合落盘前崩溃。
type resendFixture struct {
	ctx   context.Context
	crash *bool
	c     *budget.Controller
}

func newResendFixture(t *testing.T, maxRequests int) resendFixture {
	t.Helper()
	inner, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	return newResendFixtureWithStore(t, maxRequests, inner)
}

func newResendFixtureWithStore(t *testing.T, maxRequests int, inner durable.Store) resendFixture {
	t.Helper()
	crash := new(bool)
	store := failOnSave{Store: inner, fail: func(v *durable.Snapshot) bool {
		return *crash && v.Version == "goagent-operation-v2" && !bytesContains(v.Data, `"pending"`)
	}}
	ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "node"), store)
	c, err := budget.NewDurable(budget.Config{RootKey: "root", Version: "v1", MaxModelRequests: maxRequests}, inner)
	require.NoError(t, err)
	return resendFixture{ctx: budget.WithController(ctx, c), crash: crash, c: c}
}

func resendAgent(t *testing.T, model llm.Client) *core.StreamRunnable[any, *AgentOutput] {
	t.Helper()
	agent, err := Build(context.Background(), Spec{Client: model, Identity: IdentityConfig{DurableScope: "resend"}, Loop: LoopConfig{InterruptedModelResends: 2}})
	require.NoError(t, err)
	return agent.AsRunnable()
}

func TestModelResendAfterCrash(t *testing.T) {
	f := newResendFixture(t, 5)
	model := &flakyModel{nativeEventModel: nativeModel(answerTurn("丢失", 7), answerTurn("好的", 7))}
	agent := resendAgent(t, model)

	*f.crash = true
	_, err := agent.Invoke(f.ctx, "q")
	require.ErrorContains(t, err, "crash")
	*f.crash = false

	out, err := agent.Invoke(f.ctx, "q")
	require.NoError(t, err)
	require.Equal(t, "好的", out.Result)
	require.Equal(t, 2, model.calls)

	replayed, err := agent.Invoke(f.ctx, "q")
	require.NoError(t, err)
	require.Equal(t, "好的", replayed.Result)
	require.Equal(t, 2, model.calls, "已提交的回合不再发请求")

	snap, err := f.c.Snapshot(context.Background())
	require.NoError(t, err)
	require.Equal(t, 2, snap.ReservedRequests, "重发计入预算")
	require.Equal(t, 14, snap.KnownTokens.TotalTokens, "回放按重发那次的键登记，不冲突、不重复")
}

// stuckModel 的第 stuckAt 次请求一直挂起，直到 ctx 被取消，模拟进程停止时正在等模型。
type stuckModel struct {
	*nativeEventModel
	calls   int
	stuckAt int
	started chan struct{}
}

func (m *stuckModel) CompleteToolsStream(ctx context.Context, req *llm.CompletionRequest, tools []interfaces.Tool) (<-chan *llm.StreamChunk, error) {
	m.calls++
	if m.calls == m.stuckAt {
		close(m.started)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return m.nativeEventModel.CompleteToolsStream(ctx, req, tools)
}

func (m *stuckModel) CompleteStream(ctx context.Context, req *llm.CompletionRequest) (<-chan *llm.StreamChunk, error) {
	return m.CompleteToolsStream(ctx, req, nil)
}

// 进程停止与运行截止时间都会打断模型请求，开启重发后恢复时重发而不是停下等宿主处理。
func TestModelResendAfterStop(t *testing.T) {
	for _, test := range []struct {
		name      string
		interrupt func(context.Context) (ctx context.Context, trigger, release func())
		want      error
	}{
		{"进程停止", func(ctx context.Context) (context.Context, func(), func()) {
			ctx, cancel := context.WithCancel(ctx)
			return ctx, cancel, cancel
		}, context.Canceled},
		{"截止时间到", func(ctx context.Context) (context.Context, func(), func()) {
			ctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
			return ctx, func() { time.Sleep(50 * time.Millisecond) }, cancel
		}, context.DeadlineExceeded},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// 截止时间只由泡内虚拟时间推进，不与模型请求前的磁盘同步竞争。
				f := newResendFixtureWithStore(t, 5, session.DurableStore(session.NewMemoryStore(), "resend"))
				model := &stuckModel{stuckAt: 1, nativeEventModel: nativeModel(answerTurn("好的", 7)), started: make(chan struct{})}
				agent := resendAgent(t, model)

				stopping, trigger, release := test.interrupt(f.ctx)
				defer release()
				done := make(chan error, 1)
				go func() {
					_, err := agent.Invoke(stopping, "q")
					done <- err
				}()
				select {
				case <-model.started:
				case err := <-done:
					t.Fatalf("模型启动前调用已返回：%v", err)
				case <-time.After(5 * time.Second):
					t.Fatal("等待模型启动超时")
				}
				trigger()
				select {
				case err := <-done:
					require.ErrorIs(t, err, test.want)
				case <-time.After(5 * time.Second):
					t.Fatal("中断后调用未结束")
				}

				out, err := agent.Invoke(f.ctx, "q")
				require.NoError(t, err)
				require.Equal(t, "好的", out.Result)
				require.Equal(t, 2, model.calls)

				// 回放登记在重发那次的键下；被打断的第一次没有用量，不能算到它头上。
				_, err = agent.Invoke(f.ctx, "q")
				require.NoError(t, err)
				snap, err := f.c.Snapshot(context.Background())
				require.NoError(t, err)
				require.Equal(t, 7, snap.KnownTokens.TotalTokens)
			})
		})
	}
}

func TestModelResendStopsAtAttemptLimit(t *testing.T) {
	f := newResendFixture(t, 10)
	model := &flakyModel{nativeEventModel: nativeModel(answerTurn("a", 1), answerTurn("b", 1), answerTurn("c", 1), answerTurn("d", 1))}
	agent := resendAgent(t, model)

	*f.crash = true
	for range constants.DefaultModelResendAttempts {
		_, err := agent.Invoke(f.ctx, "q")
		require.ErrorContains(t, err, "crash")
	}
	*f.crash = false
	_, err := agent.Invoke(f.ctx, "q")
	require.ErrorIs(t, err, durable.ErrOperationAttention)
	require.Equal(t, constants.DefaultModelResendAttempts, model.calls)
}

func TestModelResendRejectedByBudgetBeforeSend(t *testing.T) {
	f := newResendFixture(t, 1)
	model := &flakyModel{nativeEventModel: nativeModel(answerTurn("丢失", 7), answerTurn("不应发出", 7))}
	agent := resendAgent(t, model)

	*f.crash = true
	_, err := agent.Invoke(f.ctx, "q")
	require.ErrorContains(t, err, "crash")
	*f.crash = false

	_, err = agent.Invoke(f.ctx, "q")
	require.ErrorIs(t, err, budget.ErrModelBudgetExceeded)
	require.Equal(t, 1, model.calls, "额度不足时不发请求")
}

func TestModelResendSkipsOrdinaryFailure(t *testing.T) {
	f := newResendFixture(t, 5)
	model := &flakyModel{nativeEventModel: nativeModel(answerTurn("不应发出", 7)), steps: []error{unavailable(400, 0)}}
	agent := resendAgent(t, model)

	_, err := agent.Invoke(f.ctx, "q")
	require.Error(t, err)
	_, err = agent.Invoke(f.ctx, "q")
	require.ErrorIs(t, err, durable.ErrOperationAttention)
	require.Equal(t, 1, model.calls, "模型明确拒绝的请求不是中断")
}

// 请求内重试和重启后重发都消耗预算，两者的键不能撞车。
func TestModelResendWithRequestRetries(t *testing.T) {
	f := newResendFixture(t, 5)
	model := &flakyModel{nativeEventModel: nativeModel(answerTurn("丢失", 7), answerTurn("好的", 7)), steps: []error{unavailable(503, 0), nil, unavailable(503, 0)}}
	agent, err := Build(context.Background(), Spec{Client: model, Identity: IdentityConfig{DurableScope: "resend"}, Loop: LoopConfig{InterruptedModelResends: 2, MaxRequestRecoveries: 2}, Hooks: HooksConfig{RequestErrorHooks: []HookRule[RequestErrorHook]{{Spec: testSpec("recover", ""), Hook: RetryTransient(2, noWait)}}}})
	require.NoError(t, err)

	*f.crash = true
	_, err = agent.AsRunnable().Invoke(f.ctx, "q")
	require.ErrorContains(t, err, "crash")
	*f.crash = false

	out, err := agent.AsRunnable().Invoke(f.ctx, "q")
	require.NoError(t, err)
	require.Equal(t, "好的", out.Result)
	require.Equal(t, 4, model.calls)

	_, err = agent.AsRunnable().Invoke(f.ctx, "q")
	require.NoError(t, err)
	snap, err := f.c.Snapshot(context.Background())
	require.NoError(t, err)
	require.Equal(t, 4, snap.ReservedRequests)
	require.Equal(t, 14, snap.KnownTokens.TotalTokens)
}

func TestModelResendIsNotInheritedByChildAgent(t *testing.T) {
	f := newResendFixture(t, 5)
	model := &flakyModel{nativeEventModel: nativeModel(answerTurn("丢失", 7), answerTurn("不应发出", 7))}
	child, err := Build(context.Background(), Spec{Client: model, Identity: IdentityConfig{DurableScope: "resend"}})
	require.NoError(t, err)
	ctx := withInterruptedModelResend(f.ctx, 2)

	*f.crash = true
	_, err = child.AsRunnable().Invoke(ctx, "q")
	require.ErrorContains(t, err, "crash")
	*f.crash = false
	_, err = child.AsRunnable().Invoke(ctx, "q")
	require.ErrorIs(t, err, durable.ErrOperationAttention)
	require.Equal(t, 1, model.calls)
}

// 工具循环和纯问答走不同的请求路径，开关要在两边都生效：已完成的工具不重跑，只重发被打断的回合。
func TestModelResendInDurableToolLoop(t *testing.T) {
	for _, resend := range []bool{true, false} {
		f := newResendFixture(t, 5)
		model := &stuckModel{stuckAt: 2, started: make(chan struct{}), nativeEventModel: nativeModel(
			[]*llm.StreamChunk{{Done: true, FinishReason: "tool_calls", ToolCalls: []llm.ToolCall{nativeCall("c1", "lookup", `{}`)}}},
			answerTurn("好的", 7),
		)}
		calls := 0
		reg := tools.NewRegistry()
		require.NoError(t, reg.Register(tools.NewBaseTool("lookup", "test", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			calls++
			return &interfaces.ToolOutput{Success: true, Result: "found"}, nil
		})))
		dispatch, err := tools.NewDispatcher(reg, tools.DispatchConfig{})
		require.NoError(t, err)
		spec := Spec{Client: model, Tools: dispatch.Tools(), Identity: IdentityConfig{DurableScope: "resend"}}
		if resend {
			spec.Loop.InterruptedModelResends = 2
		}
		agent, err := Build(context.Background(), spec)
		require.NoError(t, err)

		stopping, stop := context.WithCancel(f.ctx)
		done := make(chan error, 1)
		go func() {
			_, err := agent.AsRunnable().Invoke(stopping, "q")
			done <- err
		}()
		<-model.started
		stop()
		require.ErrorIs(t, <-done, context.Canceled)

		out, err := agent.AsRunnable().Invoke(f.ctx, "q")
		if resend {
			require.NoError(t, err)
			require.Equal(t, "好的", out.Result)
			require.Equal(t, 3, model.calls)
		} else {
			require.ErrorIs(t, err, durable.ErrOperationAttention)
			require.Equal(t, 2, model.calls)
		}
		require.Equal(t, 1, calls, "已完成的工具不重跑")
	}
}

// partialModel 的第一次请求先吐出一段增量，再挂起到 ctx 取消，模拟流到一半被打断。
type partialModel struct {
	*nativeEventModel
	calls   int
	emitted chan struct{}
}

func (m *partialModel) CompleteToolsStream(ctx context.Context, req *llm.CompletionRequest, tools []interfaces.Tool) (<-chan *llm.StreamChunk, error) {
	m.calls++
	if m.calls > 1 {
		return m.nativeEventModel.CompleteToolsStream(ctx, req, tools)
	}
	out := make(chan *llm.StreamChunk, 1)
	out <- &llm.StreamChunk{Delta: "残片"}
	go func() {
		defer close(out)
		close(m.emitted)
		<-ctx.Done()
	}()
	return out, nil
}

func (m *partialModel) CompleteStream(ctx context.Context, req *llm.CompletionRequest) (<-chan *llm.StreamChunk, error) {
	return m.CompleteToolsStream(ctx, req, nil)
}

// 已输出片段的回合被打断后，同一次调用不重发；续跑那次从头完整输出，不带残片。
func TestModelResendAfterPartialOutput(t *testing.T) {
	f := newResendFixture(t, 5)
	model := &partialModel{nativeEventModel: nativeModel(answerTurn("完整答案", 7)), emitted: make(chan struct{})}
	agent := resendAgent(t, model)

	collect := func(ctx context.Context, onDelta func()) (string, *AgentOutput) {
		stream, err := agent.Stream(ctx, "q")
		require.NoError(t, err)
		var text string
		var final *AgentOutput
		for c := range stream {
			if c.Event != nil && c.Event.Delta != "" {
				text += c.Event.Delta
				onDelta()
			}
			if c.Done && c.Error == nil {
				final = c.Data
			}
		}
		return text, final
	}

	stopping, cancel := context.WithCancel(f.ctx)
	defer cancel()
	text, final := collect(stopping, cancel)
	require.Equal(t, "残片", text, "被打断那次的调用方已收到片段")
	require.Nil(t, final, "被打断那次没有结果")
	require.Equal(t, 1, model.calls, "同一次调用内不重发")

	text, final = collect(f.ctx, func() {})
	require.Equal(t, "完整答案", text, "续跑从头输出，不拼接残片")
	require.NotNil(t, final)
	require.Equal(t, "完整答案", final.Result)
	require.Equal(t, 2, model.calls)
}
