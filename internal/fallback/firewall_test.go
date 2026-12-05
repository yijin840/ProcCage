package fallback

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
)

func TestRemoveAllRetainsActualRuleForRunningProcess(t *testing.T) {
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal([]string{path})
	if err != nil {
		t.Fatal(err)
	}
	removed := false
	f := newWithRunner(func(_ string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		if strings.Contains(joined, "ConvertTo-Json -InputObject") {
			return data, nil
		}
		if strings.Contains(joined, "Remove-NetFirewallRule") {
			removed = true
		}
		return nil, nil
	})
	if err = f.RemoveAll(); err == nil {
		t.Fatal("accepted cleanup for running rule target")
	}
	if removed {
		t.Fatal("issued rule deletion for running target")
	}
}

// stubRunner records commands and returns scripted results. It also remembers
// rules that were added, so "show rule" behaves the way Windows does after an
// add: a second check finds the rule and the caller skips adding it again.
type stubRunner struct {
	mu        sync.Mutex
	existing  map[string]bool // rule names that already exist
	failAdd   bool
	failPrune bool
}

func (s *stubRunner) run(name string, args ...string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	joined := name + " " + strings.Join(args, " ")
	switch {
	case strings.Contains(joined, "ConvertTo-Json -InputObject"):
		return []byte("[]"), nil
	case strings.Contains(joined, "show rule"):
		for rule := range s.existing {
			if strings.Contains(joined, rule) {
				return []byte("Rule Name: " + rule), nil
			}
		}
		return []byte("No rules match"), errors.New("exit status 1")
	case strings.Contains(joined, "add rule"):
		if s.failAdd {
			return []byte("access denied"), errors.New("exit status 1")
		}
		for _, a := range args {
			if strings.HasPrefix(a, "name=") {
				if s.existing == nil {
					s.existing = map[string]bool{}
				}
				s.existing[strings.TrimPrefix(a, "name=")] = true
			}
		}
		return []byte("Ok."), nil
	case strings.Contains(joined, "Remove-NetFirewallRule"):
		if s.failPrune {
			return []byte("No MSFT_NetFirewallRule objects found"), errors.New("exit status 1")
		}
		return nil, nil
	}
	return nil, nil
}

func TestGuardNameIsStableAndPrefixed(t *testing.T) {
	a := guardName(`C:\Apps\Antigravity.exe`)
	b := guardName(`c:\apps\antigravity.exe`)
	if a != b {
		t.Fatalf("rule name should be case-insensitive: %q vs %q", a, b)
	}
	if !strings.HasPrefix(a, guardPrefix) {
		t.Fatalf("rule name must use prefix %q, got %q", guardPrefix, a)
	}
	if guardName(`C:\Other.exe`) == a {
		t.Fatal("different paths must produce different rule names")
	}
}

