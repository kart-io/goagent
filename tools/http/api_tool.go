package http

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/go-resty/resty/v2"

	shared "github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
	"github.com/kart-io/goagent/tools/toolargs"
	"github.com/kart-io/goagent/utils/httpclient"
)

// Response size and redirect caps are anti-abuse caps rather than policy
// limits: the URL and so the response come from the model, and an unbounded
// body or redirect chain lets one call exhaust memory or loop forever. For
// that reason 0 means the default here, not "unlimited".
//
// Unlimited passed to WithMaxResponseBytes or WithMaxRedirects removes that cap.
const Unlimited = -1

type apiLimits struct{ responseBytes, redirects int }

// resolve 把 0 换成默认值、Unlimited 换成 0（resty 与本包都以 0 表示不限），其他负数报错。
func (l apiLimits) resolve() (apiLimits, error) {
	pick := func(v, def int) (int, error) {
		switch {
		case v == 0:
			return def, nil
		case v == Unlimited:
			return 0, nil
		case v < 0:
			return 0, agentErrors.New(agentErrors.KindInvalidConfig, "api tool response size and redirect caps must be positive, 0 or Unlimited")
		}
		return v, nil
	}
	var err1, err2 error
	l.responseBytes, err1 = pick(l.responseBytes, shared.DefaultAPIToolMaxResponseBytes)
	l.redirects, err2 = pick(l.redirects, shared.DefaultAPIToolMaxRedirects)
	return l, errors.Join(err1, err2)
}

// APITool HTTP API 调用工具
//
// 提供通用的 HTTP 请求能力，使用统一的 HTTP 客户端管理器。
// 配置 baseURL 时只允许访问该 scheme 与主机（含重定向），默认请求头里的凭据不会发往其他主机；
// 未配置 baseURL 时请求可能发往模型指定的任意主机，默认请求头只允许 User-Agent、Accept、Accept-Language
// 与 Accept-Encoding，配置其他默认头或 baseURL 不是带主机的 http(s) 绝对 URL 时每次调用都返回配置错误；
// 未配置 baseURL 时默认拒绝连接非公网地址（回环、私网、链路本地与云平台内部地址），按实际拨号的 IP 判断，
// 且不经环境变量中的 HTTP 代理直连，传输层装不上这项检查（如设置了 DialTLSContext）时每次调用返回配置错误；
// 需要访问内网时用 APIToolBuilder.WithPrivateNetwork。
type APITool struct {
	*tools.BaseTool
	client  *httpclient.Client
	baseURL string            // 基础 URL（可选）
	base    *url.URL          // 解析后的基础 URL，nil 表示不限主机
	headers map[string]string // 默认请求头
	// invalid 非空时每次调用都返回它：Build 无法返回错误，配置非法时拒绝执行而不是静默放宽限制。
	invalid error
}

// NewAPITool 创建 API 工具
//
// Parameters:
//   - baseURL: 基础 URL（可选，为空则每次请求需要提供完整 URL）；非空时须为带主机的 http(s) 绝对 URL
//   - timeout: 请求超时时间
//   - headers: 默认请求头；baseURL 为空时只允许 User-Agent、Accept、Accept-Language 与 Accept-Encoding
func NewAPITool(baseURL string, timeout time.Duration, headers map[string]string) *APITool {
	return newAPITool(baseURL, timeout, headers, false, apiLimits{})
}

