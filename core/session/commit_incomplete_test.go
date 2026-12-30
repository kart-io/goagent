package session

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/internal/txnlog"
)

// 改名已生效、之后的目录同步失败时，AppendAll 与 Fork 须报告已提交：照原样重试会得到冲突或会话已存在。
func TestFileStoreReportsCommittedWhenDirSyncFails(t *testing.T) {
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
	_, err = s.Append(ctx, "售后", 0, Event{Type: "message"})
	require.NoError(t, err)

	// #nosec G302 -- 测试目录
	require.NoError(t, os.Chmod(dir, 0o300))
	err = s.Fork(ctx, "售后", "售后副本", 0)
	require.NoError(t, os.Chmod(dir, 0o700)) // #nosec G302 -- 测试目录
	require.ErrorIs(t, err, durable.ErrCommitIncomplete)
	require.ErrorIs(t, err, os.ErrPermission)
	events, err := s.Read(ctx, "售后副本", 0)
	require.NoError(t, err)
	require.Len(t, events, 1)

	log := filepath.Join(dir, ".txn")
	txnlog.BeforeCommit = func() { require.NoError(t, os.Chmod(log, 0o300)) } // #nosec G302 -- 测试目录
	defer func() { txnlog.BeforeCommit = nil }()
	_, err = s.AppendAll(ctx, AppendBatch{ID: "售后", Expected: 1, Events: []Event{{Type: "message"}}})
	require.NoError(t, os.Chmod(log, 0o700)) // #nosec G302 -- 测试目录
	require.ErrorIs(t, err, durable.ErrCommitIncomplete)
	require.ErrorIs(t, err, os.ErrPermission)
	events, err = s.Read(ctx, "售后", 0)
	require.NoError(t, err)
	require.Len(t, events, 2, "提交已生效，读取时前滚")
}
