package providers

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	agentErrors "github.com/kart-io/goagent/errors"
	agentllm "github.com/kart-io/goagent/llm"
)

func captureOpenAIMessages(t *testing.T, msg agentllm.Message) []any {
	t.Helper()
	bodies := make(chan map[string]any, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		if err := json.Decode(r.Body, &req); err != nil {
			t.Error(err)
			return
		}
		bodies <- req
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()
	client, err := NewOpenAIWithOptions(agentllm.WithAPIKey("test"), agentllm.WithBaseURL(server.URL+"/v1"))
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	chunks, err := client.CompleteStream(ctx, &agentllm.CompletionRequest{Model: "m", Messages: []agentllm.Message{msg}})
	require.NoError(t, err)
	for range chunks {
	}
	select {
	case body := <-bodies:
		return body["messages"].([]any)
	case <-ctx.Done():
		t.Fatal("服务端未收到请求体")
		return nil
	}
}

func TestOpenAISendsImagesAsContentParts(t *testing.T) {
	messages := captureOpenAIMessages(t, agentllm.Message{
		Role: "user", Content: "看图",
		Images: []agentllm.ImagePart{{URL: "data:image/png;base64,AAA"}, {URL: "https://example.com/b.png"}},
	})
	require.Equal(t, []any{
		map[string]any{"type": "text", "text": "看图"},
		map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,AAA="}},
		map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.com/b.png"}},
	}, messages[0].(map[string]any)["content"])
}

func TestOpenAIImageOnlyMessageOmitsTextPart(t *testing.T) {
	messages := captureOpenAIMessages(t, agentllm.Message{Role: "user", Images: []agentllm.ImagePart{{URL: "data:image/png;base64,AAA"}}})
	require.Equal(t, []any{
		map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,AAA="}},
	}, messages[0].(map[string]any)["content"])
}

// OpenAI 只接受文档列出的图片类型与 http(s)、data: 地址；不合规的部件在本地拒绝，不发请求。
func TestOpenAIRejectsUnsupportedImages(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer server.Close()
	client, err := NewOpenAIWithOptions(agentllm.WithAPIKey("test"), agentllm.WithBaseURL(server.URL+"/v1"))
	require.NoError(t, err)
	tests := []struct {
		name string
		part agentllm.ImagePart
	}{
		{"不支持的类型", agentllm.ImagePart{URL: "data:image/svg+xml;base64,AAA="}},
		{"Gemini 才支持的 heic", agentllm.ImagePart{URL: "data:image/heic;base64,AAA="}},
		{"base64 损坏", agentllm.ImagePart{URL: "data:image/png;base64,不是base64!"}},
		{"非 base64 编码", agentllm.ImagePart{URL: "data:image/png,raw"}},
		{"data URI 缺少类型", agentllm.ImagePart{URL: "data:;base64,AAA="}},
		{"不支持的地址协议", agentllm.ImagePart{URL: "gs://bucket/a.png"}},
		{"大写协议名不视为 http(s)", agentllm.ImagePart{URL: "HTTP://example.com/a.png"}},
		{"大写 DATA 前缀不视为 data URI", agentllm.ImagePart{URL: "DATA:image/png;base64,AAA="}},
		{"URL-safe base64", agentllm.ImagePart{URL: "data:image/png;base64,-_-_"}},
		{"空的 base64 内容", agentllm.ImagePart{URL: "data:image/png;base64,"}},
		{"未解析的图片引用", agentllm.ImagePart{Ref: "image:1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := &agentllm.CompletionRequest{Model: "m", Messages: []agentllm.Message{{Role: "user", Content: "看图", Images: []agentllm.ImagePart{tt.part}}}}
			_, err := client.CompleteStream(context.Background(), req)
			require.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(err), "%v", err)
			_, err = client.CompleteToolsStream(context.Background(), req, nil)
			require.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(err), "%v", err)
		})
	}
	require.Zero(t, hits.Load())
}

// 类型大小写、data URI 缺省类型取 ImagePart.MIME，以及无填充 base64 都按标准形式转发。
func TestOpenAINormalizesImageDataURI(t *testing.T) {
	raw := []byte("png-bytes!")
	std := base64.StdEncoding.EncodeToString(raw)
	tests := []struct {
		name string
		part agentllm.ImagePart
		want string
	}{
		{"类型转小写", agentllm.ImagePart{URL: "data:IMAGE/GIF;base64," + std}, "data:image/gif;base64," + std},
		{"类型取自 MIME 字段", agentllm.ImagePart{URL: "data:;base64," + std, MIME: "image/webp"}, "data:image/webp;base64," + std},
		{"去掉 base64 以外的参数", agentllm.ImagePart{URL: "data:image/png;charset=x;base64," + std}, "data:image/png;base64," + std},
		{"无填充补齐", agentllm.ImagePart{URL: "data:image/jpeg;base64," + base64.RawStdEncoding.EncodeToString(raw)}, "data:image/jpeg;base64," + std},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			messages := captureOpenAIMessages(t, agentllm.Message{Role: "user", Images: []agentllm.ImagePart{tt.part}})
			require.Equal(t, []any{
				map[string]any{"type": "image_url", "image_url": map[string]any{"url": tt.want}},
			}, messages[0].(map[string]any)["content"])
		})
	}
}

