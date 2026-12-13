package builder

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
)

// 宿主可按错误码修正启动或日志配置，无需从句柄错误消息猜测缺失项。
func TestBuilderConfigurationErrorsExposeCodeAndContext(t *testing.T) {
	a := &ConfigurableAgent{config: &agentConfig{}}
	_, err := a.Start(context.Background(), "run").Wait(context.Background())
	require.Equal(t, agentErrors.KindInvalidConfig, agentErrors.KindOf(err))
	require.Contains(t, err.Error(), "native_tool_stream")
	_, _, _, err = a.openSessionTurn(context.Background(), "run", nil)
	require.Equal(t, agentErrors.KindInvalidConfig, agentErrors.KindOf(err))
	require.Contains(t, err.Error(), "session_id")
}
