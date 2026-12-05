package engine

import (
	"os"
	"path/filepath"
	"testing"

	"ProcCage/internal/config"
)

// touch creates a file, making parent directories as needed.
func touch(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// A dedicated helper shipped inside the application directory may be blocked:
// it belongs to the app and nothing else runs it.
func TestGuardPathsIncludesAppLocalHelper(t *testing.T) {
	dir := t.TempDir()
	main := filepath.Join(dir, "Antigravity.exe")
	helper := filepath.Join(dir, "resources", "bin", "language_server.exe")
	touch(t, main)
	touch(t, helper)

	paths := GuardPaths(config.App{
		ExePath:   main,
		Processes: []string{"Antigravity.exe", "language_server.exe"},
	}, 3)

	if len(paths) != 2 {
		t.Fatalf("want main + helper, got %v", paths)
	}
	if paths[0] != main {
		t.Fatalf("main executable must come first, got %v", paths)
	}
	if paths[1] != helper {
		t.Fatalf("helper not resolved: got %v", paths)
	}
}

// This is the boundary the frozen spec calls out: shared interpreters are
// excluded even when they physically sit inside the application directory.
func TestGuardPathsExcludesSharedTools(t *testing.T) {
	dir := t.TempDir()
	main := filepath.Join(dir, "app.exe")
	touch(t, main)
	// A bundled copy at the app's own path: the directory check would pass.
	touch(t, filepath.Join(dir, "node.exe"))
	touch(t, filepath.Join(dir, "bin", "python.exe"))
	touch(t, filepath.Join(dir, "git.exe"))

	paths := GuardPaths(config.App{
		ExePath:   main,
		Processes: []string{"node.exe", "python.exe", "git.exe"},
	}, 3)

	for _, p := range paths {
		switch filepath.Base(p) {
		case "node.exe", "python.exe", "git.exe":
			t.Fatalf("shared tool must never be guarded: %s", p)
		}
	}
	if len(paths) != 1 || paths[0] != main {
		t.Fatalf("only the main executable is expected, got %v", paths)
	}
}

func TestIsSharedTool(t *testing.T) {
	for _, n := range []string{"node.exe", "NODE.EXE", `C:\x\pwsh.exe`, "python.exe", "conhost.exe"} {
		if !IsSharedTool(n) {
			t.Fatalf("%q must be treated as a shared tool", n)
		}
	}
	for _, n := range []string{"language_server.exe", "Antigravity.exe", "hook64.dll"} {
		if IsSharedTool(n) {
			t.Fatalf("%q must not be treated as a shared tool", n)
		}
	}
}

// A process name that is not installed must not invent a path.
func TestGuardPathsSkipsMissingHelper(t *testing.T) {
	dir := t.TempDir()
	main := filepath.Join(dir, "app.exe")
	touch(t, main)

	paths := GuardPaths(config.App{
		ExePath:   main,
		Processes: []string{"app.exe", "ghost.exe"},
	}, 3)
	if len(paths) != 1 {
		t.Fatalf("missing helper must contribute nothing, got %v", paths)
	}
}

// Paths outside the application directory are never returned, even if named.
func TestGuardPathsIgnoresOutsidePaths(t *testing.T) {
	dir := t.TempDir()
	other := t.TempDir()
	main := filepath.Join(dir, "app.exe")
	touch(t, main)
	touch(t, filepath.Join(other, "tool.exe"))

	paths := GuardPaths(config.App{
		ExePath: main,
		// An absolute path in the process list must not be honoured as a name
		// to search: only base names inside the app directory are considered.
		Processes: []string{filepath.Join(other, "tool.exe")},
	}, 3)
	for _, p := range paths {
		if filepath.Dir(p) == other {
			t.Fatalf("path outside the app directory was guarded: %s", p)
		}
	}
}
// A shared interpreter configured as the main executable must not produce a
// rule. AddApp refuses it, but a hand-edited or older config can still name it,
// and blocking node.exe by path would cut every program using that copy.
func TestGuardPathsSkipsSharedMainExecutable(t *testing.T) {
	dir := t.TempDir()
	node := filepath.Join(dir, "node.exe")
	touch(t, node)

	paths := GuardPaths(config.App{
		ExePath:   node,
		Processes: []string{"node.exe"},
	}, 3)

	if len(paths) != 0 {
		t.Fatalf("shared interpreter produced guard rules: %v", paths)
	}
}
