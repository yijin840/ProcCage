package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"ProcCage/internal/channel"
	"ProcCage/internal/config"
	"ProcCage/internal/fallback"
	"ProcCage/internal/launcher"
)

// newTestApp builds an App with a fake firewall so tests do not pay for a
// PowerShell process on every call.
func newTestApp() (*App, *fakeFirewall) {
	fw := &fakeFirewall{}
	return &App{
		cfg:      &config.AppConfig{Apps: []config.App{}},
		firewall: fw,
		managed:  map[string]*launcher.Process{},
		stopCh:   make(chan struct{}),
	}, fw
}

// appWithRealExe creates an application entry whose executable exists, because
// GuardPaths resolves real files and an invented path yields no guard paths.
func appWithRealExe(t *testing.T) config.App {
	t.Helper()
	dir := t.TempDir()
	exe := filepath.Join(dir, "sample.exe")
	if err := os.WriteFile(exe, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return config.App{Name: "sample", ExePath: exe, Enabled: true, Processes: []string{"sample.exe"}}
}

// PC-01: a periodic refresh with everything still valid must not tear down live
// connections.
//
// The gate is only touched on a transition, so repeated reconciles with the same
// input must not call Pause again. Pause is reached through pauseRelay, and the
// observable proxy for "the gate was re-driven" is that the open/close decisions
// stay constant while the inputs do.
func TestReconcileDoesNotFlapTheGateWhenStateIsStable(t *testing.T) {
	a, _ := newTestApp()

	a.reconcile()
	first := a.gateOpen

	for i := 0; i < 5; i++ {
		a.reconcile()
		if a.gateOpen != first {
			t.Fatalf("gate flapped on pass %d: %v -> %v", i, first, a.gateOpen)
		}
	}
}

// PC-01: the decision order is "judge everything, then act". When the firewall
// cannot be verified the gate must stay shut even though the channel itself
// looks fine - the old order opened the relay first and found this out later.
func TestUnverifiableFirewallKeepsTheGateShut(t *testing.T) {
	a, fw := newTestApp()
	fw.verifyErr = errFirewallDown

	a.reconcile()

	if a.state.ChannelReady {
		t.Fatal("an unverifiable firewall must not report the channel ready")
	}
	if a.state.Guard == channel.GuardActive {
		t.Fatal("guard must not be reported active when the block is unverified")
	}
	if a.gateOpen {
		t.Fatal("the gate was opened on unverified protection")
	}
}

// PC-02: not being able to check is reported as an error, not as a confirmed
// block. Claiming "已阻断" without proof is the false green light this build
// removes.
//
// The assertion is on the pure decision function. Driving it through reconcile
// would need a live Clash on the dedicated port, which belongs to the
// real-machine acceptance run rather than to a unit test.
func TestFirewallCannotVerifyIsGuardErrorNotBlocking(t *testing.T) {
	// Channel ready, no conflict, no drift, but not allowed (firewall unknown).
	if got := decideGuardState(channel.Conflict{}, true, false, false); got != channel.GuardError {
		t.Fatalf("want guard error, got %q", got)
	}
	// A conflict is a decision to refuse, so it stays blocking.
	if got := decideGuardState(channel.Conflict{TUN: true}, true, false, false); got != channel.GuardBlocking {
		t.Fatalf("a conflict must report blocking, got %q", got)
	}
	// Everything allowed is active.
	if got := decideGuardState(channel.Conflict{}, true, false, true); got != channel.GuardActive {
		t.Fatalf("want active, got %q", got)
	}
	// Drift is an active refusal.
	if got := decideGuardState(channel.Conflict{}, true, true, false); got != channel.GuardBlocking {
		t.Fatalf("drift must report blocking, got %q", got)
	}
}

// A firewall that cannot be checked must still leave the gate shut, so the
// unverifiable case is not merely a display decision.
func TestUnverifiableFirewallIsNotAllowed(t *testing.T) {
	a, fw := newTestApp()
	// A configured application is required: with no paths there is nothing to
	// verify, and installAndVerifyGuard correctly returns early.
	a.cfg.Apps = []config.App{appWithRealExe(t)}
	// "Cannot verify" is a specific classification, not any error: the
	// production code matches fallback.ErrCannotVerify so that a confirmed
	// failure and an inability to check stay distinguishable.
	fw.verifyErr = fmt.Errorf("%w: 需要管理员权限", fallback.ErrCannotVerify)
	_, unknown := a.installAndVerifyGuard()
	if !unknown {
		t.Fatal("an unverifiable firewall must be classified as unknown")
	}

	// A plain error is a confirmed failure and must not be classified as unknown.
	a2, fw2 := newTestApp()
	a2.cfg.Apps = []config.App{appWithRealExe(t)}
	fw2.verifyErr = errFirewallNotInForce
	if _, unknown2 := a2.installAndVerifyGuard(); unknown2 {
		t.Fatal("a confirmed failure must not be classified as unknown")
	}
}

// PC-10: a configuration that could not be parsed is a distinct state. It must
// refuse launches outright and must never be read as "no applications
// configured", which would let the rules be deleted.
func TestBrokenConfigRefusesLaunchAndKeepsRules(t *testing.T) {
	a, fw := newTestApp()
	a.configBroken = true
	a.configError = "解析失败"

	a.reconcile()

	if a.state.ChannelReady {
		t.Fatal("a broken config must not report the channel ready")
	}
	if a.state.LaunchBlockReason == "" {
		t.Fatal("a broken config must explain why launch is blocked")
	}

	ensure, _, remove := fw.counters()
	if remove > 0 {
		t.Fatalf("rules were removed under a broken config (remove calls: %d)", remove)
	}
	_ = ensure

	errText, unknown := a.installAndVerifyGuard()
	if errText == "" {
		t.Fatal("broken config should report a guard error")
	}
	if !unknown {
		t.Fatal("broken config must be classified as unverifiable, not a confirmed failure")
	}
}

// PC-02: a confirmed verification failure is a real failure, and must be
// distinguishable from "could not check".
func TestFirewallConfirmedFailureIsNotUnknown(t *testing.T) {
	a, fw := newTestApp()
	fw.verifyErr = errFirewallNotInForce

	_, unknown := a.installAndVerifyGuard()
	if unknown {
		t.Fatal("a confirmed failure must not be reported as unverifiable")
	}
}

// PC-07: residual cleanup refuses when the state cannot be established. Rules
// with no configured application cannot be attributed, so they must not be
// removed.
func TestInspectResidualsRefusesUnattributableRules(t *testing.T) {
	a, fw := newTestApp()
	fw.ruleCount = 3
	a.cfg = &config.AppConfig{Apps: []config.App{}}

	rep, err := a.InspectResiduals()
	if err != nil {
		t.Fatalf("inspect: %v", err)
	}
	if rep.Blocked == "" {
		t.Fatalf("rules without configuration must be refused: %+v", rep)
	}
}

// PC-07: cleanup must refuse while a configured executable is alive, even when
// ProcCage is not hosting it. That process is unprotected, and deleting the
// rules would unblock it.
func TestCleanResidualsRefusesWhileManagedAppHosted(t *testing.T) {
	a, fw := newTestApp()
	a.managed = map[string]*launcher.Process{"x": {}}

	if _, err := a.CleanResiduals(); err == nil {
		t.Fatal("cleanup must be refused while an app is hosted")
	}
	if _, _, remove := fw.counters(); remove != 0 {
		t.Fatal("rules were removed despite the refusal")
	}
}