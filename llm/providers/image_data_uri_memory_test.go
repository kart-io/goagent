package providers

import (
	"bytes"
	"encoding/base64"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
	agentllm "github.com/kart-io/goagent/llm"
)

// 标准编码的 data URI 只做校验、原样转发，不再整段解码后重新编码。
func TestImageDataURIStandardPayloadNotReencoded(t *testing.T) {
	payload := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x89, 'P', 'N', 'G', 7}, 2<<20))
	img := agentllm.ImagePart{URL: "data:image/png;base64," + payload}
	cases := []struct {
		name string
		run  func(t *testing.T)
	}{
		{"openai", func(t *testing.T) {
			url, err := openAIImageURL(img, openAIImageMIMEs)
			require.NoError(t, err)
			require.Equal(t, img.URL, url)
		}},
		{"anthropic", func(t *testing.T) {
			block, err := anthropicImageBlock(img)
			require.NoError(t, err)
			require.NotNil(t, block.OfImage)
			require.Equal(t, payload, block.OfImage.Source.OfBase64.Data)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.run(t)
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			c.run(t)
			runtime.ReadMemStats(&after)
			require.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(len(payload)/4), "峰值分配应远小于原文")
		})
	}
}

// 非标准形式仍解码后按标准编码重组，非法内容仍被拒绝。
func TestImageDataURINonCanonicalPayload(t *testing.T) {
	raw := []byte{0xff, 0xd8, 0xff, 0x01}
	std := base64.StdEncoding.EncodeToString(raw)
	cases := []struct {
		name    string
		payload string
		wantErr bool
	}{
		{"unpadded", base64.RawStdEncoding.EncodeToString(raw), false},
		{"line breaks", std[:4] + "\r\n" + std[4:], false},
		{"non-zero trailing bits", std[:len(std)-3] + "R==", false},
		{"invalid character", std[:4] + "*" + std[5:], true},
		{"truncated", std[:len(std)-1], true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			img := agentllm.ImagePart{URL: "data:image/jpeg;base64," + c.payload}
			url, err := openAIImageURL(img, openAIImageMIMEs)
			block, berr := anthropicImageBlock(img)
			if c.wantErr {
				require.Error(t, err)
				require.Error(t, berr)
				return
			}
			require.NoError(t, err)
			require.NoError(t, berr)
			want, derr := base64.StdEncoding.DecodeString(block.OfImage.Source.OfBase64.Data)
			require.NoError(t, derr)
			require.Equal(t, "data:image/jpeg;base64,"+block.OfImage.Source.OfBase64.Data, url)
			require.Equal(t, block.OfImage.Source.OfBase64.Data, base64.StdEncoding.EncodeToString(want), "转发的是标准编码")
		})
	}
}

func TestImageDataURILimit(t *testing.T) {
	const limit = 64
	header := "data:image/png;base64,"
	tests := []struct {
		name    string
		url     string
		wantErr bool
	}{
		{"恰好等于上限", header + strings.Repeat("A", limit-len(header)), false},
		{"超出一字节", header + strings.Repeat("A", limit-len(header)+1), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, isData, err := imageDataURIWithLimit("openai", agentllm.ImagePart{URL: tt.url}, openAIImageMIMEs, limit)
			if !isData {
				t.Fatal("应识别为 data URI")
			}
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil && agentErrors.KindOf(err) != agentErrors.KindInvalidInput {
				t.Fatalf("错误类型 = %v, 期望 KindInvalidInput", agentErrors.KindOf(err))
			}
		})
	}
}
