package management

import (
	"testing"

	"go.uber.org/goleak"
)

// 包内全部测试结束后不允许残留 goroutine（审计 E-05 ②）。
func TestMain(m *testing.M) { goleak.VerifyTestMain(m) }