// 兼容服务（Kimi 等）接受的图片类型取决于模型，框架不按 OpenAI 的类型表拦截，原样转发。
func TestOpenAICompatibleForwardsImagesUnchecked(t *testing.T) {
	server, requests, bodies := imageRefServer(t)
	client, err := NewKimiWithOptions(agentllm.WithAPIKey("test"), agentllm.WithBaseURL(server.URL+"/v1"))
	require.NoError(t, err)
	chunks, err := client.CompleteStream(context.Background(), imageRefRequest(agentllm.ImagePart{URL: "data:image/bmp;base64,AAA"}))
	require.NoError(t, err)
	for range chunks {
	}
	require.EqualValues(t, 1, atomic.LoadInt32(requests))
	require.Contains(t, <-bodies, `"url":"data:image/bmp;base64,AAA"`)
}

// 兼容服务不查类型，但未解析的图片引用仍在发送前拒绝。
func TestOpenAICompatibleRejectsUnresolvedImage(t *testing.T) {
	server, requests, _ := imageRefServer(t)
	client, err := NewKimiWithOptions(agentllm.WithAPIKey("test"), agentllm.WithBaseURL(server.URL+"/v1"))
	require.NoError(t, err)
	_, err = client.CompleteStream(context.Background(), imageRefRequest(agentllm.ImagePart{Ref: "image:1"}))
	require.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(err), "%v", err)
	require.Zero(t, atomic.LoadInt32(requests))
}

func TestOpenAIPlainMessageStaysString(t *testing.T) {
	messages := captureOpenAIMessages(t, agentllm.Message{Role: "user", Content: "hi"})
	require.Equal(t, "hi", messages[0].(map[string]any)["content"])
}

func TestAnthropicSendsImagesAsContentBlocks(t *testing.T) {
	pngData := base64.StdEncoding.EncodeToString([]byte("png-bytes"))
	msgs, _, err := anthropicMessages([]agentllm.Message{{
		Role:    "user",
		Content: "看图",
		Images: []agentllm.ImagePart{
			{URL: "data:image/png;base64," + pngData, Ref: "image:1", MIME: "image/png"},
			{URL: "https://example.com/b.png"},
		},
	}}, "")
	require.NoError(t, err)
	raw, err := json.Marshal(msgs)
	require.NoError(t, err)

	var decoded []map[string]any
	require.NoError(t, json.Unmarshal(raw, &decoded))
	require.Len(t, decoded, 1)
	require.Equal(t, []any{
		map[string]any{"type": "text", "text": "看图"},
		map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": pngData}},
		map[string]any{"type": "image", "source": map[string]any{"type": "url", "url": "https://example.com/b.png"}},
	}, decoded[0]["content"])
}

func TestAnthropicImageOnlyMessageOmitsTextBlock(t *testing.T) {
	msgs, _, err := anthropicMessages([]agentllm.Message{{
		Role:   "user",
		Images: []agentllm.ImagePart{{URL: "https://example.com/only.webp"}},
	}}, "")
	require.NoError(t, err)
	raw, err := json.Marshal(msgs)
	require.NoError(t, err)

	var decoded []map[string]any
	require.NoError(t, json.Unmarshal(raw, &decoded))
	require.Equal(t, []any{
		map[string]any{"type": "image", "source": map[string]any{"type": "url", "url": "https://example.com/only.webp"}},
	}, decoded[0]["content"])
}

func TestAnthropicRejectsUnresolvedOrInvalidImages(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer server.Close()
	p := newTestAnthropic(t, server.URL)
	for _, msg := range []agentllm.Message{
		{Role: "user", Content: "看图", Images: []agentllm.ImagePart{{Ref: "image:1"}}},
		{Role: "user", Content: "看图", Images: []agentllm.ImagePart{{URL: "data:image/svg+xml;base64,AAA="}}},
		{Role: "user", Content: "base64 损坏", Images: []agentllm.ImagePart{{URL: "data:image/png;base64,不是base64!"}}},
		{Role: "assistant", Content: "ok", Images: []agentllm.ImagePart{{URL: "https://example.com/a.png"}}},
	} {
		_, err := p.CompleteStream(context.Background(), &agentllm.CompletionRequest{Messages: []agentllm.Message{msg}})
		require.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(err), msg.Content)
	}
	require.Zero(t, hits.Load())
}