func newAPITool(baseURL string, timeout time.Duration, headers map[string]string, privateNetwork bool, limits apiLimits) *APITool {
	limits, invalid := limits.resolve()
	if timeout == 0 {
		timeout = 30 * time.Second
	}

	if headers == nil {
		headers = make(map[string]string)
	}

	// 创建 HTTP 客户端配置
	config := &httpclient.Config{
		Timeout: timeout,
		BaseURL: baseURL,
		Headers: headers,
	}

	// 创建 HTTP 客户端
	client := httpclient.NewClient(config)
	client.Resty().SetResponseBodyLimit(limits.responseBytes)
	// 工具实例由多个会话与主体共用，保存 Cookie 会把一方的登录态带进另一方的请求。
	client.Resty().SetCookieJar(nil)

	base, baseErr := parseBaseURL(baseURL)
	var headerErr error
	if baseURL == "" {
		headerErr = checkPlainDefaultHeaders(headers)
	}
	tool := &APITool{
		client:  client,
		baseURL: baseURL,
		base:    base,
		headers: headers,
		invalid: errors.Join(invalid, baseErr, headerErr),
	}
	client.Resty().SetRedirectPolicy(resty.RedirectPolicyFunc(func(req *http.Request, via []*http.Request) error {
		if limits.redirects > 0 && len(via) >= limits.redirects {
			return agentErrors.Newf(agentErrors.KindInvalidInput, "stopped after %d redirects", limits.redirects)
		}
		if base != nil && !sameOrigin(req.URL, base) {
			return agentErrors.Newf(agentErrors.KindInvalidInput, "redirect to a host other than base URL is not allowed")
		}
		return nil
	}))
	if base == nil && !privateNetwork {
		rt, err := restrictToPublic(client.Resty().GetClient().Transport)
		if err != nil {
			tool.invalid = errors.Join(tool.invalid, err)
		} else {
			client.Resty().SetTransport(rt)
		}
	}

	tool.BaseTool = tools.NewBaseTool(
		shared.ToolAPI,
		shared.DescAPI,
		`{
			"type": "object",
			"properties": {
				"method": {
					"type": "string",
					"enum": ["GET", "POST", "PUT", "DELETE", "PATCH"],
					"description": "HTTP method (default: GET)"
				},
				"url": {
					"type": "string",
					"description": "Request URL (can be relative if base URL is configured)"
				},
				"headers": {
					"type": "object",
					"additionalProperties": {"type": "string"},
					"description": "Request headers (optional)"
				},
				"body": {
					"type": "object",
					"description": "Request body (for POST, PUT, PATCH)"
				},
				"timeout": {
					"type": "integer",
					"description": "Request timeout in seconds (optional)"
				}
			},
			"required": ["url"]
		}`,
		tool.run,
	)
	// 响应内容来自外部站点，标为不可信，之后的非只读调用需要审批。
	tool.WithMetadata(interfaces.ToolMetadata{UntrustedOutput: true})

	return tool
}

// DurableCallPolicy implements tools.DurableCallPolicyProvider. Methods other
// than GET and HEAD may change the remote system, so such a call runs at most
// once: after a crash it is not rerun but reported to the host for
// reconciliation. GET and HEAD calls keep the Dispatcher default and rerun.
func (a *APITool) DurableCallPolicy(args map[string]any) (durable.OperationPolicy, bool) {
	method, _ := args[shared.FieldMethod].(string)
	switch strings.ToUpper(method) {
	case "", shared.MethodGet, http.MethodHead:
		return durable.OperationPolicy{}, false
	}
	return durable.OperationPolicy{MaxAttempts: 1}, true
}

