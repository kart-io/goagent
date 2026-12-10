package providers

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/usage"
	agentllm "github.com/kart-io/goagent/llm"
)

// 流中途失败时，已由 message_start 报告的输入用量仍随终止块返回，供预算与计费核算。
func TestAnthropicStreamFailureCarriesUsage(t *testing.T) {
	cases := []struct {
		name  string
		event anthropicEvent
	}{
		{"error event", anthropicEvent{"error", `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`}},
		{"accumulate failure", anthropicEvent{"content_block_delta", `{"type":"content_block_delta","index":5,"delta":{"type":"text_delta","text":"x"}}`}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			events := append(append([]anthropicEvent{}, textEvents[:4]...), c.event)
			server := anthropicServer(t, events, nil)
			defer server.Close()
			stream, err := newTestAnthropic(t, server.URL).CompleteStream(context.Background(),
				&agentllm.CompletionRequest{Messages: []agentllm.Message{{Role: constants.RoleUser, Content: "q"}}})
			require.NoError(t, err)
			_, final := drain(t, stream)
			require.Error(t, final.Error)
			require.Equal(t, "你好", final.Content)
			require.NotNil(t, final.Usage)
			require.Equal(t, 14, final.Usage.PromptTokens)
			require.Equal(t, 4, final.Usage.CachedTokens)
			require.Equal(t, 1, final.Usage.CompletionTokens)
			require.Equal(t, 15, final.Usage.TotalTokens)
			require.Equal(t, usage.Prompt|usage.Completion|usage.Total|usage.Cached, final.Usage.Fields())
		})
	}
}
