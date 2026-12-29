package agentbench

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/evaluation"
	"github.com/kart-io/goagent/interfaces"
)

// postThroughMeter 把 body 经 Meter 发给固定回复 reply 的上游，返回上游收到的请求和计量结果。
func postThroughMeter(t *testing.T, budget evaluation.Budget, body, reply string) (string, evaluation.Measurements) {
	t.Helper()
	var forwarded string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		forwarded = string(data)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, reply)
	}))
	defer upstream.Close()
	meter := &Meter{Endpoint: upstream.URL, Budget: budget}
	recorder := httptest.NewRecorder()
	meter.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/chat/completions", strings.NewReader(body)))
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	return forwarded, meter.Measurements()
}

func TestMeterKeepsTheOutputLimitFieldOfTheRequest(t *testing.T) {
	budget := evaluation.Budget{Model: "评测模型", MaxCalls: 1, MaxOutputTokens: 64, Temperature: 0.2}
	for name, tt := range map[string]struct{ body, want string }{
		"普通请求":      {`{"max_tokens":9,"temperature":1}`, `{"model":"评测模型","max_tokens":64,"temperature":0.2}`},
		"未带上限":      {`{}`, `{"model":"评测模型","max_tokens":64,"temperature":0.2}`},
		"推理模型请求":    {`{"max_completion_tokens":9}`, `{"model":"评测模型","max_completion_tokens":64}`},
		"新字段且带温度":   {`{"max_completion_tokens":9,"temperature":1}`, `{"model":"评测模型","max_completion_tokens":64,"temperature":0.2}`},
		"两个上限字段都有":  {`{"max_completion_tokens":9,"max_tokens":9}`, `{"model":"评测模型","max_completion_tokens":64}`},
		"新字段为 null": {`{"max_completion_tokens":null}`, `{"model":"评测模型","max_tokens":64,"temperature":0.2}`},
	} {
		t.Run(name, func(t *testing.T) {
			forwarded, _ := postThroughMeter(t, budget, tt.body, `{}`)
			require.JSONEq(t, tt.want, forwarded)
		})
	}
}

func TestRunEvaluatesReasoningModels(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		data, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		assert.NoError(t, json.Unmarshal(data, &body))
		if body["max_tokens"] != nil || body["temperature"] != nil {
			http.Error(w, `{"error":{"message":"Unsupported parameter","type":"invalid_request_error"}}`, http.StatusBadRequest)
			return
		}
		assert.EqualValues(t, 128, body["max_completion_tokens"])
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"id\":\"r\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"42\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer upstream.Close()
	cfg := testConfig(upstream.URL)
	cfg.Budget.Model = "gpt-5"
	result := Run(context.Background(), Case{ID: "算术", Question: "6*7", Answer: "42"}, cfg)
	require.True(t, result.Success, result.Error)
}

func TestMeterRecordsUsageBeforeForwardingIt(t *testing.T) {
	const usage = `{"choices":[],"usage":{"prompt_tokens":30,"completion_tokens":20,"total_tokens":50}}`
	for name, stream := range map[string]bool{"流式": true, "非流式": false} {
		t.Run(name, func(t *testing.T) {
			release := make(chan struct{})
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !stream {
					w.Header().Set("Content-Type", "application/json")
					_, _ = fmt.Fprint(w, usage)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				// 有的上游在每一帧都带累计用量，只能按最后一帧计一次。
				_, _ = fmt.Fprintf(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":30,\"completion_tokens\":5,\"total_tokens\":35}}\n\ndata: %s\n\ndata: [DONE]\n\n", usage)
				w.(http.Flusher).Flush()
				<-release // 发完 [DONE] 后仍不关闭连接
			}))
			defer upstream.Close()
			defer close(release)
			meter := &Meter{Endpoint: upstream.URL, Budget: testConfig(upstream.URL).Budget}
			var atDelivery evaluation.Measurements
			writer := &observedWriter{ResponseRecorder: httptest.NewRecorder(), onWrite: func(data string) {
				if strings.Contains(data, "[DONE]") || !stream {
					atDelivery = meter.Measurements()
				}
			}}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			writer.onDone = cancel
			meter.ServeHTTP(writer, httptest.NewRequestWithContext(ctx, http.MethodPost, "/chat/completions", strings.NewReader(fmt.Sprintf(`{"stream":%t}`, stream))))
			require.Equal(t, 50, atDelivery.Usage.TotalTokens, "调用方收到完整响应时用量须已入账")
			require.Equal(t, 1, atDelivery.UsageReports)
			require.Equal(t, atDelivery, meter.Measurements())
		})
	}
}

// observedWriter 在每次写出时回调；流结束标记写出后调用 onDone，模拟 SDK 读到 [DONE] 即断开。
type observedWriter struct {
	*httptest.ResponseRecorder
	onWrite func(string)
	onDone  func()
}

func (w *observedWriter) Write(data []byte) (int, error) {
	w.onWrite(string(data))
	if strings.Contains(string(data), "[DONE]") {
		w.onDone()
	}
	return w.ResponseRecorder.Write(data)
}

func TestAnswerComparisonIgnoresSurroundingSpaceOnBothSides(t *testing.T) {
	c := Case{ID: "订单", Question: "原样返回物流状态", Answer: "订单已发货。\n"}
	result := RunWithExecutor(context.Background(), c, testConfig("http://127.0.0.1:1"), "external", func(_ context.Context, _ string, _ Config, _ Case, _, onFinal func(string)) (int32, error) {
		onFinal("订单已发货。\n")
		return 0, nil
	})
	require.Empty(t, result.Error)
	require.True(t, result.Success)
}

func TestMeterForwardsOtherFieldsVerbatim(t *testing.T) {
	budget := evaluation.Budget{Model: "评测模型", MaxCalls: 1, MaxOutputTokens: 64}
	forwarded, _ := postThroughMeter(t, budget, `{"tools":[{"enum":[9007199254740993,1.10]}]}`, `{}`)
	require.Contains(t, forwarded, `"tools":[{"enum":[9007199254740993,1.10]}]`)
}

func TestMeterReadsCachedAndReasoningTokenDetails(t *testing.T) {
	budget := evaluation.Budget{Model: "评测模型", MaxCalls: 1, MaxOutputTokens: 64}
	_, measured := postThroughMeter(t, budget, `{}`, `{"usage":{"prompt_tokens":30,"completion_tokens":20,"total_tokens":50,"prompt_tokens_details":{"cached_tokens":24},"completion_tokens_details":{"reasoning_tokens":8}}}`)
	require.Equal(t, interfaces.TokenUsage{PromptTokens: 30, CompletionTokens: 20, TotalTokens: 50, CachedTokens: 24, ReasoningTokens: 8}, measured.Usage)
}
