package durable

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
)

// Interrupted 用 Do 实际写下的记录校验：中断判定只有这一份，宿主核对与 Do 重入看到同一结论。
func TestOperationRecordInterrupted(t *testing.T) {
	tests := []struct {
		name string
		run  func(context.Context) (json.RawMessage, error)
		kind string
		want bool
	}{
		{"成功完成", func(context.Context) (json.RawMessage, error) { return json.RawMessage(`1`), nil }, "", false},
		{"普通失败", func(context.Context) (json.RawMessage, error) { return nil, errors.New("拒绝") }, "execution", false},
		{"取消", func(context.Context) (json.RawMessage, error) { return nil, fmt.Errorf("调用: %w", context.Canceled) }, "canceled", true},
		{"超时", func(context.Context) (json.RawMessage, error) {
			return nil, fmt.Errorf("调用: %w", context.DeadlineExceeded)
		}, "deadline", true},
		{"结果未知", func(context.Context) (json.RawMessage, error) { return nil, ErrEffectUnknown }, "effect_unknown", true},
		{"内层待宿主处理", func(context.Context) (json.RawMessage, error) {
			return nil, &OperationError{ID: "inner", Kind: "canceled", ParentKey: "p"}
		}, nestedAttentionKind, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			record, _ := Do(operationContext(t), "op", json.RawMessage(`{}`), OperationPolicy{MaxAttempts: 1}, tt.run)
			require.Equal(t, tt.kind, record.FailureKind)
			require.Equal(t, tt.want, record.Interrupted())
		})
	}

	// 执行中崩溃留下的 pending 记录同样是中断；等待中的记录不是。
	literals := []struct {
		name   string
		record OperationRecord
		want   bool
	}{
		{"执行中崩溃", OperationRecord{Status: StatusPending, FailureKind: "ambiguous"}, true},
		{"等待输入", OperationRecord{Status: StatusWaiting}, false},
	}
	for _, tt := range literals {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, tt.record.Interrupted())
		})
	}
}
