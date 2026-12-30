package dirsync

import (
	"os"
	"testing"
)

// 直接 fsync 目录在 Windows 上一律失败，这是 Sync 不做事的依据；哪天不再失败，应改回真正同步。
func TestRawDirectorySyncFails(t *testing.T) {
	dir, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()
	if err := dir.Sync(); err == nil {
		t.Fatal("目录 fsync 成功，Sync 应改为真正同步")
	}
	if err := Sync(dir); err != nil {
		t.Fatal(err)
	}
}
