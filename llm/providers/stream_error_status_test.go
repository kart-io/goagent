package providers

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
	agentllm "github.com/kart-io/goagent/llm"
)

// 流已开始后经 error 帧报告的失败按 code 与 type 推出状态码，与同类 HTTP 错误响应的分类一致。
func TestOpenAIStreamErrorFrameClassifiedByTypeAndCode(t *testing.T) {
	cases := []struct {
		name      string
		frame     string
		kind      agentErrors.Kind
		retryable bool
		reason    agentllm.ErrorReason
	}{
		{"server_error", `{"error":{"message":"boom","type":"server_error"}}`, agentErrors.KindUnavailable, true, agentllm.ReasonServer},
		{"rate_limit_exceeded", `{"error":{"message":"slow down","type":"requests","code":"rate_limit_exceeded"}}`, agentErrors.KindRateLimited, true, agentllm.ReasonRateLimit},
		{"insufficient_quota", `{"error":{"message":"quota","type":"insufficient_quota","code":"insufficient_quota"}}`, agentErrors.KindRateLimited, false, agentllm.ReasonQuota},
		{"context_length_exceeded", `{"error":{"message":"maximum context length is 8192 tokens","type":"invalid_request_error","code":"context_length_exceeded"}}`, agentErrors.KindInvalidInput, false, agentllm.ReasonContextLength},
		{"invalid_api_key", `{"error":{"message":"bad key","type":"invalid_request_error","code":"invalid_api_key"}}`, agentErrors.KindInvalidConfig, false, agentllm.ReasonAuth},
		{"model_not_found", `{"error":{"message":"no model","type":"invalid_request_error","code":"model_not_found"}}`, agentErrors.KindNotFound, false, agentllm.ReasonNotFound},
		{"invalid_request_error", `{"error":{"message":"bad","type":"invalid_request_error"}}`, agentErrors.KindInvalidInput, false, agentllm.ReasonBadRequest},
		// Kimi 只给 type，没有 code：https://platform.kimi.com/docs/api/errors
		{"engine_overloaded_error", `{"error":{"message":"The engine is currently overloaded, please try again later","type":"engine_overloaded_error"}}`, agentErrors.KindRateLimited, true, agentllm.ReasonRateLimit},
		{"rate_limit_reached_error", `{"error":{"message":"Organization-level RPM limit reached","type":"rate_limit_reached_error"}}`, agentErrors.KindRateLimited, true, agentllm.ReasonRateLimit},
		{"exceeded_current_quota_error", `{"error":{"message":"Token quota is insufficient","type":"exceeded_current_quota_error"}}`, agentErrors.KindRateLimited, false, agentllm.ReasonQuota},
		{"unexpected_output", `{"error":{"message":"内部错误","type":"unexpected_output"}}`, agentErrors.KindUnavailable, true, agentllm.ReasonServer},
		{"server_unavailable", `{"error":{"message":"暂时不可用","type":"server_unavailable"}}`, agentErrors.KindUnavailable, true, agentllm.ReasonServer},
		// OpenRouter 的数字 code 就是状态码；不在 400–599 时落回按 type 查表。
		{"数字 code", `{"error":{"message":"busy","type":"server_error","code":429}}`, agentErrors.KindRateLimited, true, agentllm.ReasonRateLimit},
		{"非状态码的数字 code", `{"error":{"message":"busy","type":"server_error","code":2056}}`, agentErrors.KindUnavailable, true, agentllm.ReasonServer},
		// 未登记的类型没有状态码，归为内部错误。
		{"unlisted", `{"error":{"message":"odd","type":"unlisted_error"}}`, agentErrors.KindInternal, false, agentllm.ReasonUnknown},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"部分\"}}]}\n\n")
				_, _ = fmt.Fprintf(w, "data: %s\n\n", c.frame)
			}))
			defer server.Close()
			p, err := NewOpenAIWithOptions(agentllm.WithAPIKey("test"), agentllm.WithBaseURL(server.URL))
			require.NoError(t, err)
			stream, err := p.CompleteStream(context.Background(), &agentllm.CompletionRequest{Messages: []agentllm.Message{agentllm.UserMessage("q")}})
			require.NoError(t, err)
			var final error
			for chunk := range stream {
				if chunk.Done {
					final = chunk.Error
				}
			}
			require.Error(t, final)
			assert.Equal(t, c.kind, agentErrors.KindOf(final), "Kind")
			assert.Equal(t, c.retryable, agentErrors.IsRetryable(final), "IsRetryable")
			class := agentllm.ClassifyError(final)
			assert.Equal(t, c.reason, class.Reason, "Reason")
			assert.Equal(t, c.retryable, class.Retryable, "Class.Retryable")
		})
	}
}

