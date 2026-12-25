package tools_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

type reconcilableWriteTool struct {
	*tools.BaseTool
	reconcile func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, bool, error)
}

func (t *reconcilableWriteTool) Reconcile(ctx context.Context, input *interfaces.ToolInput) (*interfaces.ToolOutput, bool, error) {
	return t.reconcile(ctx, input)
}

// D-04: 非只读自定义写工具在持久运行返回普通错误后默认 Fail-Closed，不得盲目重跑副作用；
// 实现 ReconcilableTool 时先对账再决定补记或重跑；显式确认只读的工具仍允许重跑。
func TestDurableWriteToolFailClosedAndReconcileOnNormalError(t *testing.T) {
	t.Run("非只读写工具普通报错默认FailClosed不盲目重跑", func(t *testing.T) {
		store, err := durable.NewFileStore(t.TempDir())
		require.NoError(t, err)
		ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "d04-write-fail-closed"), store)

		var calls atomic.Int32
		writeTool := tools.NewBaseTool("transfer", "transfer money", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			calls.Add(1)
			return nil, errors.New("connection reset by peer")
		})
		reg := tools.NewRegistry()
		require.NoError(t, reg.Register(writeTool))
		d, err := tools.NewDispatcher(reg, tools.DispatchConfig{})
		require.NoError(t, err)

		req := tools.ToolRequest{Name: "transfer", Input: &interfaces.ToolInput{CallID: "c1", Args: map[string]any{}}}
		_, err = d.Invoke(ctx, req)
		require.ErrorContains(t, err, "connection reset")
		require.EqualValues(t, 1, calls.Load())

		// 再次恢复：写工具没有声明幂等或对账接口，不能再次执行副作用。
		_, err = d.Invoke(ctx, req)
		require.ErrorIs(t, err, durable.ErrOperationAttention)
		require.EqualValues(t, 1, calls.Load(), "默认 Fail-Closed 写工具不得在普通失败后重复执行")
	})

	t.Run("实现ReconcilableTool的写工具普通报错后先对账", func(t *testing.T) {
		store, err := durable.NewFileStore(t.TempDir())
		require.NoError(t, err)
		ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "d04-write-reconcile"), store)

		var calls, reconciles atomic.Int32
		wt := &reconcilableWriteTool{
			BaseTool: tools.NewBaseTool("transfer", "transfer money", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
				calls.Add(1)
				return nil, errors.New("connection reset by peer")
			}),
			reconcile: func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, bool, error) {
				reconciles.Add(1)
				return &interfaces.ToolOutput{Success: true, Result: "receipt-42"}, true, nil
			},
		}
		reg := tools.NewRegistry()
		require.NoError(t, reg.Register(wt))
		d, err := tools.NewDispatcher(reg, tools.DispatchConfig{})
		require.NoError(t, err)

		req := tools.ToolRequest{Name: "transfer", Input: &interfaces.ToolInput{CallID: "c1", Args: map[string]any{}}}
		_, err = d.Invoke(ctx, req)
		require.Error(t, err)
		require.EqualValues(t, 1, calls.Load())

		out, err := d.Invoke(ctx, req)
		require.NoError(t, err)
		require.Equal(t, "receipt-42", out.Result)
		require.EqualValues(t, 1, calls.Load(), "对账查到已生效时不得重跑")
		require.EqualValues(t, 1, reconciles.Load())
	})

	t.Run("宿主确认只读工具普通报错仍可重跑", func(t *testing.T) {
		store, err := durable.NewFileStore(t.TempDir())
		require.NoError(t, err)
		ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "d04-readonly-retry"), store)

		var calls atomic.Int32
		readTool := tools.NewBaseTool("lookup", "lookup", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			if calls.Add(1) == 1 {
				return nil, errors.New("temporary network error")
			}
			return &interfaces.ToolOutput{Success: true, Result: "found"}, nil
		})
		reg := tools.NewRegistry()
		require.NoError(t, reg.Register(readTool))
		d, err := tools.NewDispatcher(reg, tools.DispatchConfig{
			MetadataOverrides: map[string]tools.MetadataOverride{
				"lookup": {ReadOnly: true, Danger: interfaces.DangerLow},
			},
		})
		require.NoError(t, err)

		req := tools.ToolRequest{Name: "lookup", Input: &interfaces.ToolInput{CallID: "c1", Args: map[string]any{}}}
		_, err = d.Invoke(ctx, req)
		require.Error(t, err)
		out, err := d.Invoke(ctx, req)
		require.NoError(t, err)
		require.Equal(t, "found", out.Result)
		require.EqualValues(t, 2, calls.Load())
	})
}
