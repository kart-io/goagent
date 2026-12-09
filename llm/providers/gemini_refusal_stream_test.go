package providers

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/genai"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/llm"
)

// 流式输出已产出部分正文后被安全策略截断：已发出的增量保留，终止块报告业务拒绝。
func TestGeminiStreamSafetyStopIsRejected(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		frames := []*genai.GenerateContentResponse{
			{Candidates: []*genai.Candidate{{Content: &genai.Content{Role: "model", Parts: []*genai.Part{{Text: "部分"}}}}}},
			{Candidates: []*genai.Candidate{{FinishReason: genai.FinishReasonSafety}}},
		}
		for _, f := range frames {
			data, _ := json.Marshal(f)
			fmt.Fprintf(w, "data: %s\n\n", data)
		}
	}))
	defer server.Close()
	p, err := NewGeminiWithOptions(llm.WithAPIKey("test"), llm.WithBaseURL(server.URL))
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	stream, err := p.CompleteStream(ctx, &llm.CompletionRequest{Messages: []llm.Message{{Role: constants.RoleUser, Content: "q"}}})
	require.NoError(t, err)
	var deltas strings.Builder
	var last *llm.StreamChunk
	for chunk := range stream {
		deltas.WriteString(chunk.Delta)
		last = chunk
	}
	require.Equal(t, "部分", deltas.String())
	require.NotNil(t, last)
	require.True(t, last.Done)
	require.Equal(t, agentErrors.KindRejected, agentErrors.KindOf(last.Error))
	require.Equal(t, `gemini: response blocked (finish="SAFETY")`, agentErrors.PublicMessage(last.Error))
}
