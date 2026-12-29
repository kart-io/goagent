package httpclient

import (
	"errors"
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

func TestRetrySkipsRequestsThatGotAResponse(t *testing.T) {
	invalidJSON := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"编号":`))
	}
	refused := errors.New("禁止重定向")
	cases := map[string]struct {
		respond http.HandlerFunc
		client  *http.Client
		want    int32
	}{
		"响应正文不是合法 JSON": {respond: invalidJSON, want: 1},
		"重定向被策略拒绝": {
			respond: func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/done", http.StatusSeeOther) },
			client:  &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return refused }},
			want:    1,
		},
		"读取响应正文时连接中断": {
			respond: func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Length", "100")
				_, _ = w.Write([]byte("部分"))
			},
			want: 3,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				tc.respond(w, r)
			}))
			t.Cleanup(srv.Close)
			cfg := fastRetryConfig()
			cfg.HTTPClient = tc.client
			_, err := NewClient(cfg).R().SetBody("订单").SetResult(&map[string]any{}).Put(srv.URL)
			require.Error(t, err)
			require.Equal(t, tc.want, hits.Load())
		})
	}
}

func TestNegativeRetrySettingsActAsZero(t *testing.T) {
	negative := fastRetryConfig()
	negative.RetryCount = -1
	wait := fastRetryConfig()
	wait.RetryWaitTime = -time.Second
	for name, client := range map[string]*Client{
		"配置的重试次数": NewClient(negative),
		"设置的重试次数": NewClient(fastRetryConfig()).SetRetryCount(-1),
		"等待时间":    NewClient(wait),
	} {
		t.Run(name, func(t *testing.T) {
			require.NotPanics(t, func() {
				resp, err := client.R().Get("http://127.0.0.1:1/")
				require.Error(t, err, "请求必须发出并报告连接失败")
				require.NotNil(t, resp)
			})
			require.GreaterOrEqual(t, client.Config().RetryCount, 0)
			require.GreaterOrEqual(t, client.Config().RetryWaitTime, time.Duration(0))
		})
	}
}
