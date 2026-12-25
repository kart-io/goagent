package httpclient

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestDefaultRetrySkipsNonIdempotentMethods(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		// 断开连接制造网络错误，这是 resty 默认会重试的情形。
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}))
	t.Cleanup(srv.Close)

	cases := []struct {
		method   string
		wantHits int32
	}{
		{http.MethodPost, 1},
		{http.MethodPatch, 1},
		{http.MethodGet, 4},
		{http.MethodPut, 4},
		{http.MethodDelete, 4},
	}
	for _, tc := range cases {
		t.Run(tc.method, func(t *testing.T) {
			hits.Store(0)
			cfg := DefaultConfig()
			cfg.RetryWaitTime, cfg.RetryMaxWaitTime = time.Millisecond, time.Millisecond
			c := NewClient(cfg)
			_, err := c.R().SetContext(context.Background()).Execute(tc.method, srv.URL)
			require.Error(t, err)
			require.Equal(t, tc.wantHits, hits.Load(), "默认配置只重试幂等方法")
		})
	}
}

func TestClientCacheIsBounded(t *testing.T) {
	ClearCache()
	t.Cleanup(ClearCache)
	first := GetOrCreateClient(&Config{BaseURL: "https://api.example.com", Headers: map[string]string{"Authorization": "Bearer 0"}})
	for i := 1; i <= maxCachedClients+10; i++ {
		GetOrCreateClient(&Config{BaseURL: "https://api.example.com", Headers: map[string]string{"Authorization": fmt.Sprintf("Bearer %d", i)}})
	}
	require.LessOrEqual(t, GetCacheStats()["cached_clients"], maxCachedClients, "轮换令牌不能让缓存无限增长")
	again := GetOrCreateClient(&Config{BaseURL: "https://api.example.com", Headers: map[string]string{"Authorization": "Bearer 0"}})
	require.NotSame(t, first.Resty().GetClient().Transport, again.Resty().GetClient().Transport, "最早的连接池条目应被淘汰")
	latest := &Config{BaseURL: "https://api.example.com", Headers: map[string]string{"Authorization": fmt.Sprintf("Bearer %d", maxCachedClients+10)}}
	l1 := GetOrCreateClient(latest)
	l2 := GetOrCreateClient(latest)
	require.NotSame(t, l1, l2, "每次调用应返回独立的 Client 实例")
	require.Same(t, l1.Resty().GetClient().Transport, l2.Resty().GetClient().Transport, "最近的连接池条目仍然复用")
}

func TestSetCachingEnabledConcurrentWithLookup(t *testing.T) {
	ClearCache()
	t.Cleanup(func() {
		SetCachingEnabled(true)
		ClearCache()
	})
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			SetCachingEnabled(i%2 == 0)
		}()
		go func() {
			defer wg.Done()
			GetOrCreateClient(&Config{BaseURL: "https://api.example.com"})
			_ = GetCacheStats()
		}()
	}
	wg.Wait()
}
