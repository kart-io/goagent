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
)

type geminiImageRequest struct {
	Contents         []geminiContent `json:"contents"`
	GenerationConfig struct {
		ResponseModalities []string `json:"responseModalities"`
		ImageConfig        struct {
			AspectRatio string `json:"aspectRatio"`
		} `json:"imageConfig"`
	} `json:"generationConfig"`
}

type geminiContent struct {
	Parts []geminiPart `json:"parts"`
}

type geminiPart struct {
	Text       string `json:"text,omitempty"`
	Thought    bool   `json:"thought,omitempty"`
	InlineData *struct {
		Data string `json:"data"`
	} `json:"inlineData,omitempty"`
}

type geminiImageResponse struct {
	Candidates []struct {
		Content      geminiContent `json:"content"`
		FinishReason string        `json:"finishReason"`
	} `json:"candidates"`
	PromptFeedback struct {
		BlockReason string `json:"blockReason"`
	} `json:"promptFeedback"`
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// GoogleProvider generates images with Gemini image models through the
// generateContent endpoint. The endpoint returns the images of one prompt per
// call, so Request.Count is served by sequential calls; a failed call fails
// the whole request.
type GoogleProvider struct{}

func (GoogleProvider) Name() string         { return "google" }
func (GoogleProvider) DefaultBase() string  { return constants.GeminiBaseURL }
func (GoogleProvider) DefaultModel() string { return constants.GeminiImageDefaultModel }

func (GoogleProvider) Generate(ctx context.Context, cfg Config, req Request) ([][]byte, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.APIBase), "/")
	if base == "" {
		base = constants.GeminiBaseURL
	}
	model := strings.TrimSpace(cfg.Model)
	if model == "" {
		model = constants.GeminiImageDefaultModel
	}
	ratio := strings.TrimSpace(req.AspectRatio)
	if ratio == "" {
		ratio = "1:1"
	}
	count := req.Count
	if count <= 0 {
		count = 1
	}

	payload := geminiImageRequest{Contents: []geminiContent{{Parts: []geminiPart{{Text: req.Prompt}}}}}
	payload.GenerationConfig.ResponseModalities = []string{"IMAGE"}
	payload.GenerationConfig.ImageConfig.AspectRatio = ratio
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	endpoint := fmt.Sprintf("%s/v1beta/models/%s:generateContent", base, model)
	images := make([][]byte, 0, count)
	for range count {
		got, err := generateGeminiImages(ctx, cfg, endpoint, body)
		if err != nil {
			return nil, err
		}
		images = append(images, got...)
	}
	return images, nil
}

// dropGoogleKeyOnRedirect 返回客户端的副本：重定向到其他主机时去掉 x-goog-api-key。net/http 只会去掉
// 标准的认证头。宿主设置的 CheckRedirect 照常执行，未设置时沿用 net/http 最多 10 次的默认限制。
func dropGoogleKeyOnRedirect(client *http.Client) *http.Client {
	out := *client
	out.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if req.URL.Host != via[0].URL.Host {
			req.Header.Del("x-goog-api-key")
		}
		if client.CheckRedirect != nil {
			return client.CheckRedirect(req, via)
		}
		if len(via) >= 10 {
			return errors.New("重定向超过 10 次")
		}
		return nil
	}
	return &out
}

func generateGeminiImages(ctx context.Context, cfg Config, endpoint string, body []byte) ([][]byte, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("x-goog-api-key", cfg.APIKey)
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := dropGoogleKeyOnRedirect(cfg.client()).Do(httpReq)
	if err != nil {
		return nil, upstreamError(0, "", fmt.Errorf("调用 Google 生图接口失败: %w", err))
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, err := readResponse(resp)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, upstreamError(resp.StatusCode, string(respBody), fmt.Errorf("调用 Google 生图接口返回 HTTP %d: %s", resp.StatusCode, TruncateError(respBody)))
	}
	var parsed geminiImageResponse
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return nil, fmt.Errorf("解析 Google 生图响应失败: %w", err)
	}
	if parsed.Error != nil && parsed.Error.Message != "" {
		return nil, upstreamError(parsed.Error.Code, string(respBody), fmt.Errorf("调用 Google 生图接口出错 %d: %s", parsed.Error.Code, parsed.Error.Message))
	}
	if reason := parsed.PromptFeedback.BlockReason; reason != "" {
		return nil, agentErrors.Newf(agentErrors.KindRejected, "提示词被 Google 生图接口拦截: %s", reason)
	}

	var images [][]byte
	reason := ""
	for _, candidate := range parsed.Candidates {
		reason = candidate.FinishReason
		for _, part := range candidate.Content.Parts {
			if part.Thought || part.InlineData == nil {
				continue
			}
			decoded, err := DecodeBase64Image(part.InlineData.Data)
			if err != nil {
				return nil, fmt.Errorf("解码 Google 图片失败: %w", err)
			}
			images = append(images, decoded)
		}
	}
	if len(images) == 0 {
		return nil, fmt.Errorf("上游 Google 生图未返回图片数据（finishReason: %s）", reason)
	}
	return images, nil
}
