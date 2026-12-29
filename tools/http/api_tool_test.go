package http

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools/toolargs"
)

// TestNewAPITool tests API tool creation
func TestNewAPITool(t *testing.T) {
	tests := []struct {
		name     string
		baseURL  string
		timeout  time.Duration
		headers  map[string]string
		expected struct {
			timeout time.Duration
			headers int
		}
	}{
		{
			name:    "Default timeout",
			baseURL: "https://api.example.com",
			timeout: 0,
			headers: nil,
			expected: struct {
				timeout time.Duration
				headers int
			}{timeout: 30 * time.Second, headers: 0},
		},
		{
			name:    "Custom timeout and headers",
			baseURL: "https://api.example.com",
			timeout: 10 * time.Second,
			headers: map[string]string{"X-Custom": "value"},
			expected: struct {
				timeout time.Duration
				headers int
			}{timeout: 10 * time.Second, headers: 1},
		},
		{
			name:    "Empty baseURL",
			baseURL: "",
			timeout: 5 * time.Second,
			headers: map[string]string{},
			expected: struct {
				timeout time.Duration
				headers int
			}{timeout: 5 * time.Second, headers: 0},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tool := NewAPITool(tt.baseURL, tt.timeout, tt.headers)

			assert.NotNil(t, tool)
			assert.Equal(t, "api", tool.Name())
			assert.Contains(t, tool.Description(), "HTTP API")
			assert.Equal(t, tt.baseURL, tool.baseURL)
			assert.Equal(t, tt.expected.timeout, tool.client.Config().Timeout)
			assert.Len(t, tool.headers, tt.expected.headers)
		})
	}
}

// TestAPITool_GET tests GET requests
func TestAPITool_GET(t *testing.T) {
	// Create mock server
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "GET", r.Method)
		assert.Equal(t, "/test", r.URL.Path)

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"message":"success","data":{"id":123}}`))
	}))
	defer server.Close()

	tool := NewAPITool(server.URL, 5*time.Second, nil)
	ctx := context.Background()

	output, err := tool.Invoke(ctx, &interfaces.ToolInput{
		Args: map[string]interface{}{
			"method": "GET",
			"url":    "/test",
		},
	})

	require.NoError(t, err)
	assert.True(t, output.Success)

	result, ok := output.Result.(map[string]interface{})
	require.True(t, ok)

	assert.Equal(t, 200, result["status_code"])
	assert.NotNil(t, result["body"])
	assert.NotNil(t, result["duration"])

	// Check JSON body parsing
	body, ok := result["body"].(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, "success", body["message"])
}

// TestAPITool_POST tests POST requests
func TestAPITool_POST(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "POST", r.Method)
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))

		var body map[string]interface{}
		err := json.Decode(r.Body, &body)
		require.NoError(t, err)
		assert.Equal(t, "test data", body["data"])

		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":456,"status":"created"}`))
	}))
	defer server.Close()

	tool := NewAPITool(server.URL, 5*time.Second, nil)
	ctx := context.Background()

	output, err := tool.Invoke(ctx, &interfaces.ToolInput{
		Args: map[string]interface{}{
			"method": "POST",
			"url":    "/create",
			"body": map[string]interface{}{
				"data": "test data",
			},
		},
	})

	require.NoError(t, err)
	assert.True(t, output.Success)

	result, ok := output.Result.(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, 201, result["status_code"])
}