// 带 HTTP 状态码的错误响应以状态码为准，body 里的 code 不改写它。
func TestOpenAIHTTPErrorStatusNotOverriddenByCode(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = fmt.Fprint(w, `{"error":{"message":"maximum context length is 8192 tokens","type":"invalid_request_error","code":"context_length_exceeded"}}`)
	}))
	defer server.Close()
	p, err := NewOpenAIWithOptions(agentllm.WithAPIKey("test"), agentllm.WithBaseURL(server.URL))
	require.NoError(t, err)
	_, err = p.CompleteStream(context.Background(), &agentllm.CompletionRequest{Messages: []agentllm.Message{agentllm.UserMessage("q")}})
	require.Error(t, err)
	var pe *agentllm.ProviderError
	require.ErrorAs(t, err, &pe)
	assert.Equal(t, http.StatusInternalServerError, pe.StatusCode)
	assert.Equal(t, agentllm.ReasonServer, agentllm.ClassifyError(err).Reason)
}

// Gemini 流同样受空闲与总时限约束，超限以可重试的超时结束，不等调用方的 ctx。
func TestGeminiStreamWatchdog(t *testing.T) {
	const frame = `data: {"candidates":[{"content":{"parts":[{"text":"片段"}]}}]}` + "\n\n"
	cases := []struct {
		name  string
		opts  []agentllm.ClientOption
		serve func(w http.ResponseWriter, r *http.Request)
		sync  bool
	}{
		{"首包前停住", []agentllm.ClientOption{agentllm.WithStreamIdleTimeout(200 * time.Millisecond)}, func(w http.ResponseWriter, r *http.Request) {
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}, true},
		{"首包前超总时限", []agentllm.ClientOption{agentllm.WithStreamTimeout(200 * time.Millisecond)}, func(w http.ResponseWriter, r *http.Request) {
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}, true},
		{"首包后停住", []agentllm.ClientOption{agentllm.WithStreamIdleTimeout(200 * time.Millisecond)}, func(w http.ResponseWriter, r *http.Request) {
			_, _ = fmt.Fprint(w, frame)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}, false},
		{"持续慢发超总时限", []agentllm.ClientOption{agentllm.WithStreamIdleTimeout(time.Second), agentllm.WithStreamTimeout(300 * time.Millisecond)}, func(w http.ResponseWriter, r *http.Request) {
			for {
				_, _ = fmt.Fprint(w, frame)
				w.(http.Flusher).Flush()
				select {
				case <-r.Context().Done():
					return
				case <-time.After(50 * time.Millisecond):
				}
			}
		}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				c.serve(w, r)
			}))
			defer server.Close()
			p, err := NewGeminiWithOptions(append([]agentllm.ClientOption{agentllm.WithAPIKey("test"), agentllm.WithBaseURL(server.URL)}, c.opts...)...)
			require.NoError(t, err)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			start := time.Now()
			stream, err := p.CompleteStream(ctx, &agentllm.CompletionRequest{Messages: []agentllm.Message{agentllm.UserMessage("q")}})
			if !c.sync {
				require.NoError(t, err)
				for chunk := range stream {
					if chunk.Done {
						err = chunk.Error
					}
				}
			}
			require.Error(t, err)
			require.Less(t, time.Since(start), 5*time.Second, "应由看门狗中断，而不是等调用方的 ctx")
			assert.True(t, agentErrors.IsRetryable(err), "IsRetryable: %v", err)
			assert.Equal(t, agentErrors.KindTimeout, agentErrors.KindOf(err))
		})
	}
}

