package common_test

import (
	"math"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/llm/internal/common"
)

func TestRetryAfterDuration(t *testing.T) {
	now := time.Date(2026, 12, 6, 8, 0, 0, 0, time.UTC)
	tests := []struct {
		name   string
		header string
		want   time.Duration
	}{
		{"整数秒", "120", 120 * time.Second},
		{"前后空白", " 5 ", 5 * time.Second},
		{"零秒", "0", 0},
		{"负数视为未给出", "-3", 0},
		{"缺失", "", 0},
		{"无法解析不回退默认值", "invalid", 0},
		{"超大秒数封顶不溢出", "99999999999999999", time.Duration(math.MaxInt64/int64(time.Second)) * time.Second},
		{"未来的 HTTP 日期", now.Add(90 * time.Second).Format(http.TimeFormat), 90 * time.Second},
		{"已过期的 HTTP 日期", now.Add(-30 * time.Second).Format(http.TimeFormat), 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, common.RetryAfterDuration(tt.header, now))
		})
	}
}

func TestGenerateCallID_Uniqueness(t *testing.T) {
	// Test that generated IDs are unique
	ids := make(map[string]bool)
	for i := 0; i < 1000; i++ {
		id := common.GenerateCallID()
		assert.NotEmpty(t, id)
		assert.False(t, ids[id], "Generated duplicate ID: %s", id)
		ids[id] = true
	}
}

func TestGenerateCallID_Format(t *testing.T) {
	// Test ID format
	id := common.GenerateCallID()
	assert.True(t, strings.HasPrefix(id, "call_"), "ID should start with 'call_'")
	parts := strings.Split(id, "_")
	assert.GreaterOrEqual(t, len(parts), 2, "ID should have at least 2 parts")
}

func TestIsRetryable_RateLimitError(t *testing.T) {
	err := agentErrors.Newf(agentErrors.KindRateLimited, "LLM rate limit exceeded (%s/%s, retry after %ds)", "test", "model", 60)
	assert.True(t, common.IsRetryable(err))
}

func TestIsRetryable_TimeoutError(t *testing.T) {
	err := agentErrors.Newf(agentErrors.KindTimeout, "LLM request timed out after %ds (%s/%s)", 30, "test", "model")
	assert.True(t, common.IsRetryable(err))
}

func TestIsRetryable_RequestError(t *testing.T) {
	err := agentErrors.Wrapf(assert.AnError, agentErrors.KindUnavailable, "LLM request failed (%s/%s)", "test", "model")
	assert.True(t, common.IsRetryable(err))
}

func TestIsRetryable_NonRetryableError(t *testing.T) {
	testCases := []struct {
		name string
		err  error
	}{
		{
			name: "InvalidInput",
			err:  agentErrors.Newf(agentErrors.KindInvalidInput, "%s: %s: %s", "test", "input", "invalid"),
		},
		{
			name: "InvalidConfig",
			err:  agentErrors.Newf(agentErrors.KindInvalidConfig, "%s: %s: %s", "test", "config", "invalid"),
		},
		{
			name: "LLMResponse",
			err:  agentErrors.Newf(agentErrors.KindInternal, "LLM response error (%s/%s): %s", "test", "model", "error"),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			assert.False(t, common.IsRetryable(tc.err))
		})
	}
}

func TestIsRetryable_NilError(t *testing.T) {
	assert.False(t, common.IsRetryable(nil))
}

// RetryConfig 可从配置文件加载，每个导出字段都要有 json 标签。
func TestRetryConfigTagsEveryField(t *testing.T) {
	for f := range reflect.TypeFor[common.RetryConfig]().Fields() {
		if f.IsExported() {
			_, ok := f.Tag.Lookup("json")
			assert.True(t, ok, "RetryConfig.%s 缺少 json 标签", f.Name)
		}
	}
}
