package httpclient

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// K-14：经 GetOrCreateClient 获取的两个客户端共享底层连接池但彼此隔离可变状态；
// 一方并发 SetHeader/SetDebug 与另一方并发真实发请求 R().Get() 不得触发数据竞争或头串味。
func TestGetOrCreateClientConcurrentMutationIsRaceFree(t *testing.T) {
	ClearCache()
	t.Cleanup(ClearCache)

	var leaked sync.Map
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if v := r.Header.Get("X-Mutator-Only"); v != "" {
			leaked.Store(v, true)
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	cfg := &Config{BaseURL: srv.URL, Headers: map[string]string{"X-Init": "1"}}
	c1 := GetOrCreateClient(cfg)
	c2 := GetOrCreateClient(cfg)
	require.NotSame(t, c1, c2)
	require.Same(t, c1.Resty().GetClient().Transport, c2.Resty().GetClient().Transport)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for j := range 40 {
			c1.SetHeader("X-Mutator-Only", fmt.Sprintf("secret-%d", j))
			c1.SetHeaders(map[string]string{"X-Batch": fmt.Sprintf("%d", j)})
			c1.SetDebug(j%2 == 0)
			_ = c1.Config()
		}
	}()
	go func() {
		defer wg.Done()
		for range 20 {
			resp, err := c2.R().Get("/")
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, resp.StatusCode())
		}
	}()
	wg.Wait()

	leaked.Range(func(k, _ any) bool {
		t.Fatalf("c1 的 SetHeader 泄漏到了 c2 的请求中: %v", k)
		return false
	})
}

func TestGetOrCreateClientIsolatesTransportSettings(t *testing.T) {
	ClearCache()
	t.Cleanup(ClearCache)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(srv.Close)
	cfg := &Config{BaseURL: srv.URL, Timeout: 5 * time.Second}
	earlier, modified := GetOrCreateClient(cfg), GetOrCreateClient(cfg)

	modified.Resty().SetTLSClientConfig(&tls.Config{InsecureSkipVerify: true}) //nolint:gosec // 验证放宽设置不会波及其他客户端
	modified.Resty().SetProxy("http://127.0.0.1:1")

	for _, client := range []*Client{earlier, GetOrCreateClient(cfg)} {
		_, err := client.R().Get("/")
		var unknown x509.UnknownAuthorityError
		require.ErrorAs(t, err, &unknown, "其他客户端应仍直连并校验证书")
	}

	own := NewClient(cfg)
	own.Resty().SetTLSClientConfig(&tls.Config{RootCAs: srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs})
	_, err := own.R().Get("/")
	require.NoError(t, err, "NewClient 仍可自定义 TLS")
}
