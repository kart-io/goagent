package common

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// 429 文本的等待时长取整到秒，且不足 1 秒时不写出与"需要等待"矛盾的 0s。
func TestRateLimitTextRetryAfter(t *testing.T) {
	tests := []struct {
		name       string
		retryAfter time.Duration
		want       string
	}{
		{"不足半秒", 300 * time.Millisecond, "retry after 1s)"},
		{"恰好半秒", 500 * time.Millisecond, "retry after 1s)"},
		{"接近 1 秒", 900 * time.Millisecond, "retry after 1s)"},
		{"秒以下零头向下取整", 1400 * time.Millisecond, "retry after 1s)"},
		{"整分钟", 120 * time.Second, "retry after 2m0s)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := mapHTTPError(HTTPError{StatusCode: 429}, "p", "m", nil, tt.retryAfter)
			require.Contains(t, err.Error(), tt.want)
		})
	}
	require.NotContains(t, mapHTTPError(HTTPError{StatusCode: 429}, "p", "m", nil, 0).Error(), "retry after")
}
