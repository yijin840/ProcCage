package engine

import (
	"syscall"
	"unsafe"
)

var (
	kernel32DLL     = syscall.NewLazyDLL("kernel32.dll")
	procGenerateCtrl = kernel32DLL.NewProc("GenerateConsoleCtrlEvent")
)

// sendCtrlBreak 向进程组发送 Ctrl+Break，让 ProxyBridge_CLI 走 Ctrl+C 的清理路径
func sendCtrlBreak(pid int) error {
	// CREATE_NEW_PROCESS_GROUP 使 pid 成为进程组 id
	r, _, err := procGenerateCtrl.Call(uintptr(syscall.CTRL_BREAK_EVENT), uintptr(pid))
	if r == 0 {
		return err
	}
	return nil
}

// 避免未使用 import 警告（unsafe 在某些 Go 版本的 syscall 签名里需要）
var _ unsafe.Pointer
