//go:build !windows

// Package dirsync 同步目录项，使新建、改名或删除的文件在掉电后仍然可见。
package dirsync

import "os"

// Sync 对已打开的目录执行 fsync。
func Sync(dir *os.File) error { return dir.Sync() }
