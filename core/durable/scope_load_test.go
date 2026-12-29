package durable

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/gofrs/flock"
	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/internal/txnlog"
)

// 作用域内读取遇到崩溃留下的提交时会前滚写入，须与 RemoveScope 互斥，否则删除目录时仍有文件写入。
func TestScopeLoadRollForwardExcludesRemoveScope(t *testing.T) {
	ctx := context.Background()
	store, err := NewFileStore(t.TempDir())
	require.NoError(t, err)
	scope := store.scope("退款-42")
	func() {
		txnlog.AfterCommit = func() { panic("进程崩溃") }
		defer func() { txnlog.AfterCommit = nil; _ = recover() }()
		_ = scope.SaveAll(ctx, Write{ID: "订单-1", Snapshot: &Snapshot{Version: "新"}})
	}()
	// 占住提交日志锁，使读取停在前滚途中。
	log := flock.New(filepath.Join(scope.files.dir, ".txn.lock"))
	require.NoError(t, log.Lock())
	defer func() { _ = log.Close() }()
	type result struct {
		snap *Snapshot
		err  error
	}
	loaded := make(chan result, 1)
	go func() {
		snap, err := scope.Load(ctx, "订单-1")
		loaded <- result{snap, err}
	}()
	time.Sleep(100 * time.Millisecond)
	short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, store.RemoveScope(short, "退款-42"), ErrLockUnavailable, "前滚途中不能删除作用域")
	require.NoError(t, log.Close())
	got := <-loaded
	require.NoError(t, got.err)
	require.Equal(t, "新", got.snap.Version)
	require.NoError(t, store.RemoveScope(ctx, "退款-42"))
	_, err = scope.Load(ctx, "订单-1")
	require.ErrorIs(t, err, ErrScopeRemoved)
}
