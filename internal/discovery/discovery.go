package discovery

import (
	"ProcCage/internal/config"
	"golang.org/x/sys/windows"
	"os"
	"path/filepath"
	"strings"
	"unsafe"
)

func runningKnown() ([]config.App, map[string]bool) {
	seen := map[string]bool{}
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, seen
	}
	defer windows.CloseHandle(snapshot)
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	var out []config.App
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		handle, e := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, entry.ProcessID)
		if e != nil {
			continue
		}
		buf := make([]uint16, 32768)
		n := uint32(len(buf))
		e = windows.QueryFullProcessImageName(handle, 0, &buf[0], &n)
		windows.CloseHandle(handle)
		if e != nil {
			continue
		}
		path := windows.UTF16ToString(buf[:n])
		app, ok := Classify(path)
		key := strings.ToLower(app.PackageFamily + "|" + app.ExePath)
		if app.PackageFamily != "" {
			key = strings.ToLower(app.PackageFamily)
		}
		if ok && !seen[key] {
			seen[key] = true
			out = append(out, app)
		}
	}
	return out, seen
}

// Running discovers running desktop applications (plus known installed entries)
// with identifiable executable paths.
func Running() []config.App {
	out, seen := runningKnown()
	// Antigravity may be installed but not currently running.
	for _, root := range []string{os.Getenv("LOCALAPPDATA"), os.Getenv("ProgramFiles")} {
		if root == "" {
			continue
		}
		for _, rel := range []string{filepath.Join("Programs", "Antigravity", "Antigravity.exe"), filepath.Join("Antigravity", "Antigravity.exe")} {
			path := filepath.Join(root, rel)
			if info, err := os.Stat(path); err == nil && !info.IsDir() {
				app, _ := Classify(path)
				key := dedupKey(app)
				if !seen[key] {
					seen[key] = true
					out = append(out, app)
				}
			}
		}
	}
	// Discover any currently running user desktop applications with visible windows.
	out = append(out, discoverRunningDesktopApps(seen)...)
	return out
}
func Classify(path string) (config.App, bool) {
	name := strings.ToLower(filepath.Base(path))
	lower := strings.ToLower(filepath.ToSlash(path))
	switch {
	case (name == "chatgpt.exe" || name == "codex.exe") && strings.Contains(lower, "openai.codex_"):
		family := PackageFamily(path)
		if name == "codex.exe" {
			p := filepath.Join(filepath.Dir(path), "ChatGPT.exe")
			if _, err := os.Stat(p); err != nil {
				return config.App{}, false
			}
			path = p
		}
		return config.App{Name: "Codex", ExePath: path, PackageFamily: family, Enabled: true, ScanDir: true, Processes: []string{"ChatGPT.exe", "Codex.exe", "codex.exe", "codex-code-mode-host.exe"}}, true
	case name == "antigravity.exe":
		return config.App{Name: "Antigravity", ExePath: path, Enabled: true, ScanDir: true, Processes: []string{filepath.Base(path)}}, true
	}
	return config.App{}, false
}

// PackageFamily extracts the stable name and publisher ID from an MSIX path.
func PackageFamily(path string) string {
	partsPath := strings.Split(filepath.ToSlash(path), "/")
	for i, part := range partsPath {
		if i == 0 || !strings.EqualFold(partsPath[i-1], "WindowsApps") {
			continue
		}
		parts := strings.Split(part, "_")
		if len(parts) >= 5 && parts[0] != "" && parts[len(parts)-1] != "" {
			return strings.ToLower(parts[0] + "_" + parts[len(parts)-1])
		}
	}
	return ""
}

// ResolvePackageEntry finds the same entry after an MSIX version update.
func ResolvePackageEntry(path, family string) string {
	if family == "" {
		return path
	}
	if _, err := os.Stat(path); err == nil {
		return path
	}
	// WindowsApps may not permit directory enumeration. An already-running
	// instance supplies the current entry path without requiring package scans.
	known, _ := runningKnown()
	for _, app := range known {
		if strings.EqualFold(app.PackageFamily, family) && strings.EqualFold(filepath.Base(app.ExePath), filepath.Base(path)) {
			return app.ExePath
		}
	}
	parts := strings.Split(filepath.Clean(path), string(filepath.Separator))
	for i := 1; i < len(parts); i++ {
		if !strings.EqualFold(parts[i-1], "WindowsApps") {
			continue
		}
		root := strings.Join(parts[:i], string(filepath.Separator))
		matches, _ := filepath.Glob(filepath.Join(root, "*", filepath.Join(parts[i+1:]...)))
		for j := len(matches) - 1; j >= 0; j-- {
			if strings.EqualFold(PackageFamily(matches[j]), family) {
				return matches[j]
			}
		}
	}
	return path
}
