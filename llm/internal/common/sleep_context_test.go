package common

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// sleepContext 是生产退避的真实等待实现：到时返回 nil，ctx 先结束返回 ctx 的错误。
func TestSleepContext(t *testing.T) {
	expired, cancel := context.WithCancel(context.Background())
	cancel()
	tests := []struct {
		name    string
		ctx     context.Context
		d       time.Duration
		wantErr error
	}{
		{name: "到时返回 nil", ctx: context.Background(), d: time.Millisecond},
		{name: "零时长立即返回", ctx: context.Background(), d: 0},
		{name: "已取消的 ctx 返回 Canceled", ctx: expired, d: time.Hour, wantErr: context.Canceled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			start := time.Now()
			err := sleepContext(tt.ctx, tt.d)
			require.ErrorIs(t, err, tt.wantErr)
			if tt.wantErr == nil {
				require.GreaterOrEqual(t, time.Since(start), tt.d)
			} else {
				require.Less(t, time.Since(start), time.Second, "取消后不应等满时长")
			}
		})
	}
}
