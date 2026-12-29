package env

import (
	"bytes"
	"syscall"
	"unsafe"
)

// oEvtOnly 是 O_EVTONLY：只取路径信息，不读取内容，也不会在 FIFO 上阻塞。
const oEvtOnly = 0x8000

// isDiskPath 报告 p 是否逐字符等于磁盘上登记的路径；无法确认时返回 false，由调用方逐级核对目录。
func isDiskPath(p string) bool {
	fd, err := syscall.Open(p, oEvtOnly|syscall.O_SYMLINK|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return false
	}
	defer func() { _ = syscall.Close(fd) }()
	var buf [1024]byte                                                                                                  // PATH_MAX，F_GETPATH 要求的最小长度
	_, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_GETPATH, uintptr(unsafe.Pointer(&buf[0]))) // #nosec G103 -- F_GETPATH 只能经指针返回路径，缓冲区长度为系统规定的 PATH_MAX
	if errno != 0 {
		return false
	}
	name, _, _ := bytes.Cut(buf[:], []byte{0})
	return string(name) == p
}
