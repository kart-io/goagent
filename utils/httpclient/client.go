// Package httpclient 提供统一的 HTTP 客户端管理
package httpclient

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-resty/resty/v2"

	agentErrors "github.com/kart-io/goagent/errors"
)

// Client HTTP 客户端管理器
//
// 封装 resty.Client，提供统一的配置和实例管理
type Client struct {
	mu     sync.RWMutex
	resty  *resty.Client
	config *Config
}

// Config HTTP 客户端配置选项
type Config struct {
	// Timeout 请求超时时间
	Timeout time.Duration

	// RetryCount 重试次数，负数按 0 处理
	RetryCount int

	// RetryWaitTime 重试等待时间，负数按 0 处理
	RetryWaitTime time.Duration

	// RetryMaxWaitTime 最大重试等待时间
	RetryMaxWaitTime time.Duration

	// BaseURL 基础 URL（可选）
	BaseURL string

	// Headers 默认请求头
	Headers map[string]string

	// Debug 是否启用调试模式
	Debug bool

	// DisableKeepAlive 是否禁用 Keep-Alive
	DisableKeepAlive bool

	// MaxIdleConnsPerHost 每个主机的最大空闲连接数
	MaxIdleConnsPerHost int

	// HTTPClient 非空时，其 Transport 取代默认传输层，CheckRedirect 作为重定向策略；
	// 该配置不参与客户端缓存，每次都新建客户端。
	HTTPClient *http.Client
}

// DefaultConfig 返回默认配置
func DefaultConfig() *Config {
	return &Config{
		Timeout:             30 * time.Second,
		RetryCount:          3,
		RetryWaitTime:       1 * time.Second,
		RetryMaxWaitTime:    5 * time.Second,
		Headers:             make(map[string]string),
		Debug:               false,
		DisableKeepAlive:    false,
		MaxIdleConnsPerHost: 100, // 优化：每个主机保持 100 个空闲连接，提升 LLM 调用性能
	}
}

func cloneConfig(config *Config) *Config {
	if config == nil {
		return DefaultConfig()
	}
	cp := *config
	if config.Headers != nil {
		cp.Headers = make(map[string]string, len(config.Headers))
		for k, v := range config.Headers {
			cp.Headers[k] = v
		}
	}
	return &cp
}

func buildTransport(config *Config) *http.Transport {
	// 连接池配置优化：提升 LLM API 调用性能
	// 1. 基于 DefaultTransport 克隆，保留 Proxy、DialContext 等默认行为
	// 2. 优化连接池参数，减少连接建立开销（10-20ms/次）
	var transport *http.Transport
	if t, ok := http.DefaultTransport.(*http.Transport); ok {
		transport = t.Clone()
	} else {
		// 回退机制：如果 DefaultTransport 被替换为非 *http.Transport 类型，创建新的标准 Transport
		transport = &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          100,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
		}
	}

	// 应用性能优化配置
	transport.DisableKeepAlives = config.DisableKeepAlive
	// 关键优化：增加每个主机的最大空闲连接数
	// LLM Provider 通常只访问单一主机，高并发场景下需要更多连接
	transport.MaxIdleConnsPerHost = config.MaxIdleConnsPerHost
	// 设置全局最大空闲连接数（防止连接泄漏）
	transport.MaxIdleConns = 100
	// 增加空闲连接超时时间，降低连接重建频率
	transport.IdleConnTimeout = 90 * time.Second
	return transport
}

func newClientWithTransport(config *Config, transport http.RoundTripper) *Client {
	cfg := cloneConfig(config)
	// 负的重试次数会让 resty 一次都不发送并返回 (nil, nil)，负的等待时间会让它 panic。
	cfg.RetryCount = max(cfg.RetryCount, 0)
	cfg.RetryWaitTime = max(cfg.RetryWaitTime, 0)

	// 创建 resty 客户端
	restyClient := resty.New().
		SetTimeout(cfg.Timeout).
		SetRetryCount(cfg.RetryCount).
		SetRetryWaitTime(cfg.RetryWaitTime).
		SetRetryMaxWaitTime(cfg.RetryMaxWaitTime).
		SetHeaders(cfg.Headers).
		SetLogger(newDefaultRestyLogger()).
		OnRequestLog(func(l *resty.RequestLog) error { maskSecretHeaders(l.Header); return nil }).
		OnResponseLog(func(l *resty.ResponseLog) error { maskSecretHeaders(l.Header); return nil }).
		AddRetryCondition(retryIdempotentOnError)

	// 设置基础 URL
	if cfg.BaseURL != "" {
		restyClient.SetBaseURL(cfg.BaseURL)
	}

	// 调试模式
	if cfg.Debug {
		restyClient.SetDebug(true)
	}

	restyClient.SetTransport(transport)
	if cfg.HTTPClient != nil && cfg.HTTPClient.CheckRedirect != nil {
		restyClient.SetRedirectPolicy(resty.RedirectPolicyFunc(cfg.HTTPClient.CheckRedirect))
	}

	return &Client{
		resty:  restyClient,
		config: cfg,
	}
}