// 调用方自己取消不报成看门狗超时；未设时限的流照常结束。
func TestGeminiStreamWatchdogLeavesCallerOutcome(t *testing.T) {
	const frame = `data: {"candidates":[{"content":{"parts":[{"text":"片段"}]}}]}` + "\n\n"
	t.Run("调用方取消", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, frame)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}))
		defer server.Close()
		p, err := NewGeminiWithOptions(agentllm.WithAPIKey("test"), agentllm.WithBaseURL(server.URL), agentllm.WithStreamIdleTimeout(5*time.Second))
		require.NoError(t, err)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		stream, err := p.CompleteStream(ctx, &agentllm.CompletionRequest{Messages: []agentllm.Message{agentllm.UserMessage("q")}})
		require.NoError(t, err)
		start := time.Now()
		var final error
		for chunk := range stream {
			if chunk.Done {
				final = chunk.Error
				continue
			}
			cancel()
		}
		require.Less(t, time.Since(start), 3*time.Second)
		require.ErrorIs(t, final, context.Canceled)
		assert.NotEqual(t, agentErrors.KindTimeout, agentErrors.KindOf(final))
	})
	t.Run("未设时限", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, frame)
			_, _ = fmt.Fprint(w, `data: {"candidates":[{"content":{"parts":[{"text":"完"}]},"finishReason":"STOP"}]}`+"\n\n")
		}))
		defer server.Close()
		p, err := NewGeminiWithOptions(agentllm.WithAPIKey("test"), agentllm.WithBaseURL(server.URL))
		require.NoError(t, err)
		stream, err := p.CompleteStream(context.Background(), &agentllm.CompletionRequest{Messages: []agentllm.Message{agentllm.UserMessage("q")}})
		require.NoError(t, err)
		var final *agentllm.StreamChunk
		for chunk := range stream {
			if chunk.Done {
				final = chunk
			}
		}
		require.NotNil(t, final)
		require.NoError(t, final.Error)
		assert.Equal(t, "片段完", final.Content)
	})
}

