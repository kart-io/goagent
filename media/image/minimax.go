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
	// DefaultMiniMaxBase is the international MiniMax API root.
	// Mainland China accounts should use https://api.minimaxi.com or https://api.minimax.cn.
	DefaultMiniMaxBase = "https://api.minimax.io"
	// DefaultMiniMaxModel is the default MiniMax image model.
	DefaultMiniMaxModel = "image-01"
)

type miniMaxRequest struct {
	Model          string `json:"model"`
	Prompt         string `json:"prompt"`
	AspectRatio    string `json:"aspect_ratio"`
	N              int    `json:"n"`
	ResponseFormat string `json:"response_format"`
}

type miniMaxResponse struct {
	Data struct {
		ImageBase64 []string `json:"image_base64"`
	} `json:"data"`
	BaseResp struct {
		StatusCode int    `json:"status_code"`
		StatusMsg  string `json:"status_msg"`
	} `json:"base_resp"`
}

// MiniMaxProvider implements MiniMax /v1/image_generation.
type MiniMaxProvider struct{}

func (MiniMaxProvider) Name() string         { return "minimax" }
func (MiniMaxProvider) DefaultBase() string  { return DefaultMiniMaxBase }
func (MiniMaxProvider) DefaultModel() string { return DefaultMiniMaxModel }

func (MiniMaxProvider) Generate(ctx context.Context, cfg Config, req Request) ([][]byte, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.APIBase), "/")
	if base == "" {
		base = DefaultMiniMaxBase
	}
	model := strings.TrimSpace(cfg.Model)
	if model == "" {
		model = DefaultMiniMaxModel
	}
	ratio := strings.TrimSpace(req.AspectRatio)
	if ratio == "" {
		ratio = "1:1"
	}
	count := req.Count
	if count <= 0 {
		count = 1
	}

	payload := miniMaxRequest{
		Model:          model,
		Prompt:         req.Prompt,
		AspectRatio:    ratio,
		N:              count,
		ResponseFormat: "base64",
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/image_generation", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := cfg.client().Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("调用 MiniMax 生图接口失败: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("MiniMax 返回 HTTP %d: %s", resp.StatusCode, TruncateError(respBody))
	}
	var parsed miniMaxResponse
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return nil, fmt.Errorf("解析 MiniMax 响应失败: %w", err)
	}
	if parsed.BaseResp.StatusCode != 0 {
		return nil, fmt.Errorf("MiniMax 错误 %d: %s", parsed.BaseResp.StatusCode, parsed.BaseResp.StatusMsg)
	}
	if len(parsed.Data.ImageBase64) == 0 {
		return nil, fmt.Errorf("MiniMax 未返回图片数据")
	}

	images := make([][]byte, 0, len(parsed.Data.ImageBase64))
	for _, encoded := range parsed.Data.ImageBase64 {
		decoded, err := DecodeBase64Image(encoded)
		if err != nil {
			return nil, fmt.Errorf("解码 MiniMax 图片失败: %w", err)
		}
		images = append(images, decoded)
	}
	return images, nil
}
