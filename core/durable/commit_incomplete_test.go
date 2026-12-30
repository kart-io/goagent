package durable

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/internal/txnlog"
	agentErrors "github.com/kart-io/goagent/errors"
)

// blockDirSync 去掉目录的读权限：仍可新建和改名文件，但打不开目录做同步。返回的函数恢复权限。
func blockDirSync(t *testing.T, dir string) (restore func()) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Windows 不同步目录，也没有目录权限位")
	}
	if os.Geteuid() == 0 {
		t.Skip("root 不受目录权限限制")
	}
	require.NoError(t, os.Chmod(dir, 0o300))                      // #nosec G302 -- 测试目录
	restore = func() { require.NoError(t, os.Chmod(dir, 0o700)) } // #nosec G302 -- 测试目录
	t.Cleanup(restore)
	return restore
}

func refund(id, amount string) *Snapshot {
	return &Snapshot{Version: "v1", RunID: id, Data: json.RawMessage(`{"退款金额":"` + amount + `"}`)}
}

// 快照已改名到位、目录同步失败时，调用方须能判断写入已生效。
func TestFileStoreSaveReportsCommittedWhenDirSyncFails(t *testing.T) {
	dir := t.TempDir()
	s, err := NewFileStore(dir)
	require.NoError(t, err)
	ctx := context.Background()
	restore := blockDirSync(t, dir)
	err = s.Save(ctx, "订单1001", refund("订单1001", "88.00"))
	restore()
	require.ErrorIs(t, err, ErrCommitIncomplete)
	require.ErrorIs(t, err, os.ErrPermission, "保留底层原因")
	require.False(t, agentErrors.IsRetryable(err))
	got, err := s.Load(ctx, "订单1001")
	require.NoError(t, err)
	require.JSONEq(t, `{"退款金额":"88.00"}`, string(got.Data))
}

// 提交点之前的失败没有写入，不能报告为已提交。
func TestFileStoreSaveBeforeCommitIsNotReportedCommitted(t *testing.T) {
	dir := t.TempDir()
	s, err := NewFileStore(dir)
	require.NoError(t, err)
	// 目标路径是非空目录，改名必然失败。
	require.NoError(t, os.MkdirAll(filepath.Join(s.path("订单1001"), "占位"), 0o700))
	err = s.Save(context.Background(), "订单1001", refund("订单1001", "88.00"))
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrCommitIncomplete)
}

// 提交文件已改名到位后，日志目录同步失败或应用失败都算已提交，后续读取会前滚。
func TestFileStoreSaveAllReportsCommitted(t *testing.T) {
	for name, target := range map[string]func(string) string{
		"日志目录同步失败":  func(dir string) string { return filepath.Join(dir, ".txn") },
		"应用时目录同步失败": func(dir string) string { return dir },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			s, err := NewFileStore(dir)
			require.NoError(t, err)
			ctx := context.Background()
			var restore func()
			txnlog.BeforeCommit = func() { restore = blockDirSync(t, target(dir)) }
			defer func() { txnlog.BeforeCommit = nil }()
			err = s.SaveAll(ctx, Write{ID: "订单1001", Snapshot: refund("订单1001", "88.00")}, Write{ID: "订单1002", Snapshot: refund("订单1002", "66.00")})
			restore()
			require.ErrorIs(t, err, ErrCommitIncomplete)
			require.ErrorIs(t, err, os.ErrPermission)
			for _, id := range []string{"订单1001", "订单1002"} {
				_, err := s.Load(ctx, id)
				require.NoError(t, err)
			}
		})
	}
}

// 前滚先前的提交失败时，本次写入没有发生，不能因先前的提交已生效而报告为已提交。
func TestFileStoreRecoverFailureIsNotReportedCommitted(t *testing.T) {
	dir := t.TempDir()
	s, err := NewFileStore(dir)
	require.NoError(t, err)
	ctx := context.Background()
	func() {
		txnlog.AfterCommit = func() { panic("进程崩溃") }
		defer func() { txnlog.AfterCommit = nil; _ = recover() }()
		_ = s.SaveAll(ctx, Write{ID: "订单1001", Snapshot: refund("订单1001", "88.00")})
	}()
	restore := blockDirSync(t, dir)
	saveErr := s.Save(ctx, "订单1002", refund("订单1002", "66.00"))
	allErr := s.SaveAll(ctx, Write{ID: "订单1002", Snapshot: refund("订单1002", "66.00")})
	restore()
	for _, err := range []error{saveErr, allErr} {
		require.ErrorIs(t, err, os.ErrPermission)
		require.NotErrorIs(t, err, ErrCommitIncomplete)
	}
	_, err = s.Load(ctx, "订单1002")
	require.ErrorIs(t, err, os.ErrNotExist)
}
