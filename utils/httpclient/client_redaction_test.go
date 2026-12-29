package httpclient

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRestyRetryLogRedactsURL(t *testing.T) {
	c := NewClient(&Config{Timeout: 2 * time.Second, RetryCount: 1, RetryWaitTime: time.Millisecond, RetryMaxWaitTime: time.Millisecond})
	var buf bytes.Buffer
	c.resty.SetLogger(newSlogRestyLogger(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))))

	_, err := c.R().Get("http://user:pw@127.0.0.1:1/v1?key=APIKEYSECRET")
	if err == nil {
		t.Fatal("期望连接失败")
	}
	out := buf.String()
	if !strings.Contains(out, "Attempt") {
		t.Fatalf("期望出现重试日志，实际：%q", out)
	}
	for _, secret := range []string{"APIKEYSECRET", "pw@"} {
		if strings.Contains(out, secret) {
			t.Fatalf("重试日志泄漏 %q：%s", secret, out)
		}
	}
}

func TestRestyDebugLogRedactsRequestURI(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	defer srv.Close()
	c := NewClient(&Config{Timeout: 2 * time.Second, Debug: true})
	var buf bytes.Buffer
	c.resty.SetLogger(newSlogRestyLogger(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))))

	req := c.R().SetHeader("Authorization", "Bearer BEARERSECRET").SetHeader("X-Goog-Api-Key", "HEADERKEYSECRET")
	if _, err := req.Get(srv.URL + "/v1/models?key=APIKEYSECRET&alt=sse"); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "/v1/models") {
		t.Fatalf("期望出现调试日志，实际：%q", out)
	}
	for _, secret := range []string{"APIKEYSECRET", "BEARERSECRET", "HEADERKEYSECRET"} {
		if strings.Contains(out, secret) {
			t.Fatalf("调试日志泄漏 %q：%s", secret, out)
		}
	}
}

func TestDefaultRestyLoggerUsesSlogAndRedactsURL(t *testing.T) {
	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })
	var buf bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))

	c := NewClient(&Config{Timeout: 2 * time.Second, RetryCount: 1, RetryWaitTime: time.Millisecond, RetryMaxWaitTime: time.Millisecond})
	_, err := c.R().Get("http://user:pw@127.0.0.1:1/v1?key=APIKEYSECRET")
	if err == nil {
		t.Fatal("期望连接失败")
	}
	out := buf.String()
	if !strings.Contains(out, "component=httpclient") || !strings.Contains(out, "Attempt") {
		t.Fatalf("期望经 slog.Default() 输出重试日志，实际：%q", out)
	}
	for _, secret := range []string{"APIKEYSECRET", "pw@"} {
		if strings.Contains(out, secret) {
			t.Fatalf("默认 slog 日志泄漏 %q：%s", secret, out)
		}
	}
}

func TestRestyDebugLogRedactsQueryWithSpecialCharacters(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	for _, query := range []string{`q="a"&key=APISECRET`, `q=it's&key=APISECRET`, `q=a<b&key=APISECRET`, `q=a b&key=APISECRET`, `q=a?b  c&key=APISECRET`} {
		c := NewClient(&Config{Timeout: 5 * time.Second, Debug: true})
		var buf bytes.Buffer
		c.resty.SetLogger(newSlogRestyLogger(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))))
		if _, err := c.R().Get(srv.URL + "/v1/models?" + query); err != nil {
			t.Fatal(err)
		}
		if out := buf.String(); strings.Contains(out, "APISECRET") || !strings.Contains(out, "GET  /v1/models  HTTP/1.1") {
			t.Errorf("query %s 的请求行应只保留路径：%s", query, out)
		}
	}
}

func TestRestyRetryLogRedactsUnparsableURL(t *testing.T) {
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "http://admin:S3cret/x@127.0.0.1/")
		w.WriteHeader(http.StatusFound)
	}))
	defer redirect.Close()
	for _, target := range []string{
		"http://admin:S3cret/x@127.0.0.1/", "http://admin:S3cret%zz@127.0.0.1/", "http://admin:S3cret#x@127.0.0.1/",
		`http://admin:S3cret"x@127.0.0.1/`, "http://admin:S3 S3cret@127.0.0.1/", redirect.URL,
	} {
		c := NewClient(&Config{Timeout: 5 * time.Second, RetryCount: 1, RetryWaitTime: time.Millisecond, RetryMaxWaitTime: time.Millisecond})
		var buf bytes.Buffer
		c.resty.SetLogger(newSlogRestyLogger(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))))
		if _, err := c.R().Get(target); err == nil {
			t.Fatal("期望 URL 解析失败")
		}
		out := buf.String()
		if strings.Contains(out, "S3cret") || !strings.Contains(out, "invalid URL, Attempt 1") {
			t.Errorf("url=%s 的日志应脱敏并保留重试次数：%s", target, out)
		}
	}
}
