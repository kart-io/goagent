package providers

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	agentllm "github.com/kart-io/goagent/llm"
)

func respondingServer(t *testing.T, contentType, body string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", contentType)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)
	return server
}

func greeting() *agentllm.CompletionRequest {
	return &agentllm.CompletionRequest{Messages: []agentllm.Message{agentllm.UserMessage("你好")}}
}

func terminalChunk(t *testing.T, chunks <-chan *agentllm.StreamChunk) *agentllm.StreamChunk {
	t.Helper()
	var last *agentllm.StreamChunk
	for chunk := range chunks {
		last = chunk
	}
	require.NotNil(t, last)
	require.True(t, last.Done)
	return last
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

// 拨号超时与调用方的截止时间无关，应当可重试。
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

// 调用方自己的截止时间到期仍按取消处理。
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
	client, err := NewDeepSeekWithOptions(agentllm.WithAPIKey("k"), agentllm.WithEmbeddingModel("自建向量模型"), agentllm.WithBaseURL(server.URL), agentllm.WithTimeout(50*time.Millisecond), agentllm.WithEmbeddingRetries(1))
	require.NoError(t, err)
	_, err = client.Embed(context.Background(), "你好")
	require.Error(t, err)
	require.EqualValues(t, 2, requests.Load())
}

// 自定义请求头可能是网关凭据：同主机重定向照常携带，跨主机时不得发出。
func TestCustomAuthorizationStaysOnConfiguredHost(t *testing.T) {
	for _, name := range []string{"openai", "deepseek", "anthropic", "gemini"} {
		for _, sameHost := range []bool{true, false} {
			t.Run(name+map[bool]string{true: "/同主机", false: "/跨主机"}[sameHost], func(t *testing.T) {
				got := make(chan http.Header, 1)
				var server *httptest.Server
				server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Query().Get("moved") == "" {
						target := server.URL
						if !sameHost {
							target = strings.Replace(target, "127.0.0.1", "localhost", 1)
						}
						http.Redirect(w, r, target+r.URL.Path+"?moved=1", http.StatusTemporaryRedirect)
						return
					}
					got <- r.Header.Clone()
					w.WriteHeader(http.StatusBadRequest)
				}))
				defer server.Close()
				client := nativeClients(t, agentllm.WithBaseURL(server.URL), agentllm.WithCustomHeaders(map[string]string{"Authorization": "Bearer 网关令牌"}))[name]
				_, err := client.CompleteStream(context.Background(), greeting())
				require.Error(t, err)
				want := ""
				if sameHost {
					want = "Bearer 网关令牌"
				}
				require.Equal(t, want, (<-got).Get("Authorization"))
			})
		}
	}
}

func TestAnthropicTruncatedStreamIsRetryable(t *testing.T) {
	server := respondingServer(t, "text/event-stream", "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude\",\"content\":[],\"usage\":{\"input_tokens\":7,\"output_tokens\":1}}}\n\n"+
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"+
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"半句\"}}\n\n")
	chunks, err := nativeClients(t, agentllm.WithBaseURL(server.URL))["anthropic"].CompleteStream(context.Background(), greeting())
	require.NoError(t, err)
	last := terminalChunk(t, chunks)
	require.ErrorIs(t, last.Error, io.ErrUnexpectedEOF)
	require.Equal(t, agentllm.ClassifiedError{Reason: agentllm.ReasonNetwork, Retryable: true}, agentllm.ClassifyError(last.Error))
	require.Equal(t, "半句", last.Content)
	require.Equal(t, 7, last.Usage.PromptTokens)
	require.Empty(t, last.ToolCalls)
}

