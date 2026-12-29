package http

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

// 工具实例由多个会话共用：一个会话收到的 Cookie 不得随其他会话的请求发出；宿主显式配置的 Cookie 请求头照常发送。
func TestAPIToolDoesNotShareCookies(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/login" {
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "zhangsan"})
			return
		}
		fmt.Fprint(w, "cookie="+r.Header.Get("Cookie"))
	}))
	defer srv.Close()
	get := func(tool *APITool, session, path string) any {
		t.Helper()
		out, err := tool.Invoke(tools.WithSessionID(context.Background(), session), &interfaces.ToolInput{Args: map[string]any{"url": path}})
		require.NoError(t, err)
		return out.Result.(map[string]any)["body"]
	}
	tool := NewAPITool(srv.URL, 5*time.Second, nil)
	get(tool, "会话甲", "/login")
	require.Equal(t, "cookie=", get(tool, "会话乙", "/me"))

	fixed := NewAPITool(srv.URL, 5*time.Second, map[string]string{"Cookie": "sid=service"})
	get(fixed, "会话甲", "/login")
	require.Equal(t, "cookie=sid=service", get(fixed, "会话乙", "/me"))
}