// run 执行 HTTP 请求
func (a *APITool) run(ctx context.Context, input *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
	resp := tools.NewToolErrorResponse(a.Name())
	if a.invalid != nil {
		return nil, a.invalid
	}

	// 解析参数
	method, _ := input.Args[shared.FieldMethod].(string)
	if method == "" {
		method = shared.MethodGet
	}

	urlStr, ok := input.Args[shared.FieldURL].(string)
	if !ok || urlStr == "" {
		return resp.ValidationError("url is required and must be a non-empty string", "field", "url")
	}

	// 配置了 baseURL 时，绝对 URL 必须与之同源
	if a.base != nil {
		u, err := url.Parse(urlStr)
		if err != nil {
			return resp.ValidationError("invalid url", "field", "url")
		}
		if (u.Scheme != "" || u.Host != "") && !sameOrigin(u, a.base) {
			return resp.ValidationError("url must stay on the configured base URL host", "field", "url")
		}
	}

	// 解析请求头
	headers := make(map[string]string)
	switch h := input.Args[shared.FieldHeaders].(type) {
	case nil:
	case map[string]string:
		maps.Copy(headers, h)
	case map[string]interface{}:
		for k, v := range h {
			s, ok := v.(string)
			if !ok {
				return resp.ValidationError(fmt.Sprintf("header %s must be a string", k), "field", shared.FieldHeaders)
			}
			headers[k] = s
		}
	default:
		return resp.ValidationError("headers must be an object", "field", shared.FieldHeaders)
	}

	// Host 决定反向代理后的虚拟主机，放行会让请求（连同默认凭据）落到 baseURL 以外的站点。
	for k := range headers {
		if strings.EqualFold(k, "Host") {
			return resp.ValidationError("the Host header cannot be set; it always follows the url", "field", shared.FieldHeaders)
		}
	}

	// 解析请求体
	var body interface{}
	if b, ok := input.Args[shared.FieldBody]; ok {
		body = b
	}

	// 解析超时并应用到 context
	// 超过 time.Duration 上限的值换算会溢出为负，此时只受工具自身超时约束。
	if timeoutSec, ok := toolargs.Float64(input.Args[shared.FieldTimeout]); ok && timeoutSec > 0 && timeoutSec < math.MaxInt64/float64(time.Second) {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(timeoutSec*float64(time.Second)))
		defer cancel()
	}

	// 创建请求
	req := a.client.R().
		SetContext(ctx).
		SetHeaders(headers)

	// 有请求体且模型未指定类型时按 JSON 发送
	if body != nil {
		req.SetBody(body)
		contentType := req.Header.Get(shared.HeaderContentType)
		if contentType == "" {
			req.SetHeader(shared.HeaderContentType, shared.ContentTypeJSON)
		} else if _, object := body.(map[string]any); object && !resty.IsJSONType(contentType) {
			return resp.ValidationError(fmt.Sprintf("an object body is sent as JSON, Content-Type %q does not match", contentType), "field", shared.FieldHeaders)
		}
	}

	// 执行请求
	// wallclock: 测量外部 HTTP 请求真实墙钟耗时。
	startTime := time.Now()
	var httpResp *resty.Response
	var err error

	switch method {
	case shared.MethodGet:
		httpResp, err = req.Get(urlStr)
	case shared.MethodPost:
		httpResp, err = req.Post(urlStr)
	case shared.MethodPut:
		httpResp, err = req.Put(urlStr)
	case shared.MethodDelete:
		httpResp, err = req.Delete(urlStr)
	case shared.MethodPatch:
		httpResp, err = req.Patch(urlStr)
	default:
		return resp.ValidationError(fmt.Sprintf("unsupported HTTP method: %s", method), shared.FieldMethod, method)
	}

	duration := time.Since(startTime) // wallclock: 测量外部 HTTP 请求真实墙钟耗时。

	if err != nil {
		// 网络错误，完全失败；错误文本含完整请求 URL，先脱敏
		err = agentErrors.RedactURLError(err)
		return resp.ExecutionError(fmt.Sprintf("http request failed: %v", err), nil, err)
	}

	// 尝试解析 JSON
	respBody := httpResp.Body()
	jsonBody, err := toolargs.ParseValue(respBody)
	if err != nil {
		// 不是 JSON，返回原始文本
		jsonBody = string(respBody)
	}

	// 构建结果
	result := map[string]interface{}{
		shared.FieldStatusCode: httpResp.StatusCode(),
		shared.FieldStatus:     httpResp.Status(),
		shared.FieldHeaders:    allowedHeaders(httpResp.Header()),
		shared.FieldBody:       jsonBody,
		shared.FieldDuration:   duration.String(),
	}

	success := httpResp.IsSuccess()

	if !success {
		// HTTP 请求失败但有响应，返回部分结果
		return resp.ExecutionError(fmt.Sprintf("HTTP request failed with status %d", httpResp.StatusCode()), result,
			agentErrors.New(agentErrors.KindInternal, "HTTP request failed with non-2xx status"))
	}

	return resp.Success(result, map[string]interface{}{
		shared.FieldMethod: method,
		shared.FieldURL:    urlStr,
	})
}

// siteLocalIPv6 是已弃用的站点本地段，IsPrivate 不包含它，但仍可能在内网使用。
var siteLocalIPv6 = netip.MustParsePrefix("fec0::/10")

// reservedIPv4 是 IsGlobalUnicast 放行但不属于公网的 IPv4 段：运营商级 NAT（部分云厂商的元数据服务位于其中，
// 如 100.100.100.200）、IETF 协议分配、基准测试与保留段，以及 Azure 平台通道 168.63.129.16（虽是公网地址，只在虚拟机内可达）。
var reservedIPv4 = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("168.63.129.16/32"),
}

// responseHeaders 是交给模型的响应头白名单，Set-Cookie 等可能携带凭据或内部信息的头不返回。
var responseHeaders = []string{
	"Cache-Control", "Content-Disposition", "Content-Encoding", "Content-Language", "Content-Length",
	"Content-Type", "Date", "Etag", "Expires", "Last-Modified", "Link", "Location", "Retry-After",
}

func allowedHeaders(h http.Header) http.Header {
	out := make(http.Header)
	for _, name := range responseHeaders {
		if v := h.Values(name); len(v) > 0 {
			out[name] = slices.Clone(v)
		}
	}
	return out
}

