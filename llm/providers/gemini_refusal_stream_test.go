package providers

import (
	"context"
	"fmt"
	"io"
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

// K-18: Gemini 空响应、空流与中途断流必须包装为 ProviderError，使 ClassifyError 归类为可重试网络错误。
func TestGeminiUnexpectedEOFClassifiedAsRetryableNetwork(t *testing.T) {
	assertRetryableEOF := func(t *testing.T, err error) {
		t.Helper()
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		var pe *llm.ProviderError
		require.ErrorAs(t, err, &pe, "应包装为 *llm.ProviderError，实际 %T: %v", err, err)
		info := llm.ClassifyError(err)
		require.Equal(t, llm.ReasonNetwork, info.Reason)
		require.True(t, info.Retryable)
	}

	t.Run("decodeGeminiResponse空响应", func(t *testing.T) {
		_, err := decodeGeminiResponse(nil)
		assertRetryableEOF(t, err)
	})

	t.Run("首帧空流", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
		}))
		defer server.Close()
		p, err := NewGeminiWithOptions(llm.WithAPIKey("test"), llm.WithBaseURL(server.URL))
		require.NoError(t, err)
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, err = p.CompleteStream(ctx, &llm.CompletionRequest{Messages: []llm.Message{{Role: constants.RoleUser, Content: "q"}}})
		assertRetryableEOF(t, err)
	})

	t.Run("中途断流无结束原因", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			frame := &genai.GenerateContentResponse{
				Candidates: []*genai.Candidate{{Content: &genai.Content{Role: "model", Parts: []*genai.Part{{Text: "半截"}}}}},
			}
			data, _ := json.Marshal(frame)
			fmt.Fprintf(w, "data: %s\n\n", data)
		}))
		defer server.Close()
		p, err := NewGeminiWithOptions(llm.WithAPIKey("test"), llm.WithBaseURL(server.URL))
		require.NoError(t, err)
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		stream, err := p.CompleteStream(ctx, &llm.CompletionRequest{Messages: []llm.Message{{Role: constants.RoleUser, Content: "q"}}})
		require.NoError(t, err)
		var last *llm.StreamChunk
		for chunk := range stream {
			last = chunk
		}
		require.NotNil(t, last)
		require.True(t, last.Done)
		assertRetryableEOF(t, last.Error)
	})
}
