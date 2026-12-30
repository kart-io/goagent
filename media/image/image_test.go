package image

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/llm"
)

func TestMiniMaxAndOpenAIProviders(t *testing.T) {
	sample := []byte("fake-png-bytes")
	encoded := base64.StdEncoding.EncodeToString(sample)

	mmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/image_generation" || r.Header.Get("Authorization") != "Bearer mm-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_ = json.Encode(w, map[string]any{
			"data":      map[string]any{"image_base64": []string{encoded}},
			"base_resp": map[string]any{"status_code": 0, "status_msg": "ok"},
		})
	}))
	defer mmSrv.Close()

	imgs, err := Generate(context.Background(), "minimax", Config{APIBase: mmSrv.URL, APIKey: "mm-key"}, Request{Prompt: "star", Count: 1})
	if err != nil || len(imgs) != 1 || string(imgs[0]) != string(sample) {
		t.Fatalf("minimax Generate failed: len=%d err=%v", len(imgs), err)
	}

	oaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/images/generations" || r.Header.Get("Authorization") != "Bearer oa-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_ = json.Encode(w, map[string]any{
			"data": []map[string]any{{"b64_json": "data:image/png;base64," + encoded}},
		})
	}))
	defer oaSrv.Close()

	imgs, err = Generate(context.Background(), "openai_compat", Config{APIBase: oaSrv.URL, APIKey: "oa-key"}, Request{Prompt: "cat", Count: 1})
	if err != nil || len(imgs) != 1 || string(imgs[0]) != string(sample) {
		t.Fatalf("openai_compat Generate failed: len=%d err=%v", len(imgs), err)
	}

	gCalls := 0
	gSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1beta/models/"+constants.GeminiImageDefaultModel+":generateContent" || r.Header.Get("x-goog-api-key") != "g-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var body struct {
			Contents []struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"contents"`
			GenerationConfig struct {
				ResponseModalities []string `json:"responseModalities"`
				ImageConfig        struct {
					AspectRatio string `json:"aspectRatio"`
				} `json:"imageConfig"`
			} `json:"generationConfig"`
		}
		if json.Decode(r.Body, &body) != nil || len(body.Contents) != 1 || body.Contents[0].Parts[0].Text != "恐龙" ||
			len(body.GenerationConfig.ResponseModalities) != 1 || body.GenerationConfig.ResponseModalities[0] != "IMAGE" ||
			body.GenerationConfig.ImageConfig.AspectRatio != "16:9" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		gCalls++
		_ = json.Encode(w, map[string]any{"candidates": []map[string]any{{"finishReason": "STOP", "content": map[string]any{"parts": []map[string]any{
			{"thought": true, "inlineData": map[string]any{"mimeType": "image/png", "data": base64.StdEncoding.EncodeToString([]byte("草稿"))}},
			{"text": "已生成"},
			{"inlineData": map[string]any{"mimeType": "image/png", "data": encoded}},
		}}}}})
	}))
	defer gSrv.Close()

	imgs, err = Generate(context.Background(), "google", Config{APIBase: gSrv.URL, APIKey: "g-key"}, Request{Prompt: "恐龙", Count: 2, AspectRatio: "16:9"})
	if err != nil || gCalls != 2 || len(imgs) != 2 || string(imgs[0]) != string(sample) {
		t.Fatalf("google Generate failed: len=%d err=%v", len(imgs), err)
	}

	if got := TruncateError([]byte(strings.Repeat("a", MaxErrorBytes+100))); !strings.HasSuffix(got, "...(truncated)") {
		t.Fatalf("expected truncated error suffix, got %q", got)
	}
}

// gpt-image 系列固定返回 base64，并拒绝 response_format；其他模型仍须显式要求 base64。
func TestOpenAIResponseFormatByModel(t *testing.T) {
	for model, want := range map[string]any{"": nil, "gpt-image-1-mini": nil, "chatgpt-image-latest": nil, "dall-e-3": "b64_json", "Kwai-Kolors/Kolors": "b64_json"} {
		var body map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.Decode(r.Body, &body)
			_ = json.Encode(w, map[string]any{"data": []map[string]any{{"b64_json": base64.StdEncoding.EncodeToString([]byte("图"))}}})
		}))
		_, err := Generate(context.Background(), "openai", Config{APIBase: srv.URL, APIKey: "k", Model: model}, Request{Prompt: "猫"})
		srv.Close()
		if err != nil || body["response_format"] != want {
			t.Fatalf("model %q: response_format=%v err=%v", model, body["response_format"], err)
		}
	}
}

func TestGoogleReportsBlockedPrompt(t *testing.T) {
	for reply, want := range map[string]string{
		`{"promptFeedback":{"blockReason":"SAFETY"}}`:                                  "SAFETY",
		`{"candidates":[{"finishReason":"IMAGE_SAFETY","content":{"parts":[]}}]}`:      "IMAGE_SAFETY",
		`{"candidates":[{"finishReason":"STOP","content":{"parts":[{"text":"无图"}]}}]}`: "未返回图片数据",
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(reply)) }))
		_, err := Generate(context.Background(), "google", Config{APIBase: srv.URL, APIKey: "k"}, Request{Prompt: "猫"})
		srv.Close()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("reply %s: err=%v", reply, err)
		}
	}
}

// 空的 data URI 或空串解码后没有内容，不能当作成功的图片交给调用方。
func TestGenerateRejectsEmptyImage(t *testing.T) {
	for provider, reply := range map[string]string{
		"minimax": `{"data":{"image_base64":["aGk=",""]},"base_resp":{"status_code":0}}`,
		"openai":  `{"data":[{"b64_json":"data:image/png;base64,"}]}`,
		"google":  `{"candidates":[{"content":{"parts":[{"inlineData":{"data":"data:image/png;base64,"}}]}}]}`,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(reply)) }))
		images, err := Generate(context.Background(), provider, Config{APIBase: srv.URL, APIKey: "k"}, Request{Prompt: "一只猫"})
		srv.Close()
		if err == nil {
			t.Errorf("%s: images=%q err=nil", provider, images)
		}
	}
}

func TestTruncateErrorKeepsValidUTF8(t *testing.T) {
	got := TruncateError([]byte(strings.Repeat("错", MaxErrorBytes)))
	if !utf8.ValidString(got) || !strings.HasSuffix(got, "错...(truncated)") {
		t.Fatalf("got %q", got)
	}
}

func TestGenerateReportsOversizedResponse(t *testing.T) {
	reply := `{"data":[{"b64_json":"` + strings.Repeat("A", MaxResponseBytes) + `"}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(reply)) }))
	defer srv.Close()
	_, err := Generate(context.Background(), "openai", Config{APIBase: srv.URL, APIKey: "k"}, Request{Prompt: "一只猫"})
	if err == nil || !strings.Contains(err.Error(), "上限") {
		t.Fatalf("err=%v", err)
	}
}

