package engine

import (
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Win32 bindings used by the lifecycle helpers. They live here so lifecycle.go
// reads as process logic rather than syscall plumbing.

var (
	user32Engine = windows.NewLazySystemDLL("user32.dll")

	procEnumWindows              = user32Engine.NewProc("EnumWindows")
	procPostMessage              = user32Engine.NewProc("PostMessageW")
	procIsWindowVisible          = user32Engine.NewProc("IsWindowVisible")
	procGetWindowThreadProcessID = user32Engine.NewProc("GetWindowThreadProcessId")
	procShowWindow                = user32Engine.NewProc("ShowWindow")
	procSetForeground             = user32Engine.NewProc("SetForegroundWindow")
)

var unsafeSizeofProcessEntry = unsafe.Sizeof(windows.ProcessEntry32{})

// unsafePointerOf converts a pointer for syscall use.
func unsafePointerOf(p *uint32) uintptr {
	return uintptr(unsafe.Pointer(p))
}

// normalizePath makes two spellings of one executable compare equal. Windows
// paths are case-insensitive and may mix separators, so a raw string comparison
// would miss a running process that the configuration names differently.
func normalizePath(p string) string {
	return strings.ToLower(filepath.Clean(p))
}
// FocusProcessWindow brings the first visible top-level window of a process to
// the foreground.
//
// It is a convenience for the "open" row action: an application that is already
// running and protected does not need restarting, it needs to be seen. A process
// with no visible window (a service, or one minimised to tray) is reported as
// not found rather than being started again.
func FocusProcessWindow(pid uint32) bool {
	if pid == 0 {
		return false
	}
	found := false
	cb := windows.NewCallback(func(hwnd windows.Handle, _ uintptr) uintptr {
		var owner uint32
		procGetWindowThreadProcessID.Call(uintptr(hwnd), uintptr(unsafePointerOf(&owner)))
		if owner != pid {
			return 1
		}
		if v, _, _ := procIsWindowVisible.Call(uintptr(hwnd)); v == 0 {
			return 1
		}
		// SW_RESTORE = 9, then raise.
		procShowWindow.Call(uintptr(hwnd), 9)
		procSetForeground.Call(uintptr(hwnd))
		found = true
		return 0
	})
	procEnumWindows.Call(cb, 0)
	return found
}