func TestOpenAIRefusalIsRejected(t *testing.T) {
	server := respondingServer(t, "text/event-stream", `data: {"choices":[{"index":0,"delta":{"role":"assistant","refusal":"抱歉，"}}]}`+"\n\n"+
		`data: {"choices":[{"index":0,"delta":{"refusal":"无法协助"},"finish_reason":"stop"}]}`+"\n\n"+
		`data: {"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`+"\n\ndata: [DONE]\n\n")
	chunks, err := nativeClients(t, agentllm.WithBaseURL(server.URL))["openai"].CompleteStream(context.Background(), greeting())
	require.NoError(t, err)
	last := terminalChunk(t, chunks)
	require.Equal(t, agentErrors.KindRejected, agentErrors.KindOf(last.Error))
	require.ErrorContains(t, last.Error, "抱歉，无法协助")
	require.False(t, agentErrors.IsRetryable(last.Error))
	require.Equal(t, 5, last.Usage.TotalTokens)
}

// 参数可能只写了一半，不能放进无错误的终止块。
func TestTruncatedToolCallsAreNotReturned(t *testing.T) {
	for finish, kind := range map[string]agentErrors.Kind{"length": agentErrors.KindInternal, "content_filter": agentErrors.KindRejected} {
		server := respondingServer(t, "text/event-stream", `data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"mock","arguments":"{\"路径\":\"/tmp/a"}}]}}]}`+"\n\n"+
			`data: {"choices":[{"index":0,"delta":{},"finish_reason":"`+finish+`"}]}`+"\n\ndata: [DONE]\n\n")
		for _, name := range []string{"openai", "deepseek"} {
			t.Run(name+"/"+finish, func(t *testing.T) {
				chunks, err := nativeClients(t, agentllm.WithBaseURL(server.URL))[name].CompleteToolsStream(context.Background(), greeting(), []interfaces.Tool{&MockTool{}})
				require.NoError(t, err)
				last := terminalChunk(t, chunks)
				require.Empty(t, last.ToolCalls)
				require.Error(t, last.Error)
				require.Equal(t, kind, agentErrors.KindOf(last.Error))
				require.Equal(t, finish, last.FinishReason)
			})
		}
	}
}

func TestGeminiIncompleteFinishKeepsLastFrame(t *testing.T) {
	server := respondingServer(t, "text/event-stream", `data: {"candidates":[{"content":{"role":"model","parts":[{"text":"前半"}]}}]}`+"\n\n"+
		`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"想法","thought":true},{"text":"后半"},{"functionCall":{"name":"mock","args":{}}}]},"finishReason":"MAX_TOKENS"}],"usageMetadata":{"totalTokenCount":3}}`+"\n\n")
	chunks, err := nativeClients(t, agentllm.WithBaseURL(server.URL))["gemini"].CompleteStream(context.Background(), greeting())
	require.NoError(t, err)
	last := terminalChunk(t, chunks)
	require.ErrorContains(t, last.Error, "MAX_TOKENS")
	require.Equal(t, "前半后半", last.Content)
	require.Equal(t, "想法", last.ReasoningContent)
	require.Equal(t, "MAX_TOKENS", last.FinishReason)
	require.Empty(t, last.ToolCalls)
	require.Nil(t, last.ProviderState)
}

func TestDeepSeekStreamRejectsNonSSEBody(t *testing.T) {
	server := respondingServer(t, "application/json", `{"choices":[{"message":{"content":"好"}}]}`+"\n")
	chunks, err := nativeClients(t, agentllm.WithBaseURL(server.URL))["deepseek"].CompleteStream(context.Background(), greeting())
	require.NoError(t, err)
	last := terminalChunk(t, chunks)
	require.ErrorContains(t, last.Error, "SSE")
	require.False(t, agentllm.ClassifyError(last.Error).Retryable)
}

