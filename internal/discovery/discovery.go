package discovery

import (
	"ProcCage/internal/config"
	"golang.org/x/sys/windows"
	"os"
	"path/filepath"
	"strings"
	"unsafe"
)

// Running discovers only known applications with identifiable executable paths.
// It does not attempt to infer that generic interpreters belong to a process tree.
func Running() []config.App {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(snapshot)
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	var out []config.App
	seen := map[string]bool{}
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
		if ok && !seen[app.Name] {
			seen[app.Name] = true
			out = append(out, app)
		}
	}
	// Antigravity may be installed but not currently running.
	for _, root := range []string{os.Getenv("LOCALAPPDATA"), os.Getenv("ProgramFiles")} {
		if root == "" {
			continue
		}
		for _, rel := range []string{filepath.Join("Programs", "Antigravity", "Antigravity.exe"), filepath.Join("Antigravity", "Antigravity.exe")} {
			path := filepath.Join(root, rel)
			if info, err := os.Stat(path); err == nil && !info.IsDir() && !seen["Antigravity"] {
				app, _ := Classify(path)
				seen[app.Name] = true
				out = append(out, app)
			}
		}
	}
	return out
}
func Classify(path string) (config.App, bool) {
	name := strings.ToLower(filepath.Base(path))
	lower := strings.ToLower(filepath.ToSlash(path))
	switch {
	case name == "chatgpt.exe" && strings.Contains(lower, "openai.codex_"):
		return config.App{Name: "Codex 桌面", ExePath: path, Enabled: true, Processes: []string{"ChatGPT.exe"}}, true
	case name == "codex.exe" && strings.Contains(lower, "openai.codex_"):
		return config.App{Name: "Codex 服务", ExePath: path, Enabled: true, Processes: []string{"codex.exe", "codex-code-mode-host.exe", "node_repl.exe"}}, true
	case name == "antigravity.exe":
		return config.App{Name: "Antigravity", ExePath: path, Enabled: true, ScanDir: true, Processes: []string{filepath.Base(path)}}, true
	}
	return config.App{}, false
}
