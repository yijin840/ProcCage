//go:build windows

package discovery

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"ProcCage/internal/config"
	"ProcCage/internal/engine"
	"golang.org/x/sys/windows"
)

var (
	user32DLL             = windows.NewLazySystemDLL("user32.dll")
	procEnumWindows       = user32DLL.NewProc("EnumWindows")
	procIsWindowVisible   = user32DLL.NewProc("IsWindowVisible")
	procGetWindowTextLenW = user32DLL.NewProc("GetWindowTextLengthW")
	procGetWindowLongPtrW = user32DLL.NewProc("GetWindowLongPtrW")
	procGetWindowThreadId = user32DLL.NewProc("GetWindowThreadProcessId")

	enumWinMu   sync.Mutex
	enumWinPIDs map[uint32]bool
	enumWinCB   = syscall.NewCallback(func(hwnd uintptr, _ uintptr) uintptr {
		vis, _, _ := procIsWindowVisible.Call(hwnd)
		if vis == 0 {
			return 1
		}
		exStyle, _, _ := procGetWindowLongPtrW.Call(hwnd, gwlExStyle)
		if exStyle&wsExToolWindow != 0 {
			return 1
		}
		titleLen, _, _ := procGetWindowTextLenW.Call(hwnd)
		if titleLen == 0 {
			return 1
		}
		var pid uint32
		procGetWindowThreadId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
		if pid != 0 && enumWinPIDs != nil {
			enumWinPIDs[pid] = true
		}
		return 1
	})
)

const (
	gwlExStyle     = ^uintptr(19) // -20 (GWL_EXSTYLE)
	wsExToolWindow = 0x00000080
)

// visibleDesktopPIDs returns the set of process IDs that currently own at least
// one visible, titled, non-tool top-level window on the user's desktop.
// It reuses a single package-level EnumWindows callback so repeated calls never
// exhaust Go's 2000-slot Windows syscall callback table.
func visibleDesktopPIDs() map[uint32]bool {
	enumWinMu.Lock()
	defer enumWinMu.Unlock()
	pids := map[uint32]bool{}
	enumWinPIDs = pids
	procEnumWindows.Call(enumWinCB, 0)
	enumWinPIDs = nil
	return pids
}

func isExcludedGenericApp(exePath string) bool {
	if exePath == "" {
		return true
	}
	clean := filepath.Clean(exePath)
	lower := strings.ToLower(clean)
	base := strings.ToLower(filepath.Base(clean))

	if !strings.HasSuffix(base, ".exe") {
		return true
	}
	if engine.IsSharedTool(clean) {
		return true
	}

	// Exclude Windows OS directories (System32, SystemApps, Explorer, Shell hosts, etc.).
	if winDir := os.Getenv("SystemRoot"); winDir != "" {
		prefix := strings.ToLower(filepath.Clean(winDir)) + string(os.PathSeparator)
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}

	// Exclude ProcCage itself, Clash/Mihomo cores, and common Windows system shells.
	switch base {
	case "proccage.exe", "proccagehelper.exe",
		"clash-verge.exe", "verge-mihomo.exe", "mihomo.exe", "mihomo-alpha.exe",
		"clash.exe", "clash-meta.exe",
		"explorer.exe", "applicationframehost.exe", "textinputhost.exe",
		"shellexperiencehost.exe", "startmenuexperiencehost.exe", "searchhost.exe",
		"taskmgr.exe", "systemsettings.exe", "lockapp.exe", "nvidia overlay.exe":
		return true
	}
	return false
}

// discoverRunningDesktopApps collects currently running user desktop applications
// (beyond the known Codex/Antigravity shortcuts) using visible top-level windows
// so any ordinary Windows application can be picked directly from the Add page.
func discoverRunningDesktopApps(seen map[string]bool) []config.App {
	pids := visibleDesktopPIDs()
	if len(pids) == 0 {
		return nil
	}
	var extra []config.App
	for pid := range pids {
		handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
		if err != nil {
			continue
		}
		buf := make([]uint16, 32768)
		n := uint32(len(buf))
		err = windows.QueryFullProcessImageName(handle, 0, &buf[0], &n)
		windows.CloseHandle(handle)
		if err != nil || n == 0 {
			continue
		}
		path := filepath.Clean(windows.UTF16ToString(buf[:n]))
		if isExcludedGenericApp(path) {
			continue
		}
		if app, ok := Classify(path); ok {
			key := dedupKey(app)
			if !seen[key] {
				seen[key] = true
				extra = append(extra, app)
			}
			continue
		}
		family := PackageFamily(path)
		app := config.App{
			Name:          DisplayName(path),
			ExePath:       path,
			PackageFamily: family,
			Enabled:       true,
			ScanDir:       true,
			Processes:     []string{filepath.Base(path)},
		}
		key := dedupKey(app)
		if !seen[key] {
			seen[key] = true
			extra = append(extra, app)
		}
	}
	sort.Slice(extra, func(i, j int) bool {
		return strings.ToLower(extra[i].Name) < strings.ToLower(extra[j].Name)
	})
	return extra
}

func dedupKey(app config.App) string {
	if app.PackageFamily != "" {
		return strings.ToLower(app.PackageFamily)
	}
	return strings.ToLower("|" + filepath.Clean(app.ExePath))
}