// 消费者读得慢不算上游空闲：帧间隔远小于空闲时限的流，即使调用方每片都读得比时限慢，也应正常结束。
func TestStreamIdleTimeoutExcludesConsumerTime(t *testing.T) {
	const idle = 150 * time.Millisecond
	sse := func(frames ...string) func(w http.ResponseWriter, r *http.Request) {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			for _, f := range frames {
				_, _ = fmt.Fprint(w, f)
				w.(http.Flusher).Flush()
				select {
				case <-r.Context().Done():
					return
				case <-time.After(20 * time.Millisecond):
				}
			}
		}
	}
	anthropicFrame := func(name, data string) string { return "event: " + name + "\ndata: " + data + "\n\n" }
	cases := []struct {
		name  string
		serve func(w http.ResponseWriter, r *http.Request)
		open  func(url string) (agentllm.Client, error)
	}{
		{"openai", sse(
			`data: {"choices":[{"index":0,"delta":{"content":"一"}}]}`+"\n\n",
			`data: {"choices":[{"index":0,"delta":{"content":"二"}}]}`+"\n\n",
			`data: {"choices":[{"index":0,"delta":{"content":"三"},"finish_reason":"stop"}]}`+"\n\n",
			"data: [DONE]\n\n",
		), func(url string) (agentllm.Client, error) {
			p, err := NewOpenAIWithOptions(agentllm.WithAPIKey("test"), agentllm.WithBaseURL(url), agentllm.WithStreamIdleTimeout(idle))
			return p, err
		}},
		{"anthropic", sse(
			anthropicFrame("message_start", `{"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"m","content":[],"stop_reason":null,"usage":{"input_tokens":1,"output_tokens":1}}}`),
			anthropicFrame("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`),
			anthropicFrame("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"一"}}`),
			anthropicFrame("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"二"}}`),
			anthropicFrame("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"三"}}`),
			anthropicFrame("content_block_stop", `{"type":"content_block_stop","index":0}`),
			anthropicFrame("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3}}`),
			anthropicFrame("message_stop", `{"type":"message_stop"}`),
		), func(url string) (agentllm.Client, error) {
			p, err := NewAnthropicWithOptions(agentllm.WithAPIKey("test"), agentllm.WithBaseURL(url), agentllm.WithStreamIdleTimeout(idle))
			return p, err
		}},
		{"gemini", sse(
			`data: {"candidates":[{"content":{"parts":[{"text":"一"}]}}]}`+"\n\n",
			`data: {"candidates":[{"content":{"parts":[{"text":"二"}]}}]}`+"\n\n",
			`data: {"candidates":[{"content":{"parts":[{"text":"三"}]},"finishReason":"STOP"}]}`+"\n\n",
		), func(url string) (agentllm.Client, error) {
			p, err := NewGeminiWithOptions(agentllm.WithAPIKey("test"), agentllm.WithBaseURL(url), agentllm.WithStreamIdleTimeout(idle))
			return p, err
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(c.serve))
			defer server.Close()
			p, err := c.open(server.URL)
			require.NoError(t, err)
			stream, err := p.CompleteStream(context.Background(), &agentllm.CompletionRequest{Messages: []agentllm.Message{agentllm.UserMessage("q")}})
			require.NoError(t, err)
			var final *agentllm.StreamChunk
			for chunk := range stream {
				if chunk.Done {
					final = chunk
					continue
				}
				time.Sleep(3 * idle)
			}
			require.NotNil(t, final)
			require.NoError(t, final.Error)
			assert.Equal(t, "一二三", final.Content)
		})
	}
}

// 服务排队时会连续发送保活注释，数量不限；SDK 默认在 300 行后报错。
func TestStreamToleratesManyKeepAliveComments(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, strings.Repeat(": keep-alive\n\n", 1000))
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"已发货\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()
	opts := []agentllm.ClientOption{agentllm.WithAPIKey("test"), agentllm.WithBaseURL(server.URL)}
	openAI, err := NewOpenAIWithOptions(opts...)
	require.NoError(t, err)
	deepSeek, err := NewDeepSeekWithOptions(opts...)
	require.NoError(t, err)
	for name, client := range map[string]agentllm.Client{"openai": openAI, "deepseek": deepSeek} {
		t.Run(name, func(t *testing.T) {
			resp, err := agentllm.Complete(context.Background(), client, &agentllm.CompletionRequest{Messages: []agentllm.Message{agentllm.UserMessage("订单到哪了")}})
			require.NoError(t, err)
			require.Equal(t, "已发货", resp.Content)
		})
	}
}

// Kimi 欠费以 HTTP 429 与 exceeded_current_quota_error 返回，重试无用，须与按分钟限流区分。
func TestKimiQuotaErrorIsNotRetryable(t *testing.T) {
	for errType, retryable := range map[string]bool{"exceeded_current_quota_error": false, "rate_limit_reached_error": true} {
		t.Run(errType, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = fmt.Fprintf(w, `{"error":{"message":"请求被拒绝","type":%q}}`, errType)
			}))
			defer server.Close()
			p, err := NewKimiWithOptions(agentllm.WithAPIKey("test"), agentllm.WithBaseURL(server.URL))
			require.NoError(t, err)
			_, err = p.CompleteStream(context.Background(), &agentllm.CompletionRequest{Messages: []agentllm.Message{agentllm.UserMessage("你好")}})
			require.Error(t, err)
			assert.Equal(t, retryable, agentErrors.IsRetryable(err))
		})
	}
}
