package providers

import (
	"encoding/base64"
	"io"
	"net/url"
	"path"
	"strings"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"google.golang.org/genai"

	agentErrors "github.com/kart-io/goagent/errors"
	agentllm "github.com/kart-io/goagent/llm"
)

// parseBase64DataURI parses a "data:<mime>;base64,<payload>" URI.
// Returns (mediaType, encodedPayload, isDataURI, err).
func parseBase64DataURI(rawURL, fallbackMIME string) (mediaType, encoded string, isData bool, err error) {
	if !strings.HasPrefix(rawURL, "data:") {
		return "", "", false, nil
	}
	rest := strings.TrimPrefix(rawURL, "data:")
	header, payload, ok := strings.Cut(rest, ",")
	if !ok || payload == "" {
		return "", "", true, agentErrors.New(agentErrors.KindInvalidInput, "invalid data URI: missing payload")
	}
	parts := strings.Split(header, ";")
	hasBase64 := false
	for _, p := range parts[1:] {
		if strings.EqualFold(strings.TrimSpace(p), "base64") {
			hasBase64 = true
			break
		}
	}
	if !hasBase64 {
		return "", "", true, agentErrors.New(agentErrors.KindInvalidInput, "invalid data URI: only base64 encoding is supported")
	}
	mediaType = strings.TrimSpace(parts[0])
	if mediaType == "" {
		mediaType = strings.TrimSpace(fallbackMIME)
	}
	if mediaType == "" {
		return "", "", true, agentErrors.New(agentErrors.KindInvalidInput, "invalid data URI: missing MIME type")
	}
	return mediaType, payload, true, nil
}

func decodeBase64Payload(encoded string) ([]byte, error) {
	if b, err := base64.StdEncoding.DecodeString(encoded); err == nil {
		return b, nil
	}
	return base64.RawStdEncoding.DecodeString(encoded)
}

func inferImageMIME(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	switch strings.ToLower(path.Ext(u.Path)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	case ".heic":
		return "image/heic"
	case ".heif":
		return "image/heif"
	default:
		return ""
	}
}

// 各服务商文档列出的图片类型；不在表内的类型在发请求前拒绝。
var (
	anthropicImageMIMEs = map[string]bool{"image/jpeg": true, "image/png": true, "image/gif": true, "image/webp": true}
	geminiImageMIMEs    = map[string]bool{"image/png": true, "image/jpeg": true, "image/webp": true, "image/heic": true, "image/heif": true}
	openAIImageMIMEs    = map[string]bool{"image/png": true, "image/jpeg": true, "image/webp": true, "image/gif": true}
)

// maxImageDataURILen is the maximum accepted length in bytes of an inline image
// data: URI (about 21 MiB of decoded image), checked before any decoding.
const maxImageDataURILen = 28 << 20

// imageDataURI 解析 base64 data: URI 并校验类型在 mimes 内；isData 为 false 表示不是 data: URI。
func imageDataURI(provider string, img agentllm.ImagePart, mimes map[string]bool) (mediaType, payload string, isData bool, err error) {
	return imageDataURIWithLimit(provider, img, mimes, maxImageDataURILen)
}

func imageDataURIWithLimit(provider string, img agentllm.ImagePart, mimes map[string]bool, limit int) (mediaType, payload string, isData bool, err error) {
	if strings.HasPrefix(img.URL, "data:") && len(img.URL) > limit {
		return "", "", true, agentErrors.Newf(agentErrors.KindInvalidInput, "%s: image data URI too large (%d bytes, limit %d)", provider, len(img.URL), limit)
	}
	mediaType, payload, isData, err = parseBase64DataURI(img.URL, img.MIME)
	if !isData {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", true, agentErrors.Wrap(err, agentErrors.KindInvalidInput, provider+": invalid image data URI")
	}
	mediaType = strings.ToLower(mediaType)
	if !mimes[mediaType] {
		return "", "", true, agentErrors.Newf(agentErrors.KindInvalidInput, "%s: unsupported image media type %q", provider, mediaType)
	}
	return mediaType, payload, true, nil
}

// decodeImageDataURI 校验 data: URI 并解码内容。
func decodeImageDataURI(provider string, img agentllm.ImagePart, mimes map[string]bool) (mediaType string, data []byte, isData bool, err error) {
	mediaType, payload, isData, err := imageDataURI(provider, img, mimes)
	if !isData || err != nil {
		return mediaType, nil, isData, err
	}
	if data, err = decodeBase64Payload(payload); err != nil {
		return "", nil, true, agentErrors.Wrap(err, agentErrors.KindInvalidInput, provider+": invalid base64 image payload")
	}
	return mediaType, data, true, nil
}