// NewClient 创建新的 HTTP 客户端
//
// 如果 config 为 nil，则使用默认配置
func NewClient(config *Config) *Client {
	cfg := cloneConfig(config)
	var transport http.RoundTripper
	if cfg.HTTPClient != nil && cfg.HTTPClient.Transport != nil {
		transport = cfg.HTTPClient.Transport
	} else {
		transport = buildTransport(cfg)
	}
	return newClientWithTransport(cfg, transport)
}

// slogRestyLogger 将 resty 内部日志（重试告警、Debug 调试）经 slog 输出，
// 并对参数及最终日志文本中的 URL 凭据、query 与 fragment 做脱敏。请求头与响应头由 maskSecretHeaders 处理。
type slogRestyLogger struct {
	l *slog.Logger // 为 nil 时每次动态读取 slog.Default()
}

func newDefaultRestyLogger() resty.Logger { return slogRestyLogger{} }

func newSlogRestyLogger(l *slog.Logger) resty.Logger { return slogRestyLogger{l: l} }

func (s slogRestyLogger) Errorf(format string, v ...interface{}) { s.log(slog.LevelError, format, v) }

func (s slogRestyLogger) Warnf(format string, v ...interface{}) { s.log(slog.LevelWarn, format, v) }

func (s slogRestyLogger) Debugf(format string, v ...interface{}) { s.log(slog.LevelDebug, format, v) }

func (s slogRestyLogger) log(level slog.Level, format string, v []interface{}) {
	ctx := context.Background()
	logger := s.l
	if logger == nil {
		logger = slog.Default()
	}
	if !logger.Enabled(ctx, level) {
		return
	}
	redactRestyArgs(v)
	msg := redactText(fmt.Sprintf(format, v...))
	logger.Log(ctx, level, msg, "component", "httpclient")
}

func redactRestyArgs(v []interface{}) {
	for i, arg := range v {
		switch a := arg.(type) {
		case error:
			v[i] = redactText(agentErrors.RedactURLError(a).Error())
		case string:
			v[i] = redactText(a)
		}
	}
}

func redactText(s string) string {
	s = parseFailure.ReplaceAllString(s, `parse "[REDACTED]": invalid URL$1`)
	return urlToken.ReplaceAllStringFunc(requestLine.ReplaceAllString(s, "$1$2"), agentErrors.RedactURL)
}

// parseFailure 匹配 url.Parse 的错误。无法解析的 URL 分不清哪部分是密码，内层原因还会引用它（invalid port ":密码"），
// 因此整段替换。resty 的包装错误没有 Unwrap，只能按文本处理；末尾的 ", Attempt N" 由 resty 追加，须保留。
var parseFailure = regexp.MustCompile(`(?m)parse (?:Location header )?"(?:[^"\\]|\\.)*": .*?(?:(, Attempt \d+)?$)`)

// requestLine 匹配 resty 调试日志的请求行 "GET  /v1?key=x  HTTP/1.1"。query 原文可含引号、尖括号和空格，
// 不能靠字符集判断结尾，须整段删到协议版本之前。
var requestLine = regexp.MustCompile(`(?m)^(\S+  [^?\n]*)\?.*(  HTTP/\S+)$`)

// maskSecretHeaders 遮蔽 Debug 日志中的凭据头；resty 传入的是请求/响应头的副本，不影响实际请求。
func maskSecretHeaders(h http.Header) {
	for name := range h {
		lower := strings.ToLower(name)
		switch {
		case lower == "authorization", lower == "proxy-authorization", lower == "cookie", lower == "set-cookie",
			strings.Contains(lower, "key"), strings.Contains(lower, "token"), strings.Contains(lower, "secret"):
			h[name] = []string{"[REDACTED]"}
		}
	}
}

