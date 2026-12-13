package tools_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

func TestWriteToolInterruptedFailsClosedByDefault(t *testing.T) {
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)

	calls := 0
	started := make(chan struct{})
	reg := tools.NewRegistry()
	// 未声明 ReadOnly: true 的默认写工具
	require.NoError(t, reg.Register(tools.NewBaseTool("charge", "扣款", `{"type":"object"}`,
		func(ctx context.Context, _ *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			calls++
			if calls == 1 {
				close(started)
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return &interfaces.ToolOutput{Success: true, Result: "charged"}, nil
		})))
	disp, err := tools.NewDispatcher(reg, tools.DispatchConfig{})
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(durable.WithJournal(durable.WithExecutionKey(context.Background(), "parent"), store))
	go func() { <-started; cancel() }()
	_, err = disp.Invoke(ctx, tools.ToolRequest{Name: "charge", Input: &interfaces.ToolInput{CallID: "c1", Args: map[string]any{}}})
	require.ErrorIs(t, err, context.Canceled)

	// 崩溃恢复时默认写工具不得自动重跑，应返回 ErrOperationAttention（Fail-Closed）
	resumeCtx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "parent"), store)
	_, err = disp.Invoke(resumeCtx, tools.ToolRequest{Name: "charge", Input: &interfaces.ToolInput{CallID: "c1", Args: map[string]any{}}})
	require.ErrorIs(t, err, durable.ErrOperationAttention)
	require.Equal(t, 1, calls, "默认写工具中断恢复不得自动重跑副作用")
}
