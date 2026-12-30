//go:build !windows

// Package osfs 收拢文件存储在各操作系统上的差异：目录同步，以及文件被并发打开时的改名与删除。
package osfs

import "os"

// SyncDir 对已打开的目录执行 fsync，使新建、改名或删除的文件在掉电后仍然可见。
func SyncDir(dir *os.File) error { return dir.Sync() }

// Retry 直接执行 op：文件被其他句柄打开不影响改名、删除与读取。
func Retry(op func() error) error { return op() }
