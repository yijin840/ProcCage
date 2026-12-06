package engine

import (
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"

	"ProcCage/internal/config"
)

// sharedTools lists process names that must never receive a firewall rule.
//
// The reason is scope, not convenience. These executables are installed once and
// shared by unrelated software: adding an outbound block for node.exe would cut
// every Node-based tool on the machine, and the same is true of git, python and
// the shell hosts. A rule keyed on such a name can never be attributed to the
// application the user added, so it is refused outright rather than scoped
// cleverly.
var sharedTools = map[string]bool{
	"node.exe":        true,
	"node_repl.exe":   true,
	"git.exe":         true,
	"python.exe":      true,
	"python3.exe":     true,
	"pythonw.exe":     true,
	"cmd.exe":         true,
	"powershell.exe":  true,
	"pwsh.exe":        true,
	"conhost.exe":     true,
	"rundll32.exe":    true,
	"svchost.exe":     true,
	"explorer.exe":    true,
	"wsl.exe":         true,
	"wslhost.exe":     true,
	"bash.exe":        true,
}

// IsSharedTool reports whether a process name is a machine-wide shared
// executable that must never be blocked by name.
func IsSharedTool(name string) bool {
	return sharedTools[strings.ToLower(filepath.Base(name))]
}

// GuardPaths returns the executables that may be blocked for one application.
//
// Two conditions must both hold, and they answer different questions:
//
//   - The path must live inside the application's own installation directory.
//     This bounds the blast radius: a rule can only ever affect software that
//     ships with the application the user chose.
//   - The executable must not be a shared tool by name. This catches the case
//     where an application bundles a copy of node.exe or python.exe at its own
//     path: the directory check passes, but blocking it would still be wrong
//     because the same binary is what the application's own tooling runs, and
//     the name alone cannot prove which caller is affected.
//
// The main executable is always included. Its helpers are included when the
// scan found them, ordered main-first so log output is stable.
func GuardPaths(app config.App, maxDepth int) []string {
	// Walk with the path as configured so a rule names the file the way the
	// user's system does. Only comparisons are case-folded: lowercasing the
	// walk root would write a lowercased program path into every rule.
	root := filepath.Clean(filepath.Dir(app.ExePath))
	rootExe := strings.ToLower(filepath.Base(app.ExePath))

	var out []string
	seen := map[string]bool{}

	add := func(path string) {
		if path == "" || seen[strings.ToLower(path)] {
			return
		}
		seen[strings.ToLower(path)] = true
		out = append(out, path)
	}

	// The main executable is included only when it is not a shared tool.
	// AddApp refuses such a path outright, but this check is the one that matters
	// for a configuration written by an older build or edited by hand: honouring
	// it here would create a machine-wide block under the guise of one app.
	if app.ExePath != "" && !IsSharedTool(app.ExePath) {
		add(app.ExePath)
	}

	var helpers []string
	procNames := append([]string(nil), app.Processes...)
	if app.ScanDir && app.ExePath != "" {
		procNames = append(procNames, ScanProcesses(app.ExePath, maxDepth)...)
	}
	for _, name := range procNames {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		base := strings.ToLower(filepath.Base(name))
		if base == rootExe {
			continue
		}
		// A shared tool is refused by name before any path is considered.
		if IsSharedTool(base) {
			continue
		}
		paths := findInDir(root, base, maxDepth)
		helpers = append(helpers, paths...)
	}

	sort.Slice(helpers, func(i, j int) bool {
		return strings.ToLower(helpers[i]) < strings.ToLower(helpers[j])
	})
	for _, h := range helpers {
		add(h)
	}
	return out
}

// findInDir locates a file by base name under root, bounded by depth.
//
// It walks rather than globbing so a name that appears at several depths still
// resolves to real files only, and so the depth bound is the same one the scan
// used. A name with no match contributes nothing: the process may simply not be
// installed at the guessed path, which is not an error.
func findInDir(root, base string, maxDepth int) []string {
	if root == "" || root == "." {
		return nil
	}
	var out []string
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return nil
		}
		depth := 0
		if rel != "." {
			depth = len(strings.Split(filepath.ToSlash(rel), "/"))
		}
		if d.IsDir() {
			if rel != "." && depth >= maxDepth {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.EqualFold(filepath.Base(path), base) {
			out = append(out, path)
		}
		return nil
	})
	return out
}
// CountRunning counts live processes whose name is in the given lower-case set.
//
// It matches by name rather than by pid because the interesting case is an
// instance the user started before ProcCage, whose pid no handle in this
// process refers to.
func CountRunning(names map[string]bool) int {
	if len(names) == 0 {
		return 0
	}
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return 0
	}
	defer windows.CloseHandle(snapshot)
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	count := 0
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		name := strings.ToLower(windows.UTF16ToString(entry.ExeFile[:]))
		if names[name] {
			count++
		}
	}
	return count
}

// PIDAlive reports whether a process is still running.
func PIDAlive(pid uint32) bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	const stillActive = 259
	return code == stillActive
}
