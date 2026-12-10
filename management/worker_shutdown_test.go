package management

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// 从未运行过的 Worker：Shutdown 立即返回，之后的 Run 被拒绝。
func TestWorkerShutdownBeforeRun(t *testing.T) {
	w := NewWorker(&Service{cfg: Config{Store: reviewStore{}, Now: time.Now, Limits: DefaultLimits()}})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	require.NoError(t, w.Shutdown(ctx), "未启动的 Worker 不应等到 ctx 结束")
	require.ErrorIs(t, w.Run(context.Background()), ErrManagementConflict, "关闭后不得再启动")
}
