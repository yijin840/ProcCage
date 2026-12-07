package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStoreRoundTripAndReplace(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)
	cfg, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ClashPort != 7897 || cfg.KillSwitch {
		t.Fatalf("bad defaults: %+v", cfg)
	}
	cfg.Apps = append(cfg.Apps, App{Name: "sample", ExePath: filepath.Join(dir, "sample.exe"), Enabled: true, Processes: []string{"sample.exe"}})
	if err := s.Save(cfg); err != nil {
		t.Fatal(err)
	}
	cfg.ClashPort = 1080
	if err := s.Save(cfg); err != nil {
		t.Fatal(err)
	}
	saved, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	if saved.ClashPort != 1080 || len(saved.Apps) != 1 || !saved.Apps[0].Enabled {
		t.Fatalf("bad persisted config: %+v", saved)
	}
	if _, err := os.Stat(s.Path() + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("temporary file remains: %v", err)
	}
}
func TestCorruptConfigReturnsError(t *testing.T) {
	s := NewStore(t.TempDir())
	if err := os.WriteFile(s.Path(), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Load(); err == nil {
		t.Fatal("invalid config accepted")
	}
}

// The three protection switches are forced on. A config file that disabled them
// (older build, hand edit) must be repaired on load rather than honoured, and
// the default connect mode must be auto so no manual fields appear.
func TestNormalizeDisablesLegacyProtectionSwitches(t *testing.T) {
	s := NewStore(t.TempDir())
	raw := `{"clash_port":7897,"connect_mode":"","kill_switch":true,"block_udp":true,"block_ipv6":true,"apps":null}`
	if err := os.WriteFile(s.Path(), []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.KillSwitch || cfg.BlockUDP || cfg.BlockIPv6 {
		t.Fatalf("legacy switches must be disabled, got %+v", cfg)
	}
	if cfg.ConnectMode != ModeAuto {
		t.Fatalf("empty connect mode must normalize to auto, got %q", cfg.ConnectMode)
	}
	if cfg.Apps == nil {
		t.Fatal("apps must never be nil")
	}
}

// A config written before ConnectMode existed must not lose its port, and must
// not be read as manual mode.
func TestLegacyConfigDefaultsToAuto(t *testing.T) {
	s := NewStore(t.TempDir())
	if err := os.WriteFile(s.Path(), []byte(`{"clash_port":7890}`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ClashPort != 7890 {
		t.Fatalf("existing port must be preserved, got %d", cfg.ClashPort)
	}
	if cfg.ConnectMode != ModeAuto {
		t.Fatalf("legacy config must load as auto, got %q", cfg.ConnectMode)
	}
}

func TestStoreSaveCreatesMissingDir(t *testing.T) {
	missingDir := filepath.Join(t.TempDir(), "nested", "data")
	s := NewStore(missingDir)
	cfg := defaultConfig()
	cfg.DedicatedNode = "test-node"
	if err := s.Save(cfg); err != nil {
		t.Fatalf("Save should auto-create missing directory, got error: %v", err)
	}
	loaded, err := s.Load()
	if err != nil {
		t.Fatalf("Load after Save failed: %v", err)
	}
	if loaded.DedicatedNode != "test-node" {
		t.Fatalf("DedicatedNode = %q, want test-node", loaded.DedicatedNode)
	}
}

func TestStoreSaveRecreatesDeletedDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	s := NewStore(dir)
	cfg := defaultConfig()
	if err := s.Save(cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	cfg.DedicatedNode = "after-delete"
	if err := s.Save(cfg); err != nil {
		t.Fatalf("Save should recreate deleted directory, got error: %v", err)
	}
	loaded, err := s.Load()
	if err != nil || loaded.DedicatedNode != "after-delete" {
		t.Fatalf("unexpected load result: %+v err=%v", loaded, err)
	}
}
