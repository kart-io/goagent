package builder

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
)

func TestFormattedOutputValidationErrorCode(t *testing.T) {
	a := &ConfigurableAgent{config: &AgentConfig{}}
	err := a.validateOutput(context.Background(), nil)
	require.Equal(t, agentErrors.KindInternal, agentErrors.KindOf(err))
	require.Contains(t, err.Error(), "最终输出不能为空")
}
