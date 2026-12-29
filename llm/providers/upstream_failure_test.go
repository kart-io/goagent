package providers

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
	agentllm "github.com/kart-io/goagent/llm"
)

func greeting() *agentllm.CompletionRequest {
	return &agentllm.CompletionRequest{Messages: []agentllm.Message{agentllm.UserMessage("你好")}}
}

func nativeClients(t *testing.T, opts ...agentllm.ClientOption) map[string]agentllm.ToolStreamClient {
	t.Helper()
	opts = append([]agentllm.ClientOption{agentllm.WithAPIKey("sk-密钥")}, opts...)
	openaiClient, err := NewOpenAIWithOptions(opts...)
	require.NoError(t, err)
	deepseekClient, err := NewDeepSeekWithOptions(opts...)
	require.NoError(t, err)
	anthropicClient, err := NewAnthropicWithOptions(opts...)
	require.NoError(t, err)
	geminiClient, err := NewGeminiWithOptions(opts...)
	require.NoError(t, err)
	return map[string]agentllm.ToolStreamClient{"openai": openaiClient, "deepseek": deepseekClient, "anthropic": anthropicClient, "gemini": geminiClient}
}

func TestDialTimeoutIsRetryable(t *testing.T) {
	httpClient := &http.Client{Transport: &http.Transport{DialContext: (&net.Dialer{Timeout: time.Nanosecond}).DialContext}}
	for name, client := range nativeClients(t, agentllm.WithBaseURL("http://127.0.0.1:9"), agentllm.WithHTTPClient(httpClient)) {
		t.Run(name, func(t *testing.T) {
			_, err := client.CompleteStream(context.Background(), greeting())
			require.Error(t, err)
			require.Equal(t, agentllm.ClassifiedError{Reason: agentllm.ReasonNetwork, Retryable: true}, agentllm.ClassifyError(err), err.Error())
			require.True(t, agentErrors.IsRetryable(err))
			require.Equal(t, agentErrors.KindTimeout, agentErrors.KindOf(err))
		})
	}
}

func TestCallerDeadlineIsNotRetryable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}))
	defer server.Close()
	for name, client := range nativeClients(t, agentllm.WithBaseURL(server.URL)) {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			_, err := client.CompleteStream(ctx, greeting())
			require.ErrorIs(t, err, context.DeadlineExceeded)
			require.Equal(t, agentllm.ClassifiedError{Reason: agentllm.ReasonCanceled}, agentllm.ClassifyError(err))
			require.False(t, agentErrors.IsRetryable(err))
		})
	}
}

func TestDeepSeekEmbedRetriesClientTimeout(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}))
	defer server.Close()
	client, err := NewDeepSeekWithOptions(agentllm.WithAPIKey("k"), agentllm.WithBaseURL(server.URL), agentllm.WithTimeout(50*time.Millisecond), agentllm.WithEmbeddingRetries(1))
	require.NoError(t, err)
	_, err = client.Embed(context.Background(), "你好")
	require.Error(t, err)
	require.EqualValues(t, 2, requests.Load())
}