// encodedImageDataURI 校验 data: URI 并返回标准 base64 编码。严格标准编码且无换行时只流式校验、
// 返回原文子串，大图不再产生解码与重编码两份副本；其他形式解码后按标准编码重组。
func encodedImageDataURI(provider string, img agentllm.ImagePart, mimes map[string]bool) (mediaType, encoded string, isData bool, err error) {
	mediaType, payload, isData, err := imageDataURI(provider, img, mimes)
	if !isData || err != nil {
		return mediaType, "", isData, err
	}
	if !strings.ContainsAny(payload, "\r\n") {
		if _, err := io.Copy(io.Discard, base64.NewDecoder(base64.StdEncoding.Strict(), strings.NewReader(payload))); err == nil {
			return mediaType, payload, true, nil
		}
	}
	data, err := decodeBase64Payload(payload)
	if err != nil {
		return "", "", true, agentErrors.Wrap(err, agentErrors.KindInvalidInput, provider+": invalid base64 image payload")
	}
	return mediaType, base64.StdEncoding.EncodeToString(data), true, nil
}

// openAIImageURL 返回出站的 image_url。mimes 为 nil 的兼容服务是否接受取决于模型，原样转发；
// 否则只放行 http(s) 地址与类型在表内的 base64 data: URI，后者校验后以标准编码转发，与原文一致时原样返回。
func openAIImageURL(img agentllm.ImagePart, mimes map[string]bool) (string, error) {
	if img.URL == "" {
		return "", agentErrors.New(agentErrors.KindInvalidInput, "openai: unresolved image reference")
	}
	if mimes == nil {
		return img.URL, nil
	}
	if mediaType, encoded, isData, err := encodedImageDataURI("openai", img, mimes); isData {
		if err != nil {
			return "", err
		}
		prefix := "data:" + mediaType + ";base64,"
		if rest, ok := strings.CutPrefix(img.URL, prefix); ok && rest == encoded {
			return img.URL, nil
		}
		return prefix + encoded, nil
	}
	if strings.HasPrefix(img.URL, "https://") || strings.HasPrefix(img.URL, "http://") {
		return img.URL, nil
	}
	return "", agentErrors.New(agentErrors.KindInvalidInput, "openai: image URL must be http(s) or data: URI")
}

func anthropicImageBlock(img agentllm.ImagePart) (anthropic.ContentBlockParamUnion, error) {
	if img.URL == "" {
		return anthropic.ContentBlockParamUnion{}, agentErrors.New(agentErrors.KindInvalidInput, "anthropic: unresolved image reference")
	}
	if mediaType, encoded, isData, err := encodedImageDataURI("anthropic", img, anthropicImageMIMEs); isData {
		if err != nil {
			return anthropic.ContentBlockParamUnion{}, err
		}
		return anthropic.NewImageBlockBase64(mediaType, encoded), nil
	}
	if strings.HasPrefix(img.URL, "https://") || strings.HasPrefix(img.URL, "http://") {
		return anthropic.NewImageBlock(anthropic.URLImageSourceParam{URL: img.URL}), nil
	}
	return anthropic.ContentBlockParamUnion{}, agentErrors.New(agentErrors.KindInvalidInput, "anthropic: image URL must be http(s) or data: URI")
}

func geminiImagePart(img agentllm.ImagePart) (*genai.Part, error) {
	if img.URL == "" {
		return nil, agentErrors.New(agentErrors.KindInvalidInput, "gemini: unresolved image reference")
	}
	if mediaType, data, isData, err := decodeImageDataURI("gemini", img, geminiImageMIMEs); isData {
		if err != nil {
			return nil, err
		}
		return genai.NewPartFromBytes(data, mediaType), nil
	}
	if strings.HasPrefix(img.URL, "https://") || strings.HasPrefix(img.URL, "http://") || strings.HasPrefix(img.URL, "gs://") {
		mimeType := strings.TrimSpace(img.MIME)
		if mimeType == "" {
			mimeType = inferImageMIME(img.URL)
		}
		if mimeType == "" {
			return nil, agentErrors.New(agentErrors.KindInvalidInput, "gemini: image URI requires MIME type")
		}
		mimeType = strings.ToLower(mimeType)
		if !geminiImageMIMEs[mimeType] {
			return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "gemini: unsupported image media type %q", mimeType)
		}
		return genai.NewPartFromURI(img.URL, mimeType), nil
	}
	return nil, agentErrors.New(agentErrors.KindInvalidInput, "gemini: image URL must be http(s), gs://, or data: URI")
}
