package providers

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	agentllm "github.com/kart-io/goagent/llm"
)

func TestProviderRequestIgnoresMessageKind(t *testing.T) {
	marshal := func(t *testing.T, v any) []byte {
		b, err := json.Marshal(v)
		require.NoError(t, err)
		return b
	}
	providers := []struct {
		name   string
		encode func(t *testing.T, m agentllm.Message) []byte
	}{
		{"anthropic", func(t *testing.T, m agentllm.Message) []byte {
			msgs, system, err := anthropicMessages([]agentllm.Message{m}, "")
			require.NoError(t, err)
			return marshal(t, []any{msgs, system})
		}},
		{"gemini", func(t *testing.T, m agentllm.Message) []byte {
			contents, system, err := geminiMessages([]agentllm.Message{m}, "")
			require.NoError(t, err)
			return marshal(t, []any{contents, system})
		}},
		{"openai", func(t *testing.T, m agentllm.Message) []byte {
			return marshal(t, captureOpenAIMessages(t, m))
		}},
	}
	kinds := []struct {
		name string
		kind agentllm.Kind
	}{
		{"锚点", agentllm.KindAnchor},
		{"摘要", agentllm.KindSummary},
	}
	for _, p := range providers {
		for _, k := range kinds {
			t.Run(p.name+"/"+k.name, func(t *testing.T) {
				m := agentllm.UserMessage("同一内容")
				plain := p.encode(t, m)
				m.Kind = k.kind
				require.Equal(t, plain, p.encode(t, m))
			})
		}
	}
}
