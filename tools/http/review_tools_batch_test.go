package http

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/interfaces"
)

// 保留网段（240/4、198.18/15 基准测试、192.0.0/24 协议分配）不是公网目标。
func TestPublicAddressRejectsReservedRanges(t *testing.T) {
	for _, addr := range []string{"240.0.0.1", "255.255.255.254", "198.18.0.1", "198.19.255.255", "192.0.0.1", "192.0.0.170", "64:ff9b::f000:1", "2002:c612:1::1"} {
		require.False(t, publicAddress(netip.MustParseAddr(addr)), addr)
	}
	require.True(t, publicAddress(netip.MustParseAddr("198.20.0.1")))
	require.True(t, publicAddress(netip.MustParseAddr("192.0.1.1")))
}

// 响应头只把白名单里的字段交给模型，Set-Cookie 等凭据不外泄。
func TestAPIToolResponseHeadersAllowList(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Set-Cookie", "session=secret")
		w.Header().Set("X-Internal-Token", "secret")
		w.Header().Set("Retry-After", "5")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()

	out, err := NewAPITool(server.URL, time.Second, nil).Invoke(context.Background(), &interfaces.ToolInput{Args: map[string]any{"method": "GET", "url": "/"}})
	require.NoError(t, err)
	require.True(t, out.Success)
	headers := out.Result.(map[string]any)["headers"].(http.Header)
	require.Equal(t, "application/json", headers.Get("Content-Type"))
	require.Equal(t, "5", headers.Get("Retry-After"))
	require.Empty(t, headers.Values("Set-Cookie"))
	require.Empty(t, headers.Values("X-Internal-Token"))
}
