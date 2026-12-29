package session

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/internal/txnlog"
)

// 两种文件存储共用目录时，恢复只处理自己的提交，不删除对方已提交的批次。
func TestFileStoreSharedDirectoryKeepsForeignCommit(t *testing.T) {
	ctx := context.Background()
	crash := func(t *testing.T, write func()) {
		t.Helper()
		txnlog.AfterCommit = func() { panic("进程崩溃") }
		defer func() { txnlog.AfterCommit = nil; require.NotNil(t, recover()) }()
		write()
	}
	open := func(t *testing.T) (*FileStore, *durable.FileStore) {
		s := newFileStore(t)
		d, err := durable.NewFileStore(s.dir)
		require.NoError(t, err)
		return s, d
	}
	t.Run("持久快照未应用时先读会话", func(t *testing.T) {
		s, d := open(t)
		crash(t, func() { _ = d.SaveAll(ctx, durableWrites()...) })
		_, err := s.List(ctx)
		require.NoError(t, err)
		_, err = s.AppendAll(ctx, AppendBatch{ID: "甲", Events: []Event{userEvent(t, "一")}})
		require.NoError(t, err)
		for _, w := range durableWrites() {
			got, err := d.Load(ctx, w.ID)
			require.NoError(t, err)
			require.Equal(t, w.Snapshot, got)
		}
	})
	t.Run("会话批次未应用时先读持久快照", func(t *testing.T) {
		s, d := open(t)
		crash(t, func() {
			_, _ = s.AppendAll(ctx, AppendBatch{ID: "甲", Events: []Event{userEvent(t, "一")}}, AppendBatch{ID: "乙", Events: []Event{userEvent(t, "二")}})
		})
		_, err := d.Load(ctx, "不存在")
		require.ErrorIs(t, err, os.ErrNotExist)
		require.NoError(t, d.SaveAll(ctx, durableWrites()...))
		for _, id := range []string{"甲", "乙"} {
			events, err := s.Read(ctx, id, 0)
			require.NoError(t, err)
			require.Len(t, events, 1)
		}
		left, err := filepath.Glob(filepath.Join(s.dir, ".txn", "*"))
		require.NoError(t, err)
		require.Empty(t, left)
	})
}
