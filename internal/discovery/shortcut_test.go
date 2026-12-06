//go:build windows

package discovery

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveShortcutTarget(t *testing.T) {
	dir := t.TempDir()
	targetExe := filepath.Join(dir, "DemoApp.exe")
	if err := os.WriteFile(targetExe, []byte("MZ"), 0o600); err != nil {
		t.Fatal(err)
	}
	lnkPath := filepath.Join(dir, "DemoApp.lnk")
	script := fmt.Sprintf(`$s=(New-Object -ComObject WScript.Shell).CreateShortcut('%s'); $s.TargetPath='%s'; $s.Arguments='--do-not-run'; $s.Save()`,
		strings.ReplaceAll(lnkPath, `'`, `''`), strings.ReplaceAll(targetExe, `'`, `''`))
	if out, err := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script).CombinedOutput(); err != nil {
		t.Fatalf("create shortcut failed: %v (%s)", err, string(out))
	}

	got, err := ResolveShortcutTarget(lnkPath)
	if err != nil {
		t.Fatalf("ResolveShortcutTarget failed: %v", err)
	}
	if !strings.EqualFold(got, targetExe) {
		t.Fatalf("got %q, want %q", got, targetExe)
	}

	// Non-exe shortcut must be rejected.
	txtFile := filepath.Join(dir, "readme.txt")
	_ = os.WriteFile(txtFile, []byte("hi"), 0o600)
	badLnk := filepath.Join(dir, "bad.lnk")
	script2 := fmt.Sprintf(`$s=(New-Object -ComObject WScript.Shell).CreateShortcut('%s'); $s.TargetPath='%s'; $s.Save()`,
		strings.ReplaceAll(badLnk, `'`, `''`), strings.ReplaceAll(txtFile, `'`, `''`))
	if out, err := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script2).CombinedOutput(); err != nil {
		t.Fatalf("create bad shortcut failed: %v (%s)", err, string(out))
	}
	if _, err := ResolveShortcutTarget(badLnk); err == nil {
		t.Fatal("expected error for shortcut pointing to non-.exe file")
	}

	// If real Public Desktop Microsoft Edge shortcut exists, verify it resolves cleanly.
	const realEdgeLnk = `C:\Users\Public\Desktop\Microsoft Edge.lnk`
	if _, err := os.Stat(realEdgeLnk); err == nil {
		resolved, err := ResolveShortcutTarget(realEdgeLnk)
		if err != nil {
			t.Fatalf("ResolveShortcutTarget(%q) failed: %v", realEdgeLnk, err)
		}
		t.Logf("real Edge shortcut resolved to: %s", resolved)
		if !strings.EqualFold(filepath.Base(resolved), "msedge.exe") {
			t.Fatalf("expected msedge.exe, got %q", resolved)
		}
	}
}
