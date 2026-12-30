package image

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/llm"
)

const (
	// MaxResponseBytes caps upstream response reads to guard memory; a larger
	// successful response is an error.
	MaxResponseBytes = 40 << 20
	// MaxErrorBytes truncates non-200 upstream error bodies.
	MaxErrorBytes = 512
)

var defaultHTTPClient = &http.Client{Timeout: constants.DefaultImageGenerationTimeout}

// Config holds provider connection credentials and optional HTTP client.
type Config struct {
	APIBase    string
	Model      string
	APIKey     string
	HTTPClient *http.Client
}

func (c Config) client() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return defaultHTTPClient
}

// Request describes a text-to-image generation call.
type Request struct {
	Prompt      string
	Count       int
	AspectRatio string // e.g. "1:1" (MiniMax)
	Size        string // e.g. "1024x1024" (OpenAI-compatible)
}

// Provider generates raster image byte slices from a text prompt. The built-in
// providers return a *llm.ProviderError for upstream HTTP failures, with the
// status code, and for connection failures, with status 0; use errors.KindOf and errors.IsRetryable to classify any failure.
type Provider interface {
	Name() string
	DefaultBase() string
	DefaultModel() string
	Generate(ctx context.Context, cfg Config, req Request) ([][]byte, error)
}

var (
	registryMu sync.RWMutex
	registry   = map[string]Provider{}
)

func init() {
	Register(MiniMaxProvider{})
	Register(OpenAIProvider{})
	Register(GoogleProvider{})
	// Aliases commonly used by multi-vendor routing layers.
	registry["openai_compat"] = OpenAIProvider{}
	registry["gemini"] = GoogleProvider{}
	registry["imagen"] = GoogleProvider{}
}

// Register adds or replaces a named image generation provider.
func Register(p Provider) {
	if p == nil || p.Name() == "" {
		return
	}
	registryMu.Lock()
	defer registryMu.Unlock()
	registry[strings.ToLower(strings.TrimSpace(p.Name()))] = p
}

// Get looks up a registered provider by name.
func Get(name string) (Provider, bool) {
	registryMu.RLock()
	defer registryMu.RUnlock()
	p, ok := registry[strings.ToLower(strings.TrimSpace(name))]
	return p, ok
}

// Generate dispatches a request to the named provider using resolved defaults.
func Generate(ctx context.Context, providerName string, cfg Config, req Request) ([][]byte, error) {
	p, ok := Get(providerName)
	if !ok {
		return nil, fmt.Errorf("unsupported image provider: %s", providerName)
	}
	if strings.TrimSpace(cfg.APIBase) == "" {
		cfg.APIBase = p.DefaultBase()
	} else {
		cfg.APIBase = strings.TrimRight(strings.TrimSpace(cfg.APIBase), "/")
	}
	if strings.TrimSpace(cfg.Model) == "" {
		cfg.Model = p.DefaultModel()
	}
	if req.Count <= 0 {
		req.Count = 1
	}
	return p.Generate(ctx, cfg, req)
}

// readResponse 读取响应正文；成功响应超过上限时明确报错，不把截断的正文交给 JSON 解析。
// 失败响应只取上限以内的部分，供拼错误信息。
func readResponse(resp *http.Response) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes+1))
	if err != nil {
		return nil, upstreamError(0, "", fmt.Errorf("读取生图响应失败: %w", err))
	}
	if len(body) > MaxResponseBytes && resp.StatusCode == http.StatusOK {
		return nil, fmt.Errorf("生图响应超过 %d 字节上限", MaxResponseBytes)
	}
	return body, nil
}

// upstreamError 给上游失败附上 HTTP 状态码（没有收到完整响应时为 0），类别与可重试性由 llm.ProviderError 统一判断。
// 额度耗尽和 Gemini 的密钥无效分别以 429、400 返回，须看正文区分。
func upstreamError(status int, detail string, err error) error {
	if strings.Contains(detail, "API_KEY_INVALID") {
		status = http.StatusUnauthorized
	}
	return &llm.ProviderError{StatusCode: status, QuotaExhausted: strings.Contains(detail, "insufficient_quota"), Err: err}
}

// TruncateError trims and bounds upstream HTTP error payloads, cutting at a
// UTF-8 character boundary.
func TruncateError(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > MaxErrorBytes {
		cut := MaxErrorBytes
		for cut > MaxErrorBytes-utf8.UTFMax && !utf8.RuneStart(s[cut]) {
			cut--
		}
		return s[:cut] + "...(truncated)"
	}
	return s
}

// DecodeBase64Image decodes raw base64 or data-URI encoded image payloads. A
// payload that decodes to zero bytes is an error.
func DecodeBase64Image(encoded string) ([]byte, error) {
	raw := strings.TrimSpace(encoded)
	if idx := strings.Index(raw, ","); idx >= 0 && strings.HasPrefix(raw, "data:") {
		raw = raw[idx+1:]
	}
	decoded, err := base64.StdEncoding.DecodeString(raw)
	if err == nil && len(decoded) == 0 {
		return nil, errors.New("图片数据为空")
	}
	return decoded, err
}
