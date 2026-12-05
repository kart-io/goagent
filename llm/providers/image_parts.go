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
		return "", "", true, agentErrors.New(agentErrors.CodeInvalidInput, "invalid data URI: missing payload")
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
		return "", "", true, agentErrors.New(agentErrors.CodeInvalidInput, "invalid data URI: only base64 encoding is supported")
	}
	mediaType = strings.TrimSpace(parts[0])
	if mediaType == "" {
		mediaType = strings.TrimSpace(fallbackMIME)
	}
	if mediaType == "" {
		return "", "", true, agentErrors.New(agentErrors.CodeInvalidInput, "invalid data URI: missing MIME type")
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

func anthropicImageBlock(img agentllm.ImagePart) (anthropic.ContentBlockParamUnion, error) {
	if img.URL == "" {
		return anthropic.ContentBlockParamUnion{}, agentErrors.New(agentErrors.CodeInvalidInput, "anthropic: unresolved image reference").
			WithComponent("anthropic").
			WithOperation("build_request")
	}
	if mediaType, payload, isData, err := parseBase64DataURI(img.URL, img.MIME); isData {
		if err != nil {
			return anthropic.ContentBlockParamUnion{}, agentErrors.Wrap(err, agentErrors.CodeInvalidInput, "anthropic: invalid image data URI").
				WithComponent("anthropic").
				WithOperation("build_request")
		}
		switch strings.ToLower(mediaType) {
		case "image/jpeg", "image/png", "image/gif", "image/webp":
		default:
			return anthropic.ContentBlockParamUnion{}, agentErrors.Newf(agentErrors.CodeInvalidInput, "anthropic: unsupported image media type %q", mediaType).
				WithComponent("anthropic").
				WithOperation("build_request")
		}
		return anthropic.NewImageBlockBase64(strings.ToLower(mediaType), payload), nil
	}
	if strings.HasPrefix(img.URL, "https://") || strings.HasPrefix(img.URL, "http://") {
		return anthropic.NewImageBlock(anthropic.URLImageSourceParam{URL: img.URL}), nil
	}
	return anthropic.ContentBlockParamUnion{}, agentErrors.New(agentErrors.CodeInvalidInput, "anthropic: image URL must be http(s) or data: URI").
		WithComponent("anthropic").
		WithOperation("build_request")
}

func geminiImagePart(img agentllm.ImagePart) (*genai.Part, error) {
	if img.URL == "" {
		return nil, agentErrors.New(agentErrors.CodeInvalidInput, "gemini: unresolved image reference").
			WithComponent("gemini").
			WithOperation("build_request")
	}
	if mediaType, payload, isData, err := parseBase64DataURI(img.URL, img.MIME); isData {
		if err != nil {
			return nil, agentErrors.Wrap(err, agentErrors.CodeInvalidInput, "gemini: invalid image data URI").
				WithComponent("gemini").
				WithOperation("build_request")
		}
		data, decErr := decodeBase64Payload(payload)
		if decErr != nil {
			return nil, agentErrors.Wrap(decErr, agentErrors.CodeInvalidInput, "gemini: invalid base64 image payload").
				WithComponent("gemini").
				WithOperation("build_request")
		}
		return genai.NewPartFromBytes(data, strings.ToLower(mediaType)), nil
	}
	if strings.HasPrefix(img.URL, "https://") || strings.HasPrefix(img.URL, "http://") || strings.HasPrefix(img.URL, "gs://") {
		mimeType := strings.TrimSpace(img.MIME)
		if mimeType == "" {
			mimeType = inferImageMIME(img.URL)
		}
		if mimeType == "" {
			return nil, agentErrors.New(agentErrors.CodeInvalidInput, "gemini: image URI requires MIME type").
				WithComponent("gemini").
				WithOperation("build_request")
		}
		return genai.NewPartFromURI(img.URL, strings.ToLower(mimeType)), nil
	}
	return nil, agentErrors.New(agentErrors.CodeInvalidInput, "gemini: image URL must be http(s), gs://, or data: URI").
		WithComponent("gemini").
		WithOperation("build_request")
}