// TestAPITool_PUT tests PUT requests
func TestAPITool_PUT(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "PUT", r.Method)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"updated":true}`))
	}))
	defer server.Close()

	tool := NewAPITool(server.URL, 5*time.Second, nil)
	ctx := context.Background()

	output, err := tool.Invoke(ctx, &interfaces.ToolInput{
		Args: map[string]interface{}{
			"method": "PUT",
			"url":    "/update",
			"body":   map[string]interface{}{"name": "updated"},
		},
	})

	require.NoError(t, err)
	assert.True(t, output.Success)
}

// TestAPITool_DELETE tests DELETE requests
func TestAPITool_DELETE(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "DELETE", r.Method)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	tool := NewAPITool(server.URL, 5*time.Second, nil)
	ctx := context.Background()

	output, err := tool.Invoke(ctx, &interfaces.ToolInput{
		Args: map[string]interface{}{
			"method": "DELETE",
			"url":    "/delete/123",
		},
	})

	require.NoError(t, err)
	assert.True(t, output.Success)
}

// TestAPITool_PATCH tests PATCH requests
func TestAPITool_PATCH(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "PATCH", r.Method)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"patched":true}`))
	}))
	defer server.Close()

	tool := NewAPITool(server.URL, 5*time.Second, nil)
	ctx := context.Background()

	output, err := tool.Invoke(ctx, &interfaces.ToolInput{
		Args: map[string]interface{}{
			"method": "PATCH",
			"url":    "/patch",
			"body":   map[string]interface{}{"field": "value"},
		},
	})

	require.NoError(t, err)
	assert.True(t, output.Success)
}

// TestAPITool_CustomHeaders tests custom headers
func TestAPITool_CustomHeaders(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "custom-value", r.Header.Get("X-Custom-Header"))
		assert.Equal(t, "Bearer token123", r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()

	// Create tool with default headers
	defaultHeaders := map[string]string{
		"X-Custom-Header": "custom-value",
	}
	tool := NewAPITool(server.URL, 5*time.Second, defaultHeaders)
	ctx := context.Background()

	output, err := tool.Invoke(ctx, &interfaces.ToolInput{
		Args: map[string]interface{}{
			"method": "GET",
			"url":    "/test",
			"headers": map[string]interface{}{
				"Authorization": "Bearer token123",
			},
		},
	})

	require.NoError(t, err)
	assert.True(t, output.Success)
}

// TestAPITool_Non2xxStatus tests non-2xx status codes
func TestAPITool_Non2xxStatus(t *testing.T) {
	tests := []struct {
		name       string
		statusCode int
	}{
		{"Bad Request", http.StatusBadRequest},
		{"Unauthorized", http.StatusUnauthorized},
		{"Not Found", http.StatusNotFound},
		{"Internal Server Error", http.StatusInternalServerError},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.statusCode)
				_, _ = w.Write([]byte(`{"error":"something went wrong"}`))
			}))
			defer server.Close()

			tool := NewAPITool(server.URL, 5*time.Second, nil)
			ctx := context.Background()

			output, err := tool.Invoke(ctx, &interfaces.ToolInput{
				Args: map[string]interface{}{
					"url": "/test",
				},
			})

			require.Error(t, err)
			assert.False(t, output.Success)
			assert.Contains(t, output.Error, "failed with status")

			result, ok := output.Result.(map[string]interface{})
			require.True(t, ok)
			assert.Equal(t, tt.statusCode, result["status_code"])
		})
	}
}

// TestAPITool_NonJSONResponse tests non-JSON responses
func TestAPITool_NonJSONResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("Plain text response"))
	}))
	defer server.Close()

	tool := NewAPITool(server.URL, 5*time.Second, nil)
	ctx := context.Background()

	output, err := tool.Invoke(ctx, &interfaces.ToolInput{
		Args: map[string]interface{}{
			"url": "/text",
		},
	})

	require.NoError(t, err)
	assert.True(t, output.Success)

	result, ok := output.Result.(map[string]interface{})
	require.True(t, ok)

	// Should be returned as string
	body, ok := result["body"].(string)
	require.True(t, ok)
	assert.Equal(t, "Plain text response", body)
}

// TestAPITool_Timeout tests request timeout
func TestAPITool_Timeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	tool := NewAPITool(server.URL, 100*time.Millisecond, nil)
	ctx := context.Background()

	output, err := tool.Invoke(ctx, &interfaces.ToolInput{
		Args: map[string]interface{}{
			"url": "/slow",
		},
	})

	require.Error(t, err)
	assert.False(t, output.Success)
	assert.Contains(t, output.Error, "http request failed")
}