// urlToken 匹配文本中的绝对 URL 与带 query 或 fragment 的请求 URI。
var urlToken = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^\s"'<>]+|/[^\s"'<>]*[?#][^\s"'<>]*`)

// R 返回一个新的请求
//
// 使用方式：
//
//	client.R().SetHeader("key", "value").Get(url)
func (c *Client) R() *resty.Request {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.resty.R()
}

// Resty 返回底层的 resty 客户端
//
// 用于需要直接访问 resty 客户端的场景
func (c *Client) Resty() *resty.Client {
	return c.resty
}

// SetTimeout 设置超时时间
func (c *Client) SetTimeout(timeout time.Duration) *Client {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.resty.SetTimeout(timeout)
	c.config.Timeout = timeout
	return c
}

// SetRetryCount 设置重试次数，负数按 0 处理
func (c *Client) SetRetryCount(count int) *Client {
	c.mu.Lock()
	defer c.mu.Unlock()
	count = max(count, 0)
	c.resty.SetRetryCount(count)
	c.config.RetryCount = count
	return c
}

// SetHeader 设置默认请求头
func (c *Client) SetHeader(key, value string) *Client {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.resty.SetHeader(key, value)
	c.recordHeader(key, value)
	return c
}

// recordHeader 记录默认请求头；头名不区分大小写，先删去只有大小写不同的旧条目，否则按 Config() 重建时取值不定。
func (c *Client) recordHeader(key, value string) {
	if c.config.Headers == nil {
		c.config.Headers = make(map[string]string)
	}
	maps.DeleteFunc(c.config.Headers, func(k, _ string) bool { return strings.EqualFold(k, key) })
	c.config.Headers[key] = value
}

// SetHeaders 批量设置默认请求头
func (c *Client) SetHeaders(headers map[string]string) *Client {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.resty.SetHeaders(headers)
	for k, v := range headers {
		c.recordHeader(k, v)
	}
	return c
}

// SetBaseURL 设置基础 URL
func (c *Client) SetBaseURL(baseURL string) *Client {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.resty.SetBaseURL(baseURL)
	c.config.BaseURL = baseURL
	return c
}

// SetDebug 设置调试模式
func (c *Client) SetDebug(debug bool) *Client {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.resty.SetDebug(debug)
	c.config.Debug = debug
	return c
}

// Config 返回客户端配置（只读）
func (c *Client) Config() *Config {
	c.mu.RLock()
	defer c.mu.RUnlock()
	// 返回副本以避免外部修改
	configCopy := *c.config
	if c.config.Headers != nil {
		configCopy.Headers = make(map[string]string)
		for k, v := range c.config.Headers {
			configCopy.Headers[k] = v
		}
	}
	return &configCopy
}

// idempotentMethods 是 RFC 9110 定义的幂等方法；POST、PATCH 的请求可能已被服务端处理，重发会重复副作用。
var idempotentMethods = map[string]bool{
	http.MethodGet: true, http.MethodHead: true, http.MethodOptions: true,
	http.MethodTrace: true, http.MethodPut: true, http.MethodDelete: true,
}

// retryIdempotentOnError 取代 resty 的默认判断：只在网络错误时重试幂等方法。
// resty 对请求前中间件与限流的错误不返回响应，这里随之不重试，与默认行为一致。
func retryIdempotentOnError(resp *resty.Response, err error) bool {
	return err != nil && resp != nil && resp.Request != nil && idempotentMethods[resp.Request.Method] &&
		(resp.RawResponse == nil || responseInterrupted(err)) && canReplayBody(resp.Request)
}

// responseInterrupted 判断已收到响应头后的错误是否为连接中断；解析失败、重定向被拒绝等本地错误重发也不会改变结果。
func responseInterrupted(err error) bool {
	var urlErr *url.Error // http.Client 返回响应的同时返回 *url.Error，只发生在重定向失败时
	if errors.As(err, &urlErr) {
		return false
	}
	var netErr net.Error
	return errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &netErr)
}

// canReplayBody 判断重试能否再次发出完整正文。resty 不缓冲 io.Reader，首次发送后它已读完，重试会用空正文覆盖远端；
// multipart 的文件字段同样来自 Reader，而 resty 不暴露这些字段，因此整类不重试。
func canReplayBody(req *resty.Request) bool {
	if _, ok := req.Body.(io.Reader); ok && req.Body != http.NoBody {
		return false
	}
	return req.RawRequest == nil || !strings.HasPrefix(req.RawRequest.Header.Get("Content-Type"), "multipart/")
}

// pooledTransport 包装缓存中的 *http.Transport：resty 的 SetTLSClientConfig、SetProxy 等会就地修改
// *http.Transport，直接暴露会让一个调用方的设置作用到所有同配置客户端。
type pooledTransport struct{ transport *http.Transport }

func (p *pooledTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return p.transport.RoundTrip(req)
}

func (p *pooledTransport) CloseIdleConnections() { p.transport.CloseIdleConnections() }

// 全局默认客户端
var (
	defaultClient *Client
	defaultMu     sync.Mutex
)

// maxCachedClients 限制缓存的客户端数；键随请求头变化，轮换令牌时不设上限会持续增长。
const maxCachedClients = 128

// 全局连接池缓存：优化 LLM Provider HTTP 连接复用，同时隔离各调用方的 Client 可变状态（K-14）。
// Key: 基于完整 Config（BaseURL、Headers、超时、重试等）生成的唯一标识
// Value: 复用的连接池；超过 maxCachedClients 时淘汰最早加入的条目，已取得的客户端仍可继续使用。
var (
	cacheMu        sync.Mutex
	clientCache    = map[string]*pooledTransport{}
	cacheOrder     []string
	cachingEnabled atomic.Bool
)

func init() { cachingEnabled.Store(true) }

// generateCacheKey 根据配置生成缓存 key
// 相同配置的客户端将复用同一实例，提升性能
func generateCacheKey(config *Config) string {
	if config == nil || !cachingEnabled.Load() {
		return ""
	}

	// 构建可排序的键值对
	var parts []string

	// BaseURL 是必须的
	if config.BaseURL != "" {
		parts = append(parts, "baseurl:"+config.BaseURL)
	}

	// Headers 需要排序以保证一致性
	if len(config.Headers) > 0 {
		var headerPairs []string
		for k, v := range config.Headers {
			headerPairs = append(headerPairs, k+":"+v)
		}
		sort.Strings(headerPairs)
		parts = append(parts, "headers:"+strings.Join(headerPairs, ","))
	}

	// 其余字段同样决定客户端行为，遗漏会让不同超时或重试设置的 Provider 共用先创建者的配置
	parts = append(parts, fmt.Sprintf("timeout:%d|retry:%d,%d,%d|debug:%t|nokeepalive:%t|maxidle:%d",
		config.Timeout, config.RetryCount, config.RetryWaitTime, config.RetryMaxWaitTime,
		config.Debug, config.DisableKeepAlive, config.MaxIdleConnsPerHost))

	// 生成 SHA256 哈希作为缓存 key
	data := strings.Join(parts, "|")
	hash := sha256.Sum256([]byte(data))
	return hex.EncodeToString(hash[:])
}

// GetOrCreateClient 获取或创建 HTTP 客户端（复用底层连接池缓存）
// 相同配置的调用共享同一连接池以减少建连开销，同时返回各自独立的 *Client
// 实例，避免并发 SetHeader/SetDebug 等修改彼此串味或与在途请求发生数据竞争（K-14）。
//
// The shared transport cannot be modified: on a cached client the resty TLS and
// proxy setters (SetTLSClientConfig, SetProxy, SetRootCertificate, ...) log an
// error and have no effect. Use NewClient, or Config.HTTPClient, for those.
func GetOrCreateClient(config *Config) *Client {
	if config == nil {
		config = DefaultConfig()
	}
	if config.HTTPClient != nil {
		return NewClient(config)
	}

	// 生成缓存 key
	cacheKey := generateCacheKey(config)

	// 如果禁用缓存或无法生成 key，直接创建新客户端
	if cacheKey == "" {
		return NewClient(config)
	}

	cacheMu.Lock()
	transport, ok := clientCache[cacheKey]
	if !ok {
		transport = &pooledTransport{transport: buildTransport(config)}
		if len(cacheOrder) >= maxCachedClients {
			delete(clientCache, cacheOrder[0])
			cacheOrder = cacheOrder[1:]
		}
		clientCache[cacheKey] = transport
		cacheOrder = append(cacheOrder, cacheKey)
	}
	cacheMu.Unlock()
	return newClientWithTransport(config, transport)
}

// SetCachingEnabled 控制是否启用客户端缓存
// 注意：修改此设置不影响已缓存的客户端
func SetCachingEnabled(enabled bool) {
	cachingEnabled.Store(enabled)
}

// ClearCache 清空客户端缓存
// 用于测试或需要强制重建客户端的场景
func ClearCache() {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	clear(clientCache)
	cacheOrder = nil
}

// GetCacheStats 获取缓存统计信息（用于监控和调试）
func GetCacheStats() map[string]int {
	cacheMu.Lock()
	count := len(clientCache)
	cacheMu.Unlock()
	return map[string]int{
		"cached_clients": count,
		"enabled":        boolToInt(cachingEnabled.Load()),
	}
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Default 获取默认的 HTTP 客户端（单例模式）
//
// 首次调用时会创建一个使用默认配置的客户端，后续调用返回同一个实例
func Default() *Client {
	defaultMu.Lock()
	defer defaultMu.Unlock()
	if defaultClient == nil {
		defaultClient = NewClient(nil)
	}
	return defaultClient
}

// SetDefault 设置默认的 HTTP 客户端
func SetDefault(client *Client) {
	defaultMu.Lock()
	defaultClient = client
	defaultMu.Unlock()
}

// ResetDefault 重置默认客户端，下次调用 Default() 时会创建新的默认客户端
func ResetDefault() {
	SetDefault(nil)
}
