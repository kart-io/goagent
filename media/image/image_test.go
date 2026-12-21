package image

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMiniMaxAndOpenAIProviders(t *testing.T) {
	sample := []byte("fake-png-bytes")
	encoded := base64.StdEncoding.EncodeToString(sample)

	mmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/image_generation" || r.Header.Get("Authorization") != "Bearer mm-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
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
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{{"b64_json": "data:image/png;base64," + encoded}},
		})
	}))
	defer oaSrv.Close()

	imgs, err = Generate(context.Background(), "openai_compat", Config{APIBase: oaSrv.URL, APIKey: "oa-key"}, Request{Prompt: "cat", Count: 1})
	if err != nil || len(imgs) != 1 || string(imgs[0]) != string(sample) {
		t.Fatalf("openai_compat Generate failed: len=%d err=%v", len(imgs), err)
	}

	gSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1beta/models/imagen-3.0-generate-002:predict" || r.Header.Get("x-goog-api-key") != "g-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"predictions": []map[string]any{{"bytesBase64Encoded": encoded, "mimeType": "image/png"}},
		})
	}))
	defer gSrv.Close()

	imgs, err = Generate(context.Background(), "google", Config{APIBase: gSrv.URL, APIKey: "g-key"}, Request{Prompt: "dino", Count: 1})
	if err != nil || len(imgs) != 1 || string(imgs[0]) != string(sample) {
		t.Fatalf("google Generate failed: len=%d err=%v", len(imgs), err)
	}

	if got := TruncateError([]byte(strings.Repeat("a", MaxErrorBytes+100))); !strings.HasSuffix(got, "...(truncated)") {
		t.Fatalf("expected truncated error suffix, got %q", got)
	}
}
