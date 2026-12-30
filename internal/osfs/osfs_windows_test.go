package osfs

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// 直接 fsync 目录在 Windows 上一律失败，这是 SyncDir 不做事的依据；哪天不再失败，应改回真正同步。
func TestRawDirectorySyncFails(t *testing.T) {
	dir, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()
	if err := dir.Sync(); err == nil {
		t.Fatal("目录 fsync 成功，SyncDir 应改为真正同步")
	}
	if err := SyncDir(dir); err != nil {
		t.Fatal(err)
	}
}

// 读者打开着的文件不能删除，读者关闭后重试成功；一直不关闭时在时限后返回错误。
func TestRetryWaitsForReaders(t *testing.T) {
	path := filepath.Join(t.TempDir(), "订单")
	if err := os.WriteFile(path, []byte("内容"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	remove := func() error { return os.Remove(path) }
	start := time.Now()
	if err := Retry(remove); err == nil {
		t.Fatal("文件打开着却删除成功，Retry 已无必要")
	}
	if elapsed := time.Since(start); elapsed < retryLimit || elapsed > 5*retryLimit {
		t.Fatalf("等待了 %s", elapsed)
	}
	time.AfterFunc(100*time.Millisecond, func() { _ = f.Close() })
	if err := Retry(remove); err != nil {
		t.Fatal(err)
	}
}
