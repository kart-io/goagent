package evaluation

import (
	"context"
	"testing"
	"time"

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

type blockingMock struct{ budgetMock }

func (m *blockingMock) CompleteStream(ctx context.Context, r *llm.CompletionRequest) (<-chan *llm.StreamChunk, error) {
	ch := make(chan *llm.StreamChunk)
	go func() { <-ctx.Done(); close(ch) }()
	return ch, nil
}

// 前一条流占着串行名额时，后来者仍须遵守自己的截止时间，读数也不能被挡住。
func TestBudgetWaitHonorsContext(t *testing.T) {
	c := &BudgetClient{Client: &blockingMock{}, Budget: Budget{Model: "评测模型", MaxCalls: 2, MaxOutputTokens: 50}}
	first, stop := context.WithCancel(context.Background())
	stream, err := c.CompleteStream(first, &llm.CompletionRequest{})
	require.NoError(t, err)
	require.Equal(t, 1, c.Measurements().Calls)
	waiting, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err = c.CompleteStream(waiting, &llm.CompletionRequest{})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	stop()
	for range stream {
	}
	require.Equal(t, 1, c.Measurements().Calls, "未发出的调用不计数")
}
