//go:build windows

package discovery

import (
	"os"
	"testing"
)

func TestDisplayNameForEdgeExecutable(t *testing.T) {
	edgeExe := `C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`
	if _, err := os.Stat(edgeExe); err != nil {
		t.Skip("Microsoft Edge not installed on this machine")
	}
	got := DisplayName(edgeExe)
	if got != "Microsoft Edge" {
		t.Fatalf("DisplayName(%q) = %q, want %q", edgeExe, got, "Microsoft Edge")
	}
}
