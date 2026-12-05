package wfpguard

import (
	"github.com/tailscale/wf"
	"os"
	"testing"
)

func TestRunningExecutablePreventsCleanup(t *testing.T) {
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	active, err := targetRunning(path)
	if err != nil {
		t.Fatal(err)
	}
	if !active {
		t.Fatal("current process not detected")
	}
	g, err := New(path, 17898)
	if err != nil {
		t.Fatal(err)
	}
	if err = g.Remove(); err == nil {
		t.Fatal("removed protection while target process was running")
	}
}

func TestGuardRulesAreScopedAndDeterministic(t *testing.T) {
	a, err := New(`C:\apps\target.exe`, 17898)
	if err != nil {
		t.Fatal(err)
	}
	b, err := New(`C:\apps\TARGET.exe`, 17898)
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(`C:\apps\target.exe`, 17899)
	if err != nil {
		t.Fatal(err)
	}
	if a.provider != b.provider || a.ids != b.ids {
		t.Fatal("case-insensitive app identity changed")
	}
	if a.provider == c.provider {
		t.Fatal("distinct ports shared an identity")
	}
	rules := a.rules("test-app-id")
	if len(rules) != 4 {
		t.Fatal("expected four rules")
	}
	for _, r := range rules {
		if r.Action != wf.ActionBlock || !r.Persistent || r.Provider != a.provider || r.Sublayer != a.sublayer || r.Conditions[0].Field != wf.FieldALEAppID {
			t.Fatalf("unscoped rule: %#v", r)
		}
	}
	if rules[3].Layer != wf.LayerALEAuthConnectV6 {
		t.Fatal("missing IPv6 rule")
	}
}

func TestMismatchDoesNotCountAsMatchingProtection(t *testing.T) {
	g, _ := New(`C:\apps\target.exe`, 17898)
	expected := g.rules("target")[0]
	actual := *expected
	if !equivalent(&actual, expected) {
		t.Fatal("identical rule did not match")
	}
	actual.Disabled = true
	if equivalent(&actual, expected) {
		t.Fatal("disabled rule counted as matching")
	}
}
