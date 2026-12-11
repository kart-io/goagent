//go:build unix

package spill

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

// 会话目录里的 FIFO 与目录以 .txt 结尾时，read_spill 立即报错，不阻塞、不带宿主路径。
func TestReadSpillRejectsNonRegularFiles(t *testing.T) {
	dir := t.TempDir()
	s, err := NewWithConfig(dir, Config{MaxBytes: 4096})
	require.NoError(t, err)
	sd := sessionDir("s")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, sd, "dir.txt"), 0o700))
	require.NoError(t, syscall.Mkfifo(filepath.Join(dir, sd, "fifo.txt"), 0o600))
	tool := s.ReadTool()
	for _, name := range []string{"fifo.txt", "dir.txt"} {
		t.Run(name, func(t *testing.T) {
			done := make(chan error, 1)
			go func() {
				_, err := tool.Invoke(tools.WithSessionID(context.Background(), "s"), &interfaces.ToolInput{Args: map[string]any{"path": sd + "/" + name}})
				done <- err
			}()
			select {
			case err := <-done:
				require.Error(t, err)
				require.NotContains(t, err.Error(), dir)
			case <-time.After(5 * time.Second):
				t.Fatal("read_spill 在非普通文件上阻塞")
			}
		})
	}
}
