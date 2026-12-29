package durable

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
)

// 内层因意图不同拒绝回放：可恢复的外层保持待处理，换回原意图即可继续；不可恢复的外层可能有自己的副作用，记为失败。
func TestInnerIntentChangeKeepsResumableOuter(t *testing.T) {
	for _, resumable := range []bool{true, false} {
		store, err := NewFileStore(t.TempDir())
		require.NoError(t, err)
		ctx := WithJournal(WithExecutionKey(context.Background(), "parent"), store)
		calls := 0
		run := func(intent string, stop error) (*OperationRecord, error) {
			return Do(ctx, "outer", json.RawMessage(`{}`), OperationPolicy{MaxAttempts: 1, Resumable: resumable}, func(ctx context.Context) (json.RawMessage, error) {
				if _, err := Do(ctx, "inner", json.RawMessage(intent), OperationPolicy{MaxAttempts: 1}, func(context.Context) (json.RawMessage, error) {
					calls++
					return json.RawMessage(`"已扣款"`), nil
				}); err != nil {
					return nil, err
				}
				return json.RawMessage(`"完成"`), stop
			})
		}
		// 内层完成后外层停在待处理。
		_, err = run(`{"角色":"主管"}`, ErrOperationAttention)
		require.ErrorIs(t, err, ErrOperationAttention)

		record, err := run(`{"角色":"访客"}`, nil)
		require.ErrorIs(t, err, ErrOperationIntentChanged)
		record2, err := run(`{"角色":"主管"}`, nil)
		require.Equal(t, 1, calls)
		if !resumable {
			require.Equal(t, "failed", record.Status)
			require.ErrorIs(t, err, ErrOperationAttention)
			continue
		}
		require.Equal(t, "pending", record.Status)
		require.NoError(t, err)
		require.Equal(t, "completed", record2.Status)
		require.Equal(t, 1, record2.Attempts, "被拒绝不算一次尝试")
	}
}
