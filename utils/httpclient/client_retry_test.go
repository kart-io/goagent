package httpclient

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/stretchr/testify/require"
)

func fastRetryConfig() *Config {
	return &Config{Timeout: 5 * time.Second, RetryCount: 2, RetryWaitTime: time.Millisecond, RetryMaxWaitTime: time.Millisecond}
}

// 首次请求读完正文后断开连接；每次收到的正文都应含完整内容，否则重试会用残缺数据覆盖远端。
func TestRetryNeverSendsDrainedBody(t *testing.T) {
	const content = "订单数据"
	cases := map[string]struct {
		prepare  func(*resty.Request)
		wantHits int32
	}{
		"字符串正文":               {func(r *resty.Request) { r.SetBody(content) }, 2},
		"Reader 正文":           {func(r *resty.Request) { r.SetBody(io.MultiReader(strings.NewReader(content))) }, 1},
		"Reader 正文带长度":        {func(r *resty.Request) { r.SetBody(strings.NewReader(content)).SetContentLength(true) }, 0},
		"multipart Reader 文件": {func(r *resty.Request) { r.SetFileReader("文件", "订单.txt", strings.NewReader(content)) }, 1},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := hits.Add(1)
				body, _ := io.ReadAll(r.Body)
				if !strings.Contains(string(body), content) {
					t.Errorf("第 %d 次请求的正文不完整：%q", n, body)
				}
				if n == 1 {
					if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
						_ = conn.Close()
					}
				}
			}))
			t.Cleanup(srv.Close)
			req := NewClient(fastRetryConfig()).R()
			tc.prepare(req)
			_, err := req.Put(srv.URL)
			if tc.wantHits > 0 {
				require.Equal(t, tc.wantHits, hits.Load())
			}
			require.Equal(t, hits.Load() == 1, err != nil, "未重试时应返回错误")
		})
	}
}
