package builder

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/llm/providers"
)

// 内置提供商指向不同 baseURL 的同名模型不能共用缓存；同一部署（含末尾斜杠差异）得到相同身份。
func TestBuiltinProviderIdentityIncludesBaseURL(t *testing.T) {
	constructors := map[string]func(...llm.ClientOption) (llm.Client, error){
		"openai":    func(o ...llm.ClientOption) (llm.Client, error) { return providers.NewOpenAIWithOptions(o...) },
		"anthropic": func(o ...llm.ClientOption) (llm.Client, error) { return providers.NewAnthropicWithOptions(o...) },
		"deepseek":  func(o ...llm.ClientOption) (llm.Client, error) { return providers.NewDeepSeekWithOptions(o...) },
		"gemini":    func(o ...llm.ClientOption) (llm.Client, error) { return providers.NewGeminiWithOptions(o...) },
		"kimi":      func(o ...llm.ClientOption) (llm.Client, error) { return providers.NewKimiWithOptions(o...) },
	}
	identity := func(t *testing.T, newClient func(...llm.ClientOption) (llm.Client, error), baseURL, model string) string {
		t.Helper()
		c, err := newClient(llm.WithAPIKey("k"), llm.WithBaseURL(baseURL), llm.WithModel(model))
		require.NoError(t, err)
		id, ok := clientIdentity(c, &llm.CompletionRequest{})
		require.True(t, ok)
		return id
	}
	for name, newClient := range constructors {
		t.Run(name, func(t *testing.T) {
			a := identity(t, newClient, "https://a.example/v1", "m")
			require.NotEqual(t, a, identity(t, newClient, "https://b.example/v1", "m"), "不同 baseURL")
			require.NotEqual(t, a, identity(t, newClient, "https://a.example/v1", "n"), "不同模型")
			require.Equal(t, a, identity(t, newClient, "https://a.example/v1/", "m"), "末尾斜杠不影响身份")
		})
	}
}
