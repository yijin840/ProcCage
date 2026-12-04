package engine

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// A harmless stand-in exercises the process supervisor; it is not a proxy or a driver.
func TestManagerStartsAndDetectsUnexpectedExit(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "fake.go")
	code := `package main
import "time"
func main(){ time.Sleep(300*time.Millisecond) }`
	if err := os.WriteFile(src, []byte(code), 0600); err != nil {
		t.Fatal(err)
	}
	build := exec.Command("go", "build", "-o", filepath.Join(dir, "ProxyBridge_CLI.exe"), src)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build fake engine: %v: %s", err, out)
	}
	manager := NewManager(dir, dir)
	if err := manager.Start(filepath.Join(dir, "test.pbprofile")); err != nil {
		t.Fatal(err)
	}
	if !manager.Running() {
		t.Fatal("engine did not start")
	}
	ch, _ := manager.Exited()
	select {
	case why := <-ch:
		if why != ExitCrashed {
			t.Fatalf("unexpected exit: %s", why)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no crash notification")
	}
	if manager.Running() {
		t.Fatal("engine remains running")
	}
}
func TestManagerMissingEngine(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(dir, dir)
	if err := m.Start(filepath.Join(dir, "x.pbprofile")); err == nil {
		t.Fatal("missing engine accepted")
	}
}
