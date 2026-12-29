//go:build unix

package env

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// macOS 的 /.vol/<dev>/<inode>/f 查得到、中间目录查不到，解析须拒绝而不是无限重试。
// 在子进程里解析，失败时不会留下占满一个核的 goroutine。
func TestLocalFSRejectsPathWithMissingParent(t *testing.T) {
	const key = "GOAGENT_ENV_TEST_UNRESOLVABLE"
	if p := os.Getenv(key); p != "" {
		l := newLocal(t)
		_, _, err := l.ReadFile(t.Context(), p)
		require.ErrorIs(t, err, ErrOutsideWorkspace)
		_, err = l.WriteFile(t.Context(), p, []byte("越界"), WriteIntent{})
		require.ErrorIs(t, err, ErrOutsideWorkspace)
		return
	}
	outside := t.TempDir()
	victim := filepath.Join(outside, "外部.txt")
	require.NoError(t, os.WriteFile(victim, []byte("原文"), 0o600))
	var st syscall.Stat_t
	require.NoError(t, syscall.Stat(outside, &st))
	p := fmt.Sprintf("/.vol/%d/%d/外部.txt", st.Dev, st.Ino)
	if _, err := os.Lstat(p); err != nil {
		t.Skip("当前系统没有 /.vol")
	}
	c := exec.CommandContext(t.Context(), os.Args[0], "-test.run", "^TestLocalFSRejectsPathWithMissingParent$", "-test.timeout", "20s") // #nosec G204 -- 重新运行当前测试程序
	c.Env = append(os.Environ(), key+"="+p)
	c.WaitDelay = time.Second
	out, err := c.CombinedOutput()
	require.NoError(t, err, string(out[:min(len(out), 2000)]))
	data, err := os.ReadFile(victim)
	require.NoError(t, err)
	require.Equal(t, "原文", string(data))
}
