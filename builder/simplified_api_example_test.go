package builder

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// 测试简化 API 的基本功能
func TestSimplifiedAPI(t *testing.T) {
	t.Run("Build 创建 Agent", func(t *testing.T) {
		client := NewMockLLMClient("test response")

		// 使用声明式 Build API，无需泛型参数
		agent, err := Build(context.Background(), Spec{
			Client:       client,
			SystemPrompt: "你是一个助手",
		})

		require.NoError(t, err)
		require.NotNil(t, agent)
	})

	t.Run("返回类型为 ConfigurableAgent", func(t *testing.T) {
		client := NewMockLLMClient("test response")

		// 返回的 agent 应该是 ConfigurableAgent 类型
		agent, err := Build(context.Background(), Spec{
			Client:       client,
			SystemPrompt: "测试",
		})

		require.NoError(t, err)

		// 类型断言应该成功
		var _ *ConfigurableAgent = agent
	})

}
