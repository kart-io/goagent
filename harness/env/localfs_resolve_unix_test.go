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

// newCaseInsensitive 返回大小写不敏感卷上的工作区；卷区分大小写时跳过。
func newCaseInsensitive(t *testing.T) *LocalFS {
	t.Helper()
	l := newLocal(t)
	put(t, l, "探测.TXT", "")
	if _, err := os.Lstat(filepath.Join(l.Root(), "探测.txt")); err != nil {
		t.Skip("当前卷区分大小写")
	}
	return l
}

// 同一文件的不同大小写写法须得到同一个路径，且就是磁盘上的名称。
func TestLocalFSResolvesCaseAliasToDiskName(t *testing.T) {
	l := newCaseInsensitive(t)
	put(t, l, "Docs/README.md", "说明")
	put(t, l, "Docs/私有.TXT", "内容")
	require.NoError(t, os.Chmod(filepath.Join(l.Root(), "Docs/私有.TXT"), 0))
	require.NoError(t, os.Link(filepath.Join(l.Root(), "Docs/README.md"), filepath.Join(l.Root(), "Docs/HARD.md")))
	for in, want := range map[string]string{
		"docs/readme.md":  "Docs/README.md",
		"DOCS/README.md":  "Docs/README.md",
		"Docs/README.md":  "Docs/README.md",
		"docs/hard.md":    "Docs/HARD.md",
		"docs/私有.txt":     "Docs/私有.TXT",
		"docs/尚未创建.Go":    "Docs/尚未创建.Go",
		"docs/New/sub.go": "Docs/New/sub.go",
	} {
		got, err := l.Resolve(in)
		require.NoError(t, err, in)
		require.Equal(t, want, got, in)
	}
	other, err := NewLocalFS(filepath.Join(l.Root(), "docs"))
	require.NoError(t, err)
	require.Equal(t, filepath.Join(l.Root(), "Docs"), other.Root())
}

func TestLocalFSConditionalWriteAcrossCaseAliases(t *testing.T) {
	l := newCaseInsensitive(t)
	for range 20 {
		put(t, l, "a.txt", "v0")
		_, v, err := l.ReadFile(t.Context(), "a.txt")
		require.NoError(t, err)
		errs := make(chan error, 2)
		for _, name := range []string{"a.txt", "A.txt"} {
			go func() {
				_, err := l.WriteFile(t.Context(), name, []byte(name), WriteIntent{IfVersion: v})
				errs <- err
			}()
		}
		first, second := <-errs, <-errs
		if first != nil {
			first, second = second, first
		}
		require.NoError(t, first)
		require.ErrorIs(t, second, ErrStale)
	}
}

func TestCheckpointedTreatsCaseAliasesAsOneFile(t *testing.T) {
	ctx := t.Context()
	l := newCaseInsensitive(t)
	for range 10 {
		put(t, l, "README.md", "v0")
		c := NewCheckpointed(l)
		_, err := c.WriteFile(ctx, "README.md", []byte("v1"), WriteIntent{})
		require.NoError(t, err)
		_, err = c.WriteFile(ctx, "readme.md", []byte("v2"), WriteIntent{})
		require.NoError(t, err)
		require.NoError(t, c.Remove(ctx, "Readme.md"))
		require.Equal(t, []Change{{Path: "README.md"}}, c.Changes())
		require.NoError(t, c.Revert(ctx))
		require.Equal(t, "v0", get(t, l, "README.md"))
	}

	// 删除链接时按磁盘名称登记的是链接，不是它的目标。
	require.NoError(t, os.Symlink("README.md", filepath.Join(l.Root(), "Link")))
	c := NewCheckpointed(l)
	require.NoError(t, NewObserved(c).Remove(ctx, "link"))
	require.Equal(t, []Change{{Path: "Link"}}, c.Changes())
	require.Equal(t, "v0", get(t, l, "README.md"))

	// 命令只改了文件名的大小写时仍能回滚。
	c = NewCheckpointed(l)
	_, err := c.WriteFile(ctx, "README.md", []byte("v1"), WriteIntent{})
	require.NoError(t, err)
	require.NoError(t, os.Rename(filepath.Join(l.Root(), "README.md"), filepath.Join(l.Root(), "Readme.md")))
	require.NoError(t, c.Revert(ctx, c.Changes()[0].Path))
	require.Equal(t, "v0", get(t, l, "README.md"))
}
