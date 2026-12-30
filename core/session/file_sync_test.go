package session

import (
	"context"
	"os"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
)

// 目录同步失败时追加返回错误，已写入的内容必须撤掉，否则调用方重试会遇到自己写下的事件。
func TestAppendRollsBackWhenDirSyncFails(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 不同步目录，也没有目录权限位")
	}
	if os.Geteuid() == 0 {
		t.Skip("root 不受目录权限限制")
	}
	dir := t.TempDir()
	s, err := NewFileStore(dir)
	require.NoError(t, err)
	ctx := context.Background()
	// 先用另一会话建好锁等辅助文件。
	_, err = s.Append(ctx, "预热", 0, Event{Type: "message"})
	require.NoError(t, err)
	// 去掉读权限后仍可新建文件，但 syncDir 打不开目录。
	require.NoError(t, os.Chmod(dir, 0o300)) // #nosec G302 -- 测试目录
	_, err = s.Append(ctx, "退款", 0, Event{Type: "message"})
	require.NoError(t, os.Chmod(dir, 0o700)) // #nosec G302 -- 测试目录
	require.ErrorIs(t, err, os.ErrPermission)
	_, err = s.Read(ctx, "退款", 0)
	require.ErrorIs(t, err, ErrSessionNotFound, "撤回后与从未写入一致")
	_, err = s.Append(ctx, "退款", 0, Event{Type: "message"})
	require.NoError(t, err)
}
