package winexec

import (
	"golang.org/x/sys/windows"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

func TestCommandRunsHiddenAndCapturesOutput(t *testing.T) {
	cmd := Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", "[Console]::Write('ok')")
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.HideWindow || cmd.SysProcAttr.CreationFlags&windows.CREATE_NO_WINDOW == 0 {
		t.Fatal("console is not suppressed")
	}
	out, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "ok" {
		t.Fatalf("background command failed: %v", err)
	}
}
func TestCommandReportsFailure(t *testing.T) {
	if err := Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", "exit 7").Run(); err == nil {
		t.Fatal("expected nonzero exit")
	}
}

// A live console process must not create a visible top-level window.
func TestBackgroundCommandHasNoVisibleWindow(t *testing.T) {
	cmd := Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", "Start-Sleep -Seconds 3")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	time.Sleep(800 * time.Millisecond)
	user32 := syscall.NewLazyDLL("user32.dll")
	enum := user32.NewProc("EnumWindows")
	owner := user32.NewProc("GetWindowThreadProcessId")
	visible := user32.NewProc("IsWindowVisible")
	found := false
	callback := syscall.NewCallback(func(hwnd uintptr, _ uintptr) uintptr {
		var pid uint32
		owner.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
		yes, _, _ := visible.Call(hwnd)
		if pid == uint32(cmd.Process.Pid) && yes != 0 {
			found = true
		}
		return 1
	})
	enum.Call(callback, 0)
	if found {
		t.Fatal("background PowerShell exposed a visible window")
	}
}
