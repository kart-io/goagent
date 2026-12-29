package workflow_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
	"github.com/kart-io/goagent/workflow"
)

func r2Call(d *tools.Dispatcher, ctx context.Context, name string) error {
	_, err := d.Invoke(ctx, tools.ToolRequest{Name: name, Input: &interfaces.ToolInput{CallID: "c-" + name, Args: map[string]any{}}})
	return err
}

// 核实第一轮 core-durable-04；对照组不包 Do，靠 Dispatcher 自己的日志回放。
func TestDoReplayTaintInGraphNode(t *testing.T) {
	for _, tc := range []struct {
		name       string
		wrap, fail bool
	}{{"包Do且不失败", true, false}, {"不包Do且重跑", false, true}, {"包Do且重跑", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			var writes, asks, runs atomic.Int32
			d := newWorkflowTaintDispatcher(t, &writes, &asks)
			r, err := oneNode(t, func(ctx context.Context, n int) (int, error) {
				var err error
				if tc.wrap {
					_, err = durable.Do(ctx, "load", json.RawMessage(`{}`), durable.OperationPolicy{}, func(ctx context.Context) (json.RawMessage, error) {
						return json.RawMessage(`1`), r2Call(d, ctx, "fetch")
					})
				} else {
					err = r2Call(d, ctx, "fetch")
				}
				if err != nil {
					return n, err
				}
				if runs.Add(1) == 1 && tc.fail {
					return n, errors.New("临时失败")
				}
				_ = r2Call(d, ctx, "write")
				return n, nil
			}).CompileDurable(ctx, workflow.DurableConfig{Store: newStore(t), Version: "v1"})
			require.NoError(t, err)
			_, err = r.Run(ctx, "r", 1, "")
			if tc.fail {
				require.Error(t, err)
				_, err = r.Run(ctx, "r", 1, "")
			}
			require.NoError(t, err)
			t.Logf("writes=%d asks=%d", writes.Load(), asks.Load())
			require.EqualValues(t, 0, writes.Load(), "写工具应先审批")
		})
	}
}
