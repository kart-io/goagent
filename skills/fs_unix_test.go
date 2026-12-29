//go:build linux || darwin

package skills_test

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/skills"
)

// 命名管道没有写入者时 open 会一直等待，且不受 ctx 控制，因此须在打开前拒绝。
func TestDiscoverFSRejectsFIFOWithoutOpening(t *testing.T) {
	base := t.TempDir()
	dir := writeSkill(t, base, "refund", "退款", "正文")
	root := openRoot(t, base)
	c := discoverFS(t, root.FS(), "本地")

	rejects := func(fifo string, read func() error) {
		t.Helper()
		require.NoError(t, syscall.Mkfifo(fifo, 0o600))
		done := make(chan error, 1)
		go func() { done <- read() }()
		select {
		case err := <-done:
			require.ErrorContains(t, err, "regular file")
		case <-time.After(2 * time.Second):
			// 打开写端并保持到读取返回，放走仍阻塞的读取者，避免清理时死锁。
			w, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0)
			require.NoError(t, err)
			<-done
			require.NoError(t, w.Close())
			t.Error("读取在等待命名管道的写入者")
		}
	}
	rejects(filepath.Join(dir, "管道"), func() error {
		_, err := c.ReadReference(context.Background(), "refund", "管道")
		return err
	})
	require.NoError(t, os.Remove(filepath.Join(dir, skills.ManifestFile)))
	rejects(filepath.Join(dir, skills.ManifestFile), func() error {
		_, err := skills.DiscoverFS(context.Background(), root.FS(), "本地", skills.DiscoverOptions{})
		return err
	})
}
