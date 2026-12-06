package providers

import (
	"encoding/base64"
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

// openAIImageURL 返回出站的 image_url。mimes 为 nil 的兼容服务是否接受取决于模型，原样转发；
// 否则只放行 http(s) 地址与类型在表内的 base64 data: URI，后者解码校验后按标准编码重组。
func openAIImageURL(img agentllm.ImagePart, mimes map[string]bool) (string, error) {
	if img.URL == "" {
		return "", agentErrors.New(agentErrors.KindInvalidInput, "openai: unresolved image reference")
	}
	if mimes == nil {
		return img.URL, nil
	}
	if mediaType, payload, isData, err := parseBase64DataURI(img.URL, img.MIME); isData {
		if err != nil {
			return "", agentErrors.Wrap(err, agentErrors.KindInvalidInput, "openai: invalid image data URI")
		}
		mediaType = strings.ToLower(mediaType)
		if !mimes[mediaType] {
			return "", agentErrors.Newf(agentErrors.KindInvalidInput, "openai: unsupported image media type %q", mediaType)
		}
		data, decErr := decodeBase64Payload(payload)
		if decErr != nil {
			return "", agentErrors.Wrap(decErr, agentErrors.KindInvalidInput, "openai: invalid base64 image payload")
		}
		return "data:" + mediaType + ";base64," + base64.StdEncoding.EncodeToString(data), nil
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
	if mediaType, payload, isData, err := parseBase64DataURI(img.URL, img.MIME); isData {
		if err != nil {
			return anthropic.ContentBlockParamUnion{}, agentErrors.Wrap(err, agentErrors.KindInvalidInput, "anthropic: invalid image data URI")
		}
		mediaType = strings.ToLower(mediaType)
		if !anthropicImageMIMEs[mediaType] {
			return anthropic.ContentBlockParamUnion{}, agentErrors.Newf(agentErrors.KindInvalidInput, "anthropic: unsupported image media type %q", mediaType)
		}
		data, decErr := decodeBase64Payload(payload)
		if decErr != nil {
			return anthropic.ContentBlockParamUnion{}, agentErrors.Wrap(decErr, agentErrors.KindInvalidInput, "anthropic: invalid base64 image payload")
		}
		return anthropic.NewImageBlockBase64(mediaType, base64.StdEncoding.EncodeToString(data)), nil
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
	if mediaType, payload, isData, err := parseBase64DataURI(img.URL, img.MIME); isData {
		if err != nil {
			return nil, agentErrors.Wrap(err, agentErrors.KindInvalidInput, "gemini: invalid image data URI")
		}
		mediaType = strings.ToLower(mediaType)
		if !geminiImageMIMEs[mediaType] {
			return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "gemini: unsupported image media type %q", mediaType)
		}
		data, decErr := decodeBase64Payload(payload)
		if decErr != nil {
			return nil, agentErrors.Wrap(decErr, agentErrors.KindInvalidInput, "gemini: invalid base64 image payload")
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