func TestEmptyEmbeddingIsRejected(t *testing.T) {
	for _, vector := range []string{"null", "[]"} {
		server := respondingServer(t, "application/json", `{"data":[{"index":0,"embedding":`+vector+`},{"index":0,"embedding":[1,2]}]}`)
		openaiClient, err := NewOpenAIWithOptions(agentllm.WithAPIKey("k"), agentllm.WithBaseURL(server.URL))
		require.NoError(t, err)
		_, err = openaiClient.EmbedBatch(context.Background(), []string{"一", "二"})
		require.Error(t, err, vector)
		deepseekClient, err := NewDeepSeekWithOptions(agentllm.WithAPIKey("k"), agentllm.WithEmbeddingModel("自建向量模型"), agentllm.WithBaseURL(server.URL))
		require.NoError(t, err)
		_, err = deepseekClient.Embed(context.Background(), "一")
		require.Error(t, err, vector)
	}
}

func TestDeepSeekEmbedTrimsBaseURLSlash(t *testing.T) {
	path := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path <- r.URL.Path
		_, _ = io.WriteString(w, `{"data":[{"embedding":[1]}]}`)
	}))
	defer server.Close()
	client, err := NewDeepSeekWithOptions(agentllm.WithAPIKey("k"), agentllm.WithEmbeddingModel("自建向量模型"), agentllm.WithBaseURL(server.URL+"/v1/"))
	require.NoError(t, err)
	_, err = client.Embed(context.Background(), "一")
	require.NoError(t, err)
	require.Equal(t, "/v1/embeddings", <-path)
}

func TestListModelsReportsProviderError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "2")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"error":{"message":"请求过于频繁"}}`)
	}))
	defer server.Close()
	client, err := NewOpenAIWithOptions(agentllm.WithAPIKey("k"), agentllm.WithBaseURL(server.URL))
	require.NoError(t, err)
	_, err = client.ListModels(context.Background())
	var providerErr *agentllm.ProviderError
	require.ErrorAs(t, err, &providerErr)
	require.Equal(t, http.StatusTooManyRequests, providerErr.StatusCode)
	require.Equal(t, 2*time.Second, providerErr.RetryAfter)
	require.Equal(t, agentErrors.KindRateLimited, agentErrors.KindOf(err))
}

type deadlineTripper struct{ calls atomic.Int32 }

func (d *deadlineTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	d.calls.Add(1)
	<-req.Context().Done()
	return nil, req.Context().Err()
}

// 传输层不是 *http.Transport 时，http.Client 的超时可能以裸的 context.DeadlineExceeded 返回，不能当作调用方取消。
func TestDeepSeekBareClientTimeoutIsRetryable(t *testing.T) {
	bare := &url.Error{Op: "Post", URL: "http://模型网关/embeddings", Err: context.DeadlineExceeded}

	err := clientTimeout(context.Background(), bare)
	pe := &agentllm.ProviderError{Err: err}
	require.True(t, pe.Retryable())
	require.Equal(t, agentErrors.KindTimeout, pe.ErrorKind())
	require.Equal(t, agentllm.ReasonNetwork, agentllm.ClassifyError(pe).Reason)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Equal(t, bare.Error(), err.Error())

	expired, cancel := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer cancel()
	require.False(t, (&agentllm.ProviderError{Err: clientTimeout(expired, bare)}).Retryable(), "调用方截止时间到期不重试")
	require.Same(t, io.EOF, clientTimeout(context.Background(), io.EOF), "其他错误原样返回")
}

func TestDeepSeekEmbedCallerDeadlineIsNotRetried(t *testing.T) {
	tripper := &deadlineTripper{}
	client, err := NewDeepSeekWithOptions(agentllm.WithAPIKey("k"), agentllm.WithEmbeddingModel("自建向量模型"), agentllm.WithBaseURL("http://127.0.0.1:1"), agentllm.WithEmbeddingRetries(3), agentllm.WithHTTPClient(&http.Client{Transport: tripper}))
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err = client.Embed(ctx, "你好")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Equal(t, agentllm.ReasonCanceled, agentllm.ClassifyError(err).Reason)
	require.EqualValues(t, 1, tripper.calls.Load())
}
