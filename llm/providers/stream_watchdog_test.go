package providers

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// pause 期间超过空闲时限不中断；touch 后重新计时，再停住才中断。
func TestStreamWatchdogPauseExcludesIdle(t *testing.T) {
	const idle = 50 * time.Millisecond
	w := newStreamWatchdog(context.Background(), idle, 0)
	defer w.stop()

	w.pause()
	time.Sleep(4 * idle)
	require.NoError(t, w.ctx.Err(), "pause 期间不应中断")
	require.Nil(t, w.stalled())

	w.touch()
	select {
	case <-w.ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("touch 后停住应由空闲时限中断")
	}
	require.ErrorContains(t, w.stalled(), "没有新数据")
}
