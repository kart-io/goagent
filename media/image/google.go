package image

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

const (
	// DefaultGoogleBase is the default Google Generative Language API root.
	DefaultGoogleBase = "https://generativelanguage.googleapis.com"
	// DefaultGoogleModel is the default Google Imagen model.
	DefaultGoogleModel = "imagen-3.0-generate-002"
)

type googleImagenRequest struct {
	Instances []struct {
		Prompt string `json:"prompt"`
	} `json:"instances"`
	Parameters struct {
		SampleCount int    `json:"sampleCount"`
		AspectRatio string `json:"aspectRatio,omitempty"`
	} `json:"parameters"`
}

type googleImagenResponse struct {
	Predictions []struct {
		BytesBase64Encoded string `json:"bytesBase64Encoded"`
		MimeType           string `json:"mimeType,omitempty"`
	} `json:"predictions"`
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// GoogleProvider implements Google Generative Language Imagen (:predict) endpoint.
type GoogleProvider struct{}

func (GoogleProvider) Name() string         { return "google" }
func (GoogleProvider) DefaultBase() string  { return DefaultGoogleBase }
func (GoogleProvider) DefaultModel() string { return DefaultGoogleModel }

func (GoogleProvider) Generate(ctx context.Context, cfg Config, req Request) ([][]byte, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.APIBase), "/")
	if base == "" {
		base = DefaultGoogleBase
	}
	model := strings.TrimSpace(cfg.Model)
	if model == "" {
		model = DefaultGoogleModel
	}
	ratio := strings.TrimSpace(req.AspectRatio)
	if ratio == "" {
		ratio = "1:1"
	}
	count := req.Count
	if count <= 0 {
		count = 1
	}

	payload := googleImagenRequest{}
	payload.Instances = []struct {
		Prompt string `json:"prompt"`
	}{{Prompt: req.Prompt}}
	payload.Parameters.SampleCount = count
	payload.Parameters.AspectRatio = ratio

	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	endpoint := fmt.Sprintf("%s/v1beta/models/%s:predict", base, model)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("x-goog-api-key", cfg.APIKey)
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := cfg.client().Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("调用 Google 生图接口失败: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Google 生图返回 HTTP %d: %s", resp.StatusCode, TruncateError(respBody))
	}
	var parsed googleImagenResponse
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return nil, fmt.Errorf("解析 Google 生图响应失败: %w", err)
	}
	if parsed.Error != nil && parsed.Error.Message != "" {
		return nil, fmt.Errorf("Google 生图错误 %d: %s", parsed.Error.Code, parsed.Error.Message)
	}
	if len(parsed.Predictions) == 0 {
		return nil, fmt.Errorf("Google 生图未返回图片数据")
	}

	images := make([][]byte, 0, len(parsed.Predictions))
	for _, pred := range parsed.Predictions {
		if strings.TrimSpace(pred.BytesBase64Encoded) == "" {
			return nil, fmt.Errorf("Google 生图未返回 base64 图片数据")
		}
		decoded, err := DecodeBase64Image(pred.BytesBase64Encoded)
		if err != nil {
			return nil, fmt.Errorf("解码 Google 图片失败: %w", err)
		}
		images = append(images, decoded)
	}
	return images, nil
}
