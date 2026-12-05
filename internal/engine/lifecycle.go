package engine

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"
)

// LivePathsChecked fails closed when a same-named process cannot be inspected.
// It is intended for decisions that would remove network protection.
func LivePathsChecked(paths []string) ([]string, error) {
	want := map[string]string{}
	names := map[string]bool{}
	for _, p := range paths {
		if p != "" {
			want[normalizePath(p)] = p
			names[strings.ToLower(filepath.Base(p))] = true
		}
	}
	if len(want) == 0 {
		return nil, nil
	}
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(snapshot)
	seen := map[string]bool{}
	var out []string
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafeSizeofProcessEntry)
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		name := windows.UTF16ToString(entry.ExeFile[:])
		if !names[strings.ToLower(name)] {
			continue
		}
		h, e := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, entry.ProcessID)
		if e != nil {
			if e == windows.ERROR_INVALID_PARAMETER {
				continue
			}
			return nil, fmt.Errorf("无法检查 %s 的进程: %w", name, e)
		}
		buf := make([]uint16, 32768)
		n := uint32(len(buf))
		e = windows.QueryFullProcessImageName(h, 0, &buf[0], &n)
		windows.CloseHandle(h)
		if e != nil {
			return nil, fmt.Errorf("无法检查 %s 的进程路径: %w", name, e)
		}
		key := normalizePath(windows.UTF16ToString(buf[:n]))
		if original, ok := want[key]; ok && !seen[key] {
			seen[key] = true
			out = append(out, original)
		}
	}
	if err != windows.ERROR_NO_MORE_FILES {
		return nil, err
	}
	return out, nil
}

// RequestGracefulStop asks a process's top-level windows to close, which is what
// gives an editor the chance to prompt for unsaved work.
//
// It deliberately does not terminate. Force-killing a user's application
// destroys work that ProcCage did not create, and the frozen spec forbids it as
// a default: the caller must decide, after seeing that the process is still
// alive, whether to ask the user rather than act for them.
//
// WM_CLOSE is the documented request; a process without a message pump (or one
// that ignores it) will simply not exit, and this reports that honestly by
// returning false.
func RequestGracefulStop(pid uint32) bool {
	if pid == 0 {
		return false
	}
	posted := false
	cb := windows.NewCallback(func(hwnd windows.Handle, _ uintptr) uintptr {
		var owner uint32
		procGetWindowThreadProcessID.Call(uintptr(hwnd), uintptr(unsafePointerOf(&owner)))
		if owner != pid {
			return 1
		}
		if v, _, _ := procIsWindowVisible.Call(uintptr(hwnd)); v == 0 {
			return 1
		}
		// WM_CLOSE = 0x0010
		procPostMessage.Call(uintptr(hwnd), 0x0010, 0, 0)
		posted = true
		return 1
	})
	procEnumWindows.Call(cb, 0)
	return posted
}

// WaitForExit polls until the process is gone or the timeout elapses. It reports
// whether the process actually exited, so a caller never has to assume.
func WaitForExit(pid uint32, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !PIDAlive(pid) {
			return true
		}
		time.Sleep(150 * time.Millisecond)
	}
	return !PIDAlive(pid)
}

// CountRunningByPaths counts live processes whose executable path is in the set.
//
// Path matching is used where available because it is stronger than a name: two
// different applications can share a base name, and a name-only check would
// attribute one process group to the wrong configuration entry.
func CountRunningByPaths(paths []string) int {
	if len(paths) == 0 {
		return 0
	}
	want := make(map[string]bool, len(paths))
	for _, p := range paths {
		if p != "" {
			want[normalizePath(p)] = true
		}
	}
	if len(want) == 0 {
		return 0
	}
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return 0
	}
	defer windows.CloseHandle(snapshot)

	count := 0
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafeSizeofProcessEntry)
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		h, oerr := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, entry.ProcessID)
		if oerr != nil {
			continue
		}
		buf := make([]uint16, 4096)
		n := uint32(len(buf))
		qerr := windows.QueryFullProcessImageName(h, 0, &buf[0], &n)
		windows.CloseHandle(h)
		if qerr != nil {
			continue
		}
		if want[normalizePath(windows.UTF16ToString(buf[:n]))] {
			count++
		}
	}
	return count
}

// LivePaths returns which of the given paths currently have a running process.
// Reporting the specific paths (not just a count) is what lets the UI name what
// is still alive instead of saying "something is".
func LivePaths(paths []string) []string {
	if len(paths) == 0 {
		return nil
	}
	want := make(map[string]string, len(paths))
	for _, p := range paths {
		if p != "" {
			want[normalizePath(p)] = p
		}
	}
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(snapshot)

	seen := map[string]bool{}
	var out []string
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafeSizeofProcessEntry)
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		h, oerr := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, entry.ProcessID)
		if oerr != nil {
			continue
		}
		buf := make([]uint16, 4096)
		n := uint32(len(buf))
		qerr := windows.QueryFullProcessImageName(h, 0, &buf[0], &n)
		windows.CloseHandle(h)
		if qerr != nil {
			continue
		}
		key := normalizePath(windows.UTF16ToString(buf[:n]))
		if original, ok := want[key]; ok && !seen[key] {
			seen[key] = true
			out = append(out, original)
		}
	}
	return out
}