// embeddedIPv4 是把 IPv4 地址嵌入 IPv6 的转换前缀（NAT64、6to4），offset 是 IPv4 所在的字节位置；
// 经过这些网关仍会到达内嵌的 IPv4，须按内嵌地址判断。
var embeddedIPv4 = []struct {
	prefix netip.Prefix
	offset int
}{
	{netip.MustParsePrefix("64:ff9b::/96"), 12},
	{netip.MustParsePrefix("2002::/16"), 2},
}

// opaqueIPv6 是目标无法从地址判断的转换前缀：本地 NAT64 与 Teredo。
var opaqueIPv6 = []netip.Prefix{netip.MustParsePrefix("64:ff9b:1::/48"), netip.MustParsePrefix("2001::/32")}

func publicAddress(addr netip.Addr) bool {
	addr = addr.Unmap().WithZone("")
	for _, p := range opaqueIPv6 {
		if p.Contains(addr) {
			return false
		}
	}
	for _, e := range embeddedIPv4 {
		if e.prefix.Contains(addr) {
			b := addr.As16()
			addr = netip.AddrFrom4([4]byte(b[e.offset : e.offset+4]))
			break
		}
	}
	return addr.IsGlobalUnicast() && !addr.IsPrivate() && !siteLocalIPv6.Contains(addr) && !slices.ContainsFunc(reservedIPv4, func(p netip.Prefix) bool { return p.Contains(addr) })
}

// rejectNonPublic 在建立连接前检查实际拨号的 IP，域名解析到内网同样拒绝。
func rejectNonPublic(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	if addr, err := netip.ParseAddr(host); err != nil || !publicAddress(addr) {
		return agentErrors.Newf(agentErrors.KindInvalidInput, "connection to non-public address %s is not allowed", host)
	}
	return nil
}

// restrictToPublic 返回只拨号公网地址、不经代理的传输层副本。拨号检查装不上时返回错误而不是原样放行：
// 非 *http.Transport 的拨号不受控制，DialTLSContext/DialTLS 会让 HTTPS 连接绕过 DialContext。
func restrictToPublic(rt http.RoundTripper) (http.RoundTripper, error) {
	transport, _ := rt.(*http.Transport)
	if transport == nil || transport.DialTLSContext != nil || transport.DialTLS != nil { //nolint:staticcheck // DialTLS 已弃用但仍生效，必须一并拒绝
		return nil, agentErrors.New(agentErrors.KindInvalidConfig, "api tool without base URL needs a plain *http.Transport without custom TLS dialing to block non-public addresses")
	}
	transport = transport.Clone()
	// 代理会让拨号目标变成代理地址，绕开检查，因此直连。
	transport.Proxy = nil
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, Control: rejectNonPublic}
	transport.DialContext = dialer.DialContext
	return transport, nil
}

// parseBaseURL 解析非空的 baseURL；解析失败时不能当作未配置，否则默认请求头会随模型给的 URL 发往任意主机。
// 错误不带原值：baseURL 可能含 userinfo 凭据。
func parseBaseURL(baseURL string) (*url.URL, error) {
	if baseURL == "" {
		return nil, nil
	}
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, agentErrors.New(agentErrors.KindInvalidConfig, "api tool base URL must be an absolute http or https URL with a host")
	}
	return u, nil
}

// plainDefaultHeaders 是未配置 baseURL 时允许的默认请求头：请求可能发往模型指定的任意主机，这些头不携带凭据。
var plainDefaultHeaders = map[string]bool{"User-Agent": true, "Accept": true, "Accept-Language": true, "Accept-Encoding": true}

func checkPlainDefaultHeaders(headers map[string]string) error {
	for _, k := range slices.Sorted(maps.Keys(headers)) {
		if !plainDefaultHeaders[http.CanonicalHeaderKey(k)] {
			return agentErrors.Newf(agentErrors.KindInvalidConfig, "api tool without a base URL may only set default headers User-Agent, Accept, Accept-Language and Accept-Encoding, got %q", k)
		}
	}
	return nil
}

func sameOrigin(u, base *url.URL) bool {
	return u.Scheme == base.Scheme && strings.EqualFold(u.Host, base.Host)
}

// Get 执行 GET 请求的便捷方法
func (a *APITool) Get(ctx context.Context, url string, headers map[string]string) (*interfaces.ToolOutput, error) {
	return a.Invoke(ctx, &interfaces.ToolInput{
		Args: map[string]interface{}{
			shared.FieldMethod:  shared.MethodGet,
			shared.FieldURL:     url,
			shared.FieldHeaders: headers,
		},
	})
}

