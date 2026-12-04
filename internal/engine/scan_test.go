package engine

import (
	"os"
	"path/filepath"
	"testing"
)

func TestScanProcesses(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"app.exe", "node.exe", filepath.Join("sub", "helper.exe")} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	got := ScanProcesses(filepath.Join(dir, "app.exe"), 3)
	if len(got) != 2 || got[0] != "app.exe" || got[1] != "helper.exe" {
		t.Fatalf("unexpected scan: %v", got)
	}
}

// The original executable must always come first, regardless of scan order.
func TestScanProcessesPutsMainFirst(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"zzz.exe", "aaa.exe", "main.exe"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	got := ScanProcesses(filepath.Join(dir, "main.exe"), 3)
	if len(got) == 0 || got[0] != "main.exe" {
		t.Fatalf("main executable must be first: %v", got)
	}
}

func TestIsGenericExe(t *testing.T) {
	for _, name := range []string{"node.exe", "NODE.EXE", "python.exe", "cmd.exe"} {
		if !IsGenericExe(name) {
			t.Errorf("%s should be generic", name)
		}
	}
	for _, name := range []string{"Antigravity.exe", "codex.exe", "crashpad_handler.exe"} {
		if IsGenericExe(name) {
			t.Errorf("%s should not be generic", name)
		}
	}
}
