package tools_test

import (
	"context"
	"math"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

// 工具已成功但结果无法编码时副作用已经发生：RetryFailed 不能重跑，停下等宿主核对。
func TestDispatcherUnrecordableResultIsNotRetried(t *testing.T) {
	transfers := 0
	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(tools.NewBaseTool("transfer", "转账", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		transfers++
		return &interfaces.ToolOutput{Success: true, Result: map[string]any{"收款人": "李四", "汇率": math.NaN()}}, nil
	})))
	d, err := tools.NewDispatcher(reg, tools.DispatchConfig{MetadataOverrides: map[string]tools.MetadataOverride{
		"transfer": {Danger: interfaces.DangerLow, DurablePolicy: &tools.DurablePolicyOverride{MaxAttempts: 3, RetryFailed: true}},
	}})
	require.NoError(t, err)
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	scope, err := interfaces.BindAuthority(context.Background(), interfaces.Principal{Subject: "张三"}, interfaces.AuthorityScope{})
	require.NoError(t, err)
	for i := range 2 {
		ctx := durable.WithExecutionKey(durable.WithJournal(scope, store), "发工资")
		_, err := d.Invoke(ctx, tools.ToolRequest{Name: "transfer", Input: &interfaces.ToolInput{CallID: "call-1", Args: map[string]any{}}})
		require.ErrorIs(t, err, durable.ErrOperationAttention)
		require.NotErrorIs(t, err, durable.ErrEffectUnknown, "外层据此判断是内层待处理")
		var attention *durable.OperationError
		require.ErrorAs(t, err, &attention)
		require.Equal(t, "effect_unknown", attention.Kind)
		if i == 0 {
			require.ErrorContains(t, err, "NaN", "首次失败须说明原因")
		}
	}
	require.Equal(t, 1, transfers)
}
