package interfaces_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
)

// G-23：AuthorityBindingError 必须归类为 KindPermissionDenied 且 IsFault 为 false，不得误报系统故障。
func TestAuthorityBindingErrorClassification(t *testing.T) {
	_, err := interfaces.BindAuthority(context.Background(), interfaces.Principal{}, interfaces.AuthorityScope{})
	require.Error(t, err)
	var bindErr *interfaces.AuthorityBindingError
	require.ErrorAs(t, err, &bindErr)
	require.Equal(t, agentErrors.KindPermissionDenied, agentErrors.KindOf(err))
	require.False(t, agentErrors.IsFault(err), "权限绑定拒绝是调用方/策略错误，不应归为系统故障")
}
