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
