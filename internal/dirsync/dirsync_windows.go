// Package dirsync 同步目录项，使新建、改名或删除的文件在掉电后仍然可见。
package dirsync

import "os"

// Sync 在 Windows 上不做任何事：目录句柄没有写权限，FlushFileBuffers 一律返回 Access is denied。
// 目录项的持久化因此由文件系统决定，掉电后最近一次改名可能丢失。
func Sync(*os.File) error { return nil }
