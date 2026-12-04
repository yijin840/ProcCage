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
	if cfg.ClashPort != 7890 || !cfg.KillSwitch {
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