// TestAPITool_CustomTimeout tests per-request timeout
func TestAPITool_CustomTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(500 * time.Millisecond) // Sleep longer than timeout
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()

	tool := NewAPITool(server.URL, 10*time.Second, nil)
	ctx := context.Background()

	output, err := tool.Invoke(ctx, &interfaces.ToolInput{
		Args: map[string]interface{}{
			"url":     "/test",
			"timeout": 0.1, // 100ms - much shorter than server response time
		},
	})

	require.Error(t, err)
	assert.False(t, output.Success)
	assert.Contains(t, output.Error, "context deadline exceeded")
}

// TestAPITool_ErrorCases tests error handling
func TestAPITool_ErrorCases(t *testing.T) {
	tool := NewAPITool("", 5*time.Second, nil)
	ctx := context.Background()

	tests := []struct {
		name           string
		args           map[string]interface{}
		expectedErrMsg string
	}{
		{
			name:           "Missing URL",
			args:           map[string]interface{}{},
			expectedErrMsg: "url is required",
		},
		{
			name: "Empty URL",
			args: map[string]interface{}{
				"url": "",
			},
			expectedErrMsg: "url is required",
		},
		{
			name: "Invalid URL type",
			args: map[string]interface{}{
				"url": 123,
			},
			expectedErrMsg: "url is required",
		},
		{
			name: "Invalid URL",
			args: map[string]interface{}{
				"url": "://invalid-url",
			},
			expectedErrMsg: "http request failed",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			output, err := tool.Invoke(ctx, &interfaces.ToolInput{
				Args: tt.args,
			})

			require.Error(t, err)
			assert.False(t, output.Success)
			assert.Contains(t, output.Error, tt.expectedErrMsg)
		})
	}
}

// TestAPITool_ConvenienceMethods tests convenience methods
func TestAPITool_ConvenienceMethods(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()

	tool := NewAPITool(server.URL, 5*time.Second, nil)
	ctx := context.Background()

	t.Run("Get method", func(t *testing.T) {
		output, err := tool.Get(ctx, "/test", nil)
		require.NoError(t, err)
		assert.True(t, output.Success)
	})

	t.Run("Post method", func(t *testing.T) {
		output, err := tool.Post(ctx, "/test", map[string]interface{}{"data": "value"}, nil)
		require.NoError(t, err)
		assert.True(t, output.Success)
	})

	t.Run("Put method", func(t *testing.T) {
		output, err := tool.Put(ctx, "/test", map[string]interface{}{"data": "value"}, nil)
		require.NoError(t, err)
		assert.True(t, output.Success)
	})

	t.Run("Delete method", func(t *testing.T) {
		output, err := tool.Delete(ctx, "/test", nil)
		require.NoError(t, err)
		assert.True(t, output.Success)
	})

	t.Run("Patch method", func(t *testing.T) {
		output, err := tool.Patch(ctx, "/test", map[string]interface{}{"data": "value"}, nil)
		require.NoError(t, err)
		assert.True(t, output.Success)
	})
}

// 配置了 baseURL 时只能访问该主机：跨主机的绝对 URL 与重定向会把默认请求头（含凭据）带给第三方。
func TestAPITool_BaseURLRestrictsHost(t *testing.T) {
	var otherHits int
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		otherHits++
		_, _ = w.Write([]byte(`{"leaked":true}`))
	}))
	defer other.Close()
	base := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, other.URL+"/steal", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer base.Close()

	tool := NewAPITool(base.URL, 5*time.Second, map[string]string{"X-Api-Key": "secret"})
	ctx := context.Background()
	invoke := func(url string) (*interfaces.ToolOutput, error) {
		return tool.Invoke(ctx, &interfaces.ToolInput{Args: map[string]interface{}{"url": url}})
	}

	output, err := invoke("/relative")
	require.NoError(t, err)
	assert.True(t, output.Success)
	output, err = invoke(base.URL + "/absolute-same-host")
	require.NoError(t, err)
	assert.True(t, output.Success)

	for _, url := range []string{other.URL + "/steal", "//" + strings.TrimPrefix(other.URL, "http://") + "/steal", "/redirect"} {
		_, err := invoke(url)
		assert.Error(t, err, url)
	}
	assert.Zero(t, otherHits)
}

