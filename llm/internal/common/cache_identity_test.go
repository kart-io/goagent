package common

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/usage"
	agentllm "github.com/kart-io/goagent/llm"
)

// 客户端默认值不在请求里，但会改变回答：不同默认值的客户端不能共用缓存条目。
func TestCacheIdentityCoversClientDefaults(t *testing.T) {
	identity := func(opts ...agentllm.ClientOption) string {
		return NewBaseProvider(append([]agentllm.ClientOption{agentllm.WithProvider("openai"), agentllm.WithBaseURL("https://网关/v1/"), agentllm.WithModel("m")}, opts...)...).CacheIdentity()
	}
	plain := identity()
	require.Equal(t, "openai\x00https://网关/v1\x00m", plain, "没有配置默认值时身份不变")
	require.Equal(t, plain, identity(agentllm.WithAPIKey("k"), agentllm.WithTimeout(1), agentllm.WithCustomHeaders(map[string]string{"X-Tenant": "t1"})), "不影响回答的设置不改变身份")
	seen := map[string]string{plain: "未配置"}
	for name, opt := range map[string]agentllm.ClientOption{
		"客服提示词":   agentllm.WithSystemPrompt("你是客服"),
		"翻译提示词":   agentllm.WithSystemPrompt("你是翻译"),
		"JSON 格式": agentllm.WithResponseFormat(agentllm.ResponseFormatJSON),
		"零温度":     agentllm.WithTemperature(0),
		"高温度":     agentllm.WithTemperature(1.5),
		"TopP":    agentllm.WithTopP(0.3),
		"输出上限":    agentllm.WithMaxTokens(64),
		"推理强度":    func(o *agentllm.LLMOptions) { o.Reasoning = &usage.ReasoningConfig{Effort: "high"} },
	} {
		id := identity(opt)
		require.Equal(t, id, identity(opt), "%s 的身份须稳定", name)
		require.NotContains(t, id, "客服", "提示词原文不进入身份")
		require.Empty(t, seen[id], "%s 与 %s 身份相同", name, seen[id])
		seen[id] = name
	}
}
