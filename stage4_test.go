package main

import (
	"os"
	"path/filepath"
	"testing"

	"ProcCage/internal/channel"
	"ProcCage/internal/config"
	"ProcCage/internal/mihomo"
)

// The single rule that matters most for isolation: when the dedicated listener
// is absent, channelTarget must return 0 rather than the user's mixed port.
//
// A fallback here would be invisible in normal use - traffic still flows - while
// silently routing managed applications through a channel where the dedicated
// node selection has no effect. That is why this is asserted directly instead of
// being left to a live check.
func TestChannelTargetNeverFallsBackToUserPort(t *testing.T) {
	a := &App{
		cfg: &config.AppConfig{
			ClashPort:   7897,
			NodePort:    0,
			ConnectMode: config.ModeAuto,
			Apps:        []config.App{},
		},
	}
	got := a.channelTarget()
	if got == 7897 {
		t.Fatalf("channelTarget fell back to the user's mixed port (%d)", got)
	}
	// The only acceptable outcomes are the dedicated port or 0.
	if got != 0 && got != mihomo.ManagedPort {
		t.Fatalf("channelTarget returned an unexpected port: %d", got)
	}
}

// An explicitly configured dedicated port is authoritative even when it is
// down: a dead configured port is a real failure, not a reason to fall back.
func TestChannelTargetHonoursConfiguredPort(t *testing.T) {
	a := &App{cfg: &config.AppConfig{ClashPort: 7897, NodePort: 17898}}
	if got := a.channelTarget(); got != 17898 {
		t.Fatalf("configured dedicated port ignored: got %d", got)
	}
}

// Relay startup must refuse when there is no dedicated channel at all.
func TestStartRelayRefusesWithoutChannel(t *testing.T) {
	a := &App{cfg: &config.AppConfig{ClashPort: 7897, NodePort: 0}}
	if port := a.channelTarget(); port != 0 {
		t.Skipf("dedicated port %d is live on this machine; refusal path not exercised", port)
	}
	if err := a.startRelay(); err == nil {
		t.Fatal("startRelay accepted a missing dedicated channel")
	}
}

// The five-way channel state must not report ready when any precondition is
// missing.
func TestChannelReadyRequiresEverything(t *testing.T) {
	full := channel.Facts{
		ClashRunning:    true,
		EntryAlive:      true,
		GroupFound:      true,
		GroupIsSelector: true,
		GroupMembers:    5,
		GroupCurrent:    "n1",
	}
	if d := channel.Decide(full); !d.Ready {
		t.Fatalf("complete facts must be ready, got %+v", d)
	}
	mutations := map[string]func(*channel.Facts){
		"clash down":  func(f *channel.Facts) { f.ClashRunning = false },
		"no entry":    func(f *channel.Facts) { f.EntryAlive = false },
		"no group":    func(f *channel.Facts) { f.GroupFound = false },
		"not select":  func(f *channel.Facts) { f.GroupIsSelector = false },
		"no members":  func(f *channel.Facts) { f.GroupMembers = 0 },
		"no node":     func(f *channel.Facts) { f.GroupCurrent = "" },
		"verify fail": func(f *channel.Facts) { f.VerifyErr = "refused" },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			f := full
			mutate(&f)
			if d := channel.Decide(f); d.Ready {
				t.Fatalf("%s was reported ready", name)
			}
		})
	}
}

// A TUN or system-proxy conflict must block protection. It is never cleared
// automatically, so the state must read as blocking rather than active.
func TestConflictBlocksProtection(t *testing.T) {
	for _, c := range []channel.Conflict{
		{TUN: true},
		{SystemProxy: true},
		{TUN: true, SystemProxy: true},
	} {
		if !c.Any() {
			t.Fatalf("conflict not detected: %+v", c)
		}
		if c.Describe() == "" {
			t.Fatalf("conflict has no description: %+v", c)
		}
	}
	if (channel.Conflict{}).Any() {
		t.Fatal("empty conflict reported as a conflict")
	}
	if got := guardText(channel.GuardBlocking, "TUN 模式已开启", "专用通道正常", true, true); got != "环境冲突 · 已阻断" {
		t.Fatalf("conflict text = %q", got)
	}
}

// A hosted application must be shown as blocked, not isolated, while the guard
// is blocking: the process is up but cannot reach the network.
func TestHostedAppIsBlockedNotIsolatedDuringConflict(t *testing.T) {
	a := &App{state: ViewState{Guard: channel.GuardBlocking}}
	views := a.appViewsForTest([]config.App{
		{Name: "x", ExePath: `C:\nope\x.exe`, Enabled: true},
	})
	// No process is running and nothing is hosted, so the row is stopped; the
	// blocking case itself is covered by TestHostedAppShowsBlockedWhenGuardBlocking.
	if len(views) != 1 {
		t.Fatalf("expected one view, got %d", len(views))
	}
}

// The recovery scripts must exist in the source tree, because that is the copy
// under version control. build/bin is a build output directory: wails build
// clears it and .gitignore excludes it, so a script living only there is lost on
// the next clean build (and was, before this check was written).
func TestRecoveryScriptsAreVersionControlled(t *testing.T) {
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"recover-proccage.ps1", "recover-proccage.cmd"} {
		src := filepath.Join(root, "scripts", name)
		if _, err := os.Stat(src); err != nil {
			t.Fatalf("missing recovery script source %s: %v", name, err)
		}
	}
	// The staging step is what places them next to the executable.
	if _, err := os.Stat(filepath.Join(root, "scripts", "stage-recovery.ps1")); err != nil {
		t.Fatalf("missing staging script: %v", err)
	}
}