// net/http 只在跨主机重定向时去掉标准的认证头，x-goog-api-key 须自行去掉；宿主注入的客户端及其
// CheckRedirect 不受影响。
func TestGoogleKeyStaysOnConfiguredHost(t *testing.T) {
	var leaked, sameHost string
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		leaked = r.Header.Get("x-goog-api-key")
	}))
	defer other.Close()
	target := other.URL + "/图片"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/moved" {
			sameHost = r.Header.Get("x-goog-api-key")
			http.Redirect(w, r, target, http.StatusTemporaryRedirect)
			return
		}
		http.Redirect(w, r, "/moved", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	hops := 0
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { hops++; return nil }}
	_, _ = Generate(context.Background(), "google", Config{APIBase: srv.URL, APIKey: "密钥-1", HTTPClient: client}, Request{Prompt: "一只猫"})
	if leaked != "" || sameHost != "密钥-1" || hops != 2 {
		t.Fatalf("leaked=%q sameHost=%q hops=%d", leaked, sameHost, hops)
	}
}

func TestUpstreamFailuresCarryKind(t *testing.T) {
	for _, tc := range []struct {
		provider string
		status   int
		reply    string
		kind     agentErrors.Kind
		retry    bool
		http     int
	}{
		{"openai", 400, `{}`, agentErrors.KindInvalidInput, false, 400},
		{"openai", 401, `{}`, agentErrors.KindInvalidConfig, false, 401},
		{"openai", 429, `{}`, agentErrors.KindRateLimited, true, 429},
		{"openai", 429, `{"error":{"code":"insufficient_quota"}}`, agentErrors.KindRateLimited, false, 429},
		{"openai", 200, `{"error":{"code":"rate_limit_exceeded","message":"请求过多"}}`, agentErrors.KindRateLimited, true, 429},
		{"openai", 200, `{"error":{"type":"invalid_request_error","code":"invalid_api_key","message":"密钥无效"}}`, agentErrors.KindInvalidConfig, false, 401},
		{"openai", 200, `{"error":{"type":"insufficient_quota","message":"额度用尽"}}`, agentErrors.KindRateLimited, false, 429},
		{"openai", 200, `{"error":{"code":502,"message":"上游不可用"}}`, agentErrors.KindUnavailable, true, 502},
		{"openai", 200, `{"error":{"message":"未知"}}`, agentErrors.KindInternal, false, 0},
		{"minimax", 503, `{}`, agentErrors.KindUnavailable, true, 503},
		{"google", 503, `{}`, agentErrors.KindUnavailable, true, 503},
		{"google", 400, `{"error":{"details":[{"reason":"API_KEY_INVALID"}]}}`, agentErrors.KindInvalidConfig, false, 401},
		{"google", 200, `{"error":{"code":429,"message":"请求过多"}}`, agentErrors.KindRateLimited, true, 429},
		{"google", 200, `{"promptFeedback":{"blockReason":"SAFETY"}}`, agentErrors.KindRejected, false, 0},
		{"minimax", 200, `{"base_resp":{"status_code":1002,"status_msg":"请求频率超限"}}`, agentErrors.KindRateLimited, true, 0},
		{"minimax", 200, `{"base_resp":{"status_code":1008,"status_msg":"余额不足"}}`, agentErrors.KindRateLimited, false, 0},
		{"minimax", 200, `{"base_resp":{"status_code":1026,"status_msg":"输入内容涉敏"}}`, agentErrors.KindRejected, false, 0},
		{"minimax", 200, `{"base_resp":{"status_code":2049,"status_msg":"无效的 API Key"}}`, agentErrors.KindInvalidConfig, false, 0},
		{"minimax", 200, `{"base_resp":{"status_code":9999,"status_msg":"未知"}}`, agentErrors.KindInternal, false, 0},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.reply))
		}))
		_, err := Generate(context.Background(), tc.provider, Config{APIBase: srv.URL, APIKey: "k"}, Request{Prompt: "一只猫"})
		srv.Close()
		status := 0
		if pe, ok := errors.AsType[*llm.ProviderError](err); ok {
			status = pe.StatusCode
		}
		if agentErrors.KindOf(err) != tc.kind || agentErrors.IsRetryable(err) != tc.retry || status != tc.http {
			t.Errorf("%s HTTP %d %s: kind=%s retryable=%v status=%d err=%v", tc.provider, tc.status, tc.reply, agentErrors.KindOf(err), agentErrors.IsRetryable(err), status, err)
		}
	}
}

