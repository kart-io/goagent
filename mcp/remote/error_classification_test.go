package remote

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
)

func TestMCP边界错误分类(t *testing.T) {
	_, err := Tools(context.Background(), nil)
	require.Equal(t, agentErrors.KindInvalidConfig, agentErrors.KindOf(err))
	var detail *agentErrors.Error
	require.ErrorAs(t, err, &detail)
	require.Equal(t, "MCP session is required", detail.Message)

	_, err = (&remoteTool{name: "lookup"}).Invoke(context.Background(), nil)
	require.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(err))
	require.ErrorAs(t, err, &detail)
	require.Equal(t, "MCP tool input is required", detail.Message)
}
