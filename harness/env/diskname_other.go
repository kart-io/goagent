//go:build !darwin

package env

// isDiskPath 在其他平台恒为 true：Linux 常用文件系统区分大小写，Windows 的 EvalSymlinks 已换成磁盘上的名称。
func isDiskPath(string) bool { return true }
