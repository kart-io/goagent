package providers

import (
	"reflect"
	"testing"

	agentllm "github.com/kart-io/goagent/llm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestProviderExportedMethodsExcludeInternalHelpers 内部 common 的辅助方法不得经嵌入提升为 provider 的导出 API。
func TestProviderExportedMethodsExcludeInternalHelpers(t *testing.T) {
	newProviders := map[string]func() (any, error){
		"openai":    func() (any, error) { return NewOpenAIWithOptions(agentllm.WithAPIKey("k"), agentllm.WithModel("m")) },
		"deepseek":  func() (any, error) { return NewDeepSeekWithOptions(agentllm.WithAPIKey("k"), agentllm.WithModel("m")) },
		"anthropic": func() (any, error) { return NewAnthropicWithOptions(agentllm.WithAPIKey("k"), agentllm.WithModel("m")) },
		"gemini": func() (any, error) {
			return NewGeminiWithOptions(agentllm.WithAPIKey("k"), agentllm.WithModel("m"), agentllm.WithBaseURL("http://127.0.0.1:1"))
		},
	}
	hidden := []string{"Config", "BaseProvider", "ProviderCapabilities", "GetModel", "GetMaxTokens", "GetTemperature", "ResolveTemperature",
		"GetTimeout", "WithTimeout", "GetTopP", "MaxTokensValue", "ApplyProviderDefaults", "EnsureAPIKey", "EnsureBaseURL", "EnsureModel",
		"ResolveReasoning", "RejectReasoning", "AddCapability"}
	for name, newProvider := range newProviders {
		t.Run(name, func(t *testing.T) {
			p, err := newProvider()
			require.NoError(t, err)
			typ := reflect.TypeOf(p)
			for _, member := range hidden {
				_, isMethod := typ.MethodByName(member)
				_, isField := typ.Elem().FieldByName(member)
				assert.False(t, isMethod || isField, "%s 不应导出", member)
			}

			checker, ok := p.(agentllm.CapabilityChecker)
			require.True(t, ok, "provider 须实现 CapabilityChecker")
			assert.True(t, checker.HasCapability(agentllm.CapabilityChat))
			assert.Contains(t, checker.Capabilities(), agentllm.CapabilityChat)

			named, ok := p.(interface {
				ModelName() string
				CacheIdentity() string
			})
			require.True(t, ok)
			assert.Equal(t, "m", named.ModelName())
			assert.Contains(t, named.CacheIdentity(), "m")
		})
	}
}
