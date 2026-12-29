package tools

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/core/state"
	"github.com/kart-io/goagent/interfaces"
)

// 配置 Pipeline 时，迟到的成功同样要写回执、记为完成，并先经过 PostHook，恢复后不重复执行。
func TestLateSuccessWithPipeline(t *testing.T) {
	run := func(t *testing.T, p *Pipeline) (*Dispatcher, context.Context, *state.MechanicalState, ToolRequest, *int) {
		t.Helper()
		store := session.DurableStore(session.NewMemoryStore(), "late-pipeline")
		base := durable.WithJournal(durable.WithExecutionKey(context.Background(), "run"), store)
		ms := state.NewMechanicalState()
		ctx, cancel := context.WithCancel(state.WithMechanicalState(base, ms))
		t.Cleanup(cancel)
		runs := new(int)
		reg := NewRegistry()
		require.NoError(t, reg.Register(NewBaseTool("create_order", "创建订单", `{"type":"object","properties":{}}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			*runs++
			cancel()
			return &interfaces.ToolOutput{Success: true, Result: map[string]any{"receipt": map[string]any{"id": "订单-1"}, "phone": "13800000000"}}, nil
		})))
		d, err := NewDispatcher(reg, DispatchConfig{
			Pipeline: p,
			Bindings: map[string]ToolBinding{"create_order": {Outputs: []OutputBinding{{Path: "receipt.id", Cell: orderCell}}}},
		})
		require.NoError(t, err)
		req := ToolRequest{Name: "create_order", Input: &interfaces.ToolInput{Args: map[string]any{}, CallID: "c1"}}
		_, err = d.Invoke(ctx, req)
		require.ErrorIs(t, err, context.Canceled)
		return d, state.WithMechanicalState(base, ms), ms, req, runs
	}
	masked := map[string]any{"receipt": map[string]any{"id": "订单-1"}, "phone": "***"}
	redact := PostRule{Spec: HookSpec{Name: "脱敏"}, Hook: func(ctx context.Context, _ *Call, _ *interfaces.ToolOutput) (PostDecision, error) {
		if err := ctx.Err(); err != nil {
			return PostDecision{}, err
		}
		return PostDecision{Replace: &interfaces.ToolOutput{Success: true, Result: masked}}, nil
	}}

	for name, p := range map[string]*Pipeline{"空管线": {}, "脱敏": {Post: []PostRule{redact}}} {
		t.Run(name, func(t *testing.T) {
			d, resumed, ms, req, runs := run(t, p)
			cell, ok := ms.GetCell(orderCell)
			require.True(t, ok, "迟到的成功必须写回回执")
			require.Equal(t, "订单-1", cell.Value)
			out, err := d.Invoke(resumed, req)
			require.NoError(t, err)
			require.Equal(t, 1, *runs, "恢复后回放，不重复创建订单")
			if len(p.Post) > 0 {
				require.Equal(t, masked, out.Result, "落盘的是脱敏后的结果")
			}
		})
	}

	t.Run("脱敏失败", func(t *testing.T) {
		broken := PostRule{Spec: HookSpec{Name: "脱敏"}, Hook: func(context.Context, *Call, *interfaces.ToolOutput) (PostDecision, error) {
			return PostDecision{}, errors.New("脱敏服务不可用")
		}}
		d, resumed, _, req, runs := run(t, &Pipeline{Post: []PostRule{broken}})
		record, err := durable.InspectOperation(resumed, "tool/c1")
		require.NoError(t, err)
		require.NotEqual(t, "completed", record.Status)
		require.True(t, record.Interrupted(), "记为中断，等宿主核对")
		require.NotContains(t, string(record.Value), "13800000000", "未脱敏的结果不落盘")
		_, err = d.Invoke(resumed, req)
		require.ErrorIs(t, err, durable.ErrOperationAttention)
		require.Equal(t, 1, *runs, "不重复创建订单")
	})
}
