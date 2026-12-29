package tools

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/interfaces"
)

func runnableConfig() RunnableToolConfig[int, int] {
	return RunnableToolConfig[int, int]{Name: "increment", Description: "Increment a number", ArgsSchema: `{"type":"object","properties":{"n":{"type":"number"}},"required":["n"],"additionalProperties":false}`, Version: "v1", Decode: func(args map[string]any) (int, error) { return int(args["n"].(float64)), nil }, Encode: func(n int) (any, error) { return n, nil }}
}

func numberRun(calls *int, fail bool) *core.StreamRunnable[int, int] {
	return core.NewStreamRunnable(core.StreamModeFinal, func(_ context.Context, n int, emit func(core.StreamChunk[int]) error) error {
		*calls++
		if fail {
			return errors.New("execution failed")
		}
		return emit(core.StreamChunk[int]{Done: true, Data: n + 1})
	})
}

func TestRunnableToolCodecAndVersion(t *testing.T) {
	calls := 0
	cfg := runnableConfig()
	tool, err := NewRunnableTool(numberRun(&calls, false), cfg)
	require.NoError(t, err)
	out, err := tool.Invoke(context.Background(), &interfaces.ToolInput{Args: map[string]any{"n": float64(2)}})
	require.NoError(t, err)
	require.Equal(t, 3, out.Result)
	require.Equal(t, 1, calls)
	for _, bad := range []func(*RunnableToolConfig[int, int]){func(c *RunnableToolConfig[int, int]) { c.Version = "" }, func(c *RunnableToolConfig[int, int]) { c.Decode = nil }, func(c *RunnableToolConfig[int, int]) { c.Encode = nil }, func(c *RunnableToolConfig[int, int]) { c.ArgsSchema = `{"type":"string"}` }} {
		c := cfg
		bad(&c)
		_, err = NewRunnableTool(numberRun(&calls, false), c)
		require.Error(t, err)
	}
	cfg.Decode = func(map[string]any) (int, error) { return 0, errors.New("decode failed") }
	tool, err = NewRunnableTool(numberRun(&calls, false), cfg)
	require.NoError(t, err)
	_, err = tool.Invoke(context.Background(), &interfaces.ToolInput{Args: map[string]any{"n": float64(2)}})
	require.ErrorContains(t, err, "decode failed")
	require.Equal(t, 1, calls)
}

func TestOpaqueToolReplayAndPending(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "completed", true: "failed"}[fail], func(t *testing.T) {
			calls := 0
			cfg := runnableConfig()
			tool, err := NewRunnableTool(numberRun(&calls, fail), cfg)
			require.NoError(t, err)
			reg := NewRegistry()
			require.NoError(t, reg.Register(tool))
			d, err := NewDispatcher(reg, DispatchConfig{})
			require.NoError(t, err)
			store, err := durable.NewFileStore(t.TempDir())
			require.NoError(t, err)
			ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "node"), store)
			req := ToolRequest{Name: "increment", Input: &interfaces.ToolInput{CallID: "one", Args: map[string]any{"n": float64(2)}}}
			_, first := d.Invoke(ctx, req)
			_, second := d.Invoke(ctx, req)
			if fail {
				require.Error(t, first)
				require.ErrorIs(t, second, durable.ErrOperationAttention)
			} else {
				require.NoError(t, first)
				require.NoError(t, second)
			}
			require.Equal(t, 1, calls)
			cfg.Version = "v2"
			changed, err := NewRunnableTool(numberRun(&calls, false), cfg)
			require.NoError(t, err)
			reg2 := NewRegistry()
			require.NoError(t, reg2.Register(changed))
			d2, err := NewDispatcher(reg2, DispatchConfig{})
			require.NoError(t, err)
			_, err = d2.Invoke(ctx, req)
			require.ErrorContains(t, err, "intent")
		})
	}
}

func TestWaitingOutputIsNotSuccess(t *testing.T) {
	calls := 0
	cfg := runnableConfig()
	cfg.Encode = func(int) (any, error) { return nil, ErrToolWorkflowWaiting }
	tool, err := NewRunnableTool(numberRun(&calls, false), cfg)
	require.NoError(t, err)
	_, err = tool.Invoke(context.Background(), &interfaces.ToolInput{Args: map[string]any{"n": float64(2)}})
	require.ErrorIs(t, err, ErrToolWorkflowWaiting)
}

// 工具参数由模型生成，不是终端用户原话：无论调用方的来源是什么，被包装的 Runnable 都看到上游。
func TestRunnableToolMarksInputUpstream(t *testing.T) {
	var seen []string
	run := core.NewStreamRunnable(core.StreamModeFinal, func(ctx context.Context, n int, emit func(core.StreamChunk[int]) error) error {
		seen = append(seen, session.InputOriginFrom(ctx))
		return emit(core.StreamChunk[int]{Done: true, Data: n})
	})
	fixed, err := NewRunnableTool(run, runnableConfig())
	require.NoError(t, err)
	owned, err := NewRunnableToolFactory(func(context.Context) (OwnedRunnable[int, int], error) {
		return OwnedRunnable[int, int]{Runnable: run, Close: func(context.Context) error { return nil }}, nil
	}, runnableConfig())
	require.NoError(t, err)
	for _, tool := range []interfaces.Tool{fixed, owned} {
		_, err := tool.Invoke(context.Background(), &interfaces.ToolInput{Args: map[string]any{"n": float64(1)}})
		require.NoError(t, err)
	}
	require.Equal(t, []string{session.InputOriginUpstream, session.InputOriginUpstream}, seen)
}

// 宿主只覆盖重试口径；子流程等待能否被记录与重入由工具声明，不因覆盖而丢失。
func TestDurableOverrideKeepsResumable(t *testing.T) {
	for _, override := range []*DurablePolicyOverride{nil, {MaxAttempts: 3}} {
		calls := 0
		child := core.NewRunnableFunc(func(ctx context.Context, order string) (string, error) {
			calls++
			raw, err := durable.Await(ctx, durable.WaitToken[json.RawMessage]("主管审批"), json.RawMessage(`{"question":"是否退款？"}`), nil)
			return order + string(raw), err
		})
		tool, err := NewRunnableTool(child, RunnableToolConfig[string, string]{
			Name: "退款流程", Description: "发起退款并等待审批", ArgsSchema: `{"type":"object"}`, Version: "v1", Resumable: true, MaxAttempts: 3,
			Decode: func(map[string]any) (string, error) { return "订单-1", nil }, Encode: func(s string) (any, error) { return s, nil },
		})
		require.NoError(t, err)
		d := dispatcherWith(t, DispatchConfig{MetadataOverrides: map[string]MetadataOverride{"退款流程": {Danger: interfaces.DangerMedium, DurablePolicy: override}}}, tool)
		ctx := interruptCtx(t)
		req := ToolRequest{Name: "退款流程", Input: &interfaces.ToolInput{CallID: "c1", Args: map[string]any{}}}
		for range 2 {
			_, err = d.Invoke(ctx, req)
			require.NotNil(t, durable.Waits(err), "覆盖：%+v，错误：%v", override, err)
		}
		require.Equal(t, 2, calls)
		record, err := durable.InspectOperation(ctx, "tool/c1")
		require.NoError(t, err)
		require.Equal(t, "waiting", record.Status)
	}
}
