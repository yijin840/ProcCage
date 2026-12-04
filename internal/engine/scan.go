package engine

import (
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
)

// genericExes lists process names that are excluded from directory scans.
// Generic interpreters and shell hosts are shared by unrelated applications, so
// including them would affect programs outside the managed set.
var genericExes = map[string]bool{
	"node.exe": true, "python.exe": true, "python3.exe": true,
	"git.exe": true, "cmd.exe": true, "powershell.exe": true,
	"explorer.exe": true, "svchost.exe": true, "updater.exe": true,
	"crashpad_handler.exe": false, // Antigravity helper; keep it
}

// IsGenericExe reports whether a process name is excluded from scans.
func IsGenericExe(name string) bool {
	if v, ok := genericExes[strings.ToLower(name)]; ok {
		return v
	}
	return false
}

// ScanProcesses 扫描目标 exe 同目录（含子目录，限深度）下的所有 exe。
// 原 exe 永远排在第一位，其余去重排序，通用进程名排除。
func ScanProcesses(exePath string, maxDepth int) []string {
	dir := filepath.Dir(exePath)
	root := strings.ToLower(filepath.Base(exePath))
	result := []string{filepath.Base(exePath)}
	seen := map[string]bool{root: true}

	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return nil
		}
		if path != dir {
			depth := len(strings.Split(filepath.ToSlash(rel), "/"))
			if d.IsDir() {
				if depth >= maxDepth {
					return filepath.SkipDir
				}
				return nil
			}
			if depth > maxDepth {
				return nil
			}
		}
		if d.IsDir() || !strings.EqualFold(filepath.Ext(path), ".exe") {
			return nil
		}
		name := filepath.Base(path)
		key := strings.ToLower(name)
		if seen[key] || IsGenericExe(name) || key == root {
			return nil
		}
		seen[key] = true
		result = append(result, name)
		return nil
	})

	// 保持第一个为原 exe，其余排序，输出稳定
	rest := result[1:]
	sort.Slice(rest, func(i, j int) bool { return strings.ToLower(rest[i]) < strings.ToLower(rest[j]) })
	return append(result[:1], rest...)
}
