package engine

import (
	"ProcCage/internal/config"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestProfileOrdersIPv6BlockBeforeProxy(t *testing.T) {
	cfg := &config.AppConfig{ClashPort: 7890, BlockUDP: true, BlockIPv6: true, Apps: []config.App{{Enabled: true, Processes: []string{"main.exe", "helper.exe"}}}}
	path, err := RenderProfile(t.TempDir(), cfg, ModeOnline)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var p Profile
	if err = json.Unmarshal(b, &p); err != nil {
		t.Fatal(err)
	}
	if len(p.ProxyRules) != 3 || p.ProxyRules[0].TargetHosts != "::/0" || p.ProxyRules[0].Action != "BLOCK" || p.ProxyRules[1].Action != "PROXY" || p.ProxyRules[2].Protocol != "UDP" {
		t.Fatalf("unexpected rules: %+v", p.ProxyRules)
	}
	path, err = RenderProfile(t.TempDir(), cfg, ModeBlocked)
	if err != nil {
		t.Fatal(err)
	}
	b, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(b, &p); err != nil {
		t.Fatal(err)
	}
	if len(p.ProxyRules) != 1 || p.ProxyRules[0].Action != "BLOCK" || p.ProxyRules[0].Protocol != "BOTH" {
		t.Fatalf("unexpected blocked rules: %+v", p.ProxyRules)
	}
}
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
