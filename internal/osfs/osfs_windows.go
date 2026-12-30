// Package osfs 收拢文件存储在各操作系统上的差异：目录同步，以及文件被并发打开时的改名与删除。
package osfs

import (
	"errors"
	"os"
	"syscall"
	"time"
)

const (
	retryLimit = 2 * time.Second
	retryDelay = 5 * time.Millisecond

	errSharingViolation = syscall.Errno(32)
)

// SyncDir 在 Windows 上不做任何事：目录句柄没有写权限，FlushFileBuffers 一律返回 Access is denied。
// 目录项的持久化因此由文件系统决定，掉电后最近一次改名可能丢失。
func SyncDir(*os.File) error { return nil }

// Retry 执行 op，遇到文件正被其他句柄使用时重试，最多 2 秒，仍失败则返回最后一次的错误。
// Windows 不允许改名覆盖或删除打开着的文件，删除或改名途中打开也会失败；存储的读写都很短，稍后即可成功。
// 无权限与暂时冲突同为 Access is denied，无法区分，因此真正无权限时也要等满时限才报错。
func Retry(op func() error) error {
	for deadline := time.Now().Add(retryLimit); ; time.Sleep(retryDelay) {
		err := op()
		if !errors.Is(err, syscall.ERROR_ACCESS_DENIED) && !errors.Is(err, errSharingViolation) || time.Now().After(deadline) {
			return err
		}
	}
}
