package main

import (
	"ProcCage/internal/config"
	"ProcCage/internal/launcher"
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

// Contract change: ApplyState was a public method that started the relay and
// installed guard rules directly, bypassing the unified gate. It has been
// deleted rather than kept alongside the gate, because a second path that can
// open the network on its own is exactly the bypass PC-01 forbids.
//
// The behaviour this test guards is unchanged in substance: nothing may reopen
// the channel after shutdown. It is now asserted through the remaining entry
// point, reconcile, which must not start a relay once closing is set.
func TestReconcileDoesNotStartAfterQuit(t *testing.T) {
	app := &App{
		cfg:      &config.AppConfig{Apps: []config.App{}},
		firewall: &fakeFirewall{},
		managed:  map[string]*launcher.Process{},
		stopCh:   make(chan struct{}),
	}
	app.closing.Store(true)

	// The guard must be real, not incidental: startRelay is the one place that
	// opens the listener, so it is asserted directly rather than hoping the
	// absence of a dedicated port hides the problem.
	if err := app.startRelay(); err == nil {
		t.Fatal("startRelay accepted a call after shutdown")
	}
	if app.relay != nil {
		t.Fatal("a relay was created after shutdown")
	}

	app.reconcile()
	if app.relay != nil {
		t.Fatal("reconcile started a relay after shutdown")
	}
}

func TestDecideMode(t *testing.T) {
	cases := []struct {
		name       string
		alive      bool
		killSwitch bool
		lockedIP   string
		egressIP   string
		latched    bool
		wantMode   string
		wantBadge  string
		wantLatch  bool
	}{
		{"upstream down with kill switch", false, true, "", "", false, "offline", "代理离线", false},
		{"upstream down without kill switch", false, false, "", "", false, "offline", "Clash 未运行", false},
		// No lock configured means there is nothing to verify, so the channel is
		// reported by its real name. The old "规则未验证" text was removed by the
		// frozen spec because it read as a defect on a working channel.
		{"alive and unlocked", true, true, "", "", false, "online", "专用通道正常", false},
		{"locked but probe failed", true, true, "1.2.3.4", "", false, "offline", "出口检测失败", false},
		{"locked and matching", true, true, "1.2.3.4", "1.2.3.4", false, "online", "出口已锁定", false},
		{"locked and drifted", true, true, "1.2.3.4", "5.6.7.8", false, "drift", "IP 漂移", true},
		{"drift stays latched after relock probe", true, true, "1.2.3.4", "1.2.3.4", true, "drift", "IP 漂移", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mode, badge, latch := decideMode(c.alive, c.killSwitch, c.lockedIP, c.egressIP, c.latched)
			if mode != c.wantMode || badge != c.wantBadge || latch != c.wantLatch {
				t.Fatalf("decideMode(%v,%v,%q,%q,%v) = (%q,%q,%v), want (%q,%q,%v)",
					c.alive, c.killSwitch, c.lockedIP, c.egressIP, c.latched,
					mode, badge, latch, c.wantMode, c.wantBadge, c.wantLatch)
			}
		})
	}
}

// A failed egress probe must never be treated as a healthy lock.
func TestDecideModeProbeFailureIsNotOnline(t *testing.T) {
	mode, _, _ := decideMode(true, true, "1.2.3.4", "", false)
	if mode == "online" {
		t.Fatal("probe failure must not yield online")
	}
}

// With the inline hook the guard block is permanent, so the old conditional
// contract is gone. What must still hold is that a launch is refused when the
// hook DLL is absent: letting the process run unhooked would mean a direct
// connection.
func TestLaunchAppRefusedWithoutHookDLL(t *testing.T) {
	app := &App{cfg: &config.AppConfig{Apps: []config.App{{Name: "x", Enabled: true, ExePath: "x.exe"}}}, managed: map[string]*launcher.Process{}}
	if _, err := app.LaunchApp("x"); err == nil {
		t.Fatal("launch must be refused when no hook DLL is configured")
	}
}

func TestLaunchAppRefusedForUnknownApp(t *testing.T) {
	app := &App{cfg: &config.AppConfig{Apps: []config.App{}}, managed: map[string]*launcher.Process{}}
	if _, err := app.LaunchApp("missing"); err == nil {
		t.Fatal("launch must be refused for an unknown application")
	}
}