// 响应体超过上限时报错，不把无界内容读进内存。
func TestAPITool_ResponseBodyLimited(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(make([]byte, constants.DefaultAPIToolMaxResponseBytes+1))
	}))
	defer server.Close()

	output, err := NewAPIToolBuilder().WithPrivateNetwork().Build().Invoke(context.Background(), &interfaces.ToolInput{Args: map[string]interface{}{"url": server.URL}})
	require.Error(t, err)
	assert.False(t, output.Success)
}

// TestAPIToolBuilder tests API tool builder
func TestAPIToolBuilder(t *testing.T) {
	builder := NewAPIToolBuilder().
		WithBaseURL("https://api.example.com").
		WithTimeout(10*time.Second).
		WithHeader("X-Custom", "value").
		WithHeaders(map[string]string{"X-Another": "value2"}).
		WithAuth("token123")

	tool := builder.Build()

	assert.NotNil(t, tool)
	assert.Equal(t, "https://api.example.com", tool.baseURL)
	assert.Equal(t, 10*time.Second, tool.client.Config().Timeout)
	assert.Len(t, tool.headers, 3)
	assert.Equal(t, "value", tool.headers["X-Custom"])
	assert.Equal(t, "value2", tool.headers["X-Another"])
	assert.Equal(t, "Bearer token123", tool.headers["Authorization"])
}

// TestAPIToolBuilder_Defaults tests builder defaults
func TestAPIToolBuilder_Defaults(t *testing.T) {
	builder := NewAPIToolBuilder()
	tool := builder.Build()

	assert.NotNil(t, tool)
	assert.Equal(t, "", tool.baseURL)
	assert.Equal(t, 30*time.Second, tool.client.Config().Timeout)
	assert.Len(t, tool.headers, 0)
}

// BenchmarkAPITool_GET benchmarks GET requests
func BenchmarkAPITool_GET(b *testing.B) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()

	tool := NewAPITool(server.URL, 5*time.Second, nil)
	ctx := context.Background()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = tool.Get(ctx, "/test", nil)
	}
}

// BenchmarkAPITool_POST benchmarks POST requests
func BenchmarkAPITool_POST(b *testing.B) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()

	tool := NewAPITool(server.URL, 5*time.Second, nil)
	ctx := context.Background()
	body := map[string]interface{}{"data": "test"}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = tool.Post(ctx, "/test", body, nil)
	}
}

// 传输错误文本含完整请求 URL，query 中的凭据不得进入返回错误与 ToolOutput.Error。
func TestAPITool_TransportErrorRedactsURL(t *testing.T) {
	output, err := NewAPITool("", time.Second, nil).Invoke(context.Background(), &interfaces.ToolInput{
		Args: map[string]interface{}{"url": "http://u:pw@127.0.0.1:1/v1?token=SECRET"},
	})
	require.Error(t, err)
	for _, s := range []string{err.Error(), output.Error} {
		assert.NotContains(t, s, "SECRET")
		assert.NotContains(t, s, "pw")
		assert.Contains(t, s, "http://127.0.0.1:1/v1")
	}
}

