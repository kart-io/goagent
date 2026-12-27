package tools

import (
	"testing"

	"go.uber.org/goleak"
)

// 包内全部测试结束后不允许残留 goroutine（审计 E-05 ②）。TestAPITool 会访问外网 jsonplaceholder，HTTP/2 保活连接的读循环不归本包管，单独忽略。
func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m,
		goleak.IgnoreAnyFunction("net/http/internal/http2.(*ClientConn).readLoop"),
	)
}
