package providers

import (
	"testing"

	"github.com/kart-io/goagent/core/usage"
	agentllm "github.com/kart-io/goagent/llm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type reasoningResolver interface {
	agentllm.Client
	ResolveReasoning(*agentllm.CompletionRequest) *usage.ReasoningConfig
}

// TestProviderDefaultReasoningReachesPreflight provider 级 WithReasoning 须被请求前预检与用量记录读到。
func TestProviderDefaultReasoningReachesPreflight(t *testing.T) {
	budget := usage.ReasoningConfig{BudgetTokens: 1024, BudgetSet: true}
	high := usage.ReasoningConfig{Effort: "high"}
	geminiOpts := []agentllm.ClientOption{agentllm.WithAPIKey("k"), agentllm.WithModel("m"), agentllm.WithBaseURL("http://127.0.0.1:1"), agentllm.WithReasoning(budget)}
	deepseekOpts := []agentllm.ClientOption{agentllm.WithAPIKey("k"), agentllm.WithModel("m"), agentllm.WithReasoning(high)}
	tests := []struct {
		name        string
		newProvider func() (any, error)
		want        usage.ReasoningConfig
		wantErr     bool
	}{
		{name: "gemini 默认预算", newProvider: func() (any, error) { return NewGeminiWithOptions(geminiOpts...) }, want: budget},
		{name: "gemini 流式包装", newProvider: func() (any, error) { return NewGeminiStreamingWithOptions(geminiOpts...) }, want: budget},
		{name: "deepseek 默认 effort 预检拒绝", newProvider: func() (any, error) { return NewDeepSeekWithOptions(deepseekOpts...) }, want: high, wantErr: true},
		{name: "deepseek 流式包装", newProvider: func() (any, error) { return NewDeepSeekStreamingWithOptions(deepseekOpts...) }, want: high, wantErr: true},
		{name: "minimax 默认 effort", newProvider: func() (any, error) {
			return NewMiniMaxWithOptions(agentllm.WithAPIKey("k"), agentllm.WithModel("MiniMax-M2"), agentllm.WithReasoning(high))
		}, want: high},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := tt.newProvider()
			require.NoError(t, err)
			resolver, ok := p.(reasoningResolver)
			require.True(t, ok, "provider 须导出 ResolveReasoning")

			for _, req := range []*agentllm.CompletionRequest{nil, {}} {
				got := resolver.ResolveReasoning(req)
				require.NotNil(t, got, "未带请求级配置时返回客户端默认值")
				assert.Equal(t, tt.want, *got)
			}
			assert.Equal(t, &usage.ReasoningConfig{}, resolver.ResolveReasoning(&agentllm.CompletionRequest{Reasoning: &usage.ReasoningConfig{}}), "非 nil 空配置显式清除默认值")
			override := usage.ReasoningConfig{Effort: "none"}
			assert.Equal(t, &override, resolver.ResolveReasoning(&agentllm.CompletionRequest{Reasoning: &override}), "请求级配置优先")

			err = agentllm.ValidateReasoningRequest(resolver, &agentllm.CompletionRequest{})
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}