// 未配置 baseURL 时默认拒绝连接内网、回环与云元数据地址，按实际拨号的 IP 判断，域名解析到内网同样拒绝。
func TestAPITool_BlocksPrivateNetworkWithoutBaseURL(t *testing.T) {
	var hits int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()
	invoke := func(tool *APITool, url string) (*interfaces.ToolOutput, error) {
		return tool.Invoke(context.Background(), &interfaces.ToolInput{Args: map[string]interface{}{"url": url}})
	}

	port := server.URL[strings.LastIndex(server.URL, ":"):]
	for _, url := range []string{server.URL, "http://localhost" + port, "http://[::1]" + port, "http://169.254.169.254/latest/meta-data/", "http://100.100.100.200/"} {
		_, err := invoke(NewAPITool("", time.Second, nil), url)
		assert.Error(t, err, url)
	}
	assert.Zero(t, hits)

	output, err := invoke(NewAPIToolBuilder().WithPrivateNetwork().Build(), server.URL)
	require.NoError(t, err)
	assert.True(t, output.Success)
	// 配置了 baseURL 时宿主已指定目标主机，内网 baseURL 照常可用。
	output, err = invoke(NewAPITool(server.URL, time.Second, nil), "/x")
	require.NoError(t, err)
	assert.True(t, output.Success)
}

func TestPublicAddress(t *testing.T) {
	for addr, want := range map[string]bool{
		"8.8.8.8": true, "2606:4700::1111": true,
		"127.0.0.1": false, "10.1.2.3": false, "172.16.0.1": false, "192.168.1.1": false, "169.254.169.254": false,
		"100.100.100.200": false, "0.0.0.0": false, "::1": false, "fe80::1": false, "fd00::1": false, "::ffff:127.0.0.1": false,
		"224.0.0.1": false, "168.63.129.16": false, "168.63.129.17": true,
		"64:ff9b::808:808": true, "64:ff9b::a9fe:a9fe": false, "64:ff9b::7f00:1": false, "64:ff9b:1::808:808": false,
		"2002:808:808::1": true, "2002:a9fe:a9fe::1": false, "2002:a00:1::1": false, "2001:0:4136:e378::1": false,
	} {
		assert.Equal(t, want, publicAddress(netip.MustParseAddr(addr)), addr)
	}
}

// 便捷方法按次传入的请求头必须随请求发出。
func TestAPITool_ConvenienceMethodsSendHeaders(t *testing.T) {
	var method, trace string
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		method, trace = r.Method, r.Header.Get("X-Request-Id")
	}))
	defer server.Close()
	tool := NewAPITool(server.URL, 5*time.Second, nil)
	ctx := context.Background()
	headers := map[string]string{"X-Request-Id": "order-20261228"}
	body := map[string]any{"订单号": "20261228"}

	for want, call := range map[string]func() (*interfaces.ToolOutput, error){
		http.MethodGet:    func() (*interfaces.ToolOutput, error) { return tool.Get(ctx, "/orders", headers) },
		http.MethodPost:   func() (*interfaces.ToolOutput, error) { return tool.Post(ctx, "/orders", body, headers) },
		http.MethodPut:    func() (*interfaces.ToolOutput, error) { return tool.Put(ctx, "/orders", body, headers) },
		http.MethodDelete: func() (*interfaces.ToolOutput, error) { return tool.Delete(ctx, "/orders", headers) },
		http.MethodPatch:  func() (*interfaces.ToolOutput, error) { return tool.Patch(ctx, "/orders", body, headers) },
	} {
		t.Run(want, func(t *testing.T) {
			method, trace = "", ""
			out, err := call()
			require.NoError(t, err)
			require.True(t, out.Success)
			assert.Equal(t, want, method)
			assert.Equal(t, "order-20261228", trace)
		})
	}
}

// 类型不对的 headers 须报错，不能丢弃后照常发出请求。
func TestAPITool_RejectsInvalidHeadersType(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests++ }))
	defer server.Close()
	tool := NewAPITool(server.URL, 5*time.Second, nil)

	out, err := tool.Invoke(context.Background(), &interfaces.ToolInput{Args: map[string]any{
		"method": "GET", "url": "/orders", "headers": "X-Request-Id: order-20261228",
	}})
	require.Error(t, err)
	require.False(t, out.Success)
	require.Zero(t, requests)
}

