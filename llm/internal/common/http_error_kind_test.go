package common_test

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/llm/internal/common"
)

// MapHTTPError 的外层错误先于内层 ProviderError 被 errors.As 命中，二者的 Kind 与可重试判断必须一致。
func TestMapHTTPError外层与ProviderError判断一致(t *testing.T) {
	for _, tc := range []struct {
		status int
		kind   agentErrors.Kind
		retry  bool
	}{
		{400, agentErrors.KindInvalidInput, false},
		{401, agentErrors.KindInvalidConfig, false},
		{403, agentErrors.KindPermissionDenied, false},
		{404, agentErrors.KindNotFound, false},
		{413, agentErrors.KindInvalidInput, false},
		{422, agentErrors.KindInvalidInput, false},
		{429, agentErrors.KindRateLimited, true},
		{500, agentErrors.KindUnavailable, true},
		{502, agentErrors.KindUnavailable, true},
		{503, agentErrors.KindUnavailable, true},
		{504, agentErrors.KindUnavailable, true},
		{418, agentErrors.KindInternal, false},
	} {
		t.Run(fmt.Sprint(tc.status), func(t *testing.T) {
			err := common.MapHTTPError(common.HTTPError{StatusCode: tc.status, Body: "失败"}, "test", "m", nil)
			var pe *llm.ProviderError
			require.ErrorAs(t, err, &pe)
			require.Equal(t, tc.kind, pe.ErrorKind())
			require.Equal(t, tc.retry, pe.Retryable())
			require.Equal(t, tc.kind, agentErrors.KindOf(err))
			require.Equal(t, tc.retry, agentErrors.IsRetryable(err))
			require.Equal(t, tc.retry, common.IsRetryable(err))
			require.Equal(t, tc.retry, llm.ClassifyError(err).Retryable)
			require.Contains(t, err.Error(), "test/m")
		})
	}
}