// 连接层的失败没有状态码，仍须区分可重试的网络错误与调用方超时。
func TestConnectionFailuresAreClassified(t *testing.T) {
	refused := httptest.NewServer(http.NotFoundHandler())
	refused.Close()
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = w.Write([]byte("{"))
	}))
	defer broken.Close()
	expired, cancel := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer cancel()
	for _, provider := range []string{"openai", "google", "minimax"} {
		for _, tc := range []struct {
			name, base string
			ctx        context.Context
			kind       agentErrors.Kind
			retry      bool
		}{
			{"连接被拒绝", refused.URL, context.Background(), agentErrors.KindInternal, true},
			{"正文中断", broken.URL, context.Background(), agentErrors.KindInternal, true},
			{"调用方超时", broken.URL, expired, agentErrors.KindTimeout, false},
		} {
			_, err := Generate(tc.ctx, provider, Config{APIBase: tc.base, APIKey: "k"}, Request{Prompt: "一只猫"})
			if err == nil || agentErrors.KindOf(err) != tc.kind || agentErrors.IsRetryable(err) != tc.retry {
				t.Errorf("%s %s: kind=%s retryable=%v err=%v", provider, tc.name, agentErrors.KindOf(err), agentErrors.IsRetryable(err), err)
			}
		}
	}
}
