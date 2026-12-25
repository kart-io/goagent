package session

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// D-13：FileStore.Delete 删除会话时必须一并清理该会话的命名锁文件（<digest(id)>.*.lock）。
func TestFileStoreDeleteCleansUpNamedLockFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 不支持删除已打开的锁文件")
	}
	dir := t.TempDir()
	store, err := NewFileStore(dir)
	require.NoError(t, err)

	ctx := context.Background()
	_, err = store.Append(ctx, "s-clean", 0, Event{Type: "message", Data: []byte(`{"role":"user","content":"hi"}`)})
	require.NoError(t, err)

	// 创建两个命名锁并释放。
	for _, lockName := range []string{"management/execution", "durable/run"} {
		_, unlock, err := store.Lock(ctx, "s-clean", lockName)
		require.NoError(t, err)
		require.NoError(t, unlock())
	}

	require.NoError(t, store.Delete(ctx, "s-clean"))

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	prefix := digest("s-clean")
	for _, e := range entries {
		require.False(t, strings.HasPrefix(e.Name(), prefix), "删除会话后不应残留该会话的锁文件：%s", filepath.Join(dir, e.Name()))
	}
}
