package builder

import (
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/kart-io/goagent/cache"
)

// 包内全部测试结束后不允许残留 goroutine（审计 E-05 ②）。测试里创建的 SimpleCache 用 testSimpleCache 登记关闭。
func TestMain(m *testing.M) { goleak.VerifyTestMain(m) }

// testSimpleCache 创建带后台清理的 SimpleCache 并在测试结束时关闭，避免清理 goroutine 残留。
func testSimpleCache(t *testing.T) *cache.SimpleCache {
	t.Helper()
	sc := cache.NewSimpleCache(time.Minute)
	t.Cleanup(sc.Close)
	return sc
}