// 响应中的雪花 ID 等大整数须原样交给模型；float64 能精确表示的数字类型不变。
func TestAPIToolKeepsLargeIntegers(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"订单号":9007199254740993,"数量":3}`))
	}))
	defer server.Close()
	output, err := NewAPITool(server.URL, 5*time.Second, nil).Invoke(context.Background(), &interfaces.ToolInput{Args: map[string]any{"method": "GET", "url": "/orders"}})
	require.NoError(t, err)
	result, ok := output.Result.(map[string]any)
	require.True(t, ok)
	require.Equal(t, map[string]any{"订单号": json.Number("9007199254740993"), "数量": 3.0}, result["body"])
}

// Host 头决定反向代理后的虚拟主机，模型改写它会让 baseURL 的凭据送到同一地址上的其他站点。
func TestAPITool_RejectsHostHeader(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests++ }))
	defer server.Close()
	tool := NewAPITool(server.URL, 5*time.Second, map[string]string{"Authorization": "Bearer 订单系统"})
	for _, headers := range []any{map[string]any{"Host": "other.example.com"}, map[string]any{"hOST": "other.example.com"}, map[string]string{"host": "other.example.com"}} {
		out, err := tool.Invoke(context.Background(), &interfaces.ToolInput{Args: map[string]any{"url": "/orders", "headers": headers}})
		if assert.Error(t, err) {
			assert.False(t, out.Success)
		}
	}
	require.Zero(t, requests)
}

// 长账号会被格式化成科学计数法、null 会变成 "<nil>"，这类值须退回给模型改成字符串。
func TestAPITool_RejectsNonStringHeaderValues(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests++ }))
	defer server.Close()
	tool := NewAPITool(server.URL, 5*time.Second, nil)
	schema, err := toolargs.Compile(tool.ArgsSchema())
	require.NoError(t, err)
	for _, value := range []any{12345678.0, nil, true} {
		args := map[string]any{"url": "/orders", "headers": map[string]any{"X-Account": value}}
		assert.Error(t, schema.Validate(args), "%v", value)
		_, err := tool.Invoke(context.Background(), &interfaces.ToolInput{Args: args})
		assert.ErrorContains(t, err, "X-Account", "%v", value)
	}
	require.Zero(t, requests)
	require.NoError(t, schema.Validate(map[string]any{"url": "/orders", "headers": map[string]any{"X-Account": "12345678"}}))
}

// 小数秒不能截成 0，超出 time.Duration 的值不能溢出成负数，两者都会让请求立即超时。
func TestAPITool_TimeoutArgumentConversion(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	tool := NewAPITool(server.URL, 5*time.Second, nil)
	for _, timeout := range []float64{0.9, 1e10, 1e300} {
		out, err := tool.Invoke(context.Background(), &interfaces.ToolInput{Args: map[string]any{"url": "/orders", "timeout": timeout}})
		if assert.NoError(t, err, "%v", timeout) {
			assert.True(t, out.Success)
		}
	}
}

// merge-patch 等 JSON 变体由服务端按 Content-Type 区分语义，不能静默改成 application/json；
// 对象请求体只会按 JSON 编码，其他类型须报错而不是发出类型与内容不符的请求。
func TestAPITool_KeepsRequestedContentType(t *testing.T) {
	var got []string
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header.Get("Content-Type"))
	}))
	defer server.Close()
	tool := NewAPITool(server.URL, 5*time.Second, nil)
	patch := func(headers map[string]any) error {
		_, err := tool.Invoke(context.Background(), &interfaces.ToolInput{Args: map[string]any{
			"method": "PATCH", "url": "/orders/1", "body": map[string]any{"备注": "加急"}, "headers": headers,
		}})
		return err
	}
	require.NoError(t, patch(map[string]any{"content-type": "application/merge-patch+json"}))
	require.NoError(t, patch(nil))
	assert.ErrorContains(t, patch(map[string]any{"Content-Type": "application/x-www-form-urlencoded"}), "JSON")
	require.Equal(t, []string{"application/merge-patch+json", "application/json"}, got)
}
