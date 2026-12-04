package main

import (
	"ProcCage/internal/config"
	"os"
	"path/filepath"
	"testing"
)

func TestManagedPathsIncludesScannedHelpers(t *testing.T) {
	dir := t.TempDir()
	main := filepath.Join(dir, "app.exe")
	helper := filepath.Join(dir, "sub", "helper.exe")
	if err := os.MkdirAll(filepath.Dir(helper), 0755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{main, helper} {
		if err := os.WriteFile(p, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	paths := managedPaths(&config.AppConfig{Apps: []config.App{{Enabled: true, ExePath: main, ScanDir: true, Processes: []string{"app.exe", "helper.exe"}}}})
	if len(paths) != 2 || paths[0] != main || paths[1] != helper {
		t.Fatalf("unexpected paths: %v", paths)
	}
}

func TestApplyStateDoesNotStartAfterQuit(t *testing.T) {
	app := &App{}
	app.closing.Store(true)
	if err := app.ApplyState("online"); err == nil {
		t.Fatal("rule update accepted after shutdown")
	}
}
