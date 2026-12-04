package fallback

import (
	"errors"
	"strings"
	"testing"
)

// stubRunner records commands and returns scripted results.
type stubRunner struct {
	showExists bool // whether "show rule" reports an existing rule
	failAdd    bool
	failRemove bool
}

func (s *stubRunner) run(name string, args ...string) ([]byte, error) {
	joined := name + " " + strings.Join(args, " ")
	switch {
	case strings.Contains(joined, "show rule"):
		if s.showExists {
			return []byte("Rule Name: test"), nil
		}
		return []byte("No rules match"), errors.New("exit status 1")
	case strings.Contains(joined, "add rule"):
		if s.failAdd {
			return []byte("access denied"), errors.New("exit status 1")
		}
		return []byte("Ok."), nil
	case strings.Contains(joined, "Remove-NetFirewallRule"):
		if s.failRemove {
			return []byte("No MSFT_NetFirewallRule objects found"), errors.New("exit status 1")
		}
		return nil, nil
	}
	return nil, nil
}

func TestRuleNameIsStableAndPrefixed(t *testing.T) {
	a := ruleName(`C:\Apps\Antigravity.exe`)
	b := ruleName(`c:\apps\antigravity.exe`)
	if a != b {
		t.Fatalf("rule name should be case-insensitive: %q vs %q", a, b)
	}
	if !strings.HasPrefix(a, rulePrefix) {
		t.Fatalf("rule name must use prefix %q, got %q", rulePrefix, a)
	}
	if ruleName(`C:\Other.exe`) == a {
		t.Fatal("different paths must produce different rule names")
	}
}

func TestBlockRejectsEmptyPath(t *testing.T) {
	f := newWithRunner((&stubRunner{}).run)
	if err := f.Block(""); err == nil {
		t.Fatal("expected error for empty path")
	}
	if len(f.recorded()) != 0 {
		t.Fatalf("no command should run for empty path, got %v", f.recorded())
	}
}

func TestBlockAddsRuleWhenMissing(t *testing.T) {
	f := newWithRunner((&stubRunner{showExists: false}).run)
	if err := f.Block(`C:\Apps\app.exe`); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	calls := f.recorded()
	if len(calls) != 2 {
		t.Fatalf("expected show+add, got %d calls: %v", len(calls), calls)
	}
	add := strings.Join(calls[1], " ")
	for _, want := range []string{"dir=out", "action=block", `program=C:\Apps\app.exe`, "profile=any"} {
		if !strings.Contains(add, want) {
			t.Errorf("add command missing %q: %s", want, add)
		}
	}
}

func TestBlockIsIdempotentWhenRuleExists(t *testing.T) {
	f := newWithRunner((&stubRunner{showExists: true}).run)
	if err := f.Block(`C:\Apps\app.exe`); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	calls := f.recorded()
	if len(calls) != 1 {
		t.Fatalf("existing rule must not be re-added, got %d calls: %v", len(calls), calls)
	}
	if strings.Contains(strings.Join(calls[0], " "), "add rule") {
		t.Fatal("must not add a rule that already exists")
	}
}

func TestBlockSurfacesAddFailure(t *testing.T) {
	f := newWithRunner((&stubRunner{showExists: false, failAdd: true}).run)
	err := f.Block(`C:\Apps\app.exe`)
	if err == nil {
		t.Fatal("expected error when add fails")
	}
	if !strings.Contains(err.Error(), "access denied") {
		t.Errorf("error should include command output, got %v", err)
	}
}

func TestRetainKeepsOnlyManagedRules(t *testing.T) {
	f := newWithRunner((&stubRunner{}).run)
	if err := f.Retain([]string{`C:\Apps\a.exe`, `C:\Apps\b.exe`}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	script := strings.Join(f.recorded()[0], " ")
	for _, path := range []string{`C:\Apps\a.exe`, `C:\Apps\b.exe`} {
		if !strings.Contains(script, ruleName(path)) {
			t.Errorf("retain script must keep %s: %s", ruleName(path), script)
		}
	}
	if !strings.Contains(script, "-notin $keep") {
		t.Errorf("retain must exclude unmanaged rules: %s", script)
	}
}

func TestUnblockAllToleratesNoRules(t *testing.T) {
	// PowerShell exits non-zero when nothing matches; that is not a real failure.
	f := newWithRunner((&stubRunner{failRemove: true}).run)
	if err := f.UnblockAll(); err != nil {
		t.Fatalf("missing rules must not be an error, got %v", err)
	}
}
