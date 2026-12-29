package durable

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
)

// 执行函数已成功返回但结果无法保存时，副作用已经发生：RetryFailed 不能重跑，须先核对。
func TestUnstorableOutputIsNotRetried(t *testing.T) {
	policy := OperationPolicy{MaxAttempts: 3, RetryFailed: true}
	for name, charge := range map[string]func(ctx context.Context, p OperationPolicy, effects *int) error{
		"Do 返回非法 JSON": func(ctx context.Context, p OperationPolicy, effects *int) error {
			_, err := Do(ctx, "扣款", json.RawMessage(`{}`), p, func(context.Context) (json.RawMessage, error) {
				*effects++
				return json.RawMessage("已扣款"), nil
			})
			return err
		},
		"Call 返回值无法编码": func(ctx context.Context, p OperationPolicy, effects *int) error {
			_, err := Call(NewRun(ctx), "扣款", nil, func(context.Context) (chan int, error) {
				*effects++
				return make(chan int), nil
			}, func(dst *OperationPolicy) { *dst = p })
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := operationContext(t)
			effects := 0
			first := charge(ctx, policy, &effects)
			require.ErrorIs(t, first, ErrOperationAttention)
			require.NotErrorIs(t, first, ErrEffectUnknown, "外层据此判断是内层待处理")
			require.Regexp(t, "JSON|编码输出失败", first.Error(), "须保留无法保存的原因")
			record, err := InspectOperation(ctx, "扣款")
			require.NoError(t, err)
			require.True(t, record.Interrupted())
			require.ErrorIs(t, charge(ctx, policy, &effects), ErrOperationAttention)
			require.Equal(t, 1, effects)

			// 核对确认没有生效后才按 RetryFailed 重跑。
			absent := policy
			absent.Reconcile = func(context.Context) (json.RawMessage, bool, error) { return nil, false, nil }
			require.Error(t, charge(ctx, absent, &effects))
			require.Equal(t, 2, effects)
		})
	}
}
