package common

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
)

// 退避等待须落在 [delay, min(delay*1.5, MaxDelay)]，delay 逐次翻倍并受 MaxDelay 封顶；全程不真实睡眠。
func TestExecuteWithRetryBackoffWaits(t *testing.T) {
	const ms = time.Millisecond
	tests := []struct {
		name   string
		cfg    RetryConfig
		jitter func(n int64) int64
		want   []time.Duration
	}{
		{
			name:   "零抖动按倍数增长",
			cfg:    RetryConfig{Retries: 4, BaseDelay: 100 * ms, MaxDelay: time.Hour},
			jitter: func(int64) int64 { return 0 },
			want:   []time.Duration{100 * ms, 200 * ms, 400 * ms, 800 * ms},
		},
		{
			name:   "最大抖动取上界且不超过 1.5 倍",
			cfg:    RetryConfig{Retries: 3, BaseDelay: 100 * ms, MaxDelay: time.Hour},
			jitter: func(n int64) int64 { return n - 1 },
			want:   []time.Duration{100*ms + 50*ms - 1, 200*ms + 100*ms - 1, 400*ms + 200*ms - 1},
		},
		{
			name:   "零抖动时等待被 MaxDelay 封顶",
			cfg:    RetryConfig{Retries: 5, BaseDelay: 100 * ms, MaxDelay: 300 * ms},
			jitter: func(int64) int64 { return 0 },
			want:   []time.Duration{100 * ms, 200 * ms, 300 * ms, 300 * ms, 300 * ms},
		},
		{
			name:   "抖动叠加后同样不超过 MaxDelay",
			cfg:    RetryConfig{Retries: 4, BaseDelay: 100 * ms, MaxDelay: 250 * ms},
			jitter: func(n int64) int64 { return n - 1 },
			want:   []time.Duration{100*ms + 50*ms - 1, 250 * ms, 250 * ms, 250 * ms},
		},
		{
			name:   "MaxDelay 为 0 表示不封顶",
			cfg:    RetryConfig{Retries: 3, BaseDelay: 10 * ms},
			jitter: func(int64) int64 { return 0 },
			want:   []time.Duration{10 * ms, 20 * ms, 40 * ms},
		},
		{
			name:   "基础延迟为 0 时不抖动不等待",
			cfg:    RetryConfig{Retries: 2, MaxDelay: time.Second},
			jitter: func(int64) int64 { t.Fatal("零延迟不应请求抖动"); return 0 },
			want:   []time.Duration{0, 0},
		},
		{
			name:   "接近上限时翻倍饱和不溢出",
			cfg:    RetryConfig{Retries: 2, BaseDelay: time.Duration(math.MaxInt64 - 1)},
			jitter: func(n int64) int64 { return n - 1 },
			want:   []time.Duration{time.Duration(math.MaxInt64), time.Duration(math.MaxInt64)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var waits []time.Duration
			clk := retryClock{
				jitter: tt.jitter,
				sleep: func(_ context.Context, d time.Duration) error {
					waits = append(waits, d)
					return nil
				},
			}
			calls := 0
			_, err := executeWithRetry(context.Background(), tt.cfg, "p", func(context.Context) (string, error) {
				calls++
				return "", agentErrors.Newf(agentErrors.KindRateLimited, "限流")
			}, clk)
			require.Error(t, err)
			require.Equal(t, tt.cfg.Retries+1, calls)
			require.Equal(t, tt.want, waits)
		})
	}
}

// 等待期间 ctx 结束时立即返回取消错误，且不再继续重试。
func TestExecuteWithRetrySleepCanceled(t *testing.T) {
	calls := 0
	clk := retryClock{
		jitter: func(int64) int64 { return 0 },
		sleep:  func(context.Context, time.Duration) error { return context.Canceled },
	}
	_, err := executeWithRetry(context.Background(), RetryConfig{Retries: 3, BaseDelay: time.Second}, "p", func(context.Context) (string, error) {
		calls++
		return "", agentErrors.Newf(agentErrors.KindRateLimited, "限流")
	}, clk)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, calls)
}
