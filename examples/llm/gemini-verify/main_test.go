package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// fakeGemini 按提示词返回固定答案或工具调用；usage 控制是否返回用量。
func fakeGemini(t *testing.T, usage bool) (*httptest.Server, *int) {
	t.Helper()
	n := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		raw, _ := io.ReadAll(r.Body)
		b := string(raw)
		if strings.Contains(r.URL.Path, "mbed") {
			v := "0.1,0.2"
			if n%2 == 0 {
				v = "0.3,0.1"
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"embeddings":[{"values":[%s]}]}`, v)
			return
		}
		part := `{"text":"42"}`
		call := func(id string) string {
			return `{"functionCall":{"id":"c` + id + `","name":"lookup","args":{"order_id":"` + id + `"}}}`
		}
		has := func(s string) bool { return strings.Contains(b, s) }
		switch {
		case has("先查询 FIRST-1") && !has("关联订单号为"):
			part = call("FIRST-1")
		case has("先查询 FIRST-1") && !has("退款期限为7天"):
			part = call("SECOND-2")
		case has("先查询 FIRST-1"), has("配送时效为3天"):
			part = `{"text":"7"}`
		case has("SHARED-1"):
			part = call("SHARED-1")
		}
		u := ""
		if usage {
			u = `,"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":2,"totalTokenCount":5}`
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[%s]},\"finishReason\":\"STOP\"}]%s}\n\n", part, u)
	}))
	t.Cleanup(s.Close)
	return s, &n
}

func runSuite(t *testing.T, suite string, usage bool) (string, int, error) {
	s, n := fakeGemini(t, usage)
	t.Setenv("GEMINI_BASE_URL", s.URL)
	t.Setenv("GEMINI_API_KEY", "fake-key")
	out := filepath.Join(t.TempDir(), "r.json")
	err := run([]string{"-live", "-repeats", "1", "-suite", suite, "-out", out})
	data, readErr := os.ReadFile(out)
	require.NoError(t, readErr)
	return string(data), *n, err
}

func TestSuitesPassWhenUsageIsReported(t *testing.T) {
	for suite, want := range map[string]int{"provider": 5, "native": 10} {
		data, requests, err := runSuite(t, suite, true)
		require.NoError(t, err, data)
		require.Equal(t, want, requests, suite)
	}
}

// README 声明 CompleteStream 与 StreamWithContext 验证用量；上游不返回时这两项应判失败，其余照常评分。
func TestMissingStreamUsageFailsVerification(t *testing.T) {
	data, _, err := runSuite(t, "provider", false)
	require.ErrorContains(t, err, "3/5 passed", data)
	require.Equal(t, 2, strings.Count(data, "missing usage"), data)
}
