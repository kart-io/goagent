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

// 文件删除后原位置变成目录：回滚先删新建的文件和空目录，再写回；目录里有其他内容时不动它们。
func TestRevertRestoresFileReplacedByDirectory(t *testing.T) {
	ctx := t.Context()
	setup := func(t *testing.T) (*LocalFS, *Checkpointed) {
		l := newLocal(t)
		c := NewCheckpointed(l)
		put(t, l, "配置", "原始配置")
		require.NoError(t, c.Remove(ctx, "配置"))
		for _, p := range []string{"配置/开发.yaml", "配置/环境/生产.yaml"} {
			_, err := c.WriteFile(ctx, p, []byte("新配置"), WriteIntent{})
			require.NoError(t, err)
		}
		return l, c
	}
	t.Run("目录里只有新建的文件", func(t *testing.T) {
		l, c := setup(t)
		require.NoError(t, c.Revert(ctx))
		require.Equal(t, "原始配置", get(t, l, "配置"))
		require.Empty(t, c.Changes())
	})
	t.Run("目录里有用户的文件", func(t *testing.T) {
		l, c := setup(t)
		put(t, l, "配置/笔记.txt", "用户数据")
		require.ErrorContains(t, c.Revert(ctx), "笔记.txt")
		require.Equal(t, "用户数据", get(t, l, "配置/笔记.txt"))
		require.DirExists(t, filepath.Join(l.Root(), "配置/环境"))
		require.Equal(t, []Change{{Path: "配置"}}, c.Changes())
		require.NoError(t, os.Remove(filepath.Join(l.Root(), "配置/笔记.txt")))
		require.NoError(t, c.Revert(ctx))
		require.Equal(t, "原始配置", get(t, l, "配置"))
	})
	t.Run("只回滚原文件", func(t *testing.T) {
		l, c := setup(t)
		require.Error(t, c.Revert(ctx, "配置"))
		require.Equal(t, "新配置", get(t, l, "配置/开发.yaml"))
		require.Len(t, c.Changes(), 3)
	})
}

// 经链接改过目标再删除链接：回滚出的两个文件都是会话首次修改前的内容。
func TestRevertRestoresRemovedLinkWithOriginalContent(t *testing.T) {
	ctx := t.Context()
	l := newLocal(t)
	c := NewCheckpointed(l)
	put(t, l, "正文.txt", "初稿")
	require.NoError(t, os.Symlink("正文.txt", filepath.Join(l.Root(), "最新")))
	_, err := c.WriteFile(ctx, "最新", []byte("改稿"), WriteIntent{})
	require.NoError(t, err)
	require.NoError(t, c.Remove(ctx, "最新"))
	require.NoError(t, c.Revert(ctx))
	require.Equal(t, "初稿", get(t, l, "正文.txt"))
	require.Equal(t, "初稿", get(t, l, "最新"))
}

// 目标读不到的链接也能删除：只删链接本身，改动仍列出，回滚如实报错且不影响其他文件。
func TestCheckpointedRemovesUnreadableLinks(t *testing.T) {
	ctx := t.Context()
	outside := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(outside, "外部.txt"), []byte("外部数据"), 0o600))
	for name, target := range map[string]string{"悬空": "不存在", "指向外部": filepath.Join(outside, "外部.txt"), "指向目录": "目录"} {
		t.Run(name, func(t *testing.T) {
			l := newLocal(t)
			c := NewCheckpointed(l)
			put(t, l, "目录/a.txt", "保留")
			put(t, l, "正文.txt", "初稿")
			link := filepath.Join(l.Root(), "链接")
			require.NoError(t, os.Symlink(target, link))
			require.NoError(t, c.Remove(ctx, "链接"))
			_, err := os.Lstat(link)
			require.ErrorIs(t, err, os.ErrNotExist)
			require.Equal(t, "保留", get(t, l, "目录/a.txt"))

			_, err = c.WriteFile(ctx, "正文.txt", []byte("改稿"), WriteIntent{})
			require.NoError(t, err)
			require.ErrorContains(t, c.Revert(ctx), "链接")
			require.Equal(t, "初稿", get(t, l, "正文.txt"))
			require.Equal(t, []Change{{Path: "链接"}}, c.Changes())
		})
	}
	data, err := os.ReadFile(filepath.Join(outside, "外部.txt"))
	require.NoError(t, err)
	require.Equal(t, "外部数据", string(data))

	l := newLocal(t)
	put(t, l, "目录/a.txt", "保留")
	require.Error(t, NewCheckpointed(l).Remove(ctx, "目录"), "目录本身仍不能删除")
}
