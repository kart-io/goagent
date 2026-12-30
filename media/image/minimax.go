package image

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/llm"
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

// miniMaxKinds 是 MiniMax 业务错误码的类别，取自官方错误码表；未列出的按内部错误处理。
var miniMaxKinds = map[int]agentErrors.Kind{
	1000: agentErrors.KindUnavailable,   // 未知错误，稍后再试
	1001: agentErrors.KindTimeout,       // 请求超时
	1002: agentErrors.KindRateLimited,   // 请求频率超限
	1004: agentErrors.KindInvalidConfig, // 账号鉴权失败
	1008: agentErrors.KindRateLimited,   // 余额不足
	1024: agentErrors.KindUnavailable,   // 内部错误
	1026: agentErrors.KindRejected,      // 输入内容涉敏
	1027: agentErrors.KindRejected,      // 输出内容涉敏
	1033: agentErrors.KindUnavailable,   // 下游服务错误
	1039: agentErrors.KindRateLimited,   // Token 速率超限
	1042: agentErrors.KindInvalidInput,  // 非法字符超限
	1045: agentErrors.KindRateLimited,   // 任务并发数超限
	2013: agentErrors.KindInvalidInput,  // 参数错误
	2045: agentErrors.KindRateLimited,   // 请求频率增长超限
	2049: agentErrors.KindInvalidConfig, // 无效的 API Key
	2053: agentErrors.KindRateLimited,   // 积分不足
}

func miniMaxError(code int, message string) error {
	kind, ok := miniMaxKinds[code]
	if !ok {
		kind = agentErrors.KindInternal
	}
	// 上游文本只作原因保留，不进入对外消息。
	err := agentErrors.Wrapf(errors.New(message), kind, "MiniMax 错误 %d", code)
	// 余额或积分用尽时重试无用。
	if code == 1008 || code == 2053 {
		return &llm.ProviderError{QuotaExhausted: true, Err: err}
	}
	return err
}

// MiniMaxProvider implements MiniMax /v1/image_generation.
type MiniMaxProvider struct{}

func (MiniMaxProvider) Name() string         { return "minimax" }
func (MiniMaxProvider) DefaultBase() string  { return constants.MiniMaxImageBaseURL }
func (MiniMaxProvider) DefaultModel() string { return constants.MiniMaxImageDefaultModel }

func (MiniMaxProvider) Generate(ctx context.Context, cfg Config, req Request) ([][]byte, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.APIBase), "/")
	if base == "" {
		base = constants.MiniMaxImageBaseURL
	}
	model := strings.TrimSpace(cfg.Model)
	if model == "" {
		model = constants.MiniMaxImageDefaultModel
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
		return nil, upstreamError(0, "", fmt.Errorf("调用 MiniMax 生图接口失败: %w", err))
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, err := readResponse(resp)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, upstreamError(resp.StatusCode, string(respBody), fmt.Errorf("MiniMax 返回 HTTP %d: %s", resp.StatusCode, TruncateError(respBody)))
	}
	var parsed miniMaxResponse
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return nil, fmt.Errorf("解析 MiniMax 响应失败: %w", err)
	}
	if parsed.BaseResp.StatusCode != 0 {
		return nil, miniMaxError(parsed.BaseResp.StatusCode, parsed.BaseResp.StatusMsg)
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
