package providers_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sashabaranov/go-openai"
	"github.com/stretchr/testify/require"
	"google.golang.org/genai"

	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/llm/internal/common"
	"github.com/kart-io/goagent/llm/providers"
)

func Test提供方真实HTTP保留错误码与恢复信息(t *testing.T) {
	for _, name := range []string{"openai", "gemini"} {
		for _, mode := range []string{"complete", "embed"} {
			for _, tc := range []struct {
				status int
				code   agentErrors.Kind
				reason llm.ErrorReason
				retry  bool
			}{
				{429, agentErrors.KindRateLimited, llm.ReasonRateLimit, true},
				{401, agentErrors.KindInvalidConfig, llm.ReasonAuth, false},
				{403, agentErrors.KindPermissionDenied, llm.ReasonAuth, false},
				{503, agentErrors.KindUnavailable, llm.ReasonServer, true},
			} {
				t.Run(fmt.Sprintf("%s/%s/%d", name, mode, tc.status), func(t *testing.T) {
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						w.Header().Set("Content-Type", "application/json")
						w.Header().Set("Retry-After", "2")
						w.WriteHeader(tc.status)
						fmt.Fprintf(w, `{"error":{"code":%d,"message":"请求失败","status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"2s"}]}}`, tc.status)
					}))
					defer server.Close()
					opts := []llm.ClientOption{llm.WithAPIKey("test"), llm.WithBaseURL(server.URL)}
					var client llm.Client
					var err error
					if name == "openai" {
						client, err = providers.NewOpenAIWithOptions(opts...)
					} else {
						client, err = providers.NewGeminiWithOptions(opts...)
					}
					require.NoError(t, err)
					if mode == "embed" {
						_, err = client.(interface {
							Embed(context.Context, string) ([]float32, error)
						}).Embed(context.Background(), "q")
					} else {
						_, err = llm.Complete(context.Background(), client, &llm.CompletionRequest{Messages: []llm.Message{llm.UserMessage("q")}})
					}
					require.Error(t, err)
					require.Equal(t, tc.code, agentErrors.KindOf(err))
					classification := llm.ClassifyError(err)
					require.Equal(t, tc.reason, classification.Reason)
					require.Equal(t, tc.retry, common.IsRetryable(err))
					require.Equal(t, tc.retry, agentErrors.IsRetryable(err))
					var pe *llm.ProviderError
					require.ErrorAs(t, err, &pe)
					require.Equal(t, tc.status, pe.StatusCode)
					if tc.status == 429 || tc.status == 503 {
						require.Equal(t, 2*time.Second, pe.RetryAfter)
					}
					if name == "openai" {
						var sdk *openai.APIError
						require.ErrorAs(t, err, &sdk)
					} else {
						var sdk genai.APIError
						require.ErrorAs(t, err, &sdk)
					}
				})
			}
		}
	}
}

func TestDeepSeekEmbed证书失败只请求一次(t *testing.T) {
	var connections atomic.Int32
	server := httptest.NewUnstartedServer(http.NotFoundHandler())
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	server.StartTLS()
	defer server.Close()
	client, err := providers.NewDeepSeekWithOptions(llm.WithAPIKey("test"), llm.WithEmbeddingModel("自建向量模型"), llm.WithBaseURL(server.URL))
	require.NoError(t, err)
	_, err = client.Embed(context.Background(), "q")
	require.Error(t, err)
	require.Equal(t, int32(1), connections.Load())
	require.False(t, common.IsRetryable(err))
	var pe *llm.ProviderError
	require.True(t, errors.As(err, &pe))
}

func Test提供方真实请求超时与取消保留原因(t *testing.T) {
	for _, name := range []string{"openai", "gemini"} {
		for _, mode := range []string{"complete", "embed"} {
			for _, canceled := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/取消=%t", name, mode, canceled), func(t *testing.T) {
					ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
					defer cancel()
					release := make(chan struct{})
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if canceled {
							cancel()
						}
						select {
						case <-r.Context().Done():
						case <-release:
						}
					}))
					defer server.Close()
					defer close(release)
					opts := []llm.ClientOption{llm.WithAPIKey("test"), llm.WithBaseURL(server.URL)}
					var client llm.Client
					var err error
					if name == "openai" {
						client, err = providers.NewOpenAIWithOptions(opts...)
					} else {
						client, err = providers.NewGeminiWithOptions(opts...)
					}
					require.NoError(t, err)
					if mode == "embed" {
						_, err = client.(interface {
							Embed(context.Context, string) ([]float32, error)
						}).Embed(ctx, "q")
					} else {
						_, err = llm.Complete(ctx, client, &llm.CompletionRequest{Messages: []llm.Message{llm.UserMessage("q")}})
					}
					expectedCause := context.DeadlineExceeded
					expectedCode := agentErrors.KindTimeout
					if canceled {
						expectedCause, expectedCode = context.Canceled, agentErrors.KindCanceled
					}
					require.ErrorIs(t, err, expectedCause)
					require.Equal(t, expectedCode, agentErrors.KindOf(err))
					require.Equal(t, llm.ReasonCanceled, llm.ClassifyError(err).Reason)
					require.False(t, common.IsRetryable(err))
				})
			}
		}
	}
}

// 连接被服务端直接关闭属于暂时性错误：重试耗尽后的外层错误与 ProviderError 对可重试的判断须一致。
func TestDeepSeek连接中断两种可重试判断一致(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}))
	defer server.Close()
	client, err := providers.NewDeepSeekWithOptions(llm.WithAPIKey("test"), llm.WithEmbeddingModel("自建向量模型"), llm.WithBaseURL(server.URL))
	require.NoError(t, err)
	_, err = client.Embed(context.Background(), "q")
	require.Error(t, err)
	var pe *llm.ProviderError
	require.ErrorAs(t, err, &pe)
	require.True(t, pe.Retryable(), "连接被关闭应判为暂时性错误：%v", err)
	require.True(t, common.IsRetryable(err))
	require.True(t, agentErrors.IsRetryable(err), "外层错误不得遮蔽 ProviderError 的可重试判断")
	require.Equal(t, pe.ErrorKind(), agentErrors.KindOf(err))
	require.Contains(t, err.Error(), "deepseek/")
}
