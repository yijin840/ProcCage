package main

import (
	"errors"
	"os"
	"testing"

	"ProcCage/internal/config"
	"ProcCage/internal/launcher"
)

func TestQuitDoesNotTouchFirewallOrRequireAppsToStop(t *testing.T) {
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeFirewall{removeErr: errors.New("must not be called")}
	a := &App{cfg: &config.AppConfig{Apps: []config.App{{Name: "current", ExePath: path, Enabled: true}}}, managed: map[string]*launcher.Process{"app": {}}, firewall: f, stopCh: make(chan struct{})}
	if err := a.Quit(); err != nil {
		t.Fatal(err)
	}
	if !a.closing.Load() {
		t.Fatal("quit did not complete")
	}
	if _, _, removed := f.counters(); removed != 0 {
		t.Fatal("quit touched firewall rules")
	}
}

func TestDisableAndRemoveDoNotStopRunningApp(t *testing.T) {
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	store := config.NewStore(t.TempDir())
	f := &fakeFirewall{}
	a := &App{cfg: &config.AppConfig{Apps: []config.App{{Name: "current", ExePath: path, Enabled: true}}}, store: store, firewall: f, stopCh: make(chan struct{})}
	a.ToggleApp("current", false)
	if a.cfg.Apps[0].Enabled {
		t.Fatal("app was not disabled")
	}
	if _, err := a.RemoveApp("current"); err != nil {
		t.Fatal(err)
	}
	if len(a.cfg.Apps) != 0 {
		t.Fatal("app was not removed")
	}
	if _, _, removed := f.counters(); removed != 0 {
		t.Fatal("operation touched firewall rules")
	}
}
