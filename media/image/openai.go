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
		Type    string `json:"type"`
		Code    any    `json:"code"` // 字符串，或等于 HTTP 状态码的数字
	} `json:"error,omitempty"`
}

// openAIErrorStatuses 是错误 code 或 type 通常对应的 HTTP 状态码，与 llm/providers 对流内错误的映射一致。
var openAIErrorStatuses = map[string]int{
	"invalid_request_error": http.StatusBadRequest,
	"invalid_api_key":       http.StatusUnauthorized,
	"model_not_found":       http.StatusNotFound,
	"rate_limit_exceeded":   http.StatusTooManyRequests,
	"insufficient_quota":    http.StatusTooManyRequests,
	"server_error":          http.StatusInternalServerError,
}

// openAIErrorStatus 推断以 HTTP 200 返回的错误本应使用的状态码，先看更具体的 code；无法识别时为 0。
func openAIErrorStatus(code any, kind string) int {
	switch c := code.(type) {
	case float64:
		if c >= 400 && c < 600 {
			return int(c)
		}
	case string:
		if status := openAIErrorStatuses[c]; status != 0 {
			return status
		}
	}
	return openAIErrorStatuses[kind]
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
		return nil, upstreamError(0, "", fmt.Errorf("调用 OpenAI 兼容生图接口失败: %w", err))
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
	if e := parsed.Error; e != nil {
		if status := openAIErrorStatus(e.Code, e.Type); status != 0 || e.Message != "" {
			return nil, upstreamError(status, fmt.Sprint(e.Code, " ", e.Type), fmt.Errorf("生图接口错误: %s", TruncateError([]byte(e.Message))))
		}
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
