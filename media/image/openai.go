package image

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
)

type openAIRequest struct {
	Model          string `json:"model"`
	Prompt         string `json:"prompt"`
	N              int    `json:"n"`
	Size           string `json:"size"`
	ResponseFormat string `json:"response_format,omitempty"`
}

type openAIResponse struct {
	Data []struct {
		B64JSON string `json:"b64_json"`
	} `json:"data"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// OpenAIProvider implements the OpenAI-compatible images API. The path
// /v1/images/generations is always appended to Config.APIBase, so services that
// use another path, such as Volcengine Ark (/api/v3/images/generations), are not
// supported.
type OpenAIProvider struct{}

func (OpenAIProvider) Name() string         { return "openai" }
func (OpenAIProvider) DefaultBase() string  { return constants.OpenAIImageBaseURL }
func (OpenAIProvider) DefaultModel() string { return constants.OpenAIImageDefaultModel }

func (OpenAIProvider) Generate(ctx context.Context, cfg Config, req Request) ([][]byte, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.APIBase), "/")
	if base == "" {
		base = constants.OpenAIImageBaseURL
	}
	model := strings.TrimSpace(cfg.Model)
	if model == "" {
		model = constants.OpenAIImageDefaultModel
	}
	size := strings.TrimSpace(req.Size)
	if size == "" {
		size = "1024x1024"
	}
	count := req.Count
	if count <= 0 {
		count = 1
	}

	payload := openAIRequest{
		Model:  model,
		Prompt: req.Prompt,
		N:      count,
		Size:   size,
	}
	// gpt-image 系列固定返回 base64，并拒绝 response_format；其他模型默认返回 URL，须显式要求 base64。
	if !strings.HasPrefix(model, "gpt-image") && !strings.HasPrefix(model, "chatgpt-image") {
		payload.ResponseFormat = "b64_json"
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/images/generations", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := cfg.client().Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("调用 OpenAI 兼容生图接口失败: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, err := readResponse(resp)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, upstreamError(resp.StatusCode, string(respBody), fmt.Errorf("生图接口返回 HTTP %d: %s", resp.StatusCode, TruncateError(respBody)))
	}
	var parsed openAIResponse
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return nil, fmt.Errorf("解析生图响应失败: %w", err)
	}
	if parsed.Error != nil && parsed.Error.Message != "" {
		return nil, fmt.Errorf("生图接口错误: %s", parsed.Error.Message)
	}
	if len(parsed.Data) == 0 {
		return nil, fmt.Errorf("生图接口未返回图片数据")
	}

	images := make([][]byte, 0, len(parsed.Data))
	for _, item := range parsed.Data {
		if strings.TrimSpace(item.B64JSON) == "" {
			return nil, fmt.Errorf("生图接口未返回 base64 图片数据")
		}
		decoded, err := DecodeBase64Image(item.B64JSON)
		if err != nil {
			return nil, fmt.Errorf("解码生成图片失败: %w", err)
		}
		images = append(images, decoded)
	}
	return images, nil
}
