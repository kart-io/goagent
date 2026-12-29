package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

// 网关拒绝全部请求：六个示例都应只访问配置的端点，失败的示例都要报告，预期会失败的示例 6 除外。
func TestExamplesShareCustomEndpointAndReportFailures(t *testing.T) {
	var mu sync.Mutex
	keys := map[string]int{}
	var outside []string
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		keys[r.Header.Get("Authorization")]++
		mu.Unlock()
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = fmt.Fprint(w, `{"type":"error","error":{"type":"authentication_error","message":"密钥无效"}}`)
	}))
	defer gateway.Close()
	// 代理记录并拒绝发往其他地址的请求，测试不会产生外网流量。
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		outside = append(outside, r.Host)
		mu.Unlock()
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxy.Close()
	t.Setenv("HTTPS_PROXY", proxy.URL)
	t.Setenv("ANTHROPIC_API_BASE_URL", gateway.URL)
	t.Setenv("ANTHROPIC_BASE_URL", "")
	t.Setenv("ANTHROPIC_API_KEY", "gateway-key")

	err := run()

	mu.Lock()
	defer mu.Unlock()
	require.Empty(t, outside)
	require.Equal(t, map[string]int{"Bearer gateway-key": 7, "Bearer invalid-key": 1}, keys)
	for i := 1; i <= 5; i++ {
		require.ErrorContains(t, err, fmt.Sprintf("example %d (", i))
	}
	require.NotContains(t, err.Error(), "example 6")
}