func TestGeminiSendsImagesAsParts(t *testing.T) {
	pngBytes := []byte("png-bytes")
	pngData := base64.StdEncoding.EncodeToString(pngBytes)
	contents, _, err := geminiMessages([]agentllm.Message{{
		Role:    "user",
		Content: "看图",
		Images: []agentllm.ImagePart{
			{URL: "data:image/png;base64," + pngData, Ref: "image:1", MIME: "image/png"},
			{URL: "https://example.com/b.jpg"},
			{URL: "gs://bucket/img", MIME: "image/webp"},
			{URL: "gs://bucket/photo.HEIC"},
			{URL: "https://example.com/c.heif?sig=1"},
		},
	}}, "")
	require.NoError(t, err)
	require.Len(t, contents, 1)
	require.Len(t, contents[0].Parts, 6)
	require.Equal(t, "看图", contents[0].Parts[0].Text)
	require.NotNil(t, contents[0].Parts[1].InlineData)
	require.Equal(t, "image/png", contents[0].Parts[1].InlineData.MIMEType)
	require.Equal(t, pngBytes, contents[0].Parts[1].InlineData.Data)
	require.NotNil(t, contents[0].Parts[2].FileData)
	require.Equal(t, "https://example.com/b.jpg", contents[0].Parts[2].FileData.FileURI)
	require.Equal(t, "image/jpeg", contents[0].Parts[2].FileData.MIMEType)
	require.NotNil(t, contents[0].Parts[3].FileData)
	require.Equal(t, "gs://bucket/img", contents[0].Parts[3].FileData.FileURI)
	require.Equal(t, "image/webp", contents[0].Parts[3].FileData.MIMEType)
	require.Equal(t, "image/heic", contents[0].Parts[4].FileData.MIMEType)
	require.Equal(t, "image/heif", contents[0].Parts[5].FileData.MIMEType)
}

func TestGeminiImageOnlyMessageOmitsTextPart(t *testing.T) {
	contents, _, err := geminiMessages([]agentllm.Message{{
		Role:   "user",
		Images: []agentllm.ImagePart{{URL: "https://example.com/only.png"}},
	}}, "")
	require.NoError(t, err)
	require.Len(t, contents, 1)
	require.Len(t, contents[0].Parts, 1)
	require.NotNil(t, contents[0].Parts[0].FileData)
	require.Equal(t, "https://example.com/only.png", contents[0].Parts[0].FileData.FileURI)
}

func TestGeminiRejectsUnresolvedOrInvalidImages(t *testing.T) {
	for _, msg := range []agentllm.Message{
		{Role: "user", Content: "看图", Images: []agentllm.ImagePart{{Ref: "image:1"}}},
		{Role: "user", Content: "看图", Images: []agentllm.ImagePart{{URL: "https://example.com/no-ext"}}},
		{Role: "user", Content: "看图", Images: []agentllm.ImagePart{{URL: "file:///tmp/a.png"}}},
		{Role: "user", Content: "内联非图片类型", Images: []agentllm.ImagePart{{URL: "data:application/pdf;base64,AAA="}}},
		{Role: "user", Content: "内联 Gemini 不支持的图片类型", Images: []agentllm.ImagePart{{URL: "data:image/svg+xml;base64,AAA="}}},
		{Role: "user", Content: "扩展名推断出 Gemini 不支持的 gif", Images: []agentllm.ImagePart{{URL: "https://example.com/a.gif"}}},
		{Role: "user", Content: "显式声明非图片类型", Images: []agentllm.ImagePart{{URL: "gs://bucket/doc", MIME: "text/plain"}}},
		{Role: "assistant", Content: "ok", Images: []agentllm.ImagePart{{URL: "https://example.com/a.png"}}},
	} {
		_, _, err := geminiMessages([]agentllm.Message{msg}, "")
		require.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(err), msg.Content)
	}
}

// 无填充或带换行的 base64 通过本地校验后，须按 Anthropic 要求的标准编码转发，校验与发送的是同一份内容。
func TestAnthropicNormalizesBase64ImagePayload(t *testing.T) {
	raw := []byte("png-bytes!")
	std := base64.StdEncoding.EncodeToString(raw)
	require.True(t, strings.HasSuffix(std, "="), "用例数据须需要填充")
	for name, payload := range map[string]string{
		"无填充": base64.RawStdEncoding.EncodeToString(raw),
		"带换行": std[:4] + "\r\n" + std[4:],
	} {
		t.Run(name, func(t *testing.T) {
			block, err := anthropicImageBlock(agentllm.ImagePart{URL: "data:image/png;base64," + payload})
			require.NoError(t, err)
			require.NotNil(t, block.OfImage)
			require.NotNil(t, block.OfImage.Source.OfBase64)
			require.Equal(t, std, block.OfImage.Source.OfBase64.Data)
		})
	}
}