// The block must be an outbound rule scoped to the program, on all profiles.
func TestEnsureBlockedAddsOutboundRule(t *testing.T) {
	f := newWithRunner((&stubRunner{}).run)
	if err := f.EnsureBlocked([]string{`C:\Apps\app.exe`}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var add string
	for _, c := range f.recorded() {
		if joined := strings.Join(c, " "); strings.Contains(joined, "add rule") {
			add = joined
		}
	}
	if add == "" {
		t.Fatal("no add command was issued")
	}
	for _, want := range []string{"dir=out", "action=block", `program=C:\Apps\app.exe`, "profile=any"} {
		if !strings.Contains(add, want) {
			t.Errorf("add command missing %q: %s", want, add)
		}
	}
}

// A rule that already exists must not be re-added.
func TestEnsureBlockedIsIdempotent(t *testing.T) {
	path := `C:\Apps\app.exe`
	f := newWithRunner((&stubRunner{existing: map[string]bool{guardName(path): true}}).run)
	if err := f.EnsureBlocked([]string{path}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, c := range f.recorded() {
		if strings.Contains(strings.Join(c, " "), "add rule") {
			t.Fatal("existing rule must not be added again")
		}
	}
}

func TestEnsureBlockedSkipsEmptyPath(t *testing.T) {
	f := newWithRunner((&stubRunner{}).run)
	if err := f.EnsureBlocked([]string{"", `C:\Apps\app.exe`}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, c := range f.recorded() {
		joined := strings.Join(c, " ")
		if strings.Contains(joined, "add rule") && strings.Contains(joined, "program= ") {
			t.Fatalf("empty path produced a rule: %s", joined)
		}
	}
}

func TestEnsureBlockedSurfacesAddFailure(t *testing.T) {
	f := newWithRunner((&stubRunner{failAdd: true}).run)
	err := f.EnsureBlocked([]string{`C:\Apps\app.exe`})
	if err == nil {
		t.Fatal("expected error when add fails")
	}
	if !strings.Contains(err.Error(), "access denied") {
		t.Errorf("error should include command output, got %v", err)
	}
}

// Pruning must keep the managed set and cover both rule prefixes.
func TestEnsureBlockedPrunesUnmanaged(t *testing.T) {
	keep := `C:\Apps\keep.exe`
	f := newWithRunner((&stubRunner{}).run)
	if err := f.EnsureBlocked([]string{keep}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var script string
	for _, c := range f.recorded() {
		joined := strings.Join(c, " ")
		if strings.Contains(joined, "-notin $keep") {
			script = joined
		}
	}
	if script == "" {
		t.Fatal("no prune command was issued")
	}
	if !strings.Contains(script, guardName(keep)) {
		t.Errorf("prune must keep the managed rule: %s", script)
	}
	if !strings.Contains(script, guardPrefix) || !strings.Contains(script, legacyPrefix) {
		t.Errorf("prune must cover both prefixes: %s", script)
	}
}

func TestRemoveAllClearsBothPrefixes(t *testing.T) {
	f := newWithRunner((&stubRunner{}).run)
	if err := f.RemoveAll(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var script string
	for _, c := range f.recorded() {
		joined := strings.Join(c, " ")
		if strings.Contains(joined, "Remove-NetFirewallRule") {
			script = joined
		}
	}
	if !strings.Contains(script, "$keep=@()") {
		t.Errorf("RemoveAll must keep nothing: %s", script)
	}
	if !strings.Contains(script, guardPrefix) || !strings.Contains(script, legacyPrefix) {
		t.Errorf("RemoveAll must cover both prefixes: %s", script)
	}
}

func TestPruneToleratesNoRules(t *testing.T) {
	f := newWithRunner((&stubRunner{failPrune: true}).run)
	if err := f.RemoveAll(); err != nil {
		t.Fatalf("missing rules must not be an error, got %v", err)
	}
}

// Concurrent EnsureBlocked calls must not add the same rule twice.
func TestEnsureBlockedSerializesCheckThenAct(t *testing.T) {
	const goroutines = 8
	f := newWithRunner((&stubRunner{}).run)
	var wg sync.WaitGroup
	errs := make(chan error, goroutines)
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- f.EnsureBlocked([]string{`C:\Apps\app.exe`})
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent EnsureBlocked failed: %v", err)
		}
	}
	adds := 0
	for _, c := range f.recorded() {
		if strings.Contains(strings.Join(c, " "), "add rule") {
			adds++
		}
	}
	if adds != 1 {
		t.Fatalf("expected exactly 1 add under concurrency, got %d", adds)
	}
}

func TestRecordedCallsAreBounded(t *testing.T) {
	f := newWithRunner((&stubRunner{}).run)
	for i := 0; i < maxRecordedCalls+50; i++ {
		_ = f.EnsureBlocked([]string{`C:\Apps\app.exe`})
	}
	if got := len(f.recorded()); got > maxRecordedCalls {
		t.Fatalf("recorded calls must stay bounded at %d, got %d", maxRecordedCalls, got)
	}
}
