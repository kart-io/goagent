package env

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// 命令把已记录的文件或目录换成链接后，回滚须报错并保留记录，不得改到链接指向的文件；其余文件照常回滚。
func TestRevertRefusesSwappedLink(t *testing.T) {
	t.Run("文件", func(t *testing.T) {
		for _, paths := range [][]string{nil, {"a.txt"}} {
			l := newLocal(t)
			put(t, l, "a.txt", "a1")
			put(t, l, "b.txt", "用户数据")
			c := NewCheckpointed(l)
			_, err := c.WriteFile(t.Context(), "a.txt", []byte("a2"), WriteIntent{})
			require.NoError(t, err)
			a := filepath.Join(l.Root(), "a.txt")
			require.NoError(t, os.Remove(a))
			require.NoError(t, os.Symlink("b.txt", a))
			require.ErrorContains(t, c.Revert(t.Context(), paths...), "a.txt")
			require.Equal(t, "用户数据", get(t, l, "b.txt"))
			require.Len(t, c.Changes(), 1)
			// 用户移走链接后可以再次回滚。
			require.NoError(t, os.Remove(a))
			require.NoError(t, c.Revert(t.Context(), paths...))
			require.Equal(t, "a1", get(t, l, "a.txt"))
		}
	})
	t.Run("目录", func(t *testing.T) {
		l := newLocal(t)
		put(t, l, "dir/keep.txt", "k")
		put(t, l, "ok.txt", "原文")
		c := NewCheckpointed(l)
		for _, p := range []string{"dir/new.txt", "ok.txt"} {
			_, err := c.WriteFile(t.Context(), p, []byte("新内容"), WriteIntent{})
			require.NoError(t, err)
		}
		require.NoError(t, os.RemoveAll(filepath.Join(l.Root(), "dir")))
		put(t, l, "other/new.txt", "用户数据")
		require.NoError(t, os.Symlink("other", filepath.Join(l.Root(), "dir")))
		require.Error(t, c.Revert(t.Context()))
		require.Equal(t, "用户数据", get(t, l, "other/new.txt"))
		require.Equal(t, "原文", get(t, l, "ok.txt"))
		require.Equal(t, []Change{{Path: "dir/new.txt", Created: true}}, c.Changes())
	})
}
