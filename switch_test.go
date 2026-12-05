package main

import (
	"testing"

	"ProcCage/internal/channel"
	"ProcCage/internal/config"
	"ProcCage/internal/fallback"
	"ProcCage/internal/launcher"
)

// refresh skips while a switch is applying, which is right for the poll but
// wrong for the switch's own final update. ApplyNode must therefore call
// reconcile, not refresh: using refresh there meant the state was never updated
// after a node change, and nothing failed - it silently did nothing.
func TestRefreshSkipsDuringSwitchButReconcileDoesNot(t *testing.T) {
	a := &App{
		cfg:     &config.AppConfig{Apps: []config.App{}},
		managed: map[string]*launcher.Process{},
		stopCh:  make(chan struct{}),
		// reconcile touches the firewall even when there is nothing to block, so
		// a zero App would panic on a nil pointer rather than exercise the guard
		// this test is about.
		firewall: fallback.New(),
	}

	a.switching.Store(true)
	// refresh must return without touching state.
	a.refresh()
	if a.GetState().Version != "" {
		t.Fatal("refresh ran during a switch")
	}

	// reconcile must run regardless of the switch flag. It performs live probes,
	// so the assertion is only that it publishes state rather than skipping.
	a.reconcile()
	if a.GetState().Version == "" {
		t.Fatal("reconcile did not publish the version")
	}
}

// A blocked channel must disable launch at the interaction layer, and the reason
// must be the same issue the status area shows.
func TestLaunchBlockReasonTracksIssues(t *testing.T) {
	issues := []channel.Issue{{Kind: channel.IssueConflict, Title: "环境冲突"}}
	if got := launchBlockReason(issues, false); got != "环境冲突" {
		t.Fatalf("reason = %q", got)
	}
	if got := launchBlockReason(nil, true); got != "" {
		t.Fatalf("ready channel must not report a reason, got %q", got)
	}
	if got := launchBlockReason(nil, false); got == "" {
		t.Fatal("a blocked channel with no issue still needs a reason")
	}
}

// The headline and the detail must describe the same condition when two problems
// coexist. This is the exact defect the instruction calls out: a conflict
// headline over a "no dedicated entry" body.
func TestHeadlineAgreesWithIssuesUnderDoubleFault(t *testing.T) {
	conflict := channel.Conflict{TUN: true}
	dec := channel.Decide(channel.Facts{ClashRunning: true, EntryAlive: false})
	issues := channel.Issues(conflict, dec)

	got := guardTextFrom(channel.GuardBlocking, issues, conflict.Describe(), true, false)
	if got != "环境冲突 · 已阻断" {
		t.Fatalf("headline = %q", got)
	}
	// The second issue must still be present for the body to render.
	found := false
	for _, i := range issues {
		if i.Kind == channel.IssueNoEntry {
			found = true
		}
	}
	if !found {
		t.Fatal("the missing entry disappeared from the body while the headline named a conflict")
	}
}