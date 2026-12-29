package evaluation

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	shared "github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/llm"
)

type budgetMock struct {
	llm.Client
	requests []*llm.CompletionRequest
}

func (m *budgetMock) CompleteStream(ctx context.Context, r *llm.CompletionRequest) (<-chan *llm.StreamChunk, error) {
	m.requests = append(m.requests, r)
	ch := make(chan *llm.StreamChunk, 1)
	ch <- &llm.StreamChunk{Done: true, FinishReason: "stop", Usage: &llm.Usage{PromptTokens: 8, CompletionTokens: 2, TotalTokens: 10}}
	close(ch)
	return ch, nil
}
func (m *budgetMock) Provider() shared.Provider { return shared.ProviderCustom }

func TestBudgetStopsCallsAndMeasuresActualUsage(t *testing.T) {
	m := &budgetMock{}
	c := &BudgetClient{Client: m, Budget: Budget{Model: "same-model", MaxCalls: 2, MaxOutputTokens: 50, ObservedTokens: 10}}
	_, err := llm.Chat(context.Background(), c, nil)
	require.NoError(t, err)
	_, err = llm.Chat(context.Background(), c, nil)
	require.ErrorIs(t, err, ErrEvaluationBudgetExceeded)
	require.Len(t, m.requests, 1)
	require.Equal(t, 50, m.requests[0].MaxTokens)
	require.Equal(t, "same-model", m.requests[0].Model)
	require.Equal(t, 10, c.Measurements().Usage.TotalTokens)
	require.Equal(t, 0.000012, EstimatedCost(c.Measurements().Usage, 1, 2))
}

func TestBudgetZeroTemperatureOverridesClientDefault(t *testing.T) {
	m := &budgetMock{}
	c := &BudgetClient{Client: m, Budget: Budget{Model: "same-model", MaxCalls: 1, MaxOutputTokens: 50}}
	_, err := llm.Chat(context.Background(), c, nil)
	require.NoError(t, err)
	require.Zero(t, m.requests[0].Temperature)
	require.True(t, m.requests[0].TemperatureSet, "预算温度 0 须显式发送，否则供应商客户端会用自己的默认温度")
}
