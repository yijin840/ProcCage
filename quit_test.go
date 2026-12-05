package main

import (
	"strings"
	"testing"

	"ProcCage/internal/config"
	"ProcCage/internal/fallback"
	"ProcCage/internal/launcher"
)

// A quit attempt with a hosted application must be refused, not silently
// degrade into an exit that deletes the rules protecting it. The refusal is
// returned so the UI can ask for confirmation.
func TestQuitRefusesWhileManagedAppIsHosted(t *testing.T) {
	a := &App{
		cfg:      &config.AppConfig{Apps: []config.App{}},
		managed:  map[string]*launcher.Process{"app": {}},
		firewall: fallback.New(),
		stopCh:   make(chan struct{}),
	}

	err := a.Quit()
	if err == nil {
		t.Fatal("quit must be refused while a managed app is hosted")
	}
	if !strings.Contains(err.Error(), "已保留") {
		t.Fatalf("refusal must say the rules were kept, got %q", err.Error())
	}
	// The app must still be tracked: nothing was torn down.
	if len(a.managed) != 1 {
		t.Fatal("a refused quit must not drop the managed process")
	}
	if a.closing.Load() {
		t.Fatal("a refused quit must not mark the app as closing")
	}
}

// The tray path and the button path must share the same guard. This is the case
// that used to silently do nothing from the tray.
func TestTrayQuitUsesTheSameGuard(t *testing.T) {
	a := &App{
		cfg:      &config.AppConfig{Apps: []config.App{}},
		managed:  map[string]*launcher.Process{"app": {}},
		firewall: fallback.New(),
		stopCh:   make(chan struct{}),
	}
	// requestQuitFromTray must not panic with a nil context and must leave the
	// refusal visible as the transient error.
	a.requestQuitFromTray()
	if got := a.GetState().LastError; !strings.Contains(got, "已保留") {
		t.Fatalf("tray quit did not surface the refusal, got %q", got)
	}
	if len(a.managed) != 1 {
		t.Fatal("tray quit dropped the managed process despite refusing")
	}
}

// With nothing hosted there is no reason to keep the rules, so shutdown is
// allowed to clean them up. Verified through the decision flag rather than by
// touching the real firewall.
func TestShutdownAllowedWhenNothingHosted(t *testing.T) {
	a := &App{
		cfg:      &config.AppConfig{Apps: []config.App{}},
		managed:  map[string]*launcher.Process{},
		firewall: fallback.New(),
		stopCh:   make(chan struct{}),
	}
	if err := a.Quit(); err != nil {
		t.Fatalf("quit with nothing hosted should proceed: %v", err)
	}
	if !a.closing.Load() {
		t.Fatal("quit did not mark the app as closing")
	}
}