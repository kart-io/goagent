package durable

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/internal/execscope"
)

// 每次执行从头编号；核对回调用过的序号不影响随后的执行体，外层的编号不带进内层。
func TestDoGivesEachRunFreshCallSlots(t *testing.T) {
	store, err := NewFileStore(t.TempDir())
	require.NoError(t, err)
	ctx := WithJournal(WithExecutionKey(context.Background(), "付款流程"), store)
	claim := func(ctx context.Context) int {
		index, release, ok := execscope.CallSlotsFrom(ctx).Claim("pay", "甲")
		require.True(t, ok)
		release(execscope.CallSucceeded)
		return index
	}
	reconciled := false
	policy := OperationPolicy{MaxAttempts: 2, RetryFailed: true, Reconcile: func(ctx context.Context) (json.RawMessage, bool, error) {
		reconciled = true
		require.Equal(t, 0, claim(ctx))
		return nil, false, nil
	}}
	run := func(result error) error {
		_, err := Do(ctx, "付款", json.RawMessage(`{}`), policy, func(ctx context.Context) (json.RawMessage, error) {
			require.Equal(t, 0, claim(ctx))
			require.Equal(t, 1, claim(ctx))
			_, err := Do(ctx, "内层", json.RawMessage(`{}`), OperationPolicy{}, func(ctx context.Context) (json.RawMessage, error) {
				require.Equal(t, 0, claim(ctx))
				return json.RawMessage(`null`), nil
			})
			require.NoError(t, err)
			require.Equal(t, 2, claim(ctx))
			return json.RawMessage(`null`), result
		})
		return err
	}
	require.Error(t, run(errors.New("网络中断")))
	require.NoError(t, run(nil))
	require.True(t, reconciled)
}