// Post 执行 POST 请求的便捷方法
func (a *APITool) Post(ctx context.Context, url string, body interface{}, headers map[string]string) (*interfaces.ToolOutput, error) {
	return a.Invoke(ctx, &interfaces.ToolInput{
		Args: map[string]interface{}{
			shared.FieldMethod:  shared.MethodPost,
			shared.FieldURL:     url,
			shared.FieldBody:    body,
			shared.FieldHeaders: headers,
		},
	})
}

// Put 执行 PUT 请求的便捷方法
func (a *APITool) Put(ctx context.Context, url string, body interface{}, headers map[string]string) (*interfaces.ToolOutput, error) {
	return a.Invoke(ctx, &interfaces.ToolInput{
		Args: map[string]interface{}{
			shared.FieldMethod:  shared.MethodPut,
			shared.FieldURL:     url,
			shared.FieldBody:    body,
			shared.FieldHeaders: headers,
		},
	})
}

// Delete 执行 DELETE 请求的便捷方法
func (a *APITool) Delete(ctx context.Context, url string, headers map[string]string) (*interfaces.ToolOutput, error) {
	return a.Invoke(ctx, &interfaces.ToolInput{
		Args: map[string]interface{}{
			shared.FieldMethod:  shared.MethodDelete,
			shared.FieldURL:     url,
			shared.FieldHeaders: headers,
		},
	})
}

// Patch 执行 PATCH 请求的便捷方法
func (a *APITool) Patch(ctx context.Context, url string, body interface{}, headers map[string]string) (*interfaces.ToolOutput, error) {
	return a.Invoke(ctx, &interfaces.ToolInput{
		Args: map[string]interface{}{
			shared.FieldMethod:  shared.MethodPatch,
			shared.FieldURL:     url,
			shared.FieldBody:    body,
			shared.FieldHeaders: headers,
		},
	})
}

// APIToolBuilder API 工具构建器
type APIToolBuilder struct {
	baseURL        string
	timeout        time.Duration
	headers        map[string]string
	privateNetwork bool
	limits         apiLimits
}

// NewAPIToolBuilder 创建 API 工具构建器
func NewAPIToolBuilder() *APIToolBuilder {
	return &APIToolBuilder{
		headers: make(map[string]string),
		timeout: 30 * time.Second,
	}
}

// WithBaseURL 设置基础 URL
func (b *APIToolBuilder) WithBaseURL(baseURL string) *APIToolBuilder {
	b.baseURL = baseURL
	return b
}

// WithTimeout 设置超时
func (b *APIToolBuilder) WithTimeout(timeout time.Duration) *APIToolBuilder {
	b.timeout = timeout
	return b
}

// WithHeader 添加默认请求头。工具不保存响应的 Cookie，需要时用 WithHeader("Cookie", …) 设置
func (b *APIToolBuilder) WithHeader(key, value string) *APIToolBuilder {
	b.headers[key] = value
	return b
}

// WithHeaders 批量添加默认请求头
func (b *APIToolBuilder) WithHeaders(headers map[string]string) *APIToolBuilder {
	for k, v := range headers {
		b.headers[k] = v
	}
	return b
}

// WithAuth 设置认证头
func (b *APIToolBuilder) WithAuth(token string) *APIToolBuilder {
	b.headers[shared.HeaderAuthorization] = shared.Bearer + " " + token
	return b
}

// WithPrivateNetwork 允许未配置 baseURL 的工具连接内网、回环与云平台内部地址，并沿用环境变量中的 HTTP 代理。
// 模型可借此访问宿主网络内的任意服务，仅在模型输入可信或有其他出口限制时使用。
func (b *APIToolBuilder) WithPrivateNetwork() *APIToolBuilder {
	b.privateNetwork = true
	return b
}

// WithMaxResponseBytes caps the response body; 0 means
// constants.DefaultAPIToolMaxResponseBytes and Unlimited removes the cap. Other negative values
// make every call fail with an invalid-config error.
func (b *APIToolBuilder) WithMaxResponseBytes(n int) *APIToolBuilder {
	b.limits.responseBytes = n
	return b
}

// WithMaxRedirects caps followed redirects; 0 means constants.DefaultAPIToolMaxRedirects and
// Unlimited removes the cap. Other negative values make every call fail with
// an invalid-config error.
func (b *APIToolBuilder) WithMaxRedirects(n int) *APIToolBuilder {
	b.limits.redirects = n
	return b
}

// Build 构建工具
func (b *APIToolBuilder) Build() *APITool {
	return newAPITool(b.baseURL, b.timeout, b.headers, b.privateNetwork, b.limits)
}
